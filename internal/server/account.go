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
	c := s.cfg.SMTP
	if !c.enabled() {
		return errors.New("email is not configured")
	}
	port := c.Port
	if port == 0 {
		port = 587
	}
	addr := net.JoinHostPort(c.Host, strconv.Itoa(port))
	msg := "From: " + c.From + "\r\nTo: " + to + "\r\nSubject: " + subject +
		"\r\nDate: " + time.Now().Format(time.RFC1123Z) +
		"\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" +
		strings.ReplaceAll(body, "\n", "\r\n")
	from := c.From
	if a, err := parseAddress(c.From); err == nil {
		from = a
	}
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
	conn.SetDeadline(time.Now().Add(time.Minute))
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
	if err := cl.Mail(from); err != nil {
		return err
	}
	if err := cl.Rcpt(to); err != nil {
		return err
	}
	wc, err := cl.Data()
	if err != nil {
		return err
	}
	if _, err := wc.Write([]byte(msg)); err != nil {
		return err
	}
	if err := wc.Close(); err != nil {
		return err
	}
	return cl.Quit()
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
		base = s.cfg.BaseURL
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
<p class="muted">Administrators create one with <code>gonext user reset-link &lt;username&gt;</code>.</p>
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
<label>Email (used for password resets and calendar invitations)<input type="text" name="email" value="{{.User.Email}}" autocomplete="email"></label>
<button class="btn" type="submit">Save</button>
</form></div>
<div class="card" style="max-width:520px"><h2>Change password</h2>
<p class="muted">Devices connected with the app login (app passwords) stay connected. Apps you set up with your account password directly, like DAVx⁵ or the Murena account, need the new password.</p>
<form method="post" class="stack" action="{{.Prefix}}/index.php/settings/user">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="password">
<label>Current password<input type="password" name="old" autocomplete="current-password" required></label>
<label>New password<input type="password" name="new" autocomplete="new-password" minlength="8" required></label>
<label>Repeat new password<input type="password" name="repeat" autocomplete="new-password" minlength="8" required></label>
<button class="btn" type="submit">Change password</button>
</form></div>
<div class="card"><h2>Devices</h2>
<p class="muted">Apps that logged in with the login page get their own app password. Revoke a device to log it out.</p>
<table>
{{range .Devices}}
<tr><td class="n"><b>{{.Name}}</b><div class="muted">Added {{date .Created}}{{if .LastUsed}} · last used {{date .LastUsed}}{{end}}</div></td>
<td class="r"><form method="post" action="{{$.Prefix}}/index.php/settings/user"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="revoke"><input type="hidden" name="id" value="{{.ID}}"><button class="btn small danger">Revoke</button></form></td></tr>
{{else}}<tr><td class="muted">No connected devices.</td></tr>{{end}}
</table></div>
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
}

func (s *Server) renderAccount(w http.ResponseWriter, status int, name string, p accountPage) {
	p.Server = s.cfg.Name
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
	page := accountPage{webPage: webPage{Title: "Reset password"}, MailEnabled: s.cfg.SMTP.enabled()}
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
			link := s.baseURL(r) + s.prefix + "/index.php/login/reset/" + token
			body := fmt.Sprintf("Hello %s,\n\nsomeone (hopefully you) asked to reset the password of your account %q on %s.\n\n"+
				"Open this link to choose a new password (valid for one hour):\n%s\n\nIf you did not ask for this, you can ignore this email.\n",
				u.DisplayName, u.Username, s.cfg.Name, link)
			go func() {
				if err := s.sendMail(u.Email, s.cfg.Name+": reset your password", body); err != nil {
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
	if r.Method == http.MethodPost {
		if !ws.csrfOK(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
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
			if _, ok := s.checkCredentials(u.Username, r.FormValue("old"), false); !ok {
				time.Sleep(time.Second)
				err = errors.New("the current password is wrong")
			} else if newPw != r.FormValue("repeat") {
				err = errors.New("the new passwords do not match")
			} else if err = validLoginPassword(newPw); err == nil {
				if err = s.SetPassword(u.Username, newPw); err == nil {
					// Log out other browser sessions.
					c, _ := r.Cookie(webCookieName)
					s.db.Exec(`DELETE FROM web_sessions WHERE user_id=? AND token_hash != ?`, u.ID, sha256Hex(c.Value))
					page.Msg = "Your password was changed."
				}
			}
		case "revoke":
			id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
			if _, err = s.db.Exec(`DELETE FROM app_passwords WHERE id=? AND user_id=?`, id, u.ID); err == nil {
				s.clearAuthCache()
				page.Msg = "The device was logged out."
			}
		default:
			err = errors.New("unknown action")
		}
		if err != nil {
			page.Err = strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + "."
			status = http.StatusBadRequest
		}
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
