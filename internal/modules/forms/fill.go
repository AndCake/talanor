package forms

import (
	"crypto/rand"
	"encoding/json"
	"html/template"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"talanor/internal/server"
)

// The form people fill in: one section per page, rendered on the server
// (works without JavaScript). Answers of earlier sections travel along as
// hidden fields; the server recomputes the path through the sections from
// the answers on every step and checks all of it again before storing.

var fillTmpl = template.Must(template.New("fill").Funcs(template.FuncMap{
	"has": func(vals []string, v string) bool { return slices.Contains(vals, v) },
	"seq": func(a, b int) []int {
		var out []int
		for i := a; i <= b; i++ {
			out = append(out, i)
		}
		return out
	},
}).Parse(`
{{define "fill"}}<style>
.fm{max-width:680px;margin:0 auto}
.fm .q{margin:0 0 18px}.fm .q>.lbl{display:block;font-weight:600;margin-bottom:4px}
.fm .req{color:var(--danger)}
.fm .help{color:var(--muted);font-size:14px;margin:0 0 6px;white-space:pre-wrap}
.fm .q input[type=text],.fm .q input[type=email],.fm .q input[type=date],.fm .q input[type=time],.fm .q select,.fm .q textarea{width:100%;display:block}
.fm .opt{display:flex;gap:8px;align-items:center;padding:4px 0}
.fm .scale{display:flex;gap:6px;flex-wrap:wrap}.fm .scale label{display:flex;flex-direction:column;align-items:center;font-size:13px;padding:4px 8px;border:1px solid var(--line);border-radius:8px}
.fm .qerr{color:var(--danger);font-size:14px;margin-top:4px}
.fm .q.bad input,.fm .q.bad select,.fm .q.bad textarea{border-color:var(--danger)}
.fm .desc{white-space:pre-wrap}
.fm .q[hidden]{display:none}
.hp{position:absolute;left:-10000px;width:1px;height:1px;overflow:hidden}
</style><div class="fm">
{{if .First}}<div class="card"><h1>{{.F.Title}}</h1>{{if .F.Description}}<p class="desc">{{.F.Description}}</p>{{end}}</div>{{end}}
<form class="card" method="post" action="{{.Action}}" novalidate>
{{if not .First}}<p class="muted" style="margin-top:0">{{.F.Title}}</p>{{end}}
{{with .Sec}}{{if .Title}}<h2>{{.Title}}</h2>{{end}}{{if .Description}}<p class="desc">{{.Description}}</p>{{end}}{{end}}
{{if .Err}}<div class="err">{{.Err}}</div>{{end}}
<input type="hidden" name="at" value="{{.At}}">
{{range .Hidden}}<input type="hidden" name="{{.Name}}" value="{{.Value}}">{{end}}
{{range .Qs}}{{$q := .Q}}<div class="q{{if .Err}} bad{{end}}" data-q="{{$q.ID}}"{{if .Show}} data-show="{{.Show}}"{{end}}{{if .Hidden}} hidden{{end}}>
{{if or (eq $q.Type "choice") (eq $q.Type "checkboxes") (eq $q.Type "scale")}}<div class="lbl" id="l-{{$q.ID}}">{{$q.Label}}{{if $q.Required}} <span class="req" aria-label="required">*</span>{{end}}</div>
{{else}}<label class="lbl" for="i-{{$q.ID}}">{{$q.Label}}{{if $q.Required}} <span class="req" aria-label="required">*</span>{{end}}</label>{{end}}
{{if $q.Help}}<p class="help">{{$q.Help}}</p>{{end}}
{{if eq $q.Type "paragraph"}}<textarea id="i-{{$q.ID}}" name="a.{{$q.ID}}" rows="4" maxlength="5000">{{.Value}}</textarea>
{{else if eq $q.Type "choice"}}{{$v := .Value}}<div role="radiogroup" aria-labelledby="l-{{$q.ID}}">{{range $q.Options}}<label class="opt"><input type="radio" name="a.{{$q.ID}}" value="{{.Label}}" {{if eq .Label $v}}checked{{end}}>{{.Label}}</label>{{end}}</div>
{{else if eq $q.Type "checkboxes"}}<div role="group" aria-labelledby="l-{{$q.ID}}">{{$v := .Values}}{{range $q.Options}}<label class="opt"><input type="checkbox" name="a.{{$q.ID}}" value="{{.Label}}" {{if has $v .Label}}checked{{end}}>{{.Label}}</label>{{end}}</div>
{{else if eq $q.Type "dropdown"}}{{$v := .Value}}<select id="i-{{$q.ID}}" name="a.{{$q.ID}}"><option value="">Choose…</option>{{range $q.Options}}<option {{if eq .Label $v}}selected{{end}}>{{.Label}}</option>{{end}}</select>
{{else if eq $q.Type "scale"}}{{$v := .Value}}<div class="scale" role="radiogroup" aria-labelledby="l-{{$q.ID}}">{{range seq $q.Min $q.Max}}<label><input type="radio" name="a.{{$q.ID}}" value="{{.}}" {{if eq (print .) $v}}checked{{end}}>{{.}}</label>{{end}}</div>
{{else if eq $q.Type "email"}}<input type="email" id="i-{{$q.ID}}" name="a.{{$q.ID}}" value="{{.Value}}" maxlength="254" autocomplete="email">
{{else if eq $q.Type "number"}}<input type="text" inputmode="decimal" id="i-{{$q.ID}}" name="a.{{$q.ID}}" value="{{.Value}}" maxlength="40">
{{else if eq $q.Type "date"}}<input type="date" id="i-{{$q.ID}}" name="a.{{$q.ID}}" value="{{.Value}}">
{{else if eq $q.Type "time"}}<input type="time" id="i-{{$q.ID}}" name="a.{{$q.ID}}" value="{{.Value}}">
{{else}}<input type="text" id="i-{{$q.ID}}" name="a.{{$q.ID}}" value="{{.Value}}" maxlength="5000">{{end}}
{{if .Err}}<div class="qerr">{{.Err}}</div>{{end}}
</div>{{end}}
<label class="hp" aria-hidden="true">Leave empty<input type="text" name="website" tabindex="-1" autocomplete="off"></label>
<div class="row">{{if not .First}}<button class="btn light" name="go" value="back" formnovalidate>Back</button>{{end}}
<button class="btn" name="go" value="next">{{if .Last}}Submit{{else}}Next{{end}}</button></div>
</form></div><script type="module" src="{{.Assets}}fill.mjs"></script>{{end}}

{{define "done"}}<div class="card" style="max-width:680px;margin:0 auto"><h1>{{.F.Title}}</h1>
<p class="desc" style="white-space:pre-wrap">{{if .F.Confirm}}{{.F.Confirm}}{{else}}Thank you! Your response was recorded.{{end}}</p>
<p><a href="{{.Action}}">Send another response</a></p></div>{{end}}

{{define "closed"}}<div class="card" style="max-width:680px;margin:0 auto"><h1>{{.F.Title}}</h1><p>This form is not accepting responses.</p></div>{{end}}
`))

type fillQ struct {
	Q      Question
	Value  string
	Values []string
	Err    string
	Show   string // the condition as JSON, for fill.mjs
	Hidden bool   // hidden by answers of earlier sections
}

type hidden struct{ Name, Value string }

// footer replaces the app bar on the pages people fill in: they may know
// nothing about the server.
const footer = `<p style="text-align:center;color:var(--muted);font-size:12px;margin:24px 0 8px">Made with Talanor</p>`

func (m *Module) serveFill(w http.ResponseWriter, r *http.Request, slug string) {
	f := m.form(`slug=?`, strings.TrimSuffix(slug, "/"))
	if f == nil {
		m.h.RenderPage(w, nil, http.StatusNotFound, server.Page{Title: "Not found", CSP: csp,
			Body: `<div class="card" style="max-width:680px;margin:0 auto"><h1>Not found</h1><p>This form does not exist (anymore).</p></div>` + footer})
		return
	}
	sess := m.h.Session(r)
	if f.Access == "users" && sess == nil {
		sess = m.h.RequireSession(w, r)
		if sess == nil {
			return
		}
	}
	page := func(status int, name string, data map[string]any) {
		data["F"], data["Action"], data["Assets"] = f, m.h.URL(fillPath+f.Slug), m.h.URL(appPath+"assets/")
		var b strings.Builder
		if err := fillTmpl.ExecuteTemplate(&b, name, data); err != nil {
			m.h.Logf("template %s: %v", name, err)
		}
		b.WriteString(footer)
		m.h.RenderPage(w, nil, status, server.Page{Title: f.Title, Body: template.HTML(b.String()), CSP: csp, NoReferrer: true})
	}
	owner, _ := m.h.UserByID(f.UserID)
	preview := sess != nil && sess.User.ID == f.UserID
	if !f.Open && !preview || owner == nil {
		page(http.StatusOK, "closed", map[string]any{})
		return
	}
	d := &f.Def
	show := func(status int, at int, a Answers, errs map[string]string) {
		sec := d.Sections[at]
		data := map[string]any{"Sec": sec, "At": at, "First": at == 0, "Err": errs[""]}
		data["Last"] = isLast(d, at)
		mine := map[string]bool{}
		var qs []fillQ
		for _, q := range sec.Questions {
			mine[q.ID] = true
			fq := fillQ{Q: q, Value: a.get(q.ID), Values: a[q.ID], Err: errs[q.ID]}
			if q.Show != nil {
				b, _ := json.Marshal(q.Show)
				fq.Show = string(b)
				// Without JavaScript, questions that depend on this
				// section's answers stay visible (the server ignores them
				// when hidden); those depending on earlier sections are
				// decided here.
				here := slices.ContainsFunc(q.Show.Rules, func(r Rule) bool { return mine[r.Q] })
				fq.Hidden = !here && !q.visible(a)
			}
			qs = append(qs, fq)
		}
		data["Qs"] = qs
		var hid []hidden
		for _, q := range d.Questions() {
			if mine[q.ID] {
				continue
			}
			for _, v := range a[q.ID] {
				hid = append(hid, hidden{"a." + q.ID, v})
			}
		}
		data["Hidden"] = hid
		page(status, "fill", data)
	}
	if r.Method != http.MethodPost {
		show(http.StatusOK, 0, Answers{}, nil)
		return
	}
	r.ParseForm()
	a := Answers{}
	for _, q := range d.Questions() {
		if vals := r.PostForm["a."+q.ID]; len(vals) > 0 {
			if len(vals) > maxOptions {
				vals = vals[:maxOptions]
			}
			a[q.ID] = vals
		}
	}
	at, _ := strconv.Atoi(r.PostFormValue("at"))
	if at < 0 || at >= len(d.Sections) {
		at = 0
	}
	// The section must be on the path the answers lead to.
	path := d.Path(a, at)
	if path[len(path)-1] != at {
		at = path[len(path)-1]
		show(http.StatusOK, at, a, nil)
		return
	}
	if r.PostFormValue("go") == "back" {
		if len(path) >= 2 {
			at = path[len(path)-2]
		}
		show(http.StatusOK, at, a, nil)
		return
	}
	if errs := d.checkSection(at, a); len(errs) > 0 {
		show(http.StatusBadRequest, at, a, errs)
		return
	}
	if next := d.next(at, a); next >= 0 {
		show(http.StatusOK, next, a, nil)
		return
	}
	final, bad, errs := d.Final(a)
	if bad >= 0 {
		show(http.StatusBadRequest, bad, a, errs)
		return
	}
	if r.PostFormValue("website") != "" || !m.allow(m.h.ClientIP(r).String()) {
		show(http.StatusTooManyRequests, at, a, map[string]string{"": "Too many responses from your network; please try again later."})
		return
	}
	user := ""
	if f.Access == "users" && sess != nil {
		user = sess.User.Username
	}
	data, _ := json.Marshal(final)
	if _, err := m.db.Exec(`INSERT INTO forms_responses(form_id, user, created, answers) VALUES(?,?,?,?)`, f.ID, user, time.Now().Unix(), string(data)); err != nil {
		http.Error(w, "your response could not be saved; please try again", http.StatusInternalServerError)
		return
	}
	m.flush(f) // errors are kept on the form and shown to the owner
	if f.Notify && m.h.MailConfigured() {
		if to := m.h.NotifyAddress(owner); to != "" {
			go m.notify(to, f, final, user)
		}
	}
	page(http.StatusOK, "done", map[string]any{})
}

// isLast tells whether section i always ends the form (Submit instead of Next).
func isLast(d *Def, i int) bool {
	sec := d.Sections[i]
	if sec.Next != submit && !(sec.Next == "" && i == len(d.Sections)-1) {
		return false
	}
	for _, q := range sec.Questions {
		for _, o := range q.Options {
			if q.branches() && o.Goto != "" && o.Goto != submit {
				return false
			}
		}
	}
	return true
}

func (m *Module) notify(to string, f *form, a Answers, user string) {
	var b strings.Builder
	b.WriteString("New response to “" + f.Title + "”")
	if user != "" {
		b.WriteString(" from " + user)
	}
	b.WriteString(":\n\n")
	for _, q := range f.Def.Questions() {
		if v := q.cell(a[q.ID]); v != "" {
			b.WriteString(q.Label + ": " + v + "\n")
		}
	}
	b.WriteString("\nAll responses: " + f.Target + "\n")
	if err := m.h.SendMail(to, "New response: "+f.Title, b.String()); err != nil {
		m.h.Logf("notify: %v", err)
	}
}

// allow limits responses per client address (perClient per 10 minutes).
func (m *Module) allow(key string) bool {
	m.rateMu.Lock()
	defer m.rateMu.Unlock()
	now := time.Now()
	var keep []time.Time
	for _, t := range m.rate[key] {
		if now.Sub(t) < 10*time.Minute {
			keep = append(keep, t)
		}
	}
	if len(keep) >= perClient {
		m.rate[key] = keep
		return false
	}
	m.rate[key] = append(keep, now)
	if len(m.rate) > 10000 { // forget idle clients
		for k, ts := range m.rate {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) > 10*time.Minute {
				delete(m.rate, k)
			}
		}
	}
	return true
}

func randInt(n int) int {
	v, _ := rand.Int(rand.Reader, big.NewInt(int64(n)))
	return int(v.Int64())
}

func urlEscape(s string) string { return url.QueryEscape(s) }
