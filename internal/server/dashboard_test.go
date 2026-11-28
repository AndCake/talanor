package server

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// noonZone is a fixed time zone where it is about noon now, so the test's
// events fall on "today" whenever it runs.
func noonZone() (*time.Location, string) {
	n := 12 - time.Now().UTC().Hour()
	name := fmt.Sprintf("Etc/GMT%+d", -n) // Etc/GMT-2 is UTC+2
	if n == 0 {
		name = "Etc/GMT"
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc, name
}

func TestDashboard(t *testing.T) {
	e := newEnv(t)
	u, _ := e.s.UserByName("alice")
	loc, zone := noonZone()
	if err := e.s.setUserSetting(u.ID, calTZSetting, zone); err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(loc)
	at := func(h, m int) string {
		return time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, loc).UTC().Format("20060102T150405Z")
	}
	day := func(d int) string { return now.AddDate(0, 0, d).Format("20060102") }
	cal := "/remote.php/dav/calendars/alice/personal/"
	put := func(name, body string) { e.expect("PUT", cal+name, calendarWith(body), nil, 201) }
	put("past.ics", "BEGIN:VEVENT\nUID:past\nDTSTAMP:20240101T000000Z\nDTSTART:"+at(8, 0)+"\nDTEND:"+at(8, 45)+"\nSUMMARY:Morning run\nEND:VEVENT")
	put("sync.ics", "BEGIN:VEVENT\nUID:sync\nDTSTAMP:20240101T000000Z\nDTSTART:"+at(15, 0)+"\nDTEND:"+at(15, 30)+"\nSUMMARY:Weekly sync\nLOCATION:https://meet.example.test/sync\nEND:VEVENT")
	put("dentist.ics", "BEGIN:VEVENT\nUID:dentist\nDTSTAMP:20240101T000000Z\nDTSTART:"+at(17, 0)+"\nDTEND:"+at(18, 0)+"\nSUMMARY:Dentist\nLOCATION:Main Street 4\nEND:VEVENT")
	put("off.ics", "BEGIN:VEVENT\nUID:off\nDTSTAMP:20240101T000000Z\nDTSTART:"+at(16, 0)+"\nDTEND:"+at(16, 30)+"\nSUMMARY:Called off\nSTATUS:CANCELLED\nEND:VEVENT")
	put("holiday.ics", "BEGIN:VEVENT\nUID:holiday\nDTSTAMP:20240101T000000Z\nDTSTART;VALUE=DATE:"+day(0)+"\nDTEND;VALUE=DATE:"+day(1)+"\nSUMMARY:Bank holiday\nEND:VEVENT")
	put("later.ics", "BEGIN:VEVENT\nUID:later\nDTSTAMP:20240101T000000Z\nDTSTART:"+day(7)+"T090000Z\nSUMMARY:Next week\nEND:VEVENT")
	put("late.ics", "BEGIN:VTODO\nUID:late\nDTSTAMP:20240101T000000Z\nSUMMARY:Renew the domain\nDUE;VALUE=DATE:"+day(-1)+"\nEND:VTODO")
	put("today.ics", "BEGIN:VTODO\nUID:today\nDTSTAMP:20240101T000000Z\nSUMMARY:Send the invoice\nDUE;VALUE=DATE:"+day(0)+"\nEND:VTODO")
	put("done.ics", "BEGIN:VTODO\nUID:done\nDTSTAMP:20240101T000000Z\nSUMMARY:Already done\nSTATUS:COMPLETED\nDUE;VALUE=DATE:"+day(0)+"\nEND:VTODO")
	put("soon.ics", "BEGIN:VTODO\nUID:soon\nDTSTAMP:20240101T000000Z\nSUMMARY:Not yet due\nDUE;VALUE=DATE:"+day(3)+"\nEND:VTODO")
	dav := "/remote.php/dav/files/alice"
	e.expect("PUT", dav+"/Plan.docx", string(testZip(t, map[string]string{"word/document.xml": `<w:document xmlns:w="w"><w:body><w:p><w:r><w:t>Plan</w:t></w:r></w:p></w:body></w:document>`})), nil, 201)
	e.expect("PUT", dav+"/.hidden.txt", "secret", nil, 201)
	e.s.notify(u, Notification{App: "files", Subject: "Bob shared the folder Trip", Link: "/apps/files/?dir=%2FTrip"})

	ck, csrf := e.webLogin(t, "alice", "secret")
	anon := e.as("", "")

	// The start page and the logo lead to the dashboard.
	resp, _ := anon.do("GET", "/index.php/", "", ck)
	if loc := resp.Header.Get("Location"); resp.StatusCode != 303 || loc != "/index.php/apps/dashboard/" {
		t.Fatalf("start page: %d %q", resp.StatusCode, loc)
	}
	resp, _ = anon.do("POST", "/index.php/login", "user=alice&password=secret", map[string]string{"Content-Type": formHdr})
	if loc := resp.Header.Get("Location"); loc != "/index.php/" {
		t.Fatalf("after login: %q", loc)
	}

	page := anon.expect("GET", "/index.php/apps/dashboard/", "", ck, 200)
	mustContain(t, page,
		"Good afternoon, Alice.",
		"Morning run", "Weekly sync", `href="https://meet.example.test/sync"`, "Dentist", "Main Street 4", "Bank holiday", "All day",
		`class="db-now"`, "db-ev past", "db-ev next",
		"<b>3</b> events today", "<b>2</b> tasks due",
		"Renew the domain", "Overdue · yesterday", "Send the invoice",
		"Plan.docx", "in / ·",
		"Bob shared the folder Trip", "<b>1</b> notification",
		"Storage", "Trash and versions",
		"Create new", "/index.php/apps/calendar/event?date=", "Upload",
	)
	mustNotContain(t, page, "ZgotmplZ", "Called off", "Already done", "Not yet due", ".hidden.txt", "Next week", `class="card db-card db-system"`)
	// The past event comes before the "now" line, the next one after it.
	if i, j, k := strings.Index(page, "Morning run"), strings.Index(page, `class="db-now"`), strings.Index(page, "Weekly sync"); !(i < j && j < k) {
		t.Errorf("order: run %d, now %d, sync %d", i, j, k)
	}
	// The bell sits at the right end of the app bar; no search icon there.
	mustContain(t, page, `class="end"`)
	mustNotContain(t, page, `aria-label="Search"`)

	// Ticking a task off writes it (also for phones) and drops it from the card.
	anon.expect("POST", "/index.php/apps/dashboard/task", "col=personal&uri=today.ics&done=1", map[string]string{"Content-Type": formHdr, "Cookie": ck["Cookie"]}, 403)
	anon.expect("POST", "/index.php/apps/dashboard/task", "csrf="+csrf+"&col=personal&uri=today.ics&done=1", map[string]string{"Content-Type": formHdr, "Cookie": ck["Cookie"]}, 200)
	mustContain(t, e.expect("GET", cal+"today.ics", "", nil, 200), "STATUS:COMPLETED", "PERCENT-COMPLETE:100")
	anon.expect("POST", "/index.php/apps/dashboard/task", "csrf="+csrf+"&col=personal&uri=nope.ics&done=1", map[string]string{"Content-Type": formHdr, "Cookie": ck["Cookie"]}, 404)
	live := anon.expect("GET", "/index.php/apps/dashboard/?part=live", "", ck, 200)
	mustContain(t, live, `data-part="facts"`, `data-part="live"`, "<b>1</b> task due", "quiet")
	mustNotContain(t, live, "Send the invoice", "<html")
	// And back.
	anon.expect("POST", "/index.php/apps/dashboard/task", "csrf="+csrf+"&col=personal&uri=today.ics&done=0", map[string]string{"Content-Type": formHdr, "Cookie": ck["Cookie"]}, 200)
	mustContain(t, anon.expect("GET", "/index.php/apps/dashboard/?part=live", "", ck, 200), "Send the invoice")

	// Live search.
	b := anon.expect("GET", "/index.php/apps/dashboard/search?q=Plan", "", ck, 200)
	mustContain(t, b, `"title":"Plan.docx"`, `"all":"/index.php/apps/search/?q=Plan"`)
	anon.expect("GET", "/index.php/apps/dashboard/search?q=Plan", "", nil, 401)
	anon.expect("GET", "/index.php/apps/dashboard/task", "", ck, 403)

	// Administrators see the system's health.
	if err := e.s.AddToGroup(AdminGroup, "alice"); err != nil {
		t.Fatal(err)
	}
	page = anon.expect("GET", "/index.php/apps/dashboard/", "", ck, 200)
	mustContain(t, page, `class="card db-card db-system"`, "Backups are off", "Server address", "Outgoing email", `data-stats="/index.php/settings/admin/stats"`)

	// Not logged in: the login page.
	resp, _ = anon.do("GET", "/index.php/apps/dashboard/", "", nil)
	if resp.StatusCode != 303 || !strings.Contains(resp.Header.Get("Location"), "/login") {
		t.Fatalf("anonymous: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestDashboardEmpty(t *testing.T) {
	e := newEnv(t)
	ck, _ := e.webLogin(t, "alice", "secret")
	page := e.as("", "").expect("GET", "/index.php/apps/dashboard/", "", ck, 200)
	mustContain(t, page, "No events today.", "Nothing due. Nice.", "No files yet.", "You’re all caught up.", "All quiet. Nothing new.")
}

func TestHomeWithoutDashboard(t *testing.T) {
	e := newEnv(t)
	e.s.dashOn = false
	ck, _ := e.webLogin(t, "alice", "secret")
	resp, _ := e.as("", "").do("GET", "/index.php/", "", ck)
	if loc := resp.Header.Get("Location"); loc != "/index.php/apps/files/" {
		t.Fatalf("start page without the dashboard: %q", loc)
	}
}

func TestDashboardHelpers(t *testing.T) {
	now := time.Date(2026, 11, 28, 9, 41, 0, 0, time.UTC)
	for in, want := range map[time.Time]string{
		now.Add(-time.Hour):     "08:41",
		now.AddDate(0, 0, -2):   "Thu",
		now.AddDate(0, -2, 0):   "28 Sep",
		now.AddDate(-1, 0, 0):   "28 Nov 2025",
		now.Add(26 * time.Hour): "29 Nov",
	} {
		if got := ShortTime(in, now); got != want {
			t.Errorf("ShortTime(%v) = %q, want %q", in, got, want)
		}
	}
	if durationText(45*time.Minute) != "45 min" || durationText(2*time.Hour) != "2 h" || durationText(90*time.Minute) != "1 h 30 min" {
		t.Error("durationText")
	}
	if untilText(19*time.Minute) != "in 19 min" || untilText(150*time.Minute) != "in 3 h" || untilText(30*time.Second) != "starting now" {
		t.Error("untilText")
	}
	if AvatarColor("a@b") != AvatarColor("A@B") || !strings.HasPrefix(AvatarColor("x"), "hsl(") {
		t.Error("AvatarColor")
	}
	if g := greeting(now, &User{Username: "roq", DisplayName: "Robin K."}); g != "Good morning, Robin." {
		t.Error(g)
	}
	if !isWebLink("https://meet.example/x") || isWebLink("Room 4") || isWebLink("https://a b") {
		t.Error("isWebLink")
	}
}
