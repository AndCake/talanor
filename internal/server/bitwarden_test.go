package server

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// bwTestClient does what the Bitwarden apps do: derive the master key with
// PBKDF2 (salt = email), send only the master password hash, and encrypt
// everything with a random user key ("2." EncStrings, AES-CBC + HMAC).
type bwTestClient struct {
	t        *testing.T
	base     string
	email    string
	pw       string
	iter     int
	userKey  []byte // 64 bytes: enc || mac
	akey     string
	access   string
	refresh  string
	deviceID string
}

func (c *bwTestClient) masterKey() []byte {
	k, err := pbkdf2.Key(sha256.New, c.pw, []byte(c.email), c.iter, 32)
	if err != nil {
		c.t.Fatal(err)
	}
	return k
}

func (c *bwTestClient) hash() string {
	h, _ := pbkdf2.Key(sha256.New, string(c.masterKey()), []byte(c.pw), 1, 32)
	return base64.StdEncoding.EncodeToString(h)
}

func (c *bwTestClient) stretched() []byte {
	mk := c.masterKey()
	enc, _ := hkdf.Expand(sha256.New, mk, "enc", 32)
	mac, _ := hkdf.Expand(sha256.New, mk, "mac", 32)
	return append(enc, mac...)
}

func encString(key, plain []byte) string {
	iv := make([]byte, 16)
	rand.Read(iv)
	pad := 16 - len(plain)%16
	data := append(append([]byte{}, plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	block, _ := aes.NewCipher(key[:32])
	ct := make([]byte, len(data))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, data)
	m := hmac.New(sha256.New, key[32:])
	m.Write(iv)
	m.Write(ct)
	b := base64.StdEncoding
	return "2." + b.EncodeToString(iv) + "|" + b.EncodeToString(ct) + "|" + b.EncodeToString(m.Sum(nil))
}

func decString(key []byte, s string) ([]byte, error) {
	parts := strings.Split(strings.TrimPrefix(s, "2."), "|")
	if len(parts) != 3 {
		return nil, errors.New("bad EncString")
	}
	b := base64.StdEncoding
	iv, _ := b.DecodeString(parts[0])
	ct, _ := b.DecodeString(parts[1])
	mac, _ := b.DecodeString(parts[2])
	m := hmac.New(sha256.New, key[32:])
	m.Write(iv)
	m.Write(ct)
	if !hmac.Equal(mac, m.Sum(nil)) || len(ct)%16 != 0 || len(ct) == 0 {
		return nil, errors.New("MAC mismatch")
	}
	block, _ := aes.NewCipher(key[:32])
	out := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, ct)
	return out[:len(out)-int(out[len(out)-1])], nil
}

func (c *bwTestClient) req(method, path string, body any, hdr map[string]string) (int, []byte) {
	c.t.Helper()
	var rb io.Reader
	ct := ""
	switch b := body.(type) {
	case nil:
	case url.Values:
		rb, ct = strings.NewReader(b.Encode()), "application/x-www-form-urlencoded"
	default:
		j, _ := json.Marshal(b)
		rb, ct = bytes.NewReader(j), "application/json"
	}
	req, _ := http.NewRequest(method, c.base+path, rb)
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	if c.access != "" {
		req.Header.Set("Authorization", "Bearer "+c.access)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func (c *bwTestClient) must(method, path string, body any, status int) jmap {
	c.t.Helper()
	code, out := c.req(method, path, body, nil)
	if code != status {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, code, status, out)
	}
	var m map[string]any
	json.Unmarshal(out, &m)
	return m
}

func (c *bwTestClient) register() (int, []byte) {
	code, tok := c.req("POST", "/identity/accounts/register/send-verification-email",
		map[string]any{"email": c.email, "name": "Alice"}, map[string]string{"Accept": "application/json"})
	if code != 200 {
		return code, tok
	}
	var token string
	json.Unmarshal(tok, &token)
	c.userKey = make([]byte, 64)
	rand.Read(c.userKey)
	c.akey = encString(c.stretched(), c.userKey)
	kdf := map[string]any{"kdfType": 0, "iterations": c.iter}
	return c.req("POST", "/identity/accounts/register/finish", map[string]any{
		"email":                  c.email,
		"emailVerificationToken": token,
		"masterPasswordAuthentication": map[string]any{
			"kdf": kdf, "salt": c.email, "masterPasswordAuthenticationHash": c.hash(),
		},
		"masterPasswordUnlock": map[string]any{
			"kdf": kdf, "salt": c.email, "masterKeyWrappedUserKey": c.akey,
		},
		"userAsymmetricKeys": map[string]any{"publicKey": "cHVibGlj", "encryptedPrivateKey": encString(c.userKey, []byte("private"))},
		"masterPasswordHint": "hint",
	}, nil)
}

func (c *bwTestClient) login() jmap {
	c.t.Helper()
	c.access = ""
	m := c.must("POST", "/identity/connect/token", url.Values{
		"grant_type": {"password"}, "username": {c.email}, "password": {c.hash()}, "scope": {"api offline_access"},
		"client_id": {"cli"}, "deviceType": {"8"}, "deviceIdentifier": {c.deviceID}, "deviceName": {"test"},
	}, 200)
	c.access, c.refresh = m.str("access_token"), m.str("refresh_token")
	return m
}

func TestBitwarden(t *testing.T) {
	e := newEnv(t)
	c := &bwTestClient{t: t, base: e.ts.URL + "/bitwarden", email: "alice@example.com", pw: "correct horse battery", iter: 100000, deviceID: newUUID()}

	// The apps open the web vault URL for import; it explains the alternatives.
	if code, out := c.req("GET", "/", nil, nil); code != 200 || !strings.Contains(string(out), "Import items") {
		t.Fatalf("landing page: %d %s", code, out)
	}

	cfg := c.must("GET", "/api/config", nil, 200)
	if cfg.str("version") == "" || !strings.HasSuffix(cfg.obj("environment").str("api"), "/bitwarden/api") {
		t.Fatalf("config: %v", cfg)
	}
	// Unknown emails get default KDF settings.
	if pre := c.must("POST", "/identity/accounts/prelogin", map[string]any{"email": "nobody@example.com"}, 200); pre.str("kdf") != "" {
		t.Fatalf("prelogin: %v", pre)
	}

	// Registration is refused until the user enables it on the web page.
	if code, _ := c.register(); code != 400 {
		t.Fatalf("registration without window: %d", code)
	}
	cookie, csrf := e.webLogin(t, "alice", "secret")
	anon := e.as("", "")
	form := map[string]string{"Cookie": cookie["Cookie"], "Content-Type": formHdr}
	b := anon.expect("GET", "/index.php/apps/passwords/", "", cookie, 200)
	mustContain(t, b, "Enable Bitwarden", "alice@example.com", "Nextcloud Passwords")
	b = anon.expect("POST", "/index.php/apps/passwords/", "csrf="+csrf+"&action=bw-enable", form, 200)
	mustContain(t, b, "Registration is open", "/bitwarden</code>")
	// Another email can't use alice's window.
	other := &bwTestClient{t: t, base: c.base, email: "mallory@example.com", pw: "x", iter: 100000}
	if code, _ := other.register(); code != 400 {
		t.Fatalf("registration for other email: %d", code)
	}
	if code, out := c.register(); code != 200 {
		t.Fatalf("register: %d %s", code, out)
	}
	if code, _ := c.register(); code != 400 {
		t.Fatal("registered twice")
	}

	pre := c.must("POST", "/identity/accounts/prelogin", map[string]any{"email": "ALICE@example.com"}, 200)
	if n, _ := pre.num("kdfIterations"); n != 100000 {
		t.Fatalf("prelogin: %v", pre)
	}
	// Wrong master password.
	bad := *c
	bad.pw = "wrong"
	if code, _ := bad.req("POST", "/identity/connect/token", url.Values{"grant_type": {"password"}, "username": {c.email},
		"password": {bad.hash()}, "deviceIdentifier": {"x"}}, nil); code != 400 {
		t.Fatalf("wrong password: %d", code)
	}

	tok := c.login()
	// The client unwraps the user key with its master key.
	key, err := decString(c.stretched(), tok.str("Key"))
	if err != nil || !bytes.Equal(key, c.userKey) {
		t.Fatalf("user key: %v", err)
	}
	if tok.obj("UserDecryptionOptions").obj("MasterPasswordUnlock").str("Salt") != c.email {
		t.Fatalf("token response: %v", tok)
	}

	// Newer clients backfill the user key id once.
	c.must("POST", "/api/accounts/key-management/user-key-id", map[string]any{"userKeyId": "kid-1"}, 200)
	c.must("POST", "/api/accounts/key-management/user-key-id", map[string]any{"userKeyId": "kid-2"}, 400)

	sync := c.must("GET", "/api/sync?excludeDomains=true", nil, 200)
	if sync.obj("userDecryption").str("userKeyId") != "kid-1" {
		t.Fatalf("key id: %v", sync.obj("userDecryption"))
	}
	if sync.obj("profile").str("email") != c.email || len(sync.get("ciphers").([]any)) != 0 {
		t.Fatalf("sync: %v", sync)
	}

	// Folder + login item.
	folder := c.must("POST", "/api/folders", map[string]any{"name": encString(c.userKey, []byte("Work"))}, 200)
	item := map[string]any{
		"type": 1, "folderId": folder.str("id"), "name": encString(c.userKey, []byte("Mail")), "notes": nil,
		"favorite": true, "reprompt": 0,
		"login": map[string]any{"username": encString(c.userKey, []byte("me")), "password": encString(c.userKey, []byte("hunter2")),
			"uris": []any{map[string]any{"uri": encString(c.userKey, []byte("https://mail.example.com")), "match": nil}}},
		"fields": []any{map[string]any{"type": 0, "name": encString(c.userKey, []byte("pin")), "value": encString(c.userKey, []byte("1234"))}},
	}
	created := c.must("POST", "/api/ciphers", item, 200)
	id := created.str("id")
	if id == "" || created.str("folderId") != folder.str("id") || created.obj("login").str("uri") == "" {
		t.Fatalf("created: %v", created)
	}
	sync = c.must("GET", "/api/sync", nil, 200)
	ciphers := sync.get("ciphers").([]any)
	if len(ciphers) != 1 || len(sync.get("folders").([]any)) != 1 || sync.get("domains") == nil {
		t.Fatalf("sync after create: %v", sync)
	}
	pw, err := decString(c.userKey, jmap(ciphers[0].(map[string]any)).obj("login").str("password"))
	if err != nil || string(pw) != "hunter2" {
		t.Fatalf("decrypt password: %q %v", pw, err)
	}

	// Update with a stale revision is refused, a current one works.
	item["lastKnownRevisionDate"] = "2000-01-01T00:00:00.000Z"
	c.must("PUT", "/api/ciphers/"+id, item, 400)
	item["lastKnownRevisionDate"] = created.str("revisionDate")
	item["name"] = encString(c.userKey, []byte("Mail 2"))
	c.must("PUT", "/api/ciphers/"+id, item, 200)
	c.must("PUT", "/api/ciphers/"+id+"/partial", map[string]any{"folderId": nil, "favorite": false}, 200)
	if g := c.must("GET", "/api/ciphers/"+id, nil, 200); g.get("folderId") != nil || g.boolean("favorite") {
		t.Fatalf("partial: %v", g)
	}

	// Trash, restore, delete.
	c.must("PUT", "/api/ciphers/"+id+"/delete", nil, 200)
	if g := c.must("GET", "/api/ciphers/"+id, nil, 200); g.str("deletedDate") == "" {
		t.Fatal("not trashed")
	}
	c.must("PUT", "/api/ciphers/"+id+"/restore", nil, 200)
	c.must("DELETE", "/api/ciphers/"+id, nil, 200)
	c.must("GET", "/api/ciphers/"+id, nil, 404)

	// Import with folder relationships.
	c.must("POST", "/api/ciphers/import", map[string]any{
		"folders":             []any{map[string]any{"name": encString(c.userKey, []byte("Imported"))}},
		"ciphers":             []any{map[string]any{"type": 2, "name": encString(c.userKey, []byte("Note")), "secureNote": map[string]any{"type": 0}}},
		"folderRelationships": []any{map[string]any{"key": 0, "value": 0}},
	}, 200)
	list := c.must("GET", "/api/ciphers", nil, 200).get("data").([]any)
	if len(list) != 1 || jmap(list[0].(map[string]any)).str("folderId") == "" {
		t.Fatalf("import: %v", list)
	}
	c.must("DELETE", "/api/folders/"+folder.str("id"), nil, 200)

	// Another talanor user can't see or touch alice's items.
	e.s.CreateUser("bob", "pw", "Bob", "bob@example.com")
	bob := &bwTestClient{t: t, base: c.base, email: "bob@example.com", pw: "bob master pw", iter: 100000, deviceID: newUUID()}
	bb, bcsrf := e.webLogin(t, "bob", "pw")
	anon.expect("POST", "/index.php/apps/passwords/", "csrf="+bcsrf+"&action=bw-enable", map[string]string{"Cookie": bb["Cookie"], "Content-Type": formHdr}, 200)
	if code, out := bob.register(); code != 200 {
		t.Fatalf("bob register: %d %s", code, out)
	}
	bob.login()
	bob.must("GET", "/api/ciphers/"+jmap(list[0].(map[string]any)).str("id"), nil, 404)
	if n := len(bob.must("GET", "/api/sync", nil, 200).get("ciphers").([]any)); n != 0 {
		t.Fatalf("bob sees %d ciphers", n)
	}

	// Refresh token.
	old := c.access
	m := c.must("POST", "/identity/connect/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.refresh}}, 200)
	c.access = m.str("access_token")
	c.must("GET", "/api/accounts/revision-date", nil, 200)

	// Second device, then a password change logs it out.
	second := *c
	second.deviceID = newUUID()
	second.login()
	c.access = old
	newPw := "new master password"
	nc := *c
	nc.pw = newPw
	newAkey := encString(nc.stretched(), c.userKey)
	kdf := map[string]any{"kdfType": 0, "iterations": c.iter}
	c.must("POST", "/api/accounts/password", map[string]any{
		"masterPasswordHash": c.hash(),
		"authenticationData": map[string]any{"kdf": kdf, "salt": c.email, "masterPasswordAuthenticationHash": nc.hash()},
		"unlockData":         map[string]any{"kdf": kdf, "salt": c.email, "masterKeyWrappedUserKey": newAkey},
	}, 200)
	c.must("GET", "/api/sync", nil, 401)      // security stamp changed
	second.must("GET", "/api/sync", nil, 401) // device removed
	second.access = ""
	second.must("POST", "/identity/connect/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {second.refresh}}, 400)
	c.pw = newPw
	tok = c.login()
	if key, err := decString(c.stretched(), tok.str("Key")); err != nil || !bytes.Equal(key, c.userKey) {
		t.Fatalf("user key after password change: %v", err)
	}

	// CORS preflight from a browser extension.
	code, _ := c.req("OPTIONS", "/api/sync", nil, map[string]string{"Origin": "moz-extension://abc", "Access-Control-Request-Method": "GET"})
	if code != 204 {
		t.Fatalf("preflight: %d", code)
	}

	// The web page lists the device; logging it out revokes the token.
	b = anon.expect("GET", "/index.php/apps/passwords/", "", cookie, 200)
	mustContain(t, b, "Delete Bitwarden vault", "1 items")
	anon.expect("POST", "/index.php/apps/passwords/", "csrf="+csrf+"&action=bw-revoke&device="+c.deviceID, form, 200)
	c.must("GET", "/api/sync", nil, 401)
	anon.expect("POST", "/index.php/apps/passwords/", "csrf="+csrf+"&action=bw-reset&confirm=RESET", form, 200)
	c.must("POST", "/identity/connect/token", url.Values{"grant_type": {"password"}, "username": {c.email}, "password": {c.hash()}, "deviceIdentifier": {"x"}}, 400)

	// The Nextcloud Passwords API is unaffected.
	e.expect("GET", "/index.php/apps/passwords/api/1.0/session/request", "", nil, 200)
}
