package server

import (
	"strings"
	"testing"
	"time"
)

func icsAt(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

func calendarWith(body string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\n" + strings.ReplaceAll(strings.TrimSpace(body), "\n", "\r\n") + "\r\nEND:VCALENDAR\r\n"
}

func notifSubjects(t *testing.T, e *testEnv, user string) []string {
	t.Helper()
	u, _ := e.s.UserByName(user)
	list, err := e.s.listNotifications(u.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range list {
		out = append(out, n.Subject+" | "+n.Message)
	}
	return out
}

func TestReminders(t *testing.T) {
	e := newEnv(t)
	cal := "/remote.php/dav/calendars/alice/personal/"
	now := time.Now().Truncate(time.Minute)
	start := now.Add(10 * time.Minute)
	put := func(name, body string) {
		t.Helper()
		e.expect("PUT", cal+name, calendarWith(body), map[string]string{"Content-Type": "text/calendar"}, 201)
	}
	put("meeting.ics", `
BEGIN:VEVENT
UID:meeting
DTSTAMP:20240101T000000Z
DTSTART:`+icsAt(start)+`
DTEND:`+icsAt(start.Add(time.Hour))+`
SUMMARY:Team meeting
LOCATION:Room 4
BEGIN:VALARM
ACTION:DISPLAY
TRIGGER:-PT15M
END:VALARM
END:VEVENT`)
	// Daily, alarm at the start; today's occurrence is 2 hours ago.
	put("standup.ics", `
BEGIN:VEVENT
UID:standup
DTSTAMP:20240101T000000Z
DTSTART:`+icsAt(now.Add(-2*time.Hour))+`
DURATION:PT15M
RRULE:FREQ=DAILY;COUNT=5
SUMMARY:Standup
BEGIN:VALARM
ACTION:DISPLAY
TRIGGER;RELATED=START:PT0S
END:VALARM
END:VEVENT`)
	// Alarm at a fixed time, already dismissed on a phone.
	put("dismissed.ics", `
BEGIN:VEVENT
UID:dismissed
DTSTAMP:20240101T000000Z
DTSTART:`+icsAt(now.Add(time.Hour))+`
SUMMARY:Dentist
BEGIN:VALARM
ACTION:DISPLAY
TRIGGER;VALUE=DATE-TIME:`+icsAt(now.Add(-time.Minute))+`
ACKNOWLEDGED:`+icsAt(now)+`
END:VALARM
END:VEVENT`)
	// A task: alarm 5 minutes before it is due; a completed one stays quiet.
	put("task.ics", `
BEGIN:VTODO
UID:task
DTSTAMP:20240101T000000Z
DUE:`+icsAt(now.Add(3*time.Minute))+`
SUMMARY:Send the report
BEGIN:VALARM
ACTION:DISPLAY
TRIGGER;RELATED=END:-PT5M
END:VALARM
END:VTODO`)
	put("done.ics", `
BEGIN:VTODO
UID:done
DTSTAMP:20240101T000000Z
DUE:`+icsAt(now.Add(3*time.Minute))+`
STATUS:COMPLETED
SUMMARY:Old task
BEGIN:VALARM
ACTION:DISPLAY
TRIGGER;RELATED=END:-PT5M
END:VALARM
END:VTODO`)

	e.s.reminders.last = now.Add(-10 * time.Minute)
	e.s.checkReminders(now)
	got := notifSubjects(t, e, "alice")
	joined := strings.Join(got, "\n")
	if len(got) != 2 || !strings.Contains(joined, "Team meeting | ") || !strings.Contains(joined, "· Room 4") || !strings.Contains(joined, "Send the report | Due ") {
		t.Fatalf("first run: %q", got)
	}
	// Nothing twice, even when the window is looked at again.
	e.s.reminders.last = now.Add(-10 * time.Minute)
	e.s.checkReminders(now)
	if n := len(notifSubjects(t, e, "alice")); n != 2 {
		t.Fatalf("after a second run: %d notifications", n)
	}
	// Tomorrow's standup fires tomorrow.
	tomorrow := now.Add(22*time.Hour + time.Minute)
	e.s.reminders.last = tomorrow.Add(-30 * time.Minute)
	e.s.checkReminders(tomorrow)
	if got := notifSubjects(t, e, "alice"); len(got) != 3 || !strings.HasPrefix(got[0], "Standup | ") {
		t.Fatalf("recurring reminder: %q", got)
	}

	// Turned off: no reminders.
	alice, _ := e.s.UserByName("alice")
	e.s.setUserSetting(alice.ID, "notify.reminders", "0")
	put("late.ics", `
BEGIN:VEVENT
UID:late
DTSTAMP:20240101T000000Z
DTSTART:`+icsAt(tomorrow.Add(5*time.Minute))+`
SUMMARY:Late
BEGIN:VALARM
ACTION:DISPLAY
TRIGGER:-PT10M
END:VALARM
END:VEVENT`)
	e.s.checkReminders(tomorrow.Add(time.Minute))
	if n := len(notifSubjects(t, e, "alice")); n != 3 {
		t.Fatalf("reminders off: %d notifications", n)
	}
}

func TestReminderWhen(t *testing.T) {
	loc := time.UTC
	now := time.Date(2024, 6, 3, 9, 0, 0, 0, loc)
	cases := []struct {
		d    dueAlarm
		want string
	}{
		{dueAlarm{start: now.Add(time.Hour), end: now.Add(2 * time.Hour)}, "Today 10:00–11:00"},
		{dueAlarm{start: now.AddDate(0, 0, 1), end: now.AddDate(0, 0, 2), allDay: true}, "Tomorrow (all day)"},
		{dueAlarm{start: now.AddDate(0, 0, 5), end: now.AddDate(0, 0, 5)}, "Sat 8 Jun 09:00"},
		{dueAlarm{start: now, end: now.Add(8 * time.Hour), todo: true}, "Due today 17:00"},
	}
	for _, c := range cases {
		if got := reminderWhen(c.d, loc, now); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

func TestNotificationCenter(t *testing.T) {
	alice, bob := setupSharing(t)
	e := alice
	// A file share notifies the recipient.
	alice.expect("POST", sharesAPI+"?format=json", "path=/Holiday&shareType=0&shareWith=bob", map[string]string{"Content-Type": formHdr}, 200)
	// So do calendar and album shares.
	a, _ := e.s.UserByName("alice")
	c, _ := e.s.getCollection(a, kindCal, "personal")
	if _, err := e.s.shareCollection(a, c, "bob", false); err != nil {
		t.Fatal(err)
	}
	got := notifSubjects(t, e, "bob")
	if len(got) != 2 || !strings.HasPrefix(got[0], "Alice A. shared the calendar “Personal” with you") || !strings.HasPrefix(got[1], "Alice A. shared the folder “Holiday” with you") {
		t.Fatalf("bob's notifications: %q", got)
	}

	// The bell shows the unread count; opening the list marks them read.
	ck, _ := e.webLogin(t, "bob", "bobpw")
	anon := e.as("", "")
	page := anon.expect("GET", "/index.php/apps/files/", "", ck, 200)
	mustContain(t, page, `/index.php/apps/notifications/`, `<span class="cnt" aria-hidden="true">2</span>`)
	page = anon.expect("GET", "/index.php/apps/notifications/", "", ck, 200)
	mustContain(t, page, "shared the folder “Holiday” with you", `href="/index.php/apps/files/?dir=%2FHoliday"`, "nt-item new")
	mustNotContain(t, page, `class="cnt"`)
	page = anon.expect("GET", "/index.php/apps/files/", "", ck, 200)
	mustNotContain(t, page, `class="cnt"`)

	// The Nextcloud apps read them through OCS.
	b := bob.expect("GET", "/ocs/v2.php/cloud/capabilities?format=json", "", nil, 200)
	mustContain(t, b, `"notifications":{"admin-notifications":[],"ocs-endpoints":["list","get","delete","delete-all"]`)
	b = bob.expect("GET", "/ocs/v2.php/apps/notifications/api/v2/notifications?format=json", "", nil, 200)
	var list []map[string]any
	decodeOCS(t, b, &list)
	if len(list) != 2 || list[0]["app"] != "calendar" || !strings.HasSuffix(list[1]["link"].(string), "/index.php/apps/files/?dir=%2FHoliday") || list[1]["user"] != "bob" {
		t.Fatalf("ocs list: %s", b)
	}
	id := int64(list[0]["notification_id"].(float64))
	idPath := "/ocs/v2.php/apps/notifications/api/v2/notifications/" + jsonNumber(id) + "?format=json"
	bob.expect("GET", idPath, "", nil, 200)
	alice.expect("GET", idPath, "", nil, 404) // not hers
	alice.expect("DELETE", idPath, "", nil, 200)
	bob.expect("DELETE", idPath, "", nil, 200)
	bob.expect("GET", idPath, "", nil, 404)
	bob.expect("DELETE", "/ocs/v2.php/apps/notifications/api/v2/notifications?format=json", "", nil, 200)
	if got := notifSubjects(t, e, "bob"); len(got) != 0 {
		t.Fatalf("after delete all: %q", got)
	}

	// Replacing: the same object notifies once.
	for i := 0; i < 3; i++ {
		e.s.notify(a, Notification{App: "calendar", Subject: "Reminder", ObjectType: "reminder", ObjectID: "7-0"})
	}
	if got := notifSubjects(t, e, "alice"); len(got) != 1 {
		t.Fatalf("replaced notifications: %q", got)
	}
	// Published for push.
	var pushed []string
	e.s.events.Subscribe(EventNotification, func(ev Event) {
		n := ev.Data.(*Notification)
		pushed = append(pushed, n.Subject)
	})
	e.s.notify(a, Notification{App: "x", Subject: "Hello"})
	if len(pushed) != 1 || pushed[0] != "Hello" {
		t.Fatalf("event: %q", pushed)
	}
	// Settings form.
	ack, acsrf := e.webLogin(t, "alice", "secret")
	resp, _ := anon.do("POST", "/index.php/apps/notifications/", "csrf="+acsrf+"&action=settings&email=1", map[string]string{"Content-Type": formHdr, "Cookie": ack["Cookie"]})
	if resp.StatusCode != 303 || e.s.userSetting(a.ID, "notify.reminders", "") != "0" || e.s.userSetting(a.ID, "notify.reminder_email", "") != "1" {
		t.Fatalf("settings: %d %q %q", resp.StatusCode, e.s.userSetting(a.ID, "notify.reminders", ""), e.s.userSetting(a.ID, "notify.reminder_email", ""))
	}
}
