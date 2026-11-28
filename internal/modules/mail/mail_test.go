package mail

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-msgauth/dkim"
	gosmtp "github.com/emersion/go-smtp"

	"talanor/internal/server"
)

// --- fake DNS ---

type fakeDNS struct {
	mu  sync.Mutex
	txt map[string][]string
	mx  map[string][]*net.MX
	ip  map[string][]net.IPAddr
}

func newDNS() *fakeDNS {
	return &fakeDNS{txt: map[string][]string{}, mx: map[string][]*net.MX{}, ip: map[string][]net.IPAddr{}}
}

func notFound(name string) error {
	return &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

func (d *fakeDNS) LookupTXT(_ context.Context, name string) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if v, ok := d.txt[strings.TrimSuffix(name, ".")]; ok {
		return v, nil
	}
	return nil, notFound(name)
}

func (d *fakeDNS) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if v, ok := d.mx[strings.TrimSuffix(name, ".")]; ok {
		return v, nil
	}
	return nil, notFound(name)
}

func (d *fakeDNS) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if v, ok := d.ip[strings.TrimSuffix(host, ".")]; ok {
		return v, nil
	}
	return nil, notFound(host)
}

func (d *fakeDNS) LookupAddr(context.Context, string) ([]string, error) { return nil, notFound("ptr") }

// --- fake smarthost ---

type relayed struct {
	from  string
	rcpts []string
	data  string
}

type smarthost struct {
	mu   sync.Mutex
	msgs []relayed
	addr string
}

type shSession struct {
	sh    *smarthost
	from  string
	rcpts []string
}

func (s *shSession) Reset()        { s.from, s.rcpts = "", nil }
func (s *shSession) Logout() error { return nil }
func (s *shSession) Mail(from string, _ *gosmtp.MailOptions) error {
	s.from = from
	return nil
}
func (s *shSession) Rcpt(to string, _ *gosmtp.RcptOptions) error {
	switch {
	case strings.HasPrefix(to, "bad@"):
		return &gosmtp.SMTPError{Code: 550, EnhancedCode: gosmtp.EnhancedCode{5, 1, 1}, Message: "no such user"}
	case strings.HasPrefix(to, "later@"):
		return &gosmtp.SMTPError{Code: 451, EnhancedCode: gosmtp.EnhancedCode{4, 3, 0}, Message: "try later"}
	}
	s.rcpts = append(s.rcpts, to)
	return nil
}
func (s *shSession) Data(r io.Reader) error {
	b, _ := io.ReadAll(r)
	s.sh.mu.Lock()
	s.sh.msgs = append(s.sh.msgs, relayed{s.from, s.rcpts, string(b)})
	s.sh.mu.Unlock()
	return nil
}

func startSmarthost(t *testing.T) *smarthost {
	sh := &smarthost{}
	srv := gosmtp.NewServer(gosmtp.BackendFunc(func(*gosmtp.Conn) (gosmtp.Session, error) { return &shSession{sh: sh}, nil }))
	srv.Domain = "relay.test"
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sh.addr = l.Addr().String()
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return sh
}

func (sh *smarthost) wait(t *testing.T, n int) []relayed {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sh.mu.Lock()
		if len(sh.msgs) >= n {
			out := append([]relayed(nil), sh.msgs...)
			sh.mu.Unlock()
			return out
		}
		sh.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("smarthost: wanted %d messages", n)
	return nil
}

// --- environment ---

type env struct {
	t   *testing.T
	s   *server.Server
	m   *Module
	dns *fakeDNS
	sh  *smarthost
	url string
}

func newEnv(t *testing.T, mod ...func(*Options)) *env {
	t.Helper()
	dns := newDNS()
	sh := startSmarthost(t)
	opts := Options{Domain: "example.test", Listen: "127.0.0.1:0", ProxyProtocol: true, MaxSize: 1 << 20, Resolver: dns}
	for _, f := range mod {
		f(&opts)
	}
	m := New(opts).(*Module)
	host, port, _ := net.SplitHostPort(sh.addr)
	p, _ := strconv.Atoi(port)
	s, err := server.New(server.Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), Modules: []server.Module{m},
		SMTP: server.SMTPConfig{Host: host, Port: p, From: "Cloud <cloud@example.test>"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, u := range []string{"alice", "bob"} {
		if _, err := s.CreateUser(u, "secret-"+u, strings.ToUpper(u[:1])+u[1:], ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CreateLimitedUser("dana", "secret-dana", "Dana"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.Run(ctx)
	if m.ListenAddr(5*time.Second) == nil {
		t.Fatal("SMTP listener did not start")
	}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return &env{t: t, s: s, m: m, dns: dns, sh: sh, url: ts.URL}
}

// smtpSend delivers a message to the listener as if relayed from ip.
func (e *env) smtpSend(ip, from string, rcpts []string, msg string) error {
	e.t.Helper()
	conn, err := net.Dial("tcp", e.m.ListenAddr(time.Second).String())
	if err != nil {
		e.t.Fatal(err)
	}
	fmt.Fprintf(conn, "PROXY TCP4 %s 127.0.0.1 40000 25\r\n", ip)
	c, err := smtp.NewClient(conn, "mx.example.test")
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Hello("mail.sender.test"); err != nil {
		return err
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, r := range rcpts {
		if err := c.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	io.WriteString(w, strings.ReplaceAll(msg, "\n", "\r\n"))
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

func smtpCode(err error) int {
	if err == nil {
		return 250
	}
	var code int
	fmt.Sscanf(err.Error(), "%d", &code)
	return code
}

func plain(from, to, subject, body string, extra ...string) string {
	h := "From: " + from + "\nTo: " + to + "\nSubject: " + subject + "\nDate: " + time.Now().Format(time.RFC1123Z) +
		"\nMessage-ID: <" + randID(6) + "@sender.test>\n"
	for _, x := range extra {
		h += x + "\n"
	}
	return h + "MIME-Version: 1.0\nContent-Type: text/plain; charset=utf-8\n\n" + body + "\n"
}

func sign(t *testing.T, key ed25519.PrivateKey, domain, msg string) string {
	t.Helper()
	var out bytes.Buffer
	err := dkim.Sign(&out, strings.NewReader(strings.ReplaceAll(msg, "\n", "\r\n")), &dkim.SignOptions{
		Domain: domain, Selector: "s1", Signer: key, HeaderKeys: []string{"From", "To", "Subject", "Date", "Message-ID"}})
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(out.String(), "\r\n", "\n")
}

// --- web client ---

type client struct {
	e    *env
	c    *http.Client
	csrf string
	boot map[string]any
}

func (e *env) login(user string) *client {
	e.t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &client{e: e, c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	resp, err := c.c.PostForm(e.url+"/index.php/login", url.Values{"user": {user}, "password": {"secret-" + user}})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		e.t.Fatalf("login %s: %v", user, err)
	}
	resp.Body.Close()
	if st := c.get("bootstrap", &c.boot); st != 200 {
		e.t.Fatalf("bootstrap: %d", st)
	}
	c.csrf, _ = c.boot["csrf"].(string)
	return c
}

func (c *client) raw(p string) *http.Response {
	c.e.t.Helper()
	resp, err := c.c.Get(c.e.url + "/index.php/apps/mail/api/" + p)
	if err != nil {
		c.e.t.Fatal(err)
	}
	return resp
}

func (c *client) get(p string, out any) int {
	c.e.t.Helper()
	resp := c.raw(p)
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func (c *client) post(p string, in, out any) int {
	c.e.t.Helper()
	var body io.Reader
	if b, ok := in.([]byte); ok {
		body = bytes.NewReader(b)
	} else {
		j, _ := json.Marshal(in)
		body = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(http.MethodPost, c.e.url+"/index.php/apps/mail/api/"+p, body)
	req.Header.Set("requesttoken", c.csrf)
	resp, err := c.c.Do(req)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	} else {
		io.Copy(io.Discard, resp.Body)
	}
	return resp.StatusCode
}

func (c *client) box(special string) int64 {
	var boxes []Mailbox
	c.get("mailboxes", &boxes)
	for _, b := range boxes {
		if b.Special == special {
			return b.ID
		}
	}
	c.e.t.Fatalf("no mailbox %s", special)
	return 0
}

func (c *client) list(special string) []*Summary {
	c.e.t.Helper()
	var res struct{ Messages []*Summary }
	if st := c.get("list?mailbox="+strconv.FormatInt(c.box(special), 10), &res); st != 200 {
		c.e.t.Fatalf("list: %d", st)
	}
	return res.Messages
}

func (c *client) find(special, subject string) *Summary {
	c.e.t.Helper()
	for _, s := range c.list(special) {
		if s.Subject == subject {
			return s
		}
	}
	return nil
}

type threadResp struct {
	Message *Summary
	Thread  []struct {
		ID          int64
		Subject     string
		Text        string
		Auth        string
		HasHTML     bool
		Images      bool
		RemoteImgs  bool `json:"remoteImages"`
		Attachments []Part
		Bcc         []Addr
		From        Addr
	}
}

// --- tests ---

func TestInbound(t *testing.T) {
	e := newEnv(t)
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	e.dns.txt["sender.test"] = []string{"v=spf1 ip4:203.0.113.5 -all"}
	e.dns.txt["_dmarc.sender.test"] = []string{"v=DMARC1; p=reject"}
	e.dns.txt["s1._domainkey.sender.test"] = []string{"v=DKIM1; k=ed25519; p=" + base64.StdEncoding.EncodeToString(pub)}
	e.dns.txt["quar.test"] = []string{"v=spf1 ip4:203.0.113.6 -all"}
	e.dns.txt["_dmarc.quar.test"] = []string{"v=DMARC1; p=quarantine"}
	if err := e.m.AddAlias("info", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := e.m.AddAlias("team@example.test", "dana"); err == nil {
		t.Fatal("alias for a limited account was accepted")
	}

	// Signed, from an allowed address: Inbox, everything passes.
	msg := sign(t, key, "sender.test", plain("Sam <sam@sender.test>", "alice@example.test", "Hello Alice", "First line\nsecond line"))
	if err := e.smtpSend("203.0.113.5", "sam@sender.test", []string{"alice@example.test"}, msg); err != nil {
		t.Fatal(err)
	}
	// Forged sender with p=reject: refused.
	err := e.smtpSend("198.51.100.1", "sam@sender.test", []string{"alice@example.test"},
		plain("sam@sender.test", "alice@example.test", "Forged", "x"))
	if smtpCode(err) != 550 || !strings.Contains(err.Error(), "DMARC") {
		t.Fatalf("forged mail: %v", err)
	}
	// SPF fail with p=quarantine: Junk.
	if err := e.smtpSend("198.51.100.1", "x@quar.test", []string{"alice@example.test"},
		plain("x@quar.test", "alice@example.test", "Suspicious", "buy now")); err != nil {
		t.Fatal(err)
	}
	// Someone outside pretending to be one of us: Junk.
	if err := e.smtpSend("198.51.100.2", "boss@example.test", []string{"alice@example.test"},
		plain("Boss <boss@example.test>", "alice@example.test", "Urgent wire transfer", "pay now")); err != nil {
		t.Fatal(err)
	}
	// Alias, +tag, case.
	if err := e.smtpSend("203.0.113.5", "sam@sender.test", []string{"Info@Example.test", "ALICE+news@example.test"},
		sign(t, key, "sender.test", plain("sam@sender.test", "info@example.test", "Via alias", "y"))); err != nil {
		t.Fatal(err)
	}
	// Unknown, foreign domain, limited account.
	for rcpt, code := range map[string]int{"nobody@example.test": 550, "alice@elsewhere.test": 550, "dana@example.test": 550} {
		if got := smtpCode(e.smtpSend("203.0.113.5", "sam@sender.test", []string{rcpt}, plain("sam@sender.test", rcpt, "x", "x"))); got != code {
			t.Errorf("rcpt %s: %d, want %d", rcpt, got, code)
		}
	}
	// Too big.
	big := plain("sam@sender.test", "alice@example.test", "Big", strings.Repeat("0123456789abcdef\n", 70000))
	if got := smtpCode(e.smtpSend("203.0.113.5", "sam@sender.test", []string{"alice@example.test"}, big)); got != 552 {
		t.Errorf("big message: %d", got)
	}
	// Mailbox full.
	q := int64(10)
	e.s.UpdateUser("bob", "", "", &q)
	if got := smtpCode(e.smtpSend("203.0.113.5", "sam@sender.test", []string{"bob@example.test"}, msg)); got != 452 {
		t.Errorf("full mailbox: %d", got)
	}
	// Without PROXY header: dropped.
	conn, _ := net.Dial("tcp", e.m.ListenAddr(time.Second).String())
	conn.Write([]byte("EHLO x\r\n"))
	conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	if line, _ := bufio.NewReader(conn).ReadString('\n'); line != "" {
		t.Errorf("connection without PROXY header got %q", line)
	}
	conn.Close()

	a := e.login("alice")
	hello := a.find(boxInbox, "Hello Alice")
	if hello == nil || hello.From.Email != "sam@sender.test" || hello.From.Name != "Sam" || hello.Seen {
		t.Fatalf("inbox: %+v", a.list(boxInbox))
	}
	var tr threadResp
	a.get("message?id="+strconv.FormatInt(hello.ID, 10), &tr)
	if len(tr.Thread) != 1 || !strings.Contains(tr.Thread[0].Text, "second line") {
		t.Fatalf("thread: %+v", tr)
	}
	if au := tr.Thread[0].Auth; au != "spf=pass dkim=pass dmarc=pass" {
		t.Errorf("auth: %q", au)
	}
	if a.find(boxJunk, "Suspicious") == nil || a.find(boxInbox, "Suspicious") != nil {
		t.Error("quarantined message not in Junk")
	}
	if a.find(boxJunk, "Urgent wire transfer") == nil {
		t.Error("mail forged as our own domain not in Junk")
	}
	if n := 0; true {
		for _, s := range a.list(boxInbox) {
			if s.Subject == "Via alias" {
				n++
			}
		}
		if n != 1 {
			t.Errorf("alias delivery: %d copies, want 1", n)
		}
	}
	// The stored message carries our headers.
	resp := a.raw("raw?id=" + strconv.FormatInt(hello.ID, 10))
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.HasPrefix(raw, []byte("Authentication-Results: mx.example.test;")) || !bytes.Contains(raw, []byte("from mail.sender.test ([203.0.113.5])")) {
		t.Errorf("raw message:\n%s", raw[:300])
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Error("raw message without sandbox")
	}
	// Quota counts mail.
	if e.m.st.usage(hello.ID) == 0 && e.m.st.usage(1) == 0 {
		t.Error("mail usage not counted")
	}
}

func TestWebmail(t *testing.T) {
	e := newEnv(t)
	e.m.AddAlias("info", "alice")
	a, b := e.login("alice"), e.login("bob")
	addrs, _ := a.boot["addresses"].([]any)
	if len(addrs) != 2 || addrs[0] != "alice@example.test" || addrs[1] != "info@example.test" {
		t.Fatalf("addresses: %v", addrs)
	}

	// Upload an attachment and send to a local and two remote recipients.
	var up struct{ Upload string }
	if st := a.post("upload?name=notes.txt", []byte("attached text"), &up); st != 200 || up.Upload == "" {
		t.Fatalf("upload: %d", st)
	}
	var sent Summary
	st := a.post("send", map[string]any{"from": "info@example.test", "to": "Bob <bob@example.test>, x@remote.test",
		"bcc": "y@remote.test", "subject": "Plans", "text": "Hi Bob,\nsee attached.",
		"attachments": []map[string]any{{"upload": up.Upload}}}, &sent)
	if st != 200 || sent.ID == 0 {
		t.Fatalf("send: %d %+v", st, sent)
	}
	// Remote copy through the smarthost, without Bcc.
	got := e.sh.wait(t, 1)
	if got[0].from != "info@example.test" || strings.Join(got[0].rcpts, ",") != "x@remote.test,y@remote.test" {
		t.Errorf("relayed: %+v", got[0])
	}
	if strings.Contains(got[0].data, "y@remote.test") || !strings.Contains(got[0].data, "notes.txt") {
		t.Errorf("relayed data:\n%s", got[0].data)
	}
	// Sent copy keeps Bcc.
	if s := a.find(boxSent, "Plans"); s == nil || !s.Seen || !s.Attachments {
		t.Fatalf("sent: %+v", a.list(boxSent))
	}
	// Local copy for Bob.
	bm := b.find(boxInbox, "Plans")
	if bm == nil || bm.From.Email != "info@example.test" {
		t.Fatalf("bob's inbox: %+v", b.list(boxInbox))
	}
	var tr threadResp
	b.get("message?id="+strconv.FormatInt(bm.ID, 10), &tr)
	if len(tr.Thread) != 1 || len(tr.Thread[0].Attachments) != 1 || tr.Thread[0].Attachments[0].Name != "notes.txt" {
		t.Fatalf("bob's view: %+v", tr)
	}
	resp := b.raw("part?id=" + strconv.FormatInt(bm.ID, 10) + "&part=" + tr.Thread[0].Attachments[0].Path)
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(data) != "attached text" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Errorf("attachment: %q %v", data, resp.Header)
	}
	// Bob saves it to Files.
	var saved struct{ Path string }
	if st := b.post("savefile", map[string]any{"id": bm.ID, "part": tr.Thread[0].Attachments[0].Path, "dir": "/"}, &saved); st != 200 || saved.Path != "/notes.txt" {
		t.Errorf("savefile: %d %+v", st, saved)
	}
	// Bob replies; Alice sees one thread with both messages.
	var orig struct {
		Thread []struct {
			MessageID  string
			References string
		}
	}
	b.get("message?id="+strconv.FormatInt(bm.ID, 10), &orig)
	if st := b.post("send", map[string]any{"from": "bob@example.test", "to": "info@example.test", "subject": "Re: Plans",
		"text": "Sounds good", "inReplyTo": orig.Thread[0].MessageID, "references": orig.Thread[0].MessageID}, nil); st != 200 {
		t.Fatalf("reply: %d", st)
	}
	if bm2 := b.find(boxInbox, "Plans"); bm2 == nil || !bm2.Answered {
		t.Error("original not marked answered")
	}
	re := a.find(boxInbox, "Re: Plans")
	if re == nil {
		t.Fatal("reply not delivered")
	}
	a.get("message?id="+strconv.FormatInt(re.ID, 10), &tr)
	if len(tr.Thread) != 2 || tr.Thread[0].Subject != "Plans" || tr.Thread[1].Subject != "Re: Plans" {
		t.Fatalf("alice's thread: %+v", tr.Thread)
	}

	// Flags, move (new UID), search, delete.
	yes := true
	a.post("flags", map[string]any{"ids": []int64{re.ID}, "seen": yes, "flagged": yes}, nil)
	if s := a.find(boxInbox, "Re: Plans"); !s.Seen || !s.Flagged {
		t.Error("flags not set")
	}
	archive := a.box(boxArchive)
	a.post("move", map[string]any{"ids": []int64{re.ID}, "mailbox": archive}, nil)
	moved := a.find(boxArchive, "Re: Plans")
	if moved == nil || moved.UID != 1 || a.find(boxInbox, "Re: Plans") != nil {
		t.Fatalf("move: %+v", moved)
	}
	var sr struct{ Messages []*Summary }
	a.get("search?q=sounds", &sr)
	if len(sr.Messages) != 1 || sr.Messages[0].ID != re.ID {
		t.Errorf("search: %+v", sr.Messages)
	}
	a.get("search?q=%22nothing%22+OR", &sr)
	if len(sr.Messages) != 0 {
		t.Errorf("search for nothing: %+v", sr.Messages)
	}
	a.post("delete", map[string]any{"ids": []int64{re.ID}}, nil)
	if a.find(boxTrash, "Re: Plans") == nil {
		t.Fatal("not in trash")
	}
	a.post("delete", map[string]any{"ids": []int64{re.ID}}, nil)
	if a.find(boxTrash, "Re: Plans") != nil {
		t.Fatal("not deleted from trash")
	}
	a.get("search?q=sounds", &sr)
	if len(sr.Messages) != 0 {
		t.Error("deleted message still found")
	}
	// Bob cannot see Alice's messages.
	if st := b.get("message?id="+strconv.FormatInt(sent.ID, 10), nil); st != 404 {
		t.Errorf("foreign message: %d", st)
	}
	if st := b.post("send", map[string]any{"from": "alice@example.test", "to": "x@remote.test", "subject": "x", "text": "x"}, nil); st != 400 {
		t.Errorf("sending as someone else: %d", st)
	}
	if st := b.post("send", map[string]any{"from": "bob@example.test", "to": "ghost@example.test", "subject": "x", "text": "x"}, nil); st != 400 {
		t.Errorf("unknown local recipient: %d", st)
	}
}

func TestOutboxFailures(t *testing.T) {
	e := newEnv(t)
	a := e.login("alice")
	if st := a.post("send", map[string]any{"from": "alice@example.test", "to": "bad@remote.test, later@remote.test, ok@remote.test",
		"subject": "Mixed", "text": "x"}, nil); st != 200 {
		t.Fatal(st)
	}
	got := e.sh.wait(t, 1)
	if strings.Join(got[0].rcpts, ",") != "ok@remote.test" {
		t.Errorf("relayed to %v", got[0].rcpts)
	}
	// bad@ bounces right away; later@ stays queued.
	deadline := time.Now().Add(5 * time.Second)
	for a.find(boxInbox, "Undelivered: Mixed") == nil && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	bounce := a.find(boxInbox, "Undelivered: Mixed")
	if bounce == nil {
		t.Fatal("no bounce")
	}
	var tr threadResp
	a.get("message?id="+strconv.FormatInt(bounce.ID, 10), &tr)
	if !strings.Contains(tr.Thread[0].Text, "bad@remote.test") || strings.Contains(tr.Thread[0].Text, "later@remote.test") {
		t.Errorf("bounce text: %s", tr.Thread[0].Text)
	}
	var pending []map[string]any
	a.get("outbox", &pending)
	if len(pending) != 1 || fmt.Sprint(pending[0]["to"]) != "[later@remote.test]" || pending[0]["error"] == "" {
		t.Errorf("outbox: %v", pending)
	}
}

func TestHTMLAndDrafts(t *testing.T) {
	e := newEnv(t)
	html := "From: news@sender.test\nTo: alice@example.test\nSubject: News\nMIME-Version: 1.0\n" +
		"Content-Type: multipart/related; boundary=b1\n\n--b1\nContent-Type: text/html; charset=utf-8\n\n" +
		`<p>Hi <img src="cid:logo@x"><img src="https://tracker.test/p.gif"><script>alert(1)</script></p>` +
		"\n--b1\nContent-Type: image/png\nContent-ID: <logo@x>\nContent-Transfer-Encoding: base64\n\niVBORw0KGgo=\n--b1--\n"
	if err := e.smtpSend("203.0.113.9", "news@sender.test", []string{"alice@example.test"}, html); err != nil {
		t.Fatal(err)
	}
	a := e.login("alice")
	s := a.find(boxInbox, "News")
	var tr threadResp
	a.get("message?id="+strconv.FormatInt(s.ID, 10), &tr)
	if !tr.Thread[0].HasHTML || len(tr.Thread[0].Attachments) != 1 {
		t.Fatalf("view: %+v", tr.Thread[0])
	}
	resp := a.raw("html?id=" + strconv.FormatInt(s.ID, 10))
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.HasPrefix(csp, "sandbox ") || strings.Contains(csp, "allow-scripts") ||
		!strings.Contains(csp, "img-src 'none';") || !strings.Contains(csp, "font-src 'none';") {
		t.Errorf("CSP: %s", csp)
	}
	if bytes.Contains(body, []byte("data:image/")) {
		t.Errorf("embedded picture inlined without images=1: %s", body)
	}
	if !tr.Thread[0].Images || !tr.Thread[0].RemoteImgs {
		t.Errorf("pictures not flagged: %+v", tr.Thread[0])
	}
	resp = a.raw("html?images=1&id=" + strconv.FormatInt(s.ID, 10))
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "img-src data: https: http:") {
		t.Error("images=1 does not allow remote images")
	}
	if !bytes.Contains(body, []byte(`src="data:image/png;base64,`)) {
		t.Errorf("cid not inlined with images=1: %s", body)
	}

	// Drafts: saving again replaces the previous version.
	var d1, d2 Summary
	a.post("draft", map[string]any{"from": "alice@example.test", "to": "", "bcc": "z@remote.test", "subject": "Draft", "text": "v1"}, &d1)
	a.post("draft", map[string]any{"draft": d1.ID, "from": "alice@example.test", "bcc": "z@remote.test", "subject": "Draft", "text": "v2"}, &d2)
	drafts := a.list(boxDrafts)
	if len(drafts) != 1 || drafts[0].ID != d2.ID || !drafts[0].Draft {
		t.Fatalf("drafts: %+v", drafts)
	}
	a.get("message?id="+strconv.FormatInt(d2.ID, 10), &tr)
	if !strings.Contains(tr.Thread[0].Text, "v2") || len(tr.Thread[0].Bcc) != 1 {
		t.Errorf("draft view: %+v", tr.Thread[0])
	}
	// Sending the draft removes it.
	a.post("send", map[string]any{"draft": d2.ID, "from": "alice@example.test", "to": "bob@example.test", "subject": "Draft", "text": "v3"}, nil)
	if len(a.list(boxDrafts)) != 0 {
		t.Error("draft kept after sending")
	}
}

func TestDNSCheck(t *testing.T) {
	dns := newDNS()
	m := New(Options{Domain: "example.test", Resolver: dns, SPFInclude: "spf.smtp2go.com"}).(*Module)
	s, err := server.New(server.Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), Modules: []server.Module{m}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	status := func() map[string]string {
		out := map[string]string{}
		for _, c := range m.CheckDNS(context.Background(), false) {
			out[strings.Fields(c.Name)[0]] = c.Status
		}
		return out
	}
	if st := status(); st["MX"] != "fail" || st["SPF"] != "fail" || st["DMARC"] != "warn" {
		t.Errorf("empty DNS: %v", st)
	}
	dns.mx["example.test"] = []*net.MX{{Host: "mx.example.test.", Pref: 10}}
	dns.ip["mx.example.test"] = []net.IPAddr{{IP: net.ParseIP("203.0.113.1")}}
	dns.txt["example.test"] = []string{"v=spf1 include:spf.smtp2go.com -all"}
	dns.txt["_dmarc.example.test"] = []string{"v=DMARC1; p=quarantine"}
	if st := status(); st["MX"] != "ok" || st["Address"] != "ok" || st["SPF"] != "ok" || st["DMARC"] != "ok" || st["postmaster@example.test"] != "warn" {
		t.Errorf("good DNS: %v", st)
	}
}

func TestSuggestContacts(t *testing.T) {
	e := newEnv(t)
	put := func(uri, card string) {
		req, _ := http.NewRequest(http.MethodPut, e.url+"/remote.php/dav/addressbooks/users/alice/contacts/"+uri,
			strings.NewReader(strings.ReplaceAll(card, "\n", "\r\n")))
		req.SetBasicAuth("alice", "secret-alice")
		req.Header.Set("Content-Type", "text/vcard; charset=utf-8")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode/100 != 2 {
			t.Fatalf("PUT %s: %v %v", uri, err, resp.Status)
		}
		resp.Body.Close()
	}
	put("smith.vcf", "BEGIN:VCARD\nVERSION:3.0\nUID:1\nFN:John Smith\nN:Smith;John;;;\nEMAIL;TYPE=work:john@work.test\nEMAIL;TYPE=home:johnny@home.test\nEND:VCARD\n")
	put("jo.vcf", "BEGIN:VCARD\nVERSION:3.0\nUID:2\nFN:Jo Brown\nN:Brown;Jo;;;\nEMAIL:jo@brown.test\nEND:VCARD\n")
	put("nomail.vcf", "BEGIN:VCARD\nVERSION:3.0\nUID:3\nFN:Joe Phone\nTEL:+1 555\nEND:VCARD\n")
	a := e.login("alice")
	// Someone Alice only wrote to (not a contact).
	a.post("send", map[string]any{"from": "alice@example.test", "to": "joanna@remote.test", "subject": "x", "text": "x"}, nil)
	var got []Addr
	a.get("suggest?q=jo", &got)
	var emails []string
	for _, x := range got {
		emails = append(emails, x.Email)
	}
	// Contacts whose name or address starts with "jo" first (by name); joanna was collected when Alice wrote to her.
	want := "jo@brown.test,joanna@remote.test,john@work.test,johnny@home.test"
	if strings.Join(emails, ",") != want {
		t.Fatalf("suggestions %v, want %s", emails, want)
	}
	if got[2].Name != "John Smith" || got[1].Name != "" {
		t.Errorf("names: %+v", got)
	}
	a.get("suggest?q=smith", &got)
	if len(got) != 2 || got[0].Name != "John Smith" {
		t.Errorf("by last name: %+v", got)
	}
	// Bob does not see Alice's contacts.
	b := e.login("bob")
	b.get("suggest?q=smith", &got)
	if len(got) != 0 {
		t.Errorf("bob sees %+v", got)
	}
}

func TestCollectContacts(t *testing.T) {
	e := newEnv(t)
	a := e.login("alice")
	report := func() string {
		req, _ := http.NewRequest("REPORT", e.url+"/remote.php/dav/addressbooks/users/alice/collected/",
			strings.NewReader(`<c:addressbook-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:carddav"><d:prop><c:address-data/></d:prop></c:addressbook-query>`))
		req.SetBasicAuth("alice", "secret-alice")
		req.Header.Set("Depth", "1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	// Known contact: not collected again.
	req, _ := http.NewRequest(http.MethodPut, e.url+"/remote.php/dav/addressbooks/users/alice/contacts/k.vcf",
		strings.NewReader("BEGIN:VCARD\r\nVERSION:3.0\r\nUID:k\r\nFN:Known Person\r\nEMAIL:known@x.test\r\nEND:VCARD\r\n"))
	req.SetBasicAuth("alice", "secret-alice")
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if st := a.post("send", map[string]any{"from": "alice@example.test", "to": "Jane Doe <jane@x.test>, known@x.test, alice@example.test",
		"cc": "\"Smith, Tom\" <tom@x.test>", "bcc": "anon@x.test", "subject": "Hi", "text": "x"}, nil); st != 200 {
		t.Fatal(st)
	}
	got := report()
	for _, want := range []string{"FN:Jane Doe", "N:Doe;Jane;;;", "EMAIL;TYPE=INTERNET:jane@x.test", "FN:Tom Smith", "N:Smith;Tom;;;",
		"FN:anon@x.test", "tom@x.test"} {
		if !strings.Contains(got, want) && !(want == "FN:Tom Smith" && strings.Contains(got, "FN:Smith\\, Tom")) {
			t.Errorf("collected contacts lack %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "known@x.test") || strings.Contains(got, "alice@example.test") {
		t.Errorf("collected known or own address:\n%s", got)
	}
	// Writing again adds nothing new.
	n := strings.Count(got, "BEGIN:VCARD")
	a.post("send", map[string]any{"from": "alice@example.test", "to": "jane@x.test", "subject": "Again", "text": "x"}, nil)
	if strings.Count(report(), "BEGIN:VCARD") != n {
		t.Error("contact collected twice")
	}
	// They are suggested with their names.
	var sug []Addr
	a.get("suggest?q=jane", &sug)
	if len(sug) != 1 || sug[0].Name != "Jane Doe" {
		t.Errorf("suggestions: %+v", sug)
	}
}
