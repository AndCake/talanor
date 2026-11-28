package server

import (
	"database/sql"
	"fmt"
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
<meta name="theme-color" content="#131D31">
<link rel="icon" type="image/svg+xml" href="{{.Prefix}}/index.php/favicon.ico">
<link rel="stylesheet" href="{{.Prefix}}/index.php/core/theme.css">
<script src="{{.Prefix}}/index.php/core/theme.js"></script>
<style>
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--fg)}
input{padding:11px 12px;border-radius:9px;font-size:16px}
.err{padding:10px 12px;border-radius:8px;margin:0 0 4px;font-size:14px}
.small{font-size:13.5px}code{font-family:var(--t-mono);font-size:12.5px;color:var(--fg);background:var(--t-surface-2);border:1px solid var(--line);border-radius:5px;padding:1px 5px}
.ok{width:64px;height:64px;margin:0 auto 12px;display:block}
.ok circle{fill:none;stroke:var(--t-ok);stroke-width:1.5;stroke-dasharray:176;stroke-dashoffset:176;animation:t-draw .8s var(--t-ease) .3s forwards}
.ok path{fill:none;stroke:var(--t-ok);stroke-width:2.5;stroke-linecap:round;stroke-linejoin:round;stroke-dasharray:40;stroke-dashoffset:40;animation:t-draw .45s var(--t-ease) .95s forwards;filter:drop-shadow(0 0 6px color-mix(in srgb,var(--t-ok) 60%,transparent))}
@keyframes t-draw{to{stroke-dashoffset:0}}
.center{text-align:center}
</style></head><body class="t-page"><div class="t-solo">
<div class="t-solo-top"><button type="button" class="t-theme" data-theme-toggle aria-label="Theme"></button></div>
` + emblemHTML + `<div class="t-wordmark">{{.Name}}</div>
<div class="t-glass">
{{if .Done}}
<svg class="ok" viewBox="0 0 64 64" aria-hidden="true"><circle cx="32" cy="32" r="28"/><path d="M21 33l7.5 7.5L44 25"/></svg>
<h1 class="center">Account connected</h1>
<p class="center">{{.Client}} is now connected to your account. You can close this window.</p>
{{else if .Code}}
<h1>Two-factor authentication</h1>
<p>Enter the 6-digit code from your authenticator app, or one of your backup codes.</p>
{{if .Error}}<div class="err">{{.Error}}</div>{{end}}
<form method="post" action="{{.Action}}">
<input type="hidden" name="challenge" value="{{.Challenge}}"><input type="hidden" name="client" value="{{.Client}}">
<label for="code">Code</label>
<input id="code" name="code" inputmode="numeric" autocomplete="one-time-code" autocapitalize="none" autocorrect="off" required autofocus>
<button class="btn" type="submit">Verify</button>
</form>
{{else if .Grant}}
<h1>Connect a device?</h1>
<p><strong>{{.Client}}</strong> wants access to your account <strong>{{.User}}</strong>.</p>
<p class="small">The login was started {{if .IP}}from the address <code>{{.IP}}</code> {{end}}at {{.Time}}.{{if .MyIP}} Your browser's address is <code>{{.MyIP}}</code>.{{end}}</p>
<p class="small">Only continue if you started this login yourself, in an app on your device. If someone sent you this link, close this page.</p>
<form method="post" action="{{.Action}}">
<input type="hidden" name="challenge" value="{{.Challenge}}"><input type="hidden" name="grant" value="1">
<button class="btn" type="submit">Grant access</button>
</form>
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
<button class="btn" type="submit">Log in and grant access</button>
</form>
{{else}}
<h1>{{.Name}}</h1>
<p>{{.Message}}</p>
{{end}}
</div><p class="t-solo-foot">{{if ne .Name "Talanor"}}Powered by Talanor{{else}}Your space, your data{{end}}</p></div></body></html>`))

type pageData struct {
	Name, Prefix, Client, Action, Error, User, Message string
	Challenge, IP, MyIP, Time                          string
	Form, Done, Code, Grant                            bool
}

func (s *Server) renderPage(w http.ResponseWriter, status int, d pageData) {
	d.Name, d.Prefix = s.name(), s.prefix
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

const maxPendingFlows = 2000

func (s *Server) handleLoginV2Start(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Anyone may start a login: limit how many a client can open.
	key := s.clientKey(r)
	s.flowStarts.add(key, 1)
	if s.flowStarts.score(key) > 30 {
		w.Header().Set("Retry-After", "900")
		http.Error(w, "Too many login attempts. Please try again later.", http.StatusTooManyRequests)
		return
	}
	var pending int
	s.db.QueryRow(`SELECT COUNT(*) FROM login_flows WHERE created>=?`, time.Now().Add(-loginFlowTTL).Unix()).Scan(&pending)
	if pending >= maxPendingFlows {
		http.Error(w, "Too many logins in progress. Please try again later.", http.StatusServiceUnavailable)
		return
	}
	poll := randString(128, alnum)
	login := randString(64, alnum)
	if _, err := s.db.Exec(`INSERT INTO login_flows(poll_token, login_token, client_name, created, client_ip) VALUES(?,?,?,?,?)`,
		poll, login, clientName(r), time.Now().Unix(), s.clientIP(r).String()); err != nil {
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

// loginError renders the message for a failed password / code check.
func loginError(err error) (int, string) {
	switch err {
	case errThrottled:
		return http.StatusTooManyRequests, "Too many failed attempts. Please wait a while and try again."
	case errBadCode:
		return http.StatusUnauthorized, "The code is wrong. Please try again."
	case errLoginExpired:
		return http.StatusUnauthorized, "The login expired. Please log in again."
	case errLimited:
		return http.StatusForbidden, "This account can only be used in the browser, not to connect apps."
	}
	return http.StatusUnauthorized, "Wrong username or password."
}

func (s *Server) handleLoginV2Flow(w http.ResponseWriter, r *http.Request, token string) {
	token = strings.TrimSuffix(strings.TrimSuffix(token, "/"), "/grant")
	var client, clientIP string
	var created int64
	var done sql.NullString
	err := s.db.QueryRow(`SELECT client_name, app_password, created, client_ip FROM login_flows WHERE login_token=? AND created>=?`,
		token, time.Now().Add(-loginFlowTTL).Unix()).Scan(&client, &done, &created, &clientIP)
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
	grantPage := func(ch string, u *User) {
		d := pageData{Grant: true, Client: client, Action: action, Challenge: ch, User: u.Username, IP: clientIP,
			Time: time.Unix(created, 0).Format("2006-01-02 15:04:05 MST")}
		if my := s.clientIP(r).String(); my != clientIP {
			d.MyIP = my
		}
		s.renderPage(w, http.StatusOK, d)
	}

	if ch := r.FormValue("challenge"); ch != "" {
		p := s.logins.get(ch, "v2")
		if p == nil || p.flow != token {
			s.renderPage(w, http.StatusUnauthorized, pageData{Form: true, Client: client, Action: action, Error: "The login expired. Please log in again."})
			return
		}
		var u *User
		if p.needCode {
			p, u, err = s.verifyPendingCode(r, ch, "v2", r.FormValue("code"))
			if err != nil {
				status, msg := loginError(err)
				if p == nil {
					s.renderPage(w, status, pageData{Form: true, Client: client, Action: action, Error: msg})
				} else {
					s.renderPage(w, status, pageData{Code: true, Client: client, Action: action, Challenge: ch, Error: msg})
				}
				return
			}
			grantPage(ch, u)
			return
		}
		if u, err = s.userByID(p.userID); err != nil {
			s.renderPage(w, http.StatusUnauthorized, pageData{Form: true, Client: client, Action: action, Error: "The login expired. Please log in again."})
			return
		}
		if r.FormValue("grant") != "1" {
			grantPage(ch, u)
			return
		}
		s.logins.remove(ch)
		appPass, err := s.createAppPassword(u, client)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		s.db.Exec(`UPDATE login_flows SET login_name=?, app_password=?, server=? WHERE login_token=?`,
			u.Username, appPass, s.baseURL(r), token)
		s.notifyNewDevice(u, client, clientIP)
		s.renderPage(w, http.StatusOK, pageData{Done: true, Client: client})
		return
	}

	user := strings.TrimSpace(r.FormValue("user"))
	ai, err := s.checkCredentials(r, user, r.FormValue("password"), false)
	if err != nil {
		status, msg := loginError(err)
		s.renderPage(w, status, pageData{Form: true, Client: client, Action: action, User: user, Error: msg})
		return
	}
	needCode := s.totpEnabled(ai.user.ID)
	ch := s.logins.add(&pendingLogin{userID: ai.user.ID, kind: "v2", flow: token, needCode: needCode})
	if needCode {
		s.renderPage(w, http.StatusOK, pageData{Code: true, Client: client, Action: action, Challenge: ch})
		return
	}
	grantPage(ch, ai.user)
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
	var u *User
	if ch := r.FormValue("challenge"); ch != "" {
		p, user, err := s.verifyPendingCode(r, ch, "v1", r.FormValue("code"))
		if err != nil {
			status, msg := loginError(err)
			if p == nil {
				s.renderPage(w, status, pageData{Form: true, Client: client, Action: action, Error: msg})
			} else {
				s.renderPage(w, status, pageData{Code: true, Client: p.client, Action: action, Challenge: ch, Error: msg})
			}
			return
		}
		s.logins.remove(ch)
		u, client = user, p.client
	} else {
		user := strings.TrimSpace(r.FormValue("user"))
		ai, err := s.checkCredentials(r, user, r.FormValue("password"), false)
		if err != nil {
			status, msg := loginError(err)
			s.renderPage(w, status, pageData{Form: true, Client: client, Action: action, User: user, Error: msg})
			return
		}
		if s.totpEnabled(ai.user.ID) {
			ch := s.logins.add(&pendingLogin{userID: ai.user.ID, kind: "v1", client: client, needCode: true})
			s.renderPage(w, http.StatusOK, pageData{Code: true, Client: client, Action: action, Challenge: ch})
			return
		}
		u = ai.user
	}
	appPass, err := s.createAppPassword(u, client)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.notifyNewDevice(u, client, s.clientIP(r).String())
	target := "nc://login/server:" + s.baseURL(r) + "&user:" + url.QueryEscape(u.Username) + "&password:" + url.QueryEscape(appPass)
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusSeeOther)
}

// notifyNewDevice emails the user when a device was connected (if email
// is configured and the user has an address).
func (s *Server) notifyNewDevice(u *User, client, ip string) {
	if !s.smtp().enabled() || u.Email == "" {
		return
	}
	where := ""
	if ip != "" {
		where = " from the address " + ip
	}
	manage := "the account page"
	if s.configuredBaseURL() != "" {
		manage = s.configuredBaseURL() + "/index.php/settings/user"
	}
	body := fmt.Sprintf("Hello %s,\n\na new device was connected to your account %q on %s:\n\n  %s\n  %s%s\n\n"+
		"If this was you, there is nothing to do. Otherwise revoke the device on %s and change your password.\n",
		u.DisplayName, u.Username, s.name(), client, time.Now().Format("2006-01-02 15:04 MST"), where, manage)
	go func() {
		if err := s.sendMail(u.Email, s.name()+": new device connected", body); err != nil {
			s.log.Printf("device notification to %s failed: %v", u.Username, err)
		}
	}()
}
