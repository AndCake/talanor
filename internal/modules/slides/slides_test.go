package slides_test

import (
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"talanor/internal/modules/docs"
	"talanor/internal/modules/sheets"
	"talanor/internal/modules/slides"
	"talanor/internal/modules/slides/pptx"
	"talanor/internal/server"
)

// The three editor modules together: each file type opens in the right
// one, and the lists do not mix them up.
func TestEditorsTogether(t *testing.T) {
	s, err := server.New(server.Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0),
		Modules: []server.Module{docs.New(), sheets.New(), slides.New()}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateUser("alice", "secret", "Alice", ""); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	defer ts.Close()
	put := func(p, body string) {
		req, _ := http.NewRequest("PUT", ts.URL+"/remote.php/webdav"+p, strings.NewReader(body))
		req.SetBasicAuth("alice", "secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode >= 300 {
			t.Fatalf("put %s: %v %v", p, err, resp.Status)
		}
		resp.Body.Close()
	}
	deck, _ := pptx.Encode(pptx.New("Talk"), nil)
	put("/Talk.pptx", string(deck))
	put("/Old.slides.md", "# Old\n")
	put("/Notes.md", "# Notes\n")
	put("/Budget.csv", "a,b\n")

	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.PostForm(ts.URL+"/index.php/login", url.Values{"user": {"alice"}, "password": {"secret"}})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login: %v", err)
	}
	get := func(p string) (int, string) {
		resp, err := c.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	_, files := get("/index.php/apps/files/?dir=/")
	for _, want := range []string{
		`/apps/slides/edit?path=%2FTalk.pptx`, `/apps/docs/edit?path=%2FOld.slides.md`, `/apps/docs/edit?path=%2FNotes.md`, `/apps/sheets/edit?path=%2FBudget.csv`,
		"New document", "New spreadsheet", "New presentation",
	} {
		if !strings.Contains(files, want) {
			t.Errorf("files page lacks %q", want)
		}
	}
	for _, tab := range []string{`/apps/docs/"`, `/apps/sheets/"`, `/apps/slides/"`} {
		if strings.Contains(files, tab) {
			t.Errorf("app bar has %s", tab)
		}
	}
	if strings.Contains(files, `/apps/docs/edit?path=%2FTalk.pptx`) {
		t.Error("presentation opens in Documents")
	}
	_, docList := get("/index.php/apps/docs/")
	if !strings.Contains(docList, ">Notes</a>") || strings.Contains(docList, ">Talk</a>") {
		t.Errorf("documents list wrong")
	}
	_, slideList := get("/index.php/apps/slides/")
	if !strings.Contains(slideList, ">Talk</a>") || strings.Contains(slideList, ">Notes</a>") {
		t.Errorf("slides list wrong")
	}
	if code, page := get("/index.php/apps/slides/edit?path=/Talk.pptx"); code != 200 || !strings.Contains(page, "sl-canvas") {
		t.Errorf("slides editor: %d", code)
	}
	if code, _ := get("/index.php/apps/docs/edit?path=/Talk.pptx"); code != 404 {
		t.Errorf("documents opened a presentation: %d", code)
	}
	if code, page := get("/index.php/apps/sheets/edit?path=/Budget.csv"); code != 200 || !strings.Contains(page, "sh-grid") {
		t.Errorf("sheets editor: %d", code)
	}
	for _, a := range []string{"docs/assets/docs.js", "sheets/assets/sheets.css", "slides/assets/slides.js.LICENSES.txt"} {
		if code, _ := get("/index.php/apps/" + a); code != 200 {
			t.Errorf("asset %s: %d", a, code)
		}
	}
	// New presentation from the module page gets the double extension once.
	_, page := get("/index.php/apps/slides/")
	csrf := strings.SplitN(strings.SplitN(page, `name="csrf" value="`, 2)[1], `"`, 2)[0]
	resp, _ = c.PostForm(ts.URL+"/index.php/apps/slides/", url.Values{"csrf": {csrf}, "name": {"Pitch"}})
	if loc := resp.Header.Get("Location"); !strings.HasSuffix(loc, "path=%2FDocuments%2FPitch.pptx") {
		t.Errorf("new presentation at %q", loc)
	}
}
