package campfire

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"talanor/internal/server"
)

// Invites are one-time links (also shown as a QR code) created by people
// with a full account. Opening one lets a new person create a chat-only
// account (server.User.Limited); someone who is already logged in just
// joins the invite's room.

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func newToken() string {
	b := make([]byte, 24)
	rand.Read(b)
	return strings.TrimRight(b64.EncodeToString(b), "=")
}

type invite struct {
	ID       int64  `json:"id"`
	Room     int64  `json:"room,omitempty"`
	RoomName string `json:"roomName,omitempty"`
	Created  int64  `json:"created"`
	Expires  int64  `json:"expires"`
}

func (m *Module) createInvite(w http.ResponseWriter, r *http.Request, u *server.User, roomID int64) {
	if u.Limited {
		jsonError(w, http.StatusForbidden, "Only people with a full account can invite others.")
		return
	}
	var room *Room
	if roomID != 0 {
		var err error
		if room, err = m.st.access(roomID, u); err != nil || room.Kind == kindDirect {
			jsonError(w, http.StatusNotFound, "Unknown room.")
			return
		}
	}
	var n int
	m.st.db.QueryRow(`SELECT COUNT(*) FROM campfire_invites WHERE created_by=? AND used_at=0 AND expires>?`, u.ID, time.Now().Unix()).Scan(&n)
	if n >= 50 {
		jsonError(w, http.StatusTooManyRequests, "You have 50 open invites. Revoke some first.")
		return
	}
	token := newToken()
	now := time.Now()
	var rid any
	if room != nil {
		rid = room.ID
	}
	res, err := m.st.db.Exec(`INSERT INTO campfire_invites(token_hash, created_by, room_id, created, expires) VALUES(?,?,?,?,?)`,
		hashToken(token), u.ID, rid, now.Unix(), now.Add(inviteTTL).Unix())
	if err != nil {
		m.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
	link := m.h.BaseURL(r) + m.h.URL(appPath+"join/"+token)
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "url": link, "qr": m.h.QRCode(link), "expires": now.Add(inviteTTL).Unix()})
}

func (m *Module) listInvites(w http.ResponseWriter, u *server.User) {
	rows, err := m.st.db.Query(`SELECT i.id, COALESCE(i.room_id, 0), COALESCE(r.name, ''), i.created, i.expires
		FROM campfire_invites i LEFT JOIN campfire_rooms r ON r.id=i.room_id
		WHERE i.created_by=? AND i.used_at=0 AND i.expires>? ORDER BY i.created DESC`, u.ID, time.Now().Unix())
	if err != nil {
		m.fail(w, err)
		return
	}
	defer rows.Close()
	out := []invite{}
	for rows.Next() {
		var in invite
		if rows.Scan(&in.ID, &in.Room, &in.RoomName, &in.Created, &in.Expires) == nil {
			out = append(out, in)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"invites": out})
}

type pendingInvite struct {
	id        int64
	room      int64
	roomName  string
	createdBy string
}

func (m *Module) lookupInvite(token string) *pendingInvite {
	if token == "" || len(token) > 100 {
		return nil
	}
	p := &pendingInvite{}
	var by int64
	err := m.st.db.QueryRow(`SELECT i.id, COALESCE(i.room_id, 0), COALESCE(r.name, ''), i.created_by
		FROM campfire_invites i LEFT JOIN campfire_rooms r ON r.id=i.room_id
		WHERE i.token_hash=? AND i.used_at=0 AND i.expires>?`, hashToken(token), time.Now().Unix()).
		Scan(&p.id, &p.room, &p.roomName, &by)
	if err != nil {
		return nil
	}
	if u, err := m.h.UserByID(by); err == nil {
		p.createdBy = u.DisplayName
	}
	return p
}

// claim marks an invite as used; only one claim succeeds. uid 0 claims
// it for an account that is about to be created.
func (m *Module) claim(p *pendingInvite, uid int64) bool {
	var by any
	if uid != 0 {
		by = uid
	}
	res, err := m.st.db.Exec(`UPDATE campfire_invites SET used_by=?, used_at=? WHERE id=? AND used_at=0`, by, time.Now().Unix(), p.id)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

var joinTmpl = template.Must(template.New("join").Parse(`
<div class="card" style="max-width:420px;margin:32px auto">
{{if .Bad}}
<h1>This invite does not work</h1>
<p class="muted">The link was already used, revoked or is more than 7 days old. Ask the person who sent it for a new one.</p>
<p><a class="btn light" href="{{.Login}}">Log in</a></p>
{{else if .Joined}}
<h1>Welcome!</h1>
{{else if .LoggedIn}}
<h1>Join {{if .Room}}{{.Room}}{{else}}{{.Server}}{{end}}</h1>
<p class="muted">{{.By}} invited you. You are logged in as <b>{{.LoggedIn}}</b>.</p>
<form method="post" class="stack"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="join">
<button class="btn" type="submit">Join{{if .Room}} {{.Room}}{{end}}</button></form>
{{else}}
<h1>Join {{.Server}}</h1>
<p class="muted">{{if .By}}{{.By}} invited you to the chat{{if .Room}} in <b>{{.Room}}</b>{{end}}.{{end}} Pick a name and a password to get started.</p>
{{if .Err}}<div class="err">{{.Err}}</div>{{end}}
<form method="post" class="stack" autocomplete="on">
<input type="hidden" name="action" value="create">
<label>Your name<input type="text" name="display" value="{{.Display}}" maxlength="80" required autofocus autocomplete="name"></label>
<label>User name (for logging in)<input type="text" name="user" value="{{.User}}" maxlength="64" pattern="[A-Za-z0-9_.@\-]+" autocapitalize="none" autocomplete="username" required></label>
<label>Password<input type="password" name="password" minlength="8" autocomplete="new-password" required></label>
<label>Repeat password<input type="password" name="repeat" minlength="8" autocomplete="new-password" required></label>
<button class="btn" type="submit">Join the chat</button>
</form>
<p class="muted" style="margin-top:14px">Already have an account? <a href="{{.Login}}">Log in</a> and open the link again.</p>
{{end}}
</div>`))

type joinPage struct {
	Bad                 bool
	Joined              bool
	Server, Room, By    string
	LoggedIn, CSRF, Err string
	Display, User       string
	Login               string
}

func (m *Module) serveJoin(w http.ResponseWriter, r *http.Request, token string) {
	w.Header().Set("Cache-Control", "no-store")
	p := m.lookupInvite(token)
	sess := m.h.Session(r)
	page := joinPage{Server: m.h.ServerName(), Login: m.h.URL("/login") + "?redirect_url=" + url.QueryEscape(r.URL.RequestURI())}
	render := func(status int) {
		var b strings.Builder
		joinTmpl.Execute(&b, page)
		m.h.RenderPage(w, sess, status, server.Page{Title: "Join", Body: pageHTML(b.String()), NoReferrer: true})
	}
	if p == nil {
		page.Bad = true
		render(http.StatusNotFound)
		return
	}
	page.Room, page.By = p.roomName, p.createdBy
	appURL := m.h.URL(appPath)
	if p.room != 0 {
		appURL += "#room=" + strconv.FormatInt(p.room, 10)
	}
	if sess != nil {
		page.LoggedIn, page.CSRF = sess.User.DisplayName, sess.CSRF
		if r.Method == http.MethodPost && r.FormValue("action") == "join" && sess.CheckCSRF(r) {
			if !m.claim(p, sess.User.ID) {
				page.Bad = true
				render(http.StatusGone)
				return
			}
			m.joinRoom(p.room, sess.User.ID)
			http.Redirect(w, r, appURL, http.StatusSeeOther)
			return
		}
		render(http.StatusOK)
		return
	}
	if r.Method != http.MethodPost {
		render(http.StatusOK)
		return
	}
	page.Display = oneLine(r.FormValue("display"), maxName)
	page.User = strings.TrimSpace(r.FormValue("user"))
	pw := r.FormValue("password")
	switch {
	case page.Display == "":
		page.Err = "Please enter your name."
	case len(pw) < 8:
		page.Err = "The password needs at least 8 characters."
	case pw != r.FormValue("repeat"):
		page.Err = "The passwords are not the same."
	}
	if page.Err != "" {
		render(http.StatusBadRequest)
		return
	}
	if existing, _ := m.h.UserByName(page.User); existing != nil {
		page.Err = "This user name is taken. Please pick another one."
		render(http.StatusConflict)
		return
	}
	// Claim first so that two people cannot use the same link at once.
	if !m.claim(p, 0) {
		page.Bad = true
		render(http.StatusGone)
		return
	}
	u, err := m.h.CreateMember(page.User, pw, page.Display)
	if err != nil {
		m.st.db.Exec(`UPDATE campfire_invites SET used_at=0 WHERE id=?`, p.id)
		page.Err = strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + "."
		render(http.StatusBadRequest)
		return
	}
	m.st.db.Exec(`UPDATE campfire_invites SET used_by=? WHERE id=?`, u.ID, p.id)
	m.joinRoom(p.room, u.ID)
	if err := m.h.StartSession(w, r, u); err != nil {
		http.Redirect(w, r, m.h.URL("/login"), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, appURL, http.StatusSeeOther)
}

func (m *Module) joinRoom(roomID, uid int64) {
	if roomID == 0 {
		return
	}
	room, err := m.st.room(roomID)
	if err != nil || room.Kind != kindClosed {
		return
	}
	if err := m.st.addMembers(room.ID, []int64{uid}); err != nil {
		return
	}
	if updated, err := m.st.room(room.ID); err == nil {
		m.hub.send(updated.Members, "room", updated, nil)
	}
}
