package campfire

import (
	"io"
	"strings"
	"testing"
)

func (c *client) page(p string) string {
	c.e.t.Helper()
	resp, err := c.c.Get(c.e.url + p)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		c.e.t.Fatalf("GET %s: %d", p, resp.StatusCode)
	}
	return string(b)
}

func TestDashboardCard(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.login("alice", "secret-alice"), e.login("bob", "secret-bob")
	if p := bob.page("/index.php/apps/dashboard/"); !strings.Contains(p, `id="db-chat"`) || !strings.Contains(p, "No new messages.") {
		t.Fatalf("empty chat card missing:\n%s", p)
	}
	room := lobby(t, alice)
	if st := alice.post("send", map[string]any{"room": room, "body": "Hi @bob, the report is ready"}, nil); st != 200 {
		t.Fatal(st)
	}
	var d Room
	alice.post("direct", map[string]any{"users": []int64{bob.me.ID}}, &d)
	if st := alice.post("send", map[string]any{"room": d.ID, "body": "lunch today?"}, nil); st != 200 {
		t.Fatal(st)
	}
	// Alice's own messages are not new for her; her notes room never shows.
	if p := alice.page("/index.php/apps/dashboard/"); strings.Contains(p, "lunch today?") || strings.Contains(p, "Your notes") {
		t.Fatalf("alice's card shows her own messages:\n%s", p)
	}
	p := bob.page("/index.php/apps/dashboard/")
	for _, want := range []string{"<b>2</b> for you in Chat", "2 new", ">Alice<", "lunch today?", "Hi @bob, the report is ready", "#room="} {
		if !strings.Contains(p, want) {
			t.Errorf("bob's dashboard lacks %q", want)
		}
	}
	// The direct message (newer) comes before the mention.
	if strings.Index(p, "lunch today?") > strings.Index(p, "the report is ready") {
		t.Error("direct message not first")
	}
}
