package server

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"
)

// cborEnc encodes the few CBOR types an authenticator writes.
func cborEnc(v any) []byte {
	head := func(major byte, n uint64) []byte {
		switch {
		case n < 24:
			return []byte{major<<5 | byte(n)}
		case n < 256:
			return []byte{major<<5 | 24, byte(n)}
		case n < 65536:
			return binary.BigEndian.AppendUint16([]byte{major<<5 | 25}, uint16(n))
		default:
			return binary.BigEndian.AppendUint32([]byte{major<<5 | 26}, uint32(n))
		}
	}
	switch x := v.(type) {
	case int:
		if x < 0 {
			return head(1, uint64(-1-x))
		}
		return head(0, uint64(x))
	case []byte:
		return append(head(2, uint64(len(x))), x...)
	case string:
		return append(head(3, uint64(len(x))), x...)
	case map[any]any:
		keys := make([]any, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return string(cborEnc(keys[i])) < string(cborEnc(keys[j])) })
		out := head(5, uint64(len(x)))
		for _, k := range keys {
			out = append(out, cborEnc(k)...)
			out = append(out, cborEnc(x[k])...)
		}
		return out
	}
	panic("cborEnc: unsupported type")
}

// softKey is a software authenticator with one P-256 passkey.
type softKey struct {
	priv   *ecdsa.PrivateKey
	credID []byte
	count  uint32
	handle []byte
}

func newSoftKey() *softKey {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	id := make([]byte, 16)
	rand.Read(id)
	return &softKey{priv: k, credID: id}
}

func (k *softKey) authData(rpID string, flags byte, withCred bool) []byte {
	h := sha256.Sum256([]byte(rpID))
	b := append([]byte{}, h[:]...)
	b = append(b, flags)
	b = binary.BigEndian.AppendUint32(b, k.count)
	if withCred {
		b = append(b, make([]byte, 16)...) // AAGUID
		b = binary.BigEndian.AppendUint16(b, uint16(len(k.credID)))
		b = append(b, k.credID...)
		b = append(b, cborEnc(map[any]any{1: 2, 3: -7, -1: 1, -2: pad32(k.priv.X.Bytes()), -3: pad32(k.priv.Y.Bytes())})...)
	}
	return b
}

func pad32(b []byte) []byte { return append(make([]byte, 32-len(b)), b...) }

func clientDataFor(typ, challenge, origin string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin, "crossOrigin": false})
	return b
}

func (k *softKey) create(opts map[string]any, origin string) map[string]any {
	pk := opts["publicKey"].(map[string]any)
	rpID := pk["rp"].(map[string]any)["id"].(string)
	k.handle, _ = decodeB64URL(pk["user"].(map[string]any)["id"].(string))
	cdj := clientDataFor("webauthn.create", pk["challenge"].(string), origin)
	ao := cborEnc(map[any]any{"fmt": "none", "attStmt": map[any]any{}, "authData": k.authData(rpID, flagUP|flagUV|flagAT|flagBE, true)})
	return map[string]any{"id": b64url.EncodeToString(k.credID), "rawId": b64url.EncodeToString(k.credID), "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64url.EncodeToString(cdj), "attestationObject": b64url.EncodeToString(ao)}}
}

func (k *softKey) get(challenge, origin, rpID string, flags byte) map[string]any {
	k.count++
	ad := k.authData(rpID, flags, false)
	cdj := clientDataFor("webauthn.get", challenge, origin)
	h := sha256.Sum256(cdj)
	digest := sha256.Sum256(append(append([]byte{}, ad...), h[:]...))
	sig, _ := ecdsa.SignASN1(rand.Reader, k.priv, digest[:])
	return map[string]any{"id": b64url.EncodeToString(k.credID), "rawId": b64url.EncodeToString(k.credID), "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64url.EncodeToString(cdj), "authenticatorData": b64url.EncodeToString(ad),
			"signature": b64url.EncodeToString(sig), "userHandle": b64url.EncodeToString(k.handle)}}
}

func postJSON(t *testing.T, e *testEnv, path string, body any, hdr map[string]string) (*http.Response, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	h := map[string]string{"Content-Type": "application/json"}
	for k, v := range hdr {
		h[k] = v
	}
	resp, out := e.as("", "").do("POST", path, string(b), h)
	var m map[string]any
	json.Unmarshal([]byte(out), &m)
	return resp, m
}

func TestPasskeys(t *testing.T) {
	e := newEnv(t)
	u, _ := url.Parse(e.ts.URL)
	origin, rpID := e.ts.URL, u.Hostname()
	ck, csrf := e.webLogin(t, "alice", "secret")
	reg := map[string]string{"Cookie": ck["Cookie"], "requesttoken": csrf}

	// Adding needs the session's token and the current password.
	if resp, _ := postJSON(t, e, "/index.php/settings/passkeys", map[string]any{"step": "options", "password": "secret"}, map[string]string{"Cookie": ck["Cookie"]}); resp.StatusCode != 403 {
		t.Fatalf("without token: %d", resp.StatusCode)
	}
	if resp, _ := postJSON(t, e, "/index.php/settings/passkeys", map[string]any{"step": "options", "password": "wrong"}, reg); resp.StatusCode != 403 {
		t.Fatalf("wrong password: %d", resp.StatusCode)
	}
	resp, opts := postJSON(t, e, "/index.php/settings/passkeys", map[string]any{"step": "options", "password": "secret"}, reg)
	if resp.StatusCode != 200 || opts["publicKey"].(map[string]any)["rp"].(map[string]any)["id"] != rpID {
		t.Fatalf("options: %d %v", resp.StatusCode, opts)
	}
	key := newSoftKey()
	// A response made for another site is refused.
	bad := key.create(opts, "https://evil.example")
	if resp, out := postJSON(t, e, "/index.php/settings/passkeys", map[string]any{"step": "verify", "id": opts["id"], "credential": bad}, reg); resp.StatusCode != 400 || !strings.Contains(out["error"].(string), "origin") {
		t.Fatalf("foreign origin: %d %v", resp.StatusCode, out)
	}
	resp, opts = postJSON(t, e, "/index.php/settings/passkeys", map[string]any{"step": "options", "password": "secret"}, reg)
	if resp, out := postJSON(t, e, "/index.php/settings/passkeys", map[string]any{"step": "verify", "id": opts["id"], "name": "Laptop", "credential": key.create(opts, origin)}, reg); resp.StatusCode != 200 {
		t.Fatalf("register: %d %v", resp.StatusCode, out)
	}
	page := e.as("", "").expect("GET", "/index.php/settings/user", "", ck, 200)
	mustContain(t, page, "Laptop", "synced between devices", "/index.php/core/passkey.mjs")
	// Excluded on the next registration.
	_, opts = postJSON(t, e, "/index.php/settings/passkeys", map[string]any{"step": "options", "password": "secret"}, reg)
	if ex := opts["publicKey"].(map[string]any)["excludeCredentials"].([]any); len(ex) != 1 {
		t.Fatalf("exclude: %v", ex)
	}

	login := func(flags byte, o string) (*http.Response, map[string]any) {
		_, opts := postJSON(t, e, "/index.php/login/passkey", map[string]any{"step": "options"}, nil)
		ch := opts["publicKey"].(map[string]any)["challenge"].(string)
		return postJSON(t, e, "/index.php/login/passkey", map[string]any{"step": "verify", "id": opts["id"], "redirect": "/index.php/apps/photos/",
			"credential": key.get(ch, o, rpID, flags)}, nil)
	}
	// Logging in.
	resp, out := login(flagUP|flagUV, origin)
	if resp.StatusCode != 200 || out["location"] != "/index.php/apps/photos/" || len(resp.Cookies()) == 0 {
		t.Fatalf("passkey login: %d %v", resp.StatusCode, out)
	}
	c := resp.Cookies()[0]
	e.as("", "").expect("GET", "/index.php/apps/files/", "", map[string]string{"Cookie": c.Name + "=" + c.Value}, 200)

	// Replayed (old challenge), wrong origin, counter going back: refused.
	_, opts = postJSON(t, e, "/index.php/login/passkey", map[string]any{"step": "options"}, nil)
	stale := key.get("AAAA", origin, rpID, flagUP|flagUV)
	if resp, _ := postJSON(t, e, "/index.php/login/passkey", map[string]any{"step": "verify", "id": opts["id"], "credential": stale}, nil); resp.StatusCode != 401 {
		t.Fatalf("wrong challenge: %d", resp.StatusCode)
	}
	if resp, _ := login(flagUP|flagUV, "https://evil.example"); resp.StatusCode != 401 {
		t.Fatalf("wrong origin: %d", resp.StatusCode)
	}
	key.count = 0 // next signature says 1, the server has seen more
	if resp, out := login(flagUP|flagUV, origin); resp.StatusCode != 401 || !strings.Contains(out["error"].(string), "copied") {
		t.Fatalf("counter went back: %d %v", resp.StatusCode, out)
	}
	key.count = 100

	// With 2FA on, a passkey that did not verify the user still needs the code.
	alice, _ := e.s.UserByName("alice")
	if _, err := e.s.totpBegin(alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.totpEnable(alice.ID); err != nil {
		t.Fatal(err)
	}
	resp, out = login(flagUP, origin)
	loc, _ := out["location"].(string)
	if resp.StatusCode != 200 || !strings.HasPrefix(loc, "/index.php/login?challenge=") || len(resp.Cookies()) != 0 {
		t.Fatalf("passkey without UV and 2FA: %d %v", resp.StatusCode, out)
	}
	mustContain(t, e.as("", "").expect("GET", loc, "", nil, 200), "Two-factor authentication", `name="challenge"`)
	if resp, out := login(flagUP|flagUV, origin); resp.StatusCode != 200 || len(resp.Cookies()) == 0 {
		t.Fatalf("passkey with UV and 2FA: %d %v", resp.StatusCode, out)
	}

	// Removed passkeys no longer work.
	var id string
	e.s.db.QueryRow(`SELECT id FROM passkeys`).Scan(&id)
	form := map[string]string{"Content-Type": formHdr, "Cookie": ck["Cookie"]}
	e.as("", "").expect("POST", "/index.php/settings/user", "csrf="+csrf+"&action=passkey-delete&passkey="+id, form, 200)
	if resp, _ := login(flagUP|flagUV, origin); resp.StatusCode != 401 {
		t.Fatalf("removed passkey: %d", resp.StatusCode)
	}
}

func TestWebAuthnPieces(t *testing.T) {
	// Ed25519 keys and signatures.
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	k, err := parseCOSEKey(cborEnc(map[any]any{1: 1, 3: -8, -1: 6, -2: []byte(pub)}))
	if err != nil || !k.verify([]byte("data"), ed25519.Sign(priv, []byte("data"))) || k.verify([]byte("other"), ed25519.Sign(priv, []byte("data"))) {
		t.Fatalf("ed25519: %v", err)
	}
	// Unsupported or broken keys.
	for _, m := range []map[any]any{{1: 2, 3: -7, -1: 2, -2: make([]byte, 32), -3: make([]byte, 32)}, {1: 2, 3: -7, -1: 1, -2: make([]byte, 32), -3: make([]byte, 32)}, {1: 4, 3: -7}} {
		if _, err := parseCOSEKey(cborEnc(m)); err == nil {
			t.Errorf("accepted %v", m)
		}
	}
	// Truncated and hostile CBOR does not panic.
	full := cborEnc(map[any]any{"a": []byte("xyz"), 1: map[any]any{"b": -5}})
	for i := 0; i < len(full); i++ {
		cborDecode(full[:i])
	}
	if _, _, err := cborDecode([]byte{0x9f, 0x01, 0xff}); err == nil { // indefinite array
		t.Error("indefinite length accepted")
	}
	if _, _, err := cborDecode([]byte{0x5b, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}); err == nil { // huge byte string
		t.Error("huge length accepted")
	}
	deep := make([]byte, 100)
	for i := range deep {
		deep[i] = 0x81
	}
	if _, _, err := cborDecode(deep); err == nil {
		t.Error("deep nesting accepted")
	}
}
