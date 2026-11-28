package mail

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"talanor/internal/server"
)

// API below /index.php/apps/mail/api/ (JSON; POSTs need the "requesttoken"
// header):
//
//	GET  bootstrap                   me, addresses, mailboxes, csrf, app bar
//	GET  mailboxes                   mailboxes with counts
//	GET  list?mailbox=&before=       messages, newest first (before: cursor)
//	GET  search?q=&mailbox=&before=  full text search (mailbox 0: all but Junk/Trash)
//	GET  message?id=                 the message with its thread
//	GET  invite?id=                  the invitation in a message and its state in the calendar
//	GET  html?id=&images=1           the HTML body for the sandboxed frame
//	GET  part?id=&part=              an attachment (download)
//	GET  raw?id=                     the original message
//	GET  events                      Server-Sent Events (added, changed, moved, removed, outbox)
//	GET  suggest?q=                  address suggestions
//	GET  browse?path=                folders and files (attach from Files)
//	GET  outbox                      messages waiting to be sent
//	GET  check                       DNS / setup check
//	POST flags {ids, seen, flagged}  move {ids, mailbox}  delete {ids}  spam {ids, spam}
//	GET  junk                        junk filter: allowed/blocked senders, what it learned
//	POST junk {pattern, action}      allow, block or "" (remove) a sender address or domain; {reset: true}
//	POST rsvp {id, status}  (ACCEPTED, TENTATIVE, DECLINED: answer an invitation)
//	POST send {…}  draft {…}  upload?name= (body)  savefile {id, part, dir}
//	POST mailboxes/create {name}  mailboxes/rename {id, name}  mailboxes/delete {id}

const pageSize = 50

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func jsonError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func (m *Module) fail(w http.ResponseWriter, err error) {
	var ue userError
	switch {
	case errors.As(err, &ue):
		jsonError(w, http.StatusBadRequest, ue.msg)
	case errors.Is(err, errNotFound):
		jsonError(w, http.StatusNotFound, "Not found.")
	case errors.Is(err, errInvalid):
		jsonError(w, http.StatusBadRequest, "Invalid request.")
	default:
		m.h.Logf("api: %v", err)
		jsonError(w, http.StatusInternalServerError, "Something went wrong.")
	}
}

func (m *Module) serveAPI(w http.ResponseWriter, r *http.Request, rest string) {
	sess := m.h.Session(r)
	if sess == nil {
		jsonError(w, http.StatusUnauthorized, "Please log in again.")
		return
	}
	u := sess.User
	if u.Limited {
		jsonError(w, http.StatusForbidden, "Not available.")
		return
	}
	q := r.URL.Query()
	id, _ := strconv.ParseInt(q.Get("id"), 10, 64)
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		switch rest {
		case "bootstrap":
			m.bootstrap(w, sess)
		case "version":
			writeJSON(w, http.StatusOK, map[string]any{"version": assetVersion()})
		case "mailboxes":
			boxes, err := m.st.mailboxes(u.ID)
			if err != nil {
				m.fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, boxes)
		case "list":
			box, _ := strconv.ParseInt(q.Get("mailbox"), 10, 64)
			if _, err := m.st.mailbox(u.ID, box); err != nil {
				m.fail(w, err)
				return
			}
			msgs, next, err := m.st.list(u.ID, box, parseCursor(q.Get("before")), pageSize)
			if err != nil {
				m.fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"messages": msgs, "next": next})
		case "search":
			box, _ := strconv.ParseInt(q.Get("mailbox"), 10, 64)
			if box != 0 {
				if _, err := m.st.mailbox(u.ID, box); err != nil {
					m.fail(w, err)
					return
				}
			}
			msgs, next, err := m.st.search(u.ID, box, q.Get("q"), parseCursor(q.Get("before")), pageSize)
			if err != nil {
				m.fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"messages": msgs, "next": next})
		case "message":
			m.getMessage(w, u, id)
		case "invite":
			m.getInvite(w, u, id)
		case "html":
			m.serveHTML(w, r, u, id, q.Get("images") == "1")
		case "part":
			m.servePart(w, u, id, q.Get("part"))
		case "raw":
			m.serveRaw(w, u, id)
		case "events":
			m.serveEvents(w, r, u)
		case "suggest":
			list, err := m.suggest(u, q.Get("q"), 8)
			if err != nil {
				m.fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, list)
		case "browse":
			m.browse(w, u, q.Get("path"))
		case "outbox":
			list, err := m.st.pending(u.ID)
			if err != nil {
				m.fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, list)
		case "check":
			writeJSON(w, http.StatusOK, m.CheckDNS(r.Context(), false))
		case "junk":
			m.serveJunk(w, u, "", "", false)
		default:
			jsonError(w, http.StatusNotFound, "Unknown request.")
		}
		return
	}
	if r.Method != http.MethodPost || !sess.CheckCSRF(r) {
		jsonError(w, http.StatusForbidden, "Invalid request.")
		return
	}
	if rest == "upload" {
		m.upload(w, r, u)
		return
	}
	var body struct {
		IDs      []int64 `json:"ids"`
		ID       int64   `json:"id"`
		Seen     *bool   `json:"seen"`
		Flagged  *bool   `json:"flagged"`
		Spam     bool    `json:"spam"`
		Mailbox  int64   `json:"mailbox"`
		Name     string  `json:"name"`
		Part     string  `json:"part"`
		Dir      string  `json:"dir"`
		Status   string  `json:"status"`
		Password string  `json:"password"`
		Pattern  string  `json:"pattern"`
		Action   string  `json:"action"`
		Reset    bool    `json:"reset"`
		composeReq
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid request.")
		return
	}
	if len(body.IDs) > 1000 {
		jsonError(w, http.StatusBadRequest, "Too many messages at once.")
		return
	}
	switch rest {
	case "flags":
		changed, err := m.st.setFlags(u.ID, body.IDs, body.Seen, body.Flagged, nil)
		if err != nil {
			m.fail(w, err)
			return
		}
		for _, c := range changed {
			m.hub.send(u.ID, "changed", c)
		}
		writeJSON(w, http.StatusOK, map[string]any{"changed": len(changed)})
	case "move":
		m.moveMsgs(w, u, body.IDs, body.Mailbox)
	case "spam":
		target := boxJunk
		if !body.Spam {
			target = boxInbox
		}
		box, err := m.st.special(u.ID, target)
		if err != nil {
			m.fail(w, err)
			return
		}
		m.moveMsgs(w, u, body.IDs, box)
	case "delete":
		m.deleteMsgs(w, u, body.IDs)
	case "junk":
		m.serveJunk(w, u, body.Pattern, body.Action, body.Reset)
	case "send":
		s, err := m.send(u, &body.composeReq)
		if err != nil {
			m.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, s)
	case "draft":
		s, err := m.saveDraft(u, &body.composeReq)
		if err != nil {
			m.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, s)
	case "rsvp":
		m.rsvp(w, u, body.ID, body.Status)
	case "apppassword":
		tok, err := m.h.CreateAppPassword(r, u, body.Name, body.Password)
		if err != nil {
			msg := err.Error()
			m.fail(w, uerr("%s%s.", strings.ToUpper(msg[:1]), msg[1:]))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"password": tok})
	case "savefile":
		m.saveFile(w, u, body.ID, body.Part, body.Dir)
	case "mailboxes/create":
		bid, err := m.st.createMailbox(u.ID, body.Name)
		if err != nil {
			m.fail(w, uerr("That name cannot be used (or is taken)."))
			return
		}
		m.hub.send(u.ID, "mailboxes", nil)
		writeJSON(w, http.StatusOK, map[string]any{"id": bid})
	case "mailboxes/rename":
		if err := m.st.renameMailbox(u.ID, body.ID, body.Name); err != nil {
			m.fail(w, uerr("That name cannot be used (or is taken)."))
			return
		}
		m.hub.send(u.ID, "mailboxes", nil)
		writeJSON(w, http.StatusOK, map[string]any{})
	case "mailboxes/delete":
		if err := m.st.deleteMailbox(u.ID, body.ID); err != nil {
			m.fail(w, err)
			return
		}
		m.hub.send(u.ID, "mailboxes", nil)
		writeJSON(w, http.StatusOK, map[string]any{})
	default:
		jsonError(w, http.StatusNotFound, "Unknown request.")
	}
}

func (m *Module) bootstrap(w http.ResponseWriter, sess *server.Session) {
	u := sess.User
	boxes, err := m.st.mailboxes(u.ID)
	if err != nil {
		m.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"me":        map[string]any{"id": u.ID, "name": u.DisplayName, "username": u.Username},
		"addresses": m.addresses(u),
		"mailboxes": boxes,
		"domain":    m.opts.Domain,
		"canSend":   m.h.MailConfigured(),
		"maxSize":   m.opts.MaxSize,
		"csrf":      sess.CSRF,
		"server":    m.h.ServerName(),
		"version":   assetVersion(),
		"nav":       string(m.h.NavLinks(u, "mail")),
		"account":   m.h.URL("/settings/user"),
		"files":     m.h.FilesURL("/"),
		"imap":      m.imapInfo(u),
		"junkScore": m.junkScore(),
	})
}

func (m *Module) moveMsgs(w http.ResponseWriter, u *server.User, ids []int64, box int64) {
	from := map[int64]int64{}
	for _, id := range ids {
		if s, err := m.st.get(u.ID, id); err == nil {
			from[id] = s.Mailbox
		}
	}
	moved, err := m.st.move(u.ID, ids, box)
	if err != nil {
		m.fail(w, err)
		return
	}
	for _, s := range moved {
		m.hub.send(u.ID, "moved", map[string]any{"message": s, "from": from[s.ID]})
	}
	m.learnMoves(u, moved, from)
	writeJSON(w, http.StatusOK, map[string]any{"moved": len(moved)})
}

// deleteMsgs moves messages to Trash, or deletes them when they are in
// Trash or Junk already.
func (m *Module) deleteMsgs(w http.ResponseWriter, u *server.User, ids []int64) {
	trash, err := m.st.special(u.ID, boxTrash)
	if err != nil {
		m.fail(w, err)
		return
	}
	junk, _ := m.st.special(u.ID, boxJunk)
	var toTrash, forGood []int64
	for _, id := range ids {
		s, err := m.st.get(u.ID, id)
		if err != nil {
			continue
		}
		if s.Mailbox == trash || s.Mailbox == junk || s.Draft {
			forGood = append(forGood, id)
		} else {
			toTrash = append(toTrash, id)
		}
	}
	gone, err := m.st.remove(u.ID, forGood)
	if err != nil {
		m.fail(w, err)
		return
	}
	for _, s := range gone {
		m.hub.send(u.ID, "removed", map[string]any{"id": s.ID, "mailbox": s.Mailbox})
	}
	if len(toTrash) > 0 {
		m.moveMsgs(w, u, toTrash, trash)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": len(gone)})
}

// messageView is a message of a thread in the reader.
type messageView struct {
	*Summary
	*View
	Auth       string   `json:"auth,omitempty"`
	References string   `json:"references,omitempty"`
	InReplyTo  string   `json:"inReplyTo,omitempty"`
	Bcc        []Addr   `json:"bcc,omitempty"`
	Why        *spamWhy `json:"why,omitempty"` // the spam check on arrival
}

func (m *Module) getMessage(w http.ResponseWriter, u *server.User, id int64) {
	s, err := m.st.get(u.ID, id)
	if err != nil {
		m.fail(w, err)
		return
	}
	sp, _ := m.st.mailbox(u.ID, s.Mailbox)
	thread, err := m.st.thread(u.ID, s.Thread, sp == boxTrash || sp == boxJunk)
	if err != nil {
		m.fail(w, err)
		return
	}
	// The opened message is always part of its thread view.
	found := false
	for _, t := range thread {
		if t.ID == s.ID {
			found = true
		}
	}
	if !found {
		thread = append(thread, s)
	}
	// Copies of the same message (sent to yourself) are shown once.
	seenID := map[string]bool{}
	out := []messageView{}
	for _, t := range thread {
		if t.MessageID != "" && seenID[t.MessageID] && t.ID != s.ID {
			continue
		}
		seenID[t.MessageID] = true
		raw, err := m.st.readBlob(u.ID, t.blob)
		if err != nil {
			m.h.Logf("message %d: %v", t.ID, err)
			continue
		}
		mv := messageView{Summary: t, View: viewMessage(raw), References: strings.TrimSpace(t.refs), InReplyTo: t.inReplyTo}
		if t.Draft {
			if e, err := readMessage(raw); err == nil {
				mv.Bcc = addrList(gomailHeader(e), "Bcc")
			}
		}
		m.st.db.QueryRow(`SELECT auth FROM mail_messages WHERE id=?`, t.ID).Scan(&mv.Auth)
		mv.Why = m.st.whyOf(t.ID)
		out = append(out, mv)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	writeJSON(w, http.StatusOK, map[string]any{"message": s, "thread": out})
}

func (m *Module) loadRaw(u *server.User, id int64) (*Summary, []byte, error) {
	s, err := m.st.get(u.ID, id)
	if err != nil {
		return nil, nil, err
	}
	raw, err := m.st.readBlob(u.ID, s.blob)
	return s, raw, err
}

const htmlFrameCSS = `html{background:#fff;color:#222}body{margin:0;padding:12px 16px;font:14px/1.5 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;overflow-wrap:break-word}img{max-width:100%;height:auto}table{max-width:100%}pre{white-space:pre-wrap}blockquote{margin:0 0 0 .8ex;border-left:2px solid #ccc;padding-left:1ex}`

// serveHTML serves the HTML body for an <iframe>. The CSP sandbox keeps it
// away from scripts, forms and plugins. Unless images=1 no picture or font
// is loaded at all: not only remote ones (tracking pixels) but also the
// ones embedded in the message (cid: parts, data: URLs), so that a crafted
// file never reaches the browser's image or font decoders before the reader
// asks for it. Even with images=1 only pictures and embedded fonts load.
// The HTML itself is sanitized too (sanitize.go) for what a CSP cannot
// stop: meta refresh, prefetching, links that replace the message.
func (m *Module) serveHTML(w http.ResponseWriter, r *http.Request, u *server.User, id int64, images bool) {
	_, raw, err := m.loadRaw(u, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	v := viewMessage(raw)
	body := v.html
	img, font := "'none'", "'none'"
	if images {
		body = inlineHTML(raw, v)
		img, font = "data: https: http:", "data:"
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "sandbox allow-same-origin allow-popups allow-popups-to-escape-sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src "+img+
		"; font-src "+font+"; form-action 'none'; base-uri 'none'; frame-ancestors 'self'")
	io.WriteString(w, sanitizeHTML(body, htmlFrameCSS))
}

func contentDisposition(kind, name string) string {
	return mime.FormatMediaType(kind, map[string]string{"filename": name})
}

func (m *Module) servePart(w http.ResponseWriter, u *server.User, id int64, part string) {
	_, raw, err := m.loadRaw(u, id)
	if err != nil {
		http.NotFound(w, nil)
		return
	}
	p, data, err := partData(raw, part)
	if err != nil {
		jsonError(w, http.StatusNotFound, "Not found.")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", contentDisposition("attachment", p.Name))
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-store")
	w.Write(data)
}

func (m *Module) serveRaw(w http.ResponseWriter, u *server.User, id int64) {
	_, raw, err := m.loadRaw(u, id)
	if err != nil {
		jsonError(w, http.StatusNotFound, "Not found.")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-store")
	w.Write(raw)
}

func (m *Module) serveEvents(w http.ResponseWriter, r *http.Request, u *server.User) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		jsonError(w, http.StatusInternalServerError, "Streaming is not supported.")
		return
	}
	ch := m.hub.join(u.ID)
	defer m.hub.leave(u.ID, ch)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	io.WriteString(w, "retry: 3000\n\nevent: hello\ndata: {}\n\n")
	flusher.Flush()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case msg, ok := <-ch:
			if !ok {
				return
			}
			if _, err := w.Write(msg); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (m *Module) upload(w http.ResponseWriter, r *http.Request, u *server.User) {
	name := cleanFileName(r.URL.Query().Get("name"))
	data, err := io.ReadAll(io.LimitReader(r.Body, m.opts.MaxSize+1))
	if err != nil {
		jsonError(w, http.StatusBadRequest, "The upload failed.")
		return
	}
	if int64(len(data)) > m.opts.MaxSize {
		jsonError(w, http.StatusRequestEntityTooLarge, "The file is too big to send by mail.")
		return
	}
	typ := typeByName(name)
	id, err := m.st.putUpload(u.ID, name, typ, data)
	if err != nil {
		m.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"upload": id, "name": name, "type": typ, "size": len(data)})
}

func (m *Module) saveFile(w http.ResponseWriter, u *server.User, id int64, part, dir string) {
	_, raw, err := m.loadRaw(u, id)
	if err != nil {
		m.fail(w, err)
		return
	}
	p, data, err := partData(raw, part)
	if err != nil {
		m.fail(w, err)
		return
	}
	if dir == "" {
		dir = "/"
	}
	f, err := m.h.Files(u).Create(dir, p.Name, data, false)
	if err != nil {
		m.fail(w, uerr("The file could not be saved: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": f.Path, "url": m.h.FilesURL(path.Dir(f.Path))})
}

func (m *Module) browse(w http.ResponseWriter, u *server.User, dir string) {
	if dir == "" {
		dir = "/"
	}
	list, err := m.h.Files(u).List(dir)
	if err != nil {
		m.fail(w, errNotFound)
		return
	}
	type entry struct {
		Name  string `json:"name"`
		Path  string `json:"path"`
		Dir   bool   `json:"dir"`
		Size  int64  `json:"size"`
		Mtime int64  `json:"mtime"`
	}
	out := []entry{}
	for _, f := range list {
		out = append(out, entry{f.Name, f.Path, f.IsDir, f.Size, f.Mtime})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	writeJSON(w, http.StatusOK, map[string]any{"path": dir, "entries": out})
}

// --- the app (static files) ---

var assetVersion = sync.OnceValue(func() string {
	h := md5.New()
	entries, _ := assets.ReadDir("assets")
	for _, e := range entries {
		data, _ := assets.ReadFile("assets/" + e.Name())
		h.Write([]byte(e.Name()))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
})

const appCSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; " +
	"frame-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'"

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;")

func (m *Module) serveApp(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if name == "" || name == "index.html" {
		if m.h.RequireSession(w, r) == nil {
			return
		}
		name = "index.html"
	}
	if strings.Contains(name, "/") {
		http.NotFound(w, r)
		return
	}
	data, err := assets.ReadFile("assets/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	data = bytes.ReplaceAll(data, []byte("__VERSION__"), []byte(assetVersion()))
	data = bytes.ReplaceAll(data, []byte("__SERVER__"), []byte(htmlEscaper.Replace(m.h.ServerName())))
	ct := ""
	switch path.Ext(name) {
	case ".html":
		ct = "text/html; charset=utf-8"
	case ".mjs", ".js":
		ct = "text/javascript; charset=utf-8"
	case ".css":
		ct = "text/css; charset=utf-8"
	default:
		http.NotFound(w, r)
		return
	}
	sum := md5.Sum(data)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	h := w.Header()
	h.Set("ETag", etag)
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", appCSP)
	h.Set("Referrer-Policy", "same-origin")
	if strings.Contains(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", ct)
	w.Write(data)
}

// suggest finds addresses for the compose fields: contacts from the
// user's address books first (best matches first), then people the user
// exchanged mail with.
func (m *Module) suggest(u *server.User, q string, limit int) ([]Addr, error) {
	q = strings.ToLower(strings.TrimSpace(q))
	out := []Addr{}
	if q == "" {
		return out, nil
	}
	seen := map[string]bool{}
	contacts, err := m.h.ContactEmails(u)
	if err != nil {
		m.h.Logf("contacts for suggestions: %v", err)
	}
	type hit struct {
		a    Addr
		rank int
	}
	var hits []hit
	for _, c := range contacts {
		name, email := strings.ToLower(c.Name), strings.ToLower(c.Email)
		rank := -1
		switch {
		case strings.HasPrefix(name, q) || strings.HasPrefix(email, q):
			rank = 0
		case strings.Contains(" "+name, " "+q):
			rank = 1 // start of a later word ("smith" in "John Smith")
		case strings.Contains(name, q) || strings.Contains(email, q):
			rank = 2
		}
		if rank >= 0 {
			hits = append(hits, hit{Addr{c.Name, c.Email}, rank})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].rank != hits[j].rank {
			return hits[i].rank < hits[j].rank
		}
		key := func(a Addr) string {
			if a.Name != "" {
				return strings.ToLower(a.Name)
			}
			return strings.ToLower(a.Email)
		}
		return key(hits[i].a) < key(hits[j].a)
	})
	for _, h := range hits {
		k := strings.ToLower(h.a.Email)
		if seen[k] || len(out) >= limit {
			continue
		}
		seen[k] = true
		out = append(out, h.a)
	}
	if len(out) < limit {
		recent, err := m.st.recentAddresses(u.ID, q, limit)
		if err != nil {
			return nil, err
		}
		for _, a := range recent {
			k := strings.ToLower(a.Email)
			if seen[k] || len(out) >= limit {
				continue
			}
			seen[k] = true
			out = append(out, a)
		}
	}
	return out, nil
}
