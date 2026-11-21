package server

import (
	"bytes"
	"html"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// TestWebUploadFromForm posts to the upload form exactly as a browser does
// (action URL taken from the page HTML).
func TestWebUploadFromForm(t *testing.T) {
	e := newEnv(t)
	anon := e.as("", "")
	cookie, _ := e.webLogin(t, "alice", "secret")
	e.expect("MKCOL", "/remote.php/dav/files/alice/My%20Docs", "", nil, 201)
	for _, dir := range []string{"%2F", "%2FMy%20Docs"} {
		page := anon.expect("GET", "/index.php/apps/files/?dir="+dir, "", cookie, 200)
		m := regexp.MustCompile(`enctype="multipart/form-data" action="([^"]+)"`).FindStringSubmatch(page)
		if m == nil {
			t.Fatal("no upload form")
		}
		action := html.UnescapeString(m[1])
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, _ := mw.CreateFormFile("files", "hello.txt")
		fw.Write([]byte("uploaded via web"))
		mw.Close()
		resp, _ := anon.do("POST", action, buf.String(), map[string]string{"Content-Type": mw.FormDataContentType(), "Cookie": cookie["Cookie"]})
		loc := resp.Header.Get("Location")
		if resp.StatusCode != http.StatusSeeOther || !regexp.MustCompile(`msg=1`).MatchString(loc) {
			t.Fatalf("upload to %s: %d %s", dir, resp.StatusCode, loc)
		}
	}
	for _, p := range []string{"/hello.txt", "/My%20Docs/hello.txt"} {
		if got := e.expect("GET", "/remote.php/dav/files/alice"+p, "", nil, 200); got != "uploaded via web" {
			t.Fatalf("%s: %q", p, got)
		}
	}
}

// The public link page's "Download all" link and file drop form, used from
// the HTML in a sub folder.
func TestPublicPageFormsInSubfolder(t *testing.T) {
	alice, _ := setupSharing(t)
	alice.expect("MKCOL", "/remote.php/dav/files/alice/Holiday/Day%201", "", nil, 201)
	b := alice.expect("POST", sharesAPI+"?format=json", "path=/Holiday&shareType=3&publicUpload=true", map[string]string{"Content-Type": formHdr}, 200)
	var sh ocsShare
	decodeOCS(t, b, &sh)
	anon := alice.as("", "")
	page := anon.expect("GET", "/index.php/s/"+sh.Token+"?path=%2FDay%201", "", nil, 200)
	dl := html.UnescapeString(regexp.MustCompile(`href="([^"]+/download\?path=[^"]*)">Download all`).FindStringSubmatch(page)[1])
	resp, _ := anon.do("GET", dl, "", nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("download all %s: %d", dl, resp.StatusCode)
	}
	action := html.UnescapeString(regexp.MustCompile(`enctype="multipart/form-data" action="([^"]+)"`).FindStringSubmatch(page)[1])
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("files", "photo.txt")
	fw.Write([]byte("dropped"))
	mw.Close()
	resp, _ = anon.do("POST", action, buf.String(), map[string]string{"Content-Type": mw.FormDataContentType()})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("drop upload: %d", resp.StatusCode)
	}
	if got := alice.expect("GET", "/remote.php/dav/files/alice/Holiday/Day%201/photo.txt", "", nil, 200); got != "dropped" {
		t.Fatalf("dropped file: %q", got)
	}
}

func TestWebSharing(t *testing.T) {
	alice, bob := setupSharing(t)
	anon := alice.as("", "")
	cookie, csrf := alice.webLogin(t, "alice", "secret")
	form := map[string]string{"Content-Type": formHdr, "Cookie": cookie["Cookie"]}

	// The files list links to the share page.
	page := anon.expect("GET", "/index.php/apps/files/?dir=%2F", "", cookie, 200)
	share := html.UnescapeString(regexp.MustCompile(`href="([^"]*/apps/files/share\?path=[^"]+)"`).FindStringSubmatch(page)[1])
	mustContain(t, anon.expect("GET", share, "", cookie, 200), "Share “Holiday”", "Not shared yet", `<option value="bob">`)

	post := func(body string, status int) string {
		return anon.expect("POST", "/index.php/apps/files/share", "csrf="+csrf+"&path=%2FHoliday&"+body, form, status)
	}
	anon.expect("POST", "/index.php/apps/files/share", "path=%2FHoliday&action=create-user&user=bob&perm=1", form, 403)

	// Share with bob (read only), then upgrade to edit.
	b := post("action=create-user&user=bob&perm=1", 200)
	mustContain(t, b, "Shared with bob", "Bob B.")
	bob.expect("GET", "/remote.php/dav/files/bob/Holiday/beach.txt", "", nil, 200)
	bob.expect("PUT", "/remote.php/dav/files/bob/Holiday/new.txt", "x", nil, 403)
	mustContain(t, post("action=create-user&user=bob&perm=1", 400), "already shared")
	mustContain(t, post("action=create-user&user=nobody&perm=1", 400), "valid user")
	id := regexp.MustCompile(`name="action" value="update"><input type="hidden" name="id" value="(\d+)"`).FindStringSubmatch(b)[1]
	mustContain(t, post("action=update&id="+id+"&perm=15&expire=&note=", 200), "Share updated")
	bob.expect("PUT", "/remote.php/dav/files/bob/Holiday/new.txt", "x", nil, 201)

	// Shared folders get their own icon, for the owner and the recipient.
	if strings.Contains(page, `class="icon k-folder-shared"`) {
		t.Fatal("shared folder icon before sharing")
	}
	mustContain(t, anon.expect("GET", "/index.php/apps/files/?dir=%2F", "", cookie, 200), `class="icon k-folder-shared"`)
	mustContain(t, anon.expect("GET", "/index.php/apps/files/folders?dir=%2F", "", cookie, 200), `"name":"Holiday"`, `"shared":true`)

	// Bob sees it as received and cannot reshare.
	bobCookie, _ := bob.webLogin(t, "bob", "bobpw")
	mustContain(t, anon.expect("GET", "/index.php/apps/files/?dir=%2F", "", bobCookie, 200), `class="icon k-folder-shared"`)
	mustContain(t, anon.expect("GET", "/index.php/apps/files/share?path=%2FHoliday", "", bobCookie, 200), "shared with you by")

	// Public link with password, then remove the password, then delete.
	b = post("action=create-link&perm=1&password=linkpass1&expire=&note=hello", 200)
	mustContain(t, b, "Public link created", "/index.php/s/", "Password set")
	link := regexp.MustCompile(`value="(http[^"]+/index.php/s/[A-Za-z0-9]+)"`).FindStringSubmatch(b)[1]
	linkPath := link[regexp.MustCompile(`/index.php/s/`).FindStringIndex(link)[0]:]
	anon.expect("GET", linkPath, "", nil, 401)
	linkID := regexp.MustCompile(`name="action" value="update"><input type="hidden" name="id" value="(\d+)"`).FindAllStringSubmatch(b, -1)[1][1]
	mustContain(t, post("action=update&id="+linkID+"&perm=1&nopassword=1&expire=2099-12-31&note=hello", 200), "Share updated", `value="2099-12-31"`)
	mustContain(t, anon.expect("GET", linkPath, "", nil, 200), "beach.txt", "hello")
	mustContain(t, post("action=update&id="+linkID+"&perm=1&expire=2001-01-01", 400), "in the past")
	post("action=delete&id="+linkID, 200)
	anon.expect("GET", linkPath, "", nil, 404)

	// Unshare from bob.
	post("action=delete&id="+id, 200)
	bob.expect("PROPFIND", "/remote.php/dav/files/bob/Holiday", "", map[string]string{"Depth": "0"}, 404)
}

// The file browser's search, sorting, folder uploads and bulk actions.
func TestWebFilesFeatures(t *testing.T) {
	e := newEnv(t)
	anon := e.as("", "")
	cookie, csrf := e.webLogin(t, "alice", "secret")
	e.expect("MKCOL", "/remote.php/dav/files/alice/Docs", "", nil, 201)
	e.expect("PUT", "/remote.php/dav/files/alice/Docs/report-2025.txt", "aaaa", nil, 201)
	e.expect("PUT", "/remote.php/dav/files/alice/Docs/big.txt", "bbbbbbbbbbbbbbbbbbbb", nil, 201)
	e.expect("PUT", "/remote.php/dav/files/alice/report.png", "x", nil, 201)
	files := "/index.php/apps/files/"

	// Search covers subfolders and links to the containing folder.
	page := anon.expect("GET", files+"?dir=%2F&q=REPORT", "", cookie, 200)
	mustContain(t, page, "report-2025.txt", "report.png", "in /Docs", "Clear search")
	if strings.Contains(page, ">big.txt<") {
		t.Fatal("search shows a non-matching file")
	}
	// Type filter.
	page = anon.expect("GET", files+"?dir=%2F&q=report&type=image", "", cookie, 200)
	if strings.Contains(page, "report-2025.txt") || !strings.Contains(page, "report.png") {
		t.Fatal("type filter")
	}

	// Sorting by size, largest first, is remembered in a cookie.
	resp, page := anon.do("GET", files+"?dir=%2FDocs&sort=size&order=desc", "", cookie)
	if strings.Index(page, ">big.txt<") > strings.Index(page, ">report-2025.txt<") {
		t.Fatal("size sort")
	}
	var sortCookie string
	for _, c := range resp.Cookies() {
		if c.Name == filesSortCookie {
			sortCookie = c.Name + "=" + c.Value
		}
	}
	if sortCookie != filesSortCookie+"=size:desc" {
		t.Fatalf("sort cookie: %q", sortCookie)
	}
	page = anon.expect("GET", files+"?dir=%2FDocs", "", map[string]string{"Cookie": cookie["Cookie"] + "; " + sortCookie}, 200)
	if strings.Index(page, ">big.txt<") > strings.Index(page, ">report-2025.txt<") {
		t.Fatal("remembered size sort")
	}

	// Folder upload (JavaScript): missing folders are created.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("files", "deep.txt")
	fw.Write([]byte("deep"))
	mw.Close()
	b := anon.expect("POST", files+"upload?dir=%2FDocs&csrf="+csrf+"&ajax=1&sub=New%2FInner", buf.String(),
		map[string]string{"Content-Type": mw.FormDataContentType(), "Cookie": cookie["Cookie"]}, 200)
	mustContain(t, b, `"uploaded":1`)
	if got := e.expect("GET", "/remote.php/dav/files/alice/Docs/New/Inner/deep.txt", "", nil, 200); got != "deep" {
		t.Fatalf("folder upload: %q", got)
	}

	// Download a selection as ZIP.
	resp, _ = anon.do("GET", files+"zip?path=%2FDocs%2Fbig.txt&path=%2FDocs%2FNew", "", cookie)
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Disposition"), "Docs.zip") {
		t.Fatalf("zip selection: %d %q", resp.StatusCode, resp.Header.Get("Content-Disposition"))
	}

	// Delete a selection; the redirect goes back to the page it came from.
	form := map[string]string{"Content-Type": formHdr, "Cookie": cookie["Cookie"]}
	back := url.QueryEscape(files + "?dir=%2F&q=report")
	resp, _ = anon.do("POST", files, "csrf="+csrf+"&action=delete&path=%2FDocs%2Fbig.txt&path=%2Freport.png&back="+back, form)
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || !strings.Contains(loc, "q=report") || !strings.Contains(loc, "msg=Moved+2+items+to+the+trash") {
		t.Fatalf("bulk delete: %d %s", resp.StatusCode, loc)
	}
	e.expect("GET", "/remote.php/dav/files/alice/Docs/big.txt", "", nil, 404)
	e.expect("GET", "/remote.php/dav/files/alice/report.png", "", nil, 404)
	// Only redirects within the file browser.
	resp, _ = anon.do("POST", files, "csrf="+csrf+"&dir=/&action=mkdir&name=X&back=https%3A%2F%2Fevil.example%2F", form)
	if loc := resp.Header.Get("Location"); strings.Contains(loc, "evil") {
		t.Fatalf("open redirect: %s", loc)
	}

	anon.expect("GET", "/index.php/apps/files/js/files.mjs", "", nil, 200)
}
