package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/jpeg"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// testEXIF builds a little-endian TIFF block with DateTimeOriginal and a
// GPS position of 52°31'12"N 13°24'18"E.
func testEXIF(date string) []byte {
	b := make([]byte, 178)
	le := binary.LittleEndian
	copy(b, "II*\x00")
	le.PutUint32(b[4:], 8)
	entry := func(off int, tag, typ uint16, count, val uint32) {
		le.PutUint16(b[off:], tag)
		le.PutUint16(b[off+2:], typ)
		le.PutUint32(b[off+4:], count)
		le.PutUint32(b[off+8:], val)
	}
	le.PutUint16(b[8:], 2) // IFD0
	entry(10, 0x8769, 4, 1, 38)
	entry(22, 0x8825, 4, 1, 76)
	le.PutUint16(b[38:], 1) // Exif IFD
	entry(40, 0x9003, 2, 20, 56)
	copy(b[56:], date+"\x00")
	le.PutUint16(b[76:], 4) // GPS IFD
	entry(78, 1, 2, 2, uint32('N'))
	entry(90, 2, 5, 3, 130)
	entry(102, 3, 2, 2, uint32('E'))
	entry(114, 4, 5, 3, 154)
	rat := func(off int, vals ...uint32) {
		for i, v := range vals {
			le.PutUint32(b[off+i*8:], v)
			le.PutUint32(b[off+i*8+4:], 1)
		}
	}
	rat(130, 52, 31, 12)
	rat(154, 13, 24, 18)
	return b
}

func testJPEG(t *testing.T, exif []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 16, 16)), nil); err != nil {
		t.Fatal(err)
	}
	img := buf.Bytes()
	if exif == nil {
		return img
	}
	seg := append([]byte("Exif\x00\x00"), exif...)
	out := append([]byte{}, img[:2]...)
	out = append(out, 0xFF, 0xE1, byte((len(seg)+2)>>8), byte(len(seg)+2))
	out = append(out, seg...)
	return append(out, img[2:]...)
}

func box(typ string, parts ...[]byte) []byte {
	content := bytes.Join(parts, nil)
	b := make([]byte, 8, 8+len(content))
	binary.BigEndian.PutUint32(b, uint32(8+len(content)))
	copy(b[4:], typ)
	return append(b, content...)
}

func be16(v int) []byte { return binary.BigEndian.AppendUint16(nil, uint16(v)) }
func be32(v int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(v)) }

func near(a, b float64) bool { return math.Abs(a-b) < 1e-4 }

func TestPhotoMetaJPEGAndPNG(t *testing.T) {
	m := photoMetaFrom(bytes.NewReader(testJPEG(t, testEXIF("2019:07:14 18:30:05"))), 1<<20, "image/jpeg", time.UTC)
	want := time.Date(2019, 7, 14, 18, 30, 5, 0, time.UTC).Unix()
	if m.Taken != want || !m.GPS || !near(m.Lat, 52.52) || !near(m.Lon, 13.405) {
		t.Fatalf("jpeg meta: %+v", m)
	}
	// PNG with an eXIf chunk
	ex := testEXIF("2020:01:02 03:04:05")
	png := []byte("\x89PNG\r\n\x1a\n")
	png = append(png, be32(len(ex))...)
	png = append(png, "eXIf"...)
	png = append(png, ex...)
	png = append(png, 0, 0, 0, 0)
	png = append(png, 0, 0, 0, 0, 'I', 'E', 'N', 'D', 0, 0, 0, 0)
	m = photoMetaFrom(bytes.NewReader(png), int64(len(png)), "image/png", time.UTC)
	if m.Taken != time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC).Unix() || !m.GPS {
		t.Fatalf("png meta: %+v", m)
	}
	// no metadata, broken data
	if m := photoMetaFrom(bytes.NewReader(testJPEG(t, nil)), 1<<20, "image/jpeg", time.UTC); m.Taken != 0 || m.GPS {
		t.Fatalf("plain jpeg: %+v", m)
	}
	bad := testEXIF("2019:07:14 18:30:05")
	binary.LittleEndian.PutUint32(bad[4:], 99999)
	if m := parseTIFFMeta(bad); m.Taken != 0 {
		t.Fatalf("broken tiff: %+v", m)
	}
	for i := 0; i < len(bad); i += 7 { // truncated blocks must not panic
		parseTIFFMeta(testEXIF("2019:07:14 18:30:05")[:i])
	}
}

func TestPhotoMetaHEIF(t *testing.T) {
	ex := testEXIF("2023:08:01 10:00:00")
	exifItem := append(be32(6), append([]byte("Exif\x00\x00"), ex...)...)
	build := func(off int) []byte {
		ftyp := box("ftyp", []byte("heic"), be32(0), []byte("mif1heic"))
		infe := box("infe", []byte{2, 0, 0, 0}, be16(1), be16(0), []byte("Exif"), []byte{0})
		iinf := box("iinf", []byte{0, 0, 0, 0}, be16(1), infe)
		iloc := box("iloc", []byte{0, 0, 0, 0}, []byte{0x44, 0x00}, be16(1), be16(1), be16(0), be16(1), be32(off), be32(len(exifItem)))
		meta := box("meta", []byte{0, 0, 0, 0}, box("hdlr", make([]byte, 24)), iinf, iloc)
		return append(append(ftyp, meta...), box("mdat", exifItem)...)
	}
	f := build(0)
	f = build(len(f) - len(exifItem))
	m := photoMetaFrom(bytes.NewReader(f), int64(len(f)), "image/heic", time.UTC)
	if m.Taken != time.Date(2023, 8, 1, 10, 0, 0, 0, time.UTC).Unix() || !m.GPS || !near(m.Lat, 52.52) {
		t.Fatalf("heif meta: %+v", m)
	}
}

func TestPhotoMetaMovie(t *testing.T) {
	created := time.Date(2021, 5, 6, 7, 8, 9, 0, time.UTC)
	mvhd := box("mvhd", []byte{0, 0, 0, 0}, be32(int(created.Unix()+2082844800)), make([]byte, 92))
	xyz := []byte("+48.8584+002.2945/")
	udta := box("udta", box("\xa9xyz", be16(len(xyz)), be16(0x15c7), xyz))
	f := append(box("ftyp", []byte("qt  "), be32(0)), box("moov", mvhd, udta)...)
	berlin, _ := time.LoadLocation("Europe/Berlin")
	m := photoMetaFrom(bytes.NewReader(f), int64(len(f)), "video/quicktime", berlin)
	if m.Taken != time.Date(2021, 5, 6, 9, 8, 9, 0, time.UTC).Unix() || !near(m.Lat, 48.8584) || !near(m.Lon, 2.2945) {
		t.Fatalf("movie meta: %+v (%s)", m, time.Unix(m.Taken, 0).UTC())
	}

	// Apple keys: local creation date with its offset wins over mvhd.
	key := func(name string) []byte { return box("mdta", []byte(name)) }
	keys := box("keys", []byte{0, 0, 0, 0}, be32(2), key("com.apple.quicktime.location.ISO6709"), key("com.apple.quicktime.creationdate"))
	item := func(idx int, val string) []byte {
		return box(string(be32(idx)), box("data", be32(1), be32(0), []byte(val)))
	}
	ilst := box("ilst", item(1, "+37.3349-122.0090+000.000/"), item(2, "2022-12-24T19:45:00-0800"))
	meta := box("meta", box("hdlr", make([]byte, 24)), keys, ilst)
	f = append(box("ftyp", []byte("qt  "), be32(0)), box("moov", mvhd, meta)...)
	m = photoMetaFrom(bytes.NewReader(f), int64(len(f)), "video/quicktime", berlin)
	if m.Taken != time.Date(2022, 12, 24, 19, 45, 0, 0, time.UTC).Unix() || !near(m.Lat, 37.3349) || !near(m.Lon, -122.009) {
		t.Fatalf("apple movie meta: %+v", m)
	}
}

func TestISO6709(t *testing.T) {
	for _, c := range []struct {
		in       string
		lat, lon float64
		ok       bool
	}{
		{"+52.5200+013.4050/", 52.52, 13.405, true},
		{"-33.8688+151.2093+012.000/", -33.8688, 151.2093, true},
		{"+5231.20+01324.30/", 52.52, 13.405, true},
		{"+523112+0132418/", 52.52, 13.405, true},
		{"garbage", 0, 0, false},
	} {
		lat, lon, ok := parseISO6709(c.in)
		if ok != c.ok || ok && (!near(lat, c.lat) || !near(lon, c.lon)) {
			t.Errorf("%s: %v %v %v", c.in, lat, lon, ok)
		}
	}
}

type photosClient struct {
	e      *testEnv
	cookie map[string]string
	csrf   string
}

func (p photosClient) get(t *testing.T, path string, status int, out any) {
	t.Helper()
	body := p.e.as("", "").expect("GET", "/index.php/apps/photos/api/"+path, "", p.cookie, status)
	if out != nil {
		if err := json.Unmarshal([]byte(body), out); err != nil {
			t.Fatalf("%s: %v\n%s", path, err, body)
		}
	}
}

func (p photosClient) post(t *testing.T, body any, status int) map[string]any {
	t.Helper()
	b, _ := json.Marshal(body)
	hdr := map[string]string{"Cookie": p.cookie["Cookie"], "Content-Type": "application/json", "requesttoken": p.csrf}
	got := p.e.as("", "").expect("POST", "/index.php/apps/photos/api/album", string(b), hdr, status)
	var out map[string]any
	json.Unmarshal([]byte(got), &out)
	return out
}

type libItem struct {
	ID    int64    `json:"id"`
	Name  string   `json:"n"`
	Dir   string   `json:"d"`
	Taken int64    `json:"t"`
	Live  int64    `json:"l"`
	Video bool     `json:"v"`
	Lat   *float64 `json:"la"`
	By    string   `json:"by"`
	Mine  bool     `json:"mine"`
}

func TestPhotosLibraryAndSharedAlbums(t *testing.T) {
	e := newEnv(t)
	for _, u := range []string{"bob", "carol"} {
		if _, err := e.s.CreateUser(u, u+"-pass", strings.ToUpper(u[:1])+u[1:], u+"@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	bob := e.as("bob", "bob-pass")
	e.expect("MKCOL", "/remote.php/dav/files/alice/Photos", "", nil, 201)
	e.expect("PUT", "/remote.php/dav/files/alice/Photos/IMG_1.jpg", string(testJPEG(t, testEXIF("2019:07:14 18:30:05"))), nil, 201)
	e.expect("PUT", "/remote.php/dav/files/alice/Photos/IMG_1.MOV", "not really a movie", nil, 201)
	e.expect("PUT", "/remote.php/dav/files/alice/old.jpg", string(testJPEG(t, nil)), map[string]string{"X-OC-Mtime": "946684800"}, 201)
	e.expect("MKCOL", "/remote.php/dav/files/alice/.hidden", "", nil, 201)
	e.expect("PUT", "/remote.php/dav/files/alice/.hidden/x.jpg", string(testJPEG(t, nil)), nil, 201)
	e.expect("PUT", "/remote.php/dav/files/alice/notes.txt", "text", nil, 201)
	bob.expect("PUT", "/remote.php/dav/files/bob/beach.jpg", string(testJPEG(t, testEXIF("2021:08:01 12:00:00"))), nil, 201)
	if n := e.s.indexPhotos(context.Background()); n != 5 {
		t.Fatalf("indexed %d files, want 5", n)
	}
	if n := e.s.indexPhotos(context.Background()); n != 0 {
		t.Fatalf("indexed %d files again", n)
	}

	ck, csrf := e.webLogin(t, "alice", "secret")
	alice := photosClient{e, ck, csrf}
	bck, bcsrf := e.webLogin(t, "bob", "bob-pass")
	bobc := photosClient{e, bck, bcsrf}
	cck, ccsrf := e.webLogin(t, "carol", "carol-pass")
	carol := photosClient{e, cck, ccsrf}

	page := e.as("", "").expect("GET", "/index.php/apps/photos/", "", ck, 200)
	mustContain(t, page, `id="ph"`, "photos.mjs", `data-tiles="/index.php/apps/photos/tiles/{z}/{x}/{y}.png"`)

	var lib struct{ Items []libItem }
	alice.get(t, "library", 200, &lib)
	if len(lib.Items) != 2 {
		t.Fatalf("library: %+v", lib.Items)
	}
	img, old := lib.Items[0], lib.Items[1]
	if img.Name != "IMG_1.jpg" || img.Dir != "Photos" || img.Live == 0 || img.Lat == nil || !near(*img.Lat, 52.52) ||
		img.Taken != time.Date(2019, 7, 14, 18, 30, 5, 0, time.UTC).Unix() {
		t.Fatalf("live photo item: %+v", img)
	}
	if old.Name != "old.jpg" || old.Taken != 946684800 || old.Lat != nil {
		t.Fatalf("item without metadata (mtime): %+v", old)
	}
	resp, body := e.as("", "").do("GET", "/index.php/apps/photos/api/file?id="+strconv.FormatInt(img.Live, 10), "", ck)
	if resp.StatusCode != 200 || body != "not really a movie" {
		t.Fatalf("live video: %d %q", resp.StatusCode, body)
	}
	var bobLib struct{ Items []libItem }
	bobc.get(t, "library", 200, &bobLib)
	beach := bobLib.Items[0]
	// nobody sees other people's pictures through the library endpoints
	e.as("", "").expect("GET", "/index.php/apps/photos/api/file?id="+strconv.FormatInt(beach.ID, 10), "", ck, 404)

	// Albums: create with a picture, share with Bob.
	out := alice.post(t, map[string]any{"action": "create", "name": "Summer", "files": []int64{img.ID}}, 200)
	aid := int64(out["id"].(float64))
	alice.post(t, map[string]any{"action": "create", "name": "Summer"}, 409)
	alice.post(t, map[string]any{"action": "create", "name": "a/b"}, 400)
	sid := strconv.FormatInt(aid, 10)
	bobc.get(t, "album?album="+sid, 404, nil)
	bobc.post(t, map[string]any{"action": "add", "id": aid, "files": []int64{beach.ID}}, 404)
	alice.post(t, map[string]any{"action": "share", "id": aid, "users": []string{"bob"}, "link": true}, 200)
	alice.post(t, map[string]any{"action": "share", "id": aid, "users": []string{"nobody"}}, 400)

	var albums struct {
		Own    []albumJSON
		Shared []albumJSON
	}
	bobc.get(t, "albums", 200, &albums)
	if len(albums.Shared) != 1 || albums.Shared[0].Name != "Summer" || albums.Shared[0].Owner != "Alice A." || albums.Shared[0].Count != 1 {
		t.Fatalf("bob's shared albums: %+v", albums)
	}
	// Bob adds his own picture; he cannot add Alice's files or rename.
	if r := bobc.post(t, map[string]any{"action": "add", "id": aid, "files": []int64{beach.ID, old.ID}}, 200); r["added"].(float64) != 1 {
		t.Fatalf("bob add: %v", r)
	}
	bobc.post(t, map[string]any{"action": "rename", "id": aid, "name": "Mine"}, 403)
	bobc.post(t, map[string]any{"action": "delete", "id": aid}, 403)

	type albumView struct {
		IsOwner bool      `json:"isOwner"`
		LinkURL string    `json:"linkURL"`
		Items   []libItem `json:"items"`
	}
	var av albumView
	alice.get(t, "album?album="+sid, 200, &av)
	if !av.IsOwner || av.LinkURL == "" || len(av.Items) != 2 || av.Items[0].By != "Bob" || av.Items[1].By != "" || !av.Items[1].Mine {
		t.Fatalf("alice's view of the album: %+v", av)
	}
	// Alice sees Bob's picture through the album, Carol does not.
	bid := strconv.FormatInt(beach.ID, 10)
	if resp, _ := e.as("", "").do("GET", "/index.php/apps/photos/api/file?id="+bid+"&album="+sid, "", ck); resp.StatusCode != 200 {
		t.Fatalf("owner reading a member's picture: %d", resp.StatusCode)
	}
	e.as("", "").expect("GET", "/index.php/apps/photos/api/preview?id="+bid+"&album="+sid, "", cck, 404)
	carol.get(t, "album?album="+sid, 404, nil)
	// The public link and the DAV album show both pictures.
	pub := e.as("", "").expect("GET", av.LinkURL, "", nil, 200)
	mustContain(t, pub, "beach.jpg", "IMG_1.jpg")
	dav := e.expect("PROPFIND", "/remote.php/dav/photos/alice/albums/Summer", "", map[string]string{"Depth": "1"}, 207)
	mustContain(t, dav, "-beach.jpg", "-IMG_1.jpg")
	e.expect("GET", "/remote.php/dav/photos/alice/albums/Summer/"+bid+"-beach.jpg", "", nil, 200)

	// Members remove only what they added; Alice removes Bob from the album:
	// his picture is no longer shown.
	if r := bobc.post(t, map[string]any{"action": "remove", "id": aid, "files": []int64{img.ID}}, 200); r["removed"].(float64) != 0 {
		t.Fatalf("bob removed alice's picture: %v", r)
	}
	alice.post(t, map[string]any{"action": "share", "id": aid, "users": []string{}, "link": false}, 200)
	var av2 albumView
	alice.get(t, "album?album="+sid, 200, &av2)
	if len(av2.Items) != 1 || av2.LinkURL != "" || av2.Items[0].By != "" {
		t.Fatalf("after unsharing: %+v", av2)
	}
	e.as("", "").expect("GET", "/index.php/apps/photos/api/file?id="+bid+"&album="+sid, "", ck, 404)
	bobc.get(t, "album?album="+sid, 404, nil)

	// Writes need the request token.
	hdr := map[string]string{"Cookie": ck["Cookie"], "Content-Type": "application/json"}
	e.as("", "").expect("POST", "/index.php/apps/photos/api/album", `{"action":"delete","id":`+sid+`}`, hdr, http.StatusForbidden)
	alice.post(t, map[string]any{"action": "delete", "id": aid}, 200)
	alice.get(t, "album?album="+sid, 404, nil)

	// A changed file is indexed again.
	e.expect("PUT", "/remote.php/dav/files/alice/old.jpg", string(testJPEG(t, testEXIF("2010:10:10 10:10:10"))), nil, 204)
	if n := e.s.indexPhotos(context.Background()); n != 1 {
		t.Fatalf("reindexed %d", n)
	}
	var lib2 struct{ Items []libItem }
	alice.get(t, "library", 200, &lib2)
	if lib2.Items[1].Taken != time.Date(2010, 10, 10, 10, 10, 10, 0, time.UTC).Unix() {
		t.Fatalf("after change: %+v", lib2.Items[1])
	}
}

func TestPhotoTiles(t *testing.T) {
	var (
		mu       sync.Mutex
		requests []*http.Request
		status   = http.StatusOK
	)
	png := testJPEG(t, nil) // any picture does
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Clone(context.Background()))
		st := status
		mu.Unlock()
		if st == http.StatusOK && r.Header.Get("If-Modified-Since") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if st != http.StatusOK {
			http.Error(w, "blocked", st)
			return
		}
		w.Header().Set("Cache-Control", "max-age=60")
		w.Write(png)
	}))
	defer up.Close()
	e := newEnv(t)
	e.s.tiles.client = up.Client()
	if err := e.s.SetSetting("photos.map_tiles", up.URL+"/{z}/{x}/{y}.png"); err != nil {
		t.Fatal(err)
	}
	ck, _ := e.webLogin(t, "alice", "secret")
	anon := e.as("", "")

	page := anon.expect("GET", "/index.php/apps/photos/", "", ck, 200)
	mustContain(t, page, `data-tiles="/index.php/apps/photos/tiles/{z}/{x}/{y}.png"`)
	resp, _ := anon.do("GET", "/index.php/apps/photos/", "", ck)
	if csp := resp.Header.Get("Content-Security-Policy"); strings.Contains(csp, "127.0.0.1") || strings.Contains(csp, "https:") {
		t.Fatalf("the page may load from elsewhere: %s", csp)
	}

	tile := "/index.php/apps/photos/tiles/3/4/2.png"
	if got := anon.expect("GET", tile, "", ck, 200); got != string(png) {
		t.Fatal("tile content")
	}
	anon.expect("GET", tile, "", ck, 200) // from the cache
	anon.expect("GET", tile, "", nil, 401)
	anon.expect("GET", "/index.php/apps/photos/tiles/3/8/2.png", "", ck, 404) // outside the map
	anon.expect("GET", "/index.php/apps/photos/tiles/20/0/0.png", "", ck, 404)
	mu.Lock()
	if len(requests) != 1 {
		t.Fatalf("%d requests to the tile server, want 1", len(requests))
	}
	r0 := requests[0]
	mu.Unlock()
	if r0.URL.Path != "/3/4/2.png" || !strings.HasPrefix(r0.Header.Get("User-Agent"), "talanor/") || !strings.HasPrefix(r0.Header.Get("Referer"), e.ts.URL) {
		t.Fatalf("request to the tile server: %s UA=%q Referer=%q", r0.URL.Path, r0.Header.Get("User-Agent"), r0.Header.Get("Referer"))
	}

	// After a week the tile is asked again, conditionally.
	files, _ := filepath.Glob(filepath.Join(e.s.tileCacheDir(), "*", "3", "4", "2.png"))
	if len(files) != 1 {
		t.Fatalf("cache files: %v", files)
	}
	old := time.Now().Add(-8 * 24 * time.Hour)
	os.Chtimes(files[0], old, old)
	anon.expect("GET", tile, "", ck, 200)
	mu.Lock()
	if len(requests) != 2 || requests[1].Header.Get("If-Modified-Since") == "" {
		t.Fatalf("revalidation: %d requests", len(requests))
	}
	// Blocked or down: the stale copy is still shown; unknown tiles fail.
	status = http.StatusForbidden
	mu.Unlock()
	os.Chtimes(files[0], old, old)
	if got := anon.expect("GET", tile, "", ck, 200); got != string(png) {
		t.Fatal("stale tile not served")
	}
	anon.expect("GET", "/index.php/apps/photos/tiles/3/1/1.png", "", ck, http.StatusBadGateway)
	anon.expect("GET", "/index.php/apps/photos/tiles/3/1/1.png", "", ck, http.StatusBadGateway) // not asked again for a minute
	mu.Lock()
	n := len(requests)
	mu.Unlock()
	if n != 4 {
		t.Fatalf("%d requests to the tile server after failures, want 4", n)
	}

	// Map off: no tiles, no Places.
	e.s.SetSetting("photos.map_tiles", "")
	anon.expect("GET", tile, "", ck, 404)
	mustContain(t, anon.expect("GET", "/index.php/apps/photos/", "", ck, 200), `data-tiles=""`)
}
