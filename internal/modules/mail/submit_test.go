package mail

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-sasl"
	gosmtp "github.com/emersion/go-smtp"
)

// dialSubmit connects to the submission listener through the "relay".
func (e *env) dialSubmit() *gosmtp.Client {
	e.t.Helper()
	conn, err := net.Dial("tcp", e.m.SubmitAddr(5*time.Second))
	if err != nil {
		e.t.Fatal(err)
	}
	fmt.Fprintf(conn, "PROXY TCP4 198.51.100.8 127.0.0.1 40000 465\r\n")
	c := gosmtp.NewClient(conn)
	if err := c.Hello("laptop.local"); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { c.Close() })
	return c
}

func submit(c *gosmtp.Client, from string, rcpts []string, msg string) error {
	if err := c.Mail(from, nil); err != nil {
		return err
	}
	for _, r := range rcpts {
		if err := c.Rcpt(r, nil); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte(strings.ReplaceAll(msg, "\n", "\r\n"))); err != nil {
		return err
	}
	return w.Close()
}

func TestSubmission(t *testing.T) {
	e := newEnv(t, func(o *Options) {
		o.IMAPListen, o.SubmitListen, o.SubmitPublic = "127.0.0.1:0", "127.0.0.1:0", "mail.example.test:587"
	})
	e.imapEnv()
	alice, bob := e.login("alice"), e.login("bob")

	// Authentication is required, with the right password, for full accounts.
	c := e.dialSubmit()
	if err := c.Mail("alice@example.test", nil); code(err)/100 != 5 {
		t.Errorf("MAIL without AUTH: %v", err)
	}
	if err := c.Auth(sasl.NewPlainClient("", "alice", "wrong")); code(err) != 535 {
		t.Errorf("wrong password: %v", err)
	}
	if err := e.dialSubmit().Auth(sasl.NewPlainClient("", "dana", "secret-dana")); code(err) != 535 {
		t.Errorf("chat-only member: %v", err)
	}
	c = e.dialSubmit()
	if err := c.Auth(sasl.NewLoginClient("alice@example.test", "secret-alice")); err != nil {
		t.Fatalf("AUTH LOGIN: %v", err)
	}

	// Only own addresses, only existing local mailboxes.
	if err := c.Mail("bob@example.test", nil); code(err) != 553 {
		t.Errorf("foreign envelope sender: %v", err)
	}
	c.Reset()
	if err := submit(c, "alice@example.test", []string{"nobody@example.test"}, "x"); code(err) != 550 {
		t.Errorf("unknown local recipient: %v", err)
	}
	c.Reset()
	spoof := "From: Bob <bob@example.test>\nTo: carol@remote.test\nSubject: spoof\n\nhi\n"
	if err := submit(c, "alice@example.test", []string{"carol@remote.test"}, spoof); code(err) != 553 {
		t.Errorf("foreign From line: %v", err)
	}
	c.Reset()

	// A message to a local and a remote recipient, with a Bcc line.
	msg := "From: Alice <alice@example.test>\nTo: Bob <bob@example.test>, Carol <carol@remote.test>\nBcc: dave@remote.test\n" +
		"Subject: From Thunderbird\nMessage-ID: <tb-42@laptop.local>\nDate: " + time.Now().Format(time.RFC1123Z) + "\n\nHello all\n"
	if err := submit(c, "alice@example.test", []string{"bob@example.test", "carol@remote.test", "dave@remote.test"}, msg); err != nil {
		t.Fatalf("submit: %v", err)
	}
	got := e.sh.wait(t, 1)[0]
	if got.from != "alice@example.test" || len(got.rcpts) != 2 || strings.Contains(got.data, "dave@") || !strings.Contains(got.data, "Hello all") {
		t.Fatalf("relayed: %+v", got)
	}
	if s := bob.find(boxInbox, "From Thunderbird"); s == nil || s.From.Email != "alice@example.test" {
		t.Fatal("not delivered to bob")
	}
	sent := alice.find(boxSent, "From Thunderbird")
	if sent == nil || !sent.Seen {
		t.Fatal("no copy in alice's Sent")
	}

	// The mail program saves its own copy (with Bcc): it replaces ours.
	ic := e.imapLogin("alice")
	saved := strings.ReplaceAll(msg, "\n", "\r\n")
	ap := ic.Append("Sent", int64(len(saved)), &imap.AppendOptions{Flags: []imap.Flag{imap.FlagSeen}})
	ap.Write([]byte(saved))
	ap.Close()
	if _, err := ap.Wait(); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, s := range alice.list(boxSent) {
		if s.Subject == "From Thunderbird" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d copies in Sent", n)
	}
	cur := alice.find(boxSent, "From Thunderbird")
	u, _ := e.s.UserByName("alice")
	full, _ := e.m.st.get(u.ID, cur.ID)
	if raw, err := e.m.st.readBlob(u.ID, full.blob); err != nil || !strings.Contains(string(raw), "Bcc: dave@remote.test") {
		t.Errorf("the kept copy is not the mail program's (with Bcc): %v", err)
	}

	// Missing Date and Message-ID are added.
	c.Reset()
	if err := submit(c, "alice@example.test", []string{"bob@example.test"}, "From: alice@example.test\nTo: bob@example.test\nSubject: bare\n\nx\n"); err != nil {
		t.Fatal(err)
	}
	if s := bob.find(boxInbox, "bare"); s == nil || s.MessageID == "" {
		t.Fatalf("bare message: %+v", s)
	}

	// The web client tells mail programs where to send.
	info, _ := alice.boot["imap"].(map[string]any)
	smtpInfo, _ := info["smtp"].(map[string]any)
	if smtpInfo["host"] != "mail.example.test" || smtpInfo["port"] != float64(587) || smtpInfo["security"] != "STARTTLS" || smtpInfo["remote"] != true {
		t.Errorf("smtp info: %v", smtpInfo)
	}
}

func code(err error) int {
	var se *gosmtp.SMTPError
	if errors.As(err, &se) {
		return se.Code
	}
	return smtpCode(err)
}
