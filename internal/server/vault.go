package server

// Vault: an end-to-end encrypted folder (/Vault). The browser encrypts
// files with a key derived from the user's vault passphrase before they
// are uploaded and decrypts them after download (webassets/vault.mjs);
// the server, backups and sync clients only ever see random names and
// ciphertext. The passphrase cannot be recovered: without it the files
// are lost. `talanor vault decrypt` reads the same format offline
// (vaultcrypt.go has the format).

import (
	"errors"
	"html/template"
	"io"
	"net/http"
	"regexp"
	"strings"
)

const vaultDir = "Vault"

var vaultName = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}\.gnv$`)

func (s *Server) vaultModule(h *Host) {
	// The vault is a folder of the Files app (Files → Vault); it has no app
	// bar entry of its own. Old links lead there.
	s.vaultOn = true
	toFiles := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, s.filesURL(vaultDir, "", ""), http.StatusMovedPermanently)
	}
	h.Handle("/apps/vault", toFiles)
	h.Handle("/apps/vault/", toFiles)
	h.HandlePrefix("/apps/vault/api/", s.handleVaultAPI)
}

const vaultCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src blob:; " +
	"frame-src blob:; connect-src 'self' blob:; form-action 'self'; frame-ancestors 'self'; base-uri 'none'; object-src 'none'"

// isVaultDir tells whether dir (a path in v) is the user's own vault
// folder (not a shared folder that happens to be called so).
func (s *Server) isVaultDir(v *view, dir string) bool {
	if !s.vaultOn || dir != vaultDir || v.user == nil {
		return false
	}
	t := v.resolve(dir)
	return t.owner != nil && t.owner.ID == v.user.ID && t.mount == nil
}

// handleVaultView shows Files → Vault: the decrypted list, inside the
// Files app's frame. The encrypted files themselves are at ?raw=1.
func (s *Server) handleVaultView(w http.ResponseWriter, r *http.Request, ws *webSession) {
	page := s.newWebPage(ws, "Vault", "files")
	w.Header().Set("Content-Security-Policy", vaultCSP)
	attr := template.HTMLEscapeString
	page.Head = template.HTML(`<script type="module" src="` + s.prefix + `/index.php/apps/files/js/vault.mjs"></script>`)
	page.Body = template.HTML(`<div class="card" id="vault" data-api="` + attr(s.prefix+"/index.php/apps/vault/api/") +
		`" data-csrf="` + attr(ws.csrf) + `" data-root="` + attr(s.filesURL("", "", "")) +
		`" data-raw="` + attr(s.filesURL(vaultDir, "", "", "raw", "1")) + `">` +
		`<nav class="crumbs" aria-label="Folder"><a href="` + attr(s.filesURL("", "", "")) + `">Files</a> › <a href="` + attr(s.filesURL(vaultDir, "", "")) + `">Vault</a></nav>` +
		`<p class="muted">Loading…</p><noscript><p class="err">The vault needs JavaScript: files are encrypted and decrypted in the browser.</p></noscript></div>`)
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
			Plain  []item `json:"plain"` // not encrypted (put there by a sync app, …)
		}{Files: []item{}, Plain: []item{}}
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
				case !k.fi.IsDir && k.mount == nil:
					out.Plain = append(out.Plain, item{k.name(), k.fi.Size, k.fi.Mtime})
				}
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, out)
	case "plain":
		// An unencrypted file in the vault folder: read it to encrypt it,
		// then delete it for good (no copy in the trash or the versions).
		name := r.URL.Query().Get("name")
		if !validName(name) || strings.Contains(name, "/") || name == ".vault.json" || vaultName.MatchString(name) {
			fail(http.StatusBadRequest, "Invalid name.")
			return
		}
		n, err := v.stat(vaultDir + "/" + name)
		if err != nil || n == nil || n.fi.IsDir || n.mount != nil {
			fail(http.StatusNotFound, "Not found.")
			return
		}
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Cache-Control", "no-store")
			s.serveFile(w, r, n.owner, n.fi, name, true)
		case http.MethodDelete:
			if err := s.deletePath(n.owner, n.fi.Path); err != nil {
				s.serverError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			fail(http.StatusMethodNotAllowed, "Not allowed.")
		}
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
