package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func (e *testEnv) as(user, pass string) *testEnv {
	c := *e
	c.user, c.pass = user, pass
	return &c
}

const formHdr = "application/x-www-form-urlencoded"

type ocsShare struct {
	ID          int64  `json:"id"`
	ShareType   int    `json:"share_type"`
	Permissions int    `json:"permissions"`
	Path        string `json:"path"`
	URL         string `json:"url"`
	Token       string `json:"token"`
	ShareWith   string `json:"share_with"`
	FileTarget  string `json:"file_target"`
	ItemType    string `json:"item_type"`
	Expiration  string `json:"expiration"`
	Password    string `json:"password"`
	Note        string `json:"note"`
}

func decodeOCS(t *testing.T, body string, v any) {
	t.Helper()
	var env struct {
		OCS struct {
			Meta struct {
				StatusCode int `json:"statuscode"`
			} `json:"meta"`
			Data json.RawMessage `json:"data"`
		} `json:"ocs"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("bad OCS JSON: %v\n%s", err, body)
	}
	if err := json.Unmarshal(env.OCS.Data, v); err != nil {
		t.Fatalf("bad OCS data: %v\n%s", err, body)
	}
}

const sharesAPI = "/ocs/v2.php/apps/files_sharing/api/v1/shares"

func setupSharing(t *testing.T) (*testEnv, *testEnv) {
	e := newEnv(t)
	if _, err := e.s.CreateUser("bob", "bobpw", "Bob B.", "bob@example.com"); err != nil {
		t.Fatal(err)
	}
	dav := "/remote.php/dav/files/alice"
	e.expect("MKCOL", dav+"/Holiday", "", nil, 201)
	e.expect("PUT", dav+"/Holiday/beach.txt", "sand", nil, 201)
	return e, e.as("bob", "bobpw")
}

func TestCapabilitiesSharing(t *testing.T) {
	e := newEnv(t)
	b := e.expect("GET", "/ocs/v2.php/cloud/capabilities?format=json", "", nil, 200)
	mustContain(t, b, `"api_enabled":true`, `"resharing":false`, `"notes_path":"Notes"`, `"send_mail":false`)
}

func TestUserShare(t *testing.T) {
	alice, bob := setupSharing(t)

	// Sharee search: the Android app requires all these keys.
	b := alice.expect("GET", "/ocs/v2.php/apps/files_sharing/api/v1/sharees?format=json&itemType=file&search=bo&page=1&perPage=50&lookup=false", "", nil, 200)
	var sharees map[string]any
	decodeOCS(t, b, &sharees)
	exact := sharees["exact"].(map[string]any)
	for _, k := range []string{"users", "groups", "remotes", "remote_groups", "emails"} {
		if _, ok := exact[k]; !ok {
			t.Fatalf("exact.%s missing: %s", k, b)
		}
		if _, ok := sharees[k]; !ok && k != "emails" {
			t.Fatalf("%s missing: %s", k, b)
		}
	}
	mustContain(t, b, `"shareWith":"bob"`, `"label":"Bob B."`)
	mustNotContain(t, b, `"shareWith":"alice"`)

	// Bob has a folder with the same name, so the mount gets a suffix.
	bob.expect("MKCOL", "/remote.php/dav/files/bob/Holiday", "", nil, 201)

	// Create the share like the Android app does (form encoded, XML response).
	b = alice.expect("POST", sharesAPI, "path=%2FHoliday&shareType=0&shareWith=bob&permissions=1", map[string]string{"Content-Type": formHdr}, 200)
	mustContain(t, b, "<statuscode>200</statuscode>", "<share_type>0</share_type>", "<share_with>bob</share_with>",
		"<item_type>folder</item_type>", "<file_target>/Holiday (2)</file_target>")
	id := regexp.MustCompile(`<id>(\d+)</id>`).FindStringSubmatch(b)[1]

	// Sharing twice fails.
	alice.expect("POST", sharesAPI+"?format=json", "path=/Holiday&shareType=0&shareWith=bob", map[string]string{"Content-Type": formHdr}, 403)

	// Owner sees the share on the file and share-types / R permission in PROPFIND.
	b = alice.expect("GET", sharesAPI+"?format=json&path=/Holiday&reshares=true&subfiles=false", "", nil, 200)
	var list []ocsShare
	decodeOCS(t, b, &list)
	if len(list) != 1 || list[0].ShareWith != "bob" || list[0].Permissions != 1 {
		t.Fatalf("shares for file: %s", b)
	}
	b = alice.expect("PROPFIND", "/remote.php/dav/files/alice/", `<d:propfind xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns" xmlns:nc="http://nextcloud.org/ns"><d:prop><oc:permissions/><oc:share-types/><nc:sharees/></d:prop></d:propfind>`, map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "<oc:share-type>0</oc:share-type>", "<nc:id>bob</nc:id>", "<oc:permissions>RGDNVCK</oc:permissions>")

	// Bob sees the mount in his root with shared, read-only permissions.
	dav := "/remote.php/dav/files/bob"
	b = bob.expect("PROPFIND", dav+"/", `<d:propfind xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns" xmlns:nc="http://nextcloud.org/ns"><d:prop><oc:permissions/><oc:owner-id/><nc:mount-type/><oc:fileid/></d:prop></d:propfind>`, map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, dav+"/Holiday%20%282%29/", "<oc:permissions>SMGDNV</oc:permissions>", "<oc:owner-id>alice</oc:owner-id>", "<nc:mount-type>shared</nc:mount-type>")
	b = bob.expect("PROPFIND", dav+"/Holiday%20(2)", `<d:propfind xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:prop><oc:permissions/></d:prop></d:propfind>`, map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, dav+"/Holiday%20%282%29/beach.txt", "<oc:permissions>SG</oc:permissions>")
	if c := bob.expect("GET", dav+"/Holiday%20(2)/beach.txt", "", nil, 200); c != "sand" {
		t.Fatalf("shared content: %q", c)
	}

	// Read-only: no upload, delete or rename inside.
	bob.expect("PUT", dav+"/Holiday%20(2)/new.txt", "x", nil, 403)
	bob.expect("DELETE", dav+"/Holiday%20(2)/beach.txt", "", nil, 403)
	bob.expect("MKCOL", dav+"/Holiday%20(2)/sub", "", nil, 403)

	// Shared with me list, as the Android "Shared" view requests it (XML).
	b = bob.expect("GET", sharesAPI+"?shared_with_me=true", "", nil, 200)
	mustContain(t, b, "<path>/Holiday (2)</path>", "<uid_owner>alice</uid_owner>")

	// Upgrade to edit permissions (JSON body like the Android app's PUT).
	alice.expect("PUT", sharesAPI+"/"+id+"?format=json", `{"permissions":"15"}`, map[string]string{"Content-Type": "application/json"}, 200)
	rootEtag := func() string {
		b := bob.expect("PROPFIND", dav+"/", "", map[string]string{"Depth": "0"}, 207)
		return regexp.MustCompile(`<d:getetag>([^<]+)</d:getetag>`).FindStringSubmatch(b)[1]
	}
	before := rootEtag()
	bob.expect("PUT", dav+"/Holiday%20(2)/from-bob.txt", "hi", nil, 201)
	if c := alice.expect("GET", "/remote.php/dav/files/alice/Holiday/from-bob.txt", "", nil, 200); c != "hi" {
		t.Fatalf("alice sees %q", c)
	}
	// A change by the owner propagates to the recipient's root etag.
	before = rootEtag()
	alice.expect("PUT", "/remote.php/dav/files/alice/Holiday/beach.txt", "more sand", nil, 204)
	if rootEtag() == before {
		t.Fatal("recipient root etag did not change after owner edit")
	}

	// Preview / file id lookups work for the recipient.
	b = bob.expect("PROPFIND", dav+"/Holiday%20(2)/beach.txt", `<d:propfind xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:prop><oc:fileid/></d:prop></d:propfind>`, map[string]string{"Depth": "0"}, 207)
	if !strings.Contains(b, "<oc:fileid>") {
		t.Fatal("no file id")
	}

	// Favorites are per user.
	bob.expect("PROPPATCH", dav+"/Holiday%20(2)/beach.txt", `<d:propertyupdate xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:set><d:prop><oc:favorite>1</oc:favorite></d:prop></d:set></d:propertyupdate>`, nil, 207)
	fav := `<oc:filter-files xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:prop><oc:favorite/></d:prop><oc:filter-rules><oc:favorite>1</oc:favorite></oc:filter-rules></oc:filter-files>`
	mustContain(t, bob.expect("REPORT", dav+"/", fav, nil, 207), dav+"/Holiday%20%282%29/beach.txt")
	mustNotContain(t, alice.expect("REPORT", "/remote.php/dav/files/alice/", fav, nil, 207), "beach.txt")

	// Bob moves the mount into one of his folders; alice's files are untouched.
	bob.expect("MOVE", dav+"/Holiday%20(2)", "", map[string]string{"Destination": bob.ts.URL + dav + "/Holiday/From%20Alice"}, 201)
	mustContain(t, bob.expect("PROPFIND", dav+"/Holiday", "", map[string]string{"Depth": "1"}, 207), dav+"/Holiday/From%20Alice/")
	bob.expect("GET", dav+"/Holiday/From%20Alice/beach.txt", "", nil, 200)
	alice.expect("GET", "/remote.php/dav/files/alice/Holiday/beach.txt", "", nil, 200)

	// Copying out of the share creates bob's own copy.
	bob.expect("COPY", dav+"/Holiday/From%20Alice/beach.txt", "", map[string]string{"Destination": bob.ts.URL + dav + "/mine.txt"}, 201)
	mustContain(t, bob.expect("PROPFIND", dav+"/mine.txt", `<d:propfind xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:prop><oc:owner-id/></d:prop></d:propfind>`, map[string]string{"Depth": "0"}, 207), "<oc:owner-id>bob</oc:owner-id>")

	// Bob cannot touch alice's files directly or edit the share.
	bob.expect("PROPFIND", "/remote.php/dav/files/alice/", "", nil, 403)
	bob.expect("PUT", sharesAPI+"/"+id+"?format=json", "permissions=31", map[string]string{"Content-Type": formHdr}, 403)

	// Leaving the share (deleting the mount) keeps alice's data.
	bob.expect("DELETE", dav+"/Holiday/From%20Alice", "", nil, 204)
	bob.expect("PROPFIND", dav+"/Holiday/From%20Alice", "", nil, 404)
	alice.expect("GET", "/remote.php/dav/files/alice/Holiday/beach.txt", "", nil, 200)
	b = alice.expect("GET", sharesAPI+"?format=json", "", nil, 200)
	mustContain(t, b, `"data":[]`)
}

func TestShareDeletedWithFile(t *testing.T) {
	alice, bob := setupSharing(t)
	alice.expect("POST", sharesAPI+"?format=json", "path=/Holiday&shareType=0&shareWith=bob", map[string]string{"Content-Type": formHdr}, 200)
	bob.expect("PROPFIND", "/remote.php/dav/files/bob/Holiday", "", map[string]string{"Depth": "0"}, 207)
	alice.expect("DELETE", "/remote.php/dav/files/alice/Holiday", "", nil, 204)
	bob.expect("PROPFIND", "/remote.php/dav/files/bob/Holiday", "", map[string]string{"Depth": "0"}, 404)
}

func TestShareXMLForAndroid(t *testing.T) {
	alice, _ := setupSharing(t)
	b := alice.expect("POST", sharesAPI, "path=%2FHoliday%2Fbeach.txt&shareType=3", map[string]string{"Content-Type": formHdr, "OCS-APIRequest": "true"}, 200)
	// The Android parser reads <data> children directly for create responses.
	type data struct {
		ID    int64  `xml:"id"`
		URL   string `xml:"url"`
		Token string `xml:"token"`
	}
	var doc struct {
		Meta struct {
			StatusCode int `xml:"statuscode"`
		} `xml:"meta"`
		Data data `xml:"data"`
	}
	if err := xml.Unmarshal([]byte(b), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Data.ID == 0 || doc.Data.Token == "" || !strings.HasSuffix(doc.Data.URL, "/index.php/s/"+doc.Data.Token) {
		t.Fatalf("bad create response: %s", b)
	}
	// Lists are <data><element>…</element></data> with numeric fields.
	b = alice.expect("GET", sharesAPI+"?path=%2FHoliday%2Fbeach.txt&reshares=true&subfiles=false", "", nil, 200)
	var list struct {
		Elements []struct {
			ID         int64  `xml:"id"`
			ShareType  int    `xml:"share_type"`
			ItemSource int64  `xml:"item_source"`
			FileSource int64  `xml:"file_source"`
			STime      int64  `xml:"stime"`
			Perms      int    `xml:"permissions"`
			Path       string `xml:"path"`
		} `xml:"data>element"`
	}
	if err := xml.Unmarshal([]byte(b), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Elements) != 1 || list.Elements[0].ShareType != 3 || list.Elements[0].ItemSource == 0 ||
		list.Elements[0].Path != "/Holiday/beach.txt" || list.Elements[0].Perms != 1 {
		t.Fatalf("bad list: %s", b)
	}
}

func TestPublicLink(t *testing.T) {
	alice, _ := setupSharing(t)
	b := alice.expect("POST", sharesAPI+"?format=json", "path=/Holiday&shareType=3&password=letmein&publicUpload=true",
		map[string]string{"Content-Type": formHdr}, 200)
	var sh ocsShare
	decodeOCS(t, b, &sh)
	if sh.Permissions != 15 || sh.Password == "" || sh.URL == "" {
		t.Fatalf("link share: %s", b)
	}
	anon := alice.as("", "")
	page := "/index.php/s/" + sh.Token

	// Password page, wrong and right password.
	mustContain(t, anon.expect("GET", page, "", nil, 401), "password protected")
	anon.expect("POST", page, "password=nope", map[string]string{"Content-Type": formHdr}, 401)
	resp, _ := anon.do("POST", page, "password=letmein", map[string]string{"Content-Type": formHdr})
	if resp.StatusCode != http.StatusSeeOther || len(resp.Cookies()) == 0 {
		t.Fatalf("authenticate: %d", resp.StatusCode)
	}
	cookie := resp.Cookies()[0]
	ck := map[string]string{"Cookie": cookie.Name + "=" + cookie.Value}

	b = anon.expect("GET", page, "", ck, 200)
	mustContain(t, b, "Holiday", "beach.txt", "Shared by Alice A.", "Upload files")

	if c := anon.expect("GET", page+"/download?path=/&files=beach.txt", "", ck, 200); c != "sand" {
		t.Fatalf("download: %q", c)
	}
	z := anon.expect("GET", page+"/download?path=/", "", ck, 200)
	zr, err := zip.NewReader(strings.NewReader(z), int64(len(z)))
	if err != nil || len(zr.File) < 2 {
		t.Fatalf("zip: %v", err)
	}

	// Upload through the web page.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("files", "beach.txt")
	fw.Write([]byte("upload"))
	mw.Close()
	hdr := map[string]string{"Content-Type": mw.FormDataContentType(), "Cookie": ck["Cookie"]}
	resp, _ = anon.do("POST", page+"/upload?path=/", buf.String(), hdr)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("upload: %d", resp.StatusCode)
	}
	if c := alice.expect("GET", "/remote.php/dav/files/alice/Holiday/beach%20(2).txt", "", nil, 200); c != "upload" {
		t.Fatalf("uploaded file: %q", c)
	}

	// Public WebDAV with the token as user name.
	pub := alice.as(sh.Token, "letmein")
	b = pub.expect("PROPFIND", "/public.php/webdav/", "", map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "/public.php/webdav/beach.txt")
	pub.expect("PUT", "/public.php/webdav/dav.txt", "dav", nil, 201)
	alice.as(sh.Token, "wrong").expect("PROPFIND", "/public.php/webdav/", "", nil, 401)

	// Make it read-only and remove the password (iOS style form update).
	alice.expect("PUT", sharesAPI+"/"+jsonNumber(sh.ID)+"?format=json", "permissions=1&password=&expireDate=&hideDownload=false",
		map[string]string{"Content-Type": formHdr}, 200)
	b = anon.expect("GET", page, "", nil, 200)
	mustNotContain(t, b, "Upload files")
	anon.as(sh.Token, "").expect("PUT", "/public.php/webdav/x.txt", "x", nil, 403)

	// Expiry in the past is rejected; deleting the share kills the link.
	alice.expect("PUT", sharesAPI+"/"+jsonNumber(sh.ID)+"?format=json", "expireDate=2001-01-01", map[string]string{"Content-Type": formHdr}, 400)
	alice.expect("DELETE", sharesAPI+"/"+jsonNumber(sh.ID)+"?format=json", "", nil, 200)
	anon.expect("GET", page, "", nil, 404)
}

func TestFileDropLink(t *testing.T) {
	alice, _ := setupSharing(t)
	b := alice.expect("POST", sharesAPI+"?format=json", "path=/Holiday&shareType=3&permissions=4", map[string]string{"Content-Type": formHdr}, 200)
	var sh ocsShare
	decodeOCS(t, b, &sh)
	if sh.Permissions != 4 {
		t.Fatalf("file drop perms %d", sh.Permissions)
	}
	anon := alice.as("", "")
	b = anon.expect("GET", "/index.php/s/"+sh.Token, "", nil, 200)
	mustContain(t, b, "Upload files")
	mustNotContain(t, b, "beach.txt")
	anon.expect("GET", "/index.php/s/"+sh.Token+"/download?path=/&files=beach.txt", "", nil, 403)
}

func TestUploadHeaders(t *testing.T) {
	e := newEnv(t)
	dav := "/remote.php/dav/files/alice"
	// X-NC-WebDAV-Auto-Mkcol creates missing parents (used by auto upload).
	e.expect("PUT", dav+"/InstantUpload/Camera/2026/img.txt", "x", nil, 409)
	resp, _ := e.do("PUT", dav+"/InstantUpload/Camera/2026/img.txt", "x",
		map[string]string{"X-NC-WebDAV-Auto-Mkcol": "1", "X-OC-CTime": "1500000000.5", "X-OC-Mtime": "1600000000"})
	if resp.StatusCode != 201 || resp.Header.Get("OC-FileId") == "" || resp.Header.Get("OC-ETag") == "" {
		t.Fatalf("auto mkcol upload: %d", resp.StatusCode)
	}
	b := e.expect("PROPFIND", dav+"/InstantUpload/Camera/2026/img.txt", `<d:propfind xmlns:d="DAV:" xmlns:nc="http://nextcloud.org/ns"><d:prop><nc:creation_time/><nc:upload_time/></d:prop></d:propfind>`, map[string]string{"Depth": "0"}, 207)
	mustContain(t, b, "<nc:creation_time>1500000000</nc:creation_time>")

	// OC-Checksum is verified and stored.
	e.expect("PUT", dav+"/sum.txt", "hello", map[string]string{"OC-Checksum": "SHA1:0000000000000000000000000000000000000000"}, 400)
	e.expect("PUT", dav+"/sum.txt", "hello", map[string]string{"OC-Checksum": "SHA1:aaf4c61ddcc5e8a2dabede0f3b482cd9aea9434d"}, 201)
	b = e.expect("PROPFIND", dav+"/sum.txt", `<d:propfind xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:prop><oc:checksums/></d:prop></d:propfind>`, map[string]string{"Depth": "0"}, 207)
	mustContain(t, b, "<oc:checksum>SHA1:aaf4c61ddcc5e8a2dabede0f3b482cd9aea9434d</oc:checksum>")
	resp, _ = e.do("GET", dav+"/sum.txt", "", nil)
	if resp.Header.Get("OC-Checksum") == "" {
		t.Fatal("no OC-Checksum on download")
	}

	// OC-Total-Length must match the body.
	e.expect("PUT", dav+"/len.txt", "12345", map[string]string{"OC-Total-Length": "4"}, 400)
	e.expect("PUT", dav+"/len.txt", "12345", map[string]string{"OC-Total-Length": "5"}, 201)

	// Chunked upload with checksum and auto mkcol on the final MOVE.
	up := "/remote.php/dav/uploads/alice/chunk-x"
	dest := e.ts.URL + dav + "/New/Folder/big.txt"
	e.expect("MKCOL", up, "", map[string]string{"Destination": dest}, 201)
	e.expect("PUT", up+"/1", "hel", nil, 201)
	e.expect("PUT", up+"/2", "lo", nil, 201)
	e.expect("MOVE", up+"/.file", "", map[string]string{"Destination": dest, "OC-Total-Length": "5",
		"X-NC-WebDAV-Auto-Mkcol": "1", "OC-Checksum": "SHA1:aaf4c61ddcc5e8a2dabede0f3b482cd9aea9434d"}, 201)
	if c := e.expect("GET", dav+"/New/Folder/big.txt", "", nil, 200); c != "hello" {
		t.Fatalf("chunked: %q", c)
	}
}
