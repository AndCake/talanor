package server

import (
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// nextMonday is a Monday at least two days ahead, at midnight in loc.
func nextMonday(loc *time.Location) time.Time {
	d := time.Now().In(loc).AddDate(0, 0, 2)
	for d.Weekday() != time.Monday {
		d = d.AddDate(0, 0, 1)
	}
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc)
}

func clockTimes(ts []time.Time, loc *time.Location) string {
	var out []string
	for _, t := range ts {
		out = append(out, t.In(loc).Format("15:04"))
	}
	return strings.Join(out, " ")
}

func TestBookingSlots(t *testing.T) {
	e := newItipEnv(t)
	c := newWebClient(t, e.testEnv)
	c.post("/index.php/apps/calendar/", url.Values{"action": {"timezone"}, "tz": {"Europe/Berlin"}}, 303)
	c.post("/index.php/apps/calendar/", url.Values{"action": {"create"}, "name": {"Work"}}, 303)
	berlin, _ := time.LoadLocation("Europe/Berlin")
	mon := nextMonday(berlin)
	at := func(h, m int) string {
		return mon.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute).Format("20060102T150405")
	}

	// The settings page of the calendar has the booking section.
	set := "/index.php/apps/calendar/settings"
	mustContain(t, c.get(set+"?col=personal", 200), "Booking pages", "No booking pages yet", "Sharing", "Export .ics")
	mustContain(t, c.get(set+"?col=personal&booking=new", 200), "New booking page", `name="hours1" value="09:00-17:00"`, `name="hours0" value=""`)

	form := url.Values{"action": {"booking-save"}, "col": {"personal"}, "booking": {"0"}, "title": {"Intro call"}, "durations": {"30, 60"},
		"hours1": {"9-12"}, "tz": {"Europe/Berlin"}, "notice": {"0"}, "horizon": {"30"}, "slug": {"alice-intro"},
		"cals": {"personal", "work"}, "busy": {"personal"}, "notify": {"1"}, "enabled": {"1"}}
	bad := url.Values{}
	for k, v := range form {
		bad[k] = v
	}
	bad.Set("hours1", "12-9")
	mustContain(t, c.post(set, bad, 400), "Monday", "is not a time range", `value="Intro call"`)
	bad.Set("hours1", "9-12")
	bad.Set("slug", "cancel")
	mustContain(t, c.post(set, bad, 400), "link name")
	mustMsg(t, c.post(set, form, 303), "Booking page saved")
	page := c.get(set+"?col=personal", 200)
	mustContain(t, page, "Intro call", "30 min, 1 hour", "/index.php/book/alice-intro")
	mustContain(t, c.get("/index.php/apps/calendar/", 200), "1 booking page")

	p := e.s.bookingPage(`slug=?`, "alice-intro")
	if p == nil || p.Hours[time.Monday] != "09:00-12:00" || p.Hours[time.Tuesday] != "" || len(p.FreeCals) != 1 || p.FreeCals[0] != "work" {
		t.Fatalf("stored page: %+v", p)
	}
	alice, _ := e.s.UserByName("alice")
	slots := func() string { return clockTimes(e.s.bookingSlots(alice, p, 30, mon, mon.AddDate(0, 0, 1)), berlin) }
	if got := slots(); got != "09:00 09:30 10:00 10:30 11:00 11:30" {
		t.Fatalf("free slots: %s", got)
	}

	// A busy event blocks; free (TRANSPARENT), cancelled events and events
	// of calendars not checked for conflicts don't.
	tz := "DTSTART;TZID=Europe/Berlin:"
	e.put("busy.ics", ics(event("UID:busy", tz+at(10, 0), "DTEND;TZID=Europe/Berlin:"+at(10, 45), "SUMMARY:Busy")))
	e.put("free.ics", ics(event("UID:free", tz+at(9, 0), "DTEND;TZID=Europe/Berlin:"+at(9, 30), "TRANSP:TRANSPARENT", "SUMMARY:Free")))
	e.put("cxl.ics", ics(event("UID:cxl", tz+at(11, 0), "DTEND;TZID=Europe/Berlin:"+at(11, 30), "STATUS:CANCELLED", "SUMMARY:Off")))
	e.expect("PUT", "/remote.php/dav/calendars/alice/work/w.ics", ics(event("UID:w", tz+at(11, 30), "DTEND;TZID=Europe/Berlin:"+at(12, 0), "SUMMARY:W")), nil, 201)
	if got := slots(); got != "09:00 09:30 11:00 11:30" {
		t.Fatalf("with events: %s", got)
	}
	p.BufAfter = 15
	if got := slots(); got != "09:00 11:00 11:30" {
		t.Fatalf("buffer after: %s", got)
	}
	p.BufBefore, p.Step = 15, 15
	if got := slots(); got != "09:00 09:15 11:00 11:15 11:30" {
		t.Fatalf("buffer before, every 15 min: %s", got)
	}
	if got := clockTimes(e.s.bookingSlots(alice, p, 60, mon, mon.AddDate(0, 0, 1)), berlin); got != "11:00" {
		t.Fatalf("1 hour: %s", got)
	}
	p.Horizon = 1
	if got := slots(); got != "" {
		t.Fatalf("beyond the horizon: %s", got)
	}
}

func TestBookingFlow(t *testing.T) {
	e := newItipEnv(t)
	c := newWebClient(t, e.testEnv)
	c.post("/index.php/apps/calendar/", url.Values{"action": {"timezone"}, "tz": {"Europe/Berlin"}}, 303)
	set := "/index.php/apps/calendar/settings"
	mustMsg(t, c.post(set, url.Values{"action": {"booking-save"}, "col": {"personal"}, "title": {"Intro call"}, "durations": {"30"},
		"hours1": {"09:00-10:00"}, "tz": {"Europe/Berlin"}, "notice": {"0"}, "max_per_day": {"1"}, "enabled": {"1"}}, 303), "saved")
	p := e.s.bookingPage(`title=?`, "Intro call")
	if p == nil || p.Slug != "alice-intro-call" {
		t.Fatalf("default link name: %+v", p)
	}
	berlin, _ := time.LoadLocation("Europe/Berlin")
	mon := nextMonday(berlin)
	nine := mon.Add(9 * time.Hour)
	anon := e.as("", "")
	book := "/index.php/book/alice-intro-call"

	// The public page lists the week with the free times, in the visitor's zone.
	pg := anon.expect("GET", book+"?tz=Europe/Berlin&date="+mon.Format("2006-01-02"), "", nil, 200)
	mustContain(t, pg, "Intro call", "Alice A.", ">09:00<", ">09:30<", mon.Format("Mon, 2 Jan"))
	mustNotContain(t, pg, "Log out")
	pg = anon.expect("GET", book+"?tz=Europe/London&date="+mon.Format("2006-01-02"), "", nil, 200)
	mustContain(t, pg, ">08:00<", ">08:30<")
	mustContain(t, anon.expect("GET", book, "", nil, 200), ">09:00<", "Intl.DateTimeFormat") // first week with free times, zone detected
	start := strconv.FormatInt(nine.Unix(), 10)
	mustContain(t, anon.expect("GET", book+"?tz=Europe/Berlin&d=30&start="+start, "", nil, 200), `name="email"`, nine.Format("Monday, 2 January 2006, 15:04"))

	post := func(f url.Values, status int) (string, string) {
		resp, body := anon.do("POST", book, f.Encode(), map[string]string{"Content-Type": formHdr})
		if resp.StatusCode != status {
			t.Fatalf("POST booking: %d, want %d\n%s", resp.StatusCode, status, body)
		}
		return resp.Header.Get("Location"), body
	}
	f := url.Values{"start": {start}, "d": {"30"}, "tz": {"Europe/Berlin"}, "name": {"Bob, the Builder"}, "email": {"Bob@Example.org"}, "notes": {"About the roof"}}
	f.Set("website", "spam")
	post(f, 400)
	f.Del("website")
	f.Set("email", "nope")
	_, body := post(f, 400)
	mustContain(t, body, "valid email", `value="Bob, the Builder"`)
	f.Set("email", "Bob@Example.org")
	loc, _ := post(f, 303)
	if !strings.Contains(loc, "/index.php/book/cancel/") {
		t.Fatalf("redirect: %s", loc)
	}

	// The event is in the calendar with Bob as guest; he is invited.
	objs, _ := e.s.db.Query(`SELECT data FROM objects o JOIN collections c ON c.id=o.collection_id WHERE c.uri='personal'`)
	var data string
	for objs.Next() {
		objs.Scan(&data)
	}
	objs.Close()
	mustContain(t, data, "SUMMARY:Intro call with Bob\\, the Builder", "DTSTART;TZID=Europe/Berlin:"+nine.Format("20060102T150405"),
		"mailto:bob@example.org", "ORGANIZER", "About the roof", "To cancel: http", "CN=Bob the Builder")
	msgs := e.take()
	if len(msgs) != 1 || msgs[0].Method != "REQUEST" || len(msgs[0].To) != 1 || msgs[0].To[0] != "bob@example.org" {
		t.Fatalf("invitation: %+v", msgs)
	}
	conf := anon.expect("GET", loc, "", nil, 200)
	mustContain(t, conf, "You're booked", "An invitation is on its way to bob@example.org", "Cancel appointment")

	// The slot is gone and the day is full (one booking per day); booking it
	// again is refused.
	pg = anon.expect("GET", book+"?tz=Europe/Berlin&date="+mon.Format("2006-01-02"), "", nil, 200)
	mustNotContain(t, pg, ">09:00<", ">09:30<")
	f.Set("start", strconv.FormatInt(nine.Add(30*time.Minute).Unix(), 10))
	loc2, _ := post(f, 303)
	if u, _ := url.Parse(loc2); !strings.Contains(u.Query().Get("msg"), "just taken") {
		t.Fatalf("second booking: %s", loc2)
	}

	// The owner sees the booking on the settings page.
	mustContain(t, c.get(set+"?col=personal", 200), "Bob, the Builder", "bob@example.org")

	// The visitor cancels: the event is removed and Bob gets the cancellation.
	resp, _ := anon.do("POST", loc, "cancel=1", map[string]string{"Content-Type": formHdr})
	if resp.StatusCode != 303 {
		t.Fatalf("cancel: %d", resp.StatusCode)
	}
	mustContain(t, anon.expect("GET", loc, "", nil, 200), "Cancelled", "Book another time")
	var n int
	e.s.db.QueryRow(`SELECT COUNT(*) FROM objects o JOIN collections c ON c.id=o.collection_id WHERE c.uri='personal'`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d events left", n)
	}
	if msgs := e.take(); len(msgs) != 1 || msgs[0].Method != "CANCEL" {
		t.Fatalf("cancellation: %+v", msgs)
	}
	mustContain(t, anon.expect("GET", book+"?tz=Europe/Berlin&date="+mon.Format("2006-01-02"), "", nil, 200), ">09:00<")
	anon.expect("GET", "/index.php/book/cancel/"+strings.Repeat("ab", 24), "", nil, 404)

	// Closed and deleted pages are not found.
	edit := c.get(set+"?col=personal&booking="+strconv.FormatInt(p.ID, 10), 200)
	mustContain(t, edit, `value="alice-intro-call"`, `name="max_per_day" value="1"`)
	c.post(set, url.Values{"action": {"booking-save"}, "col": {"personal"}, "booking": {strconv.FormatInt(p.ID, 10)}, "title": {"Intro call"},
		"durations": {"30"}, "hours1": {"09:00-10:00"}, "tz": {"Europe/Berlin"}, "slug": {"alice-intro-call"}}, 303)
	anon.expect("GET", book, "", nil, 404)
	mustMsg(t, c.post(set, url.Values{"action": {"booking-delete"}, "col": {"personal"}, "booking": {strconv.FormatInt(p.ID, 10)}}, 303), "deleted")
	if e.s.bookingPage(`id=?`, p.ID) != nil {
		t.Fatal("page not deleted")
	}
}

func TestBookingWithoutMail(t *testing.T) {
	e := newEnv(t)
	c := newWebClient(t, e)
	set := "/index.php/apps/calendar/settings"
	mustMsg(t, c.post(set, url.Values{"action": {"booking-save"}, "col": {"personal"}, "title": {"Call"}, "durations": {"45"},
		"hours1": {"13:00-15:00"}, "tz": {"UTC"}, "notice": {"0"}, "slug": {"call"}, "enabled": {"1"}}, 303), "saved")
	mon := nextMonday(time.UTC)
	anon := e.as("", "")
	pg := anon.expect("GET", "/index.php/book/call?tz=UTC&date="+mon.Format("2006-01-02"), "", nil, 200)
	mustContain(t, pg, ">13:00<", ">13:45<")
	mustNotContain(t, pg, ">14:30<")
	resp, body := anon.do("POST", "/index.php/book/call", url.Values{"start": {strconv.FormatInt(mon.Add(13*time.Hour).Unix(), 10)}, "d": {"45"},
		"tz": {"UTC"}, "name": {"Carol"}, "email": {"carol@example.net"}}.Encode(), map[string]string{"Content-Type": formHdr})
	if resp.StatusCode != 303 {
		t.Fatalf("booking: %d %s", resp.StatusCode, body)
	}
	// Alice has an account email, so Carol is still a guest of the event,
	// but nobody is invited by email without Mail.
	conf := anon.expect("GET", resp.Header.Get("Location"), "", nil, 200)
	mustContain(t, conf, "You're booked")
	mustNotContain(t, conf, "invitation is on its way")
	ics := anon.expect("GET", resp.Header.Get("Location")+"&ics=1", "", nil, 200)
	mustContain(t, ics, "BEGIN:VEVENT", "DTSTART:"+mon.Add(13*time.Hour).Format("20060102T150405Z"), "carol@example.net")

	// A shared calendar has no booking section; deleting the calendar removes its pages.
	mustContain(t, c.get(set+"?col=personal", 200), "Call", "and its booking pages")
	c.post(set, url.Values{"action": {"delete"}, "col": {"personal"}}, 303)
	anon.expect("GET", "/index.php/book/call", "", nil, 404)
	var n int
	e.s.db.QueryRow(`SELECT COUNT(*) FROM booking_bookings`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d bookings left", n)
	}
}
