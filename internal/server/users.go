package server

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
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
}

var ErrNotFound = errors.New("not found")

var validUsername = regexp.MustCompile(`^[a-zA-Z0-9_.@-]{1,64}$`)

const userCols = `id, username, display_name, email, quota`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	u := &User{}
	if err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.Email, &u.Quota); err != nil {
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
	return u, nil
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
	if _, err := s.db.Exec(`DELETE FROM users WHERE id=?`, u.ID); err != nil {
		return err
	}
	s.clearAuthCache()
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
}

type authCacheEntry struct {
	userID        int64
	appPasswordID int64
	expires       time.Time
}

const authCacheTTL = 5 * time.Minute

func (s *Server) clearAuthCache() {
	s.authCache.Range(func(k, _ any) bool { s.authCache.Delete(k); return true })
}

// checkCredentials validates a login name together with either the account
// password or an app password.
func (s *Server) checkCredentials(login, password string, allowAppPassword bool) (*authInfo, bool) {
	if login == "" || password == "" {
		return nil, false
	}
	key := sha256Hex(login + "\x00" + password)
	if v, ok := s.authCache.Load(key); ok {
		e := v.(authCacheEntry)
		if time.Now().Before(e.expires) && (allowAppPassword || e.appPasswordID == 0) {
			if u, err := s.userByID(e.userID); err == nil {
				return &authInfo{user: u, appPasswordID: e.appPasswordID}, true
			}
		}
		s.authCache.Delete(key)
	}

	var (
		uid  int64
		hash string
	)
	err := s.db.QueryRow(`SELECT id, password_hash FROM users WHERE username=?`, login).Scan(&uid, &hash)
	if err != nil {
		return nil, false
	}
	var appID int64
	if allowAppPassword {
		err = s.db.QueryRow(`SELECT id FROM app_passwords WHERE user_id=? AND token_hash=?`, uid, sha256Hex(password)).Scan(&appID)
		if err == nil {
			s.db.Exec(`UPDATE app_passwords SET last_used=? WHERE id=?`, time.Now().Unix(), appID)
		}
	}
	if appID == 0 && bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return nil, false
	}
	u, err := s.userByID(uid)
	if err != nil {
		return nil, false
	}
	s.authCache.Store(key, authCacheEntry{userID: uid, appPasswordID: appID, expires: time.Now().Add(authCacheTTL)})
	return &authInfo{user: u, appPasswordID: appID}, true
}

func (s *Server) authenticate(r *http.Request) *authInfo {
	login, pass, ok := r.BasicAuth()
	if !ok {
		// The web UI's session cookie is accepted for reading only (GET/HEAD),
		// so other sites cannot make changes through it.
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			if ws := s.webSessionFromRequest(r); ws != nil {
				return &authInfo{user: ws.user}
			}
		}
		return nil
	}
	ai, ok := s.checkCredentials(login, pass, true)
	if !ok {
		time.Sleep(500 * time.Millisecond) // slow down brute force attempts
		return nil
	}
	return ai
}

// requireAuth authenticates the request or writes a 401 response.
func (s *Server) requireAuth(w http.ResponseWriter, r *http.Request) *authInfo {
	if ai := s.authenticate(r); ai != nil {
		return ai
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
