package server

import (
	"net/url"
	"strings"
	"testing"
)

func TestMergeCards(t *testing.T) {
	dst, _ := parseVObject("BEGIN:VCARD\r\nVERSION:3.0\r\nUID:a\r\nFN:Ann Arbor\r\nN:Arbor;Ann;;;\r\n"+
		"item1.EMAIL;TYPE=INTERNET:ann@example.com\r\nitem1.X-ABLabel:Private\r\nTEL;TYPE=CELL:+49 171 1234567\r\n"+
		"CATEGORIES:Friends\r\nNOTE:Met at the lake\r\nEND:VCARD\r\n", "VCARD")
	src, _ := parseVObject("BEGIN:VCARD\r\nVERSION:3.0\r\nUID:b\r\nFN:Ann A.\r\nN:A.;Ann;;;\r\n"+
		"EMAIL;TYPE=INTERNET:ANN@example.com\r\nitem1.EMAIL;TYPE=INTERNET:ann@work.example\r\nitem1.X-ABLabel:Office\r\n"+
		"TEL;TYPE=CELL:0171 1234567\r\nTEL;TYPE=HOME:030 555 0100\r\nBDAY:1980-03-15\r\nORG:ACME\r\n"+
		"CATEGORIES:Friends,Work\r\nNOTE:Likes tea\r\nEND:VCARD\r\n", "VCARD")
	mergeCards(dst, []*vnode{src})
	got := dst.String()

	// The kept contact's name and UID stay; missing fields are added once.
	mustContain(t, got, "UID:a\r\n", "FN:Ann Arbor\r\n", "BDAY:1980-03-15", "ORG:ACME", "030 555 0100",
		"item2.EMAIL;TYPE=INTERNET:ann@work.example\r\nitem2.X-ABLABEL:Office", "CATEGORIES:Friends,Work", "NOTE:Met at the lake\\n\\nLikes tea")
	mustNotContain(t, got, "UID:b", "Ann A.", "0171 1234567", "ANN@example.com")
	if n := strings.Count(got, "EMAIL"); n != 2 {
		t.Fatalf("want 2 emails, got %d:\n%s", n, got)
	}
}

func TestPhoneAndNameKeys(t *testing.T) {
	if phoneKey("+49 171 1234567") != phoneKey("0171/1234567") || phoneKey("0049 171 1234567") != phoneKey("01711234567") {
		t.Fatal("phone numbers in different formats should match")
	}
	if phoneKey("112") != "" {
		t.Fatal("short numbers are not compared")
	}
	if nameKey("Doe, John") != nameKey("john doe") {
		t.Fatal("names in a different order should match")
	}
}

func TestWebContactDupes(t *testing.T) {
	e := newEnv(t)
	c := newWebClient(t, e)
	ab := "/remote.php/dav/addressbooks/users/alice/contacts/"
	base := "/index.php/apps/contacts/"
	e.expect("PUT", ab+"a.vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:a\r\nFN:Ann Arbor\r\nEMAIL:ann@example.com\r\nEND:VCARD\r\n", nil, 201)
	e.expect("PUT", ab+"b.vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:b\r\nFN:Arbor Ann\r\nTEL:+1 555 0100 99\r\nEND:VCARD\r\n", nil, 201)
	e.expect("PUT", ab+"c.vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:c\r\nFN:Annie\r\nEMAIL:ANN@example.com\r\nEND:VCARD\r\n", nil, 201)
	e.expect("PUT", ab+"d.vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:d\r\nFN:Bob\r\nEND:VCARD\r\n", nil, 201)

	mustContain(t, c.get(base, 200), "Find duplicates")
	page := c.get(base+"duplicates", 200)
	mustContain(t, page, "1 group of contacts", "same name, same email", "Ann Arbor", "Arbor Ann", "Annie", "Merge 3 contacts")
	mustNotContain(t, page, "Bob")

	// Leave Annie out: only a and b are merged, into b.
	loc := c.post(base+"duplicates", url.Values{"col": {"contacts"}, "keep": {"b.vcf"}, "uri": {"a.vcf", "b.vcf"}}, 303)
	mustMsg(t, loc, "Merged 2 contacts into one")
	e.expect("GET", ab+"a.vcf", "", nil, 404)
	mustContain(t, e.expect("GET", ab+"b.vcf", "", nil, 200), "FN:Arbor Ann", "TEL:+1 555 0100 99", "EMAIL:ann@example.com")
	e.expect("GET", ab+"c.vcf", "", nil, 200)

	// The kept contact must be one of the merged ones.
	for keep, want := range map[string]string{"d.vcf": "must be included", "b.vcf": "at least two"} {
		uris := []string{"b.vcf", "c.vcf"}
		if keep == "b.vcf" {
			uris = []string{"b.vcf"}
		}
		loc, _ := url.QueryUnescape(c.post(base+"duplicates", url.Values{"col": {"contacts"}, "keep": {keep}, "uri": uris}, 303))
		mustContain(t, loc, want)
	}
}
