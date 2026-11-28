package server

import (
	"bufio"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

func (e *testEnv) webLogin(t *testing.T, user, pass string) (cookie map[string]string, csrf string) {
	t.Helper()
	anon := e.as("", "")
	resp, _ := anon.do("POST", "/index.php/login", "user="+user+"&password="+pass, map[string]string{"Content-Type": formHdr})
	if resp.StatusCode != http.StatusSeeOther || len(resp.Cookies()) == 0 {
		t.Fatalf("web login as %s failed: %d", user, resp.StatusCode)
	}
	ck := resp.Cookies()[0]
	cookie = map[string]string{"Cookie": ck.Name + "=" + ck.Value}
	b := anon.expect("GET", "/index.php/settings/user", "", cookie, 200)
	csrf = regexp.MustCompile(`name="csrf" value="([A-Za-z0-9]+)"`).FindStringSubmatch(b)[1]
	return cookie, csrf
}

func TestAdminResetLink(t *testing.T) {
	e := newEnv(t)
	anon := e.as("", "")
	// Without SMTP the forgot page points to the administrator.
	mustContain(t, anon.expect("GET", "/index.php/login/forgot", "", nil, 200), "ask your administrator")
	mustContain(t, anon.expect("GET", "/index.php/login", "", nil, 200), "Forgot password?")

	link, err := e.s.ResetLink("alice", "")
	if err != nil {
		t.Fatal(err)
	}
	path := link[strings.Index(link, "/index.php"):]
	mustContain(t, anon.expect("GET", path, "", nil, 200), "alice")
	mustContain(t, anon.expect("POST", path, "new=newpassword1&repeat=other", map[string]string{"Content-Type": formHdr}, 400), "do not match")
	mustContain(t, anon.expect("POST", path, "new=short&repeat=short", map[string]string{"Content-Type": formHdr}, 400), "at least 8")
	resp, _ := anon.do("POST", path, "new=newpassword1&repeat=newpassword1", map[string]string{"Content-Type": formHdr})
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "msg=") {
		t.Fatalf("reset: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	mustContain(t, anon.expect("GET", resp.Header.Get("Location"), "", nil, 200), "password was changed")
	// Old password no longer works, the new one does; the link is single use.
	e.expect("PROPFIND", "/remote.php/dav/files/alice/", "", nil, 401)
	e.as("alice", "newpassword1").expect("PROPFIND", "/remote.php/dav/files/alice/", "", map[string]string{"Depth": "0"}, 207)
	anon.expect("GET", path, "", nil, 404)
	anon.expect("GET", "/index.php/login/reset/nonsense", "", nil, 404)
}

// fakeSMTP accepts one message and returns it on the channel.
func fakeSMTP(t *testing.T) (string, <-chan string) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	ch := make(chan string, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		say := func(s string) { io.WriteString(c, s+"\r\n") }
		say("220 fake ESMTP")
		var data strings.Builder
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" {
					inData = false
					ch <- data.String()
					say("250 OK")
					continue
				}
				data.WriteString(line)
				continue
			}
			switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
			case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
				say("250 fake")
			case cmd == "DATA":
				inData = true
				say("354 go ahead")
			case cmd == "QUIT":
				say("221 bye")
				return
			default:
				say("250 OK")
			}
		}
	}()
	return l.Addr().String(), ch
}

func TestEmailPasswordReset(t *testing.T) {
	addr, mails := fakeSMTP(t)
	host, port, _ := net.SplitHostPort(addr)
	var p int
	for _, c := range port {
		p = p*10 + int(c-'0')
	}
	ts := httptest.NewUnstartedServer(nil)
	smtpConf := SMTPConfig{Host: host, Port: p, From: "Cloud <cloud@example.com>"}

	// Without a configured server address, no reset links are emailed (the
	// address taken from the request could point to another site).
	s0, err := New(Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), SMTP: smtpConf})
	if err != nil {
		t.Fatal(err)
	}
	defer s0.Close()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/index.php/login/forgot", strings.NewReader("user=bob"))
	req.Header.Set("Content-Type", formHdr)
	s0.ServeHTTP(rec, req)
	mustContain(t, rec.Body.String(), "cannot send emails")

	s, err := New(Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), SMTP: smtpConf,
		BaseURL: "http://" + ts.Listener.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateUser("bob", "oldpassword", "Bob", "bob@example.com"); err != nil {
		t.Fatal(err)
	}
	ts.Config.Handler = s
	ts.Start()
	defer ts.Close()
	e := &testEnv{t: t, s: s, ts: ts}

	// Forwarded headers do not change the link.
	b := e.expect("POST", "/index.php/login/forgot", "user=BOB@example.com", map[string]string{"Content-Type": formHdr, "X-Forwarded-Host": "evil.example"}, 200)
	mustContain(t, b, "reset link has been sent")
	// Unknown accounts get the same answer.
	mustContain(t, e.expect("POST", "/index.php/login/forgot", "user=nobody", map[string]string{"Content-Type": formHdr}, 200), "reset link has been sent")

	var mail string
	select {
	case mail = <-mails:
	case <-time.After(5 * time.Second):
		t.Fatal("no email sent")
	}
	mustContain(t, mail, "To: bob@example.com", "Subject: Talanor: reset your password")
	link := regexp.MustCompile(`http://[^\s]+/index.php/login/reset/[A-Za-z0-9]+`).FindString(mail)
	if link == "" || !strings.HasPrefix(link, ts.URL+"/") {
		t.Fatalf("no link in mail:\n%s", mail)
	}
	path := strings.TrimPrefix(link, ts.URL)
	resp, _ := e.do("POST", path, "new=brandnewpw&repeat=brandnewpw", map[string]string{"Content-Type": formHdr})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reset via mail link: %d", resp.StatusCode)
	}
	e.as("bob", "brandnewpw").expect("PROPFIND", "/remote.php/dav/files/bob/", "", map[string]string{"Depth": "0"}, 207)
}

func TestAccountPage(t *testing.T) {
	e := newEnv(t)
	anon := e.as("", "")
	cookie, csrf := e.webLogin(t, "alice", "secret")
	form := map[string]string{"Content-Type": formHdr, "Cookie": cookie["Cookie"]}

	// Profile
	b := anon.expect("POST", "/index.php/settings/user", "csrf="+csrf+"&action=profile&display=Alice+Liddell&email=alice%40wonder.land", form, 200)
	mustContain(t, b, "Profile saved", `value="Alice Liddell"`)
	anon.expect("POST", "/index.php/settings/user", "csrf="+csrf+"&action=profile&display=X&email=not-an-email", form, 400)
	anon.expect("POST", "/index.php/settings/user", "action=profile&display=X", form, 403)

	// A device connected via app password shows up and can be revoked.
	u, _ := e.s.UserByName("alice")
	token, _ := e.s.createAppPassword(u, "Nextcloud Android app")
	e.as("alice", token).expect("PROPFIND", "/remote.php/dav/files/alice/", "", map[string]string{"Depth": "0"}, 207)
	b = anon.expect("GET", "/index.php/settings/user", "", cookie, 200)
	mustContain(t, b, "Nextcloud Android app")
	id := regexp.MustCompile(`name="action" value="revoke"><input type="hidden" name="id" value="(\d+)"`).FindStringSubmatch(b)[1]

	// Password change keeps app passwords working.
	mustContain(t, anon.expect("POST", "/index.php/settings/user", "csrf="+csrf+"&action=password&old=wrong&new=changedpw1&repeat=changedpw1", form, 400), "current password is wrong")
	mustContain(t, anon.expect("POST", "/index.php/settings/user", "csrf="+csrf+"&action=password&old=secret&new=changedpw1&repeat=changedpw1", form, 200), "password was changed")
	e.expect("PROPFIND", "/remote.php/dav/files/alice/", "", nil, 401)
	e.as("alice", "changedpw1").expect("PROPFIND", "/remote.php/dav/files/alice/", "", map[string]string{"Depth": "0"}, 207)
	e.as("alice", token).expect("PROPFIND", "/remote.php/dav/files/alice/", "", map[string]string{"Depth": "0"}, 207)

	anon.expect("POST", "/index.php/settings/user", "csrf="+csrf+"&action=revoke&id="+id, form, 200)
	e.as("alice", token).expect("PROPFIND", "/remote.php/dav/files/alice/", "", nil, 401)
}
