package docs

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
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

	"gonext/internal/server"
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

	// App bar entry and the index page.
	_, body := e.get("/index.php/apps/docs/")
	if !strings.Contains(body, `>Documents</a>`) || !strings.Contains(body, "No documents yet") {
		t.Fatalf("index:\n%s", body)
	}
	csrf := reAttr("name=\"csrf\" value").FindStringSubmatch(body)
	if csrf == nil {
		t.Fatal("no csrf token")
	}
	// Create a document: it lands in /Documents and opens the editor.
	resp, err := e.c.PostForm(e.ts.URL+"/index.php/apps/docs/", url.Values{"csrf": {csrf[1]}, "name": {"Plan"}})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create: %v %v", err, resp.Status)
	}
	loc := resp.Header.Get("Location")
	if !strings.Contains(loc, "/apps/docs/edit?path=%2FDocuments%2FPlan.md") {
		t.Fatalf("location %q", loc)
	}
	if _, b := e.dav("GET", "/Documents/Plan.md", ""); b != "# Plan\n\n" {
		t.Fatalf("new file: %q", b)
	}
	u, _ := url.Parse(loc)
	_, page := e.get(u.RequestURI())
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
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "edit?path=%2FUntitled+document.md") {
		t.Fatalf("location %q", loc)
	}
	resp, _ = e.c.PostForm(e.ts.URL+"/index.php/apps/files/new", url.Values{"csrf": {csrf}, "dir": {"/"}, "type": {"0"}})
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "Untitled+document+2.md") {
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
