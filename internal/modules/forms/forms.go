// Package forms is a form builder: forms with sections and branching
// (an option of a single choice question can jump to a later section),
// filled by anyone with the link (or only by users of this server), with
// the responses appended to an .xlsx file in the owner's Files.
//
// Addresses: /index.php/apps/forms/ (list, editor, responses) and
// /index.php/form/<link> (the form people fill in, no JavaScript needed).
package forms

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"talanor/internal/server"
)

//go:embed assets
var assets embed.FS

const (
	appPath  = "/apps/forms/"
	fillPath = "/form/"
	csp      = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; " +
		"form-action 'self'; frame-ancestors 'self'; base-uri 'none'; object-src 'none'"
	perClient = 20 // responses per client address within 10 minutes
)

// Icon is a clipboard with lines.
const Icon = `<rect x="5" y="4" width="14" height="17" rx="2"/><path d="M9 4V3h6v1"/><path d="M8.5 10h7M8.5 13.5h7M8.5 17h4"/>`

var schema = []string{`
CREATE TABLE forms_forms (
	id          INTEGER PRIMARY KEY,
	user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	slug        TEXT NOT NULL UNIQUE,
	title       TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	def         TEXT NOT NULL,
	target      TEXT NOT NULL,
	sheet       TEXT NOT NULL DEFAULT 'Responses',
	access      TEXT NOT NULL DEFAULT 'public',
	open        INTEGER NOT NULL DEFAULT 1,
	notify      INTEGER NOT NULL DEFAULT 0,
	confirm     TEXT NOT NULL DEFAULT '',
	file_id     INTEGER NOT NULL DEFAULT 0,
	last_error  TEXT NOT NULL DEFAULT '',
	created     INTEGER NOT NULL,
	updated     INTEGER NOT NULL
);
CREATE TABLE forms_responses (
	id       INTEGER PRIMARY KEY,
	form_id  INTEGER NOT NULL REFERENCES forms_forms(id) ON DELETE CASCADE,
	user     TEXT NOT NULL DEFAULT '',
	created  INTEGER NOT NULL,
	answers  TEXT NOT NULL,
	written  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX forms_responses_form ON forms_responses(form_id, written, id);`,
}

type Module struct {
	h  *server.Host
	db *sql.DB
	mu sync.Mutex // writing response files

	rateMu sync.Mutex
	rate   map[string][]time.Time
}

func New() server.Module { return &Module{rate: map[string][]time.Time{}} }

func (m *Module) Info() server.ModuleInfo {
	return server.ModuleInfo{ID: "forms", Name: "Forms", Description: "Forms with sections and branching; responses go into a spreadsheet in Files"}
}

func (m *Module) Init(h *server.Host) error {
	if err := h.Migrate(schema...); err != nil {
		return err
	}
	m.h, m.db = h, h.DB()
	h.AddNav(server.NavItem{Title: "Forms", Icon: Icon, Path: appPath, Order: 60})
	h.Handle("/apps/forms", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, h.URL(appPath), http.StatusMovedPermanently)
	})
	h.HandlePrefix(appPath, m.serveApp)
	h.HandlePrefix(fillPath, m.serveFill)
	// Responses that could not be written (file busy, quota, …) are retried.
	h.Every(10*time.Minute, func(context.Context) { m.retryPending() })
	return nil
}

// --- storage ---

type form struct {
	ID, UserID                       int64
	Slug, Title, Description, Target string
	Sheet, Access, Confirm           string
	Open, Notify                     bool
	FileID                           int64
	LastError                        string
	Def                              Def
	Created, Updated                 int64
}

const formCols = `id, user_id, slug, title, description, def, target, sheet, access, open, notify, confirm, file_id, last_error, created, updated`

func scanForm(sc interface{ Scan(...any) error }) (*form, error) {
	var f form
	var def string
	if err := sc.Scan(&f.ID, &f.UserID, &f.Slug, &f.Title, &f.Description, &def, &f.Target, &f.Sheet, &f.Access, &f.Open, &f.Notify,
		&f.Confirm, &f.FileID, &f.LastError, &f.Created, &f.Updated); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(def), &f.Def); err != nil || len(f.Def.Sections) == 0 {
		f.Def = newDef()
	}
	return &f, nil
}

func (m *Module) form(where string, args ...any) *form {
	f, err := scanForm(m.db.QueryRow(`SELECT `+formCols+` FROM forms_forms WHERE `+where, args...))
	if err != nil {
		return nil
	}
	return f
}

func (m *Module) forms(uid int64) ([]*form, error) {
	rows, err := m.db.Query(`SELECT `+formCols+` FROM forms_forms WHERE user_id=? ORDER BY updated DESC`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*form
	for rows.Next() {
		f, err := scanForm(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (m *Module) saveForm(f *form) error {
	def, err := json.Marshal(f.Def)
	if err != nil {
		return err
	}
	f.Updated = time.Now().Unix()
	if f.ID == 0 {
		f.Created = f.Updated
		res, err := m.db.Exec(`INSERT INTO forms_forms(user_id, slug, title, description, def, target, sheet, access, open, notify, confirm, created, updated)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, f.UserID, f.Slug, f.Title, f.Description, string(def), f.Target, f.Sheet, f.Access, f.Open, f.Notify, f.Confirm, f.Created, f.Updated)
		if err != nil {
			return err
		}
		f.ID, _ = res.LastInsertId()
		return nil
	}
	_, err = m.db.Exec(`UPDATE forms_forms SET title=?, description=?, def=?, target=?, sheet=?, access=?, open=?, notify=?, confirm=?, updated=? WHERE id=?`,
		f.Title, f.Description, string(def), f.Target, f.Sheet, f.Access, f.Open, f.Notify, f.Confirm, f.Updated, f.ID)
	return err
}

func randSlug() string {
	const chars = "abcdefghijkmnpqrstuvwxyz23456789"
	b := make([]byte, 10)
	for i := range b {
		b[i] = chars[randInt(len(chars))]
	}
	return string(b)
}

// flush writes the form's pending responses to its file.
func (m *Module) flush(f *form) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rows, err := m.db.Query(`SELECT id, created, user, answers FROM forms_responses WHERE form_id=? AND written=0 ORDER BY id LIMIT 5000`, f.ID)
	if err != nil {
		return err
	}
	var list []pending
	for rows.Next() {
		var p pending
		var created int64
		var answers string
		rows.Scan(&p.id, &created, &p.user, &answers)
		p.created = time.Unix(created, 0)
		json.Unmarshal([]byte(answers), &p.answers)
		list = append(list, p)
	}
	rows.Close()
	if len(list) == 0 {
		return nil
	}
	owner, err := m.h.UserByID(f.UserID)
	if err != nil {
		return err
	}
	ref, err := m.writeResponses(owner, f, list)
	if err != nil {
		m.db.Exec(`UPDATE forms_forms SET last_error=? WHERE id=?`, err.Error(), f.ID)
		m.h.Logf("form %d: %v", f.ID, err)
		return err
	}
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	for _, p := range list {
		tx.Exec(`UPDATE forms_responses SET written=1 WHERE id=?`, p.id)
	}
	tx.Exec(`UPDATE forms_forms SET last_error='', file_id=?, target=? WHERE id=?`, ref.ID, ref.Path, f.ID)
	f.FileID, f.Target, f.LastError = ref.ID, ref.Path, ""
	return tx.Commit()
}

func (m *Module) retryPending() {
	rows, err := m.db.Query(`SELECT DISTINCT form_id FROM forms_responses WHERE written=0`)
	if err != nil {
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		if f := m.form(`id=?`, id); f != nil {
			m.flush(f)
		}
	}
}

// --- the app (owner side) ---

var appTmpl = template.Must(template.New("app").Parse(`
{{define "list"}}<div class="card"><div class="row" style="justify-content:space-between"><h1 style="margin:0">Forms</h1>
<form method="post" action="{{.Base}}"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="new"><button class="btn">New form</button></form></div>
{{if .Forms}}<table style="margin-top:12px">{{range .Forms}}<tr><td class="n"><a href="{{$.Base}}edit?id={{.ID}}"><b>{{.Title}}</b></a>
<div class="muted">{{.Target}}{{if not .Open}} · closed{{end}}{{if .LastError}} · <span style="color:var(--danger)">responses waiting</span>{{end}}</div></td>
<td class="r"><a href="{{$.Base}}responses?id={{.ID}}">{{.Count}} response{{if ne .Count 1}}s{{end}}</a></td>
<td class="r"><a class="btn small light" href="{{.Link}}" target="_blank" rel="noopener">Open</a></td></tr>{{end}}</table>
{{else}}<p class="muted">No forms yet. A form collects answers into a spreadsheet in your Files.</p>{{end}}</div>{{end}}

{{define "editor"}}<link rel="stylesheet" href="{{.Base}}assets/editor.css">
<div id="forms-editor" data-form="{{.JSON}}" data-csrf="{{.CSRF}}" data-base="{{.Base}}"><div class="card"><p class="muted">Loading the editor…</p></div></div>
<script type="module" src="{{.Base}}assets/editor.mjs"></script>{{end}}

{{define "responses"}}<div class="card"><div class="crumbs"><a href="{{.Base}}">← Forms</a> · <a href="{{.Base}}edit?id={{.F.ID}}">Edit</a></div>
<h1>{{.F.Title}}: responses</h1>
<p class="muted">{{.Total}} response{{if ne .Total 1}}s{{end}}, written to <a href="{{.FileHref}}">{{.F.Target}}</a>{{if .F.Sheet}} (sheet “{{.F.Sheet}}”){{end}}.</p>
{{if .Pending}}<div class="err">{{.Pending}} response{{if ne .Pending 1}}s are{{else}} is{{end}} not in the file yet{{if .F.LastError}}: {{.F.LastError}}{{end}}
<form method="post" action="{{.Base}}responses?id={{.F.ID}}" style="margin-top:8px"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="flush"><button class="btn small">Write to the file now</button></form></div>{{end}}
{{if .Rows}}<div style="overflow-x:auto"><table class="resp"><tr><th>Submitted</th>{{if .Users}}<th>User</th>{{end}}{{range .Heads}}<th>{{.}}</th>{{end}}</tr>
{{range .Rows}}<tr><td class="r">{{.When}}{{if not .Written}} ⏳{{end}}</td>{{if $.Users}}<td>{{.User}}</td>{{end}}{{range .Cells}}<td>{{.}}</td>{{end}}</tr>{{end}}</table></div>
{{if gt .Total (len .Rows)}}<p class="muted">The newest {{len .Rows}} are shown; all are in the file.</p>{{end}}
{{else}}<p class="muted">No responses yet.</p>{{end}}
<style>.resp th{text-align:left;font-size:13px;color:var(--muted);font-weight:600;padding:6px;white-space:nowrap}.resp td{font-size:14px;max-width:320px;overflow:hidden;text-overflow:ellipsis;word-break:normal}</style>
</div>{{end}}
`))

func (m *Module) render(w http.ResponseWriter, sess *server.Session, status int, title, name string, data any, msg, errMsg string) {
	var b strings.Builder
	if err := appTmpl.ExecuteTemplate(&b, name, data); err != nil {
		m.h.Logf("template %s: %v", name, err)
	}
	m.h.RenderPage(w, sess, status, server.Page{Title: title, Body: template.HTML(b.String()), Msg: msg, Err: errMsg, CSP: csp, Wide: name == "responses"})
}

func (m *Module) serveApp(w http.ResponseWriter, r *http.Request, rest string) {
	if name, ok := strings.CutPrefix(rest, "assets/"); ok {
		data, err := assets.ReadFile("assets/" + name)
		if err != nil || strings.Contains(name, "/") {
			http.NotFound(w, r)
			return
		}
		m.h.ServeAsset(w, r, name, data)
		return
	}
	sess := m.h.RequireSession(w, r)
	if sess == nil {
		return
	}
	u := sess.User
	base := m.h.URL(appPath)
	if r.Method == http.MethodPost && !sess.CheckCSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	switch rest {
	case "":
		if r.Method == http.MethodPost && r.FormValue("action") == "new" {
			f := &form{UserID: u.ID, Slug: randSlug(), Title: "Untitled form", Def: newDef(), Target: "/Forms/Untitled form.xlsx",
				Sheet: "Responses", Access: "public", Open: false, Notify: false}
			if err := m.saveForm(f); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			http.Redirect(w, r, base+"edit?id="+strconv.FormatInt(f.ID, 10), http.StatusSeeOther)
			return
		}
		list, _ := m.forms(u.ID)
		type row struct {
			*form
			Count int
			Link  string
		}
		var rows []row
		for _, f := range list {
			x := row{form: f, Link: m.h.URL(fillPath + f.Slug)}
			m.db.QueryRow(`SELECT COUNT(*) FROM forms_responses WHERE form_id=?`, f.ID).Scan(&x.Count)
			rows = append(rows, x)
		}
		m.render(w, sess, http.StatusOK, "Forms", "list", map[string]any{"Base": base, "CSRF": sess.CSRF, "Forms": rows},
			r.URL.Query().Get("msg"), r.URL.Query().Get("err"))
	case "edit":
		f := m.ownForm(u, r.FormValue("id"))
		if f == nil {
			http.NotFound(w, r)
			return
		}
		m.render(w, sess, http.StatusOK, f.Title, "editor", map[string]any{"Base": base, "CSRF": sess.CSRF, "JSON": string(m.editorJSON(r, u, f))}, "", "")
	case "responses":
		f := m.ownForm(u, r.FormValue("id"))
		if f == nil {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			msg, errMsg := "All responses are in the file.", ""
			if err := m.flush(f); err != nil {
				msg, errMsg = "", err.Error()
			}
			target := base + "responses?id=" + strconv.FormatInt(f.ID, 10)
			if errMsg != "" {
				target += "&err=" + urlEscape(errMsg)
			} else {
				target += "&msg=" + urlEscape(msg)
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
		m.serveResponses(w, r, sess, f)
	case "api/save":
		m.apiSave(w, r, u)
	case "api/delete":
		f := m.ownForm(u, r.FormValue("id"))
		if f == nil || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		m.db.Exec(`DELETE FROM forms_forms WHERE id=?`, f.ID)
		http.Redirect(w, r, base+"?msg="+urlEscape("Form “"+f.Title+"” deleted. The spreadsheet stays in your Files."), http.StatusSeeOther)
	default:
		http.NotFound(w, r)
	}
}

func (m *Module) ownForm(u *server.User, id string) *form {
	n, _ := strconv.ParseInt(id, 10, 64)
	return m.form(`id=? AND user_id=?`, n, u.ID)
}

type editorData struct {
	ID          int64             `json:"id"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	Target      string            `json:"target"`
	Sheet       string            `json:"sheet"`
	Access      string            `json:"access"`
	Open        bool              `json:"open"`
	Notify      bool              `json:"notify"`
	Confirm     string            `json:"confirm"`
	Def         Def               `json:"def"`
	Link        string            `json:"link,omitempty"`
	Responses   int               `json:"responses"`
	Pending     int               `json:"pending"`
	LastError   string            `json:"lastError,omitempty"`
	Files       []string          `json:"files,omitempty"` // recent .xlsx files, for suggestions
	Types       map[string]string `json:"types,omitempty"`
	MailOn      bool              `json:"mailOn"`
	Updated     int64             `json:"updated"`
}

func (m *Module) editorJSON(r *http.Request, u *server.User, f *form) []byte {
	d := editorData{ID: f.ID, Title: f.Title, Description: f.Description, Target: f.Target, Sheet: f.Sheet, Access: f.Access, Open: f.Open,
		Notify: f.Notify, Confirm: f.Confirm, Def: f.Def, Link: m.h.BaseURL(r) + m.h.URL(fillPath+f.Slug), LastError: f.LastError,
		Types: types, MailOn: m.h.MailConfigured(), Updated: f.Updated}
	m.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(written=0),0) FROM forms_responses WHERE form_id=?`, f.ID).Scan(&d.Responses, &d.Pending)
	if recent, err := m.h.Files(u).Recent([]string{".xlsx"}, 20); err == nil {
		for _, x := range recent {
			d.Files = append(d.Files, x.Path)
		}
	}
	b, _ := json.Marshal(d)
	return b
}

func (m *Module) apiSave(w http.ResponseWriter, r *http.Request, u *server.User) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var in editorData
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	f := m.form(`id=? AND user_id=?`, in.ID, u.ID)
	if f == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "this form no longer exists"})
		return
	}
	fail := func(err error) { writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()}) }
	if in.Updated != 0 && in.Updated < f.Updated {
		fail(errors.New("this form was changed in another window; reload the page to see the changes"))
		return
	}
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || len(in.Title) > 200 {
		fail(errors.New("please enter a title (up to 200 characters)"))
		return
	}
	if len(in.Description) > 5000 || len(in.Confirm) > 2000 {
		fail(errors.New("the description or the thank-you message is too long"))
		return
	}
	target, err := cleanTarget(in.Target)
	if err != nil {
		fail(err)
		return
	}
	if err := in.Def.Validate(); err != nil {
		fail(err)
		return
	}
	in.Sheet = strings.TrimSpace(in.Sheet)
	if in.Sheet == "" {
		in.Sheet = "Responses"
	}
	if len(in.Sheet) > 31 || strings.ContainsAny(in.Sheet, `[]:*?/\`) {
		fail(errors.New("a sheet name has up to 31 characters and none of [ ] : * ? / \\"))
		return
	}
	if in.Access != "users" {
		in.Access = "public"
	}
	if target != f.Target {
		f.FileID = 0
		m.db.Exec(`UPDATE forms_forms SET file_id=0 WHERE id=?`, f.ID)
	}
	f.Title, f.Description, f.Target, f.Sheet, f.Access = in.Title, strings.TrimSpace(in.Description), target, in.Sheet, in.Access
	f.Open, f.Notify, f.Confirm, f.Def = in.Open, in.Notify, strings.TrimSpace(in.Confirm), in.Def
	if err := m.saveForm(f); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(m.editorJSON(r, u, f))
}

func (m *Module) serveResponses(w http.ResponseWriter, r *http.Request, sess *server.Session, f *form) {
	qs := f.Def.Questions()
	type row struct {
		When, User string
		Written    bool
		Cells      []string
	}
	data := map[string]any{"Base": m.h.URL(appPath), "CSRF": sess.CSRF, "F": f, "Users": f.Access == "users"}
	var heads []string
	for i := range qs {
		heads = append(heads, headerName(qs, i))
	}
	data["Heads"] = heads
	var total, pend int
	m.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(written=0),0) FROM forms_responses WHERE form_id=?`, f.ID).Scan(&total, &pend)
	data["Total"], data["Pending"] = total, pend
	dir := f.Target[:strings.LastIndexByte(f.Target, '/')+1]
	data["FileHref"] = m.h.FilesURL(dir)
	loc := m.h.UserTimezone(sess.User)
	rows, err := m.db.Query(`SELECT created, user, answers, written FROM forms_responses WHERE form_id=? ORDER BY id DESC LIMIT 200`, f.ID)
	var list []row
	if err == nil {
		for rows.Next() {
			var created int64
			var x row
			var answers string
			rows.Scan(&created, &x.User, &answers, &x.Written)
			x.When = time.Unix(created, 0).In(loc).Format("2006-01-02 15:04")
			var a Answers
			json.Unmarshal([]byte(answers), &a)
			for _, q := range qs {
				x.Cells = append(x.Cells, q.cell(a[q.ID]))
			}
			list = append(list, x)
		}
		rows.Close()
	}
	data["Rows"] = list
	m.render(w, sess, http.StatusOK, f.Title, "responses", data, r.URL.Query().Get("msg"), r.URL.Query().Get("err"))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
