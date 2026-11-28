package mail

import (
	"io"
	"strings"
	"testing"
)

func TestDashboardCard(t *testing.T) {
	e := newEnv(t)
	a, b := e.login("alice"), e.login("bob")
	page := func(c *client) string {
		resp, err := c.c.Get(e.url + "/index.php/apps/dashboard/")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	if p := page(b); !strings.Contains(p, `id="db-mail"`) || !strings.Contains(p, "No new mail.") {
		t.Fatalf("empty mail card missing:\n%s", p)
	}
	if st := a.post("send", map[string]any{"from": "alice@example.test", "to": "Bob <bob@example.test>", "subject": "Quarterly plans", "text": "See you at ten."}, nil); st != 200 {
		t.Fatalf("send: %d", st)
	}
	p := page(b)
	for _, want := range []string{"<b>1</b> unread mail", "1 unread", "Quarterly plans · See you at ten.", "/index.php/apps/mail/#box/", "Mail</span>"} {
		if !strings.Contains(p, want) {
			t.Errorf("dashboard lacks %q", want)
		}
	}
	// Read: gone from the card.
	m := b.find("inbox", "Quarterly plans")
	if st := b.post("flags", map[string]any{"ids": []int64{m.ID}, "seen": true}, nil); st != 200 {
		t.Fatalf("flags: %d", st)
	}
	if p := page(b); strings.Contains(p, "Quarterly plans") || !strings.Contains(p, "No new mail.") {
		t.Error("read message still on the dashboard")
	}
	// The quick create row offers a new mail.
	if !strings.Contains(p, "/index.php/apps/mail/#compose") {
		t.Error("no Mail button")
	}
}
