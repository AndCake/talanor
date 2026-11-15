package server

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image/png"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/blake2b"
	"golang.org/x/crypto/nacl/secretbox"
)

// A subset of the Nextcloud Passwords app API (apps/passwords/api/1.0),
// enough for the Murena / NextcloudPasswords Android app. The Murena backup
// app stores its encryption key in there.
//
// End-to-end encryption works like in Nextcloud: the device encrypts all
// data with keys from a keychain that is itself encrypted with the master
// password. The challenge and keychain are created by the web UI
// (/apps/passwords/), using the same libsodium primitives as the clients:
//
//	PWDv1r1 challenge: secret = argon2id(blake2b-512(key=salts[1], pw||salts[0]), salts[2])
//	CSEv1r1 keychain:  hex(salt16 || nonce24 || secretbox(json, argon2id(pw, salt16)))

const (
	pwAPIPrefix        = "/apps/passwords/api/1.0/"
	pwSessionLifetime  = 10 * time.Minute
	pwDefaultFolder    = "00000000-0000-0000-0000-000000000000"
	argonTime          = 2         // crypto_pwhash_OPSLIMIT_INTERACTIVE
	argonMemory        = 64 * 1024 // crypto_pwhash_MEMLIMIT_INTERACTIVE (KiB)
	minMasterPassword  = 8
	maxMasterPassword  = 128
	pwChallengeType    = "PWDv1r1"
	pwKeychainType     = "CSEv1r1"
	pwSettingKeyPrefix = "pw."
)

// --- crypto ---

func randBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

func pwDeriveKey(password, salt []byte) []byte {
	return argon2.IDKey(password, salt, argonTime, argonMemory, 1, 32)
}

// solvePWDv1 computes the challenge secret exactly like the clients do.
func solvePWDv1(master string, salts [3][]byte) ([]byte, error) {
	h, err := blake2b.New(64, salts[1])
	if err != nil {
		return nil, err
	}
	h.Write([]byte(master))
	h.Write(salts[0])
	return pwDeriveKey(h.Sum(nil), salts[2]), nil
}

func encryptKeychain(master string, plain []byte) string {
	salt := randBytes(16)
	var key [32]byte
	copy(key[:], pwDeriveKey([]byte(master), salt))
	var nonce [24]byte
	copy(nonce[:], randBytes(24))
	box := secretbox.Seal(nonce[:], plain, &nonce, &key)
	return hex.EncodeToString(append(salt, box...))
}

func decryptKeychain(master, blob string) ([]byte, error) {
	raw, err := hex.DecodeString(blob)
	if err != nil || len(raw) < 16+24+secretbox.Overhead {
		return nil, errors.New("invalid keychain")
	}
	var key [32]byte
	copy(key[:], pwDeriveKey([]byte(master), raw[:16]))
	var nonce [24]byte
	copy(nonce[:], raw[16:40])
	plain, ok := secretbox.Open(nil, raw[40:], &nonce, &key)
	if !ok {
		return nil, errors.New("wrong master password")
	}
	return plain, nil
}

func validMasterPassword(pw string) error {
	n := utf8.RuneCountInString(pw)
	if n < minMasterPassword || n > maxMasterPassword {
		return errors.New("the master password must have between 8 and 128 characters")
	}
	return nil
}

type pwChallenge struct {
	Salts    []string
	Verifier string
	Keychain string
}

func (s *Server) getPWChallenge(uid int64) (*pwChallenge, error) {
	var salts string
	c := &pwChallenge{}
	err := s.db.QueryRow(`SELECT salts, verifier, keychain FROM pw_challenge WHERE user_id=?`, uid).Scan(&salts, &c.Verifier, &c.Keychain)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return c, json.Unmarshal([]byte(salts), &c.Salts)
}

// storeChallenge creates a new challenge for master and stores it together
// with the (already encrypted) keychain. Used by tests and the CLI; the web
// UI creates the challenge in the browser (storeChallengeData).
func (s *Server) storeChallenge(uid int64, master, keychain string) error {
	salts := [3][]byte{randBytes(256), randBytes(64), randBytes(16)}
	secret, err := solvePWDv1(master, salts)
	if err != nil {
		return err
	}
	return s.storeChallengeData(uid, []string{hex.EncodeToString(salts[0]), hex.EncodeToString(salts[1]), hex.EncodeToString(salts[2])},
		hex.EncodeToString(secret), keychain)
}

func validateChallengeData(salts []string, secret, keychain string) error {
	if len(salts) != 3 {
		return errors.New("invalid challenge")
	}
	for i, want := range []int{256, 64, 16} {
		b, err := hex.DecodeString(salts[i])
		if err != nil || len(b) != want {
			return errors.New("invalid challenge salts")
		}
	}
	if b, err := hex.DecodeString(secret); err != nil || len(b) != 32 {
		return errors.New("invalid challenge secret")
	}
	if b, err := hex.DecodeString(keychain); err != nil || len(b) < 16+24+secretbox.Overhead+2 {
		return errors.New("invalid keychain")
	}
	return nil
}

func (s *Server) storeChallengeData(uid int64, salts []string, secret, keychain string) error {
	saltJSON, _ := json.Marshal(salts)
	_, err := s.db.Exec(`INSERT INTO pw_challenge(user_id, salts, verifier, keychain, created) VALUES(?,?,?,?,?)
		ON CONFLICT(user_id) DO UPDATE SET salts=excluded.salts, verifier=excluded.verifier, keychain=excluded.keychain, created=excluded.created`,
		uid, string(saltJSON), sha256Hex(strings.ToLower(secret)), keychain, time.Now().Unix())
	s.pwSessions.dropUser(uid)
	return err
}

// SetupPasswordsEncryption enables end-to-end encryption for the Passwords
// app with a new keychain.
func (s *Server) SetupPasswordsEncryption(uid int64, master string) error {
	if err := validMasterPassword(master); err != nil {
		return err
	}
	if c, err := s.getPWChallenge(uid); err != nil || c != nil {
		if c != nil {
			return errors.New("encryption is already set up")
		}
		return err
	}
	id := newUUID()
	kc, _ := json.Marshal(map[string]any{"keys": map[string]string{id: hex.EncodeToString(randBytes(32))}, "current": id})
	return s.storeChallenge(uid, master, encryptKeychain(master, kc))
}

// ChangePasswordsMaster re-encrypts the keychain with a new master password.
func (s *Server) ChangePasswordsMaster(uid int64, oldPw, newPw string) error {
	if err := validMasterPassword(newPw); err != nil {
		return err
	}
	c, err := s.getPWChallenge(uid)
	if err != nil || c == nil {
		return errors.New("encryption is not set up")
	}
	plain, err := decryptKeychain(oldPw, c.Keychain)
	if err != nil {
		return errors.New("the current master password is wrong")
	}
	return s.storeChallenge(uid, newPw, encryptKeychain(newPw, plain))
}

// ResetPasswords deletes all passwords, folders, settings and the encryption setup.
func (s *Server) ResetPasswords(uid int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	tx.Exec(`DELETE FROM pw_challenge WHERE user_id=?`, uid)
	tx.Exec(`DELETE FROM pw_objects WHERE user_id=?`, uid)
	tx.Exec(`DELETE FROM user_settings WHERE user_id=? AND key LIKE 'pw.%'`, uid)
	s.pwSessions.dropUser(uid)
	return tx.Commit()
}

func newUUID() string {
	b := randBytes(16)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// --- API sessions (kept in memory; clients simply open a new one) ---

type pwSessionStore struct {
	mu       sync.Mutex
	sessions map[string]pwSession
}

type pwSession struct {
	uid     int64
	expires time.Time
}

func (p *pwSessionStore) create(uid int64) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sessions == nil {
		p.sessions = map[string]pwSession{}
	}
	now := time.Now()
	for k, v := range p.sessions {
		if now.After(v.expires) {
			delete(p.sessions, k)
		}
	}
	token := randString(64, alnum)
	p.sessions[sha256Hex(token)] = pwSession{uid: uid, expires: now.Add(pwSessionLifetime)}
	return token
}

// valid checks (and extends) a session.
func (p *pwSessionStore) valid(uid int64, token string) bool {
	if token == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	k := sha256Hex(token)
	sess, ok := p.sessions[k]
	if !ok || sess.uid != uid || time.Now().After(sess.expires) {
		return false
	}
	sess.expires = time.Now().Add(pwSessionLifetime)
	p.sessions[k] = sess
	return true
}

func (p *pwSessionStore) close(token string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.sessions, sha256Hex(token))
}

func (p *pwSessionStore) dropUser(uid int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, v := range p.sessions {
		if v.uid == uid {
			delete(p.sessions, k)
		}
	}
}

// --- objects ---

// pwPassword lists exactly the fields Nextcloud returns; the Android client
// decodes them strictly.
type pwPassword struct {
	ID           string  `json:"id"`
	Created      int64   `json:"created"`
	Updated      int64   `json:"updated"`
	Edited       int64   `json:"edited"`
	Share        *string `json:"share"`
	Shared       bool    `json:"shared"`
	Revision     string  `json:"revision"`
	Label        string  `json:"label"`
	Username     string  `json:"username"`
	Password     string  `json:"password"`
	Notes        string  `json:"notes"`
	CustomFields string  `json:"customFields"`
	URL          string  `json:"url"`
	Status       int     `json:"status"`
	StatusCode   string  `json:"statusCode"`
	Hash         string  `json:"hash"`
	Folder       string  `json:"folder"`
	CseKey       string  `json:"cseKey"`
	CseType      string  `json:"cseType"`
	SseType      string  `json:"sseType"`
	Client       string  `json:"client"`
	Hidden       bool    `json:"hidden"`
	Trashed      bool    `json:"trashed"`
	Favorite     bool    `json:"favorite"`
	Editable     bool    `json:"editable"`
}

type pwFolder struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Parent   string `json:"parent"`
	Revision string `json:"revision"`
	CseType  string `json:"cseType"`
	CseKey   string `json:"cseKey"`
	SseType  string `json:"sseType"`
	Client   string `json:"client"`
	Hidden   bool   `json:"hidden"`
	Trashed  bool   `json:"trashed"`
	Favorite bool   `json:"favorite"`
	Created  int64  `json:"created"`
	Updated  int64  `json:"updated"`
	Edited   int64  `json:"edited"`
}

type pwTag struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Color    string `json:"color"`
	Revision string `json:"revision"`
	CseType  string `json:"cseType"`
	CseKey   string `json:"cseKey"`
	SseType  string `json:"sseType"`
	Client   string `json:"client"`
	Hidden   bool   `json:"hidden"`
	Trashed  bool   `json:"trashed"`
	Favorite bool   `json:"favorite"`
	Created  int64  `json:"created"`
	Updated  int64  `json:"updated"`
	Edited   int64  `json:"edited"`
}

type pwObject struct {
	ID       string
	Type     string
	Revision string
	Data     map[string]any
	Trashed  bool
	Created  int64
	Updated  int64
}

func mStr(m map[string]any, k string) string {
	switch v := m[k].(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}

func mBool(m map[string]any, k string) bool {
	switch v := m[k].(type) {
	case bool:
		return v
	case string:
		return parseFlag(v)
	case json.Number:
		return v.String() != "0"
	}
	return false
}

func mInt(m map[string]any, k string) int64 {
	switch v := m[k].(type) {
	case json.Number:
		n, _ := v.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	}
	return 0
}

func (o *pwObject) render() any {
	d := o.Data
	edited := mInt(d, "edited")
	if edited == 0 {
		edited = o.Updated
	}
	cseType := mStr(d, "cseType")
	if cseType == "" {
		cseType = "none"
	}
	switch o.Type {
	case "folder":
		parent := mStr(d, "parent")
		if parent == "" {
			parent = pwDefaultFolder
		}
		return pwFolder{ID: o.ID, Label: mStr(d, "label"), Parent: parent, Revision: o.Revision,
			CseType: cseType, CseKey: mStr(d, "cseKey"), SseType: "none", Client: mStr(d, "client"),
			Hidden: mBool(d, "hidden"), Trashed: o.Trashed, Favorite: mBool(d, "favorite"),
			Created: o.Created, Updated: o.Updated, Edited: edited}
	case "tag":
		return pwTag{ID: o.ID, Label: mStr(d, "label"), Color: mStr(d, "color"), Revision: o.Revision,
			CseType: cseType, CseKey: mStr(d, "cseKey"), SseType: "none", Client: mStr(d, "client"),
			Hidden: mBool(d, "hidden"), Trashed: o.Trashed, Favorite: mBool(d, "favorite"),
			Created: o.Created, Updated: o.Updated, Edited: edited}
	}
	folder := mStr(d, "folder")
	if folder == "" {
		folder = pwDefaultFolder
	}
	return pwPassword{ID: o.ID, Created: o.Created, Updated: o.Updated, Edited: edited, Revision: o.Revision,
		Label: mStr(d, "label"), Username: mStr(d, "username"), Password: mStr(d, "password"),
		Notes: mStr(d, "notes"), CustomFields: mStr(d, "customFields"), URL: mStr(d, "url"),
		Status: 0, StatusCode: "GOOD", Hash: mStr(d, "hash"), Folder: folder,
		CseKey: mStr(d, "cseKey"), CseType: cseType, SseType: "none", Client: mStr(d, "client"),
		Hidden: mBool(d, "hidden"), Trashed: o.Trashed, Favorite: mBool(d, "favorite"), Editable: true}
}

func (s *Server) pwList(uid int64, typ string) ([]*pwObject, error) {
	rows, err := s.db.Query(`SELECT id, type, revision, data, trashed, created, updated FROM pw_objects WHERE user_id=? AND type=? ORDER BY created`, uid, typ)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*pwObject
	for rows.Next() {
		o, err := scanPWObject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func scanPWObject(row interface{ Scan(...any) error }) (*pwObject, error) {
	o := &pwObject{}
	var data string
	if err := row.Scan(&o.ID, &o.Type, &o.Revision, &data, &o.Trashed, &o.Created, &o.Updated); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(data))
	dec.UseNumber()
	return o, dec.Decode(&o.Data)
}

func (s *Server) pwGet(uid int64, typ, id string) (*pwObject, error) {
	o, err := scanPWObject(s.db.QueryRow(`SELECT id, type, revision, data, trashed, created, updated FROM pw_objects WHERE user_id=? AND type=? AND id=?`, uid, typ, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return o, err
}

var pwObjectFields = map[string][]string{
	"password": {"label", "username", "password", "url", "notes", "customFields", "hash", "cseType", "cseKey", "folder", "edited", "hidden", "favorite", "client"},
	"folder":   {"label", "parent", "cseType", "cseKey", "edited", "hidden", "favorite", "client"},
	"tag":      {"label", "color", "cseType", "cseKey", "edited", "hidden", "favorite", "client"},
}

func (s *Server) pwSave(uid int64, o *pwObject, in map[string]any) error {
	if o.Data == nil {
		o.Data = map[string]any{}
	}
	for _, f := range pwObjectFields[o.Type] {
		if v, ok := in[f]; ok {
			o.Data[f] = v
		}
	}
	data, _ := json.Marshal(o.Data)
	o.Revision = newUUID()
	o.Updated = time.Now().Unix()
	if o.Created == 0 {
		o.Created = o.Updated
	}
	_, err := s.db.Exec(`INSERT INTO pw_objects(id, user_id, type, revision, data, trashed, created, updated) VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET revision=excluded.revision, data=excluded.data, trashed=excluded.trashed, updated=excluded.updated`,
		o.ID, uid, o.Type, o.Revision, string(data), o.Trashed, o.Created, o.Updated)
	return err
}

// --- HTTP ---

func pwError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"status": "error", "id": 0, "message": msg})
}

func readJSONMap(r *http.Request) (map[string]any, error) {
	m := map[string]any{}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		// Some clients send form parameters instead of JSON.
		r.Body = io.NopCloser(bytes.NewReader(body))
		for k, v := range shareParams(r) {
			m[k] = v
		}
		return m, nil
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") && body[0] != '{' && body[0] != '[' {
		r.Body = io.NopCloser(bytes.NewReader(body))
		for k, v := range shareParams(r) {
			m[k] = v
		}
		return m, nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	switch t := v.(type) {
	case map[string]any:
		return t, nil
	case []any:
		m["_list"] = t
		return m, nil
	}
	return m, nil
}

func (s *Server) handlePasswordsAPI(w http.ResponseWriter, r *http.Request, route string) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	ai := s.authenticate(r)
	if _, _, basic := r.BasicAuth(); !basic {
		// The web UI uses its session cookie plus the CSRF token header.
		ai = nil
		if ws := s.webSessionFromRequest(r); ws != nil &&
			subtle.ConstantTimeCompare([]byte(r.Header.Get("requesttoken")), []byte(ws.csrf)) == 1 {
			ai = &authInfo{user: ws.user}
		}
	}
	if ai == nil {
		// No Basic challenge for browser requests: it would pop up a login dialog.
		if _, err := r.Cookie(webCookieName); err != nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="Nextcloud", charset="UTF-8"`)
		}
		pwError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	u := ai.user
	challenge, err := s.getPWChallenge(u.ID)
	if err != nil {
		pwError(w, http.StatusInternalServerError, "Internal error")
		return
	}
	route = strings.Trim(route, "/")

	// Endpoints that work without an unlocked session.
	switch route {
	case "session/request":
		res := map[string]any{}
		if challenge != nil {
			res["challenge"] = map[string]any{"type": pwChallengeType, "salts": challenge.Salts}
		}
		writeJSON(w, http.StatusOK, res)
		return
	case "session/open":
		in, err := readJSONMap(r)
		if err != nil {
			pwError(w, http.StatusBadRequest, "Invalid request")
			return
		}
		keys := map[string]string{}
		if challenge != nil {
			att, err := s.beginAttempt(r, acctKey("pwmaster", u.Username))
			if err != nil {
				pwError(w, http.StatusTooManyRequests, "Too many failed attempts. Please try again later.")
				return
			}
			solved := strings.ToLower(mStr(in, "challenge"))
			if subtle.ConstantTimeCompare([]byte(sha256Hex(solved)), []byte(challenge.Verifier)) != 1 {
				pwError(w, http.StatusUnauthorized, "Password verification failed")
				return
			}
			att.done(true)
			keys[pwKeychainType] = challenge.Keychain
		}
		w.Header().Set("X-API-SESSION", s.pwSessions.create(u.ID))
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "keys": keys})
		return
	case "session/keepalive":
		if challenge != nil && !s.pwSessions.valid(u.ID, r.Header.Get("X-API-SESSION")) {
			pwError(w, http.StatusPreconditionFailed, "Session expired")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true})
		return
	case "session/close":
		s.pwSessions.close(r.Header.Get("X-API-SESSION"))
		writeJSON(w, http.StatusOK, map[string]any{"success": true})
		return
	case "settings/get", "settings/list":
		s.pwSettingsGet(w, r, u, challenge != nil, route == "settings/list")
		return
	case "settings/set":
		s.pwSettingsSet(w, r, u, challenge != nil)
		return
	}
	if strings.HasPrefix(route, "service/") {
		s.pwService(w, r, strings.TrimPrefix(route, "service/"))
		return
	}

	// Everything else needs an unlocked session when encryption is enabled.
	if challenge != nil && !s.pwSessions.valid(u.ID, r.Header.Get("X-API-SESSION")) {
		pwError(w, http.StatusPreconditionFailed, "Session expired")
		return
	}
	switch route {
	case "keychain/get":
		res := map[string]string{}
		if challenge != nil {
			res[pwKeychainType] = challenge.Keychain
		}
		writeJSON(w, http.StatusOK, res)
		return
	case "keychain/set":
		in, _ := readJSONMap(r)
		if challenge == nil || mStr(in, "type") != pwKeychainType || mStr(in, "data") == "" {
			pwError(w, http.StatusBadRequest, "Invalid keychain")
			return
		}
		s.db.Exec(`UPDATE pw_challenge SET keychain=? WHERE user_id=?`, mStr(in, "data"), u.ID)
		writeJSON(w, http.StatusOK, map[string]any{"success": true})
		return
	}
	parts := strings.SplitN(route, "/", 2)
	if len(parts) == 2 && (parts[0] == "password" || parts[0] == "folder" || parts[0] == "tag") {
		s.pwObjectAPI(w, r, u, parts[0], parts[1])
		return
	}
	if route == "share/list" || route == "share/partners" {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	pwError(w, http.StatusNotFound, "Not found")
}

func (s *Server) pwObjectAPI(w http.ResponseWriter, r *http.Request, u *User, typ, action string) {
	in, err := readJSONMap(r)
	if err != nil {
		pwError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	switch action {
	case "list", "find":
		objs, err := s.pwList(u.ID, typ)
		if err != nil {
			pwError(w, http.StatusInternalServerError, "Internal error")
			return
		}
		out := make([]any, 0, len(objs))
		for _, o := range objs {
			out = append(out, o.render())
		}
		writeJSON(w, http.StatusOK, out)
	case "show":
		o, _ := s.pwGet(u.ID, typ, mStr(in, "id"))
		if o == nil {
			pwError(w, http.StatusNotFound, "Object not found")
			return
		}
		writeJSON(w, http.StatusOK, o.render())
	case "create":
		o := &pwObject{ID: newUUID(), Type: typ}
		if err := s.pwSave(u.ID, o, in); err != nil {
			pwError(w, http.StatusInternalServerError, "Could not save")
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"id": o.ID, "revision": o.Revision})
	case "update", "delete", "restore":
		o, _ := s.pwGet(u.ID, typ, mStr(in, "id"))
		if o == nil {
			pwError(w, http.StatusNotFound, "Object not found")
			return
		}
		switch action {
		case "update":
			err = s.pwSave(u.ID, o, in)
		case "restore":
			o.Trashed = false
			err = s.pwSave(u.ID, o, nil)
		case "delete":
			if !o.Trashed {
				o.Trashed = true // first delete moves to the trash, like Nextcloud
				err = s.pwSave(u.ID, o, nil)
			} else {
				_, err = s.db.Exec(`DELETE FROM pw_objects WHERE user_id=? AND id=?`, u.ID, o.ID)
			}
		}
		if err != nil {
			pwError(w, http.StatusInternalServerError, "Could not save")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": o.ID, "revision": o.Revision})
	default:
		pwError(w, http.StatusNotFound, "Not found")
	}
}

func (s *Server) pwServerSetting(key string, cse bool) (any, bool) {
	switch key {
	case "user.password.security.hash":
		return 40, true
	case "user.encryption.cse":
		// Always 1 (= use CSEv1r1 when a keychain exists). The Android app
		// caches this value and only creates the Murena backup key when it is
		// non-zero, so reporting 0 before encryption is set up in the web UI
		// would leave the app stuck until it is restarted. Without a keychain
		// the clients don't encrypt either way.
		return 1, true
	case "user.encryption.sse":
		return 0, true
	case "user.session.lifetime":
		return int(pwSessionLifetime.Seconds()), true
	case "server.theme.color.primary":
		return "#0082c9", true
	case "server.version":
		return "2026.7", true
	case "server.baseUrl":
		return "", true
	}
	return nil, false
}

func (s *Server) pwUserSetting(uid int64, key string) any {
	v := s.userSetting(uid, pwSettingKeyPrefix+key, "")
	if v == "" {
		return nil
	}
	var out any
	if json.Unmarshal([]byte(v), &out) != nil {
		return v
	}
	return out
}

func (s *Server) pwSettingsGet(w http.ResponseWriter, r *http.Request, u *User, cse bool, all bool) {
	var keys []string
	if !all {
		in, err := readJSONMap(r)
		if err != nil {
			pwError(w, http.StatusBadRequest, "Invalid request")
			return
		}
		if list, ok := in["_list"].([]any); ok {
			for _, k := range list {
				if ks, ok := k.(string); ok {
					keys = append(keys, ks)
				}
			}
		}
	}
	res := map[string]any{}
	if len(keys) == 0 {
		for _, k := range []string{"user.password.security.hash", "user.encryption.cse", "user.encryption.sse", "user.session.lifetime", "server.theme.color.primary", "server.version"} {
			res[k], _ = s.pwServerSetting(k, cse)
		}
		rows, err := s.db.Query(`SELECT key FROM user_settings WHERE user_id=? AND key LIKE 'pw.%'`, u.ID)
		if err == nil {
			var ks []string
			for rows.Next() {
				var k string
				rows.Scan(&k)
				ks = append(ks, strings.TrimPrefix(k, pwSettingKeyPrefix))
			}
			rows.Close()
			for _, k := range ks {
				res[k] = s.pwUserSetting(u.ID, k)
			}
		}
	}
	for _, k := range keys {
		if v, ok := s.pwServerSetting(k, cse); ok {
			res[k] = v
		} else {
			res[k] = s.pwUserSetting(u.ID, k)
		}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) pwSettingsSet(w http.ResponseWriter, r *http.Request, u *User, cse bool) {
	in, err := readJSONMap(r)
	if err != nil {
		pwError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	res := map[string]any{}
	for k, v := range in {
		if k == "_list" {
			continue
		}
		if !strings.HasPrefix(k, "client.") && !strings.HasPrefix(k, "user.") {
			continue
		}
		if sv, ok := s.pwServerSetting(k, cse); ok {
			res[k] = sv // server controlled
			continue
		}
		b, _ := json.Marshal(v)
		if v == nil {
			s.db.Exec(`DELETE FROM user_settings WHERE user_id=? AND key=?`, u.ID, pwSettingKeyPrefix+k)
		} else {
			s.setUserSetting(u.ID, pwSettingKeyPrefix+k, string(b))
		}
		res[k] = v
	}
	writeJSON(w, http.StatusOK, res)
}

const pwWordChars = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ"

func (s *Server) pwService(w http.ResponseWriter, r *http.Request, rest string) {
	switch {
	case rest == "password":
		in, _ := readJSONMap(r)
		strength := int(mInt(in, "strength"))
		if strength <= 0 {
			strength = 1
		}
		numbers, special := mBool(in, "numbers"), mBool(in, "special")
		alphabet := pwWordChars
		if numbers {
			alphabet += "23456789"
		}
		if special {
			alphabet += "!#$%&*+-=?@_"
		}
		length := 12 + 4*min(strength, 4)
		var b strings.Builder
		for i := 0; i < length; i++ {
			n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
			b.WriteByte(alphabet[n.Int64()])
		}
		writeJSON(w, http.StatusOK, map[string]any{"password": b.String(), "words": []string{}, "strength": strength, "numbers": numbers, "special": special})
	case strings.HasPrefix(rest, "favicon/") || strings.HasPrefix(rest, "avatar/"):
		parts := strings.Split(rest, "/")
		name := "?"
		size := 64
		if len(parts) >= 2 {
			name = strings.TrimPrefix(parts[1], "www.")
		}
		if len(parts) >= 3 {
			if n, err := strconv.Atoi(parts[2]); err == nil && n > 0 {
				size = min(n, 256)
			}
		}
		var buf bytes.Buffer
		png.Encode(&buf, renderAvatar(name, size))
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=604800")
		w.Write(buf.Bytes())
	case rest == "coffee":
		w.WriteHeader(http.StatusTeapot)
	default:
		pwError(w, http.StatusNotFound, "Not found")
	}
}
