package server

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Duplicate contacts (/index.php/apps/contacts/duplicates): contacts of one
// address book that share a name, an email address or a phone number are
// shown as groups; merging one keeps the chosen contact, adds everything the
// others have that it lacks, and deletes the others (synced devices follow).

func init() {
	template.Must(ctTmpl.Parse(`
{{define "contact-dupes"}}{{template "top" .}}
<div class="card">
<div class="crumbs"><a href="{{.Back}}">← Contacts</a></div>
<h1>Duplicate contacts</h1>
{{if or .Auto .Groups}}<p class="muted">Contacts in the same address book that share a name, an email address or a phone number.
Merging keeps one contact, adds everything the others have that it lacks, then deletes the others.</p>
{{else}}<p class="muted">No duplicates found{{if .BookName}} in {{.BookName}}{{end}}.</p>{{end}}
</div>
{{if .Auto}}<form class="card" method="post" action="{{$.Prefix}}/index.php/apps/contacts/duplicates">
<input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="book" value="{{$.Book}}"><input type="hidden" name="auto" value="1">
<h2 style="margin-top:0">{{len .Auto}} clear-cut group{{if ne (len .Auto) 1}}s{{end}}</h2>
<p class="muted">The same person: same name (or one is a shorter form of the other), connected by an email address or phone number, and no differing birthday, company or gender.
They can be merged in one go; the most complete contact is kept. Uncheck any you want to leave alone.</p>
<details style="margin:8px 0"><summary>Review {{.AutoContacts}} contacts in {{len .Auto}} group{{if ne (len .Auto) 1}}s{{end}}</summary>
<div class="dup-auto">{{range .Auto}}<label class="row" style="margin:0;align-items:flex-start"><input type="checkbox" name="g" value="{{.Key}}" checked>
<span><b>{{(index .Contacts 0).Name}}</b> <span class="muted">← {{range $i, $c := .Contacts}}{{if $i}}{{if gt $i 1}}, {{end}}{{$c.Name}}{{end}}{{end}} · {{.Reason}}{{if not $.Book}} · {{.BookName}}{{end}}</span></span></label>
{{end}}</div></details>
<div class="row"><button class="btn small">Merge {{len .Auto}} group{{if ne (len .Auto) 1}}s{{end}} automatically</button></div>
</form>{{end}}
{{if .Groups}}<div class="card"><h2 style="margin:0">{{len .Groups}} group{{if ne (len .Groups) 1}}s{{end}} need{{if eq (len .Groups) 1}}s{{end}} a decision</h2>
<p class="muted" style="margin-bottom:0">Choose the contact to keep. Uncheck a contact to leave it out.</p></div>{{end}}
{{range .Groups}}<form class="card" method="post" action="{{$.Prefix}}/index.php/apps/contacts/duplicates">
<input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="col" value="{{.BookURI}}"><input type="hidden" name="book" value="{{$.Book}}">
<div class="muted" style="margin-bottom:10px">{{.BookName}} · {{.Reason}}{{if .Conflict}} · <b>{{.Conflict}}</b>{{end}}</div>
<div class="dup-grid">
{{range $i, $c := .Contacts}}<div class="dup-item">
<div class="ct-head" style="margin-bottom:8px">{{template "avatar" $c}}<div><b>{{$c.Name}}</b>{{if or $c.Title $c.Org}}<div class="muted">{{$c.Title}}{{if and $c.Title $c.Org}} · {{end}}{{$c.Org}}</div>{{end}}</div></div>
<dl class="kv">
{{range $c.Emails}}<dt>{{.Label}}</dt><dd>{{.Value}}</dd>{{end}}
{{range $c.Phones}}<dt>{{.Label}}</dt><dd>{{.Value}}</dd>{{end}}
{{range $c.Addrs}}<dt>{{.Label}}</dt><dd>{{range $j, $l := .Lines}}{{if $j}}, {{end}}{{$l}}{{end}}</dd>{{end}}
{{if $c.BdayLabel}}<dt>Birthday</dt><dd>{{$c.BdayLabel}}</dd>{{end}}
{{if $c.Note}}<dt>Notes</dt><dd style="white-space:pre-wrap">{{$c.Note}}</dd>{{end}}
</dl>
<div class="row" style="margin-top:10px">
<label class="row" style="margin:0"><input type="radio" name="keep" value="{{$c.URI}}" {{if eq $i 0}}checked{{end}}> Keep this one</label>
<label class="row" style="margin:0"><input type="checkbox" name="uri" value="{{$c.URI}}" checked> Include</label>
</div></div>{{end}}
</div>
<div class="row" style="margin-top:12px"><button class="btn small">Merge {{len .Contacts}} contacts</button></div>
</form>{{end}}
<style>.dup-grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(260px,1fr));gap:12px}
.dup-item{border:1px solid var(--line);border-radius:10px;padding:12px;min-width:0}
.dup-item .kv{grid-template-columns:84px minmax(0,1fr);font-size:14px}
.dup-auto{display:flex;flex-direction:column;gap:6px;margin-top:8px;max-height:50vh;overflow:auto}</style>
{{template "bottom" .}}{{end}}
`))
}

type dupGroup struct {
	BookURI, BookName, Reason string
	Conflict                  string // why the group can't be merged automatically
	Contacts                  []*contactView
	book                      *collection
}

// Key identifies a clear-cut group in the auto-merge form: its address book
// and the contact that is kept.
func (g dupGroup) Key() string { return g.BookURI + "/" + g.Contacts[0].URI }

type dupesPage struct {
	webPage
	Book, BookName, Back string
	Auto                 []dupGroup // clear-cut, can be merged in one go
	AutoContacts         int
	Groups               []dupGroup // need a decision
}

// phoneKey normalizes a phone number so "+49 171 1234567", "0049171…" and
// "0171 1234567" match: the last 9 digits. Short numbers are not compared.
func phoneKey(s string) string {
	d := digitsOnly(s)
	if len(d) < 7 {
		return ""
	}
	if len(d) > 9 {
		d = d[len(d)-9:]
	}
	return d
}

// nameKey normalizes a display name: lower case, letters and digits only,
// words sorted ("Doe, John" matches "John Doe").
func nameKey(name string) string {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	slices.Sort(words)
	return strings.Join(words, " ")
}

// findDuplicates groups the contacts of one address book that share a name,
// an email address or a phone number. Within a group, the most complete
// contact comes first.
func findDuplicates(views []*contactView, cards []*vnode) [][]int {
	parent := make([]int, len(views))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	seen := map[string]int{}
	link := func(key string, i int) {
		if j, ok := seen[key]; ok {
			parent[find(i)] = find(j)
		} else {
			seen[key] = i
		}
	}
	for i, v := range views {
		if cards[i] == nil {
			continue
		}
		if k := nameKey(v.Name); k != "" && v.Name != "(no name)" {
			link("n:"+k, i)
		}
		for _, e := range v.Emails {
			if e.Value != "" {
				link("e:"+strings.ToLower(e.Value), i)
			}
		}
		for _, p := range v.Phones {
			if k := phoneKey(p.Value); k != "" {
				link("t:"+k, i)
			}
		}
	}
	byRoot := map[int][]int{}
	var roots []int
	for i := range views {
		r := find(i)
		if _, ok := byRoot[r]; !ok {
			roots = append(roots, r)
		}
		byRoot[r] = append(byRoot[r], i)
	}
	var out [][]int
	for _, r := range roots {
		g := byRoot[r]
		if len(g) < 2 {
			continue
		}
		slices.SortStableFunc(g, func(a, b int) int { return cardScore(cards[b]) - cardScore(cards[a]) })
		out = append(out, g)
	}
	return out
}

// cardScore rates how complete a contact is, to suggest which one to keep.
func cardScore(card *vnode) int {
	if card == nil {
		return 0
	}
	n := len(card.Props)
	if card.prop("PHOTO") != nil {
		n += 5
	}
	return n
}

// dupReason describes what the contacts of a group have in common.
func dupReason(views []*contactView) string {
	count := func(keys func(*contactView) []string) bool {
		seen := map[string]bool{}
		for _, v := range views {
			own := map[string]bool{}
			for _, k := range keys(v) {
				if k == "" || own[k] {
					continue
				}
				own[k] = true
				if seen[k] {
					return true
				}
				seen[k] = true
			}
		}
		return false
	}
	var why []string
	if count(func(v *contactView) []string { return []string{nameKey(v.Name)} }) {
		why = append(why, "same name")
	}
	if count(func(v *contactView) []string {
		var k []string
		for _, e := range v.Emails {
			k = append(k, strings.ToLower(e.Value))
		}
		return k
	}) {
		why = append(why, "same email")
	}
	if count(func(v *contactView) []string {
		var k []string
		for _, p := range v.Phones {
			k = append(k, phoneKey(p.Value))
		}
		return k
	}) {
		why = append(why, "same phone")
	}
	return strings.Join(why, ", ")
}

// singleProps are properties a contact has at most once: the kept contact's
// value wins, a missing one is taken from the others.
var singleProps = map[string]bool{"FN": true, "N": true, "BDAY": true, "ANNIVERSARY": true, "ORG": true, "TITLE": true,
	"ROLE": true, "PHOTO": true, "LOGO": true, "NICKNAME": true, "GENDER": true, "KIND": true, "TZ": true, "GEO": true,
	"SORT-STRING": true, "CLASS": true}

// mergeLineKey identifies a property value, so the same email, number or
// address is not added twice.
func mergeLineKey(l *vline) string {
	v := strings.TrimSpace(l.Value)
	switch l.Name {
	case "EMAIL":
		v = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(l.text()), "mailto:"))
	case "TEL":
		if k := phoneKey(telValue(l)); k != "" {
			v = k
		} else {
			v = digitsOnly(telValue(l))
		}
	case "URL":
		v = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(l.text())), "/")
	default:
		v = strings.ToLower(strings.Join(strings.Fields(v), ""))
	}
	return l.Name + ":" + v
}

// mergeCards adds to dst what the other contacts have and dst lacks: emails,
// numbers, addresses and other repeatable fields (with their custom labels),
// missing single fields, groups and notes.
func mergeCards(dst *vnode, srcs []*vnode) {
	have := map[string]bool{}
	nextItem := 1
	for _, l := range dst.Props {
		have[mergeLineKey(l)] = true
		if g := strings.ToLower(l.Group); strings.HasPrefix(g, "item") {
			if n, err := strconv.Atoi(g[4:]); err == nil && n >= nextItem {
				nextItem = n + 1
			}
		}
	}
	var cats []string
	catSeen := map[string]bool{}
	addCats := func(l *vline) {
		for _, c := range splitCompound(l.Value, ',') {
			if c = strings.TrimSpace(c); c != "" && !catSeen[strings.ToLower(c)] {
				catSeen[strings.ToLower(c)] = true
				cats = append(cats, c)
			}
		}
	}
	for _, l := range dst.props("CATEGORIES") {
		addCats(l)
	}
	note := dst.text("NOTE")
	for _, src := range srcs {
		labels := map[string][]*vline{}
		for _, l := range src.Props {
			if l.Name == "X-ABLABEL" && l.Group != "" {
				g := strings.ToLower(l.Group)
				labels[g] = append(labels[g], l)
			}
		}
		for _, l := range src.Props {
			switch {
			case l.Name == "VERSION" || l.Name == "PRODID" || l.Name == "UID" || l.Name == "REV" || l.Name == "X-ABLABEL":
				continue
			case l.Name == "CATEGORIES":
				addCats(l)
				continue
			case l.Name == "NOTE":
				if t := strings.TrimSpace(l.text()); t != "" && !strings.Contains(note, t) {
					if note != "" {
						note += "\n\n"
					}
					note += t
				}
				continue
			case singleProps[l.Name]:
				if p := dst.prop(l.Name); p == nil || strings.Trim(p.Value, "; ") == "" {
					c := *l
					c.Group, c.raw = "", ""
					dst.setProp(l.Name, &c)
				}
				continue
			}
			k := mergeLineKey(l)
			if have[k] {
				continue
			}
			have[k] = true
			c := *l
			if l.Group == "" {
				dst.Props = append(dst.Props, &c)
				continue
			}
			// Grouped lines (item1.EMAIL + item1.X-ABLabel) get a fresh group.
			g := "item" + strconv.Itoa(nextItem)
			nextItem++
			c.Group, c.raw = g, ""
			dst.Props = append(dst.Props, &c)
			for _, lab := range labels[strings.ToLower(l.Group)] {
				lc := *lab
				lc.Group, lc.raw = g, ""
				dst.Props = append(dst.Props, &lc)
			}
		}
	}
	if len(cats) > 0 {
		esc := make([]string, len(cats))
		for i, c := range cats {
			esc[i] = escapeText(c)
		}
		dst.setProp("CATEGORIES", newVLine("CATEGORIES", strings.Join(esc, ",")))
	}
	dst.setText("NOTE", note)
}

// mergeContacts merges the contacts uris of c into keep and deletes them.
func (s *Server) mergeContacts(c *collection, keep string, uris []string) (int, error) {
	if c.ReadOnly {
		return 0, errors.New("this address book is shared with you read-only")
	}
	if !slices.Contains(uris, keep) {
		return 0, errors.New("the contact to keep must be included")
	}
	ko, err := s.getObject(c, keep)
	if err != nil || ko == nil {
		return 0, errors.New("the contact to keep no longer exists")
	}
	dst, err := parseVObject(ko.Data, "VCARD")
	if err != nil {
		return 0, errors.New("the contact to keep can't be read")
	}
	var srcs []*vnode
	var gone []string
	for _, uri := range uris {
		if uri == keep || slices.Contains(gone, uri) {
			continue
		}
		o, err := s.getObject(c, uri)
		if err != nil || o == nil {
			continue
		}
		card, err := parseVObject(o.Data, "VCARD")
		if err != nil {
			return 0, errors.New("one of the contacts can't be read, so it was not merged")
		}
		srcs = append(srcs, card)
		gone = append(gone, uri)
	}
	if len(srcs) == 0 {
		return 0, errors.New("choose at least two contacts to merge")
	}
	mergeCards(dst, srcs)
	if err := s.storeObject(c, keep, dst.String(), false); err != nil {
		return 0, err
	}
	for _, uri := range gone {
		if err := s.deleteObject(c, uri); err != nil {
			return 0, err
		}
	}
	return len(gone), nil
}

// wordSubset reports whether every word of a is also in b (both nameKeys).
func wordSubset(a, b string) bool {
	bw := strings.Fields(b)
	for _, w := range strings.Fields(a) {
		if !slices.Contains(bw, w) {
			return false
		}
	}
	return true
}

// autoMerge decides whether a group of duplicates is clear-cut enough to be
// merged without asking. It reorders the group so the contact to keep comes
// first and returns "", or returns why someone should look at it:
//   - the names differ (other than one being a shorter form of another),
//   - the birthday, company or gender differ, or
//   - contacts with an email address or phone number aren't all connected by
//     a shared one (two "John Smith"s with different numbers).
func autoMerge(g []*contactView) string {
	full := -1
	for i, v := range g {
		k := nameKey(v.Name)
		if k == "" || v.Name == "(no name)" {
			continue
		}
		if full < 0 || len(strings.Fields(k)) > len(strings.Fields(nameKey(g[full].Name))) {
			full = i
		}
	}
	if full >= 0 {
		fk := nameKey(g[full].Name)
		for _, v := range g {
			if k := nameKey(v.Name); k != "" && v.Name != "(no name)" && !wordSubset(k, fk) {
				return "different names"
			}
		}
	}
	for _, f := range []struct {
		what string
		val  func(*contactView) string
	}{
		{"different birthdays", func(v *contactView) string { return v.Bday }},
		{"different companies", func(v *contactView) string { return nameKey(v.Org) }},
	} {
		seen := ""
		for _, v := range g {
			if x := f.val(v); x != "" {
				if seen != "" && x != seen {
					return f.what
				}
				seen = x
			}
		}
	}
	// Contacts with any email or phone must be connected through them.
	parent := make([]int, len(g))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	owner := map[string]int{}
	var reachable []int
	for i, v := range g {
		var keys []string
		for _, e := range v.Emails {
			if e.Value != "" {
				keys = append(keys, "e:"+strings.ToLower(e.Value))
			}
		}
		for _, p := range v.Phones {
			if k := phoneKey(p.Value); k != "" {
				keys = append(keys, "t:"+k)
			}
		}
		if len(keys) > 0 {
			reachable = append(reachable, i)
		}
		for _, k := range keys {
			if j, ok := owner[k]; ok {
				parent[find(i)] = find(j)
			} else {
				owner[k] = i
			}
		}
	}
	for _, i := range reachable {
		if find(i) != find(reachable[0]) {
			return "same name, but no email address or phone number in common"
		}
	}
	// Keep the most complete contact (the group is sorted that way) unless
	// its name is a shorter form: then the first one with the full name.
	if full >= 0 {
		fk := nameKey(g[full].Name)
		for i, v := range g {
			if nameKey(v.Name) == fk {
				g[0], g[i] = g[i], g[0]
				break
			}
		}
	}
	return ""
}

// dupGroups finds the duplicates in the user's writable address books (or
// only in book), split into clear-cut and unclear groups.
func (s *Server) dupGroups(u *User, book string) (auto, unclear []dupGroup, bookName string, err error) {
	books, err := s.listCollections(u, kindCard)
	if err != nil {
		return nil, nil, "", err
	}
	for _, b := range books {
		if book != "" && b.URI != book {
			continue
		}
		name := b.DisplayName
		if name == "" {
			name = b.URI
		}
		if book != "" {
			bookName = name
		}
		if b.ReadOnly {
			continue
		}
		objs, err := s.listObjects(b)
		if err != nil {
			continue
		}
		var views []*contactView
		var cards []*vnode
		for _, o := range objs {
			card, err := parseVObject(o.Data, "VCARD")
			if err != nil {
				card = nil
			}
			views = append(views, s.contactView(b, o, card))
			cards = append(cards, card)
		}
		for _, g := range findDuplicates(views, cards) {
			grp := dupGroup{BookURI: b.URI, BookName: name, book: b}
			for _, i := range g {
				grp.Contacts = append(grp.Contacts, views[i])
			}
			grp.Reason = dupReason(grp.Contacts)
			if grp.Conflict = autoMerge(grp.Contacts); grp.Conflict == "" {
				auto = append(auto, grp)
			} else {
				unclear = append(unclear, grp)
			}
		}
	}
	byName := func(a, b dupGroup) int {
		return strings.Compare(strings.ToLower(a.Contacts[0].Name), strings.ToLower(b.Contacts[0].Name))
	}
	slices.SortStableFunc(auto, byName)
	slices.SortStableFunc(unclear, byName)
	return auto, unclear, bookName, nil
}

// handleWebContactDupes serves /index.php/apps/contacts/duplicates.
func (s *Server) handleWebContactDupes(w http.ResponseWriter, r *http.Request) {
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
		book := r.FormValue("book")
		back := s.prefix + ctURL + "duplicates"
		if book != "" {
			back += "?book=" + url.QueryEscape(book)
		}
		if r.FormValue("auto") != "" {
			s.autoMergeDupes(w, r, u, book, back)
			return
		}
		c, _ := s.getCollection(u, kindCard, r.FormValue("col"))
		if c == nil {
			redirectWith(w, r, back, "", errors.New("the address book no longer exists"))
			return
		}
		n, err := s.mergeContacts(c, r.FormValue("keep"), r.Form["uri"])
		msg := ""
		if err == nil {
			msg = "Merged " + strconv.Itoa(n+1) + " contacts into one."
		}
		redirectWith(w, r, back, msg, err)
		return
	}
	q := r.URL.Query()
	page := dupesPage{webPage: s.newWebPage(ws, "Duplicate contacts", "contacts"), Book: q.Get("book")}
	page.Prefix, page.Server = s.prefix, s.cfg.Name
	page.Msg, page.Err = q.Get("msg"), q.Get("err")
	page.Back = s.contactsListURL(page.Book, "", "", "")
	var err error
	if page.Auto, page.Groups, page.BookName, err = s.dupGroups(u, page.Book); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	for _, g := range page.Auto {
		page.AutoContacts += len(g.Contacts)
	}
	s.renderContacts(w, "contact-dupes", page)
}

// autoMergeDupes merges the clear-cut groups the user left checked. The
// groups are found again rather than taken from the form, so only what is
// still clear-cut now gets merged.
func (s *Server) autoMergeDupes(w http.ResponseWriter, r *http.Request, u *User, book, back string) {
	auto, _, _, err := s.dupGroups(u, book)
	if err != nil {
		redirectWith(w, r, back, "", err)
		return
	}
	chosen := r.Form["g"]
	groups, merged, failed := 0, 0, 0
	var firstErr error
	for _, g := range auto {
		if !slices.Contains(chosen, g.Key()) {
			continue
		}
		uris := make([]string, len(g.Contacts))
		for i, c := range g.Contacts {
			uris[i] = c.URI
		}
		n, err := s.mergeContacts(g.book, uris[0], uris)
		if err != nil {
			failed++
			if firstErr == nil {
				firstErr = errors.New(g.Contacts[0].Name + ": " + err.Error())
			}
			continue
		}
		groups++
		merged += n + 1
	}
	if groups == 0 && failed == 0 {
		redirectWith(w, r, back, "", errors.New("nothing to merge: no clear-cut groups were selected"))
		return
	}
	msg := "Merged " + strconv.Itoa(merged) + " contacts into " + strconv.Itoa(groups) + "."
	if failed > 0 {
		firstErr = errors.New(strconv.Itoa(failed) + " group(s) could not be merged, e.g. " + firstErr.Error())
	}
	redirectWith(w, r, back, msg, firstErr)
}
