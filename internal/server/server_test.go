package server

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type testEnv struct {
	t    *testing.T
	s    *Server
	ts   *httptest.Server
	user string
	pass string
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	s, err := New(Config{DataDir: dir, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.CreateUser("alice", "secret", "Alice A.", "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return &testEnv{t: t, s: s, ts: ts, user: "alice", pass: "secret"}
}

func (e *testEnv) do(method, path string, body string, hdr map[string]string) (*http.Response, string) {
	e.t.Helper()
	var rb io.Reader
	if body != "" {
		rb = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, e.ts.URL+path, rb)
	if err != nil {
		e.t.Fatal(err)
	}
	if e.user != "" {
		req.SetBasicAuth(e.user, e.pass)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultTransport.RoundTrip(req) // no redirects
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (e *testEnv) expect(method, path, body string, hdr map[string]string, status int) string {
	e.t.Helper()
	resp, b := e.do(method, path, body, hdr)
	if resp.StatusCode != status {
		e.t.Fatalf("%s %s: got status %d, want %d\n%s", method, path, resp.StatusCode, status, b)
	}
	return b
}

func mustContain(t *testing.T, body string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(body, s) {
			t.Fatalf("response does not contain %q:\n%s", s, body)
		}
	}
}

func mustNotContain(t *testing.T, body string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if strings.Contains(body, s) {
			t.Fatalf("response unexpectedly contains %q:\n%s", s, body)
		}
	}
}

func TestStatusAndCapabilities(t *testing.T) {
	e := newEnv(t)
	b := e.expect("GET", "/status.php", "", nil, 200)
	mustContain(t, b, `"installed":true`, `"versionstring":"30.0.5"`)

	b = e.expect("GET", "/ocs/v1.php/cloud/capabilities?format=json", "", map[string]string{"OCS-APIRequest": "true"}, 200)
	var caps struct {
		OCS struct {
			Meta struct{ StatusCode int } `json:"meta"`
			Data map[string]any           `json:"data"`
		} `json:"ocs"`
	}
	if err := json.Unmarshal([]byte(b), &caps); err != nil {
		t.Fatal(err)
	}
	if caps.OCS.Meta.StatusCode != 100 {
		t.Fatalf("v1 statuscode = %d", caps.OCS.Meta.StatusCode)
	}
	mustContain(t, b, `"notes":{"api_version":["0.2","1.3"]`, `"chunking":"1.0"`)

	b = e.expect("GET", "/ocs/v2.php/cloud/capabilities", "", nil, 200)
	mustContain(t, b, "<statuscode>200</statuscode>", "<webdav-root>remote.php/webdav</webdav-root>")

	b = e.expect("GET", "/ocs/v2.php/cloud/user?format=json", "", nil, 200)
	mustContain(t, b, `"id":"alice"`, `"display-name":"Alice A."`, `"quota":{`)
	e.expect("GET", "/ocs/v1.php/cloud/users/alice?format=json", "", nil, 200)

	e.user = ""
	e.expect("GET", "/ocs/v2.php/cloud/user?format=json", "", nil, 401)
	e.user, e.pass = "alice", "wrong"
	e.expect("PROPFIND", "/remote.php/dav/files/alice/", "", nil, 401)
}

func TestLoginFlowV2(t *testing.T) {
	e := newEnv(t)
	e.user = ""
	b := e.expect("POST", "/index.php/login/v2", "", map[string]string{"User-Agent": "Mozilla/5.0 (Android) Nextcloud-android/3.30.0"}, 200)
	var start struct {
		Poll  struct{ Token, Endpoint string }
		Login string
	}
	json.Unmarshal([]byte(b), &start)
	if start.Poll.Token == "" || !strings.Contains(start.Login, "/index.php/login/v2/flow/") {
		t.Fatalf("bad start response: %s", b)
	}
	form := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	e.expect("POST", "/index.php/login/v2/poll", "token="+start.Poll.Token, form, 404)

	flowPath := strings.TrimPrefix(start.Login, e.ts.URL)
	b = e.expect("GET", flowPath, "", nil, 200)
	mustContain(t, b, "Nextcloud Android app", "<form")
	e.expect("POST", flowPath, "user=alice&password=nope", form, 401)
	b = e.expect("POST", flowPath, "user=alice&password=secret", form, 200)
	// The user has to confirm the new device; the app is not connected yet.
	mustContain(t, b, "Grant access", "Nextcloud Android app", "127.0.0.1")
	e.expect("POST", "/index.php/login/v2/poll", "token="+start.Poll.Token, form, 404)
	ch := regexp.MustCompile(`name="challenge" value="([A-Za-z0-9]+)"`).FindStringSubmatch(b)[1]
	e.expect("POST", flowPath, "challenge=wrong&grant=1", form, 401)
	b = e.expect("POST", flowPath, "challenge="+ch+"&grant=1", form, 200)
	mustContain(t, b, "Account connected")

	b = e.expect("POST", "/index.php/login/v2/poll", "token="+start.Poll.Token, form, 200)
	var res struct{ Server, LoginName, AppPassword string }
	json.Unmarshal([]byte(b), &res)
	if res.LoginName != "alice" || len(res.AppPassword) != 72 || res.Server != e.ts.URL {
		t.Fatalf("bad poll result: %s", b)
	}
	// Second poll must fail (single use).
	e.expect("POST", "/index.php/login/v2/poll", "token="+start.Poll.Token, form, 404)

	e.user, e.pass = "alice", res.AppPassword
	e.expect("PROPFIND", "/remote.php/dav/files/alice/", "", map[string]string{"Depth": "0"}, 207)
	// getapppassword is refused when already using an app password
	e.expect("GET", "/ocs/v2.php/core/getapppassword?format=json", "", nil, 403)
	// logout: delete app password
	e.expect("DELETE", "/ocs/v2.php/core/apppassword?format=json", "", nil, 200)
	e.expect("PROPFIND", "/remote.php/dav/files/alice/", "", map[string]string{"Depth": "0"}, 401)
}

func TestLoginFlowV1(t *testing.T) {
	e := newEnv(t)
	e.user = ""
	e.expect("GET", "/index.php/login/flow", "", map[string]string{"OCS-APIREQUEST": "true"}, 200)
	resp, _ := e.do("POST", "/index.php/login/flow", "user=alice&password=secret",
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	loc := resp.Header.Get("Location")
	if resp.StatusCode != 303 || !strings.HasPrefix(loc, "nc://login/server:"+e.ts.URL+"&user:alice&password:") {
		t.Fatalf("unexpected redirect %d %q", resp.StatusCode, loc)
	}
}

var fileIDRe = regexp.MustCompile(`<oc:fileid>(\d+)</oc:fileid>`)

const propfindBody = `<?xml version="1.0"?><d:propfind xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns" xmlns:nc="http://nextcloud.org/ns">
<d:prop><d:getlastmodified/><d:getetag/><d:getcontenttype/><d:resourcetype/><oc:fileid/><oc:id/><oc:permissions/>
<oc:size/><d:getcontentlength/><nc:has-preview/><oc:favorite/><oc:share-types/><nc:mount-type/><nc:is-encrypted/>
<d:quota-available-bytes/><d:quota-used-bytes/><nc:unknown-prop/></d:prop></d:propfind>`

func TestFiles(t *testing.T) {
	e := newEnv(t)
	dav := "/remote.php/dav/files/alice"

	e.expect("MKCOL", dav+"/Photos", "", nil, 201)
	e.expect("MKCOL", dav+"/Photos", "", nil, 405)
	e.expect("MKCOL", dav+"/a/b", "", nil, 409)
	resp, _ := e.do("PUT", dav+"/Photos/hello world.txt", "hello", map[string]string{"X-OC-Mtime": "1600000000"})
	if resp.StatusCode != 201 || resp.Header.Get("X-OC-MTime") != "accepted" || resp.Header.Get("OC-FileId") == "" {
		t.Fatalf("PUT: %d %v", resp.StatusCode, resp.Header)
	}
	e.expect("PUT", dav+"/Photos/hello world.txt", "hello again", map[string]string{"X-OC-Mtime": "1600000000"}, 204)
	e.expect("PUT", dav+"/missing/x.txt", "x", nil, 409)

	b := e.expect("PROPFIND", dav+"/", propfindBody, map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, `xmlns:d="DAV:"`, "<d:href>/remote.php/dav/files/alice/</d:href>",
		"<d:href>/remote.php/dav/files/alice/Photos/</d:href>", "<d:collection/>",
		"<oc:permissions>RGDNVCK</oc:permissions>", "<oc:size>11</oc:size>", "<nc:unknown-prop/>",
		"HTTP/1.1 404 Not Found", "<d:quota-available-bytes>-3</d:quota-available-bytes>")

	b = e.expect("PROPFIND", dav+"/Photos", propfindBody, map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "/remote.php/dav/files/alice/Photos/hello%20world.txt", "<d:getcontentlength>11</d:getcontentlength>",
		"<d:getcontenttype>text/plain</d:getcontenttype>", "<oc:permissions>RGDNVW</oc:permissions>",
		"Sun, 13 Sep 2020 12:26:40 GMT")
	ids := fileIDRe.FindAllStringSubmatch(b, -1)
	fileID := ids[len(ids)-1][1]

	// GET with range
	resp, body := e.do("GET", dav+"/Photos/hello%20world.txt", "", map[string]string{"Range": "bytes=6-"})
	if resp.StatusCode != 206 || body != "again" {
		t.Fatalf("range GET: %d %q", resp.StatusCode, body)
	}
	if b := e.expect("GET", "/remote.php/webdav/Photos/hello%20world.txt", "", nil, 200); b != "hello again" {
		t.Fatalf("legacy webdav GET: %q", b)
	}

	// MOVE keeps the file id
	e.expect("MOVE", dav+"/Photos/hello%20world.txt", "", map[string]string{"Destination": e.ts.URL + dav + "/Renamed.txt"}, 201)
	b = e.expect("PROPFIND", dav+"/Renamed.txt", propfindBody, map[string]string{"Depth": "0"}, 207)
	mustContain(t, b, "<oc:fileid>"+fileID+"</oc:fileid>")
	e.expect("GET", dav+"/Photos/hello%20world.txt", "", nil, 404)

	// Move a folder with content, ids of children survive
	e.expect("MOVE", dav+"/Renamed.txt", "", map[string]string{"Destination": e.ts.URL + dav + "/Photos/r.txt"}, 201)
	e.expect("MOVE", dav+"/Photos", "", map[string]string{"Destination": e.ts.URL + dav + "/Pics"}, 201)
	b = e.expect("PROPFIND", dav+"/Pics/r.txt", propfindBody, map[string]string{"Depth": "0"}, 207)
	mustContain(t, b, "<oc:fileid>"+fileID+"</oc:fileid>")
	e.expect("MOVE", dav+"/Pics", "", map[string]string{"Destination": e.ts.URL + dav + "/Pics/sub"}, 409)

	// COPY and overwrite rules
	e.expect("COPY", dav+"/Pics", "", map[string]string{"Destination": e.ts.URL + dav + "/Pics2"}, 201)
	if b := e.expect("GET", dav+"/Pics2/r.txt", "", nil, 200); b != "hello again" {
		t.Fatalf("copied content: %q", b)
	}
	e.expect("COPY", dav+"/Pics/r.txt", "", map[string]string{"Destination": e.ts.URL + dav + "/Pics2/r.txt", "Overwrite": "F"}, 412)
	e.expect("COPY", dav+"/Pics/r.txt", "", map[string]string{"Destination": e.ts.URL + dav + "/Pics2/r.txt"}, 204)

	// Favorites
	e.expect("PROPPATCH", dav+"/Pics/r.txt", `<?xml version="1.0"?><d:propertyupdate xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:set><d:prop><oc:favorite>1</oc:favorite></d:prop></d:set></d:propertyupdate>`, nil, 207)
	b = e.expect("REPORT", dav+"/", `<?xml version="1.0"?><oc:filter-files xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:prop><oc:fileid/><oc:favorite/></d:prop><oc:filter-rules><oc:favorite>1</oc:favorite></oc:filter-rules></oc:filter-files>`, nil, 207)
	mustContain(t, b, "/remote.php/dav/files/alice/Pics/r.txt", "<oc:favorite>1</oc:favorite>")
	mustNotContain(t, b, "Pics2")

	// DELETE
	e.expect("DELETE", dav+"/Pics2", "", nil, 204)
	e.expect("DELETE", dav+"/Pics2", "", nil, 404)
	e.expect("DELETE", dav+"/", "", nil, 403)

	// Path traversal stays inside the user's folder
	e.expect("GET", dav+"/../../../../etc/passwd", "", nil, 404)
	// Other users' files are off limits
	e.expect("PROPFIND", "/remote.php/dav/files/bob/", "", nil, 403)
}

func TestEtagPropagationAndExternalChanges(t *testing.T) {
	e := newEnv(t)
	dav := "/remote.php/dav/files/alice"
	etagRe := regexp.MustCompile(`<d:getetag>&quot;([0-9a-f]+)&quot;</d:getetag>`)
	rootEtag := func() string {
		b := e.expect("PROPFIND", dav+"/", "", map[string]string{"Depth": "0"}, 207)
		return etagRe.FindStringSubmatch(b)[1]
	}
	e.expect("MKCOL", dav+"/A", "", nil, 201)
	e.expect("MKCOL", dav+"/A/B", "", nil, 201)
	before := rootEtag()
	e.expect("PUT", dav+"/A/B/f.txt", "x", nil, 201)
	if rootEtag() == before {
		t.Fatal("root etag did not change after upload in sub folder")
	}

	// A file created directly on disk shows up on listing.
	u, _ := e.s.UserByName("alice")
	os.WriteFile(filepath.Join(e.s.filesRoot(u), "A", "external.txt"), []byte("ext"), 0o644)
	before = rootEtag()
	b := e.expect("PROPFIND", dav+"/A", "", map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "/A/external.txt")
	if rootEtag() == before {
		t.Fatal("root etag did not change after external change was detected")
	}
	os.Remove(filepath.Join(e.s.filesRoot(u), "A", "external.txt"))
	b = e.expect("PROPFIND", dav+"/A", "", map[string]string{"Depth": "1"}, 207)
	mustNotContain(t, b, "external.txt")
}

func TestChunkedUpload(t *testing.T) {
	e := newEnv(t)
	up := "/remote.php/dav/uploads/alice/web-file-upload-123"
	dest := e.ts.URL + "/remote.php/dav/files/alice/big.bin"
	e.expect("MKCOL", up, "", map[string]string{"Destination": dest}, 201)
	e.expect("PUT", up+"/00002", "world", nil, 201)
	e.expect("PUT", up+"/00001", "hello ", nil, 201)
	e.expect("PUT", up+"/00010", "!", nil, 201)
	b := e.expect("PROPFIND", up, "", map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, up+"/00001", "<d:getcontentlength>6</d:getcontentlength>")
	e.expect("MOVE", up+"/.file", "", map[string]string{"Destination": dest, "OC-Total-Length": "999"}, 400)
	resp, _ := e.do("MOVE", up+"/.file", "", map[string]string{"Destination": dest, "OC-Total-Length": "12", "X-OC-Mtime": "1700000000"})
	if resp.StatusCode != 201 || resp.Header.Get("OC-FileId") == "" {
		t.Fatalf("assemble: %d", resp.StatusCode)
	}
	if b := e.expect("GET", "/remote.php/dav/files/alice/big.bin", "", nil, 200); b != "hello world!" {
		t.Fatalf("assembled: %q", b)
	}
	e.expect("PROPFIND", up, "", nil, 404)
}

func TestSearch(t *testing.T) {
	e := newEnv(t)
	dav := "/remote.php/dav/files/alice"
	e.expect("MKCOL", dav+"/Media", "", nil, 201)
	e.expect("PUT", dav+"/Media/a.jpg", "jpg", map[string]string{"X-OC-Mtime": "1700000000"}, 201)
	e.expect("PUT", dav+"/Media/b.mp4", "mp4", map[string]string{"X-OC-Mtime": "1700000100"}, 201)
	e.expect("PUT", dav+"/Media/c.txt", "txt", nil, 201)
	body := `<?xml version="1.0" encoding="UTF-8"?>
<d:searchrequest xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns" xmlns:nc="http://nextcloud.org/ns">
<d:basicsearch><d:select><d:prop><d:displayname/><d:getcontenttype/><oc:fileid/></d:prop></d:select>
<d:from><d:scope><d:href>/files/alice/Media</d:href><d:depth>infinity</d:depth></d:scope></d:from>
<d:where><d:and><d:or>
<d:like><d:prop><d:getcontenttype/></d:prop><d:literal>image/%</d:literal></d:like>
<d:like><d:prop><d:getcontenttype/></d:prop><d:literal>video/%</d:literal></d:like>
</d:or><d:gt><d:prop><d:getlastmodified/></d:prop><d:literal>1600000000</d:literal></d:gt></d:and></d:where>
<d:orderby><d:order><d:prop><d:getlastmodified/></d:prop><d:descending/></d:order></d:orderby>
<d:limit><d:nresults>10</d:nresults></d:limit></d:basicsearch></d:searchrequest>`
	b := e.expect("SEARCH", "/remote.php/dav/", body, map[string]string{"Content-Type": "text/xml"}, 207)
	mustContain(t, b, "Media/a.jpg", "Media/b.mp4")
	mustNotContain(t, b, "c.txt")
	if strings.Index(b, "b.mp4") > strings.Index(b, "a.jpg") {
		t.Fatal("results not ordered by mtime descending")
	}

	b = e.expect("GET", "/ocs/v2.php/search/providers/files/search?term=b.mp&format=json", "", nil, 200)
	mustContain(t, b, `"title":"b.mp4"`)
}

func TestPreview(t *testing.T) {
	e := newEnv(t)
	img := image.NewRGBA(image.Rect(0, 0, 400, 200))
	for x := 0; x < 400; x++ {
		for y := 0; y < 200; y++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 100, 255})
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	resp, _ := e.do("PUT", "/remote.php/dav/files/alice/pic.png", buf.String(), nil)
	id := strings.TrimLeft(strings.TrimSuffix(resp.Header.Get("OC-FileId"), e.s.instanceID), "0")

	resp, b := e.do("GET", "/index.php/core/preview?fileId="+id+"&x=64&y=64&a=1", "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("preview status %d: %s", resp.StatusCode, b)
	}
	p, err := png.Decode(strings.NewReader(b))
	if err != nil || p.Bounds().Dx() != 64 || p.Bounds().Dy() != 32 {
		t.Fatalf("preview size: %v %v", p.Bounds(), err)
	}
	resp, b = e.do("GET", "/index.php/core/preview.png?file=/pic.png&x=50&y=50&a=0", "", nil)
	p, err = png.Decode(strings.NewReader(b))
	if resp.StatusCode != 200 || err != nil || p.Bounds().Dx() != 50 || p.Bounds().Dy() != 50 {
		t.Fatalf("cropped preview: %d %v", resp.StatusCode, err)
	}
	e.expect("PUT", "/remote.php/dav/files/alice/x.txt", "x", nil, 201)
	e.expect("GET", "/index.php/core/preview.png?file=/x.txt&x=50&y=50", "", nil, 404)
	e.expect("GET", "/index.php/avatar/alice/64", "", nil, 200)
}

func TestNotes(t *testing.T) {
	e := newEnv(t)
	api := "/index.php/apps/notes/api/v1"
	jsonHdr := map[string]string{"Content-Type": "application/json"}

	if b := e.expect("GET", api+"/notes", "", nil, 200); strings.TrimSpace(b) != "[]" {
		t.Fatalf("expected empty list, got %s", b)
	}
	b := e.expect("POST", api+"/notes", `{"title":"Shopping","content":"# Shopping\n- milk","category":"Home","favorite":true}`, jsonHdr, 200)
	var n map[string]any
	json.Unmarshal([]byte(b), &n)
	id := int64(n["id"].(float64))
	if n["title"] != "Shopping" || n["category"] != "Home" || n["favorite"] != true {
		t.Fatalf("created note: %s", b)
	}
	etag := n["etag"].(string)
	idStr := jsonNumber(id)

	// The note is a normal file in Notes/Home
	if c := e.expect("GET", "/remote.php/dav/files/alice/Notes/Home/Shopping.md", "", nil, 200); c != "# Shopping\n- milk" {
		t.Fatalf("note file content %q", c)
	}

	// Title derived from content
	b = e.expect("POST", api+"/notes", `{"content":"Ideas for the weekend\nmore"}`, jsonHdr, 200)
	mustContain(t, b, `"title":"Ideas for the weekend"`, `"category":""`)

	// Update with a stale etag fails
	e.expect("PUT", api+"/notes/"+idStr, `{"content":"x"}`, map[string]string{"Content-Type": "application/json", "If-Match": `"stale"`}, 412)
	b = e.expect("PUT", api+"/notes/"+idStr, `{"content":"# Groceries\n- eggs","title":"Groceries","category":"Errands"}`,
		map[string]string{"Content-Type": "application/json", "If-Match": `"` + etag + `"`}, 200)
	mustContain(t, b, `"title":"Groceries"`, `"category":"Errands"`, `"id":`+idStr)
	e.expect("GET", "/remote.php/dav/files/alice/Notes/Errands/Groceries.md", "", nil, 200)
	e.expect("GET", "/remote.php/dav/files/alice/Notes/Home/Shopping.md", "", nil, 404)

	// List with exclude and pruneBefore
	resp, b := e.do("GET", api+"/notes?exclude=content", "", nil)
	if resp.StatusCode != 200 || resp.Header.Get("ETag") == "" {
		t.Fatalf("list: %d", resp.StatusCode)
	}
	mustNotContain(t, b, `"content"`)
	listEtag := resp.Header.Get("ETag")
	e.expect("GET", api+"/notes?exclude=content", "", map[string]string{"If-None-Match": listEtag}, 304)
	b = e.expect("GET", api+"/notes?pruneBefore="+jsonNumber(time.Now().Add(time.Hour).Unix()), "", nil, 200)
	mustNotContain(t, b, `"title"`)

	// Chunked listing
	resp, b = e.do("GET", api+"/notes?chunkSize=1", "", nil)
	if resp.Header.Get("X-Notes-Chunk-Cursor") == "" || strings.Count(b, `"title"`) != 1 {
		t.Fatalf("chunked list: %v %s", resp.Header, b)
	}

	// A file created via WebDAV shows up as a note
	e.expect("PUT", "/remote.php/dav/files/alice/Notes/From%20files.md", "hi", nil, 201)
	b = e.expect("GET", api+"/notes", "", nil, 200)
	mustContain(t, b, `"title":"From files"`)

	e.expect("DELETE", api+"/notes/"+idStr, "", nil, 200)
	e.expect("GET", api+"/notes/"+idStr, "", nil, 404)

	b = e.expect("GET", api+"/settings", "", nil, 200)
	mustContain(t, b, `"notesPath":"Notes"`, `"fileSuffix":".md"`)
}

func jsonNumber(n int64) string { b, _ := json.Marshal(n); return string(b) }

const testEvent = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:test\r\nBEGIN:VTIMEZONE\r\nTZID:Europe/Berlin\r\nEND:VTIMEZONE\r\n" +
	"BEGIN:VEVENT\r\nUID:ev1@test\r\nDTSTAMP:20260101T000000Z\r\nDTSTART;TZID=Europe/Berlin:20261105T100000\r\n" +
	"DTEND;TZID=Europe/Berlin:20261105T110000\r\nSUMMARY:Dentist\r\nBEGIN:VALARM\r\nTRIGGER:-PT15M\r\nACTION:DISPLAY\r\nEND:VALARM\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"

const testRecurring = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:ev2@test\r\nDTSTART;VALUE=DATE:20200101\r\n" +
	"RRULE:FREQ=YEARLY\r\nSUMMARY:New year\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"

const testTodo = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VTODO\r\nUID:todo1@test\r\nSUMMARY:Pay bills\r\nEND:VTODO\r\nEND:VCALENDAR\r\n"

func TestCalDAV(t *testing.T) {
	e := newEnv(t)
	// Discovery
	resp, _ := e.do("PROPFIND", "/.well-known/caldav", "", nil)
	if resp.StatusCode != 301 || resp.Header.Get("Location") != "/remote.php/dav/" {
		t.Fatalf("well-known: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	b := e.expect("PROPFIND", "/remote.php/dav/", `<d:propfind xmlns:d="DAV:"><d:prop><d:current-user-principal/></d:prop></d:propfind>`, map[string]string{"Depth": "0"}, 207)
	mustContain(t, b, "<d:current-user-principal><d:href>/remote.php/dav/principals/users/alice/</d:href></d:current-user-principal>")
	b = e.expect("PROPFIND", "/remote.php/dav/principals/users/alice/", `<d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:card="urn:ietf:params:xml:ns:carddav"><d:prop><c:calendar-home-set/><card:addressbook-home-set/><d:displayname/><c:calendar-user-address-set/></d:prop></d:propfind>`, map[string]string{"Depth": "0"}, 207)
	mustContain(t, b, "<cal:calendar-home-set><d:href>/remote.php/dav/calendars/alice/</d:href>",
		"<card:addressbook-home-set><d:href>/remote.php/dav/addressbooks/users/alice/</d:href>", "mailto:alice@example.com")

	home := "/remote.php/dav/calendars/alice/"
	b = e.expect("PROPFIND", home, `<d:propfind xmlns:d="DAV:" xmlns:cs="http://calendarserver.org/ns/" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:a="http://apple.com/ns/ical/"><d:prop><d:resourcetype/><d:displayname/><cs:getctag/><c:supported-calendar-component-set/><a:calendar-color/><d:current-user-privilege-set/><d:sync-token/></d:prop></d:propfind>`, map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, home+"personal/", "<cal:calendar/>", `<cal:comp name="VEVENT"/>`, "<d:displayname>Personal</d:displayname>",
		"<x1:calendar-color>#0082c9</x1:calendar-color>", "<d:write/>", "http://sabre.io/ns/sync/1")

	cal := home + "personal/"
	resp, _ = e.do("PUT", cal+"ev1.ics", testEvent, map[string]string{"Content-Type": "text/calendar", "If-None-Match": "*"})
	if resp.StatusCode != 201 || resp.Header.Get("ETag") == "" {
		t.Fatalf("PUT event: %d", resp.StatusCode)
	}
	etag1 := resp.Header.Get("ETag")
	e.expect("PUT", cal+"ev1.ics", testEvent, map[string]string{"If-None-Match": "*"}, 412)
	e.expect("PUT", cal+"ev2.ics", testRecurring, nil, 201)
	e.expect("PUT", cal+"todo1.ics", testTodo, nil, 201)
	e.expect("PUT", cal+"bad.ics", "garbage", nil, 415)

	if b := e.expect("GET", cal+"ev1.ics", "", nil, 200); b != testEvent {
		t.Fatal("GET returned different data")
	}

	query := func(comp, start, end string) string {
		return `<c:calendar-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><d:getetag/><c:calendar-data/></d:prop>` +
			`<c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="` + comp + `"><c:time-range start="` + start + `" end="` + end + `"/>` +
			`</c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`
	}
	b = e.expect("REPORT", cal, query("VEVENT", "20261101T000000Z", "20261201T000000Z"), map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "ev1.ics", "ev2.ics", "SUMMARY:Dentist") // recurring event matches every range
	mustNotContain(t, b, "todo1.ics")
	b = e.expect("REPORT", cal, query("VEVENT", "20261106T000000Z", "20261201T000000Z"), map[string]string{"Depth": "1"}, 207)
	mustNotContain(t, b, "ev1.ics")
	mustContain(t, b, "ev2.ics")
	b = e.expect("REPORT", cal, query("VTODO", "20261106T000000Z", "20261201T000000Z"), map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "todo1.ics")

	// multiget
	b = e.expect("REPORT", cal, `<c:calendar-multiget xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><d:getetag/><c:calendar-data/></d:prop><d:href>`+cal+`ev1.ics</d:href><d:href>`+cal+`nope.ics</d:href></c:calendar-multiget>`, nil, 207)
	mustContain(t, b, "SUMMARY:Dentist", "HTTP/1.1 404 Not Found")

	// sync-collection
	syncReq := func(token string) string {
		return `<d:sync-collection xmlns:d="DAV:"><d:sync-token>` + token + `</d:sync-token><d:sync-level>1</d:sync-level><d:prop><d:getetag/></d:prop></d:sync-collection>`
	}
	b = e.expect("REPORT", cal, syncReq(""), nil, 207)
	mustContain(t, b, "ev1.ics", "ev2.ics", "todo1.ics", "<d:sync-token>http://sabre.io/ns/sync/4</d:sync-token>")
	e.expect("DELETE", cal+"ev2.ics", "", map[string]string{"If-Match": `"wrong"`}, 412)
	e.expect("DELETE", cal+"ev2.ics", "", nil, 204)
	changed := strings.Replace(testEvent, "Dentist", "Dentist (moved)", 1)
	e.expect("PUT", cal+"ev1.ics", changed, map[string]string{"If-Match": etag1}, 204)
	b = e.expect("REPORT", cal, syncReq("http://sabre.io/ns/sync/4"), nil, 207)
	mustContain(t, b, "ev1.ics", "ev2.ics", "HTTP/1.1 404 Not Found", "sync/6")
	mustNotContain(t, b, "todo1.ics")
	e.expect("REPORT", cal, syncReq("http://sabre.io/ns/sync/99"), nil, 403)

	// MKCALENDAR, PROPPATCH, DELETE
	e.expect("MKCALENDAR", home+"work/", `<c:mkcalendar xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:a="http://apple.com/ns/ical/"><d:set><d:prop><d:displayname>Work</d:displayname><a:calendar-color>#ff0000</a:calendar-color><c:supported-calendar-component-set><c:comp name="VEVENT"/></c:supported-calendar-component-set></d:prop></d:set></c:mkcalendar>`, nil, 201)
	e.expect("PROPPATCH", home+"work/", `<d:propertyupdate xmlns:d="DAV:"><d:set><d:prop><d:displayname>Office</d:displayname></d:prop></d:set></d:propertyupdate>`, nil, 207)
	b = e.expect("PROPFIND", home+"work/", "", map[string]string{"Depth": "0"}, 207)
	mustContain(t, b, "<d:displayname>Office</d:displayname>", "#ff0000")
	mustNotContain(t, b, "VTODO")
	e.expect("DELETE", home+"work/", "", nil, 204)
	e.expect("PROPFIND", home+"work/", "", map[string]string{"Depth": "0"}, 404)

	// whole calendar export
	b = e.expect("GET", cal, "", nil, 200)
	mustContain(t, b, "BEGIN:VCALENDAR", "Dentist (moved)", "Pay bills")
}

const testCard = "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:card-1\r\nFN:Bob Builder\r\nN:Builder;Bob;;;\r\nitem1.EMAIL;TYPE=INTERNET:bob@example.com\r\nEND:VCARD\r\n"

func TestCardDAV(t *testing.T) {
	e := newEnv(t)
	home := "/remote.php/dav/addressbooks/users/alice/"
	b := e.expect("PROPFIND", home, "", map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, home+"contacts/", "<card:addressbook/>")
	ab := home + "contacts/"
	e.expect("PUT", ab+"card-1.vcf", testCard, map[string]string{"Content-Type": "text/vcard"}, 201)
	e.expect("PUT", ab+"x.vcf", "BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n", nil, 415)
	b = e.expect("REPORT", ab, `<card:addressbook-multiget xmlns:d="DAV:" xmlns:card="urn:ietf:params:xml:ns:carddav"><d:prop><d:getetag/><card:address-data/></d:prop><d:href>`+ab+`card-1.vcf</d:href></card:addressbook-multiget>`, nil, 207)
	mustContain(t, b, "FN:Bob Builder")
	b = e.expect("REPORT", ab, `<card:addressbook-query xmlns:d="DAV:" xmlns:card="urn:ietf:params:xml:ns:carddav"><d:prop><d:getetag/></d:prop></card:addressbook-query>`, nil, 207)
	mustContain(t, b, "card-1.vcf")
	b = e.expect("PROPFIND", ab, `<d:propfind xmlns:d="DAV:"><d:prop><d:getetag/><d:getcontenttype/></d:prop></d:propfind>`, map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "card-1.vcf", "text/vcard")
	// create a second address book with extended MKCOL
	e.expect("MKCOL", home+"family/", `<d:mkcol xmlns:d="DAV:" xmlns:card="urn:ietf:params:xml:ns:carddav"><d:set><d:prop><d:resourcetype><d:collection/><card:addressbook/></d:resourcetype><d:displayname>Family</d:displayname></d:prop></d:set></d:mkcol>`, nil, 201)
	b = e.expect("PROPFIND", home, "", map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "<d:displayname>Family</d:displayname>")
}

func TestUnknownRoutes(t *testing.T) {
	e := newEnv(t)
	b := e.expect("GET", "/ocs/v2.php/apps/doesnotexist/api/v1/foo?format=json", "", nil, 404)
	mustContain(t, b, `"statuscode":998`)
	b = e.expect("GET", "/ocs/v2.php/apps/files_sharing/api/v1/shares?format=json", "", nil, 200)
	mustContain(t, b, `"data":[]`)
	e.expect("GET", "/ocs/v2.php/apps/files_sharing/api/v1/shares?format=json&path=/x", "", nil, 404)
	u, _ := url.Parse(e.ts.URL)
	_ = u
}

// The Android app checks the account's root folder with HEAD after login
// (ExistenceCheckRemoteOperation) and only accepts 200.
func TestHeadOnFolders(t *testing.T) {
	e := newEnv(t)
	resp, _ := e.do("HEAD", "/remote.php/dav/files/alice/", "", nil)
	if resp.StatusCode != 200 || resp.Header.Get("OC-FileId") == "" {
		t.Fatalf("HEAD root folder: %d", resp.StatusCode)
	}
	e.expect("MKCOL", "/remote.php/dav/files/alice/Sub", "", nil, 201)
	for _, p := range []string{"/remote.php/dav/files/alice/Sub", "/remote.php/webdav/", "/remote.php/dav/",
		"/remote.php/dav/calendars/alice/", "/remote.php/dav/principals/users/alice/"} {
		e.expect("HEAD", p, "", nil, 200)
	}
	e.expect("HEAD", "/remote.php/dav/files/alice/missing", "", nil, 404)
	// Anonymous HEAD is used to detect the auth method: must be 401 + Basic.
	resp, _ = e.as("", "").do("HEAD", "/remote.php/dav", "", nil)
	if resp.StatusCode != 401 || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "Basic") {
		t.Fatalf("anonymous HEAD: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
}

// The Android app refuses to run operations (e.g. creating albums) when
// /index.php/204 doesn't answer with an empty 204.
func TestConnectivityCheck(t *testing.T) {
	e := newEnv(t)
	for _, u := range []*testEnv{e, e.as("", "")} {
		resp, body := u.do("GET", "/index.php/204", "", nil)
		if resp.StatusCode != 204 || body != "" {
			t.Fatalf("connectivity check: %d %q", resp.StatusCode, body)
		}
	}
}
