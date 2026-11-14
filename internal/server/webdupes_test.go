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
	mustContain(t, page, "1 group needs a decision", "different names", "same name, same email", "Ann Arbor", "Arbor Ann", "Annie", "Merge 3 contacts")
	mustNotContain(t, page, "Bob", "clear-cut group")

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

func TestAutoMerge(t *testing.T) {
	cv := func(name, bday, org string, emails, phones []string) *contactView {
		v := &contactView{Name: name, Bday: bday, Org: org}
		for _, e := range emails {
			v.Emails = append(v.Emails, ctValue{Value: e})
		}
		for _, p := range phones {
			v.Phones = append(v.Phones, ctValue{Value: p})
		}
		return v
	}
	for _, tc := range []struct {
		name, want, keep string
		g                []*contactView
	}{
		{"same name and number", "", "Ann Arbor", []*contactView{cv("Ann Arbor", "", "", nil, []string{"+49 171 1234567"}), cv("Arbor, Ann", "", "", []string{"a@x"}, []string{"0171 1234567"})}},
		{"short name, full one kept", "", "Ann Arbor", []*contactView{cv("Ann", "", "", nil, []string{"0171 1234567"}), cv("Ann Arbor", "", "", nil, []string{"0171 1234567"})}},
		{"same name, one without details", "", "Ann Arbor", []*contactView{cv("Ann Arbor", "", "", []string{"a@x"}, nil), cv("Ann Arbor", "", "", nil, nil)}},
		{"different names", "different names", "", []*contactView{cv("Mom", "", "", nil, []string{"0171 1234567"}), cv("Ann Arbor", "", "", nil, []string{"0171 1234567"})}},
		{"different birthdays", "different birthdays", "", []*contactView{cv("Ann", "1980-01-01", "", []string{"a@x"}, nil), cv("Ann", "1981-01-01", "", []string{"a@x"}, nil)}},
		{"different companies", "different companies", "", []*contactView{cv("Ann", "", "ACME", []string{"a@x"}, nil), cv("Ann", "", "Initech", []string{"a@x"}, nil)}},
		{"namesakes", "same name, but no email address or phone number in common", "", []*contactView{cv("John Smith", "", "", nil, []string{"0171 1111111"}), cv("John Smith", "", "", nil, []string{"0171 2222222"})}},
	} {
		if got := autoMerge(tc.g); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		} else if tc.keep != "" && tc.g[0].Name != tc.keep {
			t.Errorf("%s: keeps %q, want %q", tc.name, tc.g[0].Name, tc.keep)
		}
	}
}

func TestWebContactDupesAuto(t *testing.T) {
	e := newEnv(t)
	c := newWebClient(t, e)
	ab := "/remote.php/dav/addressbooks/users/alice/contacts/"
	base := "/index.php/apps/contacts/"
	put := func(uri, body string) {
		e.expect("PUT", ab+uri, "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:"+uri+"\r\n"+body+"END:VCARD\r\n", nil, 201)
	}
	put("a1.vcf", "FN:Ann Arbor\r\nEMAIL:ann@example.com\r\n")
	put("a2.vcf", "FN:Ann\r\nEMAIL:ann@example.com\r\nTEL:0171 1234567\r\n")
	put("b1.vcf", "FN:Bob Brown\r\nTEL:0171 7654321\r\n")
	put("b2.vcf", "FN:Bob Brown\r\nTEL:+49 171 7654321\r\nBDAY:1970-01-01\r\n")
	put("c1.vcf", "FN:Mom\r\nTEL:030 5550100\r\n")
	put("c2.vcf", "FN:Carla Cruz\r\nTEL:030 5550100\r\n")

	page := c.get(base+"duplicates", 200)
	mustContain(t, page, "2 clear-cut groups", "Review 4 contacts", "1 group needs a decision", "different names", "Merge 2 groups automatically")

	// Uncheck Bob: only Ann is merged, into the full name.
	loc := c.post(base+"duplicates", url.Values{"auto": {"1"}, "g": {"contacts/a1.vcf"}}, 303)
	mustMsg(t, loc, "Merged 2 contacts into 1")
	e.expect("GET", ab+"a2.vcf", "", nil, 404)
	mustContain(t, e.expect("GET", ab+"a1.vcf", "", nil, 200), "FN:Ann Arbor", "TEL:0171 1234567")
	e.expect("GET", ab+"b2.vcf", "", nil, 200)
	e.expect("GET", ab+"c2.vcf", "", nil, 200)

	// An unclear group can't be smuggled into the automatic merge.
	loc = c.post(base+"duplicates", url.Values{"auto": {"1"}, "g": {"contacts/c1.vcf", "contacts/c2.vcf"}}, 303)
	loc, _ = url.QueryUnescape(loc)
	mustContain(t, loc, "nothing to merge")
	e.expect("GET", ab+"c2.vcf", "", nil, 200)
}
