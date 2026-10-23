package server

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

const albumPropfind = `<?xml version="1.0"?><d:propfind xmlns:d="DAV:" xmlns:nc="http://nextcloud.org/ns">
<d:prop><nc:last-photo/><nc:nbItems/><nc:location/><nc:dateRange/><nc:collaborators/></d:prop></d:propfind>`

func TestAlbums(t *testing.T) {
	e := newEnv(t)
	files := "/remote.php/dav/files/alice"
	albums := "/remote.php/dav/photos/alice/albums"
	e.expect("MKCOL", files+"/Camera", "", nil, 201)
	e.expect("PUT", files+"/Camera/a.jpg", "jpeg-a", map[string]string{"X-OC-Mtime": "1700000000"}, 201)
	e.expect("PUT", files+"/Camera/b.mp4", "video-b", map[string]string{"X-OC-Mtime": "1700000500"}, 201)
	e.expect("PUT", files+"/Camera/notes.txt", "text", nil, 201)

	// Empty album list (this was a 404 before).
	b := e.expect("PROPFIND", albums, albumPropfind, map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "<d:href>/remote.php/dav/photos/alice/albums/</d:href>")

	// Create, duplicate create.
	e.expect("MKCOL", albums+"/Summer%202026", "", nil, 201)
	e.expect("MKCOL", albums+"/Summer%202026", "", nil, 405)

	// Add photos like CopyFileToAlbumRemoteOperation: COPY files/... -> albums/<name>/<file>
	dest := func(name string) map[string]string {
		return map[string]string{"Destination": e.ts.URL + albums + "/Summer%202026/" + name, "Overwrite": "F"}
	}
	e.expect("COPY", files+"/Camera/a.jpg", "", dest("a.jpg"), 201)
	e.expect("COPY", files+"/Camera/a.jpg", "", dest("a.jpg"), 204) // already there
	e.expect("COPY", files+"/Camera/notes.txt", "", dest("notes.txt"), 415)
	e.expect("COPY", files+"/Camera/b.mp4", "", dest("b.mp4"), 201)
	// The files were not duplicated.
	mustNotContain(t, e.expect("PROPFIND", files+"/", "", map[string]string{"Depth": "1"}, 207), "Summer")

	// Album list with metadata.
	b = e.expect("PROPFIND", albums, albumPropfind, map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "/remote.php/dav/photos/alice/albums/Summer%202026/", "<nc:nbItems>2</nc:nbItems>",
		`{&quot;start&quot;:1700000000,&quot;end&quot;:1700000500}`)
	last := regexp.MustCompile(`<nc:last-photo>(\d+)</nc:last-photo>`).FindStringSubmatch(b)
	if last == nil {
		t.Fatalf("no last-photo: %s", b)
	}

	// Album items (ReadAlbumItemsRemoteOperation) have file ids usable for previews.
	b = e.expect("PROPFIND", albums+"/Summer%202026", propfindBody, map[string]string{"Depth": "1"}, 207)
	mustContain(t, b, "<oc:fileid>"+last[1]+"</oc:fileid>", "-b.mp4</d:href>", "-a.jpg</d:href>", "<d:getcontenttype>video/mp4</d:getcontenttype>")
	item := regexp.MustCompile(`<d:href>([^<]*-a\.jpg)</d:href>`).FindStringSubmatch(b)[1]
	if got := e.expect("GET", item, "", nil, 200); got != "jpeg-a" {
		t.Fatalf("album item content %q", got)
	}

	// Favorite via the album path.
	e.expect("PROPPATCH", item, `<d:propertyupdate xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:set><d:prop><oc:favorite>1</oc:favorite></d:prop></d:set></d:propertyupdate>`, nil, 207)
	mustContain(t, e.expect("PROPFIND", files+"/Camera/a.jpg", propfindBody, map[string]string{"Depth": "0"}, 207), "<oc:favorite>1</oc:favorite>")

	// Location and a public link (PublicShareLinkAlbumRemoteOperation).
	e.expect("PROPPATCH", albums+"/Summer%202026", `<d:propertyupdate xmlns:d="DAV:" xmlns:nc="http://nextcloud.org/ns"><d:set><d:prop><nc:location>Lisbon</nc:location><nc:collaborators>[{"id":"","label":"Public Link","type":3}]</nc:collaborators></d:prop></d:set></d:propertyupdate>`, nil, 207)
	b = e.expect("PROPFIND", albums+"/Summer%202026", albumPropfind, map[string]string{"Depth": "0"}, 207)
	mustContain(t, b, "<nc:location>Lisbon</nc:location>", "<label>Public Link</label><type>3</type>")
	token := regexp.MustCompile(`<nc:collaborator><id>([A-Za-z0-9]+)</id>`).FindStringSubmatch(b)[1]
	anon := e.as("", "")
	page := anon.expect("GET", "/index.php/apps/photos/public/"+token, "", nil, 200)
	mustContain(t, page, "Summer 2026", "a.jpg", "b.mp4")
	anon.expect("GET", "/index.php/apps/photos/public/"+token+"/download", "", nil, 200)

	// Rename (RenameAlbumRemoteOperation) and remove one item.
	e.expect("MOVE", albums+"/Summer%202026", "", map[string]string{"Destination": e.ts.URL + albums + "/Lisbon"}, 201)
	e.expect("PROPFIND", albums+"/Summer%202026", "", map[string]string{"Depth": "0"}, 404)
	e.expect("DELETE", strings.Replace(item, "Summer%202026", "Lisbon", 1), "", nil, 204)
	mustContain(t, e.expect("PROPFIND", albums+"/Lisbon", albumPropfind, map[string]string{"Depth": "0"}, 207), "<nc:nbItems>1</nc:nbItems>")
	// The file itself still exists.
	e.expect("GET", files+"/Camera/a.jpg", "", nil, 200)

	// Removing the public link, then deleting the album.
	e.expect("PROPPATCH", albums+"/Lisbon", `<d:propertyupdate xmlns:d="DAV:" xmlns:nc="http://nextcloud.org/ns"><d:set><d:prop><nc:collaborators>[]</nc:collaborators></d:prop></d:set></d:propertyupdate>`, nil, 207)
	anon.expect("GET", "/index.php/apps/photos/public/"+token, "", nil, 404)
	e.expect("DELETE", albums+"/Lisbon", "", nil, 204)
	e.expect("GET", files+"/Camera/b.mp4", "", nil, 200)

	// Deleting a file removes it from albums.
	e.expect("MKCOL", albums+"/X", "", nil, 201)
	e.expect("COPY", files+"/Camera", "", map[string]string{"Destination": e.ts.URL + albums + "/X/Camera"}, 201)
	mustContain(t, e.expect("PROPFIND", albums+"/X", albumPropfind, map[string]string{"Depth": "0"}, 207), "<nc:nbItems>2</nc:nbItems>")
	e.expect("DELETE", files+"/Camera/a.jpg", "", nil, 204)
	mustContain(t, e.expect("PROPFIND", albums+"/X", albumPropfind, map[string]string{"Depth": "0"}, 207), "<nc:nbItems>1</nc:nbItems>")
}

func TestDirectLinkStreaming(t *testing.T) {
	e := newEnv(t)
	resp, _ := e.do("PUT", "/remote.php/dav/files/alice/clip.mp4", "0123456789", nil)
	id := strings.TrimLeft(strings.TrimSuffix(resp.Header.Get("OC-FileId"), e.s.instanceID), "0")

	// Exactly what StreamMediaFileOperation sends.
	b := e.expect("POST", "/ocs/v2.php/apps/dav/api/v1/direct?format=json", "fileId="+id,
		map[string]string{"Content-Type": formHdr, "OCS-APIRequest": "true"}, 200)
	var data struct {
		URL string `json:"url"`
	}
	decodeOCS(t, b, &data)
	if !strings.Contains(data.URL, "/remote.php/direct/") {
		t.Fatalf("bad url: %s", b)
	}
	var m map[string]any
	json.Unmarshal([]byte(b), &m)

	// The player fetches it without credentials and seeks with ranges.
	anon := e.as("", "")
	path := strings.TrimPrefix(data.URL, e.ts.URL)
	resp, body := anon.do("GET", path, "", map[string]string{"Range": "bytes=4-"})
	if resp.StatusCode != 206 || body != "456789" || resp.Header.Get("Content-Type") != "video/mp4" {
		t.Fatalf("stream: %d %q %q", resp.StatusCode, body, resp.Header.Get("Content-Type"))
	}
	anon.expect("GET", "/remote.php/direct/invalidtoken", "", nil, 404)
	e.expect("POST", "/ocs/v2.php/apps/dav/api/v1/direct?format=json", "fileId=999999", map[string]string{"Content-Type": formHdr}, 404)
}
