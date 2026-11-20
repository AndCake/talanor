package server

import (
	"strings"
	"sync"
	"testing"
)

// itipEnv is a server with scheduling on (alice@example.com is Alice's
// address) that records the scheduling messages.
type itipEnv struct {
	*testEnv
	mu   sync.Mutex
	msgs []*ITIP
}

func newItipEnv(t *testing.T) *itipEnv {
	e := &itipEnv{testEnv: newEnv(t)}
	e.s.addrSources = append(e.s.addrSources, func(u *User) []string { return []string{u.Username + "@example.com"} })
	e.s.events.Subscribe(EventCalendarITIP, func(ev Event) {
		e.mu.Lock()
		e.msgs = append(e.msgs, ev.Data.(*ITIP))
		e.mu.Unlock()
	})
	return e
}

func (e *itipEnv) take() []*ITIP {
	e.mu.Lock()
	defer e.mu.Unlock()
	m := e.msgs
	e.msgs = nil
	return m
}

const calPath = "/remote.php/dav/calendars/alice/personal/"

func ics(lines ...string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:test\r\n" + strings.Join(lines, "\r\n") + "\r\nEND:VCALENDAR\r\n"
}

func event(lines ...string) string {
	return "BEGIN:VEVENT\r\n" + strings.Join(lines, "\r\n") + "\r\nEND:VEVENT"
}

func (e *itipEnv) put(name, data string) {
	e.t.Helper()
	resp, b := e.do("PUT", calPath+name, data, map[string]string{"Content-Type": "text/calendar"})
	if resp.StatusCode/100 != 2 {
		e.t.Fatalf("PUT %s: %d %s", name, resp.StatusCode, b)
	}
}

func (e *itipEnv) get(name string) string {
	e.t.Helper()
	return e.expect("GET", calPath+name, "", nil, 200)
}

func TestScheduleOrganizer(t *testing.T) {
	e := newItipEnv(t)
	base := []string{"UID:meet-1", "DTSTAMP:20261101T100000Z", "DTSTART:20261201T100000Z", "DTEND:20261201T110000Z", "SUMMARY:Planning",
		"ORGANIZER;CN=Alice:mailto:alice@example.com", "ATTENDEE;PARTSTAT=ACCEPTED:mailto:alice@example.com"}
	// Create with one guest: REQUEST to the guest only.
	e.put("m.ics", ics(event(append(base, "ATTENDEE;CN=Bob:mailto:bob@x.test")...)))
	msgs := e.take()
	if len(msgs) != 1 || msgs[0].Method != "REQUEST" || strings.Join(msgs[0].To, ",") != "bob@x.test" || msgs[0].From != "alice@example.com" {
		t.Fatalf("create: %+v", msgs)
	}
	mustContain(t, msgs[0].ICS, "METHOD:REQUEST", "UID:meet-1")
	// The server added PARTSTAT/RSVP for the new guest.
	mustContain(t, e.get("m.ics"), "PARTSTAT=NEEDS-ACTION", "RSVP=TRUE")

	// Bob accepted (as the stored copy says); add Carol: only Carol is invited.
	e.put("m.ics", ics(event(append(base, "ATTENDEE;CN=Bob;PARTSTAT=ACCEPTED:mailto:bob@x.test", "ATTENDEE:mailto:carol@x.test")...)))
	msgs = e.take()
	if len(msgs) != 1 || strings.Join(msgs[0].To, ",") != "carol@x.test" || msgs[0].Updated {
		t.Fatalf("add guest: %+v", msgs)
	}

	// Moving the event: everyone gets an update, answers are reset, SEQUENCE goes up.
	moved := []string{"UID:meet-1", "DTSTAMP:20261101T100000Z", "DTSTART:20261202T100000Z", "DTEND:20261202T110000Z", "SUMMARY:Planning",
		"ORGANIZER;CN=Alice:mailto:alice@example.com", "ATTENDEE;PARTSTAT=ACCEPTED:mailto:alice@example.com"}
	e.put("m.ics", ics(event(append(moved, "ATTENDEE;CN=Bob;PARTSTAT=ACCEPTED:mailto:bob@x.test", "ATTENDEE:mailto:carol@x.test")...)))
	msgs = e.take()
	if len(msgs) != 1 || strings.Join(msgs[0].To, ",") != "bob@x.test,carol@x.test" || !msgs[0].Updated {
		t.Fatalf("move: %+v", msgs)
	}
	stored := e.get("m.ics")
	mustContain(t, stored, "SEQUENCE:1")
	mustNotContain(t, stored, "PARTSTAT=ACCEPTED:mailto:bob")

	// Removing Carol: CANCEL to Carol, nothing else.
	e.put("m.ics", ics(event(append(moved, "SEQUENCE:1", "ATTENDEE;CN=Bob;PARTSTAT=NEEDS-ACTION:mailto:bob@x.test")...)))
	msgs = e.take()
	if len(msgs) != 1 || msgs[0].Method != "CANCEL" || strings.Join(msgs[0].To, ",") != "carol@x.test" {
		t.Fatalf("remove guest: %+v", msgs)
	}
	// SCHEDULE-AGENT=CLIENT guests are left alone.
	e.put("m.ics", ics(event(append(moved, "SEQUENCE:1", "ATTENDEE;CN=Bob;PARTSTAT=NEEDS-ACTION:mailto:bob@x.test",
		"ATTENDEE;SCHEDULE-AGENT=CLIENT:mailto:dave@x.test")...)))
	if msgs = e.take(); len(msgs) != 0 {
		t.Fatalf("client scheduled guest: %+v", msgs)
	}
	// Deleting: CANCEL to the remaining guests.
	e.expect("DELETE", calPath+"m.ics", "", nil, 204)
	msgs = e.take()
	if len(msgs) != 1 || msgs[0].Method != "CANCEL" || strings.Join(msgs[0].To, ",") != "bob@x.test" {
		t.Fatalf("delete: %+v", msgs)
	}
	mustContain(t, msgs[0].ICS, "STATUS:CANCELLED", "METHOD:CANCEL")
}

func TestScheduleAttendeeAndProcess(t *testing.T) {
	e := newItipEnv(t)
	u, _ := e.s.UserByName("alice")
	cal := (&Host{s: e.s}).Calendar(u)
	inv := ics("METHOD:REQUEST", event("UID:ext-1", "DTSTAMP:20261101T100000Z", "SEQUENCE:0", "DTSTART:20261203T150000Z", "DTEND:20261203T160000Z",
		"SUMMARY:Review", "ORGANIZER;CN=Olga:mailto:olga@ext.test", "ATTENDEE;CN=Olga;PARTSTAT=ACCEPTED:mailto:olga@ext.test",
		"ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:alice@example.com"))

	// From someone else than the organizer: shown, not applied.
	got, err := cal.Process([]byte(inv), "mallory@evil.test")
	if err != nil || got.Trusted || got.State != "new" {
		t.Fatalf("untrusted: %+v %v", got, err)
	}
	// From the organizer: stored, unanswered, no message sent.
	got, err = cal.Process([]byte(inv), "Olga@Ext.test")
	if err != nil || !got.Trusted || got.State != "current" || got.MyStatus != "NEEDS-ACTION" || got.EventURL == "" {
		t.Fatalf("process: %+v %v", got, err)
	}
	if msgs := e.take(); len(msgs) != 0 {
		t.Fatalf("processing sent %+v", msgs)
	}
	body := e.expect("REPORT", calPath, `<c:calendar-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><c:calendar-data/></d:prop><c:filter><c:comp-filter name="VCALENDAR"/></c:filter></c:calendar-query>`,
		map[string]string{"Depth": "1", "Content-Type": "application/xml"}, 207)
	mustContain(t, body, "UID:ext-1")
	mustNotContain(t, body, "METHOD:")

	// Answering from mail: REPLY to the organizer with my answer only.
	got, err = cal.Respond([]byte(inv), "olga@ext.test", "accepted")
	if err != nil || got.MyStatus != "ACCEPTED" {
		t.Fatalf("respond: %+v %v", got, err)
	}
	msgs := e.take()
	if len(msgs) != 1 || msgs[0].Method != "REPLY" || msgs[0].To[0] != "olga@ext.test" || msgs[0].PartStat != "ACCEPTED" {
		t.Fatalf("reply: %+v", msgs)
	}
	mustContain(t, msgs[0].ICS, "METHOD:REPLY", "PARTSTAT=ACCEPTED", "mailto:alice@example.com")
	mustNotContain(t, msgs[0].ICS, "olga@ext.test;", "CN=Olga;PARTSTAT")

	// An update with a new time resets my answer; the same message again changes nothing.
	upd := strings.Replace(strings.Replace(inv, "SEQUENCE:0", "SEQUENCE:1", 1), "DTSTART:20261203T150000Z", "DTSTART:20261203T140000Z", 1)
	got, _ = cal.Process([]byte(upd), "olga@ext.test")
	if got.State != "current" || got.MyStatus != "NEEDS-ACTION" {
		t.Fatalf("update: %+v", got)
	}
	if got, _ = cal.Inspect([]byte(inv), "olga@ext.test"); got.State != "outdated" {
		t.Fatalf("old version: %+v", got)
	}

	// Answering on the phone (CalDAV PUT with my PARTSTAT changed) sends a REPLY.
	var name string
	e.s.db.QueryRow(`SELECT uri FROM objects WHERE uid='ext-1'`).Scan(&name)
	stored := e.get(name)
	e.put(name, strings.Replace(stored, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=TENTATIVE", 1))
	msgs = e.take()
	if len(msgs) != 1 || msgs[0].Method != "REPLY" || msgs[0].PartStat != "TENTATIVE" {
		t.Fatalf("phone reply: %+v", msgs)
	}

	// Cancellation by the organizer.
	cancel := strings.Replace(strings.Replace(upd, "METHOD:REQUEST", "METHOD:CANCEL", 1), "SEQUENCE:1", "SEQUENCE:2\r\nSTATUS:CANCELLED", 1)
	if got, _ = cal.Process([]byte(cancel), "mallory@evil.test"); got.State != "pending" {
		t.Fatalf("untrusted cancel applied: %+v", got)
	}
	if got, _ = cal.Process([]byte(cancel), "olga@ext.test"); got.State != "cancelled" {
		t.Fatalf("cancel: %+v", got)
	}
	mustContain(t, e.get(name), "STATUS:CANCELLED")
	// Deleting a cancelled event does not decline.
	e.expect("DELETE", calPath+name, "", nil, 204)
	if msgs = e.take(); len(msgs) != 0 {
		t.Fatalf("delete cancelled: %+v", msgs)
	}
}

func TestScheduleReplyAndOccurrences(t *testing.T) {
	e := newItipEnv(t)
	u, _ := e.s.UserByName("alice")
	cal := (&Host{s: e.s}).Calendar(u)
	e.put("w.ics", ics(event("UID:weekly-1", "DTSTAMP:20261101T100000Z", "DTSTART:20261201T090000Z", "DTEND:20261201T093000Z",
		"RRULE:FREQ=WEEKLY;COUNT=5", "SUMMARY:Standup", "ORGANIZER:mailto:alice@example.com", "ATTENDEE:mailto:bob@x.test")))
	e.take()
	// Bob's answer, from Bob: recorded. From someone else: ignored.
	rep := ics("METHOD:REPLY", event("UID:weekly-1", "DTSTAMP:20261102T100000Z", "DTSTART:20261201T090000Z", "SUMMARY:Standup",
		"ORGANIZER:mailto:alice@example.com", "ATTENDEE;CN=Bob;PARTSTAT=DECLINED:mailto:bob@x.test"))
	if got, _ := cal.Process([]byte(rep), "eve@x.test"); got.State != "pending" || got.Trusted {
		t.Fatalf("untrusted reply: %+v", got)
	}
	got, _ := cal.Process([]byte(rep), "bob@x.test")
	if got.State != "current" || got.Replier.Status != "DECLINED" {
		t.Fatalf("reply: %+v", got)
	}
	mustContain(t, e.get("w.ics"), "PARTSTAT=DECLINED")
	if msgs := e.take(); len(msgs) != 0 {
		t.Fatalf("reply processing sent %+v", msgs)
	}
	// Deleting one occurrence (EXDATE): CANCEL for that occurrence.
	stored := e.get("w.ics")
	e.put("w.ics", strings.Replace(stored, "RRULE:FREQ=WEEKLY;COUNT=5", "RRULE:FREQ=WEEKLY;COUNT=5\r\nEXDATE:20261208T090000Z", 1))
	msgs := e.take()
	if len(msgs) != 1 || msgs[0].Method != "CANCEL" || !msgs[0].Occurrence {
		t.Fatalf("occurrence: %+v", msgs)
	}
	mustContain(t, msgs[0].ICS, "RECURRENCE-ID:20261208T090000Z")
	mustNotContain(t, msgs[0].ICS, "RRULE")
}

func TestSchedulingOffWithoutMail(t *testing.T) {
	e := newEnv(t)
	var n int
	e.s.events.Subscribe(EventCalendarITIP, func(Event) { n++ })
	e.expect("PUT", calPath+"x.ics", ics(event("UID:x", "DTSTAMP:20261101T100000Z", "DTSTART:20261201T100000Z", "SUMMARY:x",
		"ORGANIZER:mailto:alice@example.com", "ATTENDEE:mailto:bob@x.test")), map[string]string{"Content-Type": "text/calendar"}, 201)
	if n != 0 {
		t.Fatal("scheduling without an address source")
	}
}
