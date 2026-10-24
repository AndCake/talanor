package server

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/url"
	"strings"
	"testing"
)

func (a *taskAPI) attach(board, card, name, content string, status int) *taskItem {
	a.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write([]byte(content))
	mw.Close()
	hdr := map[string]string{"Cookie": a.hdr["Cookie"], "requesttoken": a.hdr["requesttoken"], "Content-Type": mw.FormDataContentType()}
	b := a.e.expect("POST", a.base+"boards/"+board+"/attachments?card="+url.QueryEscape(card), buf.String(), hdr, status)
	var res struct{ Item *taskItem }
	json.Unmarshal([]byte(b), &res)
	return res.Item
}

func TestTaskAttachments(t *testing.T) {
	e := newEnv(t)
	if _, err := e.s.CreateUser("bob", "bobpw", "Bob B.", ""); err != nil {
		t.Fatal(err)
	}
	alice := newTaskAPI(t, e, "alice", "secret")
	var b taskBoard
	alice.call("POST", "boards", `{"name":"Home Jobs"}`, 201, &b)
	alice.ops(b.ID, map[string]any{"id": "1", "type": "create", "uri": "card.ics", "uid": "card", "kind": "card", "fields": map[string]any{"title": "Fix roof"}})

	// Upload: stored in the owner's files and referenced by the card.
	it := alice.attach(b.ID, "card.ics", "photo.txt", "roof photo", 201)
	if it == nil || len(it.Attachments) != 1 || it.Attachments[0].Name != "photo.txt" || it.Attachments[0].Size != 10 || it.Attachments[0].ID == "" {
		t.Fatalf("attached: %+v", it)
	}
	if got := e.expect("GET", "/remote.php/dav/files/alice/Tasks/Home%20Jobs/photo.txt", "", nil, 200); got != "roof photo" {
		t.Fatalf("file: %q", got)
	}
	// Same name again: a new file.
	it = alice.attach(b.ID, "card.ics", "photo.txt", "second", 201)
	if len(it.Attachments) != 2 || it.Attachments[1].Name != "photo (2).txt" {
		t.Fatalf("second: %+v", it.Attachments)
	}
	// Phones see the ATTACH property.
	ics := e.expect("GET", "/remote.php/dav/calendars/alice/"+b.ID+"/card.ics", "", nil, 200)
	mustContain(t, ics, "ATTACH;FILENAME=photo.txt;FMTTYPE=text/plain", "/remote.php/dav/files/alice/Tasks/Home%20Jobs/photo.txt")
	// The changes feed includes them.
	if c := byTitle(alice.changes(b.ID, 0).Items, "Fix roof"); c == nil || len(c.Attachments) != 2 {
		t.Fatalf("changes: %+v", c)
	}

	// Reading works with the cookie only (for <img>), shown inline as text.
	id := it.Attachments[0].ID
	resp, body := alice.e.do("GET", alice.base+"boards/"+b.ID+"/attachments/"+id, "", map[string]string{"Cookie": alice.hdr["Cookie"]})
	if resp.StatusCode != 200 || body != "roof photo" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") ||
		!strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("get: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	resp, _ = alice.e.do("GET", alice.base+"boards/"+b.ID+"/attachments/"+id+"?download=1", "", map[string]string{"Cookie": alice.hdr["Cookie"]})
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("download: %v", resp.Header)
	}
	// Other files of the owner cannot be fetched through the board.
	e.expect("PUT", "/remote.php/dav/files/alice/secret.txt", "private", nil, 201)
	var fid string
	for _, l := range strings.Split(e.expect("PROPFIND", "/remote.php/dav/files/alice/secret.txt", `<?xml version="1.0"?><d:propfind xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:prop><oc:fileid/></d:prop></d:propfind>`, map[string]string{"Depth": "0"}, 207), "<") {
		if strings.HasPrefix(l, "oc:fileid>") {
			fid = strings.TrimPrefix(l, "oc:fileid>")
		}
	}
	if fid == "" {
		t.Fatal("no file id")
	}
	alice.call("GET", "boards/"+b.ID+"/attachments/"+fid, "", 404, nil)

	// Shared read-write with Bob: he can see, add and delete attachments,
	// but not reach other files by writing an ATTACH line himself.
	aliceWeb := newWebClient(t, e)
	aliceWeb.post("/index.php/apps/calendar/", map[string][]string{"action": {"share"}, "col": {b.ID}, "user": {"bob"}, "access": {"write"}}, 303)
	bob := newTaskAPI(t, e, "bob", "bobpw")
	var list struct{ Boards []taskBoard }
	bob.call("GET", "boards", "", 200, &list)
	shared := ""
	for _, x := range list.Boards {
		if x.Owner != "" {
			shared = x.ID
		}
	}
	if shared == "" {
		t.Fatalf("bob's boards: %+v", list.Boards)
	}
	if got := bob.call("GET", "boards/"+shared+"/attachments/"+id, "", 200, nil); got != "roof photo" {
		t.Fatalf("bob reads: %q", got)
	}
	bobIt := bob.attach(shared, "card.ics", "bob.txt", "from bob", 201)
	if len(bobIt.Attachments) != 3 {
		t.Fatalf("bob attached: %+v", bobIt.Attachments)
	}
	e.expect("GET", "/remote.php/dav/files/alice/Tasks/Home%20Jobs/bob.txt", "", nil, 200) // in the owner's files
	e.as("bob", "bobpw").expect("PUT", "/remote.php/dav/calendars/bob/"+shared+"/evil.ics", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nBEGIN:VTODO\r\nUID:evil\r\nSUMMARY:x\r\n"+
		"ATTACH;X-GONEXT-FILEID="+fid+":https://x/y\r\nEND:VTODO\r\nEND:VCALENDAR\r\n", nil, 201)
	bob.call("GET", "boards/"+shared+"/attachments/"+fid, "", 404, nil)
	bob.call("DELETE", "boards/"+shared+"/attachments/"+fid+"?card=evil.ics", "", 200, nil) // only removes the line
	bob.ops(shared, map[string]any{"id": "1", "type": "delete", "uri": "evil.ics"})
	e.expect("GET", "/remote.php/dav/files/alice/secret.txt", "", nil, 200)

	// Delete one attachment: gone from the card and the files.
	var del struct{ Item *taskItem }
	alice.call("DELETE", "boards/"+b.ID+"/attachments/"+id+"?card=card.ics", "", 200, &del)
	if len(del.Item.Attachments) != 2 {
		t.Fatalf("after delete: %+v", del.Item.Attachments)
	}
	e.expect("GET", "/remote.php/dav/files/alice/Tasks/Home%20Jobs/photo.txt", "", nil, 404)
	alice.call("GET", "boards/"+b.ID+"/attachments/"+id, "", 404, nil)

	// Deleting the card deletes its attachment files.
	alice.ops(b.ID, map[string]any{"id": "2", "type": "delete", "uri": "card.ics"})
	e.expect("GET", "/remote.php/dav/files/alice/Tasks/Home%20Jobs/photo%20(2).txt", "", nil, 404)
	e.expect("GET", "/remote.php/dav/files/alice/Tasks/Home%20Jobs/bob.txt", "", nil, 404)

	// Read-only sharee and unknown cards.
	alice.attach(b.ID, "nope.ics", "x.txt", "x", 404)
}

func TestWebFilesMoveAndView(t *testing.T) {
	e := newEnv(t)
	anon := e.as("", "")
	cookie, csrf := e.webLogin(t, "alice", "secret")
	dav := "/remote.php/dav/files/alice"
	e.expect("MKCOL", dav+"/A", "", nil, 201)
	e.expect("MKCOL", dav+"/B", "", nil, 201)
	e.expect("PUT", dav+"/A/one.txt", "1", nil, 201)
	e.expect("PUT", dav+"/A/two.txt", "2", nil, 201)
	e.expect("PUT", dav+"/B/two.txt", "other", nil, 201)
	e.expect("PUT", dav+"/page.html", "<script>alert(1)</script>", nil, 201)
	form := map[string]string{"Content-Type": formHdr, "Cookie": cookie["Cookie"]}
	files := "/index.php/apps/files/"

	// Folder list for the dialog.
	b := anon.expect("GET", files+"folders?dir=%2F", "", cookie, 200)
	mustContain(t, b, `"name":"A"`, `"path":"/B"`, `"writable":true`)

	// Move two files; one exists in the destination and is not overwritten.
	resp, _ := anon.do("POST", files, "csrf="+csrf+"&action=move&dest=%2FB&path=%2FA%2Fone.txt&path=%2FA%2Ftwo.txt", form)
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "err=") || !strings.Contains(loc, "two.txt") {
		t.Fatalf("move: %s", loc)
	}
	e.expect("GET", dav+"/B/one.txt", "", nil, 200)
	e.expect("GET", dav+"/A/one.txt", "", nil, 404)
	if got := e.expect("GET", dav+"/B/two.txt", "", nil, 200); got != "other" {
		t.Fatal("overwritten")
	}
	// Copy within the same folder makes "name (copy)".
	resp, _ = anon.do("POST", files, "csrf="+csrf+"&action=copy&dest=%2FA&path=%2FA%2Ftwo.txt", form)
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "msg=Copied+1+item") {
		t.Fatalf("copy: %s", loc)
	}
	e.expect("GET", dav+"/A/two%20(copy).txt", "", nil, 200)
	// A folder cannot go into itself.
	resp, _ = anon.do("POST", files, "csrf="+csrf+"&action=move&dest=%2FA&path=%2FA", form)
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "err=") {
		t.Fatalf("into itself: %s", loc)
	}

	// Viewing: text inline in a sandbox, HTML as its source text.
	resp, body := anon.do("GET", files+"view?path=%2FB%2Fone.txt", "", cookie)
	if body != "1" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") ||
		!strings.HasPrefix(resp.Header.Get("Content-Disposition"), "inline") {
		t.Fatalf("view text: %q %v", body, resp.Header)
	}
	resp, _ = anon.do("GET", files+"view?path=%2Fpage.html", "", cookie)
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("view html: %v", resp.Header)
	}
	e.expect("PUT", dav+"/x.svg", "<svg/>", nil, 201)
	resp, _ = anon.do("GET", files+"view?path=%2Fx.svg", "", cookie)
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("view svg: %v", resp.Header)
	}
	anon.expect("GET", files+"view?path=%2Fmissing", "", cookie, 404)
	anon.expect("GET", "/index.php/apps/files/js/viewer.css", "", nil, 200)
}
