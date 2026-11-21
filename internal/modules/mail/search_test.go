package mail

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestSearchProvider(t *testing.T) {
	e := newEnv(t)
	e.dns.txt["sender.test"] = []string{"v=spf1 ip4:203.0.113.5 -all"}
	msg := plain("Sam <sam@sender.test>", "alice@example.test", "Harbour plans", "We meet at the lighthouse on Friday.")
	if err := e.smtpSend("203.0.113.5", "sam@sender.test", []string{"alice@example.test"}, msg); err != nil {
		t.Fatal(err)
	}
	c := e.login("alice")
	resp, err := c.c.Get(e.url + "/index.php/apps/search/?q=lighthouse")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(b)
	sum := c.find("inbox", "Harbour plans")
	for _, want := range []string{"Harbour plans", "Sam · ", "the <mark>lighthouse</mark>",
		fmt.Sprintf(`/index.php/apps/mail/#box/%d/%d`, sum.Mailbox, sum.ID)} {
		if !strings.Contains(page, want) {
			t.Fatalf("search page lacks %q:\n%s", want, page)
		}
	}
	// Bob does not find Alice's mail.
	resp, _ = e.login("bob").c.Get(e.url + "/index.php/apps/search/?q=lighthouse")
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(b), "Harbour plans") {
		t.Fatal("bob found alice's mail")
	}
}
