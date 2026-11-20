package server

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

type User struct {
	ID          int64
	Username    string
	DisplayName string
	Email       string
	Quota       int64 // bytes; negative = unlimited
	// Limited accounts (e.g. chat members who joined with an invite link)
	// can only log in on the web and use the modules open to them
	// (Host.OpenToMembers): no files, WebDAV, CalDAV/CardDAV or app passwords.
	Limited bool
}

var ErrNotFound = errors.New("not found")

var validUsername = regexp.MustCompile(`^[a-zA-Z0-9_.@-]{1,64}$`)

const userCols = `id, username, display_name, email, quota, limited`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	u := &User{}
	if err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.Email, &u.Quota, &u.Limited); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if u.DisplayName == "" {
		u.DisplayName = u.Username
	}
	return u, nil
}

func (s *Server) UserByName(name string) (*User, error) {
	return scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE username=?`, name))
}

func (s *Server) userByID(id int64) (*User, error) {
	return scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id=?`, id))
}

func (s *Server) ListUsers() ([]*User, error) {
	rows, err := s.db.Query(`SELECT ` + userCols + ` FROM users ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// CreateUser creates a user with an empty home folder, a default calendar
// and a default address book.
func (s *Server) CreateUser(username, password, displayName, email string) (*User, error) {
	if !validUsername.MatchString(username) || username == "." || username == ".." {
		return nil, fmt.Errorf("invalid username %q (allowed: letters, digits, _ . @ -)", username)
	}
	if password == "" {
		return nil, errors.New("password must not be empty")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	res, err := s.db.Exec(`INSERT INTO users(username, display_name, email, password_hash, created) VALUES(?,?,?,?,?)`,
		username, displayName, email, string(hash), time.Now().Unix())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, fmt.Errorf("user %q already exists", username)
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	u, err := s.userByID(id)
	if err != nil {
		return nil, err
	}
	if err := s.ensureUserDirs(u); err != nil {
		return nil, err
	}
	if _, err := s.statSync(u, ""); err != nil {
		return nil, err
	}
	if _, err := s.createCollection(u, kindCal, "personal", "Personal", "VEVENT,VTODO"); err != nil {
		return nil, err
	}
	if _, err := s.createCollection(u, kindCard, "contacts", "Contacts", ""); err != nil {
		return nil, err
	}
	s.events.Publish(Event{Topic: EventUserCreated, UserID: u.ID, Data: u})
	return u, nil
}

// CreateLimitedUser creates a limited account (see User.Limited): no
// storage quota, calendar or address book.
func (s *Server) CreateLimitedUser(username, password, displayName string) (*User, error) {
	if !validUsername.MatchString(username) || username == "." || username == ".." {
		return nil, fmt.Errorf("invalid username %q (allowed: letters, digits, _ . @ -)", username)
	}
	if password == "" {
		return nil, errors.New("password must not be empty")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	res, err := s.db.Exec(`INSERT INTO users(username, display_name, email, password_hash, quota, limited, created) VALUES(?,?,'',?,0,1,?)`,
		username, displayName, string(hash), time.Now().Unix())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, fmt.Errorf("the user name %q is taken", username)
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	u, err := s.userByID(id)
	if err != nil {
		return nil, err
	}
	if err := s.ensureUserDirs(u); err != nil {
		return nil, err
	}
	s.events.Publish(Event{Topic: EventUserCreated, UserID: u.ID, Data: u})
	return u, nil
}

// PromoteUser turns a limited account into a full one with the default
// quota, calendar and address book.
func (s *Server) PromoteUser(username string) error {
	u, err := s.UserByName(username)
	if err != nil {
		return err
	}
	if !u.Limited {
		return fmt.Errorf("%s already has a full account", u.Username)
	}
	if _, err := s.db.Exec(`UPDATE users SET limited=0, quota=-3 WHERE id=?`, u.ID); err != nil {
		return err
	}
	s.clearAuthCache()
	if _, err := s.statSync(u, ""); err != nil {
		return err
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM collections WHERE user_id=?`, u.ID).Scan(&n)
	if n == 0 {
		if _, err := s.createCollection(u, kindCal, "personal", "Personal", "VEVENT,VTODO"); err != nil {
			return err
		}
		if _, err := s.createCollection(u, kindCard, "contacts", "Contacts", ""); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) SetPassword(username, password string) error {
	if password == "" {
		return errors.New("password must not be empty")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE users SET password_hash=? WHERE username=?`, string(hash), username)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.clearAuthCache()
	return nil
}

func (s *Server) UpdateUser(username, displayName, email string, quota *int64) error {
	u, err := s.UserByName(username)
	if err != nil {
		return err
	}
	if displayName != "" {
		u.DisplayName = displayName
	}
	if email != "" {
		u.Email = email
	}
	if quota != nil {
		u.Quota = *quota
	}
	_, err = s.db.Exec(`UPDATE users SET display_name=?, email=?, quota=? WHERE id=?`, u.DisplayName, u.Email, u.Quota, u.ID)
	return err
}

// DeleteUser removes the user from the database. When removeFiles is set,
// the user's data directory is deleted as well.
func (s *Server) DeleteUser(username string, removeFiles bool) error {
	u, err := s.UserByName(username)
	if err != nil {
		return err
	}
	if s.IsAdmin(u) && s.adminCount() <= 1 {
		return errLastAdmin
	}
	if _, err := s.db.Exec(`DELETE FROM users WHERE id=?`, u.ID); err != nil {
		return err
	}
	s.clearAuthCache()
	s.events.Publish(Event{Topic: EventUserDeleted, UserID: u.ID, Data: u})
	if removeFiles {
		return os.RemoveAll(s.userDir(u))
	}
	return nil
}

func (s *Server) userDir(u *User) string {
	return filepath.Join(s.cfg.DataDir, "users", u.Username)
}

func (s *Server) ensureUserDirs(u *User) error {
	for _, d := range []string{"files", "uploads", "previews"} {
		if err := os.MkdirAll(filepath.Join(s.userDir(u), d), 0o750); err != nil {
			return err
		}
	}
	return nil
}

// --- authentication ---

type authInfo struct {
	user          *User
	appPasswordID int64 // 0 when the real password was used
	viaCookie     bool  // web UI session cookie (read-only requests)
}

type authCacheEntry struct {
	userID        int64
	appPasswordID int64
	expires       time.Time
}

const authCacheTTL = 5 * time.Minute

var (
	errBadLogin    = errors.New("wrong username or password")
	errNeeds2FA    = errors.New("two-factor authentication is enabled: use an app password")
	errLimited     = errors.New("this account can only be used in the web interface")
	settingBasicPW = "password_basic_used" // last basic auth with the account password
)

func (s *Server) clearAuthCache() {
	s.authCache.Range(func(k, _ any) bool { s.authCache.Delete(k); return true })
}

// checkCredentials validates a login name together with either the account
// password or (allowAppPassword, i.e. HTTP basic auth) an app password.
// Account password checks are rate limited per client and per account
// (errThrottled). With two-factor authentication on, basic auth with the
// account password is refused (errNeeds2FA); the login pages ask for the
// second factor themselves.
func (s *Server) checkCredentials(r *http.Request, login, password string, allowAppPassword bool) (*authInfo, error) {
	if login == "" || password == "" {
		return nil, errBadLogin
	}
	key := sha256Hex(login + "\x00" + password)
	if v, ok := s.authCache.Load(key); ok {
		e := v.(authCacheEntry)
		if time.Now().Before(e.expires) && (allowAppPassword || e.appPasswordID == 0) {
			if u, err := s.userByID(e.userID); err == nil && !limitedDenied(r, u, allowAppPassword) {
				if allowAppPassword && e.appPasswordID == 0 {
					if err := s.basicAuthWithPassword(u); err != nil {
						return nil, err
					}
				}
				return &authInfo{user: u, appPasswordID: e.appPasswordID}, nil
			}
		}
		s.authCache.Delete(key)
	}

	var (
		uid  int64
		hash string
	)
	if err := s.db.QueryRow(`SELECT id, password_hash FROM users WHERE username=?`, login).Scan(&uid, &hash); err != nil {
		uid, hash = 0, ""
	}
	if uid != 0 && allowAppPassword {
		// App passwords are long random tokens: guessing them is hopeless,
		// so they are checked before (and without) rate limiting. This
		// keeps devices working while their address is being throttled.
		var appID int64
		if s.db.QueryRow(`SELECT id FROM app_passwords WHERE user_id=? AND token_hash=?`, uid, sha256Hex(password)).Scan(&appID) == nil {
			s.db.Exec(`UPDATE app_passwords SET last_used=? WHERE id=?`, time.Now().Unix(), appID)
			u, err := s.userByID(uid)
			if err != nil || u.Limited {
				return nil, errBadLogin
			}
			s.authCache.Store(key, authCacheEntry{userID: uid, appPasswordID: appID, expires: time.Now().Add(authCacheTTL)})
			return &authInfo{user: u, appPasswordID: appID}, nil
		}
	}
	att, err := s.beginAttempt(r, acctKey("user", login))
	if err != nil {
		return nil, errThrottled
	}
	if !bcryptMatch(hash, password) {
		return nil, errBadLogin
	}
	att.done(true)
	u, err := s.userByID(uid)
	if err != nil {
		return nil, errBadLogin
	}
	if limitedDenied(r, u, allowAppPassword) {
		return nil, errLimited // the password was right
	}
	if allowAppPassword {
		if err := s.basicAuthWithPassword(u); err != nil {
			return nil, err
		}
	}
	s.authCache.Store(key, authCacheEntry{userID: uid, expires: time.Now().Add(authCacheTTL)})
	return &authInfo{user: u}, nil
}

// basicAuthWithPassword is called when HTTP basic auth used the account
// password (not an app password): refused with 2FA on, otherwise noted so
// the account page can warn before 2FA is switched on.
func (s *Server) basicAuthWithPassword(u *User) error {
	if s.totpEnabled(u.ID) {
		return errNeeds2FA
	}
	now := time.Now().Unix()
	if last, ok := s.basicPWNoted.Load(u.ID); !ok || now-last.(int64) > 3600 {
		s.basicPWNoted.Store(u.ID, now)
		s.setUserSetting(u.ID, settingBasicPW, strconv.FormatInt(now, 10))
	}
	return nil
}

func (s *Server) authenticate(r *http.Request) *authInfo {
	ai, _ := s.authenticateErr(r)
	return ai
}

func (s *Server) authenticateErr(r *http.Request) (*authInfo, error) {
	login, pass, ok := r.BasicAuth()
	if !ok {
		// The web UI's session cookie is accepted for reading only (GET/HEAD),
		// so other sites cannot make changes through it.
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			if ws := s.webSessionFromRequest(r); ws != nil {
				return &authInfo{user: ws.user, viaCookie: true}, nil
			}
		}
		return nil, errBadLogin
	}
	return s.checkCredentials(r, login, pass, true)
}

// requireAuth authenticates the request or writes a 401 (or 429) response.
func (s *Server) requireAuth(w http.ResponseWriter, r *http.Request) *authInfo {
	ai, err := s.authenticateErr(r)
	if ai != nil {
		return ai
	}
	if err == errThrottled {
		tooManyAttempts(w)
		return nil
	}
	unauthorized(w)
	return nil
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="Nextcloud", charset="UTF-8"`)
	http.Error(w, "Unauthorized", http.StatusUnauthorized)
}

// createAppPassword creates a new app password (device token) for the user.
func (s *Server) createAppPassword(u *User, name string) (string, error) {
	if u.Limited {
		return "", errLimited
	}
	token := randString(72, alnum)
	if len(name) > 120 {
		name = name[:120]
	}
	_, err := s.db.Exec(`INSERT INTO app_passwords(user_id, token_hash, name, created) VALUES(?,?,?,?)`,
		u.ID, sha256Hex(token), name, time.Now().Unix())
	return token, err
}

func (s *Server) deleteAppPassword(id int64) error {
	_, err := s.db.Exec(`DELETE FROM app_passwords WHERE id=?`, id)
	s.clearAuthCache()
	return err
}

// logoutEverywhere revokes all app passwords (connected apps), Bitwarden
// devices and browser sessions of the user, except the browser session
// with the given cookie value (empty: none is kept).
func (s *Server) logoutEverywhere(uid int64, keepSession string) {
	s.db.Exec(`DELETE FROM app_passwords WHERE user_id=?`, uid)
	s.db.Exec(`DELETE FROM bw_devices WHERE user_id=?`, uid)
	s.db.Exec(`DELETE FROM web_sessions WHERE user_id=? AND token_hash != ?`, uid, sha256Hex(keepSession))
	s.clearAuthCache()
}
