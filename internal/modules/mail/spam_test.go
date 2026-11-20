package mail

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"math"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

type msgWhy struct {
	Thread []struct {
		ID  int64
		Why *spamWhy
	}
}

func (c *client) why(id int64) *spamWhy {
	c.e.t.Helper()
	var r msgWhy
	c.get(fmt.Sprintf("message?id=%d", id), &r)
	for _, t := range r.Thread {
		if t.ID == id {
			return t.Why
		}
	}
	c.e.t.Fatalf("message %d not in its thread", id)
	return nil
}

func hasReason(w *spamWhy, part string, points float64) bool {
	if w == nil {
		return false
	}
	for _, r := range w.Reasons {
		if strings.Contains(r.Text, part) && math.Abs(r.Points-points) < 0.01 {
			return true
		}
	}
	return false
}

// listed puts an address on the fake block list bl.test.
func (e *env) listed(ip string) {
	e.dns.mu.Lock()
	defer e.dns.mu.Unlock()
	e.dns.ip[reverseIP(net.ParseIP(ip))+".bl.test"] = []net.IPAddr{{IP: net.IPv4(127, 0, 0, 2)}}
}

func TestJunkLists(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.DNSBL = []string{"bl.test"} })
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	e.dns.txt["sender.test"] = []string{"v=spf1 ip4:203.0.113.5 ip4:203.0.113.9 -all"}
	e.dns.txt["s1._domainkey.sender.test"] = []string{"v=DKIM1; k=ed25519; p=" + base64.StdEncoding.EncodeToString(pub)}
	e.dns.txt["soft.test"] = []string{"v=spf1 ~all"}
	e.dns.txt["pal.test"] = []string{"v=spf1 ip4:203.0.113.9 -all"}
	e.listed("203.0.113.9")
	a, b := e.login("alice"), e.login("bob")
	send := func(ip, from string, rcpts []string, subject string) {
		t.Helper()
		msg := sign(t, key, "sender.test", plain(from, strings.Join(rcpts, ", "), subject, "Hello there, about our project."))
		if !strings.HasSuffix(from, "@sender.test") {
			msg = plain(from, strings.Join(rcpts, ", "), subject, "Hello there.")
		}
		if err := e.smtpSend(ip, from, rcpts, msg); err != nil {
			t.Fatalf("%s: %v", subject, err)
		}
	}

	// A clean, signed message: Inbox; its check has nothing to report.
	send("203.0.113.5", "sam@sender.test", []string{"alice@example.test"}, "Clean")
	s := a.find("inbox", "Clean")
	if s == nil {
		t.Fatal("clean message not in Inbox")
	}
	if w := a.why(s.ID); w == nil || w.Score != 0 || w.Threshold != 4 || len(w.Reasons) != 0 || w.Junk {
		t.Fatalf("clean why: %+v", w)
	}

	// Alice blocks the domain (by a sub-domain rule check too): her copy goes to Junk, Bob's does not.
	var fi filterInfo
	if st := a.post("junk", map[string]any{"pattern": "@Sender.test", "action": "block"}, &fi); st != 200 || len(fi.Rules) != 1 || fi.Rules[0].Pattern != "sender.test" {
		t.Fatalf("block: %d %+v", st, fi)
	}
	if st := a.post("junk", map[string]any{"pattern": "not a domain", "action": "block"}, nil); st != 400 {
		t.Errorf("bad pattern: %d", st)
	}
	send("203.0.113.5", "sam@sender.test", []string{"alice@example.test", "bob@example.test"}, "Blocked for Alice")
	s = a.find("junk", "Blocked for Alice")
	if s == nil || b.find("inbox", "Blocked for Alice") == nil {
		t.Fatal("block is not per recipient")
	}
	if w := a.why(s.ID); !hasReason(w, "You blocked everyone at sender.test", 10) || !w.Junk {
		t.Errorf("blocked why: %+v", w)
	}
	// An address rule is more specific than the domain rule.
	a.post("junk", map[string]any{"pattern": "sam@sender.test", "action": "allow"}, nil)
	send("203.0.113.5", "sam@sender.test", []string{"alice@example.test"}, "Allowed address")
	if s = a.find("inbox", "Allowed address"); s == nil || !hasReason(a.why(s.ID), "You allowed sam@sender.test", -10) {
		t.Errorf("allowed address in a blocked domain: %+v", s)
	}
	a.post("junk", map[string]any{"pattern": "sender.test", "action": ""}, &fi)
	if len(fi.Rules) != 1 {
		t.Errorf("rules after removing: %+v", fi.Rules)
	}

	// Allowing does not help a sender that cannot be confirmed.
	a.post("junk", map[string]any{"pattern": "soft.test", "action": "allow"}, nil)
	e.listed("198.51.100.20")
	send("198.51.100.20", "x@soft.test", []string{"alice@example.test"}, "Unconfirmed")
	if s = a.find("junk", "Unconfirmed"); s == nil || !hasReason(a.why(s.ID), "could not be confirmed", 0) {
		t.Errorf("unconfirmed allowed sender: %+v", s)
	}

	// Contacts and correspondents outweigh a block list entry (SPF confirms them).
	req, _ := http.NewRequest(http.MethodPut, e.url+"/remote.php/dav/addressbooks/users/alice/contacts/pat.vcf",
		strings.NewReader("BEGIN:VCARD\r\nVERSION:3.0\r\nUID:p1\r\nFN:Pat\r\nEMAIL:pat@pal.test\r\nEND:VCARD\r\n"))
	req.SetBasicAuth("alice", "secret-alice")
	req.Header.Set("Content-Type", "text/vcard")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode/100 != 2 {
		t.Fatalf("contact: %v", err)
	}
	send("203.0.113.9", "pat@pal.test", []string{"alice@example.test", "bob@example.test"}, "From a contact")
	if s = a.find("inbox", "From a contact"); s == nil || !hasReason(a.why(s.ID), "in your contacts", -5) {
		t.Errorf("contact: %+v", s)
	}
	if s = b.find("junk", "From a contact"); s == nil || !hasReason(b.why(s.ID), "block list bl.test", 5) {
		t.Errorf("bob (no contact) should get it in Junk: %+v", s)
	}
	b.post("send", map[string]any{"from": "bob@example.test", "to": "Quinn <Quinn@pal.test>", "subject": "hi", "text": "hi"}, nil)
	send("203.0.113.9", "quinn@pal.test", []string{"bob@example.test"}, "From a correspondent")
	// (Writing to Quinn also collected Quinn into Bob's contacts.)
	if s = b.find("inbox", "From a correspondent"); s == nil || !hasReason(b.why(s.ID), "in your contacts", -5) {
		t.Errorf("correspondent: %+v", s)
	}
	bob, _ := e.s.UserByName("bob")
	if !e.m.st.wroteTo(bob.ID, "quinn@pal.test") || e.m.st.wroteTo(bob.ID, "pat@pal.test") {
		t.Error("wroteTo")
	}
}

func TestReverseIPv6(t *testing.T) {
	if got := reverseIP(net.ParseIP("2001:db8::1")); got != "1.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.8.b.d.0.1.0.0.2" {
		t.Errorf("reverse: %s", got)
	}
	for _, ip := range []string{"127.0.0.1", "10.1.2.3", "::1", "fd00::1", "fe80::1"} {
		if r := reverseIP(net.ParseIP(ip)); r != "" {
			t.Errorf("%s looked up as %s", ip, r)
		}
	}
	e := newEnv(t, func(o *Options) { o.DNSBL = []string{"bl.test"} })
	e.listed("2001:db8::25")
	v := e.m.check(context.Background(), net.ParseIP("2001:db8::25"), "mx.x.test", "a@x.test", []byte(plain("a@x.test", "alice@example.test", "v6", "x")))
	if len(v.Listed) != 1 || !hasReason(&spamWhy{Reasons: v.Reasons}, "block list bl.test", 5) {
		t.Errorf("IPv6 listing: %+v", v)
	}
}

var (
	spamWords = strings.Fields("cheap pills casino winner lottery prize claim bitcoin crypto investment guaranteed income urgent offer exclusive bonus limited refund wallet")
	hamWords  = strings.Fields("meeting agenda project report tomorrow lunch team review notes schedule draft budget minutes slides garden weekend family dinner")
)

func words(list []string, i int) string {
	var out []string
	for j := 0; j < 8; j++ {
		out = append(out, list[(i*3+j*5)%len(list)])
	}
	return strings.Join(out, " ")
}

func TestJunkLearning(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.IMAPListen = "127.0.0.1:0" })
	e.imapEnv()
	e.dns.txt["bulk.test"] = []string{"v=spf1 ip4:203.0.113.0/24 -all"}
	a := e.login("alice")
	u, _ := e.s.UserByName("alice")
	put := func(box, subject, body string, seen bool) *Summary {
		t.Helper()
		raw := plain("Promo <deals@bulk.test>", "alice@example.test", subject, body+"\nhttp://bulk.test/x")
		s, err := e.m.deliver(u, box, []byte(strings.ReplaceAll(raw, "\n", "\r\n")), deliverOpts{auth: "spf=pass", seen: seen})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	info := func() filterInfo {
		var fi filterInfo
		a.get("junk", &fi)
		return fi
	}
	// Spam marked from the web client, good mail rescued from Junk.
	var spamIDs, hamIDs []int64
	for i := 0; i < 12; i++ {
		spamIDs = append(spamIDs, put(boxInbox, "Offer "+words(spamWords, i)[:12], words(spamWords, i), false).ID)
		hamIDs = append(hamIDs, put(boxJunk, "Re: "+words(hamWords, i)[:12], words(hamWords, i), false).ID)
	}
	a.post("spam", map[string]any{"ids": spamIDs, "spam": true}, nil)
	a.post("spam", map[string]any{"ids": hamIDs, "spam": false}, nil)
	if fi := info(); fi.Spam != 12 || fi.Ham != 12 || !fi.Active {
		t.Fatalf("learned: %+v", fi)
	}
	// Moving one back corrects the counts instead of adding up; moving it again changes nothing.
	a.post("spam", map[string]any{"ids": spamIDs[:1], "spam": false}, nil)
	a.post("spam", map[string]any{"ids": spamIDs[:1], "spam": false}, nil)
	if fi := info(); fi.Spam != 11 || fi.Ham != 13 {
		t.Fatalf("after correcting: %+v", fi)
	}
	a.post("spam", map[string]any{"ids": spamIDs[:1], "spam": true}, nil)

	// New mail is judged by what Alice taught (Bob's filter knows nothing).
	if err := e.smtpSend("203.0.113.7", "deals@bulk.test", []string{"alice@example.test", "bob@example.test"},
		plain("deals@bulk.test", "alice@example.test", "Exclusive bonus", words(spamWords, 20)+"\nhttp://bulk.test/y")); err != nil {
		t.Fatal(err)
	}
	s := a.find("junk", "Exclusive bonus")
	if s == nil || !hasReason(a.why(s.ID), "like the mail you marked as spam", 4) {
		t.Fatalf("learned spam not in Junk: %+v", s)
	}
	b := e.login("bob")
	if b.find("inbox", "Exclusive bonus") == nil {
		t.Error("Bob's copy should be in his Inbox")
	}
	if err := e.smtpSend("203.0.113.7", "deals@bulk.test", []string{"alice@example.test"},
		plain("deals@bulk.test", "alice@example.test", "Team notes", words(hamWords, 20))); err != nil {
		t.Fatal(err)
	}
	if s = a.find("inbox", "Team notes"); s == nil || !hasReason(a.why(s.ID), "Looks like your other mail", -2) {
		t.Fatalf("learned good mail: %+v", s)
	}

	// A mail program moving a message into Junk teaches the filter too.
	before := info().Spam
	ic := e.imapLogin("alice")
	if _, err := ic.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := ic.Move(imap.SeqSetNum(1), "Junk").Wait(); err != nil {
		t.Fatal(err)
	}
	if fi := info(); fi.Spam != before+1 {
		t.Errorf("IMAP move: spam %d, want %d", fi.Spam, before+1)
	}

	// Reset forgets everything.
	if a.post("junk", map[string]any{"reset": true}, nil); info().Spam != 0 {
		t.Error("reset kept counts")
	}
	var learned int
	e.m.st.db.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE learned<>0`).Scan(&learned)
	if learned != 0 {
		t.Errorf("%d messages still marked learned", learned)
	}

	// The first spam teaches what good mail looks like: read Inbox mail older than a day.
	for i := 0; i < 5; i++ {
		put(boxInbox, fmt.Sprintf("Old %d", i), words(hamWords, i), true)
	}
	e.m.st.db.Exec(`UPDATE mail_messages SET received=? WHERE subject LIKE 'Old %'`, time.Now().Add(-48*time.Hour).Unix())
	e.m.st.db.Exec(`UPDATE mail_bayes_users SET bootstrapped=0`)
	one := put(boxInbox, "Spam again", words(spamWords, 3), false)
	a.post("spam", map[string]any{"ids": []int64{one.ID}, "spam": true}, nil)
	if fi := info(); fi.Spam != 1 || fi.Ham < 5 {
		t.Errorf("bootstrap: %+v", fi)
	}
}

func TestGreylisting(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.Greylist = true })
	msg := plain("x@far.test", "alice@example.test", "Hello", "hi")
	if code := smtpCode(e.smtpSend("203.0.113.40", "x@far.test", []string{"alice@example.test"}, msg)); code != 451 {
		t.Fatalf("first attempt: %d", code)
	}
	if code := smtpCode(e.smtpSend("203.0.113.40", "x@far.test", []string{"alice@example.test"}, msg)); code != 451 {
		t.Fatalf("retry too early: %d", code)
	}
	// After the delay (moved back in the database), the retry from the same /24 passes.
	e.m.st.db.Exec(`UPDATE mail_greylist SET first=first-120`)
	if err := e.smtpSend("203.0.113.41", "x@far.test", []string{"alice@example.test"}, msg); err != nil {
		t.Fatalf("retry after the delay: %v", err)
	}
	// Known combination: no delay any more; a new sender is delayed.
	if err := e.smtpSend("203.0.113.40", "x@far.test", []string{"alice@example.test"}, msg); err != nil {
		t.Fatalf("known combination: %v", err)
	}
	if code := smtpCode(e.smtpSend("203.0.113.40", "y@far.test", []string{"alice@example.test"}, msg)); code != 451 {
		t.Fatalf("new sender: %d", code)
	}
	// Someone Alice wrote to is never delayed.
	a := e.login("alice")
	a.post("send", map[string]any{"from": "alice@example.test", "to": "friend@other.test", "subject": "hi", "text": "hi"}, nil)
	if err := e.smtpSend("192.0.2.80", "friend@other.test", []string{"alice@example.test"}, plain("friend@other.test", "alice@example.test", "Hi back", "x")); err != nil {
		t.Fatalf("correspondent greylisted: %v", err)
	}
	// A network that passed three times is trusted.
	e.m.st.db.Exec(`UPDATE mail_greylist_nets SET passes=3`)
	if err := e.smtpSend("203.0.113.99", "z@far.test", []string{"bob@example.test"}, msg); err != nil {
		t.Fatalf("trusted network: %v", err)
	}
	// Cleanup drops combinations that never came back.
	e.m.st.db.Exec(`UPDATE mail_greylist SET first=first-100000 WHERE passed=0`)
	e.m.cleanupGreylist()
	var n int
	e.m.st.db.QueryRow(`SELECT COUNT(*) FROM mail_greylist WHERE passed=0`).Scan(&n)
	if n != 0 {
		t.Errorf("%d stale entries left", n)
	}
}

func TestCombine(t *testing.T) {
	if p := combine(nil); p != 0.5 {
		t.Errorf("no clues: %v", p)
	}
	if p := combine([]float64{0.99, 0.98, 0.97, 0.95}); p < 0.9 {
		t.Errorf("spammy: %v", p)
	}
	if p := combine([]float64{0.01, 0.02, 0.05}); p > 0.1 {
		t.Errorf("hammy: %v", p)
	}
	if p := combine([]float64{0.99, 0.01}); math.Abs(p-0.5) > 0.1 {
		t.Errorf("mixed: %v", p)
	}
}
