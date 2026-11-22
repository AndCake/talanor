package server

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"net/http"
	"strings"
	"testing"
)

func TestVaultFormat(t *testing.T) {
	cfg, dk, err := NewVaultConfig("correct horse battery", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UnlockVault(cfg, "wrong"); err != ErrVaultPassphrase {
		t.Fatalf("wrong passphrase: %v", err)
	}
	got, err := UnlockVault(cfg, "correct horse battery")
	if err != nil || !bytes.Equal(got, dk) {
		t.Fatalf("unlock: %v", err)
	}
	// A new passphrase wraps the same key.
	cfg2, _ := WrapVaultKey(dk, "new passphrase here", 1000)
	if got, _ := UnlockVault(cfg2, "new passphrase here"); !bytes.Equal(got, dk) {
		t.Fatal("rewrapped key differs")
	}

	for _, size := range []int{0, 1, vaultChunk - 1, vaultChunk, vaultChunk + 1, 3*vaultChunk - 5} {
		plain := make([]byte, size)
		rand.Read(plain)
		var enc bytes.Buffer
		h := VaultHeader{Name: "notes.txt", Mime: "text/plain", Size: int64(size), Mtime: 1700000000}
		if err := EncryptVaultFile(dk, h, bytes.NewReader(plain), &enc); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		gh, err := DecryptVaultFile(dk, bytes.NewReader(enc.Bytes()), &out)
		if err != nil || *gh != h || !bytes.Equal(out.Bytes(), plain) {
			t.Fatalf("size %d: %v %+v", size, err, gh)
		}
		if bytes.Contains(enc.Bytes(), []byte("notes.txt")) {
			t.Fatal("the name is visible in the encrypted file")
		}
	}

	// Tampering is noticed.
	plain := make([]byte, 2*vaultChunk+10)
	rand.Read(plain)
	var enc bytes.Buffer
	EncryptVaultFile(dk, VaultHeader{Name: "a", Size: int64(len(plain))}, bytes.NewReader(plain), &enc)
	good := enc.Bytes()
	hl := int(binary.BigEndian.Uint32(good[12:16]))
	first := 16 + hl                                                 // first chunk's length field
	second := first + 4 + int(binary.BigEndian.Uint32(good[first:])) // second chunk
	check := func(name string, data []byte) {
		t.Helper()
		if _, err := DecryptVaultFile(dk, bytes.NewReader(data), &bytes.Buffer{}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	flipped := append([]byte(nil), good...)
	flipped[first+100] ^= 1
	check("flipped byte", flipped)
	check("last chunk dropped", good[:second+4+int(binary.BigEndian.Uint32(good[second:]))])
	check("cut short", good[:len(good)-5])
	swapped := append(append(append([]byte(nil), good[:first]...), good[second:second+4+int(binary.BigEndian.Uint32(good[second:]))]...), good[first:second]...)
	swapped = append(swapped, good[second+4+int(binary.BigEndian.Uint32(good[second:])):]...)
	check("chunks swapped", swapped)
	check("trailing data", append(append([]byte(nil), good...), 0, 0, 0, 0))
	_, other, _ := NewVaultConfig("x", 1000)
	if _, err := DecryptVaultFile(other, bytes.NewReader(good), nil); err == nil {
		t.Error("another vault's key opened the file")
	}
	check("not a vault file", []byte("hello world, this is plain text"))
}

func TestVaultAPI(t *testing.T) {
	e := newEnv(t)
	if _, err := e.s.CreateUser("bob", "bobpw", "Bob", ""); err != nil {
		t.Fatal(err)
	}
	ck, csrf := e.webLogin(t, "alice", "secret")
	anon := e.as("", "")
	hdr := func(extra ...string) map[string]string {
		h := map[string]string{"Cookie": ck["Cookie"], "requesttoken": csrf}
		for i := 0; i+1 < len(extra); i += 2 {
			h[extra[i]] = extra[i+1]
		}
		return h
	}
	// The vault lives in Files: Files → Vault (also before it exists).
	resp, _ := anon.do("GET", "/index.php/apps/vault/", "", ck)
	if resp.StatusCode != http.StatusMovedPermanently || !strings.Contains(resp.Header.Get("Location"), "/apps/files/?dir=%2FVault") {
		t.Fatalf("old address: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	page := anon.expect("GET", "/index.php/apps/files/?dir=%2FVault", "", ck, 200)
	mustContain(t, page, `id="vault"`, "/apps/files/js/vault.mjs", ">Files</a> › <a")
	mustNotContain(t, page, `/apps/vault/"`) // no app bar entry
	mustContain(t, anon.expect("GET", "/index.php/apps/files/", "", ck, 200), `>Vault</a>`)
	if b := strings.TrimSpace(anon.expect("GET", "/index.php/apps/vault/api/list", "", ck, 200)); b != `{"config":false,"files":[],"plain":[]}` {
		t.Fatalf("empty list: %s", b)
	}
	cfg, dk, _ := NewVaultConfig("passphrase one", 1000)
	anon.expect("PUT", "/index.php/apps/vault/api/config", string(cfg), map[string]string{"Cookie": ck["Cookie"]}, http.StatusForbidden) // no token
	anon.expect("PUT", "/index.php/apps/vault/api/config", string(cfg), hdr(), 200)
	anon.expect("PUT", "/index.php/apps/vault/api/config", string(cfg), hdr(), http.StatusConflict)

	var enc bytes.Buffer
	EncryptVaultFile(dk, VaultHeader{Name: "secret.txt", Mime: "text/plain", Size: 5}, strings.NewReader("hello"), &enc)
	anon.expect("PUT", "/index.php/apps/vault/api/file?name=../../x.gnv", enc.String(), hdr(), 400)
	anon.expect("PUT", "/index.php/apps/vault/api/file?name=plain.txt", enc.String(), hdr(), 400)
	name := "AbCdEfGh1234_-.gnv"
	anon.expect("PUT", "/index.php/apps/vault/api/file?name="+name, enc.String(), hdr(), 200)
	b := anon.expect("GET", "/index.php/apps/vault/api/list", "", ck, 200)
	mustContain(t, b, `"config":true`, `"name":"`+name+`"`)
	// Stored as is, readable in parts (the page reads only the header).
	resp, part := anon.do("GET", "/index.php/apps/vault/api/file?name="+name, "", map[string]string{"Cookie": ck["Cookie"], "Range": "bytes=0-15"})
	if resp.StatusCode != http.StatusPartialContent || part != enc.String()[:16] {
		t.Fatalf("range: %d", resp.StatusCode)
	}
	if got := e.expect("GET", "/remote.php/dav/files/alice/Vault/"+name, "", nil, 200); got != enc.String() {
		t.Fatal("the file in Files differs")
	}
	var out bytes.Buffer
	if _, err := DecryptVaultFile(dk, strings.NewReader(e.expect("GET", "/remote.php/dav/files/alice/Vault/"+name, "", nil, 200)), &out); err != nil || out.String() != "hello" {
		t.Fatalf("decrypt stored file: %v %q", err, out.String())
	}
	// Bob has his own (empty) vault.
	bck, _ := e.webLogin(t, "bob", "bobpw")
	if b := strings.TrimSpace(anon.expect("GET", "/index.php/apps/vault/api/list", "", bck, 200)); b != `{"config":false,"files":[],"plain":[]}` {
		t.Fatalf("bob's list: %s", b)
	}
	anon.expect("GET", "/index.php/apps/vault/api/file?name="+name, "", bck, 404)

	// A new passphrase replaces the key file; the old one goes to the trash.
	cfg2, _ := WrapVaultKey(dk, "passphrase two", 1000)
	anon.expect("PUT", "/index.php/apps/vault/api/config?replace=1", string(cfg2), hdr(), 200)
	if got := anon.expect("GET", "/index.php/apps/vault/api/config", "", ck, 200); got != string(cfg2) {
		t.Fatal("config not replaced")
	}
	if trash := trashHrefs(t, e); len(trash) != 1 {
		t.Fatalf("trash: %v", trash)
	}
	anon.expect("DELETE", "/index.php/apps/vault/api/config", "", hdr(), 400)
	anon.expect("DELETE", "/index.php/apps/vault/api/file?name="+name, "", hdr(), 200)
	if b := anon.expect("GET", "/index.php/apps/vault/api/list", "", ck, 200); strings.Contains(b, name) {
		t.Fatal("deleted file still listed")
	}

	// In Files: the folder is marked; ?raw=1 shows the encrypted files.
	root := anon.expect("GET", "/index.php/apps/files/", "", ck, 200)
	mustContain(t, root, `class="icon k-folder-vault"`, `<span class="badge">encrypted</span>`)
	anon.expect("PUT", "/index.php/apps/vault/api/file?name="+name, enc.String(), hdr(), 200)
	raw := anon.expect("GET", "/index.php/apps/files/?dir=%2FVault&raw=1", "", ck, 200)
	mustContain(t, raw, name, "encrypted files of your vault")

	// A file put there by a sync app is listed as not encrypted; after the
	// page encrypted it, the original is deleted for good.
	e.expect("PUT", "/remote.php/dav/files/alice/Vault/scan.pdf", "plain secret", nil, 201)
	mustContain(t, anon.expect("GET", "/index.php/apps/vault/api/list", "", ck, 200), `"plain":[{"name":"scan.pdf"`)
	if got := anon.expect("GET", "/index.php/apps/vault/api/plain?name=scan.pdf", "", ck, 200); got != "plain secret" {
		t.Fatalf("plain read: %q", got)
	}
	anon.expect("GET", "/index.php/apps/vault/api/plain?name=../x", "", ck, 400)
	anon.expect("GET", "/index.php/apps/vault/api/plain?name=.vault.json", "", ck, 400)
	anon.expect("DELETE", "/index.php/apps/vault/api/plain?name=scan.pdf", "", map[string]string{"Cookie": ck["Cookie"]}, 403)
	before := len(trashHrefs(t, e))
	anon.expect("DELETE", "/index.php/apps/vault/api/plain?name=scan.pdf", "", hdr(), 200)
	if after := len(trashHrefs(t, e)); after != before {
		t.Fatal("the unencrypted original went to the trash")
	}
	e.expect("GET", "/remote.php/dav/files/alice/Vault/scan.pdf", "", nil, 404)
}
