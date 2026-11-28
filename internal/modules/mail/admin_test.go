package mail

import (
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"talanor/internal/server"
)

func TestSettingsAndAdminPage(t *testing.T) {
	m := New().(*Module)
	s, err := server.New(server.Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), Modules: []server.Module{m},
		Overrides: map[string]string{"mail.domain": "Example.TEST.", "mail.listen": "", "mail.max_size": "2 MB",
			"email.smtp_host": "mail.smtp2go.com"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if m.opts.Domain != "example.test" || m.opts.Hostname != "mx.example.test" || m.opts.MaxSize != 2<<20 || !m.opts.ProxyProtocol || m.opts.Listen != "" {
		t.Fatalf("options from settings: %+v", m.opts)
	}
	if m.spfInclude() != "spf.smtp2go.com" {
		t.Errorf("SPF include: %q", m.spfInclude())
	}
	s.CreateUser("alice", "secret-alice", "Alice", "")
	if err := s.AddToGroup(server.AdminGroup, "alice"); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	if _, err := c.PostForm(ts.URL+"/index.php/login", url.Values{"user": {"alice"}, "password": {"secret-alice"}}); err != nil {
		t.Fatal(err)
	}
	get := func() string {
		resp, err := c.Get(ts.URL + "/index.php/settings/admin/mail")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("admin mail page: %d", resp.StatusCode)
		}
		return string(b)
	}
	b := get()
	if !strings.Contains(b, "Mail domain") || !strings.Contains(b, "Fixed by a command line flag") || !strings.Contains(b, "Aliases") {
		t.Fatal("admin page misses settings or aliases")
	}
	csrf := regexp.MustCompile(`name="csrf" value="([A-Za-z0-9]+)"`).FindStringSubmatch(b)[1]
	resp, err := c.PostForm(ts.URL+"/index.php/settings/admin/mail", url.Values{"csrf": {csrf}, "action": {"alias-add"}, "address": {"info"}, "user": {"alice"}})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("add alias: %v", err)
	}
	if !strings.Contains(get(), "info@example.test") {
		t.Error("alias not listed")
	}
	if list, _ := m.Aliases(); len(list) != 1 || list[0][1] != "alice" {
		t.Errorf("aliases: %v", list)
	}
}

// Without a mail domain the module stays enabled but switches itself off;
// the Apps page says so and links to the Mail settings.
func TestAppsPageShowsUnconfiguredMail(t *testing.T) {
	m := New().(*Module)
	s, err := server.New(server.Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), Modules: []server.Module{m}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, st := range s.Modules() {
		if st.ID == "mail" && (!st.Enabled || st.Inactive == "") {
			t.Fatalf("mail state: %+v", st)
		}
	}
	s.CreateUser("alice", "secret-alice", "Alice", "")
	if err := s.AddToGroup(server.AdminGroup, "alice"); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	if _, err := c.PostForm(ts.URL+"/index.php/login", url.Values{"user": {"alice"}, "password": {"secret-alice"}}); err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get(ts.URL + "/index.php/settings/admin/modules")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{"not active", "No mail domain set", `href="/index.php/settings/admin/mail"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("Apps page misses %q", want)
		}
	}
	if strings.Count(string(b), "not active") != 1 {
		t.Error("other modules marked as not active")
	}
}
