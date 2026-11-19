package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTrustedProxies(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	req := func(remote, xff, xfh string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = "cloud.example.com"
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		if xfh != "" {
			r.Header.Set("X-Forwarded-Host", xfh)
			r.Header.Set("X-Forwarded-Proto", "https")
		}
		return r
	}
	// Directly connected clients cannot change the server address or their IP.
	if got := s.baseURL(req("203.0.113.9:4000", "", "evil.example")); got != "http://cloud.example.com" {
		t.Errorf("untrusted forwarded host used: %s", got)
	}
	if got := s.clientIP(req("203.0.113.9:4000", "1.2.3.4", "")); got.String() != "203.0.113.9" {
		t.Errorf("untrusted X-Forwarded-For used: %s", got)
	}
	// A proxy on localhost is trusted; the right-most untrusted hop is the client.
	if got := s.baseURL(req("127.0.0.1:4000", "", "cloud.example.org")); got != "https://cloud.example.org" {
		t.Errorf("trusted proxy ignored: %s", got)
	}
	if got := s.clientIP(req("127.0.0.1:4000", "6.6.6.6, 1.2.3.4, 10.0.0.2", "")); got.String() != "1.2.3.4" {
		t.Errorf("client ip: %s", got)
	}
	if got := s.clientKey(req("[2001:db8:1:2:3:4:5:6]:4000", "", "")); got != "ip:2001:db8:1:2::/64" {
		t.Errorf("ipv6 key: %s", got)
	}

	none, err := ParseTrustedProxies("none")
	if err != nil || len(none) != 0 {
		t.Fatalf("none: %v %v", none, err)
	}
	if p, err := ParseTrustedProxies("192.0.2.1, 10.1.0.0/16"); err != nil || len(p) != 2 || p[0] != netip.MustParsePrefix("192.0.2.1/32") {
		t.Fatalf("parse: %v %v", p, err)
	}
	if _, err := ParseTrustedProxies("nonsense"); err == nil {
		t.Fatal("invalid proxy accepted")
	}
	_ = none
	if err := s.SetSetting("general.trusted_proxies", "none"); err != nil {
		t.Fatal(err)
	}
	if got := s.baseURL(req("127.0.0.1:4000", "", "cloud.example.org")); got != "http://cloud.example.com" {
		t.Errorf("proxy trusted with -trusted-proxies none: %s", got)
	}
}

func TestSecurityHeaders(t *testing.T) {
	e := newEnv(t)
	resp, _ := e.do("GET", "/status.php", "", nil)
	for k, want := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "SAMEORIGIN", "Referrer-Policy": "same-origin"} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "object-src 'none'") {
		t.Errorf("no default CSP: %q", resp.Header.Get("Content-Security-Policy"))
	}
	if resp.Header.Get("Strict-Transport-Security") != "" {
		t.Error("HSTS over plain HTTP")
	}
	// Behind an HTTPS proxy, HSTS is sent.
	resp, _ = e.do("GET", "/status.php", "", map[string]string{"X-Forwarded-Proto": "https"})
	if resp.Header.Get("Strict-Transport-Security") == "" {
		t.Error("no HSTS behind an HTTPS proxy")
	}
}

func fileID(t *testing.T, e *testEnv, user, rel string) int64 {
	t.Helper()
	u, _ := e.s.UserByName(user)
	fi, err := e.s.dbGetFile(u.ID, rel)
	if err != nil || fi == nil {
		t.Fatalf("file %s not found: %v", rel, err)
	}
	return fi.ID
}

func TestDirectLinkContentTypes(t *testing.T) {
	e := newEnv(t)
	e.expect("PUT", "/remote.php/dav/files/alice/evil.html", "<script>alert(1)</script>", nil, 201)
	e.expect("PUT", "/remote.php/dav/files/alice/evil.svg", "<svg xmlns='http://www.w3.org/2000/svg'><script>alert(1)</script></svg>", nil, 201)
	e.expect("PUT", "/remote.php/dav/files/alice/song.mp3", "ID3", nil, 201)
	direct := func(name string) *http.Response {
		b := e.expect("POST", "/ocs/v2.php/apps/dav/api/v1/direct?format=json",
			fmt.Sprintf("fileId=%d", fileID(t, e, "alice", name)), map[string]string{"Content-Type": formHdr}, 200)
		var doc struct {
			OCS struct{ Data struct{ URL string } } `json:"ocs"`
		}
		json.Unmarshal([]byte(b), &doc)
		resp, _ := e.as("", "").do("GET", strings.TrimPrefix(doc.OCS.Data.URL, e.ts.URL), "", nil)
		if resp.StatusCode != 200 {
			t.Fatalf("direct %s: %d", name, resp.StatusCode)
		}
		return resp
	}
	for _, name := range []string{"evil.html", "evil.svg"} {
		resp := direct(name)
		if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
			t.Errorf("%s served inline: %q", name, resp.Header.Get("Content-Disposition"))
		}
		if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("%s without sandbox CSP", name)
		}
	}
	if resp := direct("song.mp3"); !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "inline") {
		t.Errorf("media not inline: %q", resp.Header.Get("Content-Disposition"))
	}
}

func TestOCSRefusesSessionCookie(t *testing.T) {
	e := newEnv(t)
	cookie, _ := e.webLogin(t, "alice", "secret")
	anon := e.as("", "")
	anon.expect("GET", "/ocs/v2.php/core/getapppassword?format=json", "", cookie, 401)
	anon.expect("GET", "/ocs/v2.php/cloud/user?format=json", "", cookie, 401)
	// The apps (basic auth with the account password) still get one.
	mustContain(t, e.expect("GET", "/ocs/v2.php/core/getapppassword?format=json", "", nil, 200), "apppassword")
}

func TestBruteForceThrottle(t *testing.T) {
	if d := throttleDelay(3, 5, time.Minute); d != 0 {
		t.Errorf("free attempts delayed: %v", d)
	}
	if d1, d2 := throttleDelay(6, 5, time.Minute), throttleDelay(7, 5, time.Minute); d1 <= 0 || d2 != 2*d1 {
		t.Errorf("delay does not grow: %v %v", d1, d2)
	}
	if d := throttleDelay(100, 5, 30*time.Second); d != 30*time.Second {
		t.Errorf("delay not capped: %v", d)
	}

	e := newEnv(t)
	u, _ := e.s.UserByName("alice")
	token, _ := e.s.createAppPassword(u, "phone")
	e.as("alice", "wrong").expect("PROPFIND", "/remote.php/dav/files/alice/", "", nil, 401)

	// A client with too many failures is refused, even with the right password ...
	e.s.fails.add("ip:127.0.0.1", ipBlockScore+5)
	e.as("alice", "wrong").expect("PROPFIND", "/remote.php/dav/files/alice/", "", nil, 429)
	e.as("alice", "secret").expect("PROPFIND", "/remote.php/dav/files/alice/", "", nil, 429)
	b := e.as("", "").expect("POST", "/index.php/login", "user=alice&password=secret", map[string]string{"Content-Type": formHdr}, 429)
	mustContain(t, b, "Too many failed attempts")
	// ... but devices with app passwords keep working.
	e.as("alice", token).expect("PROPFIND", "/remote.php/dav/files/alice/", "", map[string]string{"Depth": "0"}, 207)

	// Successful logins count neither way for the address.
	e.s.fails.clear("ip:127.0.0.1")
	e.as("alice", "wrong").expect("PROPFIND", "/remote.php/dav/files/alice/", "", nil, 401)
	before := e.s.fails.score("ip:127.0.0.1")
	e.s.authCache = syncMapReset()
	e.as("alice", "secret").expect("PROPFIND", "/remote.php/dav/files/alice/", "", map[string]string{"Depth": "0"}, 207)
	if after := e.s.fails.score("ip:127.0.0.1"); after < before-0.01 || after > before+0.01 {
		t.Errorf("success changed the address score: %v -> %v", before, after)
	}
	if e.s.fails.score("user:alice") != 0 {
		t.Error("success did not reset the account score")
	}
}

func TestLoginFlowStartLimit(t *testing.T) {
	e := newEnv(t)
	anon := e.as("", "")
	for i := 0; i < 30; i++ {
		anon.expect("POST", "/index.php/login/v2", "", nil, 200)
	}
	anon.expect("POST", "/index.php/login/v2", "", nil, 429)
}

// chunkedPut uploads body without a Content-Length (chunked encoding).
func chunkedPut(t *testing.T, e *testEnv, path string, body []byte) int {
	t.Helper()
	req, _ := http.NewRequest("PUT", e.ts.URL+path, io.MultiReader(bytes.NewReader(body)))
	req.ContentLength = -1
	req.SetBasicAuth(e.user, e.pass)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestQuotaEnforced(t *testing.T) {
	e := newEnv(t)
	q := int64(1000)
	if err := e.s.UpdateUser("alice", "", "", &q); err != nil {
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte("x"), 2000)
	// Without a Content-Length the quota used to be skipped.
	if code := chunkedPut(t, e, "/remote.php/dav/files/alice/big.bin", big); code != http.StatusInsufficientStorage {
		t.Errorf("chunked PUT over quota: %d", code)
	}
	e.expect("PUT", "/remote.php/dav/files/alice/big.bin", string(big), nil, http.StatusInsufficientStorage)
	if code := chunkedPut(t, e, "/remote.php/dav/files/alice/ok.bin", big[:600]); code != 201 {
		t.Errorf("PUT within quota: %d", code)
	}
	// Overwriting a file may reuse its space.
	if code := chunkedPut(t, e, "/remote.php/dav/files/alice/ok.bin", big[:900]); code != 204 {
		t.Errorf("overwrite within quota: %d", code)
	}
	e.expect("GET", "/remote.php/dav/files/alice/ok.bin", "", nil, 200)

	// Chunks of a chunked upload count too.
	e.expect("MKCOL", "/remote.php/dav/uploads/alice/up1", "", nil, 201)
	e.expect("PUT", "/remote.php/dav/uploads/alice/up1/00001", string(big[:500]), nil, http.StatusInsufficientStorage)

	// Anonymous uploads to a public folder respect the owner's quota.
	e.expect("MKCOL", "/remote.php/dav/files/alice/Drop", "", nil, 201)
	b := e.expect("POST", "/ocs/v2.php/apps/files_sharing/api/v1/shares?format=json", "path=/Drop&shareType=3&publicUpload=true",
		map[string]string{"Content-Type": formHdr}, 200)
	token := regexp.MustCompile(`"token":"([^"]+)"`).FindStringSubmatch(b)[1]
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("files[]", "flood.bin")
	fw.Write(big)
	mw.Close()
	e.as("", "").expect("POST", "/index.php/s/"+token+"/upload?path=/", body.String(), map[string]string{"Content-Type": mw.FormDataContentType()}, http.StatusInsufficientStorage)
	e.expect("GET", "/remote.php/dav/files/alice/Drop/flood.bin", "", nil, 404)
}

func TestDiskReserve(t *testing.T) {
	e := newEnv(t)
	free := diskFree(e.s.cfg.DataDir)
	if free <= 0 {
		t.Skip("free disk space unknown")
	}
	e.s.SetSetting("general.disk_reserve", strconv.FormatInt(free+1<<30, 10)) // pretend the disk is full
	if code := chunkedPut(t, e, "/remote.php/dav/files/alice/x.bin", []byte("hello")); code != http.StatusInsufficientStorage {
		t.Errorf("write on full disk: %d", code)
	}
	e.s.SetSetting("general.disk_reserve", "off")
	if code := chunkedPut(t, e, "/remote.php/dav/files/alice/x.bin", []byte("hello")); code != 201 {
		t.Errorf("write with reserve off: %d", code)
	}
}

func TestLogoutEverywhere(t *testing.T) {
	e := newEnv(t)
	u, _ := e.s.UserByName("alice")
	cookie, csrf := e.webLogin(t, "alice", "secret")
	form := map[string]string{"Content-Type": formHdr, "Cookie": cookie["Cookie"]}
	anon := e.as("", "")

	// Password change with "log out all devices".
	token, _ := e.s.createAppPassword(u, "phone")
	e.as("alice", token).expect("PROPFIND", "/remote.php/dav/files/alice/", "", map[string]string{"Depth": "0"}, 207)
	mustContain(t, anon.expect("POST", "/index.php/settings/user", "csrf="+csrf+"&action=password&old=secret&new=changedpw1&repeat=changedpw1&logout_all=1", form, 200), "all devices were logged out")
	e.as("alice", token).expect("PROPFIND", "/remote.php/dav/files/alice/", "", nil, 401)
	anon.expect("GET", "/index.php/settings/user", "", cookie, 200) // this browser stays logged in

	// Password reset link (checkbox on by default).
	token, _ = e.s.createAppPassword(u, "phone")
	link, _ := e.s.ResetLink("alice", "")
	path := link[strings.Index(link, "/index.php"):]
	mustContain(t, anon.expect("GET", path, "", nil, 200), `name="logout_all" value="1" checked`)
	resp, _ := anon.do("POST", path, "new=newpassword1&repeat=newpassword1&logout_all=1", map[string]string{"Content-Type": formHdr})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reset: %d", resp.StatusCode)
	}
	e.as("alice", token).expect("PROPFIND", "/remote.php/dav/files/alice/", "", nil, 401)
}

func TestTOTPCode(t *testing.T) {
	// RFC 6238 test vector (SHA1, secret "12345678901234567890"), last 6 digits.
	secret := b32.EncodeToString([]byte("12345678901234567890"))
	for ts, want := range map[int64]string{59: "287082", 1111111109: "081804", 2000000000: "279037"} {
		if got := totpCode(secret, ts/totpStep); got != want {
			t.Errorf("t=%d: got %s, want %s", ts, got, want)
		}
	}
	now := time.Unix(1111111109, 0)
	if totpMatch(secret, "081804", now) == 0 || totpMatch(secret, "081 804", now) == 0 {
		t.Error("valid code refused")
	}
	if totpMatch(secret, "000000", now) != 0 || totpMatch(secret, "", now) != 0 {
		t.Error("wrong code accepted")
	}
}

func TestTwoFactorAuth(t *testing.T) {
	e := newEnv(t)
	anon := e.as("", "")
	cookie, csrf := e.webLogin(t, "alice", "secret")
	form := map[string]string{"Content-Type": formHdr, "Cookie": cookie["Cookie"]}
	davOK := func(user, pass string, status int) {
		t.Helper()
		e.as(user, pass).expect("PROPFIND", "/remote.php/dav/files/alice/", "", map[string]string{"Depth": "0"}, status)
	}
	davOK("alice", "secret", 207) // the account password works for basic auth (DAVx⁵ style)

	// Setup: QR code and key, then confirm with a code and the password.
	b := anon.expect("POST", "/index.php/settings/user", "csrf="+csrf+"&action=totp-start", form, 200)
	mustContain(t, b, "data:image/png;base64,", "otpauth://totp/")
	mustContain(t, b, "logged in with your account password") // warns about DAVx⁵ & co
	secret := regexp.MustCompile(`Key: <code[^>]*>([A-Z2-7]+)</code>`).FindStringSubmatch(b)[1]
	step := time.Now().Unix() / totpStep
	b = anon.expect("POST", "/index.php/settings/user", "csrf="+csrf+"&action=totp-enable&code=000000&password=secret", form, 400)
	mustContain(t, b, "code is wrong", secret) // setup stays open
	b = anon.expect("POST", "/index.php/settings/user", "csrf="+csrf+"&action=totp-enable&code="+totpCode(secret, step)+"&password=secret", form, 200)
	mustContain(t, b, "Two-factor authentication is on", "backup codes")
	pre := regexp.MustCompile(`(?s)<pre[^>]*>(.*?)</pre>`).FindStringSubmatch(b)[1]
	backup := regexp.MustCompile(`\b[a-z2-9]{5}-[a-z2-9]{5}\b`).FindAllString(pre, -1)
	if len(backup) != backupCodeCount {
		t.Fatalf("backup codes: %v", backup)
	}

	// Basic auth with the account password stops working; app passwords work.
	davOK("alice", "secret", 401)
	b = anon.expect("POST", "/index.php/settings/user", "csrf="+csrf+"&action=apppw-create&name=DAVx5&password=secret", form, 200)
	appPW := regexp.MustCompile(`user-select:all">([A-Za-z0-9]{72})<`).FindStringSubmatch(b)[1]
	davOK("alice", appPW, 207)

	// Web login asks for the code. A code cannot be used twice.
	webLogin2FA := func(code string, status int) (*http.Response, string) {
		t.Helper()
		b := anon.expect("POST", "/index.php/login", "user=alice&password=secret&redirect_url=/index.php/apps/calendar/", map[string]string{"Content-Type": formHdr}, 200)
		mustContain(t, b, "Two-factor authentication")
		ch := regexp.MustCompile(`name="challenge" value="([A-Za-z0-9]+)"`).FindStringSubmatch(b)[1]
		resp, body := anon.do("POST", "/index.php/login", "challenge="+ch+"&code="+code, map[string]string{"Content-Type": formHdr})
		if resp.StatusCode != status {
			t.Fatalf("2FA login with %q: %d, want %d", code, resp.StatusCode, status)
		}
		return resp, body
	}
	webLogin2FA(totpCode(secret, step), 401) // already used for the setup
	resp, _ := webLogin2FA(totpCode(secret, step+1), http.StatusSeeOther)
	if len(resp.Cookies()) == 0 || resp.Header.Get("Location") != "/index.php/apps/calendar/" {
		t.Fatalf("no session after 2FA: %v %q", resp.Cookies(), resp.Header.Get("Location"))
	}
	webLogin2FA(backup[0], http.StatusSeeOther)
	webLogin2FA(backup[0], 401) // backup codes are single use

	// Too many wrong codes end the login.
	b = anon.expect("POST", "/index.php/login", "user=alice&password=secret", map[string]string{"Content-Type": formHdr}, 200)
	ch := regexp.MustCompile(`name="challenge" value="([A-Za-z0-9]+)"`).FindStringSubmatch(b)[1]
	for i := 0; i < maxSecondFactors; i++ {
		anon.expect("POST", "/index.php/login", "challenge="+ch+"&code=000000", map[string]string{"Content-Type": formHdr}, 401)
	}
	mustContain(t, anon.expect("POST", "/index.php/login", "challenge="+ch+"&code="+backup[1], map[string]string{"Content-Type": formHdr}, 401), "expired")

	// Login flow v2: password, code, then grant.
	b = anon.expect("POST", "/index.php/login/v2", "", map[string]string{"User-Agent": "Nextcloud-android/3.30.0"}, 200)
	var start struct {
		Poll  struct{ Token string }
		Login string
	}
	json.Unmarshal([]byte(b), &start)
	flow := strings.TrimPrefix(start.Login, e.ts.URL)
	b = anon.expect("POST", flow, "user=alice&password=secret", map[string]string{"Content-Type": formHdr}, 200)
	mustContain(t, b, "Two-factor authentication")
	ch = regexp.MustCompile(`name="challenge" value="([A-Za-z0-9]+)"`).FindStringSubmatch(b)[1]
	anon.expect("POST", flow, "challenge="+ch+"&grant=1", map[string]string{"Content-Type": formHdr}, 401) // code first
	anon.expect("POST", "/index.php/login/v2/poll", "token="+start.Poll.Token, map[string]string{"Content-Type": formHdr}, 404)
	b = anon.expect("POST", flow, "challenge="+ch+"&code="+backup[2], map[string]string{"Content-Type": formHdr}, 200)
	mustContain(t, b, "Grant access")
	mustContain(t, anon.expect("POST", flow, "challenge="+ch+"&grant=1", map[string]string{"Content-Type": formHdr}, 200), "Account connected")
	b = anon.expect("POST", "/index.php/login/v2/poll", "token="+start.Poll.Token, map[string]string{"Content-Type": formHdr}, 200)
	var res struct{ AppPassword string }
	json.Unmarshal([]byte(b), &res)
	davOK("alice", res.AppPassword, 207)

	// Login flow v1 (in-app web view).
	b = anon.expect("POST", "/index.php/login/flow", "user=alice&password=secret", map[string]string{"Content-Type": formHdr}, 200)
	ch = regexp.MustCompile(`name="challenge" value="([A-Za-z0-9]+)"`).FindStringSubmatch(b)[1]
	resp, _ = anon.do("POST", "/index.php/login/flow", "challenge="+ch+"&code="+backup[3], map[string]string{"Content-Type": formHdr})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "nc://login/") {
		t.Fatalf("v1 with 2FA: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Turning it off needs password and code; the admin can also do it.
	anon.expect("POST", "/index.php/settings/user", "csrf="+csrf+"&action=totp-disable&password=secret&code=000000", form, 400)
	if err := e.s.DisableTOTP("alice"); err != nil {
		t.Fatal(err)
	}
	davOK("alice", "secret", 207)
}

func syncMapReset() (m sync.Map) { return }
