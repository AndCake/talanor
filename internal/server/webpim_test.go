package server

import (
	"bytes"
	"encoding/base64"
	"html"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

type webClient struct {
	t      *testing.T
	anon   *testEnv
	cookie map[string]string
	csrf   string
}

func newWebClient(t *testing.T, e *testEnv) *webClient {
	cookie, csrf := e.webLogin(t, "alice", "secret")
	return &webClient{t: t, anon: e.as("", ""), cookie: cookie, csrf: csrf}
}

func (c *webClient) get(path string, status int) string {
	c.t.Helper()
	return c.anon.expect("GET", path, "", c.cookie, status)
}

// post sends a form and returns the redirect target (or the body when the
// response is not a redirect).
func (c *webClient) post(path string, form url.Values, status int) string {
	c.t.Helper()
	form.Set("csrf", c.csrf)
	resp, body := c.anon.do("POST", path, form.Encode(), map[string]string{"Content-Type": formHdr, "Cookie": c.cookie["Cookie"]})
	if resp.StatusCode != status {
		c.t.Fatalf("POST %s: status %d, want %d\n%s", path, resp.StatusCode, status, body)
	}
	if loc := resp.Header.Get("Location"); loc != "" {
		return loc
	}
	return body
}

func (c *webClient) upload(path string, fields map[string]string, filename, content string) string {
	c.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("csrf", c.csrf)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	fw, _ := mw.CreateFormFile("file", filename)
	fw.Write([]byte(content))
	mw.Close()
	resp, body := c.anon.do("POST", path, buf.String(), map[string]string{"Content-Type": mw.FormDataContentType(), "Cookie": c.cookie["Cookie"]})
	if resp.StatusCode != http.StatusSeeOther {
		c.t.Fatalf("upload: %d %s", resp.StatusCode, body)
	}
	loc, _ := url.QueryUnescape(resp.Header.Get("Location"))
	return loc
}

func mustMsg(t *testing.T, loc, want string) {
	t.Helper()
	u, _ := url.Parse(loc)
	if e := u.Query().Get("err"); e != "" {
		t.Fatalf("unexpected error %q (want %q)", e, want)
	}
	if !strings.Contains(u.Query().Get("msg"), want) {
		t.Fatalf("redirect %s: want message %q", loc, want)
	}
}

func mustErr(t *testing.T, loc, want string) {
	t.Helper()
	u, _ := url.Parse(loc)
	if !strings.Contains(u.Query().Get("err"), want) {
		t.Fatalf("redirect %s: want error %q", loc, want)
	}
}

func eventLinks(page string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`class="ev[^"]*"[^>]*href="([^"]+)"`).FindAllStringSubmatch(page, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

func TestWebCalendar(t *testing.T) {
	e := newEnv(t)
	c := newWebClient(t, e)
	cal := "/remote.php/dav/calendars/alice/personal/"
	base := "/index.php/apps/calendar/"

	// First visit: the browser's time zone is saved automatically.
	page := c.get(base, 200)
	mustContain(t, page, `id="tz-auto"`, "Personal", `href="/index.php/apps/calendar/"`)
	mustErr(t, c.post(base, url.Values{"action": {"timezone"}, "tz": {"Mars/Base"}}, 303), "unknown time zone")
	c.post(base, url.Values{"action": {"timezone"}, "tz": {"Europe/Berlin"}, "auto": {"1"}}, 303)
	mustNotContain(t, c.get(base, 200), `id="tz-auto"`)
	e.as("", "").expect("POST", base, "action=timezone&tz=UTC", map[string]string{"Content-Type": formHdr, "Cookie": c.cookie["Cookie"]}, 403)

	// Events from a phone are shown in the month view, recurring ones expanded.
	e.expect("PUT", cal+"ev1.ics", testEvent, nil, 201)
	e.expect("PUT", cal+"ev2.ics", testRecurring, nil, 201)
	page = c.get(base+"?date=2026-11-01", 200)
	mustContain(t, page, "November 2026", "Dentist", `<span class="t">10:00</span>`)
	mustNotContain(t, page, "New year")
	mustContain(t, c.get(base+"?date=2027-01-01", 200), "New year")
	links := eventLinks(page)
	if len(links) != 1 || !strings.Contains(links[0], "uri=ev1.ics") {
		t.Fatalf("event links: %v", links)
	}

	// Editing the title keeps the alarm and the original times.
	form := c.get(links[0], 200)
	mustContain(t, form, `value="Dentist"`, `value="2026-11-05"`, `value="10:00"`, `value="11:00"`, "Europe/Berlin")
	etag := regexp.MustCompile(`name="etag" value="([^"]+)"`).FindStringSubmatch(form)[1]
	save := url.Values{"action": {"save"}, "col": {"personal"}, "uri": {"ev1.ics"}, "etag": {etag}, "target": {"personal"},
		"title": {"Dentist, Dr. Müller"}, "sdate": {"2026-11-05"}, "stime": {"10:00"}, "edate": {"2026-11-05"}, "etime": {"11:00"},
		"location": {"Main St 1"}, "description": {"Bring card\nand ID"}, "repeat": {"none"}}
	mustMsg(t, c.post(base+"event", save, 303), "Event saved")
	data := e.expect("GET", cal+"ev1.ics", "", nil, 200)
	mustContain(t, data, `SUMMARY:Dentist\, Dr. Müller`, "DTSTART;TZID=Europe/Berlin:20261105T100000", "BEGIN:VALARM",
		"TRIGGER:-PT15M", `DESCRIPTION:Bring card\nand ID`, "LOCATION:Main St 1", "SEQUENCE:1", "UID:ev1@test")

	// Saving with an outdated ETag (edited on the phone meanwhile) fails.
	save.Set("title", "Stale")
	mustContain(t, c.post(base+"event", save, 400), "changed on another device", `value="Stale"`)

	// Moving the time rewrites DTSTART/DTEND in the user's zone.
	form = c.get(links[0], 200)
	save.Set("etag", regexp.MustCompile(`name="etag" value="([^"]+)"`).FindStringSubmatch(form)[1])
	save.Set("title", "Dentist")
	save.Set("stime", "14:30")
	save.Set("etime", "15:15")
	c.post(base+"event", save, 303)
	data = e.expect("GET", cal+"ev1.ics", "", nil, 200)
	mustContain(t, data, "DTSTART;TZID=Europe/Berlin:20261105T143000", "DTEND;TZID=Europe/Berlin:20261105T151500", "BEGIN:VALARM")
	save.Set("etime", "13:00")
	save.Set("etag", "")
	mustContain(t, c.post(base+"event", save, 400), "ends before it starts")

	// A new weekly event, then one occurrence is deleted.
	newEv := url.Values{"action": {"save"}, "target": {"personal"}, "title": {"Lunch"}, "sdate": {"2026-11-10"}, "stime": {"12:00"},
		"edate": {"2026-11-10"}, "etime": {"13:00"}, "repeat": {"weekly"}}
	c.post(base+"event", newEv, 303)
	page = c.get(base+"?date=2026-11-01", 200)
	if n := strings.Count(page, " Lunch</a>"); n != 4 { // Nov 10, 17, 24 and Dec 1 (shown in the last row)
		t.Fatalf("weekly occurrences in the grid: %d", n)
	}
	var occLink string
	for _, l := range eventLinks(page) {
		if strings.Contains(l, "occ=") && strings.Contains(c.get(l, 200), `value="Lunch"`) {
			occLink = l
			break
		}
	}
	occPage := c.get(occLink, 200)
	mustContain(t, occPage, "Delete only Tue, 10 Nov 2026 12:00", "repeating event", `<option value="weekly" selected>`)
	uri := regexp.MustCompile(`name="uri" value="([^"]+)"`).FindStringSubmatch(occPage)[1]
	occ := regexp.MustCompile(`name="occ" value="(\d+)"`).FindStringSubmatch(occPage)[1]
	mustMsg(t, c.post(base+"event", url.Values{"action": {"delete-occ"}, "col": {"personal"}, "uri": {uri}, "occ": {occ}}, 303), "Occurrence deleted")
	if n := strings.Count(c.get(base+"?date=2026-11-01", 200), " Lunch</a>"); n != 3 {
		t.Fatalf("after deleting one occurrence: %d", n)
	}
	data = e.expect("GET", cal+uri, "", nil, 200)
	mustContain(t, data, "RRULE:FREQ=WEEKLY", "EXDATE;TZID=Europe/Berlin:20261110T120000", "BEGIN:VTIMEZONE", "TZID:Europe/Berlin")
	if _, _, _, _, err := calendarObjectInfo(data); err != nil {
		t.Fatal(err)
	}

	// All-day event: the end date in the form is inclusive.
	c.post(base+"event", url.Values{"action": {"save"}, "target": {"personal"}, "title": {"Trip"}, "allday": {"1"},
		"sdate": {"2026-11-20"}, "edate": {"2026-11-22"}, "repeat": {"none"}}, 303)
	page = c.get(base+"?date=2026-11-01", 200)
	if n := strings.Count(page, ">Trip</a>"); n != 3 {
		t.Fatalf("3-day trip shown on %d days", n)
	}

	// Calendars: create with a chosen URL name, import, move, export, delete.
	mustMsg(t, c.post(base, url.Values{"action": {"create"}, "name": {"Work"}, "uri": {"work-1"}, "color": {"#ff8800"}}, 303), "Calendar created")
	mustErr(t, c.post(base, url.Values{"action": {"create"}, "name": {"Again"}, "uri": {"work-1"}}, 303), "already exists")
	mustMsg(t, c.post(base, url.Values{"action": {"create"}, "name": {"Work"}}, 303), "created")
	b := e.expect("PROPFIND", "/remote.php/dav/calendars/alice/", "", map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "/calendars/alice/work-1/", "/calendars/alice/work/", "#ff8800")

	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VTIMEZONE\r\nTZID:Europe/Berlin\r\nEND:VTIMEZONE\r\nBEGIN:VTIMEZONE\r\nTZID:Unused/Zone\r\nEND:VTIMEZONE\r\n" +
		"BEGIN:VEVENT\r\nUID:imp-1\r\nDTSTART;TZID=Europe/Berlin:20261102T080000\r\nSUMMARY:Imported A\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:imp-2\r\nDTSTART;VALUE=DATE:20261103\r\nSUMMARY:Imported B\r\nRRULE:FREQ=DAILY;COUNT=2\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:imp-2\r\nRECURRENCE-ID;VALUE=DATE:20261104\r\nDTSTART;VALUE=DATE:20261105\r\nSUMMARY:Imported B moved\r\nEND:VEVENT\r\n" +
		"END:VCALENDAR\r\n"
	mustContain(t, c.upload(base+"import", map[string]string{"col": "work-1"}, "x.ics", ics), "Imported: 2 new, 0 updated")
	mustContain(t, c.upload(base+"import", map[string]string{"col": "work-1"}, "x.ics", ics), "Imported: 0 new, 2 updated")
	mustContain(t, c.upload(base+"import", map[string]string{"col": "work-1"}, "x.vcf", testCard), "no calendar data")
	imp2 := e.expect("GET", "/remote.php/dav/calendars/alice/work-1/imp-2.ics", "", nil, 200)
	mustContain(t, imp2, "RECURRENCE-ID", "Imported B moved")
	mustNotContain(t, imp2, "Unused/Zone", "Europe/Berlin")
	mustContain(t, e.expect("GET", "/remote.php/dav/calendars/alice/work-1/imp-1.ics", "", nil, 200), "TZID:Europe/Berlin")
	page = c.get(base+"?date=2026-11-01", 200)
	mustContain(t, page, "Imported A", "Imported B moved", "--ec:#ff8800")
	if strings.Count(page, ">Imported B</a>") != 1 {
		t.Fatal("the moved occurrence should replace the original one")
	}

	// Hiding a calendar removes its events from the month view.
	c.post(base, url.Values{"action": {"toggle"}, "col": {"work-1"}}, 303)
	mustNotContain(t, c.get(base+"?date=2026-11-01", 200), "Imported A")
	c.post(base, url.Values{"action": {"toggle"}, "col": {"work-1"}}, 303)

	// Moving an event to another calendar.
	form = c.get(base+"event?col=work-1&uri=imp-1.ics", 200)
	c.post(base+"event", url.Values{"action": {"save"}, "col": {"work-1"}, "uri": {"imp-1.ics"}, "target": {"personal"},
		"title": {"Imported A"}, "sdate": {"2026-11-02"}, "stime": {"08:00"}, "edate": {"2026-11-02"}, "etime": {"08:00"}, "repeat": {"none"}}, 303)
	e.expect("GET", "/remote.php/dav/calendars/alice/work-1/imp-1.ics", "", nil, 404)
	e.expect("GET", cal+"imp-1.ics", "", nil, 200)

	resp, body := e.as("", "").do("GET", base+"export?col=personal", "", c.cookie)
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Disposition"), "Personal.ics") {
		t.Fatalf("export: %d %v", resp.StatusCode, resp.Header)
	}
	mustContain(t, body, "BEGIN:VCALENDAR", "Dentist", "Lunch", "Imported A")
	if strings.Count(body, "BEGIN:VTIMEZONE") != 1 {
		t.Fatal("export should contain each time zone once")
	}

	mustMsg(t, c.post(base, url.Values{"action": {"delete"}, "col": {"work-1"}}, 303), "deleted")
	e.expect("PROPFIND", "/remote.php/dav/calendars/alice/work-1/", "", map[string]string{"Depth": "0"}, 404)

	// Deleting a whole event.
	mustMsg(t, c.post(base+"event", url.Values{"action": {"delete"}, "col": {"personal"}, "uri": {"ev1.ics"}}, 303), "Event deleted")
	e.expect("GET", cal+"ev1.ics", "", nil, 404)

	// Not logged in: redirected to the login page.
	resp, _ = e.as("", "").do("GET", base, "", nil)
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "/login") {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}
}

func testPNG() string {
	var buf bytes.Buffer
	png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestWebContacts(t *testing.T) {
	e := newEnv(t)
	c := newWebClient(t, e)
	ab := "/remote.php/dav/addressbooks/users/alice/contacts/"
	base := "/index.php/apps/contacts/"

	// A contact as an iPhone writes it: grouped label, photo, custom field.
	card := "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:bob-1\r\nFN:Bob Builder\r\nN:Builder;Bob;;;\r\nORG:Builders Inc.;Roofs\r\n" +
		"item1.EMAIL;type=INTERNET;type=pref:bob@example.com\r\nitem1.X-ABLabel:Private\r\n" +
		"TEL;TYPE=CELL:+49 171 1234567\r\nX-CUSTOM-FIELD:keep me\r\nPHOTO;ENCODING=b;TYPE=PNG:" + testPNG() + "\r\nEND:VCARD\r\n"
	e.expect("PUT", ab+"bob-1.vcf", card, nil, 201)
	e.expect("PUT", ab+"ann.vcf", "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:ann\r\nFN:Ann Arbor\r\nTEL;VALUE=uri;TYPE=work:tel:+1-555-0100\r\nBDAY:--0315\r\nEND:VCARD\r\n", nil, 201)

	page := c.get(base, 200)
	mustContain(t, page, "Bob Builder", "Ann Arbor", "2 contacts", `class="ct-letter">A<`, `class="ct-letter">B<`, "photo?col=contacts")
	mustContain(t, c.get(base+"?q=roofs", 200), "Bob Builder", "1 contact found")
	mustContain(t, c.get(base+"?q=171-123", 200), "Bob Builder")
	mustNotContain(t, c.get(base+"?q=zzz", 200), "Bob Builder")

	detail := c.get(base+"?col=contacts&uri=bob-1.vcf", 200)
	mustContain(t, detail, "<h1>Bob Builder</h1>", "Builders Inc.", "Private", "mailto:bob@example.com", "tel:&#43;49%20171%201234567", "Mobile")
	mustContain(t, c.get(base+"?col=contacts&uri=ann.vcf", 200), "1-555-0100", "15 March", "Work")
	resp, _ := e.as("", "").do("GET", base+"photo?col=contacts&uri=bob-1.vcf", "", c.cookie)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("photo: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	form := c.get(base+"edit?col=contacts&uri=bob-1.vcf", 200)
	mustContain(t, form, `value="Bob"`, `value="Builder"`, `<option value="keep" selected>Private</option>`, `<option value="cell" selected>Mobile</option>`)
	etag := regexp.MustCompile(`name="etag" value="([^"]+)"`).FindStringSubmatch(form)[1]
	edit := url.Values{"action": {"save"}, "col": {"contacts"}, "uri": {"bob-1.vcf"}, "etag": {etag}, "target": {"contacts"},
		"given": {"Bob"}, "family": {"Builder"}, "org": {"Builders Inc."}, "title": {"Chief"},
		"email_id": {"0", ""}, "email_type": {"keep", "work"}, "email_value": {"bob@example.com", "bob@work.example"},
		"phone_id": {"0"}, "phone_type": {"cell"}, "phone_value": {"+49 171 7654321"},
		"adr_id": {""}, "adr_type": {"home"}, "adr_street": {"Main St 1"}, "adr_city": {"Town"}, "adr_zip": {"12345"}, "adr_region": {""}, "adr_country": {"Germany"},
		"url_id": {""}, "url_value": {"https://bob.example"},
		"bday": {"1990-05-01"}, "categories": {"Friends, Work"}, "note": {"Likes; tea, coffee"}}
	loc := c.post(base+"edit", edit, 303)
	mustMsg(t, loc, "Contact saved")
	data := e.expect("GET", ab+"bob-1.vcf", "", nil, 200)
	mustContain(t, data, "item1.EMAIL;type=INTERNET;type=pref:bob@example.com", "item1.X-ABLabel:Private", "EMAIL;TYPE=WORK:bob@work.example",
		"TEL;TYPE=CELL:+49 171 7654321", "ADR;TYPE=HOME:;;Main St 1;Town;;12345;Germany", "URL:https://bob.example", "BDAY:1990-05-01",
		"CATEGORIES:Friends,Work", `NOTE:Likes\; tea\, coffee`, "TITLE:Chief", "X-CUSTOM-FIELD:keep me", "PHOTO;ENCODING=b", "FN:Bob Builder",
		"ORG:Builders Inc.;Roofs", "UID:bob-1")
	mustContain(t, c.get(html.UnescapeString(loc), 200), "Likes; tea, coffee", "1 May 1990", "Main St 1", "12345 Town", "Friends, Work", "https://bob.example")

	// Removing the labelled email also removes its label; a new name updates FN.
	form = c.get(base+"edit?col=contacts&uri=bob-1.vcf", 200)
	edit.Set("etag", regexp.MustCompile(`name="etag" value="([^"]+)"`).FindStringSubmatch(form)[1])
	edit["email_id"], edit["email_type"], edit["email_value"] = []string{"0", "1"}, []string{"keep", "work"}, []string{"", "bob@work.example"}
	edit["adr_id"] = []string{"0"}
	edit["url_id"] = []string{"0"}
	edit.Set("given", "Robert")
	edit.Set("nophoto", "1")
	c.post(base+"edit", edit, 303)
	data = e.expect("GET", ab+"bob-1.vcf", "", nil, 200)
	mustNotContain(t, data, "bob@example.com", "X-ABLabel", "PHOTO")
	mustContain(t, data, "FN:Robert Builder", "N:Builder;Robert;;;", "EMAIL;TYPE=WORK:bob@work.example", "ADR;TYPE=HOME:;;Main St 1")
	if strings.Count(data, "ADR") != 1 || strings.Count(data, "URL:") != 1 {
		t.Fatalf("rows duplicated:\n%s", data)
	}

	// Stale form.
	mustContain(t, c.post(base+"edit", edit, 400), "changed on another device")

	// vCard 4: types stay lower case, tel: URIs stay URIs, yearless birthday.
	form = c.get(base+"edit?col=contacts&uri=ann.vcf", 200)
	mustContain(t, form, `type="text" name="bday" value="--03-15"`)
	c.post(base+"edit", url.Values{"action": {"save"}, "col": {"contacts"}, "uri": {"ann.vcf"}, "target": {"contacts"}, "given": {""}, "family": {""},
		"phone_id": {"0"}, "phone_type": {"cell"}, "phone_value": {"+1-555-0199"}, "bday": {"--03-16"}}, 303)
	data = e.expect("GET", ab+"ann.vcf", "", nil, 200)
	mustContain(t, data, "FN:Ann Arbor", "TEL;VALUE=uri;TYPE=cell:tel:+1-555-0199", "BDAY:--0316")

	// New contact with only an organization.
	loc = c.post(base+"edit", url.Values{"action": {"save"}, "target": {"contacts"}, "org": {"ACME"}, "email_id": {""}, "email_type": {"work"}, "email_value": {"info@acme.example"}}, 303)
	mustMsg(t, loc, "Contact saved")
	mustContain(t, c.get(base, 200), "ACME", "3 contacts")
	mustContain(t, c.post(base+"edit", url.Values{"action": {"save"}, "target": {"contacts"}}, 400), "please enter a name")

	// Address books: create with a URL name, import twice, export, delete.
	mustMsg(t, c.post(base, url.Values{"action": {"create"}, "name": {"Family"}, "uri": {"family"}}, 303), "Address book created")
	vcf := "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:mom\r\nFN:Mom\r\nEND:VCARD\r\nBEGIN:VCARD\r\nVERSION:3.0\r\nFN:No UID\r\nEND:VCARD\r\n"
	mustContain(t, c.upload(base+"import", map[string]string{"col": "family"}, "f.vcf", vcf), "Imported: 2 new, 0 updated")
	mustContain(t, c.upload(base+"import", map[string]string{"col": "family"}, "f.vcf", vcf), "Imported: 1 new, 1 updated")

	// The page script uploads with fetch and gets JSON back.
	fetchImport := func(content string) (int, string) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		mw.WriteField("csrf", c.csrf)
		mw.WriteField("col", "family")
		fw, _ := mw.CreateFormFile("file", "f.vcf")
		fw.Write([]byte(content))
		mw.Close()
		resp, body := c.anon.do("POST", base+"import", buf.String(), map[string]string{"Content-Type": mw.FormDataContentType(),
			"Cookie": c.cookie["Cookie"], "X-Requested-With": "fetch"})
		return resp.StatusCode, body
	}
	code, body := fetchImport("BEGIN:VCARD\r\nVERSION:3.0\r\nUID:mom\r\nFN:Mom\r\nEND:VCARD\r\n")
	if code != 200 || !strings.Contains(body, `"location"`) || !strings.Contains(body, "0+new%2C+1+updated") || strings.Contains(body, `"error"`) {
		t.Fatalf("fetch import: %d %s", code, body)
	}
	if code, body = fetchImport("not a vcard"); code != 400 || !strings.Contains(body, "no contacts found") {
		t.Fatalf("fetch import of a bad file: %d %s", code, body)
	}
	// An empty body (as when something on the way drops it) is reported as incomplete.
	resp, body = c.anon.do("POST", base+"import", "", map[string]string{"Content-Type": "multipart/form-data; boundary=x",
		"Cookie": c.cookie["Cookie"], "X-Requested-With": "fetch"})
	if resp.StatusCode != 400 || !strings.Contains(body, "interrupted or incomplete") {
		t.Fatalf("fetch import without body: %d %s", resp.StatusCode, body)
	}
	page = c.get(base+"?book=family", 200)
	mustContain(t, page, "Mom", "No UID", `class="chip on"`)
	mustNotContain(t, page, "ACME")
	resp, body = e.as("", "").do("GET", base+"export?col=family", "", c.cookie)
	if resp.StatusCode != 200 || strings.Count(body, "BEGIN:VCARD") != 3 {
		t.Fatalf("export: %d\n%s", resp.StatusCode, body)
	}
	resp, body = e.as("", "").do("GET", base+"export?col=contacts&uri=bob-1.vcf", "", c.cookie)
	if !strings.Contains(resp.Header.Get("Content-Disposition"), "Robert%20Builder.vcf") || !strings.Contains(body, "FN:Robert Builder") {
		t.Fatalf("single export: %v", resp.Header)
	}

	// Moving a contact to another address book.
	c.post(base+"edit", url.Values{"action": {"save"}, "col": {"contacts"}, "uri": {"ann.vcf"}, "target": {"family"}}, 303)
	e.expect("GET", ab+"ann.vcf", "", nil, 404)
	e.expect("GET", "/remote.php/dav/addressbooks/users/alice/family/ann.vcf", "", nil, 200)

	mustMsg(t, c.post(base+"edit", url.Values{"action": {"delete"}, "col": {"contacts"}, "uri": {"bob-1.vcf"}}, 303), "Contact deleted")
	e.expect("GET", ab+"bob-1.vcf", "", nil, 404)
	mustMsg(t, c.post(base, url.Values{"action": {"delete"}, "col": {"family"}}, 303), "deleted")
	e.expect("PROPFIND", "/remote.php/dav/addressbooks/users/alice/family/", "", map[string]string{"Depth": "0"}, 404)
}
