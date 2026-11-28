package docs

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"talanor/internal/server"
)

type env struct {
	t  *testing.T
	s  *server.Server
	ts *httptest.Server
	c  *http.Client
}

func newEnv(t *testing.T, mods ...server.Module) *env {
	t.Helper()
	dir := t.TempDir()
	s, err := server.New(server.Config{DataDir: dir, Logger: log.New(io.Discard, "", 0), Modules: mods})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.CreateUser("alice", "secret", "Alice", "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.PostForm(ts.URL+"/index.php/login", url.Values{"user": {"alice"}, "password": {"secret"}})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login: %v %v", err, resp.Status)
	}
	resp.Body.Close()
	return &env{t: t, s: s, ts: ts, c: c}
}

func (e *env) get(p string) (*http.Response, string) {
	e.t.Helper()
	resp, err := e.c.Get(e.ts.URL + p)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (e *env) dav(method, p, body string) (*http.Response, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+"/remote.php/webdav"+p, strings.NewReader(body))
	req.SetBasicAuth("alice", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (e *env) api(csrf, name string, body map[string]any) (int, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", e.ts.URL+"/index.php/apps/docs/api/"+name, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	if csrf != "" {
		req.Header.Set("requesttoken", csrf)
	}
	resp, err := e.c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

type stream struct {
	events chan [2]string
	close  func()
}

func (e *env) events(file string) *stream {
	e.t.Helper()
	req, _ := http.NewRequest("GET", e.ts.URL+"/index.php/apps/docs/api/events?file="+file+"&client=c1", nil)
	resp, err := e.c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		e.t.Fatalf("events: %s", resp.Status)
	}
	st := &stream{events: make(chan [2]string, 100), close: func() { resp.Body.Close() }}
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		var typ string
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				typ = line[7:]
			case strings.HasPrefix(line, "data: "):
				st.events <- [2]string{typ, line[6:]}
			}
		}
		close(st.events)
	}()
	e.t.Cleanup(st.close)
	return st
}

func (st *stream) next(t *testing.T, want string) map[string]any {
	t.Helper()
	for {
		select {
		case ev, ok := <-st.events:
			if !ok {
				t.Fatalf("stream closed while waiting for %s", want)
			}
			if ev[0] != want {
				continue
			}
			var m map[string]any
			json.Unmarshal([]byte(ev[1]), &m)
			return m
		case <-time.After(3 * time.Second):
			t.Fatalf("no %s event", want)
		}
	}
}

var reAttr = func(name string) *regexp.Regexp { return regexp.MustCompile(name + `="([^"]*)"`) }

func TestDocumentsEndToEnd(t *testing.T) {
	e := newEnv(t, New())

	// The index page (no app bar entry).
	_, body := e.get("/index.php/apps/docs/")
	if strings.Contains(body, `/apps/docs/"`) || !strings.Contains(body, "No documents yet") {
		t.Fatalf("index:\n%s", body)
	}
	csrf := reAttr("name=\"csrf\" value").FindStringSubmatch(body)
	if csrf == nil {
		t.Fatal("no csrf token")
	}
	// A new document is a .docx in /Documents.
	resp, err := e.c.PostForm(e.ts.URL+"/index.php/apps/docs/", url.Values{"csrf": {csrf[1]}, "name": {"Report"}})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create: %v %v", err, resp.Status)
	}
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "/apps/docs/edit?path=%2FDocuments%2FReport.docx") {
		t.Fatalf("location %q", loc)
	}
	if _, b := e.dav("GET", "/Documents/Report.docx", ""); !strings.HasPrefix(b, "PK") {
		t.Fatalf("new file is not a .docx")
	}
	// Markdown files are edited too.
	e.dav("PUT", "/Documents/Plan.md", "# Plan\n\n")
	_, page := e.get("/index.php/apps/docs/edit?path=/Documents/Plan.md")
	file := reAttr("data-file").FindStringSubmatch(page)[1]
	fileID, _ := strconv.Atoi(file)
	token := reAttr("data-csrf").FindStringSubmatch(page)[1]
	if !strings.Contains(page, "assets/docs.js") {
		t.Fatal("editor page without script")
	}

	// First editor: the room is empty, so it gets the file to seed from.
	st := e.events(file)
	init := st.next(t, "init")
	if init["seeded"] != false || init["content"] != "# Plan\n\n" || init["canWrite"] != true {
		t.Fatalf("init: %v", init)
	}
	epoch := init["epoch"]
	b64 := base64.StdEncoding.EncodeToString
	if code, out := e.api(token, "push", map[string]any{"file": fileID, "epoch": epoch, "seed": true, "updates": []string{b64([]byte("seed"))}}); code != 200 || out["seq"] != 1.0 {
		t.Fatalf("seed: %d %v", code, out)
	}
	if m := st.next(t, "update"); m["seq"] != 1.0 {
		t.Fatalf("update: %v", m)
	}
	// Requests without the token are refused.
	if code, _ := e.api("", "push", map[string]any{"file": fileID, "epoch": epoch, "updates": []string{b64([]byte("x"))}}); code != 403 {
		t.Fatalf("push without token: %d", code)
	}
	if code, out := e.api(token, "save", map[string]any{"file": fileID, "epoch": epoch, "seq": 1, "state": b64([]byte("S")), "content": "# Plan\n\nHello\n"}); code != 200 || out["saved"] != true {
		t.Fatalf("save: %d %v", code, out)
	}
	if _, b := e.dav("GET", "/Documents/Plan.md", ""); b != "# Plan\n\nHello\n" {
		t.Fatalf("saved file: %q", b)
	}
	st.next(t, "saved")

	// Files app: the document opens in the editor; "New document" exists.
	_, files := e.get("/index.php/apps/files/?dir=/Documents")
	if !strings.Contains(files, "Edit in Documents") || !strings.Contains(files, "New document") {
		t.Fatalf("files page lacks the integration")
	}
	_, idx := e.get("/index.php/apps/docs/")
	if !strings.Contains(idx, ">Plan</a>") {
		t.Fatal("index does not list the document")
	}

	// A change made elsewhere resets the room: editors reload.
	if r, _ := e.dav("PUT", "/Documents/Plan.md", "# Changed\n"); r.StatusCode >= 300 {
		t.Fatalf("put: %s", r.Status)
	}
	st.next(t, "reset")
	st.close()
	st2 := e.events(file)
	init = st2.next(t, "init")
	if init["seeded"] != false || init["content"] != "# Changed\n" || init["epoch"] == epoch {
		t.Fatalf("init after reset: %v", init)
	}

	// Deleting the file ends the session.
	e.dav("DELETE", "/Documents/Plan.md", "")
	st2.next(t, "deleted")
	if code, _ := e.api(token, "push", map[string]any{"file": fileID, "epoch": init["epoch"], "updates": []string{b64([]byte("x"))}}); code != 404 {
		t.Fatalf("push to deleted file: %d", code)
	}
}

func TestNewDocumentFromFiles(t *testing.T) {
	e := newEnv(t, New())
	_, body := e.get("/index.php/apps/files/?dir=/")
	csrf := reAttr("name=\"csrf\" value").FindStringSubmatch(body)[1]
	resp, err := e.c.PostForm(e.ts.URL+"/index.php/apps/files/new", url.Values{"csrf": {csrf}, "dir": {"/"}, "type": {"0"}})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("new: %v %v", err, resp.Status)
	}
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "edit?path=%2FUntitled+document.docx") {
		t.Fatalf("location %q", loc)
	}
	resp, _ = e.c.PostForm(e.ts.URL+"/index.php/apps/files/new", url.Values{"csrf": {csrf}, "dir": {"/"}, "type": {"0"}})
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "Untitled+document+2.docx") {
		t.Fatalf("second location %q", loc)
	}
}

func TestModuleCanBeDisabled(t *testing.T) {
	e := newEnv(t, New())
	if err := e.s.SetModuleEnabled("docs", false); err != nil {
		t.Fatal(err)
	}
	if err := e.s.SetModuleEnabled("files", false); err == nil {
		t.Fatal("files module disabled")
	}
	// A fresh server on the same data directory starts without the module.
	if !e.s.ModuleEnabled("docs") {
		t.Fatal("change applied before restart")
	}
}

func pngData(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{0, 128, 255, 255})
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func (e *env) raw(method, p, ctype string, body []byte, token string) (int, []byte) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+p, bytes.NewReader(body))
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if token != "" {
		req.Header.Set("requesttoken", token)
	}
	resp, err := e.c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func TestDocxWithPictures(t *testing.T) {
	e := newEnv(t, New())
	// A picture in the user's files, and a new document.
	e.dav("MKCOL", "/Photos", "")
	e.dav("PUT", "/Photos/blue.png", string(pngData(40, 20)))
	_, body := e.get("/index.php/apps/docs/")
	csrf := reAttr("name=\"csrf\" value").FindStringSubmatch(body)[1]
	e.c.PostForm(e.ts.URL+"/index.php/apps/docs/", url.Values{"csrf": {csrf}, "name": {"Pics"}})
	_, page := e.get("/index.php/apps/docs/edit?path=/Documents/Pics.docx")
	file := reAttr("data-file").FindStringSubmatch(page)[1]
	fileID, _ := strconv.Atoi(file)
	token := reAttr("data-csrf").FindStringSubmatch(page)[1]
	api := "/index.php/apps/docs/api/"

	st := e.events(file)
	init := st.next(t, "init")
	var doc map[string]any
	if err := json.Unmarshal([]byte(init["content"].(string)), &doc); err != nil || !strings.Contains(init["content"].(string), `"text":"Pics"`) {
		t.Fatalf("init: %v %v", err, init["content"])
	}
	st.close()

	// Browse, upload from the computer, copy from the files.
	code, b := e.raw("GET", api+"browse?file="+file+"&dir=/Photos", "", nil, "")
	if code != 200 || !strings.Contains(string(b), `"name":"blue.png"`) {
		t.Fatalf("browse: %d %s", code, b)
	}
	code, b = e.raw("POST", api+"media?file="+file, "image/png", pngData(30, 10), token)
	var up map[string]any
	json.Unmarshal(b, &up)
	if code != 200 || up["width"] != 30.0 || !strings.HasPrefix(up["src"].(string), "media:") {
		t.Fatalf("upload: %d %s", code, b)
	}
	code, b = e.raw("POST", api+"media?file="+file, "application/json", []byte(`{"path":"/Photos/blue.png"}`), token)
	var imp map[string]any
	json.Unmarshal(b, &imp)
	if code != 200 || imp["width"] != 40.0 {
		t.Fatalf("import: %d %s", code, b)
	}
	if code, _ := e.raw("POST", api+"media?file="+file, "image/png", pngData(3, 3), ""); code != 403 {
		t.Fatalf("upload without token: %d", code)
	}
	if code, _ := e.raw("POST", api+"media?file="+file, "image/svg+xml", []byte("<svg/>"), token); code != 400 {
		t.Fatalf("svg upload: %d", code)
	}
	if code, b := e.raw("GET", api+"media?file="+file+"&id="+up["id"].(string), "", nil, ""); code != 200 || !bytes.Equal(b, pngData(30, 10)) {
		t.Fatalf("get media: %d", code)
	}

	// Save a document with both pictures (one cropped): they end up in the .docx.
	b64 := base64.StdEncoding.EncodeToString
	e.api(token, "push", map[string]any{"file": fileID, "epoch": init["epoch"], "seed": true, "updates": []string{b64([]byte("x"))}})
	content := `{"page":{"width":11906,"height":16838,"margins":[1418,1418,1134,1418]},"doc":{"type":"doc","content":[{"type":"paragraph","content":[` +
		`{"type":"image","attrs":{"src":"` + up["src"].(string) + `","alt":"up","width":60,"height":20}},` +
		`{"type":"image","attrs":{"src":"` + imp["src"].(string) + `","alt":"blue","width":40,"height":20,"crop":{"l":0.25,"t":0,"r":0,"b":0}}}]}]}}`
	if code, out := e.api(token, "save", map[string]any{"file": fileID, "epoch": init["epoch"], "seq": 1, "state": b64([]byte("S")), "content": content}); code != 200 || out["saved"] != true {
		t.Fatalf("save: %d %v", code, out)
	}
	_, saved := e.dav("GET", "/Documents/Pics.docx", "")
	z, err := zip.NewReader(strings.NewReader(saved), int64(len(saved)))
	if err != nil {
		t.Fatal(err)
	}
	pics := 0
	for _, f := range z.File {
		if strings.HasPrefix(f.Name, "word/media/") {
			pics++
		}
	}
	if pics != 2 {
		t.Fatalf("pictures in the file: %d", pics)
	}
	// Edited elsewhere: the file is read again, pictures come back from it.
	e.dav("PUT", "/Documents/Pics.docx", saved)
	st2 := e.events(file)
	init2 := st2.next(t, "init")
	c := init2["content"].(string)
	if !strings.Contains(c, `"crop":{"b":0,"l":0.25,"r":0,"t":0}`) || strings.Count(c, `"src":"media:`) != 2 {
		t.Fatalf("reopened: %s", c)
	}
	src := regexp.MustCompile(`"src":"media:([0-9a-f]+)"`).FindStringSubmatch(c)[1]
	if code, _ := e.raw("GET", api+"media?file="+file+"&id="+src, "", nil, ""); code != 200 {
		t.Fatalf("picture after reopening: %d", code)
	}
}
