package mail

import (
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"talanor/internal/server"
)

func (e *env) dav(user, method, path, body string) (int, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.url+"/remote.php/dav/calendars/"+user+"/personal/"+path, strings.NewReader(body))
	req.SetBasicAuth(user, "secret-"+user)
	if method == "PUT" {
		req.Header.Set("Content-Type", "text/calendar")
	}
	if method == "REPORT" {
		req.Header.Set("Depth", "1")
		req.Header.Set("Content-Type", "application/xml")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// calendar returns all calendar data of a user.
func (e *env) calendar(user string) string {
	_, b := e.dav(user, "REPORT", "", `<c:calendar-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><d:getetag/><c:calendar-data/></d:prop><c:filter><c:comp-filter name="VCALENDAR"/></c:filter></c:calendar-query>`)
	return unfold(strings.ReplaceAll(b, "&#xD;", ""))
}

func unfold(s string) string {
	return strings.NewReplacer("\r\n ", "", "\n ", "").Replace(s)
}

// objectName finds the object holding uid in the REPORT output.
func objectName(report, uid string) string {
	i := strings.Index(report, "UID:"+uid)
	if i < 0 {
		return ""
	}
	j := strings.LastIndex(report[:i], "<d:href>")
	k := strings.Index(report[j:], "</d:href>")
	href := report[j+len("<d:href>") : j+k]
	return href[strings.LastIndex(href, "/")+1:]
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestIncomingInvitation(t *testing.T) {
	e := newEnv(t)
	inviteICS := "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:ext\nMETHOD:REQUEST\nBEGIN:VEVENT\nUID:ext-42\nDTSTAMP:20261101T100000Z\nSEQUENCE:0\n" +
		"DTSTART:20261210T130000Z\nDTEND:20261210T140000Z\nSUMMARY:Quarterly review\nLOCATION:Room 4\n" +
		"ORGANIZER;CN=Olga:mailto:olga@ext.test\nATTENDEE;CN=Olga;PARTSTAT=ACCEPTED:mailto:olga@ext.test\n" +
		"ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:alice@example.test\nEND:VEVENT\nEND:VCALENDAR\n"
	mail := "From: Olga <olga@ext.test>\nTo: alice@example.test\nSubject: Invitation: Quarterly review\nMIME-Version: 1.0\n" +
		"Content-Type: multipart/alternative; boundary=b\n\n--b\nContent-Type: text/plain\n\nPlease come.\n" +
		"--b\nContent-Type: text/calendar; charset=utf-8; method=REQUEST\n\n" + inviteICS + "--b--\n"
	// Something already in the calendar at that time.
	e.dav("alice", "PUT", "busy.ics", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:t\r\nBEGIN:VEVENT\r\nUID:busy\r\nDTSTAMP:20261101T100000Z\r\n"+
		"DTSTART:20261210T133000Z\r\nDTEND:20261210T143000Z\r\nSUMMARY:Dentist\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
	if err := e.smtpSend("203.0.113.20", "olga@ext.test", []string{"alice@example.test"}, mail); err != nil {
		t.Fatal(err)
	}
	// In the calendar right away, unanswered, without METHOD.
	cal := e.calendar("alice")
	if !strings.Contains(cal, "UID:ext-42") || strings.Contains(cal, "METHOD:REQUEST") || !strings.Contains(cal, "PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:alice") {
		t.Fatalf("calendar:\n%s", cal)
	}
	a := e.login("alice")
	msg := a.find(boxInbox, "Invitation: Quarterly review")
	if msg == nil || msg.Invite != "REQUEST" {
		t.Fatalf("inbox: %+v", msg)
	}
	var inv server.Invite
	if st := a.get("invite?id="+strconv.FormatInt(msg.ID, 10), &inv); st != 200 {
		t.Fatalf("invite: %d", st)
	}
	if inv.State != "current" || !inv.Trusted || inv.MyStatus != "NEEDS-ACTION" || inv.Organizer.Name != "Olga" ||
		inv.EventURL == "" || len(inv.Conflicts) != 1 || inv.Conflicts[0] != "Dentist" || inv.Location != "Room 4" {
		t.Fatalf("invite: %+v", inv)
	}
	// The calendar page shows it among the invitations.
	resp, err := a.c.Get(e.url + "/index.php/apps/calendar/?date=2026-12-01")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(page), "Invitations") || !strings.Contains(string(page), `class="ev inv"`) {
		t.Fatalf("calendar page does not show the invitation")
	}
	// Accept from the mail: REPLY to Olga through the smarthost.
	if st := a.post("rsvp", map[string]any{"id": msg.ID, "status": "ACCEPTED"}, &inv); st != 200 || inv.MyStatus != "ACCEPTED" {
		t.Fatalf("rsvp: %d %+v", st, inv)
	}
	got := e.sh.wait(t, 1)
	r := got[0]
	if strings.Join(r.rcpts, ",") != "olga@ext.test" || !strings.Contains(r.data, "Subject: Accepted: Quarterly review") ||
		!strings.Contains(r.data, "method=REPLY") || !strings.Contains(r.data, "PARTSTAT=3DACCEPTED") {
		t.Fatalf("reply:\n%s", r.data)
	}
	if !strings.Contains(e.calendar("alice"), "PARTSTAT=ACCEPTED:mailto:alice") {
		t.Fatal("answer not stored in the calendar")
	}
	// A forged cancellation (not from Olga) changes nothing; Olga's does.
	cancel := strings.Replace(strings.Replace(inviteICS, "METHOD:REQUEST", "METHOD:CANCEL", 1), "SEQUENCE:0", "SEQUENCE:1\nSTATUS:CANCELLED", 1)
	cmail := func(from string) string {
		return "From: " + from + "\nTo: alice@example.test\nSubject: Cancelled\nMIME-Version: 1.0\nContent-Type: text/calendar; method=CANCEL\n\n" + cancel
	}
	e.smtpSend("203.0.113.20", "mallory@ext.test", []string{"alice@example.test"}, cmail("mallory@ext.test"))
	if strings.Contains(e.calendar("alice"), "STATUS:CANCELLED") {
		t.Fatal("forged cancellation applied")
	}
	e.smtpSend("203.0.113.20", "olga@ext.test", []string{"alice@example.test"}, cmail("olga@ext.test"))
	if !strings.Contains(e.calendar("alice"), "STATUS:CANCELLED") {
		t.Fatal("cancellation not applied")
	}
}

func TestInviteGuests(t *testing.T) {
	e := newEnv(t)
	a, b := e.login("alice"), e.login("bob")
	// Alice creates an event with a local and a remote guest in the web calendar.
	form := url.Values{"csrf": {a.csrf}, "action": {"save"}, "title": {"Launch party"}, "sdate": {"2026-12-12"}, "stime": {"18:00"},
		"edate": {"2026-12-12"}, "etime": {"21:00"}, "repeat": {"none"}, "target": {"personal"}, "location": {"Office"},
		"guests": {"Bob <bob@example.test>, x@remote.test"}}
	resp, err := a.c.PostForm(e.url+"/index.php/apps/calendar/event", form)
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("save: %v %d %s", err, resp.StatusCode, body)
	}
	resp.Body.Close()
	// The remote guest gets the invitation through the smarthost.
	got := e.sh.wait(t, 1)
	if strings.Join(got[0].rcpts, ",") != "x@remote.test" || got[0].from != "alice@example.test" ||
		!strings.Contains(got[0].data, "Subject: Invitation: Launch party") || !strings.Contains(got[0].data, "method=REQUEST") {
		t.Fatalf("remote invitation: %+v", got[0])
	}
	// Bob has the mail and the event in his calendar.
	bm := b.find(boxInbox, "Invitation: Launch party @ Sat, 12 Dec 2026 18:00 UTC")
	if bm == nil || bm.Invite != "REQUEST" {
		t.Fatalf("bob's inbox: %+v", b.list(boxInbox))
	}
	bcal := e.calendar("bob")
	if !strings.Contains(bcal, "SUMMARY:Launch party") || !strings.Contains(bcal, "ORGANIZER;CN=Alice:mailto:alice@example.test") {
		t.Fatalf("bob's calendar:\n%s", bcal)
	}
	// Alice's copy lists the guests, unanswered.
	acal := e.calendar("alice")
	if !strings.Contains(acal, "mailto:bob@example.test") || strings.Count(acal, "PARTSTAT=NEEDS-ACTION") != 2 {
		t.Fatalf("alice's calendar:\n%s", acal)
	}
	// Bob accepts on his phone (CalDAV PUT): Alice sees it.
	uid := acal[strings.Index(acal, "UID:")+4:]
	uid = uid[:strings.IndexAny(uid, "\r\n")]
	name := objectName(bcal, uid)
	_, obj := e.dav("bob", "GET", name, "")
	obj = unfold(obj)
	obj = strings.Replace(obj, "CN=Bob;ROLE=REQ-PARTICIPANT;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:bob@example.test", "CN=Bob;PARTSTAT=ACCEPTED:mailto:bob@example.test", 1)
	if st, body := e.dav("bob", "PUT", name, obj); st/100 != 2 {
		t.Fatalf("bob's PUT: %d %s", st, body)
	}
	waitFor(t, "bob's answer", func() bool { return strings.Contains(e.calendar("alice"), "PARTSTAT=ACCEPTED:mailto:bob@example.test") })
	if a.find(boxInbox, "Accepted: Launch party @ Sat, 12 Dec 2026 18:00 UTC") == nil {
		t.Errorf("alice has no answer mail: %+v", a.list(boxInbox))
	}
	// The event page shows the guests and their answers.
	aname := objectName(e.calendar("alice"), uid)
	resp, _ = a.c.Get(e.url + "/index.php/apps/calendar/event?col=personal&uri=" + url.QueryEscape(aname))
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(page), "g-ACCEPTED") || !strings.Contains(string(page), "x@remote.test") {
		t.Fatalf("event page:\n%s", page)
	}
	// Bob's event page offers the answer buttons, not the editor.
	resp, _ = b.c.Get(e.url + "/index.php/apps/calendar/event?col=personal&uri=" + url.QueryEscape(name))
	page, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(page), "Invitation from") || !strings.Contains(string(page), `value="rsvp"`) {
		t.Fatalf("bob's event page:\n%s", page)
	}
	// Alice deletes the event: everybody is told.
	form = url.Values{"csrf": {a.csrf}, "action": {"delete"}, "col": {"personal"}, "uri": {aname}}
	resp, _ = a.c.PostForm(e.url+"/index.php/apps/calendar/event", form)
	resp.Body.Close()
	got = e.sh.wait(t, 2)
	if !strings.Contains(got[1].data, "Subject: Cancelled: Launch party") || !strings.Contains(got[1].data, "method=CANCEL") {
		t.Fatalf("remote cancel:\n%s", got[1].data)
	}
	if !strings.Contains(e.calendar("bob"), "STATUS:CANCELLED") {
		t.Fatal("bob's event not cancelled")
	}
}
