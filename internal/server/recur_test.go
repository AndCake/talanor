package server

import (
	"strings"
	"testing"
	"time"
)

func TestRRuleStarts(t *testing.T) {
	berlin, _ := time.LoadLocation("Europe/Berlin")
	day := func(s string) time.Time { v, _ := time.ParseInLocation("2006-01-02 15:04", s, berlin); return v }
	fmtAll := func(ts []time.Time) string {
		var out []string
		for _, x := range ts {
			out = append(out, x.Format("2006-01-02 15:04"))
		}
		return strings.Join(out, ",")
	}
	cases := []struct {
		rule, start, from, to, want string
	}{
		{"FREQ=DAILY;COUNT=3", "2026-10-30 09:00", "2026-10-01 00:00", "2026-12-01 00:00",
			"2026-10-30 09:00,2026-10-31 09:00,2026-11-01 09:00"},
		// Wall clock stays at 09:00 across the DST change on 2026-10-25.
		{"FREQ=WEEKLY;BYDAY=MO,FR", "2026-10-19 09:00", "2026-10-20 00:00", "2026-11-01 00:00",
			"2026-10-23 09:00,2026-10-26 09:00,2026-10-30 09:00"},
		{"FREQ=WEEKLY;INTERVAL=2;UNTIL=20261110T000000Z", "2026-10-01 18:00", "2026-01-01 00:00", "2027-01-01 00:00",
			"2026-10-01 18:00,2026-10-15 18:00,2026-10-29 18:00"},
		{"FREQ=MONTHLY;BYDAY=-1FR", "2026-01-30 12:00", "2026-10-01 00:00", "2027-01-01 00:00",
			"2026-10-30 12:00,2026-11-27 12:00,2026-12-25 12:00"},
		{"FREQ=MONTHLY", "2026-01-31 12:00", "2026-01-01 00:00", "2026-06-01 00:00", // skips short months
			"2026-01-31 12:00,2026-03-31 12:00,2026-05-31 12:00"},
		{"FREQ=MONTHLY;BYMONTHDAY=-1", "2026-01-31 12:00", "2026-02-01 00:00", "2026-04-01 00:00",
			"2026-02-28 12:00,2026-03-31 12:00"},
		{"FREQ=YEARLY", "2020-02-29 00:00", "2021-01-01 00:00", "2029-01-01 00:00", "2024-02-29 00:00,2028-02-29 00:00"},
		{"FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU", "2020-03-29 02:00", "2026-01-01 00:00", "2027-01-01 00:00", "2026-03-29 03:00"},
		{"FREQ=YEARLY;COUNT=2", "2020-05-01 10:00", "2026-01-01 00:00", "2027-01-01 00:00", ""},
	}
	for _, c := range cases {
		r, err := parseRRule(c.rule, berlin)
		if err != nil {
			t.Fatalf("%s: %v", c.rule, err)
		}
		got := fmtAll(r.starts(day(c.start), time.Hour, day(c.from), day(c.to), 1000))
		if got != c.want {
			t.Errorf("%s from %s:\n got  %s\n want %s", c.rule, c.start, got, c.want)
		}
	}
	if _, err := parseRRule("FREQ=MONTHLY;BYSETPOS=-1;BYDAY=MO,TU", berlin); err == nil {
		t.Error("BYSETPOS should be reported as unsupported")
	}
	// A daily event since 1990 stays cheap and is limited.
	r, _ := parseRRule("FREQ=DAILY", berlin)
	if n := len(r.starts(day("1990-01-01 08:00"), time.Hour, day("2026-10-01 00:00"), day("2026-11-01 00:00"), 1000)); n != 31 {
		t.Errorf("daily in October: %d", n)
	}
}

func TestVTimezone(t *testing.T) {
	berlin, _ := time.LoadLocation("Europe/Berlin")
	tz := vtimezone(berlin, 2026).String()
	for _, s := range []string{"TZID:Europe/Berlin", "BEGIN:DAYLIGHT", "TZOFFSETFROM:+0100", "TZOFFSETTO:+0200",
		"DTSTART:19700329T020000", "RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU", "BEGIN:STANDARD", "RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU"} {
		if !strings.Contains(tz, s) {
			t.Errorf("Europe/Berlin VTIMEZONE lacks %q:\n%s", s, tz)
		}
	}
	ny, _ := time.LoadLocation("America/New_York")
	tz = vtimezone(ny, 2026).String()
	for _, s := range []string{"BYMONTH=3;BYDAY=2SU", "BYMONTH=11;BYDAY=1SU", "TZOFFSETTO:-0400"} {
		if !strings.Contains(tz, s) {
			t.Errorf("New York VTIMEZONE lacks %q:\n%s", s, tz)
		}
	}
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	if tz = vtimezone(tokyo, 2026).String(); !strings.Contains(tz, "TZOFFSETTO:+0900") || strings.Contains(tz, "RRULE") {
		t.Errorf("Tokyo:\n%s", tz)
	}
}

func TestVObjectRoundTrip(t *testing.T) {
	data := "BEGIN:VCARD\r\nVERSION:3.0\r\nitem1.EMAIL;TYPE=INTERNET,pref:bob@example.com\r\nitem1.X-ABLabel:Private\r\n" +
		"NOTE:Line one\\nLine two\\, with comma\r\nADR;TYPE=\"home,pref\":;;Main St 1;Town;;12345;Land\r\nEND:VCARD\r\n"
	n, err := parseVObject(data, "VCARD")
	if err != nil {
		t.Fatal(err)
	}
	if n.String() != data {
		t.Fatalf("unchanged object not reproduced:\n%s", n.String())
	}
	if n.text("NOTE") != "Line one\nLine two, with comma" {
		t.Fatalf("note: %q", n.text("NOTE"))
	}
	email := n.prop("EMAIL")
	if email.Group != "item1" || strings.Join(email.paramValues("TYPE"), ",") != "internet,pref" {
		t.Fatalf("email: %+v", email)
	}
	adr := n.prop("ADR")
	if got := splitCompound(adr.Value, ';'); got[2] != "Main St 1" || got[6] != "Land" || strings.Join(adr.paramValues("TYPE"), ",") != "home,pref" {
		t.Fatalf("adr: %q %v", got, adr.paramValues("TYPE"))
	}
	n.setText("NOTE", "x;y")
	long := strings.Repeat("ä", 60)
	n.setText("FN", long)
	out := n.String()
	if !strings.Contains(out, `NOTE:x\;y`) {
		t.Fatalf("escaped note missing:\n%s", out)
	}
	for _, line := range strings.Split(out, "\r\n") {
		if len(line) > 75 {
			t.Fatalf("line not folded: %q", line)
		}
	}
	back, _ := parseVObject(out, "VCARD")
	if back.text("FN") != long {
		t.Fatal("folded UTF-8 text not restored")
	}
}

func TestDescribeRRule(t *testing.T) {
	for rule, want := range map[string]string{
		"FREQ=WEEKLY;BYDAY=MO,WE,FR":           "Every week on Mon, Wed, Fri",
		"FREQ=WEEKLY;INTERVAL=2;BYDAY=MO":      "Every 2 weeks on Mon",
		"FREQ=MONTHLY;BYDAY=-1FR;COUNT=6":      "Every month on the last Fri, 6 times",
		"FREQ=YEARLY;BYMONTH=10;BYMONTHDAY=14": "Every year in Oct on day 14",
		"FREQ=DAILY;UNTIL=20261231T000000Z":    "Every day, until 31 Dec 2026",
		"FREQ=MONTHLY;BYSETPOS=1;BYDAY=MO":     "FREQ=MONTHLY;BYSETPOS=1;BYDAY=MO",
	} {
		if got := describeRRule(rule); got != want {
			t.Errorf("%s: %q, want %q", rule, got, want)
		}
	}
}
