package sheets

import (
	"archive/zip"
	"bufio"
	"bytes"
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

	"talanor/internal/modules/sheets/xlsx"
	"talanor/internal/server"
)

type env struct {
	t  *testing.T
	ts *httptest.Server
	c  *http.Client
}

func newEnv(t *testing.T) *env {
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
	if resp, err := c.PostForm(ts.URL+"/index.php/login", url.Values{"user": {"alice"}, "password": {"secret"}}); err != nil || resp.StatusCode != 303 {
		t.Fatalf("login: %v", err)
	}
	return &env{t, ts, c}
}

func (e *env) dav(method, p string, body []byte) []byte {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+"/remote.php/webdav"+p, bytes.NewReader(body))
	req.SetBasicAuth("alice", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode >= 300 {
		e.t.Fatalf("%s %s: %v %v", method, p, err, resp.Status)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return b
}

func (e *env) page(p string) (file int64, csrf string) {
	e.t.Helper()
	resp, err := e.c.Get(e.ts.URL + p)
	if err != nil || resp.StatusCode != 200 {
		e.t.Fatalf("page %s: %v %v", p, err, resp.Status)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	f := regexp.MustCompile(`data-file="(\d+)"`).FindStringSubmatch(string(b))
	c := regexp.MustCompile(`data-csrf="([^"]+)"`).FindStringSubmatch(string(b))
	if f == nil || c == nil {
		e.t.Fatalf("no editor in %s", p)
	}
	n, _ := strconv.ParseInt(f[1], 10, 64)
	return n, c[1]
}

func (e *env) init(file int64) map[string]any {
	e.t.Helper()
	resp, err := e.c.Get(e.ts.URL + "/index.php/apps/sheets/api/events?client=t1&file=" + strconv.FormatInt(file, 10))
	if err != nil || resp.StatusCode != 200 {
		e.t.Fatalf("events: %v %v", err, resp.Status)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	done := time.After(3 * time.Second)
	for sc.Scan() {
		select {
		case <-done:
			e.t.Fatal("no init")
		default:
		}
		if line := sc.Text(); strings.HasPrefix(line, "data: ") {
			var m map[string]any
			json.Unmarshal([]byte(line[6:]), &m)
			return m
		}
	}
	e.t.Fatal("stream ended")
	return nil
}

func (e *env) api(csrf, name string, body map[string]any) (int, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", e.ts.URL+"/index.php/apps/sheets/api/"+name, bytes.NewReader(b))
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

func TestXLSXEndToEnd(t *testing.T) {
	e := newEnv(t)
	// "New spreadsheet" in Files creates a valid, empty .xlsx.
	resp, _ := e.c.Get(e.ts.URL + "/index.php/apps/files/?dir=/")
	b, _ := io.ReadAll(resp.Body)
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(string(b))[1]
	resp, err := e.c.PostForm(e.ts.URL+"/index.php/apps/files/new", url.Values{"csrf": {csrf}, "dir": {"/"}, "type": {"0"}, "name": {"Budget"}})
	if err != nil || !strings.Contains(resp.Header.Get("Location"), "/apps/sheets/edit?path=%2FBudget.xlsx") {
		t.Fatalf("new: %v %q", err, resp.Header.Get("Location"))
	}
	if wb, _, err := xlsx.Decode(e.dav("GET", "/Budget.xlsx", nil)); err != nil || len(wb.Sheets) != 1 {
		t.Fatalf("new file: %v", err)
	}

	file, token := e.page("/index.php/apps/sheets/edit?path=/Budget.xlsx")
	init := e.init(file)
	var model xlsx.Workbook
	if err := json.Unmarshal([]byte(init["content"].(string)), &model); err != nil || model.Sheets[0].Name != "Sheet1" {
		t.Fatalf("init content: %v %v", err, init["content"])
	}
	epoch := init["epoch"]
	b64 := base64.StdEncoding.EncodeToString
	if code, out := e.api(token, "push", map[string]any{"file": file, "epoch": epoch, "seed": true, "updates": []string{b64([]byte("x"))}}); code != 200 {
		t.Fatalf("seed: %d %v", code, out)
	}
	content := `{"sheets":[{"name":"Data","cells":{"0:0":"Total","0:1":"=2*21"},"values":{"0:1":42},"styles":{"0:0":{"b":true}}},{"name":"Two","cells":{"0:0":"x"}}]}`
	if code, out := e.api(token, "save", map[string]any{"file": file, "epoch": epoch, "seq": 1, "state": b64([]byte("S")), "content": content}); code != 200 || out["saved"] != true {
		t.Fatalf("save: %d %v", code, out)
	}
	wb, unsupported, err := xlsx.Decode(e.dav("GET", "/Budget.xlsx", nil))
	if err != nil || len(unsupported) > 0 || len(wb.Sheets) != 2 || wb.Sheets[0].Cells["0:1"] != "=2*21" || wb.Sheets[0].Values["0:1"] != 42.0 || !wb.Sheets[0].Styles["0:0"].Bold {
		t.Fatalf("saved file: %v %v %+v", err, unsupported, wb.Sheets[0])
	}
	if code, _ := e.api(token, "save", map[string]any{"file": file, "epoch": epoch, "seq": 1, "state": b64([]byte("S")), "content": "not json"}); code == 200 {
		t.Fatal("invalid content saved")
	}

	// A file with a chart opens read only; pushes are refused; a copy can be made.
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	data, _ := xlsx.Encode(&xlsx.Workbook{Sheets: []*xlsx.Sheet{{Name: "S", Cells: map[string]string{"0:0": "1"}}}})
	zr, _ := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	for _, f := range zr.File {
		w, _ := z.Create(f.Name)
		rc, _ := f.Open()
		io.Copy(w, rc)
		rc.Close()
	}
	w, _ := z.Create("xl/charts/chart1.xml")
	w.Write([]byte("<chart/>"))
	z.Close()
	e.dav("PUT", "/Chart.xlsx", buf.Bytes())
	file2, token2 := e.page("/index.php/apps/sheets/edit?path=/Chart.xlsx")
	init2 := e.init(file2)
	if init2["canWrite"] != false || !strings.Contains(init2["notice"].(string), "charts") {
		t.Fatalf("read only: %v", init2)
	}
	if code, _ := e.api(token2, "push", map[string]any{"file": file2, "epoch": init2["epoch"], "seed": true, "updates": []string{b64([]byte("x"))}}); code != 403 {
		t.Fatalf("push into read-only file: %d", code)
	}
	code, out := e.api(token2, "saveas", map[string]any{"file": file2, "name": "Chart (editable).xlsx", "content": init2["content"]})
	if code != 200 || !strings.Contains(out["url"].(string), "Chart+%28editable%29.xlsx") {
		t.Fatalf("saveas: %d %v", code, out)
	}
	if wb, unsupported, err := xlsx.Decode(e.dav("GET", "/Chart (editable).xlsx", nil)); err != nil || len(unsupported) > 0 || wb.Sheets[0].Cells["0:0"] != "1" {
		t.Fatalf("copy: %v %v", err, unsupported)
	}

	// CSV stays CSV; converting creates an .xlsx next to it.
	e.dav("PUT", "/Plain.csv", []byte("a,b\n1,2\n"))
	file3, token3 := e.page("/index.php/apps/sheets/edit?path=/Plain.csv")
	if init3 := e.init(file3); init3["content"] != "a,b\n1,2\n" || init3["canWrite"] != true {
		t.Fatalf("csv init: %v", init3)
	}
	if code, out := e.api(token3, "saveas", map[string]any{"file": file3, "name": "Plain.xlsx", "content": `{"sheets":[{"name":"Sheet1","cells":{"0:0":"a"}}]}`}); code != 200 || out["path"] != "/Plain.xlsx" {
		t.Fatalf("convert: %d %v", code, out)
	}
	if code, _ := e.api(token3, "saveas", map[string]any{"file": file3, "name": "../evil.xlsx", "content": "{}"}); code == 200 {
		// path.Base strips the directory; an invalid model must still be refused
		t.Fatal("invalid save-as accepted")
	}
}
