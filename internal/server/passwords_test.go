package server

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func TestPasswordsCryptoRoundTrip(t *testing.T) {
	kc := encryptKeychain("master password", []byte(`{"keys":{},"current":""}`))
	if _, err := decryptKeychain("wrong password", kc); err == nil {
		t.Fatal("decrypted with wrong password")
	}
	plain, err := decryptKeychain("master password", kc)
	if err != nil || string(plain) != `{"keys":{},"current":""}` {
		t.Fatalf("decrypt: %v %q", err, plain)
	}
	salts := [3][]byte{randBytes(256), randBytes(64), randBytes(16)}
	a, _ := solvePWDv1("pw", salts)
	b, _ := solvePWDv1("pw", salts)
	if hex.EncodeToString(a) != hex.EncodeToString(b) || len(a) != 32 {
		t.Fatal("challenge not deterministic")
	}
}

func TestPasswordsAPIWithoutEncryption(t *testing.T) {
	e := newEnv(t)
	api := "/index.php/apps/passwords/api/1.0/"
	jsonHdr := map[string]string{"Content-Type": "application/json"}
	if b := e.expect("GET", api+"session/request", "", nil, 200); strings.TrimSpace(b) != "{}" {
		t.Fatalf("request without CSE: %s", b)
	}
	b := e.expect("POST", api+"settings/get", `["user.encryption.cse","user.session.lifetime"]`, jsonHdr, 200)
	mustContain(t, b, `"user.encryption.cse":1`)
	b = e.expect("POST", api+"password/create", `{"password":"secret","label":"Mail","username":"me","url":"https://mail","notes":"","customFields":"[]","hash":"x","cseType":"none","cseKey":"","folder":"00000000-0000-0000-0000-000000000000","edited":0,"hidden":false,"favorite":true}`, jsonHdr, 201)
	var created struct{ ID, Revision string }
	json.Unmarshal([]byte(b), &created)
	b = e.expect("GET", api+"password/list", "", nil, 200)
	mustContain(t, b, `"label":"Mail"`, `"favorite":true`, `"cseType":"none"`)
	e.expect("PATCH", api+"password/update", `{"id":"`+created.ID+`","revision":"`+created.Revision+`","password":"new","label":"Mail 2","username":"me","url":"","notes":"","customFields":"[]","hash":"y","cseType":"none","cseKey":"","folder":"00000000-0000-0000-0000-000000000000","edited":1,"hidden":false,"favorite":false}`, jsonHdr, 200)
	mustContain(t, e.expect("POST", api+"password/show", `{"id":"`+created.ID+`"}`, jsonHdr, 200), `"label":"Mail 2"`)
	// delete moves to trash first, then removes
	e.expect("DELETE", api+"password/delete", `{"id":"`+created.ID+`"}`, jsonHdr, 200)
	mustContain(t, e.expect("GET", api+"password/list", "", nil, 200), `"trashed":true`)
	e.expect("DELETE", api+"password/delete", `{"id":"`+created.ID+`"}`, jsonHdr, 200)
	if b := e.expect("GET", api+"password/list", "", nil, 200); strings.TrimSpace(b) != "[]" {
		t.Fatalf("not deleted: %s", b)
	}
	// folders
	e.expect("POST", api+"folder/create", `{"label":"Work","parent":"00000000-0000-0000-0000-000000000000","cseType":"none","cseKey":"","edited":0,"hidden":false,"favorite":false}`, jsonHdr, 201)
	mustContain(t, e.expect("GET", api+"folder/list", "", nil, 200), `"label":"Work"`, `"parent":"00000000-0000-0000-0000-000000000000"`)
	mustContain(t, e.expect("POST", api+"service/password", `{"strength":2,"numbers":true,"special":false}`, jsonHdr, 200), `"password":"`)
	e.as("", "").expect("GET", api+"session/request", "", nil, 401)
}

func TestPasswordsWithLibsodiumClient(t *testing.T) {
	e := newEnv(t)
	u, _ := e.s.UserByName("alice")
	const master = "correct horse battery"
	if err := e.s.SetupPasswordsEncryption(u.ID, "short"); err == nil {
		t.Fatal("short master password accepted")
	}
	if err := e.s.SetupPasswordsEncryption(u.ID, master); err != nil {
		t.Fatal(err)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	_, file, _, _ := runtime.Caller(0)
	script := filepath.Join(filepath.Dir(file), "..", "..", "scripts", "passwords_client_check.py")
	out, err := exec.Command(python, script, e.ts.URL, "alice", "secret", master).CombinedOutput()
	if ee := (&exec.ExitError{}); errors.As(err, &ee) && ee.ExitCode() == 77 {
		t.Skip(string(out))
	}
	if err != nil {
		t.Fatalf("client check failed: %v\n%s", err, out)
	}
	t.Log(strings.TrimSpace(string(out)))

	// Changing the master password keeps the data readable with the new one.
	if err := e.s.ChangePasswordsMaster(u.ID, "wrong one!!", "another master pw"); err == nil {
		t.Fatal("changed with wrong old password")
	}
	if err := e.s.ChangePasswordsMaster(u.ID, master, "another master pw"); err != nil {
		t.Fatal(err)
	}
	c, _ := e.s.getPWChallenge(u.ID)
	if _, err := decryptKeychain("another master pw", c.Keychain); err != nil {
		t.Fatal("keychain not re-encrypted")
	}
}

func TestWebUI(t *testing.T) {
	e := newEnv(t)
	anon := e.as("", "")
	// Not logged in: redirected to the login page.
	resp, _ := anon.do("GET", "/index.php/apps/files/", "", nil)
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "/index.php/login") {
		t.Fatalf("no login redirect: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	anon.expect("POST", "/index.php/login", "user=alice&password=nope", map[string]string{"Content-Type": formHdr}, 401)
	resp, _ = anon.do("POST", "/index.php/login", "user=alice&password=secret&redirect_url=%2Findex.php%2Fapps%2Fpasswords%2F", map[string]string{"Content-Type": formHdr})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/index.php/apps/passwords/" || len(resp.Cookies()) == 0 {
		t.Fatalf("login: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	ck := resp.Cookies()[0]
	cookie := map[string]string{"Cookie": ck.Name + "=" + ck.Value}
	form := map[string]string{"Content-Type": formHdr, "Cookie": cookie["Cookie"]}

	// Files page and CSRF token
	e.expect("MKCOL", "/remote.php/dav/files/alice/Docs", "", nil, 201)
	e.expect("PUT", "/remote.php/dav/files/alice/Docs/a.txt", "hello", nil, 201)
	b := anon.expect("GET", "/index.php/apps/files/?dir=%2FDocs", "", cookie, 200)
	mustContain(t, b, "a.txt", "Docs")
	csrf := regexp.MustCompile(`name="csrf" value="([A-Za-z0-9]+)"`).FindStringSubmatch(b)[1]

	// Cookie auth works for downloads (GET) but not for writes.
	if got := anon.expect("GET", "/remote.php/webdav/Docs/a.txt", "", cookie, 200); got != "hello" {
		t.Fatalf("download via cookie: %q", got)
	}
	anon.expect("PUT", "/remote.php/webdav/Docs/b.txt", "x", cookie, 401)

	// Actions need the CSRF token.
	anon.expect("POST", "/index.php/apps/files/", "dir=/Docs&action=mkdir&name=Sub", form, 403)
	resp, _ = anon.do("POST", "/index.php/apps/files/", "csrf="+csrf+"&dir=/Docs&action=mkdir&name=Sub", form)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("mkdir: %d", resp.StatusCode)
	}
	e.expect("PROPFIND", "/remote.php/dav/files/alice/Docs/Sub", "", map[string]string{"Depth": "0"}, 207)
	anon.do("POST", "/index.php/apps/files/", "csrf="+csrf+"&dir=/Docs&action=rename&name=a.txt&newname=renamed.txt", form)
	e.expect("GET", "/remote.php/dav/files/alice/Docs/renamed.txt", "", nil, 200)
	anon.do("POST", "/index.php/apps/files/", "csrf="+csrf+"&dir=/Docs&action=delete&name=renamed.txt", form)
	e.expect("GET", "/remote.php/dav/files/alice/Docs/renamed.txt", "", nil, 404)

	// The Passwords page is a JavaScript app with a strict CSP.
	resp, b = anon.do("GET", "/index.php/apps/passwords/", "", cookie)
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "script-src 'self' 'wasm-unsafe-eval'") {
		t.Fatalf("passwords page: %d %q", resp.StatusCode, resp.Header.Get("Content-Security-Policy"))
	}
	mustContain(t, b, `id="pw-app"`, `data-enabled="0"`, "passwords.mjs")
	for _, f := range []string{"passwords.mjs", "pwcrypto.mjs", "libsodium-wrappers.mjs", "libsodium-sumo.mjs", "LIBSODIUM-LICENSE.txt"} {
		anon.expect("GET", "/index.php/apps/passwords/js/"+f, "", nil, 200)
	}
	anon.expect("GET", "/index.php/apps/passwords/js/../server.go", "", nil, 404)
	// The setup endpoint needs the CSRF header.
	anon.expect("POST", "/index.php/apps/passwords/setup", `{}`, cookie, 403)

	// Logout
	anon.do("POST", "/index.php/logout", "csrf="+csrf, form)
	resp, _ = anon.do("GET", "/index.php/apps/files/", "", cookie)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatal("still logged in after logout")
	}
}

// TestPasswordsWebPage runs the page's crypto module in Node against the
// server, then checks the result with the Android-equivalent libsodium client.
func TestPasswordsWebPage(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	e := newEnv(t)
	_, file, _, _ := runtime.Caller(0)
	dir := filepath.Dir(file)
	out, err := exec.Command(node, filepath.Join(dir, "..", "..", "scripts", "passwords_web_check.mjs"),
		e.ts.URL, "alice", "secret", "first master pw", "second master pw", filepath.Join(dir, "webassets")).CombinedOutput()
	if err != nil {
		t.Fatalf("web check failed: %v\n%s", err, out)
	}
	label := strings.TrimSpace(string(out))
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	out, err = exec.Command(python, filepath.Join(dir, "..", "..", "scripts", "passwords_client_check.py"),
		e.ts.URL, "alice", "secret", "second master pw", label).CombinedOutput()
	if ee := (&exec.ExitError{}); errors.As(err, &ee) && ee.ExitCode() == 77 {
		t.Skip(string(out))
	}
	if err != nil {
		t.Fatalf("android-style client could not read the web data: %v\n%s", err, out)
	}
}

// The web page ships the import and export dialogs and its assets.
func TestPasswordsWebPageAssets(t *testing.T) {
	e := newEnv(t)
	cookie, _ := e.webLogin(t, "alice", "secret")
	anon := e.as("", "")
	b := anon.expect("GET", "/index.php/apps/passwords/", "", cookie, 200)
	mustContain(t, b, `id="pw-import"`, `id="pw-export"`, `id="im-file"`, `apps/passwords/js/passwords.css`, `apps/passwords/js/passwords.mjs`)
	for _, name := range []string{"passwords.mjs", "passwords.css"} {
		anon.expect("GET", "/index.php/apps/passwords/js/"+name, "", cookie, 200)
	}
	mustContain(t, anon.expect("GET", "/index.php/apps/passwords/js/pwimport.mjs", "", cookie, 200), "export function parseCSV", "export function importEntries")
}
