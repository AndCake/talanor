package server

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSetupCreatesAdmin(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	e := &testEnv{t: t, s: s, ts: ts}

	for _, p := range []string{"/", "/index.php/login"} {
		resp, _ := e.do("GET", p, "", nil)
		if resp.StatusCode != http.StatusSeeOther || !strings.HasSuffix(resp.Header.Get("Location"), "/index.php/setup") {
			t.Fatalf("%s without accounts: %d %s", p, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	form := map[string]string{"Content-Type": formHdr}
	mustContain(t, e.expect("POST", "/index.php/setup", "name=Kunze&username=roq&password=short&repeat=short", form, 400), "at least 8")
	resp, _ := e.do("POST", "/index.php/setup", "name=Kunze+%26+Co&base_url=https%3A%2F%2Fcloud.example.com&username=roq&display=Robert&password=longsecret&repeat=longsecret", form)
	if resp.StatusCode != http.StatusSeeOther || len(resp.Cookies()) == 0 {
		t.Fatalf("setup: %d", resp.StatusCode)
	}
	u, err := s.UserByName("roq")
	if err != nil || !s.IsAdmin(u) {
		t.Fatalf("first account is not an administrator: %v", err)
	}
	if s.name() != "Kunze & Co" || s.configuredBaseURL() != "https://cloud.example.com" {
		t.Errorf("setup settings: %q %q", s.name(), s.configuredBaseURL())
	}
	// Setup is closed now.
	resp, _ = e.do("POST", "/index.php/setup", "name=X&username=mallory&password=longsecret&repeat=longsecret", form)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("second setup: %d", resp.StatusCode)
	}
	if _, err := s.UserByName("mallory"); err == nil {
		t.Fatal("second setup created an account")
	}
}

func TestExistingServerGetsAdmin(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{DataDir: dir, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	s.CreateLimitedUser("chat", "longsecret", "Chat")
	s.CreateUser("first", "longsecret", "", "")
	s.CreateUser("second", "longsecret", "", "")
	s.Close()
	s, err = New(Config{DataDir: dir, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for name, want := range map[string]bool{"chat": false, "first": true, "second": false} {
		u, _ := s.UserByName(name)
		if s.IsAdmin(u) != want {
			t.Errorf("%s admin: %v", name, !want)
		}
	}
	if err := s.DeleteUser("first", false); err != errLastAdmin {
		t.Errorf("deleting the last admin: %v", err)
	}
	if err := s.RemoveFromGroup(AdminGroup, "first"); err != errLastAdmin {
		t.Errorf("removing the last admin: %v", err)
	}
	if err := s.AddToGroup(AdminGroup, "chat"); err == nil {
		t.Error("chat-only member made admin")
	}
}

func adminEnv(t *testing.T) (*testEnv, *testEnv, map[string]string, string) {
	e := newEnv(t)
	if err := e.s.AddToGroup(AdminGroup, "alice"); err != nil {
		t.Fatal(err)
	}
	cookie, csrf := e.webLogin(t, "alice", "secret")
	form := map[string]string{"Content-Type": formHdr, "Cookie": cookie["Cookie"]}
	return e, e.as("", ""), form, csrf
}

func TestAdminAccess(t *testing.T) {
	e := newEnv(t)
	e.s.CreateUser("boss", "longsecret", "", "")
	e.s.AddToGroup(AdminGroup, "boss")
	cookie, _ := e.webLogin(t, "alice", "secret")
	anon := e.as("", "")
	anon.expect("GET", "/index.php/settings/admin", "", cookie, http.StatusForbidden)
	anon.expect("GET", "/index.php/settings/admin/users", "", cookie, http.StatusForbidden)
	anon.expect("GET", "/index.php/settings/admin/stats", "", cookie, http.StatusForbidden)
	if b := anon.expect("GET", "/index.php/settings/user", "", cookie, 200); strings.Contains(b, "/settings/admin") {
		t.Error("non-admin sees the administration link")
	}
	resp, _ := anon.do("GET", "/index.php/settings/admin", "", nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("anonymous admin page: %d", resp.StatusCode)
	}
	// Basic auth does not open the administration (web session only).
	resp, _ = e.do("GET", "/index.php/settings/admin", "", nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("admin page with basic auth: %d", resp.StatusCode)
	}
}

func TestAdminSettings(t *testing.T) {
	e, anon, form, csrf := adminEnv(t)
	cookie := map[string]string{"Cookie": form["Cookie"]}
	b := anon.expect("GET", "/index.php/settings/admin", "", cookie, 200)
	mustContain(t, b, "Setup checklist", "/settings/admin/email", "/settings/admin/general")

	// Invalid values: nothing is stored.
	b = anon.expect("POST", "/index.php/settings/admin/general", "csrf="+csrf+"&action=save&f_name=Team&f_trusted_proxies=nonsense&f_disk_reserve=1GB&f_rescan=15m", form, 400)
	mustContain(t, b, "invalid trusted proxy")
	if e.s.name() != "Talanor" {
		t.Fatal("partial save")
	}
	resp, _ := anon.do("POST", "/index.php/settings/admin/general", "csrf="+csrf+"&action=save&f_name=Team&f_trusted_proxies=10.0.0.1%0A10.1.0.0%2F16&f_disk_reserve=1GB&f_rescan=1h", form)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	if e.s.name() != "Team" || e.s.live().diskReserve != 1<<30 || len(e.s.live().trusted) != 2 {
		t.Errorf("live settings: %q %d %v", e.s.name(), e.s.live().diskReserve, e.s.live().trusted)
	}
	if got := e.s.Setting("general.trusted_proxies"); got != "10.0.0.1, 10.1.0.0/16" {
		t.Errorf("list stored as %q", got)
	}
	mustContain(t, anon.expect("GET", "/index.php/settings/admin/general", "", cookie, 200), "take effect after a restart", "Rescan interval")

	// Passwords are never shown and kept when left empty.
	anon.do("POST", "/index.php/settings/admin/email", "csrf="+csrf+"&action=save&f_smtp_host=mail.example.com&f_smtp_port=465&f_smtp_password=hunter22&f_smtp_from=Cloud+%3Ccloud%40example.com%3E", form)
	b = anon.expect("GET", "/index.php/settings/admin/email", "", cookie, 200)
	if strings.Contains(b, "hunter22") {
		t.Fatal("password shown")
	}
	anon.do("POST", "/index.php/settings/admin/email", "csrf="+csrf+"&action=save&f_smtp_host=mail.example.com&f_smtp_port=465&f_smtp_password=&f_smtp_from=Cloud+%3Ccloud%40example.com%3E", form)
	if c := e.s.smtp(); c.Password != "hunter22" || c.Port != 465 || !c.enabled() {
		t.Errorf("smtp: %+v", c)
	}
	anon.do("POST", "/index.php/settings/admin/email", "csrf="+csrf+"&action=save&f_smtp_host=mail.example.com&f_smtp_port=465&clear_smtp_password=1&f_smtp_from=Cloud+%3Ccloud%40example.com%3E", form)
	if e.s.smtp().Password != "" {
		t.Error("password not removed")
	}
	// CSRF is required.
	anon.expect("POST", "/index.php/settings/admin/general", "csrf=wrong&action=save&f_name=X", form, http.StatusForbidden)
}

func TestSettingOverrides(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{DataDir: dir, Logger: log.New(io.Discard, "", 0), Overrides: map[string]string{"email.smtp_host": "smtp.flag.example"},
		Name: "From Config"})
	if err != nil {
		t.Fatal(err)
	}
	if s.smtp().Host != "smtp.flag.example" || !s.settingOverridden("email.smtp_host") || s.name() != "From Config" {
		t.Fatalf("overrides: %+v %q", s.smtp(), s.name())
	}
	s.Close()
	// The flag is gone: its value stays; Config fields are not stored.
	s, err = New(Config{DataDir: dir, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.smtp().Host != "smtp.flag.example" || s.settingOverridden("email.smtp_host") || s.name() != "Talanor" {
		t.Fatalf("after removing the flag: %+v %q", s.smtp(), s.name())
	}
}

func TestAdminUsersAndGroups(t *testing.T) {
	e, anon, form, csrf := adminEnv(t)
	cookie := map[string]string{"Cookie": form["Cookie"]}
	post := func(p, body string, status int) string {
		t.Helper()
		return anon.expect("POST", "/index.php/settings/admin/"+p, "csrf="+csrf+"&"+body, form, status)
	}

	// A group, then an account in it with a link to set the password.
	post("groups", "action=create&name=staff&display=Staff", http.StatusSeeOther)
	b := post("users", "action=create&username=bob&display=Bob&email=bob%40example.com&quota=2+GB&group=staff", 200)
	mustContain(t, b, "/index.php/login/reset/", "was created")
	bob, err := e.s.UserByName("bob")
	if err != nil || bob.Quota != 2<<30 {
		t.Fatalf("bob: %+v %v", bob, err)
	}
	if g := e.s.UserGroups(bob); len(g) != 1 || g[0] != "staff" {
		t.Errorf("bob's groups: %v", g)
	}
	link := resetPath(b)
	resp, _ := anon.do("GET", link, "", nil)
	if resp.StatusCode != 200 {
		t.Errorf("reset link: %d", resp.StatusCode)
	}
	mustContain(t, anon.expect("GET", "/index.php/settings/admin/users", "", cookie, 200), "bob@example.com", ">staff<")

	// Make bob an administrator; alice cannot drop her own rights.
	post("users/bob", "action=groups&group=staff&group=admin", http.StatusSeeOther)
	if !e.s.IsAdmin(bob) {
		t.Fatal("bob is no admin")
	}
	mustContain(t, post("users/alice", "action=groups", 400), "your own administrator rights")
	post("users/bob", "action=profile&display=Bobby&email=&quota=", http.StatusSeeOther)
	if bob, _ = e.s.UserByName("bob"); bob.DisplayName != "Bobby" || bob.Quota >= 0 {
		t.Errorf("profile: %+v", bob)
	}
	post("users/bob", "action=password&password=bobsecret1", http.StatusSeeOther)
	e.webLogin(t, "bob", "bobsecret1")

	// Group page: members, delete.
	mustContain(t, anon.expect("GET", "/index.php/settings/admin/groups/staff", "", cookie, 200), "Bobby")
	post("groups/staff", "action=remove&user=bob", http.StatusSeeOther)
	post("groups/admin", "action=delete", 400)
	post("groups/staff", "action=delete", http.StatusSeeOther)

	// Deleting needs the name typed; alice cannot delete herself.
	post("users/bob", "action=delete&confirm=wrong", 400)
	post("users/bob", "action=delete&confirm=bob", http.StatusSeeOther)
	if _, err := e.s.UserByName("bob"); err == nil {
		t.Error("bob still exists")
	}
	if b := anon.expect("GET", "/index.php/settings/admin/users/alice", "", cookie, 200); strings.Contains(b, `value="delete"`) {
		t.Error("own account can be deleted")
	}
}

func TestAdminModulesAndRestart(t *testing.T) {
	e, anon, form, csrf := adminEnv(t)
	cookie := map[string]string{"Cookie": form["Cookie"]}
	anon.expect("POST", "/index.php/settings/admin/modules", "csrf="+csrf+"&module=notes&action=disable", form, http.StatusSeeOther)
	if e.s.disabledModules()["notes"] != true || !e.s.ModuleEnabled("notes") {
		t.Fatal("notes should be off after the restart only")
	}
	mustContain(t, anon.expect("GET", "/index.php/settings/admin/modules", "", cookie, 200), "off after restart", "take effect after a restart")
	anon.expect("POST", "/index.php/settings/admin/modules", "csrf="+csrf+"&module=files&action=disable", form, 400)

	// Without a program that restarts, there is no restart button.
	resp, _ := anon.do("POST", "/index.php/settings/admin/restart", "csrf="+csrf, form)
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("restart without CanRestart: %d", resp.StatusCode)
	}
	e.s.cfg.CanRestart = true
	anon.expect("POST", "/index.php/settings/admin/restart", "csrf="+csrf, form, 200)
	select {
	case <-e.s.RestartRequested():
	case <-time.After(2 * time.Second):
		t.Fatal("no restart requested")
	}
}

// resetPath finds the reset link (path) in a page.
func resetPath(body string) string {
	i := strings.Index(body, "/index.php/login/reset/")
	j := i + strings.IndexAny(body[i:], "<\" ")
	u, _ := url.Parse(body[i:j])
	return u.Path
}

func TestAdminSystemStats(t *testing.T) {
	_, anon, form, _ := adminEnv(t)
	cookie := map[string]string{"Cookie": form["Cookie"]}
	b := anon.expect("GET", "/index.php/settings/admin", "", cookie, 200)
	mustContain(t, b, `id="sys"`, "free", "/index.php/settings/admin/stats", "Disk (data directory)")

	var j struct {
		Samples   []sysSample `json:"samples"`
		DiskTotal int64       `json:"diskTotal"`
		Keep      int         `json:"keep"`
		Load      []float64   `json:"load"`
	}
	get := func(since int64) {
		t.Helper()
		j.Samples = nil
		body := anon.expect("GET", "/index.php/settings/admin/stats?since="+strconv.FormatInt(since, 10), "", cookie, 200)
		if err := json.Unmarshal([]byte(body), &j); err != nil {
			t.Fatalf("stats: %v %s", err, body)
		}
	}
	get(0)
	if j.DiskTotal <= 0 || j.Keep != sysKeep {
		t.Errorf("stats: disk %d keep %d", j.DiskTotal, j.Keep)
	}
	if runtime.GOOS != "linux" {
		return
	}
	if len(j.Load) != 3 {
		t.Errorf("load: %v", j.Load)
	}
	time.Sleep(sysInterval + 500*time.Millisecond)
	get(0)
	if len(j.Samples) == 0 {
		t.Fatal("no samples after one interval")
	}
	x := j.Samples[len(j.Samples)-1]
	if x.CPU == nil || *x.CPU < 0 || *x.CPU > 100 || len(x.Cores) == 0 || x.Mem == nil || x.Mem.Used > x.Mem.Total || x.RX == nil {
		t.Errorf("sample: %+v", x)
	}
	get(x.T)
	if len(j.Samples) != 0 {
		t.Errorf("since: %d old samples again", len(j.Samples))
	}
}
