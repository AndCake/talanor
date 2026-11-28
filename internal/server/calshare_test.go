package server

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestCalendarSharing(t *testing.T) {
	e := newEnv(t)
	if _, err := e.s.CreateUser("bob", "bobpw", "Bob B.", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.CreateUser("carol", "carolpw", "Carol C.", ""); err != nil {
		t.Fatal(err)
	}
	alice, bob := e, e.as("bob", "bobpw")
	aliceWeb := newWebClient(t, e)
	base := "/index.php/apps/calendar/"
	aliceCal := "/remote.php/dav/calendars/alice/personal/"
	bobHome := "/remote.php/dav/calendars/bob/"
	shared := bobHome + "personal_shared_by_alice/"
	alice.expect("PUT", aliceCal+"ev1.ics", testEvent, nil, 201)

	// Sharing checks.
	mustErr(t, aliceWeb.post(base, url.Values{"action": {"share"}, "col": {"personal"}, "user": {"nobody"}}, 303), "valid user")
	mustErr(t, aliceWeb.post(base, url.Values{"action": {"share"}, "col": {"personal"}, "user": {"alice"}}, 303), "yourself")
	mustErr(t, aliceWeb.post(base, url.Values{"action": {"share"}, "col": {"nope"}, "user": {"bob"}}, 303), "not found")
	mustMsg(t, aliceWeb.post(base, url.Values{"action": {"share"}, "col": {"personal"}, "user": {"bob"}, "access": {"read"}}, 303), "Shared Personal with Bob B.")
	mustErr(t, aliceWeb.post(base, url.Values{"action": {"share"}, "col": {"personal"}, "user": {"bob"}}, 303), "already shared")

	// Bob's phone sees the calendar, marked read only, owned by alice.
	propfind := `<d:propfind xmlns:d="DAV:" xmlns:a="http://apple.com/ns/ical/"><d:prop><d:displayname/><d:owner/><d:current-user-privilege-set/><d:sync-token/><a:calendar-color/></d:prop></d:propfind>`
	b := bob.expect("PROPFIND", bobHome, propfind, map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, bobHome+"personal/", shared, "<d:displayname>Personal (Alice A.)</d:displayname>",
		"<d:owner><d:href>/remote.php/dav/principals/users/alice/</d:href></d:owner>")
	b = bob.expect("PROPFIND", shared, propfind, map[string]string{"Depth": "0"}, 207)
	mustNotContain(t, b, "<d:write-content/>", "<d:bind/>")
	mustContain(t, b, "<d:read/>", "http://sabre.io/ns/sync/2")
	if got := bob.expect("GET", shared+"ev1.ics", "", nil, 200); got != testEvent {
		t.Fatal("shared event differs")
	}
	bob.expect("PUT", shared+"new.ics", strings.Replace(testEvent, "ev1@test", "bob@test", 1), nil, 403)
	bob.expect("DELETE", shared+"ev1.ics", "", nil, 403)
	// Carol has no access; Bob can't reach Alice's home directly.
	e.as("carol", "carolpw").expect("PROPFIND", "/remote.php/dav/calendars/carol/personal_shared_by_alice/", "", map[string]string{"Depth": "0"}, 404)
	bob.expect("PROPFIND", aliceCal, "", map[string]string{"Depth": "0"}, 403)

	// Bob's own name and color don't change Alice's calendar.
	bob.expect("PROPPATCH", shared, `<d:propertyupdate xmlns:d="DAV:" xmlns:a="http://apple.com/ns/ical/"><d:set><d:prop><d:displayname>Alice's</d:displayname><a:calendar-color>#00ff00</a:calendar-color></d:prop></d:set></d:propertyupdate>`, nil, 207)
	mustContain(t, bob.expect("PROPFIND", shared, propfind, map[string]string{"Depth": "0"}, 207), "<d:displayname>Alice's</d:displayname>", "#00ff00")
	b = alice.expect("PROPFIND", aliceCal, propfind, map[string]string{"Depth": "0"}, 207)
	mustContain(t, b, "<d:displayname>Personal</d:displayname>", "#f5a623", "<d:write-content/>")

	// Bob's web calendar shows Alice's events read only.
	bobWeb := &webClient{t: t, anon: e.as("", "")}
	bobWeb.cookie, bobWeb.csrf = e.webLogin(t, "bob", "bobpw")
	bobWeb.post(base, url.Values{"action": {"timezone"}, "tz": {"Europe/Berlin"}}, 303)
	page := bobWeb.get(base+"?date=2026-11-01", 200)
	mustContain(t, page, "Dentist", "shared by Alice A. · read only", "settings?col=personal_shared_by_alice")
	// The settings page of the shared calendar: no sharing, no booking pages.
	set := bobWeb.get(base+"settings?col=personal_shared_by_alice", 200)
	mustContain(t, set, "shared by Alice A. · read only", "Remove from my calendars", "Name and color are only changed for you")
	mustNotContain(t, set, `value="share">`, "Booking pages", "Import .ics")
	mustContain(t, bobWeb.get(base+"settings?col=personal", 200), `name="action" value="share">`, "Booking pages")
	link := eventLinks(page)[0]
	ev := bobWeb.get(link, 200)
	mustContain(t, ev, "shared with you by Alice A.", `<fieldset class="plain" disabled>`)
	mustNotContain(t, ev, ">Save</button>", "Delete event")
	mustErr(t, bobWeb.post(base+"event", url.Values{"action": {"delete"}, "col": {"personal_shared_by_alice"}, "uri": {"ev1.ics"}}, 303), "read-only")
	mustErr(t, bobWeb.post(base+"event", url.Values{"action": {"save"}, "target": {"personal_shared_by_alice"}, "title": {"x"},
		"sdate": {"2026-11-01"}, "stime": {"10:00"}, "edate": {"2026-11-01"}, "etime": {"11:00"}}, 303), "read-only")
	mustContain(t, bobWeb.upload(base+"import", map[string]string{"col": "personal_shared_by_alice"}, "x.ics", testEvent), "read-only")
	alice.expect("GET", aliceCal+"ev1.ics", "", nil, 200)

	// Alice lists the share and allows editing.
	mustContain(t, aliceWeb.get(base, 200), "shared with 1")
	page = aliceWeb.get(base+"settings?col=personal", 200)
	mustContain(t, page, "Bob B.", `<option value="read" selected>Can view</option>`, `<option value="bob">Bob B.</option>`)
	mustMsg(t, aliceWeb.post(base+"settings", url.Values{"action": {"update"}, "col": {"personal"}, "name": {"Personal"}, "color": {"#0082c9"}}, 303), "saved")
	shareID := regexp.MustCompile(`name="action" value="share-access"><input type="hidden" name="share" value="(\d+)"`).FindStringSubmatch(page)[1]
	mustMsg(t, aliceWeb.post(base, url.Values{"action": {"share-access"}, "col": {"personal"}, "share": {shareID}, "access": {"write"}}, 303), "Access changed")
	mustContain(t, bob.expect("PROPFIND", shared, propfind, map[string]string{"Depth": "0"}, 207), "<d:write-content/>")

	// Bob's changes land in Alice's calendar and her sync sees them.
	bob.expect("PUT", shared+"bob.ics", strings.Replace(testEvent, "ev1@test", "bob@test", 1), nil, 201)
	syncReq := `<d:sync-collection xmlns:d="DAV:"><d:sync-token>http://sabre.io/ns/sync/2</d:sync-token><d:prop><d:getetag/></d:prop></d:sync-collection>`
	b = alice.expect("REPORT", aliceCal, syncReq, nil, 207)
	mustContain(t, b, aliceCal+"bob.ics", "sync/3")
	b = bob.expect("REPORT", shared, syncReq, nil, 207)
	mustContain(t, b, shared+"bob.ics", "sync/3")

	// Bob edits Alice's event on the web page and moves his own to his calendar.
	form := bobWeb.get(base+"event?col=personal_shared_by_alice&uri=ev1.ics", 200)
	mustNotContain(t, form, "disabled>")
	mustContain(t, form, `<option value="personal_shared_by_alice" selected>Alice&#39;s</option>`)
	etag := regexp.MustCompile(`name="etag" value="([^"]+)"`).FindStringSubmatch(form)[1]
	mustMsg(t, bobWeb.post(base+"event", url.Values{"action": {"save"}, "col": {"personal_shared_by_alice"}, "uri": {"ev1.ics"}, "etag": {etag},
		"target": {"personal_shared_by_alice"}, "title": {"Dentist (Bob drives)"}, "sdate": {"2026-11-05"}, "stime": {"10:00"},
		"edate": {"2026-11-05"}, "etime": {"11:00"}, "repeat": {"none"}}, 303), "Event saved")
	mustContain(t, alice.expect("GET", aliceCal+"ev1.ics", "", nil, 200), "SUMMARY:Dentist (Bob drives)", "BEGIN:VALARM")
	bobWeb.post(base+"event", url.Values{"action": {"save"}, "col": {"personal_shared_by_alice"}, "uri": {"bob.ics"},
		"target": {"personal"}, "title": {"Dentist"}, "sdate": {"2026-11-05"}, "stime": {"10:00"}, "edate": {"2026-11-05"}, "etime": {"11:00"}, "repeat": {"none"}}, 303)
	alice.expect("GET", aliceCal+"bob.ics", "", nil, 404)
	bob.expect("GET", bobHome+"personal/bob.ics", "", nil, 200)

	// A name collision in Bob's home gets a suffix; resharing is refused.
	mustMsg(t, aliceWeb.post(base, url.Values{"action": {"create"}, "name": {"Team"}, "uri": {"team"}}, 303), "created")
	bobWeb.post(base, url.Values{"action": {"create"}, "name": {"Mine"}, "uri": {"team_shared_by_alice"}}, 303)
	aliceWeb.post(base, url.Values{"action": {"share"}, "col": {"team"}, "user": {"bob"}, "access": {"read"}}, 303)
	bob.expect("PROPFIND", bobHome+"team_shared_by_alice-2/", "", map[string]string{"Depth": "0"}, 207)
	mustErr(t, bobWeb.post(base, url.Values{"action": {"share"}, "col": {"personal_shared_by_alice"}, "user": {"carol"}}, 303), "not found")

	// Bob removes one calendar from his home (Alice keeps it), and Alice
	// deleting the other one ends that share too.
	bob.expect("DELETE", bobHome+"team_shared_by_alice-2/", "", nil, 204)
	alice.expect("PROPFIND", "/remote.php/dav/calendars/alice/team/", "", map[string]string{"Depth": "0"}, 207)
	mustMsg(t, bobWeb.post(base, url.Values{"action": {"delete"}, "col": {"personal_shared_by_alice"}}, 303), "Removed")
	alice.expect("GET", aliceCal+"ev1.ics", "", nil, 200)
	mustNotContain(t, bob.expect("PROPFIND", bobHome, "", map[string]string{"Depth": "1"}, 207), "personal_shared_by_alice/")
	aliceWeb.post(base, url.Values{"action": {"share"}, "col": {"team"}, "user": {"bob"}}, 303)
	aliceWeb.post(base, url.Values{"action": {"delete"}, "col": {"team"}}, 303)
	mustNotContain(t, bob.expect("PROPFIND", bobHome, "", map[string]string{"Depth": "1"}, 207), "team_shared_by_alice-2")

	// Unshare via the form.
	aliceWeb.post(base, url.Values{"action": {"share"}, "col": {"personal"}, "user": {"bob"}}, 303)
	page = aliceWeb.get(base+"settings?col=personal", 200)
	shareID = regexp.MustCompile(`name="action" value="unshare"><input type="hidden" name="share" value="(\d+)"`).FindStringSubmatch(page)[1]
	loc := aliceWeb.post(base+"settings", url.Values{"action": {"unshare"}, "col": {"personal"}, "share": {shareID}}, 303)
	mustMsg(t, loc, "No longer shared")
	if !strings.HasPrefix(loc, base+"settings?col=personal&msg=") || !strings.HasSuffix(loc, "#sharing") {
		t.Fatalf("back to the settings page: %s", loc)
	}
	bob.expect("PROPFIND", shared, "", map[string]string{"Depth": "0"}, 404)
	// Deleting a user removes the shares they received.
	aliceWeb.post(base, url.Values{"action": {"share"}, "col": {"personal"}, "user": {"carol"}}, 303)
	if err := e.s.DeleteUser("carol", false); err != nil {
		t.Fatal(err)
	}
	var n int
	e.s.db.QueryRow(`SELECT COUNT(*) FROM collection_shares`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d shares left", n)
	}
}
