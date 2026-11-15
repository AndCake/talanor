package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"rsc.io/qr"
)

// Two-factor authentication with time based one-time passwords (RFC 6238:
// HMAC-SHA1, 30 second steps, 6 digits), plus single-use backup codes.
//
// With 2FA on, the account password alone only works on the login pages
// (web login and the app login flows), which then ask for a code. HTTP
// basic auth (WebDAV, OCS, ...) only accepts app passwords, as in Nextcloud.

const (
	totpStep        = 30
	totpDigits      = 6
	totpSkew        = 1 // accepted steps before/after the current one
	backupCodeCount = 10
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func newTOTPSecret() string {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b32.EncodeToString(b)
}

func totpCode(secret string, step int64) string {
	key, err := b32.DecodeString(strings.ToUpper(secret))
	if err != nil {
		return ""
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", totpDigits, v%1_000_000)
}

// totpMatch returns the matching time step, or 0.
func totpMatch(secret, code string, now time.Time) int64 {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != totpDigits {
		return 0
	}
	cur := now.Unix() / totpStep
	for d := int64(-totpSkew); d <= totpSkew; d++ {
		if hmac.Equal([]byte(totpCode(secret, cur+d)), []byte(code)) {
			return cur + d
		}
	}
	return 0
}

// --- storage ---

type totpState struct {
	Secret   string
	Enabled  bool
	LastStep int64
}

func (s *Server) totpState(uid int64) (*totpState, error) {
	var t totpState
	err := s.db.QueryRow(`SELECT secret, enabled, last_step FROM totp WHERE user_id=?`, uid).Scan(&t.Secret, &t.Enabled, &t.LastStep)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &t, err
}

// totpEnabled reports whether the user has two-factor authentication on.
func (s *Server) totpEnabled(uid int64) bool {
	t, err := s.totpState(uid)
	return err != nil || (t != nil && t.Enabled) // fail closed
}

// totpBegin stores a new, not yet enabled secret (setup in progress).
func (s *Server) totpBegin(uid int64) (string, error) {
	secret := newTOTPSecret()
	_, err := s.db.Exec(`INSERT INTO totp(user_id, secret, enabled, last_step, created) VALUES(?,?,0,0,?)
		ON CONFLICT(user_id) DO UPDATE SET secret=excluded.secret, enabled=0, last_step=0, created=excluded.created
		WHERE totp.enabled=0`, uid, secret, time.Now().Unix())
	return secret, err
}

// totpEnable switches 2FA on and returns fresh backup codes.
func (s *Server) totpEnable(uid int64) ([]string, error) {
	if _, err := s.db.Exec(`UPDATE totp SET enabled=1 WHERE user_id=?`, uid); err != nil {
		return nil, err
	}
	s.clearAuthCache()
	return s.newBackupCodes(uid)
}

// DisableTOTP switches two-factor authentication off (also used by the
// admin CLI to recover an account).
func (s *Server) DisableTOTP(username string) error {
	u, err := s.UserByName(username)
	if err != nil {
		return err
	}
	s.db.Exec(`DELETE FROM totp_backup WHERE user_id=?`, u.ID)
	_, err = s.db.Exec(`DELETE FROM totp WHERE user_id=?`, u.ID)
	s.clearAuthCache()
	return err
}

func (s *Server) newBackupCodes(uid int64) ([]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM totp_backup WHERE user_id=?`, uid); err != nil {
		return nil, err
	}
	codes := make([]string, backupCodeCount)
	for i := range codes {
		c := randString(10, "abcdefghjkmnpqrstuvwxyz23456789")
		codes[i] = c[:5] + "-" + c[5:]
		if _, err := tx.Exec(`INSERT INTO totp_backup(user_id, code_hash) VALUES(?,?)`, uid, sha256Hex(c)); err != nil {
			return nil, err
		}
	}
	return codes, tx.Commit()
}

func (s *Server) backupCodesLeft(uid int64) int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM totp_backup WHERE user_id=?`, uid).Scan(&n)
	return n
}

// checkSecondFactor verifies a TOTP code (each code works once) or a
// backup code (removed when used).
func (s *Server) checkSecondFactor(uid int64, code string) bool {
	t, err := s.totpState(uid)
	if err != nil || t == nil {
		return false
	}
	if step := totpMatch(t.Secret, code, time.Now()); step != 0 {
		res, err := s.db.Exec(`UPDATE totp SET last_step=? WHERE user_id=? AND last_step<?`, step, uid, step)
		if err != nil {
			return false
		}
		n, _ := res.RowsAffected()
		return n == 1
	}
	norm := strings.ToLower(strings.NewReplacer("-", "", " ", "").Replace(code))
	if len(norm) != 10 {
		return false
	}
	res, err := s.db.Exec(`DELETE FROM totp_backup WHERE user_id=? AND code_hash=?`, uid, sha256Hex(norm))
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

// totpURI returns the otpauth:// URI for authenticator apps.
func (s *Server) totpURI(u *User, secret string) string {
	label := url.PathEscape(s.cfg.Name + ":" + u.Username)
	q := url.Values{"secret": {secret}, "issuer": {s.cfg.Name}, "algorithm": {"SHA1"},
		"digits": {fmt.Sprint(totpDigits)}, "period": {fmt.Sprint(totpStep)}}
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// qrDataURI renders text as a QR code PNG data: URI.
func qrDataURI(text string) string {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return ""
	}
	c.Scale = 6
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(c.PNG())
}

// --- logins in progress ---

// A pendingLogin is a login whose password was correct, waiting for the
// second factor (needCode) and/or the user's confirmation to connect a
// device (login flow v2).
type pendingLogin struct {
	userID   int64
	kind     string // "web", "v1", "v2"
	redirect string // web: where to go afterwards
	flow     string // v2: login token
	client   string // v1: client name
	needCode bool
	tries    int
	expires  time.Time
}

const (
	pendingLoginTTL  = 10 * time.Minute
	maxSecondFactors = 5
)

type loginStore struct {
	mu sync.Mutex
	m  map[string]*pendingLogin
}

func (st *loginStore) add(p *pendingLogin) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.m == nil {
		st.m = map[string]*pendingLogin{}
	}
	tok := randString(43, alnum)
	p.expires = time.Now().Add(pendingLoginTTL)
	st.m[tok] = p
	return tok
}

// get returns a copy of the pending login, or nil.
func (st *loginStore) get(tok, kind string) *pendingLogin {
	st.mu.Lock()
	defer st.mu.Unlock()
	p := st.m[tok]
	if p == nil || p.kind != kind || time.Now().After(p.expires) {
		return nil
	}
	c := *p
	return &c
}

func (st *loginStore) update(tok string, f func(p *pendingLogin)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if p := st.m[tok]; p != nil {
		f(p)
	}
}

func (st *loginStore) remove(tok string) {
	st.mu.Lock()
	delete(st.m, tok)
	st.mu.Unlock()
}

func (st *loginStore) prune() {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := time.Now()
	for k, p := range st.m {
		if now.After(p.expires) {
			delete(st.m, k)
		}
	}
}

// verifyPendingCode checks the second factor of a pending login. It
// returns the user on success; after too many wrong codes the pending
// login is dropped and the user has to start over.
func (s *Server) verifyPendingCode(r *http.Request, tok, kind, code string) (*pendingLogin, *User, error) {
	p := s.logins.get(tok, kind)
	if p == nil {
		return nil, nil, errLoginExpired
	}
	att, err := s.beginAttempt(r, acctKey("2fa", fmt.Sprint(p.userID)))
	if err != nil {
		return p, nil, err
	}
	if !s.checkSecondFactor(p.userID, code) {
		tries := 0
		s.logins.update(tok, func(p *pendingLogin) { p.tries++; tries = p.tries })
		if tries >= maxSecondFactors {
			s.logins.remove(tok)
			return nil, nil, errLoginExpired
		}
		return p, nil, errBadCode
	}
	att.done(true)
	u, err := s.userByID(p.userID)
	if err != nil {
		s.logins.remove(tok)
		return nil, nil, errLoginExpired
	}
	s.logins.update(tok, func(p *pendingLogin) { p.needCode = false })
	p.needCode = false
	return p, u, nil
}

var (
	errLoginExpired = fmt.Errorf("this login has expired, please log in again")
	errBadCode      = fmt.Errorf("the code is wrong")
)
