package campfire

import (
	"bufio"
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"talanor/internal/server"
)

// mailbox is a fake SMTP server that keeps every message.
type mailbox struct {
	mu   sync.Mutex
	msgs []string
}

func (b *mailbox) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.msgs
	b.msgs = nil
	return out
}

func fakeSMTP(t *testing.T) (string, int, *mailbox) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	box := &mailbox{}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r := bufio.NewReader(c)
				say := func(s string) { io.WriteString(c, s+"\r\n") }
				say("220 fake ESMTP")
				var data strings.Builder
				in := false
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if in {
						if line == ".\r\n" {
							in = false
							box.mu.Lock()
							box.msgs = append(box.msgs, data.String())
							box.mu.Unlock()
							data.Reset()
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
						in = true
						say("354 go ahead")
					case cmd == "QUIT":
						say("221 bye")
						return
					default:
						say("250 OK")
					}
				}
			}()
		}
	}()
	host, port, _ := net.SplitHostPort(l.Addr().String())
	p, _ := strconv.Atoi(port)
	return host, p, box
}

func newMailEnv(t *testing.T) (*env, *mailbox) {
	t.Helper()
	host, port, box := fakeSMTP(t)
	m := New().(*Module)
	s, err := server.New(server.Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), Modules: []server.Module{m},
		BaseURL: "https://cloud.example.com", SMTP: server.SMTPConfig{Host: host, Port: port, From: "Cloud <cloud@example.com>"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, u := range []string{"alice", "bob"} {
		if _, err := s.CreateUser(u, "secret-"+u, strings.ToUpper(u[:1])+u[1:], u+"@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return &env{t: t, s: s, m: m, ts: ts, url: ts.URL}, box
}

func TestEmailAboutMissedMessages(t *testing.T) {
	e, box := newMailEnv(t)
	alice, bob := e.login("alice", "secret-alice"), e.login("bob", "secret-bob")
	late := func() time.Time { return time.Now().Add(emailDelay + time.Minute) }

	// A direct message and a plain room message: only the direct message
	// counts, and not before the delay has passed.
	var dm Room
	alice.post("direct", map[string]any{"users": []int64{bob.me.ID}}, &dm)
	alice.post("send", map[string]any{"room": dm.ID, "body": "Lunch at noon?"}, nil)
	room := lobby(t, alice)
	alice.post("send", map[string]any{"room": room, "body": "hello everyone"}, nil)
	e.m.emailMissed(time.Now())
	if got := box.take(); len(got) != 0 {
		t.Fatalf("mailed before the delay: %v", got)
	}
	e.m.emailMissed(late())
	got := box.take()
	if len(got) != 1 {
		t.Fatalf("emails: %d %v", len(got), got)
	}
	for _, want := range []string{"To: bob@example.com", "Lunch at noon?", "https://cloud.example.com/index.php/apps/campfire/#room="} {
		if !strings.Contains(got[0], want) {
			t.Errorf("email lacks %q:\n%s", want, got[0])
		}
	}
	if strings.Contains(got[0], "hello everyone") {
		t.Errorf("plain room message mailed:\n%s", got[0])
	}
	// Mailed once only.
	e.m.emailMissed(late())
	if got := box.take(); len(got) != 0 {
		t.Fatalf("mailed twice: %v", got)
	}

	// A mention counts; the sender is not mailed about their own messages.
	alice.post("send", map[string]any{"room": room, "body": "@bob please look"}, nil)
	e.m.emailMissed(late())
	got = box.take()
	if len(got) != 1 || !strings.Contains(got[0], "@bob please look") || !strings.Contains(got[0], "To: bob@example.com") {
		t.Fatalf("mention mail: %v", got)
	}

	// Read in time: nothing.
	alice.post("send", map[string]any{"room": dm.ID, "body": "ping"}, nil)
	var msgs struct {
		Messages []Message `json:"messages"`
	}
	bob.get("/index.php/apps/campfire/api/messages?room="+itoa(dm.ID), &msgs)
	last := msgs.Messages[len(msgs.Messages)-1].ID
	bob.post("read", map[string]any{"room": dm.ID, "message": last}, nil)
	e.m.emailMissed(late())
	if got := box.take(); len(got) != 0 {
		t.Fatalf("mailed about read messages: %v", got)
	}

	// Online: nothing, and still mailed later once away.
	alice.post("send", map[string]any{"room": dm.ID, "body": "still there?"}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.url+"/index.php/apps/campfire/api/events?active=1&client=tab1", nil)
	resp, err := bob.c.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("events: %v", err)
	}
	defer resp.Body.Close()
	time.Sleep(200 * time.Millisecond)
	e.m.emailMissed(late())
	if got := box.take(); len(got) != 0 {
		t.Fatalf("mailed an online person: %v", got)
	}
	cancel()
	time.Sleep(200 * time.Millisecond)

	// Turned off in the profile.
	if st := bob.post("email", map[string]any{"on": false}, nil); st != 200 {
		t.Fatalf("email off: %d", st)
	}
	e.m.emailMissed(late())
	if got := box.take(); len(got) != 0 {
		t.Fatalf("mailed with emails off: %v", got)
	}
	if b := bob.boot()["email"].(map[string]any); b["available"] != true || b["on"] != false {
		t.Fatalf("bootstrap email: %v", b)
	}
	bob.post("email", map[string]any{"on": true}, nil)
	e.m.emailMissed(late())
	if got := box.take(); len(got) != 1 || !strings.Contains(got[0], "still there?") {
		t.Fatalf("after turning on: %v", got)
	}

	// Muted rooms stay silent.
	bob.post("rooms/notify", map[string]any{"room": dm.ID, "level": "nothing"}, nil)
	alice.post("send", map[string]any{"room": dm.ID, "body": "psst"}, nil)
	e.m.emailMissed(late())
	if got := box.take(); len(got) != 0 {
		t.Fatalf("mailed a muted room: %v", got)
	}
}
