package server

import (
	"encoding/base64"
	"errors"
	"hash/fnv"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Contacts web UI (/index.php/apps/contacts/): list, search, details, an
// editor, address book management and .vcf import / export. Contacts are
// edited in place: only the fields changed in the form are rewritten, so
// photos, custom labels and fields the page does not show are kept.

const ctURL = "/index.php/apps/contacts/"

var ctTmpl = template.Must(template.Must(webTmpl.Clone()).Parse(`
{{define "avatar"}}{{if .Photo}}<img class="avatar{{if .Big}} big{{end}}" src="{{.Photo}}" alt="">{{else}}<span class="avatar{{if .Big}} big{{end}}" style="--ac:{{.Color}}">{{.Initials}}</span>{{end}}{{end}}

{{define "contacts"}}{{template "top" .}}
<div class="ct-layout">
<div class="ct-side">
<div class="card">
<form class="row" method="get" action="{{.Prefix}}/index.php/apps/contacts/">
{{if .Book}}<input type="hidden" name="book" value="{{.Book}}">{{end}}
<input type="search" name="q" value="{{.Q}}" placeholder="Search contacts" style="flex:1" aria-label="Search contacts"></form>
{{if gt (len .Books) 1}}<div class="chips" style="margin-top:10px"><a class="chip{{if not .Book}} on{{end}}" href="{{.Prefix}}/index.php/apps/contacts/{{if .Q}}?q={{.Q}}{{end}}">All</a>
{{range .Books}}<a class="chip{{if eq .URI $.Book}} on{{end}}" href="{{.Href}}">{{.Name}}</a>{{end}}</div>{{end}}
<div class="row" style="margin:10px 0 6px"><a class="btn small" href="{{.NewHref}}">New contact</a><a class="btn small light" href="{{.DupesHref}}">Find duplicates</a><span class="muted">{{.Count}} contact{{if ne .Count 1}}s{{end}}{{if .Q}} found{{end}}</span></div>
<div class="ct-list">
{{range .List}}{{if .Letter}}<div class="ct-letter">{{.Letter}}</div>{{end}}<a href="{{.Href}}"{{if .On}} class="on" aria-current="true"{{end}}>{{template "avatar" .}}<div class="who"><div>{{.Name}}</div>{{if .Sub}}<div class="sub">{{.Sub}}</div>{{end}}</div></a>
{{else}}<p class="muted">{{if .Q}}No contacts match “{{.Q}}”.{{else}}No contacts yet.{{end}}</p>{{end}}
</div></div>

<div class="card"><h2>Address books</h2>
<table>
{{range .Books}}<tr><td class="n"><b>{{.Name}}</b> <span class="muted">{{.Count}} contact{{if ne .Count 1}}s{{end}}</span>
<details><summary>Manage</summary><div style="margin-top:8px">
<form class="row" method="post" action="{{$.Prefix}}/index.php/apps/contacts/"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="update"><input type="hidden" name="col" value="{{.URI}}">
<input type="text" name="name" value="{{.Name}}" required style="flex:1"><button class="btn small light">Rename</button></form>
<form data-import class="row" method="post" enctype="multipart/form-data" action="{{$.Prefix}}/index.php/apps/contacts/import" style="margin-top:8px"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="col" value="{{.URI}}">
<input type="file" name="file" accept=".vcf,text/vcard,text/x-vcard" required style="max-width:100%"><button class="btn small light">Import .vcf</button></form>
<div class="row" style="margin-top:8px"><a class="btn small light" href="{{.ExportHref}}">Export .vcf</a>
<form method="post" action="{{$.Prefix}}/index.php/apps/contacts/" onsubmit="return confirm('Delete the address book {{.Name}} with all its {{.Count}} contacts? Synced devices will remove it too.')"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="delete"><input type="hidden" name="col" value="{{.URI}}"><button class="btn small danger">Delete</button></form></div>
<p class="muted">URL: <code>{{.DavURL}}</code></p>
</div></details></td></tr>{{else}}<tr><td class="muted">No address books yet.</td></tr>{{end}}
</table>
<details style="margin-top:12px"><summary>New address book</summary>
<form class="stack" method="post" action="{{.Prefix}}/index.php/apps/contacts/" style="margin-top:10px"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="create">
<label>Name<input type="text" name="name" required></label>
<label>Name in the URL (optional)<input type="text" name="uri" placeholder="e.g. contacts" autocapitalize="none"></label>
<p class="muted">Only needed to match an address book of another server, so synced devices find it again.</p>
<button class="btn" type="submit">Create</button></form></details>
</div>
</div>

<div class="ct-main">
{{with .Sel}}<div class="card">
<div class="ct-head">{{template "avatar" .}}<div><h1>{{.Name}}</h1>{{if or .Title .Org}}<div class="muted">{{.Title}}{{if and .Title .Org}} · {{end}}{{.Org}}{{if .Dept}}, {{.Dept}}{{end}}</div>{{end}}</div></div>
<div class="row" style="margin-bottom:16px"><a class="btn small" href="{{.EditHref}}">Edit</a><a class="btn small light" href="{{.ExportHref}}">Download .vcf</a>
<form method="post" action="{{$.Prefix}}/index.php/apps/contacts/edit" onsubmit="return confirm('Delete {{.Name}}?')"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="delete"><input type="hidden" name="col" value="{{.BookURI}}"><input type="hidden" name="uri" value="{{.URI}}"><button class="btn small danger">Delete</button></form></div>
<dl class="kv">
{{range .Emails}}<dt>{{.Label}}</dt><dd><a href="mailto:{{.Value}}">{{.Value}}</a></dd>{{end}}
{{range .Phones}}<dt>{{.Label}}</dt><dd><a href="tel:{{.Value}}">{{.Value}}</a></dd>{{end}}
{{range .Addrs}}<dt>{{.Label}}</dt><dd>{{range $i, $l := .Lines}}{{if $i}}<br>{{end}}{{$l}}{{end}}</dd>{{end}}
{{if .BdayLabel}}<dt>Birthday</dt><dd>{{.BdayLabel}}</dd>{{end}}
{{range .URLs}}<dt>Website</dt><dd>{{if .Link}}<a href="{{.Link}}" target="_blank" rel="noopener noreferrer">{{.Value}}</a>{{else}}{{.Value}}{{end}}</dd>{{end}}
{{if .Categories}}<dt>Groups</dt><dd>{{range $i, $c := .Categories}}{{if $i}}, {{end}}{{$c}}{{end}}</dd>{{end}}
{{if .Note}}<dt>Notes</dt><dd style="white-space:pre-wrap">{{.Note}}</dd>{{end}}
<dt>Address book</dt><dd>{{.BookName}}</dd>
</dl></div>
{{else}}<div class="card muted hide-sm">Select a contact to see the details.</div>{{end}}
</div>
</div>
{{template "bottom" .}}{{end}}

{{define "trow"}}<div class="frow"><input type="hidden" name="{{.Kind}}_id" value="{{.ID}}">
{{if .Opts}}<select name="{{.Kind}}_type" aria-label="Type">{{range .Opts}}<option value="{{.Value}}" {{if eq .Value $.Type}}selected{{end}}>{{.Label}}</option>{{end}}</select>{{end}}
<input type="{{.Input}}" name="{{.Kind}}_value" value="{{.Value}}" placeholder="{{.Placeholder}}" aria-label="{{.Placeholder}}">
<button type="button" class="btn small light" title="Remove" aria-label="Remove" onclick="var r=this.parentNode;r.querySelectorAll('input:not([type=hidden])').forEach(function(i){i.value=''});r.style.display='none'">×</button></div>{{end}}

{{define "arow"}}<fieldset><legend><select name="adr_type" aria-label="Type">{{range .Opts}}<option value="{{.Value}}" {{if eq .Value $.Type}}selected{{end}}>{{.Label}}</option>{{end}}</select></legend>
<input type="hidden" name="adr_id" value="{{.ID}}">
<div class="frow"><label class="grow">Street<input type="text" name="adr_street" value="{{.Street}}"></label></div>
<div class="frow"><label>Postal code<input type="text" name="adr_zip" value="{{.Zip}}"></label><label class="grow">City<input type="text" name="adr_city" value="{{.City}}"></label></div>
<div class="frow"><label>Region<input type="text" name="adr_region" value="{{.Region}}"></label><label>Country<input type="text" name="adr_country" value="{{.Country}}"></label></div>
</fieldset>{{end}}

{{define "contact-edit"}}{{template "top" .}}
<div class="card" style="max-width:720px">
<div class="crumbs"><a href="{{.Back}}">← Contacts</a></div>
<h1>{{if .IsNew}}New contact{{else}}Edit {{.F.Name}}{{end}}</h1>
<form method="post" class="stack" action="{{.Prefix}}/index.php/apps/contacts/edit">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="save">
<input type="hidden" name="col" value="{{.F.BookURI}}"><input type="hidden" name="uri" value="{{.F.URI}}"><input type="hidden" name="etag" value="{{.F.Etag}}">
<div class="frow"><label>First name<input type="text" name="given" value="{{.F.Given}}" {{if .IsNew}}autofocus{{end}}></label><label>Last name<input type="text" name="family" value="{{.F.Family}}"></label></div>
<div class="frow"><label>Organization<input type="text" name="org" value="{{.F.Org}}"></label><label>Job title<input type="text" name="title" value="{{.F.Title}}"></label></div>
<fieldset><legend>Email</legend><div class="rows" id="r-email">{{range .F.EmailRows}}{{template "trow" .}}{{end}}</div>
<template id="t-email">{{template "trow" .F.NewEmail}}</template><button type="button" class="btn small light add" data-add="email" style="margin-bottom:10px">+ Email</button></fieldset>
<fieldset><legend>Phone</legend><div class="rows" id="r-phone">{{range .F.PhoneRows}}{{template "trow" .}}{{end}}</div>
<template id="t-phone">{{template "trow" .F.NewPhone}}</template><button type="button" class="btn small light add" data-add="phone" style="margin-bottom:10px">+ Phone</button></fieldset>
{{range .F.AdrRows}}{{template "arow" .}}{{end}}
<details style="margin-bottom:14px"><summary>Add an address</summary><div style="margin-top:8px">{{template "arow" .F.NewAdr}}</div></details>
<fieldset><legend>Website</legend><div class="rows" id="r-url">{{range .F.URLRows}}{{template "trow" .}}{{end}}</div>
<template id="t-url">{{template "trow" .F.NewURL}}</template><button type="button" class="btn small light add" data-add="url" style="margin-bottom:10px">+ Website</button></fieldset>
<label>Birthday{{if .F.BdayYearless}}<input type="text" name="bday" value="{{.F.Bday}}" placeholder="YYYY-MM-DD or --MM-DD">{{else}}<input type="date" name="bday" value="{{.F.Bday}}">{{end}}</label>
<label>Groups (comma separated)<input type="text" name="categories" value="{{.F.Categories}}"></label>
<label>Notes<textarea name="note" rows="4">{{.F.Note}}</textarea></label>
{{if .F.HasPhoto}}<label class="row" style="margin:0 0 12px"><input type="checkbox" name="nophoto" value="1"> Remove the photo</label>{{end}}
<label>Address book<select name="target">{{range .Books}}<option value="{{.URI}}" {{if eq .URI $.F.BookURI}}selected{{end}}>{{.Name}}</option>{{end}}</select></label>
<div class="row"><button class="btn" type="submit">Save</button><a class="btn light" href="{{.Back}}">Cancel</a></div>
</form>
<script>document.querySelectorAll('[data-add]').forEach(function(b){b.addEventListener('click',function(){var k=b.dataset.add,c=document.getElementById('t-'+k).content.cloneNode(true);document.getElementById('r-'+k).appendChild(c);var i=document.getElementById('r-'+k).lastElementChild.querySelector('input:not([type=hidden])');if(i)i.focus()})})</script>
</div>
{{template "bottom" .}}{{end}}
`))

// --- reading contacts ---

type ctValue struct {
	Kind, ID, Type, Label, Value, Link, Input, Placeholder string
	Opts                                                   []option
}

type ctAddr struct {
	ID, Type, Label                    string
	Street, City, Zip, Region, Country string
	Lines                              []string
	Opts                               []option
}

type contactView struct {
	BookURI, BookName, URI, Etag, Href, EditHref, ExportHref string
	Name, Initials, Color, Photo, Sub, Letter                string
	Org, Dept, Title, Note, Bday, BdayLabel                  string
	Emails, Phones, URLs                                     []ctValue
	Addrs                                                    []ctAddr
	Categories                                               []string
	On, Big                                                  bool
	sortKey, search                                          string
}

var (
	emailTypes = []option{{"home", "Home"}, {"work", "Work"}, {"other", "Other"}}
	phoneTypes = []option{{"cell", "Mobile"}, {"home", "Home"}, {"work", "Work"}, {"fax", "Fax"}, {"other", "Other"}}
	adrTypes   = emailTypes
	avatarHues = []string{"#0082c9", "#2e7d32", "#c62828", "#6a1b9a", "#ef6c00", "#00838f", "#ad1457", "#4e342e"}
)

func optLabel(opts []option, key string) string {
	for _, o := range opts {
		if o.Value == key {
			return o.Label
		}
	}
	return key
}

// abLabel returns an Apple style custom label (item1.X-ABLabel) of a line.
func abLabel(card *vnode, l *vline) string {
	if l.Group == "" {
		return ""
	}
	for _, p := range card.Props {
		if p.Name == "X-ABLABEL" && strings.EqualFold(p.Group, l.Group) {
			v := p.text()
			v = strings.TrimSuffix(strings.TrimPrefix(v, "_$!<"), ">!$_")
			return v
		}
	}
	return ""
}

// lineType maps the TYPE of an EMAIL / TEL / ADR line to a form option.
// "keep" means a custom label that the form leaves alone.
func lineType(card *vnode, l *vline, phone bool) (key, label string) {
	types := l.paramValues("TYPE")
	has := func(names ...string) bool {
		for _, n := range names {
			if slices.Contains(types, n) {
				return true
			}
		}
		return false
	}
	switch {
	case phone && has("cell", "mobile", "iphone"):
		key = "cell"
	case phone && has("fax"):
		key = "fax"
	case has("work"):
		key = "work"
	case has("home"):
		key = "home"
	}
	opts := emailTypes
	if phone {
		opts = phoneTypes
	}
	custom := abLabel(card, l)
	if key == "" {
		if custom != "" {
			return "keep", custom
		}
		key = "other"
	}
	if custom != "" {
		return key, custom
	}
	return key, optLabel(opts, key)
}

func telValue(l *vline) string {
	return strings.TrimPrefix(strings.TrimSpace(l.text()), "tel:")
}

func adrParts(l *vline) []string {
	parts := splitCompound(l.Value, ';')
	for len(parts) < 7 {
		parts = append(parts, "")
	}
	return parts
}

func nParts(card *vnode) []string {
	var parts []string
	if n := card.prop("N"); n != nil {
		parts = splitCompound(n.Value, ';')
	}
	for len(parts) < 5 {
		parts = append(parts, "")
	}
	return parts
}

func firstComponent(l *vline) string {
	if l == nil {
		return ""
	}
	return strings.TrimSpace(splitCompound(l.Value, ';')[0])
}

// derivedName is the name shown for a contact: FN, else N, ORG or email.
func derivedName(nparts []string, org string) string {
	var words []string
	for _, i := range []int{3, 1, 2, 0, 4} {
		if v := strings.TrimSpace(nparts[i]); v != "" {
			words = append(words, v)
		}
	}
	if len(words) > 0 {
		return strings.Join(words, " ")
	}
	return org
}

var bdayRe = regexp.MustCompile(`^(\d{4})-?(\d{2})-?(\d{2})$`)
var bdayNoYearRe = regexp.MustCompile(`^--(\d{2})-?(\d{2})$`)

// parseBday normalizes BDAY to YYYY-MM-DD or --MM-DD.
func parseBday(l *vline) (norm, label string) {
	if l == nil {
		return "", ""
	}
	v := strings.TrimSpace(l.Value)
	if i := strings.IndexByte(v, 'T'); i > 0 {
		v = v[:i]
	}
	if m := bdayNoYearRe.FindStringSubmatch(v); m != nil {
		norm = "--" + m[1] + "-" + m[2]
	} else if m := bdayRe.FindStringSubmatch(v); m != nil {
		norm = m[1] + "-" + m[2] + "-" + m[3]
		if l.param("X-APPLE-OMIT-YEAR") == m[1] {
			norm = "--" + m[2] + "-" + m[3]
		}
	} else {
		return v, v
	}
	if strings.HasPrefix(norm, "--") {
		if t, err := time.Parse("01-02", norm[2:]); err == nil {
			return norm, t.Format("2 January")
		}
		return norm, norm
	}
	if t, err := time.Parse("2006-01-02", norm); err == nil {
		return norm, t.Format("2 January 2006")
	}
	return norm, norm
}

// photoData returns an embedded contact photo. With sniff, only enough of it
// is decoded to recognize the image type (for list pages).
func photoData(card *vnode, sniff bool) ([]byte, string) {
	p := card.prop("PHOTO")
	if p == nil {
		return nil, ""
	}
	var raw string
	switch v := strings.TrimSpace(p.Value); {
	case strings.HasPrefix(v, "data:"):
		_, raw, _ = strings.Cut(v, ",")
	case strings.EqualFold(p.param("ENCODING"), "b") || strings.EqualFold(p.param("ENCODING"), "base64"):
		raw = v
	default:
		return nil, "" // links to external images are not fetched
	}
	raw = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, raw)
	if sniff && len(raw) > 64 {
		raw = raw[:64]
	}
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		if data, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(raw, "=")); err != nil {
			return nil, ""
		}
	}
	ct := http.DetectContentType(data)
	switch ct {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		return data, ct
	}
	return nil, ""
}

func initials(name string) string {
	var out []rune
	for _, w := range strings.Fields(name) {
		r, _ := utf8.DecodeRuneInString(w)
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			out = append(out, unicode.ToUpper(r))
		}
		if len(out) == 2 {
			break
		}
	}
	if len(out) == 0 {
		return "?"
	}
	return string(out)
}

func (s *Server) contactView(c *collection, o *pimObject, card *vnode) *contactView {
	v := &contactView{BookURI: c.URI, BookName: c.DisplayName, URI: o.URI, Etag: o.Etag}
	if v.BookName == "" {
		v.BookName = c.URI
	}
	q := "col=" + url.QueryEscape(c.URI) + "&uri=" + url.QueryEscape(o.URI)
	v.EditHref = s.prefix + ctURL + "edit?" + q
	v.ExportHref = s.prefix + ctURL + "export?" + q
	if card == nil {
		v.Name = o.URI
	} else {
		v.Org = firstComponent(card.prop("ORG"))
		if l := card.prop("ORG"); l != nil {
			var units []string
			for _, u := range splitCompound(l.Value, ';')[1:] {
				if u = strings.TrimSpace(u); u != "" {
					units = append(units, u)
				}
			}
			v.Dept = strings.Join(units, ", ")
		}
		v.Title = card.text("TITLE")
		v.Note = card.text("NOTE")
		v.Name = strings.TrimSpace(card.text("FN"))
		if v.Name == "" {
			v.Name = derivedName(nParts(card), v.Org)
		}
		for i, l := range card.props("EMAIL") {
			key, label := lineType(card, l, false)
			v.Emails = append(v.Emails, ctValue{Kind: "email", ID: strconv.Itoa(i), Type: key, Label: label, Value: strings.TrimSpace(l.text())})
		}
		for i, l := range card.props("TEL") {
			key, label := lineType(card, l, true)
			v.Phones = append(v.Phones, ctValue{Kind: "phone", ID: strconv.Itoa(i), Type: key, Label: label, Value: telValue(l)})
		}
		for i, l := range card.props("ADR") {
			key, label := lineType(card, l, false)
			p := adrParts(l)
			a := ctAddr{ID: strconv.Itoa(i), Type: key, Label: label, Street: p[2], City: p[3], Region: p[4], Zip: p[5], Country: p[6]}
			for _, line := range []string{p[0], p[1], p[2], strings.TrimSpace(p[5] + " " + p[3]), p[4], p[6]} {
				if line = strings.TrimSpace(line); line != "" {
					a.Lines = append(a.Lines, line)
				}
			}
			v.Addrs = append(v.Addrs, a)
		}
		for i, l := range card.props("URL") {
			val := strings.TrimSpace(l.text())
			u := ctValue{Kind: "url", ID: strconv.Itoa(i), Value: val}
			if pu, err := url.Parse(val); err == nil && (pu.Scheme == "http" || pu.Scheme == "https") {
				u.Link = val
			}
			v.URLs = append(v.URLs, u)
		}
		v.Bday, v.BdayLabel = parseBday(card.prop("BDAY"))
		if cat := card.prop("CATEGORIES"); cat != nil {
			for _, x := range splitCompound(cat.Value, ',') {
				if x = strings.TrimSpace(x); x != "" {
					v.Categories = append(v.Categories, x)
				}
			}
		}
		if data, _ := photoData(card, true); data != nil {
			v.Photo = s.prefix + ctURL + "photo?" + q + "&v=" + o.Etag
		}
		if v.Name == "" && len(v.Emails) > 0 {
			v.Name = v.Emails[0].Value
		}
		if v.Name == "" && len(v.Phones) > 0 {
			v.Name = v.Phones[0].Value
		}
	}
	if v.Name == "" {
		v.Name = "(no name)"
	}
	v.Initials = initials(v.Name)
	h := fnv.New32a()
	h.Write([]byte(v.Name))
	v.Color = avatarHues[h.Sum32()%uint32(len(avatarHues))]
	switch {
	case len(v.Emails) > 0:
		v.Sub = v.Emails[0].Value
	case len(v.Phones) > 0:
		v.Sub = v.Phones[0].Value
	default:
		v.Sub = v.Org
	}
	v.sortKey = strings.ToLower(v.Name)
	parts := []string{v.Name, v.Org, v.Dept, v.Title, v.Note, strings.Join(v.Categories, " ")}
	for _, e := range v.Emails {
		parts = append(parts, e.Value)
	}
	for _, p := range v.Phones {
		parts = append(parts, p.Value, digitsOnly(p.Value))
	}
	for _, a := range v.Addrs {
		parts = append(parts, a.Lines...)
	}
	v.search = strings.ToLower(strings.Join(parts, "\n"))
	return v
}

func digitsOnly(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
}

func (v *contactView) matches(q string) bool {
	for _, w := range strings.Fields(strings.ToLower(q)) {
		if strings.Contains(v.search, w) {
			continue
		}
		// "+49 171-23" also finds "0049 17123…" style numbers.
		if d := digitsOnly(w); len(d) >= 3 && strings.Contains(v.search, d) {
			continue
		}
		return false
	}
	return true
}

// --- list page ---

type bookRow struct {
	URI, Name, Href, ExportHref, DavURL string
	Count                               int
}

type contactsPage struct {
	webPage
	Book, Q, NewHref string
	DupesHref        string
	Count            int
	Books            []bookRow
	List             []*contactView
	Sel              *contactView
}

func (s *Server) renderContacts(w http.ResponseWriter, name string, p any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "same-origin")
	if err := ctTmpl.ExecuteTemplate(w, name, p); err != nil {
		s.log.Printf("template %s: %v", name, err)
	}
}

func (s *Server) contactsListURL(book, q, col, uri string) string {
	v := url.Values{}
	if book != "" {
		v.Set("book", book)
	}
	if q != "" {
		v.Set("q", q)
	}
	if uri != "" {
		v.Set("col", col)
		v.Set("uri", uri)
	}
	if len(v) == 0 {
		return s.prefix + ctURL
	}
	return s.prefix + ctURL + "?" + v.Encode()
}

// handleWebContacts serves /index.php/apps/contacts/.
func (s *Server) handleWebContacts(w http.ResponseWriter, r *http.Request) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	u := ws.user
	if r.Method == http.MethodPost {
		if !ws.csrfOK(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		msg, err := s.collectionAction(u, kindCard, r)
		back := s.prefix + ctURL
		if r.FormValue("action") == "update" {
			back = s.contactsListURL(r.FormValue("col"), "", "", "")
		}
		redirectWith(w, r, back, msg, err)
		return
	}
	q := r.URL.Query()
	page := contactsPage{webPage: s.newWebPage(ws, "Contacts", "contacts"), Book: q.Get("book"), Q: strings.TrimSpace(q.Get("q"))}
	page.Wide = true
	page.Prefix, page.Server = s.prefix, s.cfg.Name
	page.Msg, page.Err = q.Get("msg"), q.Get("err")
	books, err := s.listCollections(u, kindCard)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	var shown []*collection
	for _, b := range books {
		row := bookRow{URI: b.URI, Name: b.DisplayName, Href: s.contactsListURL(b.URI, page.Q, "", ""),
			ExportHref: s.prefix + ctURL + "export?col=" + url.QueryEscape(b.URI), DavURL: s.collectionHref(u, b)}
		if row.Name == "" {
			row.Name = b.URI
		}
		s.db.QueryRow(`SELECT COUNT(*) FROM objects WHERE collection_id=?`, b.ID).Scan(&row.Count)
		page.Books = append(page.Books, row)
		if page.Book == "" || page.Book == b.URI {
			shown = append(shown, b)
		}
	}
	page.NewHref = s.prefix + ctURL + "edit"
	page.DupesHref = s.prefix + ctURL + "duplicates"
	if page.Book != "" {
		page.NewHref += "?col=" + url.QueryEscape(page.Book)
		page.DupesHref += "?book=" + url.QueryEscape(page.Book)
	}
	selCol, selURI := q.Get("col"), q.Get("uri")
	for _, b := range shown {
		objs, err := s.listObjects(b)
		if err != nil {
			continue
		}
		for _, o := range objs {
			card, _ := parseVObject(o.Data, "VCARD")
			v := s.contactView(b, o, card)
			if page.Q != "" && !v.matches(page.Q) {
				continue
			}
			v.Href = s.contactsListURL(page.Book, page.Q, b.URI, o.URI)
			if b.URI == selCol && o.URI == selURI {
				v.On = true
			}
			page.List = append(page.List, v)
		}
	}
	slices.SortStableFunc(page.List, func(a, b *contactView) int { return strings.Compare(a.sortKey, b.sortKey) })
	last := ""
	for _, v := range page.List {
		r, _ := utf8.DecodeRuneInString(v.Name)
		letter := "#"
		if unicode.IsLetter(r) {
			letter = string(unicode.ToUpper(r))
		}
		if letter != last {
			v.Letter, last = letter, letter
		}
	}
	page.Count = len(page.List)
	// The selected contact may be outside the current filter.
	if selURI != "" {
		if c, _ := s.getCollection(u, kindCard, selCol); c != nil {
			if o, _ := s.getObject(c, selURI); o != nil {
				card, _ := parseVObject(o.Data, "VCARD")
				page.Sel = s.contactView(c, o, card)
				page.Sel.Big = true
				page.Title = page.Sel.Name
			}
		}
	}
	s.renderContacts(w, "contacts", page)
}

// handleContactFile serves photo, import and export.
func (s *Server) handleContactFile(w http.ResponseWriter, r *http.Request, sub string) {
	if sub == "import" || (sub == "export" && r.URL.Query().Get("uri") == "") {
		s.handlePIMFile(w, r, kindCard, sub, s.prefix+ctURL)
		return
	}
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	c, _ := s.getCollection(ws.user, kindCard, r.URL.Query().Get("col"))
	var o *pimObject
	if c != nil {
		o, _ = s.getObject(c, r.URL.Query().Get("uri"))
	}
	if o == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	if sub == "export" {
		card, _ := parseVObject(o.Data, "VCARD")
		name := s.contactView(c, o, card).Name
		w.Header().Set("Content-Type", "text/vcard; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name+".vcf"))
		w.Write([]byte(o.Data))
		return
	}
	card, err := parseVObject(o.Data, "VCARD")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	data, ct := photoData(card, false)
	if data == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Write(data)
}

// --- editor ---

type contactForm struct {
	BookURI, URI, Etag, Name                    string
	Given, Family, Org, Title, Note, Categories string
	Bday                                        string
	BdayYearless, HasPhoto                      bool
	EmailRows, PhoneRows, URLRows               []ctValue
	AdrRows                                     []ctAddr
	NewEmail, NewPhone, NewURL                  ctValue
	NewAdr                                      ctAddr
}

type contactEditPage struct {
	webPage
	F     contactForm
	Books []bookRow
	IsNew bool
	Back  string
}

func newRow(kind string) ctValue {
	switch kind {
	case "email":
		return ctValue{Kind: kind, Type: "home", Opts: emailTypes, Input: "email", Placeholder: "Email address"}
	case "phone":
		return ctValue{Kind: kind, Type: "cell", Opts: phoneTypes, Input: "tel", Placeholder: "Phone number"}
	}
	return ctValue{Kind: kind, Input: "text", Placeholder: "https://"}
}

func withOpts(rows []ctValue, kind string) []ctValue {
	out := make([]ctValue, len(rows))
	for i, r := range rows {
		n := newRow(kind)
		n.ID, n.Type, n.Value = r.ID, r.Type, r.Value
		if n.Opts != nil && r.Type == "keep" {
			n.Opts = append(slices.Clone(n.Opts), option{"keep", r.Label})
		}
		out[i] = n
	}
	return out
}

func formFromContact(v *contactView, card *vnode) contactForm {
	f := contactForm{BookURI: v.BookURI, URI: v.URI, Etag: v.Etag, Name: v.Name, Org: v.Org, Title: v.Title, Note: v.Note,
		Bday: v.Bday, Categories: strings.Join(v.Categories, ", ")}
	if card != nil {
		n := nParts(card)
		f.Given, f.Family = n[1], n[0]
		f.HasPhoto = card.prop("PHOTO") != nil
	}
	f.BdayYearless = strings.HasPrefix(f.Bday, "--") || (f.Bday != "" && !bdayRe.MatchString(f.Bday))
	f.EmailRows = withOpts(v.Emails, "email")
	f.PhoneRows = withOpts(v.Phones, "phone")
	f.URLRows = withOpts(v.URLs, "url")
	for _, a := range v.Addrs {
		a.Opts = adrTypes
		if a.Type == "keep" {
			a.Opts = append(slices.Clone(adrTypes), option{"keep", a.Label})
		}
		f.AdrRows = append(f.AdrRows, a)
	}
	f.NewEmail, f.NewPhone, f.NewURL = newRow("email"), newRow("phone"), newRow("url")
	f.NewAdr = ctAddr{Type: "home", Opts: adrTypes}
	// Without JavaScript there is always one empty row to fill in.
	if len(f.EmailRows) == 0 {
		f.EmailRows = []ctValue{f.NewEmail}
	}
	if len(f.PhoneRows) == 0 {
		f.PhoneRows = []ctValue{f.NewPhone}
	}
	if len(f.URLRows) == 0 {
		f.URLRows = []ctValue{f.NewURL}
	}
	return f
}

// rowEdit is one submitted row of a repeated field.
type rowEdit struct {
	id    int // index of the original line, -1 for new rows
	typ   string
	value string
	adr   []string // street, city, zip, region, country
}

func formRows(r *http.Request, kind string) []rowEdit {
	ids := r.PostForm[kind+"_id"]
	var out []rowEdit
	for i := range ids {
		e := rowEdit{id: -1, typ: formAt(r, kind+"_type", i)}
		if n, err := strconv.Atoi(ids[i]); err == nil {
			e.id = n
		}
		if kind == "adr" {
			for _, f := range []string{"street", "city", "zip", "region", "country"} {
				e.adr = append(e.adr, strings.TrimSpace(formAt(r, "adr_"+f, i)))
			}
		} else {
			e.value = strings.TrimSpace(formAt(r, kind+"_value", i))
		}
		out = append(out, e)
	}
	return out
}

func formAt(r *http.Request, key string, i int) string {
	if v := r.PostForm[key]; i < len(v) {
		return v[i]
	}
	return ""
}

func (e *rowEdit) empty() bool {
	if e.adr != nil {
		return strings.Join(e.adr, "") == ""
	}
	return e.value == ""
}

// setLineType replaces the TYPE of a line, keeping "pref".
func setLineType(l *vline, typ string, v4 bool) {
	var vals []string
	for _, t := range l.paramValues("TYPE") {
		if t == "pref" || t == "internet" {
			vals = append(vals, t)
		}
	}
	if typ != "other" {
		vals = append(vals, typ)
	}
	for i := range vals {
		if !v4 {
			vals[i] = strings.ToUpper(vals[i])
		}
	}
	l.setParam("TYPE", vals...)
	l.Group = ""
}

// applyRows updates the name lines of a card from the submitted rows.
func applyRows(card *vnode, name string, rows []rowEdit, v4 bool) {
	orig := card.props(name)
	keep := map[*vline]bool{}
	var added []*vline
	setVal := func(l *vline, e rowEdit) {
		switch name {
		case "TEL":
			if strings.EqualFold(l.param("VALUE"), "uri") || strings.HasPrefix(l.Value, "tel:") {
				l.setValue("tel:" + e.value)
			} else {
				l.setValue(escapeText(e.value))
			}
		case "URL":
			l.setValue(e.value)
		case "ADR":
			p := adrParts(l)
			p[2], p[3], p[5], p[4], p[6] = e.adr[0], e.adr[1], e.adr[2], e.adr[3], e.adr[4]
			l.setValue(joinCompound(p))
		default:
			l.setValue(escapeText(e.value))
		}
	}
	current := func(l *vline) string {
		switch name {
		case "TEL":
			return telValue(l)
		case "ADR":
			p := adrParts(l)
			return strings.Join([]string{p[2], p[3], p[5], p[4], p[6]}, "\x00")
		}
		return strings.TrimSpace(l.text())
	}
	for _, e := range rows {
		submitted := e.value
		if e.adr != nil {
			submitted = strings.Join(e.adr, "\x00")
		}
		if e.id >= 0 && e.id < len(orig) {
			l := orig[e.id]
			if e.empty() || keep[l] {
				continue
			}
			keep[l] = true
			if current(l) != submitted {
				setVal(l, e)
			}
			if name != "URL" && e.typ != "" && e.typ != "keep" {
				if key, _ := lineType(card, l, name == "TEL"); key != e.typ {
					setLineType(l, e.typ, v4)
				}
			}
			continue
		}
		if e.empty() {
			continue
		}
		l := &vline{Name: name}
		if name == "ADR" {
			l.Value = ";;;;;;"
		}
		setVal(l, e)
		if name != "URL" && e.typ != "" && e.typ != "keep" {
			setLineType(l, e.typ, v4)
		}
		added = append(added, l)
	}
	var out []*vline
	last := -1
	for _, p := range card.Props {
		if p.Name == name && !keep[p] {
			continue
		}
		out = append(out, p)
		if p.Name == name {
			last = len(out) - 1
		}
	}
	if last < 0 {
		out = append(out, added...)
	} else {
		out = slices.Insert(out, last+1, added...)
	}
	card.Props = out
}

// removeOrphanLabels drops X-ABLabel lines whose group is no longer used.
func removeOrphanLabels(card *vnode) {
	used := map[string]bool{}
	for _, p := range card.Props {
		if p.Group != "" && p.Name != "X-ABLABEL" {
			used[strings.ToLower(p.Group)] = true
		}
	}
	out := card.Props[:0]
	for _, p := range card.Props {
		if p.Name == "X-ABLABEL" && p.Group != "" && !used[strings.ToLower(p.Group)] {
			continue
		}
		out = append(out, p)
	}
	card.Props = out
}

// applyContactForm updates card from the form. It returns an error when
// the contact would have no name at all.
func applyContactForm(card *vnode, r *http.Request, isNew bool) error {
	v4 := strings.HasPrefix(strings.TrimSpace(card.text("VERSION")), "4")
	oldN := nParts(card)
	oldOrg := firstComponent(card.prop("ORG"))
	oldDerived := derivedName(oldN, oldOrg)

	given, family := strings.TrimSpace(r.FormValue("given")), strings.TrimSpace(r.FormValue("family"))
	nChanged := given != strings.TrimSpace(oldN[1]) || family != strings.TrimSpace(oldN[0])
	if nChanged || card.prop("N") == nil {
		n := slices.Clone(oldN)
		n[0], n[1] = family, given
		card.setProp("N", newVLine("N", joinCompound(n)))
	}
	org := strings.TrimSpace(r.FormValue("org"))
	orgChanged := org != oldOrg
	if orgChanged {
		if org == "" {
			card.removeProps("ORG")
		} else {
			parts := []string{org}
			if l := card.prop("ORG"); l != nil {
				parts = append(parts, splitCompound(l.Value, ';')[1:]...)
			}
			card.setProp("ORG", newVLine("ORG", joinCompound(parts)))
		}
	}
	card.setText("TITLE", r.FormValue("title"))
	card.setText("NOTE", r.FormValue("note"))

	applyRows(card, "EMAIL", formRows(r, "email"), v4)
	applyRows(card, "TEL", formRows(r, "phone"), v4)
	applyRows(card, "ADR", formRows(r, "adr"), v4)
	applyRows(card, "URL", formRows(r, "url"), v4)
	removeOrphanLabels(card)

	bday := strings.TrimSpace(r.FormValue("bday"))
	if cur, _ := parseBday(card.prop("BDAY")); bday != cur {
		switch m, m2 := bdayRe.FindStringSubmatch(bday), bdayNoYearRe.FindStringSubmatch(bday); {
		case bday == "":
			card.removeProps("BDAY")
		case m != nil && v4:
			card.setProp("BDAY", newVLine("BDAY", m[1]+m[2]+m[3]))
		case m != nil:
			card.setProp("BDAY", newVLine("BDAY", m[1]+"-"+m[2]+"-"+m[3]))
		case m2 != nil && v4:
			card.setProp("BDAY", newVLine("BDAY", "--"+m2[1]+m2[2]))
		case m2 != nil:
			card.setProp("BDAY", newVLine("BDAY", "--"+m2[1]+"-"+m2[2]))
		default:
			return errors.New("please enter the birthday as YYYY-MM-DD (or --MM-DD without a year)")
		}
	}

	var cats []string
	for _, c := range strings.Split(r.FormValue("categories"), ",") {
		if c = strings.TrimSpace(c); c != "" {
			cats = append(cats, c)
		}
	}
	var curCats []string
	if l := card.prop("CATEGORIES"); l != nil {
		for _, c := range splitCompound(l.Value, ',') {
			if c = strings.TrimSpace(c); c != "" {
				curCats = append(curCats, c)
			}
		}
	}
	if !slices.Equal(cats, curCats) {
		if len(cats) == 0 {
			card.removeProps("CATEGORIES")
		} else {
			esc := make([]string, len(cats))
			for i, c := range cats {
				esc[i] = escapeText(c)
			}
			card.setProp("CATEGORIES", newVLine("CATEGORIES", strings.Join(esc, ",")))
		}
	}
	if r.FormValue("nophoto") != "" {
		card.removeProps("PHOTO")
	}

	// FN follows the name unless it was set to something else elsewhere.
	fn := strings.TrimSpace(card.text("FN"))
	if isNew || fn == "" || ((nChanged || orgChanged) && fn == oldDerived) {
		fn = derivedName(nParts(card), firstComponent(card.prop("ORG")))
		if fn == "" {
			if e := card.prop("EMAIL"); e != nil {
				fn = strings.TrimSpace(e.text())
			} else if t := card.prop("TEL"); t != nil {
				fn = telValue(t)
			}
		}
		if fn == "" {
			return errors.New("please enter a name, an organization, an email address or a phone number")
		}
		card.setText("FN", fn)
	}
	card.setProp("REV", newVLine("REV", time.Now().UTC().Format("20060102T150405Z")))
	return nil
}

// handleWebContactEdit serves /index.php/apps/contacts/edit.
func (s *Server) handleWebContactEdit(w http.ResponseWriter, r *http.Request) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	u := ws.user
	books, _ := s.listCollections(u, kindCard)
	page := contactEditPage{webPage: s.newWebPage(ws, "Contact", "contacts")}
	page.Prefix, page.Server = s.prefix, s.cfg.Name
	for _, b := range books {
		name := b.DisplayName
		if name == "" {
			name = b.URI
		}
		page.Books = append(page.Books, bookRow{URI: b.URI, Name: name})
	}
	if len(books) == 0 {
		redirectWith(w, r, s.prefix+ctURL, "", errors.New("create an address book first"))
		return
	}
	col, uri := r.FormValue("col"), r.FormValue("uri")
	c, _ := s.getCollection(u, kindCard, col)
	var o *pimObject
	if c != nil && uri != "" {
		o, _ = s.getObject(c, uri)
	}
	if uri != "" && o == nil {
		redirectWith(w, r, s.prefix+ctURL, "", errors.New("the contact no longer exists"))
		return
	}
	if c == nil {
		c = books[0]
	}
	var card *vnode
	if o != nil {
		var err error
		if card, err = parseVObject(o.Data, "VCARD"); err != nil {
			redirectWith(w, r, s.contactsListURL("", "", c.URI, o.URI), "", errors.New("this contact can't be edited here"))
			return
		}
	}
	page.IsNew = o == nil
	page.Back = s.prefix + ctURL
	if o != nil {
		page.Back = s.contactsListURL("", "", c.URI, o.URI)
	}

	if r.Method == http.MethodPost {
		if !ws.csrfOK(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		switch r.FormValue("action") {
		case "delete":
			if o == nil {
				http.Error(w, "invalid request", http.StatusBadRequest)
				return
			}
			err := s.deleteObject(c, o.URI)
			redirectWith(w, r, s.contactsListURL(r.FormValue("book"), "", "", ""), "Contact deleted.", err)
			return
		case "save":
		default:
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		target, _ := s.getCollection(u, kindCard, r.FormValue("target"))
		if target == nil {
			target = c
		}
		var err error
		if o != nil && r.FormValue("etag") != "" && r.FormValue("etag") != o.Etag {
			err = errors.New("this contact was changed on another device in the meantime; reload the page and try again")
		}
		if card == nil {
			card = &vnode{Name: "VCARD", Props: []*vline{newVLine("VERSION", "3.0"), newVLine("PRODID", "-//GoNext//Web//EN"), newVLine("UID", newUID())}}
		}
		if err == nil {
			err = applyContactForm(card, r, o == nil)
		}
		if err == nil {
			data := card.String()
			newURI := ""
			switch {
			case o == nil:
				newURI = s.freeObjectURI(target, card.text("UID"), ".vcf")
				err = s.storeObject(target, newURI, data, true)
			case target.ID != c.ID:
				newURI, err = s.moveObject(c, target, o.URI, data)
			default:
				newURI = o.URI
				err = s.storeObject(c, o.URI, data, false)
			}
			if err == nil {
				redirectWith(w, r, s.contactsListURL("", "", target.URI, newURI), "Contact saved.", nil)
				return
			}
		}
		// Show the form again with what was entered.
		page.Err = err.Error()
		if o != nil {
			card, _ = parseVObject(o.Data, "VCARD")
		}
		v := &contactView{BookURI: target.URI}
		if o != nil {
			v = s.contactView(c, o, card)
			v.BookURI = target.URI
		}
		page.F = formFromContact(v, card)
		page.F.Given, page.F.Family = r.FormValue("given"), r.FormValue("family")
		page.F.Org, page.F.Title, page.F.Note = r.FormValue("org"), r.FormValue("title"), r.FormValue("note")
		page.F.Bday, page.F.Categories = r.FormValue("bday"), r.FormValue("categories")
		w.WriteHeader(http.StatusBadRequest)
		s.renderContacts(w, "contact-edit", page)
		return
	}

	v := &contactView{BookURI: c.URI}
	if o != nil {
		v = s.contactView(c, o, card)
		page.Title = v.Name
	}
	page.F = formFromContact(v, card)
	s.renderContacts(w, "contact-edit", page)
}
