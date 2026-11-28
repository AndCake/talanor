package forms

import (
	"encoding/json"
	"html"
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
	t    *testing.T
	s    *server.Server
	ts   *httptest.Server
	c    *http.Client // alice, logged in
	anon *http.Client
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func newEnv(t *testing.T) *env {
	t.Helper()
	s, err := server.New(server.Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), Modules: []server.Module{New()}})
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
	c := &http.Client{Jar: jar, CheckRedirect: noRedirect}
	resp, err := c.PostForm(ts.URL+"/index.php/login", url.Values{"user": {"alice"}, "password": {"secret"}})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login: %v %v", err, resp.Status)
	}
	resp.Body.Close()
	return &env{t: t, s: s, ts: ts, c: c, anon: &http.Client{CheckRedirect: noRedirect}}
}

func (e *env) do(c *http.Client, method, p, ctype, body string, hdr ...string) (*http.Response, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+p, strings.NewReader(body))
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (e *env) fill(vals url.Values, status int) string {
	e.t.Helper()
	resp, body := e.do(e.anon, "POST", "/index.php/form/"+e.slug(), "application/x-www-form-urlencoded", vals.Encode())
	if resp.StatusCode != status {
		e.t.Fatalf("fill: %d, want %d\n%s", resp.StatusCode, status, body)
	}
	return body
}

var slugCache string

func (e *env) slug() string { return slugCache }

func contains(t *testing.T, body string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(body, s) {
			t.Fatalf("missing %q in:\n%s", s, body)
		}
	}
}

func notContains(t *testing.T, body string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if strings.Contains(body, s) {
			t.Fatalf("unexpected %q in:\n%s", s, body)
		}
	}
}

// hiddenFields returns the hidden inputs of a fill page as form values.
func hiddenFields(body string) url.Values {
	out := url.Values{}
	for _, m := range regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`).FindAllStringSubmatch(body, -1) {
		out.Add(html.UnescapeString(m[1]), html.UnescapeString(m[2]))
	}
	return out
}

func leadsDef() Def {
	return Def{Sections: []Section{
		{ID: "s1", Title: "About you", Questions: []Question{
			{ID: "name", Type: "text", Label: "Name", Required: true},
			{ID: "kind", Type: "choice", Label: "You are", Required: true, Options: []Option{{Label: "Company", Goto: "s2"}, {Label: "Private", Goto: "s3"}}},
		}},
		{ID: "s2", Title: "Your company", Next: "submit", Questions: []Question{
			{ID: "company", Type: "text", Label: "Company name", Required: true},
			{ID: "size", Type: "number", Label: "Employees"},
		}},
		{ID: "s3", Title: "Private", Questions: []Question{
			{ID: "rate", Type: "scale", Label: "How happy are you?", Min: 1, Max: 5},
			{ID: "likes", Type: "checkboxes", Label: "Interests", Options: []Option{{Label: "A"}, {Label: "B"}, {Label: "=1+1"}}},
		}},
	}}
}

func TestModel(t *testing.T) {
	d := leadsDef()
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	if p := d.Path(Answers{"kind": {"Company"}}, -1); len(p) != 2 || p[1] != 1 {
		t.Fatalf("company path: %v", p)
	}
	if p := d.Path(Answers{"kind": {"Private"}}, -1); len(p) != 2 || p[1] != 2 {
		t.Fatalf("private path: %v", p)
	}
	// Answers to sections that are not on the path are dropped.
	out, bad, errs := d.Final(Answers{"name": {" Ann "}, "kind": {"Company"}, "company": {"ACME"}, "rate": {"4"}})
	if bad != -1 || out["rate"] != nil || out.get("name") != "Ann" {
		t.Fatalf("final: %v %d %v", out, bad, errs)
	}
	if _, bad, errs = d.Final(Answers{"name": {"Ann"}, "kind": {"Company"}}); bad != 1 || errs["company"] == "" {
		t.Fatalf("missing required answer: %d %v", bad, errs)
	}
	if _, bad, errs = d.Final(Answers{"name": {"Ann"}, "kind": {"Somebody"}}); bad != 0 || errs["kind"] == "" {
		t.Fatalf("unknown option: %d %v", bad, errs)
	}
	back := leadsDef()
	back.Sections[2].Next = "s1"
	if err := back.Validate(); err == nil || !strings.Contains(err.Error(), "not after it") {
		t.Fatalf("backward jump: %v", err)
	}
	bad2 := leadsDef()
	bad2.Sections[1].Questions[0].ID = "name"
	if err := bad2.Validate(); err == nil {
		t.Fatal("duplicate id accepted")
	}
}

func TestConditions(t *testing.T) {
	d := Def{Sections: []Section{
		{ID: "s1", Questions: []Question{
			{ID: "pets", Type: "checkboxes", Label: "Pets", Options: []Option{{Label: "Dog"}, {Label: "Cat"}}},
			{ID: "dogname", Type: "text", Label: "Dog's name", Required: true, Show: &Cond{Rules: []Rule{{Q: "pets", Op: "is", Value: "dog"}}}},
			{ID: "age", Type: "number", Label: "Age"},
			{ID: "school", Type: "choice", Label: "School", Show: &Cond{Rules: []Rule{{Q: "age", Op: "lt", Value: "18"}}},
				Options: []Option{{Label: "Yes", Goto: "s2"}, {Label: "No"}}},
			{ID: "why", Type: "text", Label: "Why?", Required: true,
				Show: &Cond{Any: true, Rules: []Rule{{Q: "dogname", Op: "contains", Value: "rex"}, {Q: "school", Op: "is", Value: "No"}}}},
		}},
		{ID: "s2", Questions: []Question{{ID: "class", Type: "text", Label: "Class", Show: &Cond{Rules: []Rule{{Q: "school", Op: "answered"}}}}}},
	}}
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	// Hidden questions are not required and their answers are dropped.
	a := Answers{"pets": {"Cat"}, "dogname": {"Rex"}, "age": {"40"}, "school": {"Yes"}}
	if errs := d.checkSection(0, a); len(errs) != 0 || a["dogname"] != nil || a["school"] != nil {
		t.Fatalf("hidden: %v %v", errs, a)
	}
	// A hidden branching question doesn't jump.
	if p := d.Path(Answers{"age": {"40"}, "school": {"Yes"}}, -1); len(p) != 2 {
		t.Fatalf("path with hidden jump: %v", p)
	}
	if p := d.Path(Answers{"age": {"12"}, "school": {"Yes"}}, -1); len(p) != 2 || p[1] != 1 {
		t.Fatalf("path with jump: %v", p)
	}
	// Shown questions are required; "any" needs one rule.
	a = Answers{"pets": {"Dog", "Cat"}, "age": {"12,5"}, "school": {"No"}}
	errs := d.checkSection(0, a)
	if errs["dogname"] == "" || errs["why"] == "" || len(errs) != 2 {
		t.Fatalf("shown: %v", errs)
	}
	a = Answers{"pets": {"Dog"}, "dogname": {"T-Rex"}, "why": {"because"}}
	if errs := d.checkSection(0, a); len(errs) != 0 || a.get("why") != "because" {
		t.Fatalf("contains: %v %v", errs, a)
	}
	// Conditions may only use earlier questions.
	d.Sections[0].Questions[0].Show = &Cond{Rules: []Rule{{Q: "age", Op: "answered"}}}
	if err := d.Validate(); err == nil || !strings.Contains(err.Error(), "before it") {
		t.Fatalf("later question: %v", err)
	}
	d.Sections[0].Questions[0].Show = &Cond{Rules: []Rule{{Q: "", Op: "is"}}}
	if err := d.Validate(); err != nil || d.Sections[0].Questions[0].Show != nil {
		t.Fatalf("empty rules: %v", err)
	}
}

func TestAppendToExistingWorkbook(t *testing.T) {
	f := &form{Access: "public", Def: leadsDef()}
	wb := &xlsx.Workbook{Sheets: []*xlsx.Sheet{
		{Name: "Summary", Cells: map[string]string{"0:0": "=COUNTA(Responses!B:B)-1"}, Values: map[string]any{"0:0": 1.0}},
		{Name: "Responses", Cells: map[string]string{"0:0": "Note", "0:1": "Name", "1:0": "kept", "1:1": "Bob"}},
	}}
	when := time.Date(2026, 11, 21, 15, 30, 0, 0, time.UTC)
	wb, err := appendRows(wb, "responses", f, []pending{{created: when, answers: Answers{"name": {"007"}, "kind": {"Private"}, "likes": {"A", "=1+1"}, "rate": {"4"}}}}, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	data, err := xlsx.Encode(wb)
	if err != nil {
		t.Fatal(err)
	}
	wb, unsup, err := xlsx.Decode(data)
	if err != nil || len(unsup) > 0 {
		t.Fatal(err, unsup)
	}
	if len(wb.Sheets) != 2 || wb.Sheets[0].Cells["0:0"] != "=COUNTA(Responses!B:B)-1" {
		t.Fatalf("other sheet changed: %+v", wb.Sheets[0])
	}
	sh := wb.Sheets[1]
	// Existing columns are reused, new ones added after them.
	want := map[string]string{"1:0": "kept", "1:1": "Bob", "0:2": "Submitted", "0:3": "You are", "2:1": "'007", "2:3": "Private",
		"2:7": "A, =1+1", "2:6": "4"}
	heads := map[string]string{}
	for k, v := range sh.Cells {
		if strings.HasPrefix(k, "0:") {
			heads[v] = k
		}
	}
	if heads["Company name"] == "" || heads["Interests"] != "0:7" {
		t.Fatalf("headers: %v", heads)
	}
	for k, v := range want {
		if sh.Cells[k] != v {
			t.Errorf("cell %s = %q, want %q", k, sh.Cells[k], v)
		}
	}
	if !strings.HasPrefix(sh.Cells["2:2"], "46347.6") || sh.Styles["2:2"] == nil || !strings.Contains(sh.Styles["2:2"].NumFmt, "yy") {
		t.Errorf("timestamp: %q %+v", sh.Cells["2:2"], sh.Styles["2:2"])
	}
}

func TestFormsEndToEnd(t *testing.T) {
	e := newEnv(t)
	resp, _ := e.do(e.c, "GET", "/index.php/apps/forms/", "", "")
	if resp.StatusCode != 200 {
		t.Fatalf("list: %d", resp.StatusCode)
	}
	_, page := e.do(e.c, "GET", "/index.php/apps/forms/", "", "")
	contains(t, page, "No forms yet", "Forms")
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page)[1]
	resp, _ = e.do(e.c, "POST", "/index.php/apps/forms/", "application/x-www-form-urlencoded", url.Values{"csrf": {csrf}, "action": {"new"}}.Encode())
	editURL := resp.Header.Get("Location")
	if resp.StatusCode != 303 || !strings.Contains(editURL, "edit?id=") {
		t.Fatalf("new form: %d %s", resp.StatusCode, editURL)
	}
	editURL = strings.TrimPrefix(editURL, e.ts.URL)
	_, page = e.do(e.c, "GET", editURL, "", "")
	contains(t, page, `id="forms-editor"`, "assets/editor.mjs")
	var d editorData
	if err := json.Unmarshal([]byte(html.UnescapeString(regexp.MustCompile(`data-form="([^"]+)"`).FindStringSubmatch(page)[1])), &d); err != nil {
		t.Fatal(err)
	}
	slugCache = d.Link[strings.LastIndex(d.Link, "/")+1:]
	resp, js := e.do(e.c, "GET", "/index.php/apps/forms/assets/editor.mjs", "", "")
	if resp.StatusCode != 200 || !strings.Contains(js, "api/save") {
		t.Fatalf("editor script: %d", resp.StatusCode)
	}

	save := func(d editorData, status int) editorData {
		t.Helper()
		b, _ := json.Marshal(d)
		resp, body := e.do(e.c, "POST", "/index.php/apps/forms/api/save", "application/json", string(b), "requesttoken", csrf)
		if resp.StatusCode != status {
			t.Fatalf("save: %d, want %d: %s", resp.StatusCode, status, body)
		}
		var out editorData
		json.Unmarshal([]byte(body), &out)
		if status != 200 {
			out.Target = body
		}
		return out
	}
	d.Title, d.Target, d.Def, d.Open = "Leads", "Forms/Leads", leadsDef(), false
	// "Employees" only for Ann (an answer of an earlier section).
	d.Def.Sections[1].Questions[1].Show = &Cond{Rules: []Rule{{Q: "name", Op: "is", Value: "ann"}}}
	broken := d
	broken.Def = leadsDef()
	broken.Def.Sections[2].Next = "s2"
	contains(t, save(broken, 400).Target, "not after it")
	resp, _ = e.do(e.c, "POST", "/index.php/apps/forms/api/save", "application/json", `{}`)
	if resp.StatusCode != 403 {
		t.Fatalf("save without token: %d", resp.StatusCode)
	}
	d = save(d, 200)
	if d.Target != "/Forms/Leads.xlsx" || d.Title != "Leads" {
		t.Fatalf("saved: %+v", d)
	}

	// Closed: visitors are told; the owner can preview.
	_, page = e.do(e.anon, "GET", "/index.php/form/"+e.slug(), "", "")
	contains(t, page, "not accepting responses")
	_, page = e.do(e.c, "GET", "/index.php/form/"+e.slug(), "", "")
	contains(t, page, "About you", `name="a.name"`, "Made with Talanor", "/apps/forms/assets/fill.mjs")
	notContains(t, page, "Log out", `aria-label="Apps"`) // no app bar, even for a logged in owner
	resp, js = e.do(e.anon, "GET", "/index.php/apps/forms/assets/fill.mjs", "", "")
	if resp.StatusCode != 200 || !strings.Contains(js, "data") {
		t.Fatalf("fill script: %d", resp.StatusCode)
	}
	d.Open = true
	d = save(d, 200)

	// Section 1: the required answer is checked, then "Company" jumps to section 2.
	_, page = e.do(e.anon, "GET", "/index.php/form/"+e.slug(), "", "")
	contains(t, page, "Leads", "About you", `name="a.name"`, `value="Company"`, ">Next<")
	notContains(t, page, "Log out")
	page = e.fill(url.Values{"at": {"0"}, "a.kind": {"Company"}}, 400)
	contains(t, page, "This question is required", `value="Company" checked`)
	page = e.fill(url.Values{"at": {"0"}, "a.name": {"Ann"}, "a.kind": {"Company"}}, 200)
	contains(t, page, "Your company", `name="a.company"`, ">Submit<", ">Back<", `data-q="size" data-show="`)
	if regexp.MustCompile(`data-q="size" data-show="[^"]*" hidden`).MatchString(page) {
		t.Fatal("Employees should be shown for Ann")
	}
	h := hiddenFields(page)
	if h.Get("a.name") != "Ann" || h.Get("at") != "1" {
		t.Fatalf("hidden answers: %v", h)
	}
	// Back keeps the answers.
	back := hiddenFields(page)
	back.Set("go", "back")
	contains(t, e.fill(back, 200), `name="a.name" value="Ann"`)
	// A section that is not on the path can't be reached by editing "at".
	tamper := hiddenFields(page)
	tamper.Set("at", "2")
	tamper.Set("a.rate", "3")
	contains(t, e.fill(tamper, 200), "Your company")
	// Submitting stores the response and writes the spreadsheet; the
	// answer to the private section (sent along by hand) is dropped.
	h.Set("a.company", "ACME")
	h.Set("a.size", "12")
	h.Set("a.rate", "3")
	h.Set("go", "next")
	contains(t, e.fill(h, 200), "Thank you! Your response was recorded.")

	// Second response through the private section.
	page = e.fill(url.Values{"at": {"0"}, "a.name": {"Bea"}, "a.kind": {"Private"}}, 200)
	contains(t, page, "How happy", `name="a.likes"`)
	h = hiddenFields(page)
	h["a.likes"] = []string{"A", "=1+1"}
	h.Set("a.rate", "5")
	contains(t, e.fill(h, 200), "Thank you")
	h.Set("website", "http://spam")
	e.fill(h, http.StatusTooManyRequests)

	sheet := func() *xlsx.Sheet {
		t.Helper()
		req, _ := http.NewRequest("GET", e.ts.URL+"/remote.php/webdav/Forms/Leads.xlsx", nil)
		req.SetBasicAuth("alice", "secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("spreadsheet: %v %v", err, resp.Status)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		wb, _, err := xlsx.Decode(data)
		if err != nil {
			t.Fatal(err)
		}
		return wb.Sheets[0]
	}
	sh := sheet()
	want := map[string]string{"0:0": "Submitted", "0:1": "Name", "0:2": "You are", "0:3": "Company name", "0:4": "Employees", "0:5": "How happy are you?",
		"0:6": "Interests", "1:1": "Ann", "1:2": "Company", "1:3": "ACME", "1:4": "12", "1:5": "", "2:1": "Bea", "2:5": "5", "2:6": "A, =1+1"}
	for k, v := range want {
		if got := strings.TrimPrefix(sh.Cells[k], "'"); got != v {
			t.Errorf("cell %s = %q, want %q", k, got, v)
		}
	}
	if sh.Name != "Responses" {
		t.Errorf("sheet %q", sh.Name)
	}

	// Responses page and list.
	_, page = e.do(e.c, "GET", "/index.php/apps/forms/responses?id="+itoa(d.ID), "", "")
	contains(t, page, "2 responses", "ACME", "Bea", "/Forms/Leads.xlsx")
	notContains(t, page, "not in the file yet")
	_, page = e.do(e.c, "GET", "/index.php/apps/forms/", "", "")
	contains(t, page, "Leads", "2 responses")

	// A file that can't be read as a spreadsheet is never overwritten: the
	// response waits, the owner sees why and writes it after fixing the file.
	req, _ := http.NewRequest("PUT", e.ts.URL+"/remote.php/webdav/Forms/Other.xlsx", strings.NewReader("not a spreadsheet"))
	req.SetBasicAuth("alice", "secret")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode/100 != 2 {
		t.Fatalf("PUT: %v", err)
	}
	d.Target = "/Forms/Other.xlsx"
	d = save(d, 200)
	page = e.fill(url.Values{"at": {"0"}, "a.name": {"Cy"}, "a.kind": {"Company"}}, 200)
	contains(t, page, `data-q="size" data-show="`, `data-q="size"`)
	if !regexp.MustCompile(`data-q="size" data-show="[^"]*" hidden`).MatchString(page) {
		t.Fatal("Employees should be hidden for Cy")
	}
	h = hiddenFields(page)
	h.Set("a.company", "Cyco")
	contains(t, e.fill(h, 200), "Thank you")
	_, page = e.do(e.c, "GET", "/index.php/apps/forms/responses?id="+itoa(d.ID), "", "")
	contains(t, page, "1 response is not in the file yet", "not an .xlsx file", "Write to the file now")
	req, _ = http.NewRequest("DELETE", e.ts.URL+"/remote.php/webdav/Forms/Other.xlsx", nil)
	req.SetBasicAuth("alice", "secret")
	http.DefaultClient.Do(req)
	resp, _ = e.do(e.c, "POST", "/index.php/apps/forms/responses?id="+itoa(d.ID), "application/x-www-form-urlencoded", url.Values{"csrf": {csrf}, "action": {"flush"}}.Encode())
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "msg=") {
		t.Fatalf("flush: %s", loc)
	}
	_, page = e.do(e.c, "GET", "/index.php/apps/forms/responses?id="+itoa(d.ID), "", "")
	notContains(t, page, "not in the file yet")

	// Only for accounts: visitors must log in, the user name is recorded.
	d.Access = "users"
	d = save(d, 200)
	resp, _ = e.do(e.anon, "GET", "/index.php/form/"+e.slug(), "", "")
	if resp.StatusCode != 303 || !strings.Contains(resp.Header.Get("Location"), "login") {
		t.Fatalf("users only: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Stale editor windows don't overwrite newer versions.
	old := d
	old.Updated = d.Updated - 10
	contains(t, save(old, 400).Target, "another window")

	// Deleting the form keeps the spreadsheet.
	e.do(e.c, "POST", "/index.php/apps/forms/api/delete", "application/x-www-form-urlencoded", url.Values{"csrf": {csrf}, "id": {itoa(d.ID)}}.Encode())
	resp, _ = e.do(e.anon, "GET", "/index.php/form/"+e.slug(), "", "")
	if resp.StatusCode != 404 {
		t.Fatalf("deleted form: %d", resp.StatusCode)
	}
	sheet()
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
