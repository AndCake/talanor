package server

// Passkeys: logging in to the web interface with WebAuthn (webauthn.go).
// They are added on the account page (with the current password) and are
// discoverable credentials, so the login page needs no user name: the
// browser offers the passkeys it has for the site, also as autofill of the
// user name field. A passkey that verified the user (PIN, fingerprint,
// face) is enough on its own; otherwise accounts with two-factor
// authentication are asked for their code as after a password.

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const passkeysSchema = `
CREATE TABLE IF NOT EXISTS passkeys (
  id         INTEGER PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  cred_id    BLOB NOT NULL UNIQUE,
  public_key BLOB NOT NULL,
  sign_count INTEGER NOT NULL DEFAULT 0,
  name       TEXT NOT NULL,
  synced     INTEGER NOT NULL DEFAULT 0,
  created    INTEGER NOT NULL,
  last_used  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS passkeys_user ON passkeys(user_id);
`

const passkeyTTL = 5 * time.Minute

type passkeyChallenge struct {
	challenge []byte
	userID    int64 // registration: who adds the passkey
	expires   time.Time
}

type passkeyChallenges struct {
	mu sync.Mutex
	m  map[string]*passkeyChallenge
}

func (pc *passkeyChallenges) add(userID int64) (string, []byte) {
	ch := make([]byte, 32)
	rand.Read(ch)
	id := randString(24, alnum)
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if pc.m == nil {
		pc.m = map[string]*passkeyChallenge{}
	}
	now := time.Now()
	for k, v := range pc.m {
		if now.After(v.expires) {
			delete(pc.m, k)
		}
	}
	if len(pc.m) > 10000 { // flooded: forget the oldest ones
		for k := range pc.m {
			delete(pc.m, k)
			if len(pc.m) <= 5000 {
				break
			}
		}
	}
	pc.m[id] = &passkeyChallenge{challenge: ch, userID: userID, expires: now.Add(passkeyTTL)}
	return id, ch
}

// take returns and forgets a challenge (each one is used once).
func (pc *passkeyChallenges) take(id string) *passkeyChallenge {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	c := pc.m[id]
	delete(pc.m, id)
	if c == nil || time.Now().After(c.expires) {
		return nil
	}
	return c
}

// passkeyOrigin returns the page origin browsers report and the relying
// party id (the host name) for the request.
func (s *Server) passkeyOrigin(r *http.Request) (origin, rpID string) {
	u, err := url.Parse(s.baseURL(r))
	if err != nil {
		return "", ""
	}
	return u.Scheme + "://" + u.Host, u.Hostname()
}

// passkeyHandle is the stable random id of the account inside passkeys.
func (s *Server) passkeyHandle(uid int64) string {
	h := s.userSetting(uid, "passkey.handle", "")
	if h == "" {
		b := make([]byte, 32)
		rand.Read(b)
		h = b64url.EncodeToString(b)
		s.setUserSetting(uid, "passkey.handle", h)
	}
	return h
}

type passkeyInfo struct {
	ID               int64
	Name             string
	Synced           bool
	Created, LastUse int64
}

func (s *Server) listPasskeys(uid int64) []passkeyInfo {
	rows, err := s.db.Query(`SELECT id, name, synced, created, last_used FROM passkeys WHERE user_id=? ORDER BY created`, uid)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []passkeyInfo
	for rows.Next() {
		var p passkeyInfo
		if rows.Scan(&p.ID, &p.Name, &p.Synced, &p.Created, &p.LastUse) == nil {
			out = append(out, p)
		}
	}
	return out
}

type passkeyCredential struct {
	ID       string `json:"id"`
	RawID    string `json:"rawId"`
	Type     string `json:"type"`
	Response struct {
		ClientDataJSON    string `json:"clientDataJSON"`
		AttestationObject string `json:"attestationObject"`
		AuthenticatorData string `json:"authenticatorData"`
		Signature         string `json:"signature"`
		UserHandle        string `json:"userHandle"`
	} `json:"response"`
}

type passkeyRequest struct {
	Step       string            `json:"step"`
	ID         string            `json:"id"`
	Password   string            `json:"password"`
	Code       string            `json:"code"`
	Name       string            `json:"name"`
	Redirect   string            `json:"redirect"`
	Credential passkeyCredential `json:"credential"`
}

func readPasskeyRequest(w http.ResponseWriter, r *http.Request) (*passkeyRequest, bool) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST only."})
		return nil, false
	}
	var in passkeyRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request."})
		return nil, false
	}
	return &in, true
}

// handlePasskeyLogin: POST /index.php/login/passkey {step: "options"} and
// {step: "verify", id, credential, redirect}.
func (s *Server) handlePasskeyLogin(w http.ResponseWriter, r *http.Request) {
	in, ok := readPasskeyRequest(w, r)
	if !ok {
		return
	}
	origin, rpID := s.passkeyOrigin(r)
	switch in.Step {
	case "options":
		id, ch := s.passkeys.add(0)
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "publicKey": map[string]any{
			"challenge": b64url.EncodeToString(ch), "rpId": rpID, "timeout": int(passkeyTTL.Milliseconds()),
			"userVerification": "preferred", "allowCredentials": []any{},
		}})
	case "verify":
		fail := func(status int, msg string) { writeJSON(w, status, map[string]string{"error": msg}) }
		att, err := s.beginAttempt(r)
		if err != nil {
			fail(http.StatusTooManyRequests, "Too many failed attempts. Please try again later.")
			return
		}
		c := s.passkeys.take(in.ID)
		if c == nil || c.userID != 0 {
			att.done(false)
			fail(http.StatusBadRequest, "The login took too long. Please try again.")
			return
		}
		credID, err1 := decodeB64URL(in.Credential.RawID)
		cdj, err2 := decodeB64URL(in.Credential.Response.ClientDataJSON)
		authData, err3 := decodeB64URL(in.Credential.Response.AuthenticatorData)
		sig, err4 := decodeB64URL(in.Credential.Response.Signature)
		if err := errors.Join(err1, err2, err3, err4); err != nil || len(credID) == 0 {
			att.done(false)
			fail(http.StatusBadRequest, "Invalid passkey response.")
			return
		}
		var (
			pkID, uid int64
			pub       []byte
			count     uint32
		)
		err = s.db.QueryRow(`SELECT id, user_id, public_key, sign_count FROM passkeys WHERE cred_id=?`, credID).Scan(&pkID, &uid, &pub, &count)
		if err == sql.ErrNoRows {
			att.done(false)
			fail(http.StatusUnauthorized, "This passkey is not known here (it may have been removed from the account).")
			return
		} else if err != nil {
			s.serverError(w, err)
			return
		}
		if h := in.Credential.Response.UserHandle; h != "" {
			got, _ := decodeB64URL(h)
			want, _ := decodeB64URL(s.passkeyHandle(uid))
			if string(got) != string(want) {
				att.done(false)
				fail(http.StatusUnauthorized, "The passkey does not belong to this account.")
				return
			}
		}
		a, err := verifyAssertion(cdj, authData, sig, c.challenge, pub, origin, rpID)
		if err != nil {
			att.done(false)
			s.log.Printf("passkey login from %s: %v", s.clientIP(r), err)
			fail(http.StatusUnauthorized, "The passkey could not be checked.")
			return
		}
		if count > 0 && a.signCount > 0 && a.signCount <= count {
			att.done(false)
			s.log.Printf("passkey %d: signature counter went back (%d after %d): possibly a copied authenticator", pkID, a.signCount, count)
			fail(http.StatusUnauthorized, "This passkey looks copied; it was refused. Remove it from your account and add it again.")
			return
		}
		u, err := s.userByID(uid)
		if err != nil {
			att.done(false)
			fail(http.StatusUnauthorized, "The account no longer exists.")
			return
		}
		att.done(true)
		s.db.Exec(`UPDATE passkeys SET sign_count=?, last_used=? WHERE id=?`, a.signCount, time.Now().Unix(), pkID)
		redirect := safeRedirect(s.prefix, in.Redirect)
		if !a.verified && s.totpEnabled(u.ID) {
			ch := s.logins.add(&pendingLogin{userID: u.ID, kind: "web", redirect: in.Redirect, needCode: true})
			writeJSON(w, http.StatusOK, map[string]any{"location": s.prefix + "/index.php/login?challenge=" + url.QueryEscape(ch)})
			return
		}
		if err := s.startWebSession(w, r, u); err != nil {
			s.serverError(w, err)
			return
		}
		if u.Limited && (strings.HasSuffix(redirect, "/apps/files/") || strings.HasSuffix(redirect, "/index.php/")) {
			redirect = s.memberHome()
		}
		writeJSON(w, http.StatusOK, map[string]any{"location": redirect})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Unknown step."})
	}
}

// handlePasskeyRegister: POST /index.php/settings/passkeys (web session,
// request token) {step: "options", password, code} and {step: "verify",
// id, name, credential}.
func (s *Server) handlePasskeyRegister(w http.ResponseWriter, r *http.Request) {
	ws := s.webSessionFromRequest(r)
	if ws == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Please log in again."})
		return
	}
	if !(&Session{ws: ws, CSRF: ws.csrf}).CheckCSRF(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Invalid request."})
		return
	}
	in, ok := readPasskeyRequest(w, r)
	if !ok {
		return
	}
	u := ws.user
	origin, rpID := s.passkeyOrigin(r)
	fail := func(status int, msg string) { writeJSON(w, status, map[string]string{"error": msg}) }
	switch in.Step {
	case "options":
		if _, err := s.checkCredentials(r, u.Username, in.Password, false); err != nil {
			if err == errThrottled {
				fail(http.StatusTooManyRequests, "Too many failed attempts. Please try again later.")
				return
			}
			fail(http.StatusForbidden, "The current password is wrong.")
			return
		}
		id, ch := s.passkeys.add(u.ID)
		exclude := []any{}
		rows, err := s.db.Query(`SELECT cred_id FROM passkeys WHERE user_id=?`, u.ID)
		if err == nil {
			for rows.Next() {
				var c []byte
				if rows.Scan(&c) == nil {
					exclude = append(exclude, map[string]any{"type": "public-key", "id": b64url.EncodeToString(c)})
				}
			}
			rows.Close()
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "publicKey": map[string]any{
			"challenge": b64url.EncodeToString(ch),
			"rp":        map[string]any{"id": rpID, "name": s.name()},
			"user":      map[string]any{"id": s.passkeyHandle(u.ID), "name": u.Username, "displayName": u.DisplayName},
			"pubKeyCredParams": []any{
				map[string]any{"type": "public-key", "alg": -7},
				map[string]any{"type": "public-key", "alg": -8},
				map[string]any{"type": "public-key", "alg": -257},
			},
			"authenticatorSelection": map[string]any{"residentKey": "required", "requireResidentKey": true, "userVerification": "preferred"},
			"excludeCredentials":     exclude,
			"attestation":            "none",
			"timeout":                int(passkeyTTL.Milliseconds()),
		}})
	case "verify":
		c := s.passkeys.take(in.ID)
		if c == nil || c.userID != u.ID {
			fail(http.StatusBadRequest, "That took too long. Please try again.")
			return
		}
		cdj, err1 := decodeB64URL(in.Credential.Response.ClientDataJSON)
		ao, err2 := decodeB64URL(in.Credential.Response.AttestationObject)
		if err := errors.Join(err1, err2); err != nil {
			fail(http.StatusBadRequest, "Invalid passkey response.")
			return
		}
		reg, err := verifyRegistration(cdj, ao, c.challenge, origin, rpID)
		if err != nil {
			fail(http.StatusBadRequest, "The passkey could not be added: "+err.Error()+".")
			return
		}
		name := strings.TrimSpace(in.Name)
		if name == "" {
			name = "Passkey"
		}
		if utf8.RuneCountInString(name) > 60 {
			name = string([]rune(name)[:60])
		}
		if _, err := s.db.Exec(`INSERT INTO passkeys(user_id, cred_id, public_key, sign_count, name, synced, created) VALUES(?,?,?,?,?,?,?)`,
			u.ID, reg.credID, reg.coseKey, reg.signCount, name, reg.synced, time.Now().Unix()); err != nil {
			fail(http.StatusConflict, "This passkey is already added.")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		fail(http.StatusBadRequest, "Unknown step.")
	}
}

// passkeyAction handles the account page's forms (rename, remove).
func (s *Server) passkeyAction(u *User, r *http.Request) (string, error) {
	id, _ := strconv.ParseInt(r.FormValue("passkey"), 10, 64)
	switch r.FormValue("action") {
	case "passkey-rename":
		name := strings.TrimSpace(r.FormValue("name"))
		if name == "" || utf8.RuneCountInString(name) > 60 {
			return "", errors.New("enter a name of up to 60 characters")
		}
		if res, err := s.db.Exec(`UPDATE passkeys SET name=? WHERE id=? AND user_id=?`, name, id, u.ID); err != nil {
			return "", err
		} else if n, _ := res.RowsAffected(); n == 0 {
			return "", errors.New("no such passkey")
		}
		return "The passkey was renamed.", nil
	case "passkey-delete":
		if res, err := s.db.Exec(`DELETE FROM passkeys WHERE id=? AND user_id=?`, id, u.ID); err != nil {
			return "", err
		} else if n, _ := res.RowsAffected(); n == 0 {
			return "", errors.New("no such passkey")
		}
		return "The passkey was removed. Also delete it in your password manager or device, or it keeps being offered.", nil
	}
	return "", errors.New("unknown action")
}
