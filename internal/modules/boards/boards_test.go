package boards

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

	"talanor/internal/server"
)

type env struct {
	t  *testing.T
	ts *httptest.Server
	c  *http.Client
}

func newEnv(t *testing.T) *env {
	t.Helper()
	s, err := server.New(server.Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), Modules: []server.Module{New()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.CreateUser("alice", "secret", "Alice", ""); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.PostForm(ts.URL+"/index.php/login", url.Values{"user": {"alice"}, "password": {"secret"}})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login: %v", err)
	}
	resp.Body.Close()
	return &env{t: t, ts: ts, c: c}
}

func (e *env) get(p string) string {
	e.t.Helper()
	resp, err := e.c.Get(e.ts.URL + p)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func (e *env) dav(method, p, body string) (int, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+"/remote.php/webdav"+p, strings.NewReader(body))
	req.SetBasicAuth("alice", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (e *env) api(csrf, name string, body map[string]any) (int, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", e.ts.URL+"/index.php/apps/boards/api/"+name, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("requesttoken", csrf)
	resp, err := e.c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (e *env) firstEvent(file, want string) map[string]any {
	e.t.Helper()
	resp, err := e.c.Get(e.ts.URL + "/index.php/apps/boards/api/events?file=" + file + "&client=c1")
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	done := make(chan map[string]any, 1)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		typ := ""
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "event: ") {
				typ = line[7:]
			} else if strings.HasPrefix(line, "data: ") && typ == want {
				var m map[string]any
				json.Unmarshal([]byte(line[6:]), &m)
				done <- m
				return
			}
		}
	}()
	select {
	case m := <-done:
		return m
	case <-time.After(3 * time.Second):
		e.t.Fatalf("no %s event", want)
	}
	return nil
}

var attr = func(name string) *regexp.Regexp { return regexp.MustCompile(name + `="([^"]*)"`) }

func TestBoards(t *testing.T) {
	e := newEnv(t)
	idx := e.get("/index.php/apps/boards/")
	csrf := attr(`name="csrf" value`).FindStringSubmatch(idx)[1]
	resp, err := e.c.PostForm(e.ts.URL+"/index.php/apps/boards/", url.Values{"csrf": {csrf}, "name": {"Ideas"}})
	if err != nil || resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "Ideas.excalidraw") {
		t.Fatalf("create: %v %v", err, resp.Header.Get("Location"))
	}
	if _, b := e.dav("GET", "/Documents/Ideas.excalidraw", ""); !strings.Contains(b, `"type": "excalidraw"`) {
		t.Fatalf("new board: %s", b)
	}
	files := e.get("/index.php/apps/files/?dir=/Documents")
	if !strings.Contains(files, "New whiteboard") || !strings.Contains(files, "Edit in Whiteboards") {
		t.Fatal("Files integration missing")
	}

	// A board from Excalidraw, with an element type the editor only keeps.
	src := `{"type":"excalidraw","version":2,"source":"https://excalidraw.com","elements":[{"id":"a","type":"rectangle","x":1,"y":2,"width":30,"height":40},{"id":"f","type":"frame","x":0,"y":0,"width":500,"height":400,"name":"Frame 1"}],"appState":{"viewBackgroundColor":"#fafafa"},"files":{}}`
	e.dav("PUT", "/Documents/Import.excalidraw", src)
	page := e.get("/index.php/apps/boards/edit?path=/Documents/Import.excalidraw")
	if !strings.Contains(page, "assets/boards.js") || !strings.Contains(page, `id="bd-svg"`) {
		t.Fatal("editor page")
	}
	file := attr("data-file").FindStringSubmatch(page)[1]
	fid, _ := strconv.Atoi(file)
	token := attr("data-csrf").FindStringSubmatch(page)[1]
	init := e.firstEvent(file, "init")
	if init["content"] != src || init["canWrite"] != true {
		t.Fatalf("init: %v", init)
	}
	b64 := base64.StdEncoding.EncodeToString
	if code, out := e.api(token, "push", map[string]any{"file": fid, "epoch": init["epoch"], "seed": true, "updates": []string{b64([]byte("seed"))}}); code != 200 {
		t.Fatalf("seed: %d %v", code, out)
	}
	// Saving writes the editor's JSON, indented; broken JSON is refused.
	saved := `{"type":"excalidraw","version":2,"elements":[{"id":"a","type":"rectangle","x":5,"y":2,"width":30,"height":40}],"appState":{},"files":{}}`
	if code, out := e.api(token, "save", map[string]any{"file": fid, "epoch": init["epoch"], "seq": 1, "state": b64([]byte("S")), "content": saved}); code != 200 || out["saved"] != true {
		t.Fatalf("save: %d %v", code, out)
	}
	if _, b := e.dav("GET", "/Documents/Import.excalidraw", ""); !strings.Contains(b, "\n  \"elements\": [\n") || !strings.Contains(b, `"x": 5`) {
		t.Fatalf("saved: %s", b)
	}
	if code, _ := e.api(token, "save", map[string]any{"file": fid, "epoch": init["epoch"], "seq": 1, "state": b64([]byte("S")), "content": "{broken"}); code == 200 {
		t.Fatal("broken board saved")
	}
}

func TestDecodeEncode(t *testing.T) {
	if c, _, err := decode("x.excalidraw", nil, nil); err != nil || c != Empty {
		t.Fatalf("empty file: %q %v", c, err)
	}
	if _, _, err := decode("x.excalidraw", []byte(`{"type":"tldraw"}`), nil); err == nil {
		t.Fatal("foreign type accepted")
	}
	if _, err := encode("x.excalidraw", []byte(`[1,2`), nil); err == nil {
		t.Fatal("invalid JSON encoded")
	}
}
