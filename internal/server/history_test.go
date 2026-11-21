package server

import (
	"html"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const trashDAV = "/remote.php/dav/trashbin/alice/trash"

// trashHrefs lists the item names in alice's trash (DAV).
func trashHrefs(t *testing.T, e *testEnv) []string {
	t.Helper()
	b := e.expect("PROPFIND", trashDAV, "", map[string]string{"Depth": "1"}, 207)
	var out []string
	for _, m := range regexp.MustCompile(`<d:href>[^<]*/trash/([^<]+?)/?</d:href>`).FindAllStringSubmatch(b, -1) {
		out = append(out, m[1])
	}
	return out
}

func davMove(e *testEnv, from, to string, status int) string {
	e.t.Helper()
	return e.expect("MOVE", from, "", map[string]string{"Destination": e.ts.URL + to}, status)
}

func TestTrashDAV(t *testing.T) {
	e := newEnv(t)
	dav := "/remote.php/dav/files/alice"
	b := e.expect("GET", "/ocs/v2.php/cloud/capabilities?format=json", "", nil, 200)
	mustContain(t, b, `"undelete":true`, `"versioning":true`, `"version_deletion":true`)

	e.expect("PUT", dav+"/a.txt", "alpha", nil, 201)
	id := fileID(t, e, "alice", "a.txt")
	e.expect("DELETE", dav+"/a.txt", "", nil, 204)
	e.expect("GET", dav+"/a.txt", "", nil, 404)

	b = e.expect("PROPFIND", trashDAV, "", map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "<nc:trashbin-filename>a.txt</nc:trashbin-filename>",
		"<nc:trashbin-original-location>a.txt</nc:trashbin-original-location>",
		"<oc:fileid>"+strconv.FormatInt(id, 10)+"</oc:fileid>", "<nc:trashbin-deletion-time>")
	items := trashHrefs(t, e)
	if len(items) != 1 || !strings.HasPrefix(items[0], "a.txt.d") {
		t.Fatalf("trash: %v", items)
	}
	if got := e.expect("GET", trashDAV+"/"+items[0], "", nil, 200); got != "alpha" {
		t.Fatalf("download from trash: %q", got)
	}
	// Only restoring is a valid MOVE.
	davMove(e, trashDAV+"/"+items[0], dav+"/b.txt", 403)
	davMove(e, trashDAV+"/"+items[0], "/remote.php/dav/trashbin/alice/restore/a.txt", 201)
	if got := e.expect("GET", dav+"/a.txt", "", nil, 200); got != "alpha" {
		t.Fatalf("restored: %q", got)
	}
	if fileID(t, e, "alice", "a.txt") != id {
		t.Fatal("restored file got a new id")
	}
	if len(trashHrefs(t, e)) != 0 {
		t.Fatal("trash not empty after restore")
	}

	// A folder: browse inside it, restore it with its contents and ids;
	// a name taken meanwhile gets "(restored)".
	e.expect("MKCOL", dav+"/Docs", "", nil, 201)
	e.expect("MKCOL", dav+"/Docs/Sub", "", nil, 201)
	e.expect("PUT", dav+"/Docs/Sub/b.txt", "bravo", nil, 201)
	bid := fileID(t, e, "alice", "Docs/Sub/b.txt")
	e.expect("DELETE", dav+"/Docs", "", nil, 204)
	items = trashHrefs(t, e)
	if len(items) != 1 {
		t.Fatalf("trash: %v", items)
	}
	b = e.expect("PROPFIND", trashDAV+"/"+items[0]+"/Sub", "", map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "<nc:trashbin-original-location>Docs/Sub/b.txt</nc:trashbin-original-location>",
		"<oc:fileid>"+strconv.FormatInt(bid, 10)+"</oc:fileid>")
	if got := e.expect("GET", trashDAV+"/"+items[0]+"/Sub/b.txt", "", nil, 200); got != "bravo" {
		t.Fatalf("file inside a deleted folder: %q", got)
	}
	e.expect("DELETE", trashDAV+"/"+items[0]+"/Sub/b.txt", "", nil, 403)
	e.expect("MKCOL", dav+"/Docs", "", nil, 201)
	davMove(e, trashDAV+"/"+items[0], "/remote.php/dav/trashbin/alice/restore/Docs", 201)
	if got := e.expect("GET", dav+"/Docs%20(restored)/Sub/b.txt", "", nil, 200); got != "bravo" {
		t.Fatalf("restored folder: %q", got)
	}
	if fileID(t, e, "alice", "Docs (restored)/Sub/b.txt") != bid {
		t.Fatal("file in a restored folder got a new id")
	}

	// A file whose folder is gone is restored into a recreated folder.
	e.expect("PUT", dav+"/Docs/c.txt", "charlie", nil, 201)
	e.expect("DELETE", dav+"/Docs/c.txt", "", nil, 204)
	e.expect("DELETE", dav+"/Docs", "", nil, 204)
	for _, it := range trashHrefs(t, e) {
		if strings.HasPrefix(it, "c.txt.d") {
			davMove(e, trashDAV+"/"+it, "/remote.php/dav/trashbin/alice/restore/c.txt", 201)
		}
	}
	if got := e.expect("GET", dav+"/Docs/c.txt", "", nil, 200); got != "charlie" {
		t.Fatalf("restore into a recreated folder: %q", got)
	}

	// Overwriting by MOVE keeps the old file in the trash.
	e.expect("PUT", dav+"/new.txt", "new", nil, 201)
	davMove(e, dav+"/new.txt", dav+"/a.txt", 204)
	b = e.expect("PROPFIND", trashDAV, "", map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "<nc:trashbin-filename>a.txt</nc:trashbin-filename>")

	// Delete one item for good, then empty the trash.
	u, _ := e.s.UserByName("alice")
	items = trashHrefs(t, e)
	if len(items) != 2 {
		t.Fatalf("trash: %v", items)
	}
	e.expect("DELETE", trashDAV+"/"+items[0], "", nil, 204)
	e.expect("GET", trashDAV+"/"+items[0], "", nil, 404)
	e.expect("DELETE", trashDAV, "", nil, 204)
	if len(trashHrefs(t, e)) != 0 {
		t.Fatal("trash not emptied")
	}
	if entries, _ := os.ReadDir(e.s.trashDir(u)); len(entries) != 0 {
		t.Fatalf("trash folder not empty: %v", entries)
	}

	// Other users' trash is off limits.
	if _, err := e.s.CreateUser("bob", "bobpw", "Bob", ""); err != nil {
		t.Fatal(err)
	}
	e.as("bob", "bobpw").expect("PROPFIND", trashDAV, "", map[string]string{"Depth": "1"}, 403)
}

func TestTrashFromShareAndNotes(t *testing.T) {
	alice, bob := setupSharing(t)
	alice.expect("POST", sharesAPI+"?format=json", "path=/Holiday&shareType=0&shareWith=bob&permissions=31",
		map[string]string{"Content-Type": formHdr}, 200)
	bob.expect("DELETE", "/remote.php/dav/files/bob/Holiday/beach.txt", "", nil, 204)
	// The file goes to the owner's trash, noting who deleted it.
	b := alice.expect("PROPFIND", trashDAV, "", map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "<nc:trashbin-original-location>Holiday/beach.txt</nc:trashbin-original-location>",
		"<nc:trashbin-deleted-by-display-name>Bob B.</nc:trashbin-deleted-by-display-name>")
	b = bob.expect("PROPFIND", "/remote.php/dav/trashbin/bob/trash", "", map[string]string{"Depth": "1"}, 207)
	mustNotContain(t, b, "beach.txt")

	// Notes deleted in the Notes apps can be restored as well.
	b = alice.expect("POST", "/index.php/apps/notes/api/v1/notes", `{"title":"Shopping","content":"milk"}`,
		map[string]string{"Content-Type": "application/json"}, 200)
	id := regexp.MustCompile(`"id":(\d+)`).FindStringSubmatch(b)[1]
	alice.expect("DELETE", "/index.php/apps/notes/api/v1/notes/"+id, "", nil, 200)
	b = alice.expect("PROPFIND", trashDAV, "", map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "<nc:trashbin-original-location>Notes/Shopping.md</nc:trashbin-original-location>")
}

func TestTrashOffAndExpiry(t *testing.T) {
	e := newEnv(t)
	dav := "/remote.php/dav/files/alice"
	u, _ := e.s.UserByName("alice")
	e.expect("PUT", dav+"/old.txt", "old", nil, 201)
	e.expect("PUT", dav+"/new.txt", "new", nil, 201)
	e.expect("DELETE", dav+"/old.txt", "", nil, 204)
	e.expect("DELETE", dav+"/new.txt", "", nil, 204)
	e.s.db.Exec(`UPDATE trash SET deleted=? WHERE name='old.txt'`, time.Now().Add(-31*24*time.Hour).Unix())
	e.s.expireHistory(u)
	items := trashHrefs(t, e)
	if len(items) != 1 || !strings.HasPrefix(items[0], "new.txt") {
		t.Fatalf("after expiry: %v", items)
	}
	if entries, _ := os.ReadDir(e.s.trashDir(u)); len(entries) != 1 {
		t.Fatalf("trash folder: %v", entries)
	}
	// 0 days: deletes are final.
	if err := e.s.SetSetting("files.trash_days", "0"); err != nil {
		t.Fatal(err)
	}
	if err := e.s.SetSetting("files.trash_days", "-1"); err == nil {
		t.Fatal("negative days accepted")
	}
	b := e.expect("GET", "/ocs/v2.php/cloud/capabilities?format=json", "", nil, 200)
	mustContain(t, b, `"undelete":false`)
	e.expect("PUT", dav+"/gone.txt", "x", nil, 201)
	e.expect("DELETE", dav+"/gone.txt", "", nil, 204)
	b = e.expect("PROPFIND", trashDAV, "", map[string]string{"Depth": "1"}, 207)
	mustNotContain(t, b, "gone.txt")
}

func versionNames(t *testing.T, e *testEnv, id int64) []string {
	t.Helper()
	b := e.expect("PROPFIND", "/remote.php/dav/versions/alice/versions/"+strconv.FormatInt(id, 10), "", map[string]string{"Depth": "1"}, 207)
	var out []string
	for _, m := range regexp.MustCompile(`<d:href>[^<]*/versions/\d+/(\d+)</d:href>`).FindAllStringSubmatch(b, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestVersionsDAV(t *testing.T) {
	e := newEnv(t)
	dav := "/remote.php/dav/files/alice"
	now := time.Now().Unix()
	mt := func(t int64) map[string]string { return map[string]string{"X-OC-Mtime": strconv.FormatInt(t, 10)} }
	e.expect("PUT", dav+"/doc.txt", "one", mt(now-7200), 201)
	id := fileID(t, e, "alice", "doc.txt")
	if n := versionNames(t, e, id); len(n) != 0 {
		t.Fatalf("versions of a new file: %v", n)
	}
	e.expect("PUT", dav+"/doc.txt", "two", mt(now-3600), 204)
	e.expect("PUT", dav+"/doc.txt", "three", nil, 204)
	names := versionNames(t, e, id)
	if len(names) != 2 || names[0] != strconv.FormatInt(now-3600, 10) || names[1] != strconv.FormatInt(now-7200, 10) {
		t.Fatalf("versions: %v", names)
	}
	vdav := "/remote.php/dav/versions/alice/versions/" + strconv.FormatInt(id, 10) + "/"
	if got := e.expect("GET", vdav+names[1], "", nil, 200); got != "one" {
		t.Fatalf("old version: %q", got)
	}
	// Restoring makes the current content a version.
	e.expect("MOVE", vdav+names[1], "", map[string]string{"Destination": e.ts.URL + "/remote.php/dav/versions/alice/restore/target"}, 201)
	if got := e.expect("GET", dav+"/doc.txt", "", nil, 200); got != "one" {
		t.Fatalf("after restore: %q", got)
	}
	names = versionNames(t, e, id)
	if len(names) != 2 {
		t.Fatalf("versions after restore: %v", names)
	}
	if got := e.expect("GET", vdav+names[0], "", nil, 200); got != "three" {
		t.Fatalf("newest version after restore: %q", got)
	}
	e.expect("DELETE", vdav+names[1], "", nil, 204)
	if names = versionNames(t, e, id); len(names) != 1 {
		t.Fatalf("versions after delete: %v", names)
	}

	// Versions follow the file through renames and the trash.
	davMove(e, dav+"/doc.txt", dav+"/renamed.txt", 201)
	if len(versionNames(t, e, id)) != 1 {
		t.Fatal("versions lost on rename")
	}
	e.expect("DELETE", dav+"/renamed.txt", "", nil, 204)
	e.expect("PROPFIND", vdav, "", map[string]string{"Depth": "1"}, 404)
	u, _ := e.s.UserByName("alice")
	e.s.expireHistory(u) // must not treat versions of trashed files as orphans
	items := trashHrefs(t, e)
	davMove(e, trashDAV+"/"+items[0], "/remote.php/dav/trashbin/alice/restore/x", 201)
	if len(versionNames(t, e, id)) != 1 {
		t.Fatal("versions lost in the trash")
	}
	// Deleting for good removes them.
	e.expect("DELETE", dav+"/renamed.txt", "", nil, 204)
	e.expect("DELETE", trashDAV, "", nil, 204)
	var n int
	e.s.db.QueryRow(`SELECT COUNT(*) FROM file_versions`).Scan(&n)
	if entries, _ := os.ReadDir(e.s.versionsDir(u)); n != 0 || len(entries) != 0 {
		t.Fatalf("versions left: %d rows, %v", n, entries)
	}

	// Others only see versions of files shared with them.
	if _, err := e.s.CreateUser("bob", "bobpw", "Bob", ""); err != nil {
		t.Fatal(err)
	}
	e.expect("PUT", dav+"/private.txt", "a", nil, 201)
	e.expect("PUT", dav+"/private.txt", "b", nil, 204)
	pid := strconv.FormatInt(fileID(t, e, "alice", "private.txt"), 10)
	e.as("bob", "bobpw").expect("PROPFIND", "/remote.php/dav/versions/bob/versions/"+pid, "", map[string]string{"Depth": "1"}, 404)
	e.as("bob", "bobpw").expect("PROPFIND", "/remote.php/dav/versions/alice/versions/"+pid, "", map[string]string{"Depth": "1"}, 403)
}

func TestVersionThinning(t *testing.T) {
	if versionStep(5) != 2 || versionStep(30) != 10 || versionStep(600) != 60 || versionStep(7200) != 3600 ||
		versionStep(5*86400) != 86400 || versionStep(60*86400) != 7*86400 {
		t.Fatal("versionStep")
	}
	e := newEnv(t)
	dav := "/remote.php/dav/files/alice"
	base := time.Now().Add(-3 * 24 * time.Hour).Unix()
	// Hourly saves three days ago: only one per day is kept.
	for i := 0; i < 12; i++ {
		e.expect("PUT", dav+"/log.txt", "v"+strconv.Itoa(i), map[string]string{"X-OC-Mtime": strconv.FormatInt(base+int64(i)*3600, 10)}, map[bool]int{true: 201, false: 204}[i == 0])
	}
	e.expect("PUT", dav+"/log.txt", "now", nil, 204)
	if n := versionNames(t, e, fileID(t, e, "alice", "log.txt")); len(n) != 1 {
		t.Fatalf("thinned versions: %v", n)
	}
	// Quick saves right now are all kept for a while.
	for i := 0; i < 3; i++ {
		e.expect("PUT", dav+"/quick.txt", "q"+strconv.Itoa(i), map[string]string{"X-OC-Mtime": strconv.FormatInt(time.Now().Unix()-int64(30-i*10), 10)}, map[bool]int{true: 201, false: 204}[i == 0])
	}
	if n := versionNames(t, e, fileID(t, e, "alice", "quick.txt")); len(n) != 2 {
		t.Fatalf("recent versions: %v", n)
	}
	// Turned off: no new versions, old ones go at the next cleanup.
	e.s.SetSetting("files.version_days", "0")
	e.expect("PUT", dav+"/quick.txt", "off", nil, 204)
	u, _ := e.s.UserByName("alice")
	e.s.expireHistory(u)
	if n := versionNames(t, e, fileID(t, e, "alice", "quick.txt")); len(n) != 0 {
		t.Fatalf("versions while off: %v", n)
	}
}

func TestHistoryWithinQuota(t *testing.T) {
	e := newEnv(t)
	dav := "/remote.php/dav/files/alice"
	q := int64(1000)
	if err := e.s.UpdateUser("alice", "", "", &q); err != nil {
		t.Fatal(err)
	}
	u, _ := e.s.UserByName("alice")
	x := func(n int) string { return strings.Repeat("x", n) }
	e.expect("PUT", dav+"/a.bin", x(300), nil, 201)
	e.expect("PUT", dav+"/a.bin", x(301), nil, 204) // 301 + version 300
	e.expect("PUT", dav+"/b.bin", x(200), nil, 201)
	e.expect("DELETE", dav+"/b.bin", "", nil, 204) // trash 200: 801 in all
	if tr, v := e.s.historyBytes(u.ID); tr != 200 || v != 300 {
		t.Fatalf("history: trash %d, versions %d", tr, v)
	}
	// Trash and versions do not count as used space.
	b := e.expect("PROPFIND", dav+"/", "", map[string]string{"Depth": "0"}, 207)
	mustContain(t, b, "<d:quota-used-bytes>301</d:quota-used-bytes>")
	// New files take the space of the oldest history first (the version).
	e.expect("PUT", dav+"/c.bin", x(400), nil, 201)
	if tr, v := e.s.historyBytes(u.ID); tr != 200 || v != 0 {
		t.Fatalf("after c: trash %d, versions %d", tr, v)
	}
	e.expect("PUT", dav+"/d.bin", x(250), nil, 201)
	if tr, v := e.s.historyBytes(u.ID); tr != 0 || v != 0 {
		t.Fatalf("after d: trash %d, versions %d", tr, v)
	}
	if entries, _ := os.ReadDir(e.s.trashDir(u)); len(entries) != 0 {
		t.Fatalf("trash folder: %v", entries)
	}
}

func TestWebTrashAndVersions(t *testing.T) {
	e := newEnv(t)
	anon := e.as("", "")
	cookie, csrf := e.webLogin(t, "alice", "secret")
	dav := "/remote.php/dav/files/alice"
	now := time.Now().Unix()
	e.expect("PUT", dav+"/report.txt", "draft", map[string]string{"X-OC-Mtime": strconv.FormatInt(now-600, 10)}, 201)
	e.expect("PUT", dav+"/report.txt", "final", nil, 204)
	page := anon.expect("GET", "/index.php/apps/files/", "", cookie, 200)
	mustContain(t, page, `/index.php/apps/files/trash"`, `/index.php/apps/files/versions?path=%2Freport.txt`)

	form := map[string]string{"Content-Type": formHdr, "Cookie": cookie["Cookie"]}
	vurl := "/index.php/apps/files/versions?path=%2Freport.txt"
	page = anon.expect("GET", vurl, "", cookie, 200)
	mustContain(t, page, "Versions of “report.txt”", "10 minutes ago")
	m := regexp.MustCompile(`href="([^"]*download=(\d+))"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("no version download link")
	}
	resp, body := anon.do("GET", html.UnescapeString(m[1]), "", cookie)
	if resp.StatusCode != 200 || body != "draft" || !strings.Contains(resp.Header.Get("Content-Disposition"), "report%20%28") {
		t.Fatalf("version download: %d %q %q", resp.StatusCode, body, resp.Header.Get("Content-Disposition"))
	}
	resp, _ = anon.do("POST", vurl, "csrf="+csrf+"&action=restore&id="+m[2], form)
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "msg=Restored") {
		t.Fatalf("restore version: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if got := e.expect("GET", dav+"/report.txt", "", nil, 200); got != "draft" {
		t.Fatalf("after restoring a version: %q", got)
	}
	resp, _ = anon.do("POST", vurl, "action=restore&id="+m[2], form)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("restore without csrf: %d", resp.StatusCode)
	}

	// Delete from the file browser, then restore from the trash page.
	resp, _ = anon.do("POST", "/index.php/apps/files/", "csrf="+csrf+"&dir=/&action=delete&name=report.txt", form)
	if !strings.Contains(resp.Header.Get("Location"), "msg=Moved+to+the+trash") {
		t.Fatalf("delete: %s", resp.Header.Get("Location"))
	}
	page = anon.expect("GET", "/index.php/apps/files/trash", "", cookie, 200)
	mustContain(t, page, "report.txt", "Empty trash", "kept for 30 days")
	tid := regexp.MustCompile(`name="action" value="restore"><input type="hidden" name="id" value="(\d+)"`).FindStringSubmatch(page)[1]
	if got := anon.expect("GET", "/index.php/apps/files/trash?download="+tid, "", cookie, 200); got != "draft" {
		t.Fatalf("download from trash: %q", got)
	}
	resp, _ = anon.do("POST", "/index.php/apps/files/trash", "csrf="+csrf+"&action=restore&id="+tid, form)
	if !strings.Contains(resp.Header.Get("Location"), "msg=Restored+to+%2Freport.txt") {
		t.Fatalf("restore: %s", resp.Header.Get("Location"))
	}
	e.expect("GET", dav+"/report.txt", "", nil, 200)
	e.expect("DELETE", dav+"/report.txt", "", nil, 204)
	resp, _ = anon.do("POST", "/index.php/apps/files/trash", "csrf="+csrf+"&action=empty", form)
	if !strings.Contains(resp.Header.Get("Location"), "msg=The+trash+is+empty") {
		t.Fatalf("empty: %s", resp.Header.Get("Location"))
	}
	page = anon.expect("GET", "/index.php/apps/files/trash", "", cookie, 200)
	mustContain(t, page, "The trash is empty.")
}
