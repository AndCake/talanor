package mail

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"talanor/internal/server"
)

// imapConn records the unilateral updates a connection receives.
type imapConn struct {
	*imapclient.Client
	mu      sync.Mutex
	exists  uint32
	expunge []uint32
	flags   map[uint32][]imap.Flag
}

func (e *env) imapEnv() {
	if e.m.IMAPAddr(5*time.Second) == nil {
		e.t.Fatal("IMAP listener did not start")
	}
}

// dialIMAP connects through the "relay" (PROXY header from loopback).
func (e *env) dialIMAP() *imapConn {
	e.t.Helper()
	conn, err := net.Dial("tcp", e.m.IMAPAddr(time.Second).String())
	if err != nil {
		e.t.Fatal(err)
	}
	fmt.Fprintf(conn, "PROXY TCP4 198.51.100.7 127.0.0.1 40000 993\r\n")
	ic := &imapConn{flags: map[uint32][]imap.Flag{}}
	ic.Client = imapclient.New(conn, &imapclient.Options{UnilateralDataHandler: &imapclient.UnilateralDataHandler{
		Expunge: func(seq uint32) {
			ic.mu.Lock()
			ic.expunge = append(ic.expunge, seq)
			ic.mu.Unlock()
		},
		Mailbox: func(d *imapclient.UnilateralDataMailbox) {
			if d.NumMessages != nil {
				ic.mu.Lock()
				ic.exists = *d.NumMessages
				ic.mu.Unlock()
			}
		},
		Fetch: func(msg *imapclient.FetchMessageData) {
			buf, err := msg.Collect()
			if err != nil {
				return
			}
			ic.mu.Lock()
			ic.flags[buf.SeqNum] = buf.Flags
			ic.mu.Unlock()
		},
	}})
	e.t.Cleanup(func() { ic.Close() })
	return ic
}

func (e *env) imapLogin(user string) *imapConn {
	e.t.Helper()
	c := e.dialIMAP()
	if err := c.Login(user, "secret-"+user).Wait(); err != nil {
		e.t.Fatalf("login %s: %v", user, err)
	}
	return c
}

func hasFlag(flags []imap.Flag, f imap.Flag) bool {
	for _, x := range flags {
		if strings.EqualFold(string(x), string(f)) {
			return true
		}
	}
	return false
}

func (e *env) deliverTo(user, subject, body string) *Summary {
	e.t.Helper()
	u, err := e.s.UserByName(user)
	if err != nil {
		e.t.Fatal(err)
	}
	raw := strings.ReplaceAll(plain("Carol <carol@sender.test>", user+"@example.test", subject, body), "\n", "\r\n")
	s, err := e.m.deliver(u, boxInbox, []byte(raw), deliverOpts{})
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func TestIMAP(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.IMAPListen = "127.0.0.1:0" })
	e.imapEnv()
	first := e.deliverTo("alice", "Hello over IMAP", "the needle is here")
	web := e.login("alice")

	// Logins: wrong password, chat-only member, user@domain.
	if err := e.dialIMAP().Login("alice", "wrong").Wait(); err == nil {
		t.Fatal("wrong password accepted")
	}
	if err := e.dialIMAP().Login("dana", "secret-dana").Wait(); err == nil {
		t.Fatal("chat-only member logged in")
	}
	c := e.dialIMAP()
	if err := c.Login("alice@example.test", "secret-alice").Wait(); err != nil {
		t.Fatalf("login with address: %v", err)
	}

	// Mailboxes with special use.
	list, err := c.List("", "*", nil).Collect()
	if err != nil {
		t.Fatal(err)
	}
	attrs := map[string][]imap.MailboxAttr{}
	for _, l := range list {
		attrs[l.Mailbox] = l.Attrs
	}
	for name, want := range map[string]imap.MailboxAttr{"Drafts": imap.MailboxAttrDrafts, "Sent": imap.MailboxAttrSent,
		"Archive": imap.MailboxAttrArchive, "Junk": imap.MailboxAttrJunk, "Trash": imap.MailboxAttrTrash} {
		found := false
		for _, a := range attrs[name] {
			found = found || a == want
		}
		if !found {
			t.Errorf("%s: attrs %v", name, attrs[name])
		}
	}
	if _, ok := attrs["INBOX"]; !ok {
		t.Fatalf("no INBOX in %v", attrs)
	}
	st, err := c.Status("INBOX", &imap.StatusOptions{NumMessages: true, NumUnseen: true, UIDNext: true}).Wait()
	if err != nil || *st.NumMessages != 1 || *st.NumUnseen != 1 {
		t.Fatalf("status: %+v %v", st, err)
	}

	// Select and read without and with \Seen.
	sel, err := c.Select("INBOX", nil).Wait()
	if err != nil || sel.NumMessages != 1 {
		t.Fatalf("select: %+v %v", sel, err)
	}
	peek := &imap.FetchItemBodySection{Peek: true}
	msgs, err := c.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{Envelope: true, Flags: true, UID: true, RFC822Size: true,
		BodyStructure: &imap.FetchItemBodyStructure{}, BodySection: []*imap.FetchItemBodySection{peek}}).Collect()
	if err != nil || len(msgs) != 1 {
		t.Fatalf("fetch: %v", err)
	}
	m := msgs[0]
	body := m.FindBodySection(peek)
	if m.Envelope.Subject != "Hello over IMAP" || int64(len(body)) != m.RFC822Size || !strings.Contains(string(body), "the needle") ||
		hasFlag(m.Flags, imap.FlagSeen) || m.UID != imap.UID(first.UID) {
		t.Fatalf("fetched %+v %q", m, body)
	}
	read := &imap.FetchItemBodySection{Specifier: imap.PartSpecifierText}
	msgs, _ = c.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{BodySection: []*imap.FetchItemBodySection{read}}).Collect()
	if len(msgs) != 1 || !hasFlag(msgs[0].Flags, imap.FlagSeen) {
		t.Fatalf("reading did not set \\Seen: %+v", msgs)
	}
	if s := web.find(boxInbox, "Hello over IMAP"); s == nil || !s.Seen {
		t.Fatal("web client does not see \\Seen")
	}

	// Flags and keywords from IMAP show in the web client; changes in the
	// web client reach IMAP.
	if err := c.Store(imap.SeqSetNum(1), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true,
		Flags: []imap.Flag{imap.FlagFlagged, "$label1"}}, nil).Close(); err != nil {
		t.Fatal(err)
	}
	if s := web.find(boxInbox, "Hello over IMAP"); !s.Flagged {
		t.Fatal("flag not stored")
	}
	f := false
	if st := web.post("flags", map[string]any{"ids": []int64{first.ID}, "seen": &f}, nil); st != 200 {
		t.Fatalf("web flags: %d", st)
	}
	if err := c.Noop().Wait(); err != nil {
		t.Fatal(err)
	}
	// The client may hand over unilateral data after Noop returns.
	waitFor(t, "unilateral FETCH FLAGS", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		got := c.flags[1]
		return !hasFlag(got, imap.FlagSeen) && hasFlag(got, imap.FlagFlagged) && hasFlag(got, "$label1")
	})

	// IDLE: a new message arrives.
	idle, err := c.Idle()
	if err != nil {
		t.Fatal(err)
	}
	e.deliverTo("alice", "Second one", "another body")
	waitFor(t, "EXISTS 2", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.exists == 2 })
	if err := idle.Close(); err != nil {
		t.Fatal(err)
	}
	if err := idle.Wait(); err != nil {
		t.Fatal(err)
	}

	// Search.
	res, err := c.UIDSearch(&imap.SearchCriteria{Text: []string{"NEEDLE"}}, nil).Wait()
	if err != nil || len(res.AllUIDs()) != 1 || res.AllUIDs()[0] != imap.UID(first.UID) {
		t.Fatalf("text search: %+v %v", res, err)
	}
	res, _ = c.Search(&imap.SearchCriteria{NotFlag: []imap.Flag{imap.FlagSeen}}, nil).Wait()
	if n := res.AllSeqNums(); len(n) != 2 {
		t.Errorf("unseen: %v", n)
	}
	res, _ = c.Search(&imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: "Subject", Value: "second"}}}, nil).Wait()
	if n := res.AllSeqNums(); len(n) != 1 || n[0] != 2 {
		t.Errorf("subject search: %v", n)
	}

	// APPEND (a mail program saving what it sent).
	raw := "From: alice@example.test\r\nTo: x@remote.test\r\nSubject: Sent from Thunderbird\r\nMessage-ID: <tb1@example.test>\r\n\r\nhi\r\n"
	ap := c.Append("Sent", int64(len(raw)), &imap.AppendOptions{Flags: []imap.Flag{imap.FlagSeen}})
	ap.Write([]byte(raw))
	ap.Close()
	ad, err := ap.Wait()
	if err != nil || ad.UID == 0 {
		t.Fatalf("append: %+v %v", ad, err)
	}
	if s := web.find(boxSent, "Sent from Thunderbird"); s == nil || !s.Seen {
		t.Fatal("appended message not in Sent")
	}

	// COPY and MOVE (new UIDs in the target), seen by a second connection.
	other := e.imapLogin("alice")
	if _, err := other.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	cd, err := c.Copy(imap.SeqSetNum(2), "Archive").Wait()
	if err != nil || len(cd.DestUIDs) != 1 {
		t.Fatalf("copy: %+v %v", cd, err)
	}
	md, err := c.Move(imap.SeqSetNum(1), "Archive").Wait()
	if err != nil || md.DestUIDs == nil {
		t.Fatalf("move: %+v %v", md, err)
	}
	c.mu.Lock()
	exp := append([]uint32(nil), c.expunge...)
	c.mu.Unlock()
	if len(exp) != 1 || exp[0] != 1 {
		t.Fatalf("move expunges: %v", exp)
	}
	if len(web.list(boxArchive)) != 2 || len(web.list(boxInbox)) != 1 {
		t.Fatal("web client does not see the copy and the move")
	}
	if err := other.Noop().Wait(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "EXPUNGE on the second connection", func() bool {
		other.mu.Lock()
		defer other.mu.Unlock()
		return len(other.expunge) == 1 && other.expunge[0] == 1
	})

	// \Deleted + EXPUNGE removes for good; a web delete reaches IMAP too.
	if err := c.Store(imap.SeqSetNum(1), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Expunge().Collect(); err != nil {
		t.Fatal(err)
	}
	if n := len(web.list(boxInbox)); n != 0 {
		t.Fatalf("inbox after expunge: %d", n)
	}
	if _, err := c.Select("Archive", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	arch := web.list(boxArchive)
	if st := web.post("delete", map[string]any{"ids": []int64{arch[0].ID}}, nil); st != 200 {
		t.Fatalf("web delete: %d", st)
	}
	c.mu.Lock()
	c.expunge = nil
	c.mu.Unlock()
	if err := c.Noop().Wait(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "EXPUNGE after the web delete", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.expunge) == 1
	})

	// Mailboxes.
	if err := c.Create("Projects", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	if err := c.Create("Projects", nil).Wait(); err == nil {
		t.Error("duplicate mailbox created")
	}
	if err := c.Create("A/B", nil).Wait(); err == nil {
		t.Error("nested mailbox created")
	}
	if err := c.Rename("Projects", "Clients", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete("Trash").Wait(); err == nil {
		t.Error("Trash deleted")
	}
	if err := c.Delete("Clients").Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Copy(imap.SeqSetNum(1), "Nowhere").Wait(); err == nil || !strings.Contains(err.Error(), "TRYCREATE") {
		t.Errorf("copy to missing mailbox: %v", err)
	}

	// Bob sees only his own mail.
	bob := e.imapLogin("bob")
	if st, err := bob.Status("INBOX", &imap.StatusOptions{NumMessages: true}).Wait(); err != nil || *st.NumMessages != 0 {
		t.Fatalf("bob's inbox: %+v %v", st, err)
	}
}

func TestIMAPPlaintextLogin(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.IMAPListen = "127.0.0.1:0"; o.ProxyProtocol = false })
	e.imapEnv()
	// From this machine (or the relay) a plain login works…
	conn, err := net.Dial("tcp", e.m.IMAPAddr(time.Second).String())
	if err != nil {
		t.Fatal(err)
	}
	c := imapclient.New(conn, nil)
	defer c.Close()
	if err := c.Login("alice", "secret-alice").Wait(); err != nil {
		t.Fatalf("local plain login: %v", err)
	}
	// …a direct connection from elsewhere must use TLS.
	if e.m.relayedConn(&fakeConn{remote: &net.TCPAddr{IP: net.ParseIP("203.0.113.5"), Port: 5555}}) {
		t.Error("a remote client counts as the relay")
	}
	if !e.m.relayedConn(&proxiedConn{Conn: &fakeConn{remote: &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1}},
		remote: &net.TCPAddr{IP: net.ParseIP("203.0.113.5"), Port: 5555}}) {
		t.Error("a relayed connection does not count as the relay")
	}
}

type fakeConn struct {
	net.Conn
	remote net.Addr
}

func (c *fakeConn) RemoteAddr() net.Addr { return c.remote }

var _ = server.ErrNeeds2FA

// The web client shows what to enter in a mail program and creates app
// passwords that work for IMAP.
func TestIMAPSetupDialog(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.IMAPListen = "127.0.0.1:0"; o.IMAPPublic = "mail.example.test:993" })
	e.imapEnv()
	web := e.login("alice")
	info, _ := web.boot["imap"].(map[string]any)
	if info["host"] != "mail.example.test" || info["port"] != float64(993) || info["security"] != "SSL/TLS" ||
		info["username"] != "alice" || info["email"] != "alice@example.test" || info["twoFactor"] != false {
		t.Fatalf("imap info: %v", info)
	}
	var res struct{ Password, Error string }
	if st := web.post("apppassword", map[string]any{"name": "Thunderbird", "password": "wrong"}, &res); st != 400 {
		t.Fatalf("wrong current password: %d", st)
	}
	if st := web.post("apppassword", map[string]any{"name": "Thunderbird", "password": "secret-alice"}, &res); st != 200 || len(res.Password) < 32 {
		t.Fatalf("app password: %d %+v", st, res)
	}
	if err := e.dialIMAP().Login("alice", res.Password).Wait(); err != nil {
		t.Fatalf("IMAP login with the app password: %v", err)
	}

	// Without IMAP there is nothing to show.
	e2 := newEnv(t)
	if v := e2.login("alice").boot["imap"]; v != nil {
		t.Errorf("imap info without IMAP: %v", v)
	}
}
