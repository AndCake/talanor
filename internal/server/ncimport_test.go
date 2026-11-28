package server

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func ncTestExport(t *testing.T) string {
	t.Helper()
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	ex := map[string]any{
		"format": ncExportFormat,
		"users": map[string]any{
			"alice": map[string]any{
				"calendars": []any{
					map[string]any{"uri": "personal", "displayname": "Personal", "color": "#ff0000", "components": "VEVENT,VTODO", "synctoken": 7,
						"objects": []any{
							map[string]any{"uri": "ev1.ics", "data": b64(testEvent), "etag": "nc-etag-1", "lastmodified": 1700000000},
							map[string]any{"uri": "todo1.ics", "data": b64(testTodo), "etag": "nc-etag-2", "lastmodified": 1700000001},
						},
						"changes": []any{
							map[string]any{"uri": "ev1.ics", "synctoken": 1, "operation": 1},
							map[string]any{"uri": "gone.ics", "synctoken": 2, "operation": 1},
							map[string]any{"uri": "gone.ics", "synctoken": 4, "operation": 3},
							map[string]any{"uri": "todo1.ics", "synctoken": 6, "operation": 1},
						}},
					map[string]any{"uri": "work-1", "displayname": "Work", "synctoken": 3,
						"objects": []any{map[string]any{"uri": "ev2.ics", "data": b64(testRecurring), "etag": "", "lastmodified": 1}}},
				},
				"addressbooks": []any{
					map[string]any{"uri": "contacts", "displayname": "Contacts", "synctoken": 2,
						"objects": []any{map[string]any{"uri": "card-1.vcf", "data": b64(testCard), "etag": "nc-etag-3", "lastmodified": 1}},
						"changes": []any{map[string]any{"uri": "card-1.vcf", "synctoken": 1, "operation": 1}}},
				},
			},
			"ghost": map[string]any{"calendars": []any{}},
		},
	}
	b, err := json.Marshal(ex)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestImportNextcloud(t *testing.T) {
	e := newEnv(t)
	export := ncTestExport(t)
	var log []string
	opt := NCImportOptions{Users: []string{"alice"}, Log: func(f string, a ...any) { log = append(log, f) }}

	// Dry run changes nothing.
	dry := opt
	dry.DryRun = true
	if err := e.s.ImportNextcloud(strings.NewReader(export), dry); err != nil {
		t.Fatal(err)
	}
	cal := "/remote.php/dav/calendars/alice/"
	e.expect("PROPFIND", cal+"work-1/", "", map[string]string{"Depth": "0"}, 404)

	// The default (empty) "personal" calendar is filled, "work-1" is created.
	if err := e.s.ImportNextcloud(strings.NewReader(export), opt); err != nil {
		t.Fatalf("import: %v (%v)", err, log)
	}
	b := e.expect("PROPFIND", cal, "", map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, cal+"personal/", cal+"work-1/", "#ff0000", "<d:displayname>Work</d:displayname>")

	// ETags are the old server's, so the phone sees nothing changed.
	resp, body := e.do("GET", cal+"personal/ev1.ics", "", nil)
	if resp.Header.Get("ETag") != `"nc-etag-1"` || body != testEvent {
		t.Fatalf("ev1: etag %s", resp.Header.Get("ETag"))
	}
	// A missing etag is computed like Nextcloud does (md5 of the data).
	resp, _ = e.do("GET", cal+"work-1/ev2.ics", "", nil)
	if resp.Header.Get("ETag") != `"`+md5Hex([]byte(testRecurring))+`"` {
		t.Fatalf("ev2 etag %s", resp.Header.Get("ETag"))
	}

	// Sync tokens from the old server stay valid: incremental sync.
	syncReq := func(token string) string {
		return `<d:sync-collection xmlns:d="DAV:"><d:sync-token>` + token + `</d:sync-token><d:sync-level>1</d:sync-level><d:prop><d:getetag/></d:prop></d:sync-collection>`
	}
	b = e.expect("REPORT", cal+"personal/", syncReq("http://sabre.io/ns/sync/7"), nil, 207)
	mustContain(t, b, "http://sabre.io/ns/sync/7")
	mustNotContain(t, b, "ev1.ics", "todo1.ics")
	b = e.expect("REPORT", cal+"personal/", syncReq("http://sabre.io/ns/sync/3"), nil, 207)
	mustContain(t, b, "todo1.ics", "gone.ics", "404 Not Found")
	mustNotContain(t, b, "ev1.ics")
	// New changes continue after the old token.
	e.expect("PUT", cal+"personal/new.ics", strings.Replace(testEvent, "ev1@test", "new@test", 1), nil, 201)
	b = e.expect("REPORT", cal+"personal/", syncReq("http://sabre.io/ns/sync/7"), nil, 207)
	mustContain(t, b, "new.ics", "http://sabre.io/ns/sync/8")

	ab := "/remote.php/dav/addressbooks/users/alice/contacts/"
	if b := e.expect("GET", ab+"card-1.vcf", "", nil, 200); b != testCard {
		t.Fatal("card data differs")
	}
	e.expect("REPORT", ab, syncReq("http://sabre.io/ns/sync/2"), nil, 207)

	// Importing again refuses to overwrite collections with entries ...
	if err := e.s.ImportNextcloud(strings.NewReader(export), opt); err == nil {
		t.Fatal("second import should fail without Replace")
	}
	e.expect("GET", cal+"personal/new.ics", "", nil, 200)
	// ... unless asked to.
	opt.Replace = true
	if err := e.s.ImportNextcloud(strings.NewReader(export), opt); err != nil {
		t.Fatal(err)
	}
	e.expect("GET", cal+"personal/new.ics", "", nil, 404)

	// Users without a talanor account are reported; -map assigns them.
	if err := e.s.ImportNextcloud(strings.NewReader(export), NCImportOptions{Users: []string{"ghost"}}); err == nil {
		t.Fatal("unknown user should be reported")
	}
	if err := e.s.ImportNextcloud(strings.NewReader(export), NCImportOptions{Users: []string{"ghost"}, UserMap: map[string]string{"ghost": "alice"}}); err != nil {
		t.Fatal(err)
	}
}
