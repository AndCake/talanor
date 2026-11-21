package server

// Vault: an end-to-end encrypted folder (/Vault). The browser encrypts
// files with a key derived from the user's vault passphrase before they
// are uploaded and decrypts them after download (webassets/vault.mjs);
// the server, backups and sync clients only ever see random names and
// ciphertext. The passphrase cannot be recovered: without it the files
// are lost. `gonext vault decrypt` reads the same format offline
// (vaultcrypt.go has the format).

import (
	"errors"
	"html/template"
	"io"
	"net/http"
	"regexp"
)

const vaultDir = "Vault"

var vaultName = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}\.gnv$`)

func (s *Server) vaultModule(h *Host) {
	h.AddNav(NavItem{Title: "Vault", Icon: iconVault, Path: "/apps/vault/", Order: 85})
	h.Handle("/apps/vault", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, s.prefix+"/index.php/apps/vault/", http.StatusMovedPermanently)
	})
	h.Handle("/apps/vault/", s.handleVaultPage)
	h.HandlePrefix("/apps/vault/api/", s.handleVaultAPI)
	h.HandlePrefix("/apps/vault/js/", s.handleWebAsset)
}

const vaultCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src blob:; " +
	"frame-src blob:; connect-src 'self' blob:; form-action 'self'; frame-ancestors 'self'; base-uri 'none'; object-src 'none'"

func (s *Server) handleVaultPage(w http.ResponseWriter, r *http.Request) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	page := s.newWebPage(ws, "Vault", "vault")
	page.Wide = true
	w.Header().Set("Content-Security-Policy", vaultCSP)
	attr := template.HTMLEscapeString
	page.Head = template.HTML(`<script type="module" src="` + s.prefix + `/index.php/apps/vault/js/vault.mjs"></script>`)
	page.Body = template.HTML(`<div class="card" id="vault" data-api="` + attr(s.prefix+"/index.php/apps/vault/api/") +
		`" data-csrf="` + attr(ws.csrf) + `" data-files="` + attr(s.prefix+"/index.php/apps/files/?dir=%2F"+vaultDir) + `">` +
		`<h1>Vault</h1><p class="muted">Loading…</p><noscript><p class="err">The vault needs JavaScript: files are encrypted and decrypted in the browser.</p></noscript></div>`)
	s.renderWeb(w, http.StatusOK, "page", page)
}

func (s *Server) handleVaultAPI(w http.ResponseWriter, r *http.Request, rest string) {
	ws := s.webSessionFromRequest(r)
	if ws == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Please log in again."})
		return
	}
	u := ws.user
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !(&Session{ws: ws, CSRF: ws.csrf}).CheckCSRF(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Invalid request."})
		return
	}
	fail := func(status int, msg string) { writeJSON(w, status, map[string]string{"error": msg}) }
	v := s.userView(u)
	switch rest {
	case "list":
		n, err := v.stat(vaultDir)
		type item struct {
			Name  string `json:"name"`
			Size  int64  `json:"size"`
			Mtime int64  `json:"mtime"`
		}
		out := struct {
			Config bool   `json:"config"`
			Files  []item `json:"files"`
		}{Files: []item{}}
		if err == nil && n != nil && n.fi.IsDir {
			kids, err := v.list(n)
			if err != nil {
				s.serverError(w, err)
				return
			}
			for _, k := range kids {
				switch {
				case k.name() == ".vault.json" && !k.fi.IsDir:
					out.Config = true
				case vaultName.MatchString(k.name()) && !k.fi.IsDir:
					out.Files = append(out.Files, item{k.name(), k.fi.Size, k.fi.Mtime})
				}
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, out)
	case "config", "file":
		name := ".vault.json"
		if rest == "file" {
			name = r.URL.Query().Get("name")
			if !vaultName.MatchString(name) {
				fail(http.StatusBadRequest, "Invalid name.")
				return
			}
		}
		rel := vaultDir + "/" + name
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			n, err := v.stat(rel)
			if err != nil || n == nil || n.fi.IsDir {
				fail(http.StatusNotFound, "Not found.")
				return
			}
			w.Header().Set("Cache-Control", "private, no-cache")
			s.serveFile(w, r, n.owner, n.fi, name, true)
		case http.MethodPut:
			existing, _ := v.stat(rel)
			if rest == "config" && existing != nil {
				if r.URL.Query().Get("replace") != "1" {
					fail(http.StatusConflict, "This account already has a vault.")
					return
				}
				// Keep the old key file in the trash: it can be restored.
				if err := s.trashPath(existing.owner, existing.fi.Path, u.ID); err != nil {
					s.serverError(w, err)
					return
				}
			}
			if r.ContentLength < 0 {
				fail(http.StatusLengthRequired, "The size of the upload is missing.")
				return
			}
			if rest == "config" && r.ContentLength > 64<<10 {
				fail(http.StatusBadRequest, "Invalid key file.")
				return
			}
			parent, err := s.mkdirAll(v, vaultDir)
			if err != nil || parent == nil {
				fail(http.StatusInternalServerError, "Could not create the vault folder.")
				return
			}
			t := v.resolve(rel)
			if _, _, err := s.storeFile(t.owner, t.rel, io.LimitReader(r.Body, r.ContentLength), uploadOpts{expected: r.ContentLength}); err != nil {
				if errors.Is(err, errQuota) {
					fail(http.StatusInsufficientStorage, "Not enough storage space.")
					return
				}
				fail(http.StatusInternalServerError, "Could not store the file.")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		case http.MethodDelete:
			if rest == "config" {
				fail(http.StatusBadRequest, "The key file is not deleted this way.")
				return
			}
			n, err := v.stat(rel)
			if err != nil || n == nil {
				fail(http.StatusNotFound, "Not found.")
				return
			}
			if err := s.trashPath(n.owner, n.fi.Path, u.ID); err != nil {
				s.serverError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			fail(http.StatusMethodNotAllowed, "Not allowed.")
		}
	default:
		fail(http.StatusNotFound, "Not found.")
	}
}
