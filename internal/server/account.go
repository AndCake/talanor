package server

import (
	"crypto/tls"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Account management: password reset links (by email or from the admin
// CLI), and the account page (name, email, login password, devices).

const (
	resetLinkTTLEmail = time.Hour
	resetLinkTTLAdmin = 7 * 24 * time.Hour
	minLoginPassword  = 8
)

// SMTPConfig enables password reset emails when Host is set.
type SMTPConfig struct {
	Host     string
	Port     int // 465 = implicit TLS, otherwise STARTTLS when offered
	User     string
	Password string
	From     string
}

func (c SMTPConfig) enabled() bool { return c.Host != "" && c.From != "" }

func (s *Server) sendMail(to, subject, body string) error {
	c := s.smtp()
	if !c.enabled() {
		return errors.New("email is not configured")
	}
	msg := "From: " + c.From + "\r\nTo: " + to + "\r\nSubject: " + subject +
		"\r\nDate: " + time.Now().Format(time.RFC1123Z) +
		"\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" +
		strings.ReplaceAll(body, "\n", "\r\n")
	from := c.From
	if a, err := parseAddress(c.From); err == nil {
		from = a
	}
	return s.sendRaw(from, []string{to}, []byte(msg))
}

// sendRaw hands a complete message (CRLF line endings) to the configured
// SMTP server (smarthost) for the given envelope sender and recipients.
// When some recipients are refused, the message still goes to the others
// and the error is a *RcptError listing the refused ones.
func (s *Server) sendRaw(envFrom string, rcpts []string, msg []byte) error {
	c := s.smtp()
	if !c.enabled() {
		return errors.New("email is not configured")
	}
	if len(rcpts) == 0 {
		return errors.New("no recipients")
	}
	port := c.Port
	if port == 0 {
		port = 587
	}
	addr := net.JoinHostPort(c.Host, strconv.Itoa(port))
	tlsConf := &tls.Config{ServerName: c.Host}
	var conn net.Conn
	var err error
	if port == 465 {
		conn, err = tls.DialWithDialer(&net.Dialer{Timeout: 20 * time.Second}, "tcp", addr, tlsConf)
	} else {
		conn, err = net.DialTimeout("tcp", addr, 20*time.Second)
	}
	if err != nil {
		return err
	}
	conn.SetDeadline(time.Now().Add(time.Minute + time.Duration(len(msg)/(32<<10))*time.Second))
	cl, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer cl.Close()
	if port != 465 {
		if ok, _ := cl.Extension("STARTTLS"); ok {
			if err := cl.StartTLS(tlsConf); err != nil {
				return err
			}
		} else if c.User != "" {
			return errors.New("the SMTP server does not offer STARTTLS; refusing to send the password in clear text")
		}
	}
	if c.User != "" {
		if err := cl.Auth(smtp.PlainAuth("", c.User, c.Password, c.Host)); err != nil {
			return err
		}
	}
	if err := cl.Mail(envFrom); err != nil {
		return err
	}
	refused := &RcptError{}
	ok := 0
	for _, to := range rcpts {
		if err := cl.Rcpt(to); err != nil {
			refused.Rcpts = append(refused.Rcpts, to)
			refused.Errs = append(refused.Errs, err)
			continue
		}
		ok++
	}
	if ok == 0 {
		return refused
	}
	wc, err := cl.Data()
	if err != nil {
		return err
	}
	if _, err := wc.Write(msg); err != nil {
		return err
	}
	if err := wc.Close(); err != nil {
		return err
	}
	cl.Quit()
	if len(refused.Rcpts) > 0 {
		return refused
	}
	return nil
}

// RcptError lists the recipients the SMTP server refused.
type RcptError struct {
	Rcpts []string
	Errs  []error
}

func (e *RcptError) Error() string {
	parts := make([]string, len(e.Rcpts))
	for i, r := range e.Rcpts {
		parts[i] = r + ": " + e.Errs[i].Error()
	}
	return "recipients refused: " + strings.Join(parts, "; ")
}

func parseAddress(s string) (string, error) {
	if i := strings.LastIndexByte(s, '<'); i >= 0 {
		if j := strings.IndexByte(s[i:], '>'); j > 0 {
			return s[i+1 : i+j], nil
		}
	}
	if strings.Contains(s, "@") {
		return strings.TrimSpace(s), nil
	}
	return "", errors.New("invalid address")
}

// --- reset tokens ---

func (s *Server) createResetToken(u *User, ttl time.Duration) (string, error) {
	token := randString(48, alnum)
	_, err := s.db.Exec(`INSERT INTO password_resets(token_hash, user_id, created, expires) VALUES(?,?,?,?)`,
		sha256Hex(token), u.ID, time.Now().Unix(), time.Now().Add(ttl).Unix())
	return token, err
}

// ResetLink creates a password reset link for the admin CLI. base is the
// public server URL (may be empty, then only the path is returned).
func (s *Server) ResetLink(username, base string) (string, error) {
	u, err := s.UserByName(username)
	if err != nil {
		return "", err
	}
	token, err := s.createResetToken(u, resetLinkTTLAdmin)
	if err != nil {
		return "", err
	}
	if base == "" {
		// The configured address already contains the path prefix.
		return s.configuredBaseURL() + "/index.php/login/reset/" + token, nil
	}
	return strings.TrimRight(base, "/") + s.prefix + "/index.php/login/reset/" + token, nil
}

func (s *Server) userForResetToken(token string) *User {
	var uid int64
	if err := s.db.QueryRow(`SELECT user_id FROM password_resets WHERE token_hash=? AND expires>?`,
		sha256Hex(token), time.Now().Unix()).Scan(&uid); err != nil {
		return nil
	}
	u, err := s.userByID(uid)
	if err != nil {
		return nil
	}
	return u
}

func validLoginPassword(pw string) error {
	if utf8.RuneCountInString(pw) < minLoginPassword {
		return fmt.Errorf("the password must have at least %d characters", minLoginPassword)
	}
	return nil
}

// --- templates ---

var accountTmpl = template.Must(template.Must(webTmpl.Clone()).Parse(`
{{define "forgot"}}{{template "top" .}}
<div class="card" style="max-width:420px;margin:40px auto">
<h1>Reset password</h1>
{{if .Sent}}
<p>If an account with this name or email address exists and has an email address, a reset link has been sent. It is valid for one hour.</p>
<p><a href="{{.Prefix}}/index.php/login">Back to login</a></p>
{{else if not .MailEnabled}}
<p>This server cannot send emails. Please ask your administrator for a password reset link.</p>
<p class="muted">Administrators create one in Administration → Users.</p>
<p><a href="{{.Prefix}}/index.php/login">Back to login</a></p>
{{else}}
<p class="muted">Enter your username or email address. You will get a link to choose a new password.</p>
<form method="post" class="stack" action="{{.Prefix}}/index.php/login/forgot">
<label>Username or email<input type="text" name="user" autocapitalize="none" required autofocus></label>
<button class="btn" type="submit">Send reset link</button>
</form>
<p><a href="{{.Prefix}}/index.php/login">Back to login</a></p>
{{end}}
</div>
{{template "bottom" .}}{{end}}

{{define "reset"}}{{template "top" .}}
<div class="card" style="max-width:420px;margin:40px auto">
<h1>Choose a new password</h1>
{{if .ResetUser}}
<p class="muted">For account <b>{{.ResetUser}}</b>.</p>
<form method="post" class="stack" action="{{.Action}}">
<label>New password<input type="password" name="new" autocomplete="new-password" minlength="8" required autofocus></label>
<label>Repeat new password<input type="password" name="repeat" autocomplete="new-password" minlength="8" required></label>
<label><input type="checkbox" name="logout_all" value="1" checked> Log out all devices and browsers (recommended if someone else may know your password; apps have to log in again)</label>
<button class="btn" type="submit">Set password</button>
</form>
{{else}}
<p>This reset link is invalid or has expired.</p>
<p><a href="{{.Prefix}}/index.php/login/forgot">Request a new link</a></p>
{{end}}
</div>
{{template "bottom" .}}{{end}}

{{define "account"}}{{template "top" .}}
<div class="card" style="max-width:520px"><h2>Profile</h2>
<form method="post" class="stack" action="{{.Prefix}}/index.php/settings/user">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="profile">
<label>Display name<input type="text" name="display" value="{{.User.DisplayName}}" required></label>
<label>Email (used for password resets, device notifications and calendar invitations)<input type="text" name="email" value="{{.User.Email}}" autocomplete="email"></label>
<button class="btn" type="submit">Save</button>
</form></div>
<div class="card" style="max-width:520px"><h2>Change password</h2>
<p class="muted">Devices connected with the app login (app passwords) stay connected unless you log them out below. Apps you set up with your account password directly, like DAVx⁵ or the Murena account, need the new password.</p>
<form method="post" class="stack" action="{{.Prefix}}/index.php/settings/user">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="password">
<label>Current password<input type="password" name="old" autocomplete="current-password" required></label>
<label>New password<input type="password" name="new" autocomplete="new-password" minlength="8" required></label>
<label>Repeat new password<input type="password" name="repeat" autocomplete="new-password" minlength="8" required></label>
<label><input type="checkbox" name="logout_all" value="1"> Also log out all devices and other browsers (recommended if someone else may know your password)</label>
<button class="btn" type="submit">Change password</button>
</form></div>

<div class="card" style="max-width:620px" id="2fa"><h2>Two-factor authentication</h2>
{{if .BackupCodes}}
<p><b>Your backup codes.</b> Store them somewhere safe: each code can be used once instead of a code from the app, e.g. when you lose your phone. They are shown only now.</p>
<pre style="font-size:15px;columns:2;background:var(--bg);padding:12px;border-radius:8px">{{range .BackupCodes}}{{.}}
{{end}}</pre>
{{end}}
{{if .TOTPEnabled}}
<p>Two-factor authentication is <b>on</b>. Logging in on the web and connecting a new app ask for a code from your authenticator app. {{.BackupLeft}} backup codes left.</p>
<p class="muted">Apps that use HTTP basic auth (like DAVx⁵) must use an app password (see below); the account password alone no longer works for them.</p>
<details><summary>New backup codes or turn off</summary>
<form method="post" class="stack" action="{{.Prefix}}/index.php/settings/user#2fa" style="margin-top:10px">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<label>Current password<input type="password" name="password" autocomplete="current-password" required></label>
<label>Code from the app (or a backup code)<input type="text" name="code" inputmode="numeric" autocomplete="one-time-code" required></label>
<div class="row"><button class="btn light" name="action" value="totp-backup">Create new backup codes</button>
<button class="btn danger" name="action" value="totp-disable">Turn off two-factor authentication</button></div>
</form></details>
{{else if .TOTPSecret}}
<p>1. Scan this code with an authenticator app (e.g. Aegis, FreeOTP, Google Authenticator, 1Password), or enter the key by hand.</p>
{{if .TOTPQR}}<p><img src="{{.TOTPQR}}" alt="QR code for the authenticator app" width="200" height="200" style="image-rendering:pixelated;background:#fff;padding:6px;border-radius:8px"></p>{{end}}
<p class="muted">Key: <code style="font-size:14px">{{.TOTPSecret}}</code> · <a href="{{.TOTPURI}}">open in an app on this device</a></p>
{{if .BasicPWUsed}}<div class="err">An app logged in with your account password on {{date .BasicPWUsed}} (for example DAVx⁵ or the Murena account). With two-factor authentication on, it stops working: create an app password below and use it in that app instead.</div>{{end}}
<p>2. Enter the 6-digit code the app shows, and your password.</p>
<form method="post" class="stack" action="{{.Prefix}}/index.php/settings/user#2fa">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="totp-enable">
<label>Code<input type="text" name="code" inputmode="numeric" autocomplete="one-time-code" required></label>
<label>Current password<input type="password" name="password" autocomplete="current-password" required></label>
<button class="btn" type="submit">Turn on</button>
</form>
{{else}}
<p class="muted">Protect your account with a second step: after the password, logins ask for a code from an authenticator app on your phone. Connected apps keep working.</p>
<form method="post" action="{{.Prefix}}/index.php/settings/user#2fa">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="totp-start">
<button class="btn" type="submit">Set up two-factor authentication</button>
</form>
{{end}}
</div>

<div class="card" style="max-width:620px" id="passkeys"><h2>Passkeys</h2>
<p class="muted">Log in without typing your password: with your fingerprint, face or the screen lock of a phone or computer, or a security key. A passkey can't be phished or guessed.</p>
{{if .Passkeys}}<table style="margin-bottom:10px">
{{range .Passkeys}}<tr><td class="n"><b>{{.Name}}</b><div class="muted">Added {{date .Created}}{{if .LastUse}} · last used {{date .LastUse}}{{end}}{{if .Synced}} · synced between devices{{end}}</div>
<details><summary>Rename</summary><form method="post" class="row" action="{{$.Prefix}}/index.php/settings/user#passkeys" style="margin-top:6px"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="passkey-rename"><input type="hidden" name="passkey" value="{{.ID}}"><input type="text" name="name" value="{{.Name}}" maxlength="60" required aria-label="Name"><button class="btn small">Save</button></form></details></td>
<td class="r"><form method="post" action="{{$.Prefix}}/index.php/settings/user#passkeys"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="passkey-delete"><input type="hidden" name="passkey" value="{{.ID}}"><button class="btn small danger">Remove</button></form></td></tr>
{{end}}</table>{{end}}
<form class="stack" id="passkey-add" data-endpoint="{{.Prefix}}/index.php/settings/passkeys" data-csrf="{{.CSRF}}" hidden>
<label>Name (where it is stored)<input type="text" name="name" maxlength="60" placeholder="e.g. iPhone, YubiKey, Bitwarden" required></label>
<label>Current password<input type="password" name="password" autocomplete="current-password" required></label>
<button class="btn" type="submit">Add a passkey</button>
<p class="err" hidden></p>
</form>
<p class="muted" id="passkey-unsupported">Passkeys need a browser that supports them and the server opened over HTTPS with its domain name.</p>
</div>
<script type="module" src="{{.Prefix}}/index.php/core/passkey.mjs"></script>

<div class="card" id="devices"><h2>Devices</h2>
<p class="muted">Apps that logged in with the login page get their own app password. Revoke a device to log it out.</p>
{{if .NewAppPassword}}<div class="msg">App password for <b>{{.NewAppName}}</b> — enter it in the app together with the user name <b>{{.User.Username}}</b>. It is shown only now:<br><code style="font-size:15px;user-select:all">{{.NewAppPassword}}</code></div>{{end}}
<table>
{{range .Devices}}
<tr><td class="n"><b>{{.Name}}</b><div class="muted">Added {{date .Created}}{{if .LastUsed}} · last used {{date .LastUsed}}{{end}}</div></td>
<td class="r"><form method="post" action="{{$.Prefix}}/index.php/settings/user#devices"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="revoke"><input type="hidden" name="id" value="{{.ID}}"><button class="btn small danger">Revoke</button></form></td></tr>
{{else}}<tr><td class="muted">No connected devices.</td></tr>{{end}}
</table>
{{if not .User.Limited}}<details style="margin-top:12px"><summary>Create an app password (for apps without the login page, like DAVx⁵ with "user name and password")</summary>
<form method="post" class="stack" action="{{.Prefix}}/index.php/settings/user#devices" style="margin-top:10px">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="apppw-create">
<label>Name of the app or device<input type="text" name="name" maxlength="100" required></label>
<label>Current password<input type="password" name="password" autocomplete="current-password" required></label>
<button class="btn" type="submit">Create app password</button>
</form></details>{{end}}
<details style="margin-top:12px"><summary>Log out everywhere</summary>
<p class="muted">Logs out all apps and devices (they have to log in again), Bitwarden clients and all other browsers.</p>
<form method="post" action="{{.Prefix}}/index.php/settings/user#devices">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="logout-all">
<button class="btn danger" type="submit">Log out all devices</button>
</form></details>
</div>
{{template "bottom" .}}{{end}}
`))

type device struct {
	ID                int64
	Name              string
	Created, LastUsed int64
}

type accountPage struct {
	webPage
	MailEnabled, Sent bool
	ResetUser, Action string
	Devices           []device
	// two-factor authentication
	TOTPEnabled                bool
	TOTPSecret                 string
	TOTPQR, TOTPURI            template.URL // data: and otpauth: URLs generated here
	BackupCodes                []string
	BackupLeft                 int
	BasicPWUsed                int64
	NewAppPassword, NewAppName string
	Passkeys                   []passkeyInfo
}

func (s *Server) renderAccount(w http.ResponseWriter, status int, name string, p accountPage) {
	p.Server = s.name()
	p.Prefix = s.prefix
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	if err := accountTmpl.ExecuteTemplate(w, name, p); err != nil {
		s.log.Printf("template %s: %v", name, err)
	}
}

// --- handlers ---

// handleForgot serves /index.php/login/forgot.
func (s *Server) handleForgot(w http.ResponseWriter, r *http.Request) {
	// Reset links are only emailed with a configured server address: one
	// derived from the request could be pointed at another site.
	page := accountPage{webPage: webPage{Title: "Reset password"}, MailEnabled: s.smtp().enabled() && s.configuredBaseURL() != ""}
	if r.Method != http.MethodPost || !page.MailEnabled {
		s.renderAccount(w, http.StatusOK, "forgot", page)
		return
	}
	login := strings.TrimSpace(r.FormValue("user"))
	page.Sent = true
	u, err := s.UserByName(login)
	if err != nil {
		u, err = scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE email=? COLLATE NOCASE AND email != ''`, login))
	}
	if err != nil || u.Email == "" {
		time.Sleep(500 * time.Millisecond) // don't reveal whether the account exists
		s.renderAccount(w, http.StatusOK, "forgot", page)
		return
	}
	// At most one email every 5 minutes per account.
	var recent int
	s.db.QueryRow(`SELECT COUNT(*) FROM password_resets WHERE user_id=? AND created>?`, u.ID, time.Now().Add(-5*time.Minute).Unix()).Scan(&recent)
	if recent == 0 {
		token, err := s.createResetToken(u, resetLinkTTLEmail)
		if err == nil {
			link := s.configuredBaseURL() + "/index.php/login/reset/" + token
			body := fmt.Sprintf("Hello %s,\n\nsomeone (hopefully you) asked to reset the password of your account %q on %s.\n\n"+
				"Open this link to choose a new password (valid for one hour):\n%s\n\nIf you did not ask for this, you can ignore this email.\n",
				u.DisplayName, u.Username, s.name(), link)
			go func() {
				if err := s.sendMail(u.Email, s.name()+": reset your password", body); err != nil {
					s.log.Printf("password reset mail to %s failed: %v", u.Username, err)
				}
			}()
		}
	}
	s.renderAccount(w, http.StatusOK, "forgot", page)
}

// handleReset serves /index.php/login/reset/<token>.
func (s *Server) handleReset(w http.ResponseWriter, r *http.Request, token string) {
	token = strings.Trim(token, "/")
	u := s.userForResetToken(token)
	page := accountPage{webPage: webPage{Title: "Reset password"}, Action: s.prefix + "/index.php/login/reset/" + url.PathEscape(token)}
	if u == nil {
		s.renderAccount(w, http.StatusNotFound, "reset", page)
		return
	}
	page.ResetUser = u.Username
	if r.Method != http.MethodPost {
		s.renderAccount(w, http.StatusOK, "reset", page)
		return
	}
	newPw := r.FormValue("new")
	if newPw != r.FormValue("repeat") {
		page.Err = "The passwords do not match."
	} else if err := validLoginPassword(newPw); err != nil {
		page.Err = strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + "."
	}
	if page.Err != "" {
		s.renderAccount(w, http.StatusBadRequest, "reset", page)
		return
	}
	if err := s.SetPassword(u.Username, newPw); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.db.Exec(`DELETE FROM password_resets WHERE user_id=?`, u.ID)
	s.db.Exec(`DELETE FROM web_sessions WHERE user_id=?`, u.ID)
	if r.FormValue("logout_all") != "" {
		s.logoutEverywhere(u.ID, "")
	}
	http.Redirect(w, r, s.prefix+"/index.php/login?msg="+url.QueryEscape("Your password was changed. You can log in now."), http.StatusSeeOther)
}

// handleAccount serves /index.php/settings/user.
func (s *Server) handleAccount(w http.ResponseWriter, r *http.Request) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	u := ws.user
	page := accountPage{webPage: s.newWebPage(ws, "Account", "account")}
	status := http.StatusOK
	showSetup := false
	if r.Method == http.MethodPost {
		if !ws.csrfOK(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		cookie := ""
		if c, err := r.Cookie(webCookieName); err == nil {
			cookie = c.Value
		}
		// confirm checks the account password (and with 2FA on, a code).
		confirm := func(pwField string, needCode bool) error {
			if _, err := s.checkCredentials(r, u.Username, r.FormValue(pwField), false); err != nil {
				if err == errThrottled {
					return err
				}
				return errors.New("the current password is wrong")
			}
			if needCode && !s.checkSecondFactor(u.ID, r.FormValue("code")) {
				return errors.New("the code is wrong")
			}
			return nil
		}
		var err error
		switch r.FormValue("action") {
		case "profile":
			display := strings.TrimSpace(r.FormValue("display"))
			email := strings.TrimSpace(r.FormValue("email"))
			if display == "" {
				err = errors.New("the display name must not be empty")
			} else if email != "" && (!strings.Contains(email, "@") || strings.ContainsAny(email, " \r\n<>")) {
				err = errors.New("this is not a valid email address")
			} else if _, err = s.db.Exec(`UPDATE users SET display_name=?, email=? WHERE id=?`, display, email, u.ID); err == nil {
				u.DisplayName, u.Email = display, email
				page.Msg = "Profile saved."
			}
		case "password":
			newPw := r.FormValue("new")
			if err = confirm("old", false); err != nil {
			} else if newPw != r.FormValue("repeat") {
				err = errors.New("the new passwords do not match")
			} else if err = validLoginPassword(newPw); err == nil {
				if err = s.SetPassword(u.Username, newPw); err == nil {
					// Log out other browser sessions.
					s.db.Exec(`DELETE FROM web_sessions WHERE user_id=? AND token_hash != ?`, u.ID, sha256Hex(cookie))
					page.Msg = "Your password was changed."
					if r.FormValue("logout_all") != "" {
						s.logoutEverywhere(u.ID, cookie)
						page.Msg = "Your password was changed and all devices were logged out."
					}
				}
			}
		case "revoke":
			id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
			if _, err = s.db.Exec(`DELETE FROM app_passwords WHERE id=? AND user_id=?`, id, u.ID); err == nil {
				s.clearAuthCache()
				page.Msg = "The device was logged out."
			}
		case "logout-all":
			s.logoutEverywhere(u.ID, cookie)
			page.Msg = "All devices and other browsers were logged out."
		case "apppw-create":
			name := strings.TrimSpace(r.FormValue("name"))
			if name == "" {
				err = errors.New("please enter a name for the app password")
			} else if err = confirm("password", false); err == nil {
				var tok string
				if tok, err = s.createAppPassword(u, name); err == nil {
					page.NewAppPassword, page.NewAppName = tok, name
				}
			}
		case "totp-start":
			if s.totpEnabled(u.ID) {
				err = errors.New("two-factor authentication is already on")
			} else if _, err = s.totpBegin(u.ID); err == nil {
				showSetup = true
			}
		case "totp-enable":
			showSetup = true
			if t, _ := s.totpState(u.ID); t == nil || t.Enabled {
				err = errors.New("please start the setup again")
				showSetup = false
			} else if err = confirm("password", false); err == nil {
				if !s.checkSecondFactor(u.ID, r.FormValue("code")) {
					err = errors.New("the code is wrong; check that the time on your phone is correct")
				} else if page.BackupCodes, err = s.totpEnable(u.ID); err == nil {
					showSetup = false
					page.Msg = "Two-factor authentication is on."
				}
			}
		case "totp-backup":
			if err = confirm("password", true); err == nil {
				if page.BackupCodes, err = s.newBackupCodes(u.ID); err == nil {
					page.Msg = "New backup codes were created; the old ones no longer work."
				}
			}
		case "totp-disable":
			if err = confirm("password", true); err == nil {
				if err = s.DisableTOTP(u.Username); err == nil {
					page.Msg = "Two-factor authentication is off."
				}
			}
		case "passkey-rename", "passkey-delete":
			page.Msg, err = s.passkeyAction(u, r)
		default:
			err = errors.New("unknown action")
		}
		if err != nil {
			if err == errThrottled {
				err = errors.New("too many wrong passwords; please wait a while and try again")
			}
			page.Err = strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + "."
			status = http.StatusBadRequest
		}
	}
	page.Passkeys = s.listPasskeys(u.ID)
	if m := r.URL.Query().Get("msg"); m == "The passkey was added." && page.Msg == "" && page.Err == "" {
		page.Msg = m // after the passkey script's reload (only this fixed text)
	}
	if t, _ := s.totpState(u.ID); t != nil {
		page.TOTPEnabled = t.Enabled
		if !t.Enabled && showSetup {
			page.TOTPSecret = t.Secret
			uri := s.totpURI(u, t.Secret)
			page.TOTPURI = template.URL(uri)
			page.TOTPQR = template.URL(qrDataURI(uri))
		}
		page.BackupLeft = s.backupCodesLeft(u.ID)
	}
	if v, err := strconv.ParseInt(s.userSetting(u.ID, settingBasicPW, "0"), 10, 64); err == nil && time.Since(time.Unix(v, 0)) < 60*24*time.Hour {
		page.BasicPWUsed = v
	}
	rows, err := s.db.Query(`SELECT id, name, created, last_used FROM app_passwords WHERE user_id=? ORDER BY created DESC`, u.ID)
	if err == nil {
		for rows.Next() {
			var d device
			rows.Scan(&d.ID, &d.Name, &d.Created, &d.LastUsed)
			if d.Name == "" {
				d.Name = "Unnamed device"
			}
			page.Devices = append(page.Devices, d)
		}
		rows.Close()
	}
	s.renderAccount(w, status, "account", page)
}
