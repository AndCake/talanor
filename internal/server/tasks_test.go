package server

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type taskAPI struct {
	t    *testing.T
	e    *testEnv
	hdr  map[string]string
	base string
}

func newTaskAPI(t *testing.T, e *testEnv, user, pass string) *taskAPI {
	cookie, _ := e.webLogin(t, user, pass)
	a := &taskAPI{t: t, e: e.as("", ""), hdr: map[string]string{"Cookie": cookie["Cookie"]}, base: "/index.php/apps/tasks/api/"}
	var s struct{ CSRF, User string }
	a.call("GET", "session", "", 200, &s)
	if s.CSRF == "" || s.User != user {
		t.Fatalf("session: %+v", s)
	}
	a.hdr["requesttoken"] = s.CSRF
	a.hdr["Content-Type"] = "application/json"
	return a
}

func (a *taskAPI) call(method, path, body string, status int, out any) string {
	a.t.Helper()
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	b := a.e.expect(method, a.base+path+sep+"tz=Europe/Berlin", body, a.hdr, status)
	if out != nil {
		if err := json.Unmarshal([]byte(b), out); err != nil {
			a.t.Fatalf("%s %s: %v\n%s", method, path, err, b)
		}
	}
	return b
}

type changesRes struct {
	Board   taskBoard   `json:"board"`
	Full    bool        `json:"full"`
	Items   []*taskItem `json:"items"`
	Deleted []string    `json:"deleted"`
}

func (a *taskAPI) changes(board string, since int64) changesRes {
	a.t.Helper()
	var r changesRes
	a.call("GET", fmt.Sprintf("boards/%s/changes?since=%d", board, since), "", 200, &r)
	return r
}

type opsRes struct {
	Results []taskOpResult `json:"results"`
	Token   int64          `json:"token"`
}

func (a *taskAPI) ops(board string, ops ...map[string]any) opsRes {
	a.t.Helper()
	body, _ := json.Marshal(map[string]any{"ops": ops})
	var r opsRes
	a.call("POST", "boards/"+board+"/ops", string(body), 200, &r)
	return r
}

func byTitle(items []*taskItem, title string) *taskItem {
	for _, it := range items {
		if it.Title == title {
			return it
		}
	}
	return nil
}

func TestTasksBoard(t *testing.T) {
	e := newEnv(t)
	if _, err := e.s.CreateUser("bob", "bobpw", "Bob B.", ""); err != nil {
		t.Fatal(err)
	}
	api := newTaskAPI(t, e, "alice", "secret")
	dav := "/remote.php/dav/calendars/alice/home/"

	// The CSRF header is required with the cookie.
	e.as("", "").expect("GET", api.base+"boards", "", map[string]string{"Cookie": api.hdr["Cookie"]}, 401)

	// A new board comes with three columns, the last one for done tasks.
	var b taskBoard
	api.call("POST", "boards", `{"name":"Home"}`, 201, &b)
	if b.ID != "home" || b.Name != "Home" {
		t.Fatalf("board: %+v", b)
	}
	var list struct{ Boards []taskBoard }
	api.call("GET", "boards", "", 200, &list)
	if len(list.Boards) != 2 { // the default "personal" calendar also holds tasks
		t.Fatalf("boards: %+v", list.Boards)
	}
	full := api.changes("home", 0)
	if !full.Full || len(full.Items) != 3 {
		t.Fatalf("changes: %+v", full)
	}
	todo, doing, done := byTitle(full.Items, "To do"), byTitle(full.Items, "In progress"), byTitle(full.Items, "Done")
	if todo == nil || doing == nil || done == nil || todo.Kind != "column" || !done.Done || todo.Done || !(todo.Sort < doing.Sort && doing.Sort < done.Sort) {
		t.Fatalf("columns: %+v %+v %+v", todo, doing, done)
	}
	token := full.Board.Token

	// A card, as phones see it: Deck's layout (subtask of the column).
	r := api.ops("home", map[string]any{"id": "1", "type": "create", "uri": "card-1.ics", "uid": "card-1", "kind": "card",
		"fields": map[string]any{"title": "Buy milk", "parent": todo.UID, "sort": 1024, "tags": []string{"home", "errand, urgent"},
			"due": "2026-10-30T14:00", "priority": 1, "description": "2 liters"}})
	if !r.Results[0].OK || r.Results[0].Item.Title != "Buy milk" || r.Results[0].Item.Due != "2026-10-30T14:00" {
		t.Fatalf("create: %+v", r.Results[0])
	}
	ics := e.expect("GET", dav+"card-1.ics", "", nil, 200)
	mustContain(t, ics, "SUMMARY:Buy milk", "RELATED-TO:"+todo.UID, `CATEGORIES:home,errand\, urgent`, "PRIORITY:1",
		"DUE;TZID=Europe/Berlin:20261030T140000", "BEGIN:VTIMEZONE", "STATUS:NEEDS-ACTION", "X-APPLE-SORT-ORDER:1024", "DESCRIPTION:2 liters")
	mustContain(t, e.expect("GET", dav+todo.URI, "", nil, 200), "SUMMARY:List : To do")
	mustContain(t, e.expect("GET", dav+done.URI, "", nil, 200), "SUMMARY:List : Done", "X-GONEXT-DONE-COLUMN:TRUE")
	// Retrying the create (lost response) does not duplicate the card.
	r = api.ops("home", map[string]any{"id": "1", "type": "create", "uri": "card-1b.ics", "uid": "card-1", "kind": "card", "fields": map[string]any{"title": "Buy milk"}})
	if !r.Results[0].OK || r.Results[0].Item.URI != "card-1.ics" {
		t.Fatalf("retried create: %+v", r.Results[0])
	}
	ch := api.changes("home", token)
	if ch.Full || len(ch.Items) != 1 || ch.Items[0].Tags[1] != "errand, urgent" {
		t.Fatalf("changes since %d: %+v", token, ch)
	}
	token = ch.Board.Token

	// The phone completes the task and adds a property of its own.
	phone := strings.Replace(ics, "STATUS:NEEDS-ACTION", "STATUS:COMPLETED\r\nCOMPLETED:20261023T100000Z\r\nX-PHONE-APP:kept", 1)
	e.expect("PUT", dav+"card-1.ics", phone, nil, 204)
	ch = api.changes("home", token)
	if len(ch.Items) != 1 || ch.Items[0].Status != "COMPLETED" || ch.Items[0].Completed == 0 {
		t.Fatalf("after phone: %+v", ch.Items)
	}
	token = ch.Board.Token

	// The board moves it back to "In progress"; the phone's data survives.
	r = api.ops("home", map[string]any{"id": "2", "type": "update", "uri": "card-1.ics", "fields": map[string]any{"parent": doing.UID, "status": "NEEDS-ACTION", "sort": 512}})
	if !r.Results[0].OK || r.Results[0].Item.Parent != doing.UID || r.Results[0].Item.Status != "NEEDS-ACTION" {
		t.Fatalf("move: %+v", r.Results[0])
	}
	ics = e.expect("GET", dav+"card-1.ics", "", nil, 200)
	mustContain(t, ics, "X-PHONE-APP:kept", "RELATED-TO:"+doing.UID, "STATUS:NEEDS-ACTION", "X-APPLE-SORT-ORDER:512", "DESCRIPTION:2 liters")
	mustNotContain(t, ics, "COMPLETED:", todo.UID, "PERCENT-COMPLETE")
	if strings.Count(ics, "RELATED-TO") != 1 {
		t.Fatalf("parents:\n%s", ics)
	}

	// Edits of different fields on both sides are merged.
	e.expect("PUT", dav+"card-1.ics", strings.Replace(ics, "DESCRIPTION:2 liters", "DESCRIPTION:3 liters", 1), nil, 204)
	r = api.ops("home", map[string]any{"id": "3", "type": "update", "uri": "card-1.ics", "fields": map[string]any{"title": "Buy oat milk", "due": "2026-10-31", "tags": []string{}}})
	it := r.Results[0].Item
	if it.Title != "Buy oat milk" || it.Description != "3 liters" || it.Due != "2026-10-31" || len(it.Tags) != 0 {
		t.Fatalf("merge: %+v", it)
	}
	mustContain(t, e.expect("GET", dav+"card-1.ics", "", nil, 200), "DUE;VALUE=DATE:20261031")

	// Completing via the board sets what phone apps expect.
	r = api.ops("home", map[string]any{"id": "4", "type": "update", "uri": "card-1.ics", "fields": map[string]any{"parent": done.UID, "status": "COMPLETED"}})
	ics = e.expect("GET", dav+"card-1.ics", "", nil, 200)
	mustContain(t, ics, "STATUS:COMPLETED", "COMPLETED:", "PERCENT-COMPLETE:100")

	// A checklist item is a subtask of the card.
	r = api.ops("home", map[string]any{"id": "5", "type": "create", "uri": "check-1.ics", "uid": "check-1", "kind": "card", "fields": map[string]any{"title": "Check the date", "parent": "card-1"}})
	mustContain(t, e.expect("GET", dav+"check-1.ics", "", nil, 200), "RELATED-TO:card-1")

	// Errors, deleted tasks and idempotent deletes.
	r = api.ops("home",
		map[string]any{"id": "a", "type": "update", "uri": "nope.ics", "fields": map[string]any{"title": "x"}},
		map[string]any{"id": "b", "type": "update", "uri": "card-1.ics", "fields": map[string]any{"status": "DONE"}},
		map[string]any{"id": "c", "type": "create", "uri": "../x.ics", "uid": "x", "fields": map[string]any{"title": "x"}},
		map[string]any{"id": "d", "type": "update", "uri": "card-1.ics", "fields": map[string]any{"done": true}},
		map[string]any{"id": "e", "type": "delete", "uri": "check-1.ics"},
		map[string]any{"id": "f", "type": "delete", "uri": "check-1.ics"},
		map[string]any{"id": "g", "type": "create", "uri": "y.ics", "uid": "y", "fields": map[string]any{}},
	)
	got := []string{}
	for _, res := range r.Results {
		got = append(got, fmt.Sprintf("%s:%v:%v:%s", res.ID, res.OK, res.Gone, res.Error))
	}
	want := "a:true:true: b:false:false:invalid status \"DONE\" c:false:false:invalid task name d:false:false:only columns can be the done column " +
		"e:true:true: f:true:true: g:false:false:the title is empty"
	if strings.Join(got, " ") != want {
		t.Fatalf("results:\n%s\nwant\n%s", strings.Join(got, " "), want)
	}
	e.expect("DELETE", dav+"card-1.ics", "", nil, 204)
	ch = api.changes("home", token)
	if len(ch.Deleted) != 2 || ch.Deleted[0] != "card-1.ics" {
		t.Fatalf("deleted: %+v", ch.Deleted)
	}
	if ch := api.changes("home", 99999); !ch.Full {
		t.Fatal("an unknown token must give a full list")
	}

	// Tasks written by phone apps without columns or sort order.
	e.expect("PUT", dav+"phone.ics", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:test\r\nBEGIN:VTODO\r\nUID:phone-1\r\nCREATED:20261001T080000Z\r\n"+
		"DTSTAMP:20261001T080000Z\r\nSUMMARY:From the phone\r\nDUE:20261005T080000Z\r\nCATEGORIES:a,b\r\nCATEGORIES:c\r\nEND:VTODO\r\nEND:VCALENDAR\r\n", nil, 201)
	ph := byTitle(api.changes("home", 0).Items, "From the phone")
	if ph == nil || ph.Parent != "" || ph.Sort != 1790841600-appleEpochOffset || ph.Due != "2026-10-05T10:00" || strings.Join(ph.Tags, ",") != "a,b,c" {
		t.Fatalf("phone task: %+v", ph)
	}

	// Board settings; Basic auth works without the CSRF token.
	api.call("PATCH", "boards/home", `{"name":"Household","color":"#ff8800"}`, 200, &b)
	if b.Name != "Household" || b.Color != "#ff8800" {
		t.Fatalf("patched: %+v", b)
	}
	mustContain(t, e.expect("GET", api.base+"boards", "", nil, 200), `"name":"Household"`)

	// Shared read-only with Bob: he sees it but can't change it.
	aliceWeb := newWebClient(t, e)
	aliceWeb.post("/index.php/apps/calendar/", map[string][]string{"action": {"share"}, "col": {"home"}, "user": {"bob"}, "access": {"read"}}, 303)
	bob := newTaskAPI(t, e, "bob", "bobpw")
	bob.call("GET", "boards", "", 200, &list)
	var shared *taskBoard
	for i := range list.Boards {
		if list.Boards[i].ID == "home_shared_by_alice" {
			shared = &list.Boards[i]
		}
	}
	if shared == nil || !shared.ReadOnly || shared.Owner != "Alice A." {
		t.Fatalf("bob's boards: %+v", list.Boards)
	}
	if len(bob.changes("home_shared_by_alice", 0).Items) != 4 {
		t.Fatal("bob should see the columns and the phone task")
	}
	bob.call("POST", "boards/home_shared_by_alice/ops", `{"ops":[{"id":"1","type":"delete","uri":"phone.ics"}]}`, 403, nil)
	bob.call("GET", "boards/home/changes", "", 404, nil)

	// Deleting the board.
	api.call("DELETE", "boards/home", "", 204, nil)
	api.call("GET", "boards/home/changes", "", 404, nil)
}

func TestTasksApp(t *testing.T) {
	e := newEnv(t)
	anon := e.as("", "")
	resp, body := anon.do("GET", "/index.php/apps/tasks/", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `<link rel="manifest" href="manifest.webmanifest">`) ||
		!strings.Contains(resp.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatalf("app page: %d %v", resp.StatusCode, resp.Header)
	}
	mustContain(t, body, "Tasks – Talanor")
	anon.expect("GET", "/index.php/apps/tasks", "", nil, 301)
	sw := anon.expect("GET", "/index.php/apps/tasks/sw.js", "", nil, 200)
	mustContain(t, sw, "talanor-tasks-"+tasksVersion())
	var m map[string]any
	if err := json.Unmarshal([]byte(anon.expect("GET", "/index.php/apps/tasks/manifest.webmanifest", "", nil, 200)), &m); err != nil || m["start_url"] != "./" {
		t.Fatalf("manifest: %v %v", err, m)
	}
	for _, f := range []string{"icon-180.png", "icon-192.png", "icon-512.png"} {
		if b := anon.expect("GET", "/index.php/apps/tasks/"+f, "", nil, 200); !strings.HasPrefix(b, "\x89PNG") {
			t.Fatalf("%s is no PNG", f)
		}
	}
	for _, f := range []string{"app.mjs", "board.mjs", "store.mjs", "app.css"} {
		anon.expect("GET", "/index.php/apps/tasks/"+f, "", nil, 200)
	}
	anon.expect("GET", "/index.php/apps/tasks/icon-64.png", "", nil, 404)
	anon.expect("GET", "/index.php/apps/tasks/../../status.php", "", nil, 404)
	anon.expect("GET", "/index.php/apps/tasks/api/boards", "", nil, 401)
}

// TestTasksBoardRules runs the board rules of the app in Node.
func TestTasksBoardRules(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	_, file, _, _ := runtime.Caller(0)
	dir := filepath.Dir(file)
	out, err := exec.Command(node, filepath.Join(dir, "..", "..", "scripts", "tasks_board_check.mjs"),
		filepath.Join(dir, "webassets", "tasks", "board.mjs")).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("board checks failed: %v\n%s", err, out)
	}
}
