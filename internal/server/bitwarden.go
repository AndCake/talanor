package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

// A subset of the Bitwarden server API, enough for the official Bitwarden
// apps (Android, iOS, browser extensions, desktop, CLI) with "self-hosted"
// set to <base URL>/bitwarden. Modelled on Vaultwarden.
//
// The clients encrypt everything before upload; the server only stores the
// encrypted strings, the wrapped user key and a bcrypt hash of the
// client-side master password hash. This vault is independent of the
// Nextcloud Passwords API in passwords.go.

const (
	bwPrefix        = "/bitwarden"
	bwServerVersion = "2026.6.0" // clients use it for feature detection
	bwAccessTTL     = time.Hour
	bwRefreshIdle   = 90 * 24 * time.Hour // devices unused for longer must log in again
	bwSignupWindow  = 15 * time.Minute
	bwMaxBody       = 1 << 20
	bwMaxImportBody = 32 << 20
)

type bwUser struct {
	UserID         int64
	UUID           string
	Email          string
	MasterHash     string
	Hint           string
	Kdf            int
	KdfIterations  int
	KdfMemory      sql.NullInt64
	KdfParallelism sql.NullInt64
	AKey           string
	KeyID          string
	AccountKeys    bwAccountKeys
	SecurityStamp  string
	Revision       int64
	Created        int64
}

// bwAccountKeys holds the account's key pairs (v1: RSA only; v2 adds a
// signature key pair and security state).
type bwAccountKeys struct {
	PrivateKey         string `json:"privateKey,omitempty"`
	PublicKey          string `json:"publicKey,omitempty"`
	SignedPublicKey    string `json:"signedPublicKey,omitempty"`
	SignatureAlgorithm string `json:"signatureAlgorithm,omitempty"`
	SigningKey         string `json:"signingKey,omitempty"`
	VerifyingKey       string `json:"verifyingKey,omitempty"`
	SecurityState      string `json:"securityState,omitempty"`
	SecurityVersion    int    `json:"securityVersion,omitempty"`
}

const bwUserCols = `user_id, uuid, email, master_hash, hint, kdf, kdf_iterations, kdf_memory, kdf_parallelism, akey, key_id, account_keys, security_stamp, revision, created`

func scanBWUser(row interface{ Scan(...any) error }) (*bwUser, error) {
	u := &bwUser{}
	var keys string
	if err := row.Scan(&u.UserID, &u.UUID, &u.Email, &u.MasterHash, &u.Hint, &u.Kdf, &u.KdfIterations, &u.KdfMemory,
		&u.KdfParallelism, &u.AKey, &u.KeyID, &keys, &u.SecurityStamp, &u.Revision, &u.Created); err != nil {
		return nil, err
	}
	json.Unmarshal([]byte(keys), &u.AccountKeys)
	return u, nil
}

func (s *Server) bwUserByID(uid int64) (*bwUser, error) {
	return scanBWUser(s.db.QueryRow(`SELECT `+bwUserCols+` FROM bw_users WHERE user_id=?`, uid))
}

func (s *Server) bwUserByEmail(email string) (*bwUser, error) {
	return scanBWUser(s.db.QueryRow(`SELECT `+bwUserCols+` FROM bw_users WHERE email=?`, normEmail(email)))
}

func normEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

func nowMS() int64 { return time.Now().UnixMilli() }

func bwDate(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000000Z")
}

func (s *Server) bwTouch(uid int64) {
	s.db.Exec(`UPDATE bw_users SET revision=? WHERE user_id=?`, nowMS(), uid)
}

// --- JSON helpers (clients send camelCase, some older ones PascalCase) ---

type jmap map[string]any

func (m jmap) get(key string) any {
	if v, ok := m[key]; ok {
		return v
	}
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return nil
}

func (m jmap) str(key string) string {
	s, _ := m.get(key).(string)
	return s
}

func (m jmap) obj(key string) jmap {
	o, _ := m.get(key).(map[string]any)
	return o
}

func (m jmap) num(key string) (int64, bool) {
	switch v := m.get(key).(type) {
	case float64:
		return int64(v), true
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		return n, err == nil
	}
	return 0, false
}

func (m jmap) boolean(key string) bool {
	b, _ := m.get(key).(bool)
	return b
}

// lcFirstKeys converts PascalCase keys to camelCase, recursively.
func lcFirstKeys(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if k != "" {
				r, n := utf8.DecodeRuneInString(k)
				k = strings.ToLower(string(r)) + k[n:]
			}
			out[k] = lcFirstKeys(val)
		}
		return out
	case []any:
		for i := range t {
			t[i] = lcFirstKeys(t[i])
		}
	}
	return v
}

func readBWJSON(r *http.Request, limit int64) (jmap, error) {
	var m map[string]any
	if err := json.NewDecoder(io.LimitReader(r.Body, limit)).Decode(&m); err != nil {
		if err == io.EOF { // empty body
			return jmap{}, nil
		}
		return nil, errors.New("invalid JSON body")
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

func bwErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"message":           msg,
		"error":             "",
		"error_description": "",
		"validationErrors":  map[string]any{"": []string{msg}},
		"errorModel":        map[string]any{"message": msg, "object": "error"},
		"exceptionMessage":  nil,
		"object":            "error",
	})
}

func bwGrantErr(w http.ResponseWriter, desc, msg string) {
	writeJSON(w, http.StatusBadRequest, map[string]any{
		"error":             "invalid_grant",
		"error_description": desc,
		"ErrorModel":        map[string]any{"Message": msg, "Object": "error"},
	})
}

func bwList(items []any) map[string]any {
	if items == nil {
		items = []any{}
	}
	return map[string]any{"data": items, "object": "list", "continuationToken": nil}
}

// --- JWT (HS256) ---

func (s *Server) bwJWTKey() []byte {
	m := hmac.New(sha256.New, []byte(s.secret))
	m.Write([]byte("bitwarden-jwt"))
	return m.Sum(nil)
}

var b64url = base64.RawURLEncoding

func (s *Server) bwSign(claims map[string]any) string {
	head := b64url.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	body, _ := json.Marshal(claims)
	msg := head + "." + b64url.EncodeToString(body)
	m := hmac.New(sha256.New, s.bwJWTKey())
	m.Write([]byte(msg))
	return msg + "." + b64url.EncodeToString(m.Sum(nil))
}

func (s *Server) bwVerify(token string) (jmap, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, false
	}
	m := hmac.New(sha256.New, s.bwJWTKey())
	m.Write([]byte(parts[0] + "." + parts[1]))
	sig, err := b64url.DecodeString(parts[2])
	if err != nil || !hmac.Equal(sig, m.Sum(nil)) {
		return nil, false
	}
	body, err := b64url.DecodeString(parts[1])
	if err != nil {
		return nil, false
	}
	var claims map[string]any
	if json.Unmarshal(body, &claims) != nil {
		return nil, false
	}
	c := jmap(claims)
	if exp, ok := c.num("exp"); !ok || time.Now().Unix() >= exp {
		return nil, false
	}
	return c, true
}

// --- routing ---

func bwCORS(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	for _, p := range []string{"chrome-extension://", "moz-extension://", "safari-web-extension://"} {
		if strings.HasPrefix(origin, p) {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, Device-Type, Bitwarden-Client-Name, "+
				"Bitwarden-Client-Version, Auth-Email, X-Request-Email, X-Device-Identifier, Is-Prerelease, Cache-Control, Pragma")
			h.Set("Access-Control-Max-Age", "3600")
			h.Add("Vary", "Origin")
			return
		}
	}
}

func (s *Server) bwPublicURL(r *http.Request) string {
	base := s.baseURL(r)
	if s.configuredBaseURL() == "" {
		base += s.prefix
	}
	return base + bwPrefix
}

func (s *Server) handleBitwarden(w http.ResponseWriter, r *http.Request, p string) {
	bwCORS(w, r)
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	switch {
	case (p == "" || p == "/") && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		// The apps send users here for features of the web vault (e.g.
		// importing), which this server doesn't provide.
		s.bwLandingPage(w, r)
	case p == "/alive" || p == "/api/alive" || p == "/api/now":
		writeJSON(w, 200, time.Now().UTC().Format(time.RFC3339Nano))
	case p == "/api/config" || p == "/config":
		s.bwConfig(w, r)
	case p == "/api/version":
		writeJSON(w, 200, bwServerVersion)
	case p == "/identity/accounts/prelogin" || p == "/identity/accounts/prelogin/password" || p == "/api/accounts/prelogin":
		s.bwPrelogin(w, r)
	case p == "/identity/connect/token":
		s.bwToken(w, r)
	case p == "/identity/accounts/register/send-verification-email":
		s.bwRegisterStart(w, r)
	case p == "/identity/accounts/register/finish":
		s.bwRegisterFinish(w, r)
	case p == "/api/devices/knowndevice":
		s.bwKnownDevice(w, r)
	case strings.HasPrefix(p, "/api/"):
		s.bwAPI(w, r, p[len("/api"):])
	default:
		// /icons/…, /notifications/hub…, the web vault: not provided.
		bwErr(w, http.StatusNotFound, "Not found.")
	}
}

func (s *Server) bwConfig(w http.ResponseWriter, r *http.Request) {
	u := s.bwPublicURL(r)
	writeJSON(w, 200, map[string]any{
		"version":  bwServerVersion,
		"gitHash":  nil,
		"server":   map[string]any{"name": "talanor", "url": "https://github.com/"},
		"settings": map[string]any{"disableUserRegistration": false},
		"environment": map[string]any{
			"vault":         u,
			"api":           u + "/api",
			"identity":      u + "/identity",
			"notifications": u + "/notifications",
			"sso":           "",
			"cloudRegion":   nil,
		},
		"push":          map[string]any{"pushTechnology": 0, "vapidPublicKey": nil},
		"featureStates": map[string]any{},
		"communication": nil,
		"object":        "config",
	})
}

// --- identity ---

func nullInt(n sql.NullInt64) any {
	if !n.Valid {
		return nil
	}
	return n.Int64
}

func (s *Server) bwPrelogin(w http.ResponseWriter, r *http.Request) {
	in, err := readBWJSON(r, bwMaxBody)
	if err != nil {
		bwErr(w, 400, err.Error())
		return
	}
	kdf, iter := 0, 600000
	var mem, par any
	if u, err := s.bwUserByEmail(in.str("email")); err == nil {
		kdf, iter = u.Kdf, u.KdfIterations
		mem, par = u.kdfFields()
	}
	writeJSON(w, 200, map[string]any{
		"kdf": kdf, "kdfIterations": iter, "kdfMemory": mem, "kdfParallelism": par,
		"kdfSettings": map[string]any{"kdfType": kdf, "iterations": iter, "memory": mem, "parallelism": par},
		"salt":        nil,
	})
}

type bwKdf struct {
	Type, Iterations int
	Memory, Parallel sql.NullInt64
}

// parseKdf reads either {kdf, kdfIterations, …} or {kdfType, iterations, …}.
func parseKdf(m jmap) (bwKdf, error) {
	var k bwKdf
	t, ok := m.num("kdfType")
	if !ok {
		t, ok = m.num("kdf")
	}
	it, ok2 := m.num("iterations")
	if !ok2 {
		it, ok2 = m.num("kdfIterations")
	}
	if !ok || !ok2 {
		return k, errors.New("KDF settings are missing.")
	}
	k.Type, k.Iterations = int(t), int(it)
	mem, okm := m.num("memory")
	if !okm {
		mem, okm = m.num("kdfMemory")
	}
	par, okp := m.num("parallelism")
	if !okp {
		par, okp = m.num("kdfParallelism")
	}
	switch k.Type {
	case 0:
		if k.Iterations < 100000 || k.Iterations > 2000000 {
			return k, errors.New("PBKDF2 KDF iterations must be between 100000 and 2000000.")
		}
	case 1:
		if k.Iterations < 1 || k.Iterations > 10 {
			return k, errors.New("Argon2 KDF iterations must be between 1 and 10.")
		}
		if !okm || mem < 15 || mem > 1024 {
			return k, errors.New("Argon2 memory must be between 15 MB and 1024 MB.")
		}
		if !okp || par < 1 || par > 16 {
			return k, errors.New("Argon2 parallelism must be between 1 and 16.")
		}
		k.Memory = sql.NullInt64{Int64: mem, Valid: true}
		k.Parallel = sql.NullInt64{Int64: par, Valid: true}
	default:
		return k, errors.New("Unsupported KDF type.")
	}
	return k, nil
}

// parseAccountKeys reads accountKeys (v2 format) or userAsymmetricKeys/keys.
func parseAccountKeys(in jmap) (bwAccountKeys, error) {
	var k bwAccountKeys
	if ak := in.obj("accountKeys"); ak != nil {
		k.PrivateKey, k.PublicKey = ak.str("userKeyEncryptedAccountPrivateKey"), ak.str("accountPublicKey")
		if kp := ak.obj("publicKeyEncryptionKeyPair"); kp != nil {
			k.PrivateKey, k.PublicKey, k.SignedPublicKey = kp.str("wrappedPrivateKey"), kp.str("publicKey"), kp.str("signedPublicKey")
		}
		sk, ss := ak.obj("signatureKeyPair"), ak.obj("securityState")
		if (sk != nil) != (ss != nil) || (sk != nil) != (k.SignedPublicKey != "") {
			return k, errors.New("Invalid account keys: the signed public key, signature key pair and security state must either all be present or all be absent")
		}
		if sk != nil {
			k.SignatureAlgorithm, k.SigningKey, k.VerifyingKey = sk.str("signatureAlgorithm"), sk.str("wrappedSigningKey"), sk.str("verifyingKey")
			k.SecurityState = ss.str("securityState")
			v, _ := ss.num("securityVersion")
			k.SecurityVersion = int(v)
			if k.SigningKey == "" || k.VerifyingKey == "" || k.SecurityState == "" {
				return k, errors.New("Invalid signature key pair.")
			}
		}
	} else if kp := in.obj("userAsymmetricKeys"); kp != nil {
		k.PrivateKey, k.PublicKey = kp.str("encryptedPrivateKey"), kp.str("publicKey")
	} else if kp := in.obj("keys"); kp != nil {
		k.PrivateKey, k.PublicKey = kp.str("encryptedPrivateKey"), kp.str("publicKey")
	}
	if (k.PrivateKey == "") != (k.PublicKey == "") {
		return k, errors.New("Both the private and the public key are required.")
	}
	return k, nil
}

// bwOpenSignup reports whether email has an open registration window and
// returns the talanor user it belongs to.
func (s *Server) bwOpenSignup(email string) (int64, bool) {
	var uid int64
	err := s.db.QueryRow(`SELECT s.user_id FROM bw_signup s JOIN users u ON u.id=s.user_id
		WHERE s.email=? AND s.expires>? AND lower(trim(u.email))=s.email
		AND NOT EXISTS (SELECT 1 FROM bw_users b WHERE b.user_id=s.user_id OR b.email=s.email)`,
		normEmail(email), time.Now().Unix()).Scan(&uid)
	return uid, err == nil
}

func (s *Server) bwRegisterStart(w http.ResponseWriter, r *http.Request) {
	in, err := readBWJSON(r, bwMaxBody)
	if err != nil {
		bwErr(w, 400, err.Error())
		return
	}
	email := normEmail(in.str("email"))
	if _, ok := s.bwOpenSignup(email); !ok {
		time.Sleep(time.Second)
		bwErr(w, 400, "Registration is not open for this email. Log in to the web interface, open Passwords and click \"Enable Bitwarden\" first.")
		return
	}
	token := s.bwSign(map[string]any{
		"iss": "talanor|register", "sub": email, "exp": time.Now().Add(bwSignupWindow).Unix(),
	})
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, 200, token)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, token)
}

func (s *Server) bwRegisterFinish(w http.ResponseWriter, r *http.Request) {
	in, err := readBWJSON(r, bwMaxBody)
	if err != nil {
		bwErr(w, 400, err.Error())
		return
	}
	email := normEmail(in.str("email"))
	claims, ok := s.bwVerify(in.str("emailVerificationToken"))
	if !ok || claims.str("iss") != "talanor|register" || claims.str("sub") != email {
		bwErr(w, 400, "The registration link expired. Please start again.")
		return
	}
	uid, ok := s.bwOpenSignup(email)
	if !ok {
		bwErr(w, 400, "Registration is not open for this email.")
		return
	}
	var hash, akey, keyID string
	var kdf bwKdf
	if auth := in.obj("masterPasswordAuthentication"); auth != nil {
		unlock := in.obj("masterPasswordUnlock")
		if unlock == nil {
			bwErr(w, 400, "masterPasswordUnlock is required.")
			return
		}
		if normEmail(auth.str("salt")) != email || normEmail(unlock.str("salt")) != email {
			bwErr(w, 422, "Unexpected RegisterData format")
			return
		}
		hash = auth.str("masterPasswordAuthenticationHash")
		if hash == "" {
			hash = auth.str("hash")
		}
		akey = unlock.str("masterKeyWrappedUserKey")
		if akey == "" {
			akey = unlock.str("key")
		}
		keyID = unlock.str("containedKeyId")
		if kdf, err = parseKdf(auth.obj("kdf")); err == nil {
			var k2 bwKdf
			if k2, err = parseKdf(unlock.obj("kdf")); err == nil && k2 != kdf {
				err = errors.New("KDF settings must be equal for authentication and unlock.")
			}
		}
	} else {
		hash, akey = in.str("masterPasswordHash"), in.str("key")
		if akey == "" {
			akey = in.str("userSymmetricKey")
		}
		kdf, err = parseKdf(in)
	}
	if err != nil {
		bwErr(w, 400, err.Error())
		return
	}
	if hash == "" || akey == "" {
		bwErr(w, 400, "The master password hash and the user key are required.")
		return
	}
	keys, err := parseAccountKeys(in)
	if err != nil {
		bwErr(w, 400, err.Error())
		return
	}
	if err := s.bwCreateUser(uid, email, hash, in.str("masterPasswordHint"), kdf, akey, keyID, keys); err != nil {
		s.log.Printf("bitwarden: register %s: %v", email, err)
		bwErr(w, 400, "Registration is not allowed or the account already exists.")
		return
	}
	s.log.Printf("bitwarden: vault created for user id %d", uid)
	writeJSON(w, 200, map[string]any{"object": "register", "captchaBypassToken": ""})
}

func (s *Server) bwCreateUser(uid int64, email, hash, hint string, kdf bwKdf, akey, keyID string, keys bwAccountKeys) error {
	mh, err := bcrypt.GenerateFromPassword([]byte(hash), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	kj, _ := json.Marshal(keys)
	if len(hint) > 50 {
		hint = hint[:50]
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := nowMS()
	if _, err := tx.Exec(`INSERT INTO bw_users(`+bwUserCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		uid, newUUID(), email, string(mh), hint, kdf.Type, kdf.Iterations, kdf.Memory, kdf.Parallel, akey, keyID,
		string(kj), newUUID(), now, now); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM bw_signup WHERE user_id=?`, uid); err != nil {
		return err
	}
	return tx.Commit()
}

func (u *bwUser) checkPassword(hash string) bool {
	return hash != "" && bcryptMatch(u.MasterHash, hash)
}

func (s *Server) bwToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, bwMaxBody)
	if err := r.ParseForm(); err != nil {
		bwGrantErr(w, "invalid_request", "Invalid request.")
		return
	}
	form := func(names ...string) string {
		for _, n := range names {
			if v := r.PostForm.Get(n); v != "" {
				return v
			}
		}
		return ""
	}
	switch form("grant_type", "grantType") {
	case "password":
		att, err := s.beginAttempt(r, acctKey("bw", normEmail(form("username"))))
		if err != nil {
			bwGrantErr(w, "invalid_grant", "Too many failed login attempts. Please try again later.")
			return
		}
		u, err := s.bwUserByEmail(form("username"))
		if err != nil {
			bcryptMatch("", form("password")) // same timing as a wrong password
			bwGrantErr(w, "invalid_username_or_password", "Username or password is incorrect. Try again")
			return
		}
		if !u.checkPassword(form("password")) {
			bwGrantErr(w, "invalid_username_or_password", "Username or password is incorrect. Try again")
			return
		}
		att.done(true)
		ident := form("device_identifier", "deviceIdentifier")
		if ident == "" || len(ident) > 64 {
			bwGrantErr(w, "invalid_request", "device_identifier cannot be blank")
			return
		}
		dtype, _ := strconv.Atoi(form("device_type", "deviceType"))
		name := form("device_name", "deviceName")
		if len(name) > 100 {
			name = name[:100]
		}
		refresh := randString(64, alnum)
		now := time.Now().Unix()
		if _, err := s.db.Exec(`INSERT INTO bw_devices(user_id, identifier, type, name, refresh_hash, created, last_seen) VALUES(?,?,?,?,?,?,?)
			ON CONFLICT(user_id, identifier) DO UPDATE SET type=excluded.type, name=excluded.name, refresh_hash=excluded.refresh_hash, last_seen=excluded.last_seen`,
			u.UserID, ident, dtype, name, sha256Hex(refresh), now, now); err != nil {
			s.log.Printf("bitwarden: saving device: %v", err)
			bwErr(w, 500, "Internal error.")
			return
		}
		s.log.Printf("bitwarden: user id %d logged in from %q", u.UserID, name)
		s.bwLoginResponse(w, r, u, ident, dtype, form("client_id", "clientId"), refresh)
	case "refresh_token":
		refresh := form("refresh_token", "refreshToken")
		var uid, last int64
		var ident string
		var dtype int
		err := s.db.QueryRow(`SELECT user_id, identifier, type, last_seen FROM bw_devices WHERE refresh_hash=?`, sha256Hex(refresh)).
			Scan(&uid, &ident, &dtype, &last)
		if err != nil || refresh == "" || time.Since(time.Unix(last, 0)) > bwRefreshIdle {
			bwGrantErr(w, "invalid_grant", "Your session has expired. Please log in again.")
			return
		}
		u, err := s.bwUserByID(uid)
		if err != nil {
			bwGrantErr(w, "invalid_grant", "Your session has expired. Please log in again.")
			return
		}
		s.db.Exec(`UPDATE bw_devices SET last_seen=? WHERE user_id=? AND identifier=?`, time.Now().Unix(), uid, ident)
		access, exp := s.bwAccessToken(r, u, ident, dtype, form("client_id", "clientId"))
		writeJSON(w, 200, map[string]any{
			"access_token": access, "expires_in": exp, "token_type": "Bearer",
			"refresh_token": refresh, "scope": "api offline_access",
		})
	default:
		bwGrantErr(w, "unsupported_grant_type", "Unsupported grant type.")
	}
}

func (s *Server) bwAccessToken(r *http.Request, u *bwUser, ident string, dtype int, clientID string) (string, int) {
	gu, _ := s.userByID(u.UserID)
	name := ""
	if gu != nil {
		name = gu.DisplayName
	}
	now := time.Now()
	if clientID == "" {
		clientID = "mobile"
	}
	return s.bwSign(map[string]any{
		"nbf": now.Unix(), "exp": now.Add(bwAccessTTL).Unix(), "iss": s.bwPublicURL(r) + "|login",
		"sub": u.UUID, "premium": true, "name": name, "email": u.Email, "email_verified": true,
		"sstamp": u.SecurityStamp, "device": ident, "devicetype": strconv.Itoa(dtype), "client_id": clientID,
		"scope": []string{"api", "offline_access"}, "amr": []string{"Application"},
	}), int(bwAccessTTL.Seconds())
}

func (u *bwUser) kdfFields() (any, any) {
	return nullInt(u.KdfMemory), nullInt(u.KdfParallelism)
}

func (u *bwUser) accountKeysJSON() any {
	k := u.AccountKeys
	if k.PrivateKey == "" {
		return nil
	}
	var signed, sig, state any
	if k.SigningKey != "" {
		signed = k.SignedPublicKey
		sig = map[string]any{"wrappedSigningKey": k.SigningKey, "verifyingKey": k.VerifyingKey, "object": "signatureKeyPair"}
		state = map[string]any{"securityState": k.SecurityState, "securityVersion": k.SecurityVersion}
	}
	return map[string]any{
		"publicKeyEncryptionKeyPair": map[string]any{
			"wrappedPrivateKey": k.PrivateKey, "publicKey": k.PublicKey, "signedPublicKey": signed,
			"object": "publicKeyEncryptionKeyPair",
		},
		"signatureKeyPair": sig,
		"securityState":    state,
		"object":           "privateKeys",
	}
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *Server) bwLoginResponse(w http.ResponseWriter, r *http.Request, u *bwUser, ident string, dtype int, clientID, refresh string) {
	access, exp := s.bwAccessToken(r, u, ident, dtype, clientID)
	mem, par := u.kdfFields()
	writeJSON(w, 200, map[string]any{
		"access_token":         access,
		"expires_in":           exp,
		"token_type":           "Bearer",
		"refresh_token":        refresh,
		"Key":                  u.AKey,
		"PrivateKey":           nullStr(u.AccountKeys.PrivateKey),
		"Kdf":                  u.Kdf,
		"KdfIterations":        u.KdfIterations,
		"KdfMemory":            mem,
		"KdfParallelism":       par,
		"ForcePasswordReset":   false,
		"ResetMasterPassword":  false,
		"MasterPasswordPolicy": map[string]any{"Object": "masterPasswordPolicy"},
		"scope":                "api offline_access",
		"AccountKeys":          u.accountKeysJSON(),
		"UserDecryptionOptions": map[string]any{
			"HasMasterPassword": true,
			"MasterPasswordUnlock": map[string]any{
				"Kdf":                       map[string]any{"KdfType": u.Kdf, "Iterations": u.KdfIterations, "Memory": mem, "Parallelism": par},
				"MasterKeyEncryptedUserKey": u.AKey,
				"MasterKeyWrappedUserKey":   u.AKey,
				"Salt":                      u.Email,
			},
			"Object": "userDecryptionOptions",
		},
	})
}

func (s *Server) bwKnownDevice(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimRight(r.Header.Get("X-Request-Email"), "=")
	email, err := b64url.DecodeString(raw)
	ident := r.Header.Get("X-Device-Identifier")
	if err != nil || ident == "" {
		bwErr(w, 400, "X-Request-Email and X-Device-Identifier are required.")
		return
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM bw_devices d JOIN bw_users b ON b.user_id=d.user_id WHERE b.email=? AND d.identifier=?`,
		normEmail(string(email)), ident).Scan(&n)
	writeJSON(w, 200, n > 0)
}

// --- authentication of API requests ---

type bwAuth struct {
	u      *bwUser
	device string
}

func (s *Server) bwAuthenticate(r *http.Request) *bwAuth {
	h := r.Header.Get("Authorization")
	if len(h) < 8 || !strings.EqualFold(h[:7], "bearer ") {
		return nil
	}
	c, ok := s.bwVerify(strings.TrimSpace(h[7:]))
	if !ok || !strings.HasSuffix(c.str("iss"), "|login") {
		return nil
	}
	var u *bwUser
	var err error
	if u, err = scanBWUser(s.db.QueryRow(`SELECT `+bwUserCols+` FROM bw_users WHERE uuid=?`, c.str("sub"))); err != nil {
		return nil
	}
	if subtle.ConstantTimeCompare([]byte(c.str("sstamp")), []byte(u.SecurityStamp)) != 1 {
		return nil
	}
	var n int
	if s.db.QueryRow(`SELECT COUNT(*) FROM bw_devices WHERE user_id=? AND identifier=?`, u.UserID, c.str("device")).Scan(&n); n == 0 {
		return nil // device was revoked
	}
	return &bwAuth{u: u, device: c.str("device")}
}

// --- web page support ---

type bwDevice struct {
	Identifier string
	Type       int
	Name       string
	Created    int64
	LastSeen   int64
}

func (s *Server) bwDevices(uid int64) []bwDevice {
	rows, err := s.db.Query(`SELECT identifier, type, name, created, last_seen FROM bw_devices WHERE user_id=? ORDER BY last_seen DESC`, uid)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []bwDevice
	for rows.Next() {
		var d bwDevice
		if rows.Scan(&d.Identifier, &d.Type, &d.Name, &d.Created, &d.LastSeen) == nil {
			out = append(out, d)
		}
	}
	return out
}

// EnableBitwardenSignup opens the registration window for the user's
// current email address.
func (s *Server) EnableBitwardenSignup(u *User) (time.Time, error) {
	email := normEmail(u.Email)
	if email == "" || !strings.Contains(email, "@") {
		return time.Time{}, errors.New("set an email address in your account settings first")
	}
	if _, err := s.bwUserByID(u.ID); err == nil {
		return time.Time{}, errors.New("a Bitwarden vault already exists")
	}
	if _, err := s.bwUserByEmail(email); err == nil {
		return time.Time{}, errors.New("this email address is already used by another Bitwarden vault")
	}
	exp := time.Now().Add(bwSignupWindow)
	_, err := s.db.Exec(`INSERT INTO bw_signup(user_id, email, expires) VALUES(?,?,?)
		ON CONFLICT(user_id) DO UPDATE SET email=excluded.email, expires=excluded.expires`, u.ID, email, exp.Unix())
	return exp, err
}

func (s *Server) bwSignupExpiry(uid int64) (time.Time, bool) {
	var exp int64
	if err := s.db.QueryRow(`SELECT expires FROM bw_signup WHERE user_id=? AND expires>?`, uid, time.Now().Unix()).Scan(&exp); err != nil {
		return time.Time{}, false
	}
	return time.Unix(exp, 0), true
}

// RevokeBitwardenDevice logs a device out (its refresh and access tokens stop working).
func (s *Server) RevokeBitwardenDevice(uid int64, ident string) error {
	_, err := s.db.Exec(`DELETE FROM bw_devices WHERE user_id=? AND identifier=?`, uid, ident)
	return err
}

// ResetBitwarden deletes the user's Bitwarden vault, devices and keys.
func (s *Server) ResetBitwarden(uid int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range []string{"bw_ciphers", "bw_folders", "bw_devices", "bw_signup", "bw_users"} {
		if _, err := tx.Exec(`DELETE FROM `+t+` WHERE user_id=?`, uid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Server) bwPageData(r *http.Request, u *User) *bwPage {
	p := &bwPage{URL: s.bwPublicURL(r), Email: normEmail(u.Email)}
	if bu, err := s.bwUserByID(u.ID); err == nil {
		p.Vault, p.Email = true, bu.Email
		s.db.QueryRow(`SELECT COUNT(*) FROM bw_ciphers WHERE user_id=? AND deleted IS NULL`, u.ID).Scan(&p.Items)
		p.Devices = s.bwDevices(u.ID)
		return p
	}
	if exp, ok := s.bwSignupExpiry(u.ID); ok {
		p.Open, p.Until = true, exp.Format("15:04")
	}
	return p
}

var bwLandingTmpl = template.Must(template.New("bw").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Bitwarden – {{.Name}}</title>
<style>
:root{--bg:#0E1626;--fg:#E8ECF4;--muted:#8FA0BC;--card:#1A2438;--line:#26344F;--c:#F7B547;color-scheme:dark}
@media (prefers-color-scheme: light){:root{--bg:#F2F5FA;--fg:#1C2333;--muted:#5A6B85;--card:#fff;--line:#E3E9F2;--c:#9A5A00;color-scheme:light}}
body{margin:0;background:var(--bg);color:var(--fg);font-family:Inter,system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;line-height:1.5}
main{max-width:620px;margin:32px auto;padding:0 16px}
.card{background:var(--card);border:1px solid var(--line);border-radius:12px;padding:18px 20px;box-shadow:0 12px 32px -18px rgba(0,0,0,.6)}
h1{font-size:21px;margin:0 0 10px}h2{font-size:16px;margin:18px 0 6px}
a{color:var(--c)}code{word-break:break-all}.muted{color:var(--muted);font-size:14px}
</style></head><body><main><div class="card">
<h1>Bitwarden on {{.Name}}</h1>
<p>This server works with the Bitwarden apps, but it doesn't include the Bitwarden <b>web vault</b>. Links from the apps to the web vault (such as <b>Import</b> in the mobile apps) end up here.</p>
<h2>Importing passwords</h2>
<ul>
<li><b>Browser extension:</b> Settings → Vault → Import items.</li>
<li><b>Desktop app:</b> File → Import data.</li>
<li><b>CLI:</b> <code>bw import &lt;format&gt; &lt;file&gt;</code>, for example <code>bw import bitwardencsv passwords.csv</code>.</li>
</ul>
<p>Imported items appear on your phone after the next sync.</p>
<h2>Server URL for the apps</h2>
<p><code>{{.URL}}</code></p>
<p class="muted">Account setup and logged-in devices: <a href="{{.Passwords}}">Passwords page</a>.</p>
</div></main></body></html>`))

func (s *Server) bwLandingPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	bwLandingTmpl.Execute(w, map[string]string{
		"Name": s.name(), "URL": s.bwPublicURL(r), "Passwords": s.prefix + "/index.php/apps/passwords/",
	})
}
