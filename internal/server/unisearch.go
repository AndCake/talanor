package server

// Search across everything (/apps/search/?q=, the Nextcloud unified search
// API): providers for files (names and contents), contacts, calendar
// events and tasks are built in; modules add theirs with Host.AddSearch
// (Mail). File contents come from file_fts, kept up to date in the
// background by indexText from the files' text (textextract.go).

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const fulltextSchema = `
CREATE VIRTUAL TABLE IF NOT EXISTS file_fts USING fts5(body, tokenize='unicode61 remove_diacritics 2');
CREATE TABLE IF NOT EXISTS file_text (
  file_id INTEGER PRIMARY KEY REFERENCES files(id) ON DELETE CASCADE,
  etag    TEXT NOT NULL
);
CREATE TRIGGER IF NOT EXISTS file_text_gone AFTER DELETE ON file_text BEGIN
  DELETE FROM file_fts WHERE rowid = old.file_id;
END;
`

// SearchResult is one hit of a search provider.
type SearchResult struct {
	Title   string
	Subline string // where / when
	// Snippet is text around the match; the matched words are wrapped in
	// \x02 … \x03 (shown highlighted).
	Snippet string
	Link    string // below /index.php, or absolute
	Thumb   string // optional preview image URL
	Time    int64  // for sorting within the provider (newest first); 0 = keep order
}

// SearchProvider searches one kind of content for a user.
type SearchProvider struct {
	ID, Title string
	Order     int
	Search    func(ctx context.Context, u *User, q string, limit int) ([]SearchResult, error)
	module    string
}

// AddSearch adds a provider to the search page and the mobile apps' search.
func (h *Host) AddSearch(p SearchProvider) {
	p.module = h.info.ID
	h.s.searchProviders = append(h.s.searchProviders, p)
	sort.SliceStable(h.s.searchProviders, func(i, j int) bool { return h.s.searchProviders[i].Order < h.s.searchProviders[j].Order })
}

// providersFor are the providers u may use.
func (s *Server) providersFor(u *User) []SearchProvider {
	var out []SearchProvider
	for _, p := range s.searchProviders {
		if u.Limited && !s.memberModules[p.module] {
			continue
		}
		out = append(out, p)
	}
	return out
}

// --- the file text index ---

func (s *Server) kickTextIndex() {
	select {
	case s.textKick <- struct{}{}:
	default:
	}
}

func (s *Server) textIndexLoop(ctx context.Context) {
	if !s.waitScanned(ctx) {
		return
	}
	t := time.NewTicker(15 * time.Minute)
	defer t.Stop()
	for {
		s.indexText(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.textKick:
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
		case <-t.C:
		}
	}
}

// textCandidates is the SQL condition for files whose text may be indexed
// (the extension is checked again in Go).
const textCandidates = `f.is_dir=0 AND f.size > 0 AND f.size <= ` + "26214400" + ` AND (f.mimetype LIKE 'text/%' OR f.mimetype IN
	('application/pdf','application/json','application/xml','application/javascript','application/x-sh','application/x-yaml','application/toml','application/sql')
	OR f.mimetype LIKE 'application/vnd.openxmlformats-officedocument.%' OR f.mimetype LIKE 'application/vnd.oasis.opendocument.%'
	OR f.name LIKE '%.md' OR f.name LIKE '%.csv')`

// indexText indexes the text of new and changed files; it returns how many
// files it looked at.
func (s *Server) indexText(ctx context.Context) int {
	users := map[int64]*User{}
	done := 0
	for ctx.Err() == nil {
		rows, err := s.db.Query(`SELECT f.id, f.user_id, f.path, f.name, f.size, f.etag FROM files f
			LEFT JOIN file_text t ON t.file_id=f.id
			WHERE ` + textCandidates + ` AND (t.file_id IS NULL OR t.etag<>f.etag) LIMIT 50`)
		if err != nil {
			s.log.Printf("search index: %v", err)
			return done
		}
		type job struct {
			id, uid          int64
			path, name, etag string
			size             int64
		}
		var jobs []job
		for rows.Next() {
			var j job
			if rows.Scan(&j.id, &j.uid, &j.path, &j.name, &j.size, &j.etag) == nil {
				jobs = append(jobs, j)
			}
		}
		rows.Close()
		if len(jobs) == 0 {
			return done
		}
		for _, j := range jobs {
			if ctx.Err() != nil {
				return done
			}
			u, ok := users[j.uid]
			if !ok {
				u, _ = s.userByID(j.uid)
				users[j.uid] = u
			}
			text := ""
			if u != nil && canExtractText(j.name, j.size) && !photoHiddenPath(j.path) {
				text, _ = extractText(s.absPath(u, j.path), j.name)
			}
			if err := s.storeFileText(j.id, j.etag, text); err != nil {
				s.log.Printf("search index: %v", err)
				return done
			}
			done++
		}
	}
	return done
}

func (s *Server) storeFileText(id int64, etag, text string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM file_fts WHERE rowid=?`, id); err != nil {
		return err
	}
	if strings.TrimSpace(text) != "" {
		if _, err := tx.Exec(`INSERT INTO file_fts(rowid, body) VALUES(?,?)`, id, text); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO file_text(file_id, etag) VALUES(?,?) ON CONFLICT(file_id) DO UPDATE SET etag=excluded.etag`, id, etag); err != nil {
		return err
	}
	return tx.Commit()
}

// ftsMatch turns user input into an FTS5 query: all words, as prefixes,
// quoted so that no FTS syntax gets through.
func ftsMatch(q string) string {
	var parts []string
	for _, w := range strings.Fields(q) {
		w = strings.Map(func(r rune) rune {
			if r == '"' || unicode.IsControl(r) {
				return -1
			}
			return r
		}, w)
		if w == "" {
			continue
		}
		parts = append(parts, `"`+w+`"*`)
		if len(parts) == 10 {
			break
		}
	}
	return strings.Join(parts, " ")
}

// --- snippets ---

// textSnippet returns about width characters of text around the first
// place where one of the words of q occurs, with the matches marked.
func textSnippet(text, q string, width int) string {
	words := strings.Fields(strings.ToLower(q))
	if len(words) == 0 || text == "" {
		return ""
	}
	lower := strings.ToLower(text)
	at := -1
	for _, w := range words {
		if i := strings.Index(lower, w); i >= 0 && (at < 0 || i < at) {
			at = i
		}
	}
	if at < 0 || len(lower) != len(text) { // case folding changed lengths: no offsets
		if at < 0 {
			return ""
		}
		return markWords(clip(text, 0, width), words)
	}
	start := max(0, at-width/3)
	for start > 0 && !utf8.RuneStart(text[start]) {
		start--
	}
	out := clip(text, start, width)
	if start > 0 {
		out = "…" + out
	}
	return markWords(out, words)
}

func clip(text string, start, width int) string {
	end := min(len(text), start+width)
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end++
	}
	s := strings.Join(strings.Fields(text[start:end]), " ")
	if end < len(text) {
		s += "…"
	}
	return s
}

func markWords(s string, words []string) string {
	lower := strings.ToLower(s)
	if len(lower) != len(s) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		hit := 0
		for _, w := range words {
			if strings.HasPrefix(lower[i:], w) && len(w) > hit {
				hit = len(w)
			}
		}
		if hit > 0 {
			b.WriteString("\x02" + s[i:i+hit] + "\x03")
			i += hit
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// snippetHTML escapes a snippet and turns its markers into <mark>.
func snippetHTML(s string) template.HTML {
	e := template.HTMLEscapeString(s)
	e = strings.ReplaceAll(e, "\x02", "<mark>")
	e = strings.ReplaceAll(e, "\x03", "</mark>")
	return template.HTML(e)
}

// --- built-in providers ---

func likeArg(q string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
}

func (s *Server) searchFiles(ctx context.Context, u *User, q string, limit int) ([]SearchResult, error) {
	type hit struct {
		fi      *fileInfo
		snippet string
	}
	var hits []hit
	seen := map[int64]bool{}
	// Names first.
	files, err := collectFiles(s.db.QueryContext(ctx, `SELECT `+fileCols+` FROM files WHERE user_id=? AND path != '' AND name LIKE ? ESCAPE '\'
		ORDER BY mtime DESC LIMIT ?`, u.ID, likeArg(q), limit))
	if err != nil {
		return nil, err
	}
	type cm struct {
		id int64
		sn string
	}
	var content []cm
	snippets := map[int64]string{}
	if m := ftsMatch(q); m != "" {
		rows, err := s.db.QueryContext(ctx, `SELECT f.id, snippet(file_fts, 0, char(2), char(3), '…', 16) FROM file_fts
			JOIN files f ON f.id = file_fts.rowid WHERE file_fts MATCH ? AND f.user_id=? ORDER BY rank LIMIT ?`, m, u.ID, limit*2)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var c cm
			if rows.Scan(&c.id, &c.sn) == nil {
				c.sn = strings.Join(strings.Fields(c.sn), " ")
				content = append(content, c)
				snippets[c.id] = c.sn
			}
		}
		rows.Close()
	}
	for _, fi := range files {
		if !photoHiddenPath(fi.Path) {
			seen[fi.ID] = true
			hits = append(hits, hit{fi: fi, snippet: snippets[fi.ID]})
		}
	}
	// Then the files that match by their text.
	{
		var ids []cm
		for _, c := range content {
			if !seen[c.id] {
				ids = append(ids, c)
			}
		}
		for _, c := range ids {
			if len(hits) >= limit {
				break
			}
			fi, err := s.dbGetFileAnyOwner(c.id)
			if err != nil || fi == nil {
				continue
			}
			hits = append(hits, hit{fi: fi, snippet: strings.Join(strings.Fields(c.sn), " ")})
		}
	}
	out := make([]SearchResult, 0, len(hits))
	notes := strings.Trim(s.getNotesSettings(u).NotesPath, "/") + "/"
	for _, h := range hits {
		fi := h.fi
		dir := parentDir(fi.Path)
		r := SearchResult{Title: fi.Name, Snippet: h.snippet}
		switch {
		case fi.IsDir:
			r.Subline = "Folder"
			r.Link = s.filesLink(fi.Path)
		case strings.HasPrefix(fi.Path, notes):
			r.Subline = "Note · " + time.Unix(fi.Mtime, 0).Format("2 Jan 2006")
			r.Link = s.fileOpenLink(fi)
		default:
			where := "/" + dir
			r.Subline = "in " + where + " · " + humanSize(fi.Size) + " · " + time.Unix(fi.Mtime, 0).Format("2 Jan 2006")
			r.Link = s.fileOpenLink(fi)
		}
		if s.canPreview(fi) {
			r.Thumb = s.prefix + "/index.php/core/preview?x=64&y=64&fileId=" + strconv.FormatInt(fi.ID, 10)
		}
		out = append(out, r)
	}
	return out, nil
}

// fileOpenLink opens a file: in its editor when a module offers one,
// otherwise in the Files app's folder (where it is highlighted).
func (s *Server) fileOpenLink(fi *fileInfo) string {
	if a := s.fileActionFor(fi.Name, false); a != nil && a.Default {
		return a.URL("/" + fi.Path)
	}
	return "/apps/files/?" + url.Values{"dir": {"/" + parentDir(fi.Path)}, "open": {fi.Name}}.Encode()
}

// pimSearch finds calendar objects or contacts whose text contains all
// words of q (case-insensitive, also inside the vCard / iCalendar text).
func (s *Server) pimSearch(ctx context.Context, u *User, kind pimKind, comp string, q string, limit int) ([]struct {
	c    *collection
	uri  string
	node *vnode
}, error) {
	type res = struct {
		c    *collection
		uri  string
		node *vnode
	}
	cols, err := s.listCollections(u, kind)
	if err != nil {
		return nil, err
	}
	words := strings.Fields(q)
	if len(words) == 0 {
		return nil, nil
	}
	var out []res
	for _, c := range cols {
		qs := `SELECT uri, data FROM objects WHERE collection_id=?`
		args := []any{c.ID}
		if comp != "" {
			qs += ` AND componenttype=?`
			args = append(args, comp)
		}
		for _, w := range words {
			qs += ` AND data LIKE ? ESCAPE '\'`
			args = append(args, likeArg(w))
		}
		rows, err := s.db.QueryContext(ctx, qs+` LIMIT ?`, append(args, limit*3)...)
		if err != nil {
			return nil, err
		}
		type raw struct{ uri, data string }
		var raws []raw
		for rows.Next() {
			var r raw
			if rows.Scan(&r.uri, &r.data) == nil {
				raws = append(raws, r)
			}
		}
		rows.Close()
		for _, r := range raws {
			name := "VCALENDAR"
			if kind == kindCard {
				name = "VCARD"
			}
			n, err := parseVObject(r.data, name)
			if err != nil {
				continue
			}
			out = append(out, res{c: c, uri: r.uri, node: n})
		}
	}
	return out, nil
}

// textMatches tells whether all words of q occur in one of the texts.
func textMatches(q string, texts ...string) bool {
	all := strings.ToLower(strings.Join(texts, "\n"))
	for _, w := range strings.Fields(strings.ToLower(q)) {
		if !strings.Contains(all, w) {
			return false
		}
	}
	return true
}

func (s *Server) searchContacts(ctx context.Context, u *User, q string, limit int) ([]SearchResult, error) {
	hits, err := s.pimSearch(ctx, u, kindCard, "", q, limit)
	if err != nil {
		return nil, err
	}
	var out []SearchResult
	for _, h := range hits {
		card := h.node
		var emails, tels []string
		for _, l := range card.props("EMAIL") {
			emails = append(emails, l.Value)
		}
		for _, l := range card.props("TEL") {
			tels = append(tels, l.Value)
		}
		name := card.text("FN")
		org := card.text("ORG")
		org = strings.Trim(strings.ReplaceAll(org, ";", " "), " ")
		note := card.text("NOTE")
		if !textMatches(q, name, org, note, strings.Join(emails, " "), strings.Join(tels, " "), card.text("NICKNAME"), card.text("ADR")) {
			continue
		}
		if name == "" {
			name = org
		}
		if name == "" && len(emails) > 0 {
			name = emails[0]
		}
		sub := []string{}
		if org != "" && org != name {
			sub = append(sub, org)
		}
		if len(emails) > 0 {
			sub = append(sub, emails[0])
		} else if len(tels) > 0 {
			sub = append(sub, tels[0])
		}
		r := SearchResult{Title: name, Subline: strings.Join(sub, " · "),
			Link: strings.TrimPrefix(s.contactsListURL("", "", h.c.URI, h.uri), s.prefix+"/index.php")}
		if note != "" && textMatches(q, note) && !textMatches(q, name, org) {
			r.Snippet = textSnippet(note, q, 140)
		}
		out = append(out, r)
		if len(out) >= limit {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title) })
	return out, nil
}

func (s *Server) searchEvents(ctx context.Context, u *User, q string, limit int) ([]SearchResult, error) {
	hits, err := s.pimSearch(ctx, u, kindCal, "VEVENT", q, limit*2)
	if err != nil {
		return nil, err
	}
	loc, _ := s.webTZ(u)
	now := time.Now().In(loc)
	var out []SearchResult
	for _, h := range hits {
		master, _ := splitEvents(h.node)
		ev := master
		if ev == nil {
			if evs := h.node.children("VEVENT"); len(evs) > 0 {
				ev = evs[0]
			} else {
				continue
			}
		}
		summary, where, desc := ev.text("SUMMARY"), ev.text("LOCATION"), ev.text("DESCRIPTION")
		if !textMatches(q, summary, where, desc) {
			continue
		}
		// Show the next occurrence (or the last one).
		start, allDay, ok := lineTime(ev.prop("DTSTART"), loc)
		if !ok {
			continue
		}
		var occ int64
		if ins := expandEvents(h.node, now, now.AddDate(2, 0, 0), loc); len(ins) > 0 {
			sort.Slice(ins, func(i, j int) bool { return ins[i].start.Before(ins[j].start) })
			start, allDay, occ = ins[0].start, ins[0].allDay, ins[0].occ
		}
		when := start.In(loc).Format("Mon 2 Jan 2006")
		if !allDay {
			when += " " + start.In(loc).Format("15:04")
		}
		sub := when
		if where != "" {
			sub += " · " + where
		}
		if name := h.c.DisplayName; name != "" {
			sub += " · " + name
		}
		link := strings.TrimPrefix(calURL, "/index.php") + "event?col=" + url.QueryEscape(h.c.URI) + "&uri=" + url.QueryEscape(h.uri)
		if occ != 0 {
			link += "&occ=" + strconv.FormatInt(occ, 10)
		}
		r := SearchResult{Title: summary, Subline: sub, Link: link, Time: start.Unix()}
		if r.Title == "" {
			r.Title = "Untitled event"
		}
		if desc != "" && !textMatches(q, summary, where) {
			r.Snippet = textSnippet(desc, q, 140)
		}
		out = append(out, r)
	}
	// Upcoming first (soonest), then past ones (latest first).
	nowU := now.Unix()
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Time, out[j].Time
		if (a >= nowU) != (b >= nowU) {
			return a >= nowU
		}
		if a >= nowU {
			return a < b
		}
		return a > b
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Server) searchTasks(ctx context.Context, u *User, q string, limit int) ([]SearchResult, error) {
	hits, err := s.pimSearch(ctx, u, kindCal, "VTODO", q, limit)
	if err != nil {
		return nil, err
	}
	loc, _ := s.webTZ(u)
	var out []SearchResult
	for _, h := range hits {
		for _, td := range h.node.children("VTODO") {
			summary, desc := td.text("SUMMARY"), td.text("DESCRIPTION")
			if !textMatches(q, summary, desc, td.text("CATEGORIES")) {
				continue
			}
			sub := []string{}
			done := strings.EqualFold(td.text("STATUS"), "COMPLETED") || td.prop("COMPLETED") != nil
			if done {
				sub = append(sub, "Done")
			} else if due, allDay, ok := lineTime(td.prop("DUE"), loc); ok {
				d := "Due " + due.In(loc).Format("2 Jan 2006")
				if !allDay {
					d += " " + due.In(loc).Format("15:04")
				}
				sub = append(sub, d)
			}
			if name := h.c.DisplayName; name != "" {
				sub = append(sub, name)
			}
			r := SearchResult{Title: summary, Subline: strings.Join(sub, " · "), Link: "/apps/tasks/"}
			if r.Title == "" {
				r.Title = "Untitled task"
			}
			if desc != "" && !textMatches(q, summary) {
				r.Snippet = textSnippet(desc, q, 140)
			}
			out = append(out, r)
			break
		}
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// --- the search page ---

var searchTmpl = template.Must(template.New("s").Parse(`
<style>
.sr{max-width:820px;margin:0 auto}
.sr-form{display:flex;gap:8px;margin-bottom:14px}
.sr-form input{flex:1;font-size:17px;padding:11px 14px}
.sr h2{display:flex;justify-content:space-between;align-items:baseline}
.sr h2 small{font-weight:400;font-size:13px;color:var(--muted)}
.sr-hit{display:flex;gap:12px;padding:9px 4px;border-top:1px solid var(--line);color:inherit;text-decoration:none;border-radius:6px}
.sr-hit:first-of-type{border-top:0}
.sr-hit:hover{background:var(--hover)}
.sr-hit img,.sr-hit .ph{width:40px;height:40px;border-radius:6px;object-fit:cover;flex:none;background:var(--line)}
.sr-hit .ph{display:flex;align-items:center;justify-content:center;color:var(--muted)}
.sr-hit .ph svg{width:20px;height:20px;fill:none;stroke:currentColor;stroke-width:1.8;stroke-linecap:round;stroke-linejoin:round}
.sr-hit b{display:block;word-break:break-word}
.sr-hit .sub{font-size:13px;color:var(--muted)}
.sr-hit .snip{font-size:14px;margin-top:3px;color:var(--fg);opacity:.85;word-break:break-word}
.sr-hit mark{background:color-mix(in srgb,#ffd54f 70%,transparent);color:inherit;border-radius:2px;padding:0 1px}
</style>
<div class="sr">
<form class="sr-form" role="search" method="get" action="{{.Self}}"><input type="search" name="q" value="{{.Q}}" placeholder="Search files, mail, contacts, events…" aria-label="Search" autofocus><button class="btn">Search</button></form>
{{if .Q}}{{range .Sections}}<div class="card"><h2>{{.Title}} <small>{{len .Hits}}{{if .More}}+{{end}}</small></h2>
{{range .Hits}}<a class="sr-hit" href="{{.Href}}">{{if .Thumb}}<img src="{{.Thumb}}" alt="" loading="lazy">{{else}}<span class="ph"><svg viewBox="0 0 24 24" aria-hidden="true">{{call $.Icon .}}</svg></span>{{end}}<span><b>{{.Title}}</b>{{if .Subline}}<span class="sub">{{.Subline}}</span>{{end}}{{if .Snippet}}<div class="snip">{{.SnippetHTML}}</div>{{end}}</span></a>
{{end}}{{with .Err}}<p class="muted">{{.}}</p>{{end}}</div>
{{else}}<div class="card"><p>Nothing found for “{{.Q}}”.</p><p class="muted">Search looks in file names and the text of documents, notes, PDFs, mail, contacts, events and tasks. New files can take a minute to be found.</p></div>{{end}}
{{else}}<div class="card"><p class="muted">Search looks in file names and the text of documents, notes, PDFs, mail, contacts, events and tasks.</p></div>{{end}}
</div>`))

type searchHit struct {
	SearchResult
	Href     string
	provider string
}

func (h searchHit) SnippetHTML() template.HTML { return snippetHTML(h.Snippet) }

type searchSection struct {
	ID, Title string
	Hits      []searchHit
	More      bool
	Err       string
}

// runSearch asks every provider, in parallel, with a time limit.
func (s *Server) runSearch(u *User, q string, limit int, only string) []searchSection {
	providers := s.providersFor(u)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out := make([]searchSection, len(providers))
	done := make(chan struct{}, len(providers))
	for i, p := range providers {
		if only != "" && p.ID != only {
			done <- struct{}{}
			continue
		}
		go func(i int, p SearchProvider) {
			defer func() {
				if r := recover(); r != nil {
					out[i].Err = fmt.Sprint("search failed: ", r)
				}
				done <- struct{}{}
			}()
			sec := searchSection{ID: p.ID, Title: p.Title}
			res, err := p.Search(ctx, u, q, limit+1)
			if err != nil {
				sec.Err = "Could not search " + strings.ToLower(p.Title) + "."
				s.log.Printf("search %s: %v", p.ID, err)
			}
			if len(res) > limit {
				res, sec.More = res[:limit], true
			}
			for _, r := range res {
				sec.Hits = append(sec.Hits, searchHit{SearchResult: r, Href: s.notifyHref(r.Link), provider: p.ID})
			}
			out[i] = sec
		}(i, p)
	}
	for range providers {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	var res []searchSection
	for _, sec := range out {
		if len(sec.Hits) > 0 || sec.Err != "" {
			res = append(res, sec)
		}
	}
	return res
}

var searchIcons = map[string]string{
	"files": iconFiles, "contacts": iconContacts, "calendar": iconCalendar, "tasks": iconTasks,
	"mail": `<rect x="3" y="5" width="18" height="14" rx="2.5"/><path d="m4 7 8 6 8-6"/>`,
}

func (s *Server) handleSearchPage(w http.ResponseWriter, r *http.Request) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if utf8.RuneCountInString(q) > 200 {
		q = string([]rune(q)[:200])
	}
	data := struct {
		Self, Q  string
		Sections []searchSection
		Icon     func(searchHit) template.HTML
	}{Self: s.prefix + "/index.php/apps/search/", Q: q,
		Icon: func(h searchHit) template.HTML {
			if i, ok := searchIcons[h.provider]; ok {
				return template.HTML(i)
			}
			return template.HTML(iconApp)
		}}
	if q != "" {
		data.Sections = s.runSearch(ws.user, q, 10, "")
	}
	var b strings.Builder
	if err := searchTmpl.Execute(&b, data); err != nil {
		s.serverError(w, err)
		return
	}
	page := s.newWebPage(ws, "Search", "search")
	if q != "" {
		page.Title = q + " – Search"
	}
	page.Body = template.HTML(b.String())
	s.renderWeb(w, http.StatusOK, "page", page)
}

// --- Nextcloud unified search (mobile apps) ---

func (s *Server) ocsSearchProviders(u *User) []any {
	out := []any{}
	for _, p := range s.providersFor(u) {
		out = append(out, map[string]any{"id": p.ID, "appId": p.ID, "name": p.Title, "icon": "", "order": p.Order,
			"triggers": []string{p.ID}, "filters": map[string]any{"term": "string"}})
	}
	return out
}

func (s *Server) ocsProviderSearch(w http.ResponseWriter, r *http.Request, ver int, u *User, id string) {
	q := r.URL.Query()
	term := strings.TrimSpace(q.Get("term"))
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil || limit <= 0 || limit > 50 {
		limit = 25
	}
	title := id
	entries := []any{}
	if term != "" {
		base := s.baseURL(r)
		for _, sec := range s.runSearch(u, term, limit, id) {
			title = sec.Title
			for _, h := range sec.Hits {
				link := h.Link
				if !strings.HasPrefix(link, "http") {
					link = base + "/index.php" + link
				}
				thumb := h.Thumb
				if thumb != "" && !strings.HasPrefix(thumb, "http") {
					thumb = base + strings.TrimPrefix(thumb, s.prefix)
				}
				sub := h.Subline
				if h.Snippet != "" {
					sub = strings.NewReplacer("\x02", "", "\x03", "").Replace(h.Snippet)
				}
				entries = append(entries, map[string]any{"thumbnailUrl": thumb, "title": h.Title, "subline": sub,
					"resourceUrl": link, "icon": "icon-" + id, "rounded": false, "attributes": map[string]any{}})
			}
		}
	}
	s.ocsOK(w, r, ver, map[string]any{"name": title, "isPaginated": false, "entries": entries, "cursor": nil})
}

// searchModule wires search into the server (built-in module "search").
func (s *Server) searchModule(h *Host) {
	// The dashboard has the search field; without it, an app bar icon.
	if !s.dashOn {
		h.AddNav(NavItem{Title: "Search", Icon: iconSearch, Path: "/apps/search/", Order: 990, ID: "search"})
	}
	h.Handle("/apps/search", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, s.prefix+"/index.php/apps/search/?"+r.URL.RawQuery, http.StatusMovedPermanently)
	})
	h.Handle("/apps/search/", s.handleSearchPage)
	h.Background("index", s.textIndexLoop)
	h.Events().Subscribe(EventFileWritten, func(ev Event) {
		if !ev.IsDir {
			s.kickTextIndex()
		}
	})
}

// The providers of the built-in apps are added by their modules.
func (s *Server) addFilesSearch(h *Host) {
	h.AddSearch(SearchProvider{ID: "files", Title: "Files", Order: 10, Search: s.searchFiles})
}

func (s *Server) addPIMSearch(h *Host, which string) {
	switch which {
	case "contacts":
		h.AddSearch(SearchProvider{ID: "contacts", Title: "Contacts", Order: 30, Search: s.searchContacts})
	case "calendar":
		h.AddSearch(SearchProvider{ID: "calendar", Title: "Events", Order: 40, Search: s.searchEvents})
	case "tasks":
		h.AddSearch(SearchProvider{ID: "tasks", Title: "Tasks", Order: 50, Search: s.searchTasks})
	}
}

// SearchSnippet returns text around the first match of q's words, with
// the matches marked for SearchResult.Snippet (the start of text when
// nothing matches).
func SearchSnippet(text, q string, width int) string {
	if s := textSnippet(text, q, width); s != "" {
		return s
	}
	if text == "" {
		return ""
	}
	return clip(text, 0, width)
}
