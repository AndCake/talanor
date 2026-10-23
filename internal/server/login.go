package server

import (
	"database/sql"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const loginFlowTTL = 20 * time.Minute

var pageTmpl = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Name}}</title>
<style>
:root{--c:#0082c9}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;
font-family:system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;background:linear-gradient(135deg,#0082c9,#1cafff);color:#222}
.card{background:#fff;border-radius:14px;padding:32px 28px;width:min(380px,calc(100vw - 32px));box-shadow:0 10px 40px rgba(0,0,0,.2)}
h1{margin:0 0 6px;font-size:22px}
p{color:#555;line-height:1.45;margin:0 0 18px}
label{display:block;font-size:14px;margin:12px 0 4px;color:#444}
input{width:100%;padding:11px 12px;border:1px solid #ccc;border-radius:8px;font-size:16px}
input:focus{outline:2px solid var(--c);border-color:transparent}
button{margin-top:20px;width:100%;padding:12px;border:0;border-radius:8px;background:var(--c);color:#fff;font-size:16px;font-weight:600;cursor:pointer}
.err{background:#fde8e8;color:#9b1c1c;padding:10px 12px;border-radius:8px;margin-bottom:12px;font-size:14px}
.ok{font-size:48px;text-align:center;color:#2e7d32;margin-bottom:6px}
</style></head><body><div class="card">
{{if .Done}}
<div class="ok">&#10003;</div>
<h1>Account connected</h1>
<p>{{.Client}} is now connected to your account. You can close this window.</p>
{{else if .Form}}
<h1>{{.Name}}</h1>
<p>{{if .Client}}<strong>{{.Client}}</strong> wants to access your account.{{else}}Log in to connect your device.{{end}}</p>
{{if .Error}}<div class="err">{{.Error}}</div>{{end}}
<form method="post" action="{{.Action}}">
<input type="hidden" name="client" value="{{.Client}}">
<label for="user">Username</label>
<input id="user" name="user" autocomplete="username" autocapitalize="none" autocorrect="off" value="{{.User}}" required autofocus>
<label for="password">Password</label>
<input id="password" name="password" type="password" autocomplete="current-password" required>
<button type="submit">Log in and grant access</button>
</form>
{{else}}
<h1>{{.Name}}</h1>
<p>{{.Message}}</p>
{{end}}
</div></body></html>`))

type pageData struct {
	Name, Client, Action, Error, User, Message string
	Form, Done                                 bool
}

func (s *Server) renderPage(w http.ResponseWriter, status int, d pageData) {
	d.Name = s.cfg.Name
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.WriteHeader(status)
	pageTmpl.Execute(w, d)
}

func (s *Server) handleLanding(w http.ResponseWriter, r *http.Request) {
	s.renderPage(w, http.StatusOK, pageData{Message: "This server can be used with the Nextcloud apps for files, notes, contacts and calendars. Enter this address in the app to log in."})
}

func clientName(r *http.Request) string {
	ua := r.UserAgent()
	switch {
	case strings.Contains(ua, "Nextcloud-android") || strings.Contains(ua, "Nextcloud-Android"):
		return "Nextcloud Android app"
	case strings.Contains(ua, "Nextcloud-iOS"):
		return "Nextcloud iOS app"
	case strings.Contains(ua, "Notes"):
		return "Nextcloud Notes"
	case ua == "":
		return "Unknown client"
	}
	if len(ua) > 80 {
		ua = ua[:80]
	}
	return ua
}

// --- Login flow v2 ---

func (s *Server) handleLoginV2Start(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	poll := randString(128, alnum)
	login := randString(64, alnum)
	if _, err := s.db.Exec(`INSERT INTO login_flows(poll_token, login_token, client_name, created) VALUES(?,?,?,?)`,
		poll, login, clientName(r), time.Now().Unix()); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	base := s.baseURL(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"poll":  map[string]any{"token": poll, "endpoint": base + "/index.php/login/v2/poll"},
		"login": base + "/index.php/login/v2/flow/" + login,
	})
}

func (s *Server) handleLoginV2Poll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.FormValue("token")
	var loginName, appPassword, server sql.NullString
	err := s.db.QueryRow(`SELECT login_name, app_password, server FROM login_flows WHERE poll_token=? AND created>=?`,
		token, time.Now().Add(-loginFlowTTL).Unix()).Scan(&loginName, &appPassword, &server)
	if err != nil || !appPassword.Valid {
		writeJSON(w, http.StatusNotFound, []any{})
		return
	}
	s.db.Exec(`DELETE FROM login_flows WHERE poll_token=?`, token)
	writeJSON(w, http.StatusOK, map[string]any{
		"server":      server.String,
		"loginName":   loginName.String,
		"appPassword": appPassword.String,
	})
}

func (s *Server) handleLoginV2Flow(w http.ResponseWriter, r *http.Request, token string) {
	token = strings.TrimSuffix(strings.TrimSuffix(token, "/"), "/grant")
	var client string
	var done sql.NullString
	err := s.db.QueryRow(`SELECT client_name, app_password FROM login_flows WHERE login_token=? AND created>=?`,
		token, time.Now().Add(-loginFlowTTL).Unix()).Scan(&client, &done)
	if err != nil {
		s.renderPage(w, http.StatusNotFound, pageData{Message: "This login link is invalid or has expired. Please start the login again from your app."})
		return
	}
	if done.Valid {
		s.renderPage(w, http.StatusOK, pageData{Done: true, Client: client})
		return
	}
	action := s.prefix + "/index.php/login/v2/flow/" + token
	if r.Method != http.MethodPost {
		s.renderPage(w, http.StatusOK, pageData{Form: true, Client: client, Action: action})
		return
	}
	user := strings.TrimSpace(r.FormValue("user"))
	ai, ok := s.checkCredentials(user, r.FormValue("password"), false)
	if !ok {
		time.Sleep(time.Second)
		s.renderPage(w, http.StatusUnauthorized, pageData{Form: true, Client: client, Action: action, User: user, Error: "Wrong username or password."})
		return
	}
	appPass, err := s.createAppPassword(ai.user, client)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.db.Exec(`UPDATE login_flows SET login_name=?, app_password=?, server=? WHERE login_token=?`,
		ai.user.Username, appPass, s.baseURL(r), token)
	s.renderPage(w, http.StatusOK, pageData{Done: true, Client: client})
}

// --- Login flow v1 (web view, redirects to nc://login/...) ---

func (s *Server) handleLoginV1(w http.ResponseWriter, r *http.Request) {
	action := s.prefix + "/index.php/login/flow"
	if r.Method != http.MethodPost {
		s.renderPage(w, http.StatusOK, pageData{Form: true, Client: clientName(r), Action: action})
		return
	}
	client := r.FormValue("client")
	if client == "" {
		client = clientName(r)
	}
	user := strings.TrimSpace(r.FormValue("user"))
	ai, ok := s.checkCredentials(user, r.FormValue("password"), false)
	if !ok {
		time.Sleep(time.Second)
		s.renderPage(w, http.StatusUnauthorized, pageData{Form: true, Client: client, Action: action, User: user, Error: "Wrong username or password."})
		return
	}
	appPass, err := s.createAppPassword(ai.user, client)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	target := "nc://login/server:" + s.baseURL(r) + "&user:" + url.QueryEscape(ai.user.Username) + "&password:" + url.QueryEscape(appPass)
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusSeeOther)
}
