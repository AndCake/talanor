package server

import (
	"context"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Dashboard (built-in module "dashboard"): the start page after login and
// behind the logo. A greeting with what is new, the search field (the
// search module has no app bar icon while the dashboard is on), buttons
// that create things, and cards: Today (events and tasks due), the
// modules' cards (Mail, Chat: Host.AddDashboard), recent files,
// notifications, storage and, for administrators, the system's health.
//
// The page is rendered on the server. Every card loads in parallel with a
// time limit, so a slow one never holds up the page; the browser reloads
// the cards (?part=live) when the tab comes back and every two minutes
// (webassets/dashboard.mjs).

// DashboardCard is a card a module adds to the dashboard.
type DashboardCard struct {
	ID, Title string
	Order     int
	Link      string // the app, below /index.php
	LinkText  string // "Open"
	// Load returns what the card shows for u (nil: no card).
	Load   func(ctx context.Context, u *User) (*DashboardContent, error)
	module string
}

// DashboardContent is what a module's card shows.
type DashboardContent struct {
	Badge string         // next to the title ("5 unread")
	Live  *DashboardLive // highlighted on top (a huddle going on)
	Items []DashboardItem
	Empty string // shown without items
	// Facts appear in the greeting line ("5 unread mails").
	Facts []DashboardFact
}

// DashboardLive is something happening now, with a button.
type DashboardLive struct {
	Title, Text, Button, Link string
}

// DashboardFact is one entry of the greeting line.
type DashboardFact struct {
	N    int
	Text string // after the number: "unread mails"
	Link string // below /index.php
	Live bool   // shown in green with a pulse, N not shown
}

// DashboardItem is one line of a card.
type DashboardItem struct {
	Title, Text, Time string
	Link              string // below /index.php, or absolute
	// The picture on the left: initials on a coloured disc, an icon (inner
	// markup of a 24×24 stroke SVG) or a short mark ("#", "@").
	Initials, Color, Icon, Mark string
	Unread                      bool
}

// AddDashboard adds a card to the dashboard.
func (h *Host) AddDashboard(c DashboardCard) {
	c.module = h.info.ID
	if c.ID == "" {
		c.ID = h.info.ID
	}
	if c.LinkText == "" {
		c.LinkText = "Open"
	}
	h.s.dashCards = append(h.s.dashCards, c)
	sort.SliceStable(h.s.dashCards, func(i, j int) bool { return h.s.dashCards[i].Order < h.s.dashCards[j].Order })
}

const dashURL = "/apps/dashboard/"

// Initials are up to two letters of a name, for a picture of a person.
func Initials(name string) string { return initials(name) }

// AvatarColor is a colour picked from a person's address or name, the same
// one every time.
func AvatarColor(key string) string {
	var h int32
	for _, c := range strings.ToLower(key) {
		h = h*31 + c
	}
	if h < 0 {
		h = -h
	}
	return "hsl(" + strconv.Itoa(int(h%360)) + " 55% 62%)"
}

// ShortTime is how cards show a time: 15:04 today, the weekday in the last
// week, else the date.
func ShortTime(t, now time.Time) string {
	t = t.In(now.Location())
	switch {
	case sameDay(t, now):
		return t.Format("15:04")
	case now.Sub(t) < 6*24*time.Hour && t.Before(now):
		return t.Format("Mon")
	case t.Year() == now.Year():
		return t.Format("2 Jan")
	}
	return t.Format("2 Jan 2006")
}

// homeURL is where u lands after logging in and behind the logo.
func (s *Server) homeURL(u *User) string {
	switch {
	case u != nil && u.Limited:
		return s.memberHome()
	case s.dashOn:
		return s.prefix + "/index.php" + dashURL
	}
	return s.prefix + "/index.php/apps/files/"
}

func (s *Server) dashboardModule(h *Host) {
	s.dashOn = true
	h.Handle("/apps/dashboard", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, s.prefix+"/index.php"+dashURL, http.StatusMovedPermanently)
	})
	h.Handle(dashURL, s.handleDashboard)
	h.Handle(dashURL+"search", s.handleDashSearch)
	h.Handle(dashURL+"task", s.handleDashTask)
	h.HandlePrefix(dashURL+"js/", s.handleWebAsset)
}

// --- the page ---

type dashPage struct {
	Prefix, CSRF string
	Greeting     string
	Date, Clock  string
	TZ           string
	TZSet        bool
	CalendarOn   bool
	Search       bool
	Create       []dashCreate
	UploadURL    string
	Live         dashLive
}

// dashLive is the part the browser reloads.
type dashLive struct {
	Prefix, CSRF string
	Facts        []dashFact
	Today        *dashToday
	Mods         []dashModCard
	Files        *dashFiles
	Notes        *dashNotes
	Storage      *dashStorage
	System       *dashSystem
	Quiet        bool // no entrance animation (a reload)
}

type dashFact struct {
	N          int
	Text, Href string
	Live, Warn bool
}

type dashCreate struct {
	Label, Icon, Color string
	Href               string // a link, or
	Type               int    // a "New file" type (POST)
	Post               bool
}

type dashModCard struct {
	ID, Title, Href, LinkText string
	Badge                     string
	Live                      *DashboardLive
	LiveHref                  string
	Items                     []dashItem
	Empty, Err                string
}

type dashItem struct {
	DashboardItem
	Href string
	Icon template.HTML
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/") {
		http.Redirect(w, r, s.prefix+"/index.php"+dashURL, http.StatusMovedPermanently)
		return
	}
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	u := ws.user
	loc, tzSet := s.webTZ(u)
	now := time.Now().In(loc)
	live := s.dashLoad(u, ws.csrf, now, loc)
	if r.URL.Query().Get("part") == "live" {
		live.Quiet = true
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		io.WriteString(w, `<div data-part="facts">`)
		err := dashTmpl.ExecuteTemplate(w, "facts", live)
		if err == nil {
			io.WriteString(w, `</div><div data-part="live">`)
			err = dashTmpl.ExecuteTemplate(w, "live", live)
			io.WriteString(w, `</div>`)
		}
		if err != nil {
			s.log.Printf("dashboard: %v", err)
		}
		return
	}
	p := dashPage{Prefix: s.prefix, CSRF: ws.csrf, Greeting: greeting(now, u), Date: now.Format("Mon 2 Jan 2006"), Clock: now.Format("15:04"),
		TZ: loc.String(), TZSet: tzSet, CalendarOn: s.ModuleEnabled("calendar"), Search: s.ModuleEnabled("search") && len(s.providersFor(u)) > 0,
		Live: live}
	p.Create, p.UploadURL = s.dashCreateItems(ws, now)
	var b strings.Builder
	if err := dashTmpl.ExecuteTemplate(&b, "page", p); err != nil {
		s.serverError(w, err)
		return
	}
	page := s.newWebPage(ws, "Home", "dashboard")
	page.Full = true
	page.Head = template.HTML(`<link rel="stylesheet" href="` + s.prefix + `/index.php/apps/dashboard/js/dashboard.css">` +
		`<script type="module" src="` + s.prefix + `/index.php/apps/dashboard/js/dashboard.mjs"></script>`)
	page.Body = template.HTML(b.String())
	s.renderWeb(w, http.StatusOK, "page", page)
}

func greeting(now time.Time, u *User) string {
	part := "evening"
	switch h := now.Hour(); {
	case h >= 5 && h < 12:
		part = "morning"
	case h >= 12 && h < 18:
		part = "afternoon"
	}
	name := u.Username
	if f := strings.Fields(u.DisplayName); len(f) > 0 {
		name = f[0]
	}
	return "Good " + part + ", " + name + "."
}

// dashLoad gathers every card, in parallel, with a time limit.
func (s *Server) dashLoad(u *User, csrf string, now time.Time, loc *time.Location) dashLive {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	live := dashLive{Prefix: s.prefix, CSRF: csrf}
	var mu sync.Mutex
	var wg sync.WaitGroup
	run := func(name string, fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					s.log.Printf("dashboard %s: %v", name, r)
				}
			}()
			fn()
		}()
	}
	if s.ModuleEnabled("calendar") || s.ModuleEnabled("tasks") {
		run("today", func() {
			t := s.dashToday(ctx, u, now, loc)
			mu.Lock()
			live.Today = t
			mu.Unlock()
		})
	}
	run("files", func() {
		f := s.dashFiles(u, now)
		mu.Lock()
		live.Files = f
		mu.Unlock()
	})
	if s.notifyOn {
		run("notifications", func() {
			n := s.dashNotes(u, now)
			mu.Lock()
			live.Notes = n
			mu.Unlock()
		})
	}
	run("storage", func() {
		st := s.dashStorage(u)
		mu.Lock()
		live.Storage = st
		mu.Unlock()
	})
	if s.IsAdmin(u) {
		run("system", func() {
			sy := s.dashSystem(now)
			mu.Lock()
			live.System = sy
			mu.Unlock()
		})
	}
	var cards []DashboardCard
	for _, c := range s.dashCards {
		if !u.Limited || s.memberModules[c.module] {
			cards = append(cards, c)
		}
	}
	mods := make([]*dashModCard, len(cards))
	facts := make([][]DashboardFact, len(cards))
	for i, c := range cards {
		run(c.ID, func() {
			mc := &dashModCard{ID: c.ID, Title: c.Title, Href: s.notifyHref(c.Link), LinkText: c.LinkText}
			content, err := c.Load(ctx, u)
			switch {
			case err != nil:
				s.log.Printf("dashboard %s: %v", c.ID, err)
				mc.Err = "Could not load " + strings.ToLower(c.Title) + "."
			case content == nil:
				return
			default:
				mc.Badge, mc.Live, mc.Empty = content.Badge, content.Live, content.Empty
				if mc.Live != nil {
					mc.LiveHref = s.notifyHref(mc.Live.Link)
				}
				for _, it := range content.Items {
					mc.Items = append(mc.Items, dashItem{DashboardItem: it, Href: s.notifyHref(it.Link), Icon: template.HTML(it.Icon)})
				}
			}
			mu.Lock()
			mods[i], facts[i] = mc, nil
			if content != nil {
				facts[i] = content.Facts
			}
			mu.Unlock()
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		s.log.Printf("dashboard: cards took too long")
	}
	mu.Lock()
	defer mu.Unlock()
	// Cards still loading are left out; the next reload shows them.
	out := live
	for i, mc := range mods {
		if mc == nil {
			continue
		}
		out.Mods = append(out.Mods, *mc)
		for _, f := range facts[i] {
			out.Facts = append(out.Facts, dashFact{N: f.N, Text: f.Text, Href: s.notifyHref(f.Link), Live: f.Live})
		}
	}
	if t := out.Today; t != nil {
		var head []dashFact
		if n := t.Remaining; n > 0 {
			head = append(head, dashFact{N: n, Text: pluralWord(n, "event", "events") + " today", Href: s.prefix + calURL})
		}
		if n := t.DueCount; n > 0 {
			head = append(head, dashFact{N: n, Text: pluralWord(n, "task", "tasks") + " due", Href: s.prefix + tasksURL, Warn: t.Overdue > 0})
		}
		out.Facts = append(head, out.Facts...)
	}
	if n := out.Notes; n != nil && n.Unread > 0 {
		out.Facts = append(out.Facts, dashFact{N: n.Unread, Text: pluralWord(n.Unread, "notification", "notifications"), Href: s.prefix + "/index.php/apps/notifications/"})
	}
	return out
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// --- Today: events and tasks due ---

type dashToday struct {
	Events    []dashEvent
	NowAt     int // index of the first event after the "now" line
	Clock     string
	Next      *dashEvent // nothing left today: the next event
	Tasks     []dashTask
	More      int // tasks due not shown
	Remaining int // events still to come today
	DueCount  int
	Overdue   int
	Calendar  bool
	TasksOn   bool
	CalHref   string
	TasksHref string
}

type dashEvent struct {
	Time, End, Title, Sub, Href, Color, Join, In string
	AllDay, Past, Now, Next                      bool
}

type dashTask struct {
	Title, Due, Href, List, Col, URI string
	Overdue, ReadOnly                bool
	due                              time.Time
}

func (s *Server) dashToday(ctx context.Context, u *User, now time.Time, loc *time.Location) *dashToday {
	t := &dashToday{Clock: now.Format("15:04"), Calendar: s.ModuleEnabled("calendar"), TasksOn: s.ModuleEnabled("tasks"), NowAt: -1,
		CalHref: s.prefix + calURL, TasksHref: s.prefix + tasksURL}
	cols, err := s.listCollections(u, kindCal)
	if err != nil {
		s.log.Printf("dashboard: %v", err)
		return t
	}
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	end := start.AddDate(0, 0, 1)
	if t.Calendar {
		hidden := s.hiddenCals(u)
		var shown []*collection
		for _, c := range cols {
			if hasEvents(c) && !slices.Contains(hidden, c.URI) {
				shown = append(shown, c)
			}
		}
		mine := s.myAddresses(u)
		keep := func(in calInstance) bool {
			if guest, answer := inviteStatus(in.ev, mine); guest && answer == "DECLINED" {
				return false
			}
			return eventStatus(in.ev) != "CANCELLED"
		}
		ins := s.calInstances(shown, start, end, loc)
		sort.SliceStable(ins, func(i, j int) bool {
			if ins[i].allDay != ins[j].allDay {
				return ins[i].allDay
			}
			return ins[i].start.Before(ins[j].start)
		})
		nextSet := false
		for _, in := range ins {
			if !keep(in) {
				continue
			}
			ev := dashEvent{Title: in.summary, Href: in.href(s.prefix), Color: webColor(in.col.Color), AllDay: in.allDay}
			if ev.Title == "" {
				ev.Title = "(no title)"
			}
			var sub []string
			if in.allDay {
				ev.Time = "All day"
			} else {
				st, en := in.start.In(loc), in.end.In(loc)
				ev.Time, ev.End = st.Format("15:04"), en.Format("15:04")
				if !sameDay(st, now) {
					ev.Time = "…"
				}
				sub = append(sub, durationText(in.end.Sub(in.start)))
				switch {
				case !in.end.After(now):
					ev.Past = true
				case !in.start.After(now):
					ev.Now = true
					sub = append(sub, "until "+en.Format("15:04"))
				}
			}
			if in.location != "" {
				if isWebLink(in.location) {
					ev.Join = in.location
				} else {
					sub = append(sub, in.location)
				}
			}
			if !ev.Past {
				t.Remaining++
				if !nextSet && !ev.AllDay && !ev.Now {
					ev.Next, nextSet = true, true
					ev.In = untilText(in.start.Sub(now))
				}
			}
			ev.Sub = strings.Join(sub, " · ")
			if t.NowAt < 0 && !ev.Past && !ev.AllDay {
				t.NowAt = len(t.Events)
			}
			t.Events = append(t.Events, ev)
		}
		if t.NowAt < 0 {
			t.NowAt = len(t.Events)
		}
		if t.Remaining == 0 {
			// Nothing more today: the next event of the coming two weeks.
			later := s.calInstances(shown, end, end.AddDate(0, 0, 14), loc)
			sort.SliceStable(later, func(i, j int) bool { return later[i].start.Before(later[j].start) })
			for _, in := range later {
				if !keep(in) {
					continue
				}
				ev := dashEvent{Title: in.summary, Href: in.href(s.prefix), Color: webColor(in.col.Color), AllDay: in.allDay}
				if ev.Title == "" {
					ev.Title = "(no title)"
				}
				st := in.start.In(loc)
				ev.Time = st.Format("Mon 2 Jan")
				if sameDay(st, end) {
					ev.Time = "Tomorrow"
				}
				if !in.allDay {
					ev.Time += " " + st.Format("15:04")
				}
				t.Next = &ev
				break
			}
		}
	}
	if t.TasksOn {
		for _, c := range cols {
			if ctx.Err() != nil {
				break
			}
			if hasTasks(c) {
				t.Tasks = append(t.Tasks, s.dueTasks(ctx, c, now, end, loc)...)
			}
		}
		sort.SliceStable(t.Tasks, func(i, j int) bool { return t.Tasks[i].due.Before(t.Tasks[j].due) })
		t.DueCount = len(t.Tasks)
		for _, x := range t.Tasks {
			if x.Overdue {
				t.Overdue++
			}
		}
		if len(t.Tasks) > 6 {
			t.More = len(t.Tasks) - 6
			t.Tasks = t.Tasks[:6]
		}
	}
	return t
}

// dueTasks are the open tasks of c due before end.
func (s *Server) dueTasks(ctx context.Context, c *collection, now, end time.Time, loc *time.Location) []dashTask {
	rows, err := s.db.QueryContext(ctx, `SELECT uri, data FROM objects WHERE collection_id=? AND componenttype='VTODO' AND data LIKE '%DUE%'`, c.ID)
	if err != nil {
		return nil
	}
	type obj struct{ uri, data string }
	var objs []obj
	for rows.Next() {
		var o obj
		if rows.Scan(&o.uri, &o.data) == nil {
			objs = append(objs, o)
		}
	}
	rows.Close()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	list := c.DisplayName
	if list == "" {
		list = c.URI
	}
	var out []dashTask
	for _, o := range objs {
		_, td := mainTodo(o.data)
		if td == nil || isColumn(td) {
			continue
		}
		st := strings.ToUpper(td.text("STATUS"))
		if st == "COMPLETED" || st == "CANCELLED" || td.prop("COMPLETED") != nil {
			continue
		}
		due, allDay, ok := lineTime(td.prop("DUE"), loc)
		if !ok || !due.Before(end) {
			continue
		}
		x := dashTask{Title: td.text("SUMMARY"), List: list, Col: c.URI, URI: o.uri, ReadOnly: c.ReadOnly, due: due}
		if x.Title == "" {
			x.Title = "Untitled task"
		}
		x.Href = s.prefix + tasksURL
		if uid := td.text("UID"); uid != "" {
			x.Href += "?card=" + url.QueryEscape(uid)
		}
		dl := due.In(loc)
		switch {
		case dl.Before(today):
			x.Overdue = true
			if sameDay(dl, today.AddDate(0, 0, -1)) {
				x.Due = "Overdue · yesterday"
			} else {
				x.Due = "Overdue · " + dl.Format("2 Jan")
			}
		case allDay:
			x.Due = "Today"
		case dl.Before(now):
			x.Overdue, x.Due = true, "Overdue · "+dl.Format("15:04")
		default:
			x.Due = "Today " + dl.Format("15:04")
		}
		out = append(out, x)
	}
	return out
}

func isWebLink(s string) bool {
	s = strings.TrimSpace(s)
	return (strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")) && !strings.ContainsAny(s, " \t\n")
}

func durationText(d time.Duration) string {
	m := int(d.Round(time.Minute).Minutes())
	switch {
	case m <= 0:
		return "0 min"
	case m < 60:
		return strconv.Itoa(m) + " min"
	case m%60 == 0:
		return strconv.Itoa(m/60) + " h"
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

func untilText(d time.Duration) string {
	m := int(d.Round(time.Minute).Minutes())
	switch {
	case m <= 1:
		return "starting now"
	case m < 60:
		return "in " + strconv.Itoa(m) + " min"
	}
	h := (m + 30) / 60
	return "in " + strconv.Itoa(h) + " h"
}

// handleDashTask ticks a task off (or back on): POST col, uri, done.
func (s *Server) handleDashTask(w http.ResponseWriter, r *http.Request) {
	ws := s.webSessionFromRequest(r)
	if ws == nil || ws.blocked {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Please log in again."})
		return
	}
	if r.Method != http.MethodPost || !ws.csrfOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Invalid request."})
		return
	}
	if !s.ModuleEnabled("tasks") {
		http.NotFound(w, r)
		return
	}
	c, err := s.getCollection(ws.user, kindCal, r.FormValue("col"))
	if err != nil || c == nil || !hasTasks(c) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "The task list is gone."})
		return
	}
	if c.ReadOnly {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "This list is read only."})
		return
	}
	status := "NEEDS-ACTION"
	if r.FormValue("done") == "1" {
		status = "COMPLETED"
	}
	loc, _ := s.webTZ(ws.user)
	_, gone, err := s.applyTaskOp(c, &taskOp{Type: "update", URI: r.FormValue("uri"), Fields: taskFields{Status: &status}}, loc)
	switch {
	case err != nil:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case gone:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "The task was deleted."})
	default:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

// --- recent files ---

type dashFiles struct {
	Files []dashFile
	All   string
}

type dashFile struct {
	Name, Href, Sub, Thumb, Kind string
}

func (s *Server) dashFiles(u *User, now time.Time) *dashFiles {
	out := &dashFiles{All: s.prefix + "/index.php/apps/files/"}
	files, err := collectFiles(s.db.Query(`SELECT `+fileCols+` FROM files WHERE user_id=? AND is_dir=0 AND path != ''
		AND name NOT LIKE '.%' AND path NOT LIKE '%/.%' AND name NOT LIKE '%.gnv' ORDER BY mtime DESC LIMIT 12`, u.ID))
	if err != nil {
		s.log.Printf("dashboard: %v", err)
		return out
	}
	for _, fi := range files {
		if photoHiddenPath(fi.Path) {
			continue
		}
		f := dashFile{Name: fi.Name, Href: s.notifyHref(s.fileOpenLink(fi)), Kind: dashFileKind(fi.Name)}
		app := "in /" + parentDir(fi.Path)
		if a := s.fileActionFor(fi.Name, false); a != nil && a.Default {
			app = strings.TrimPrefix(a.Label, "Edit in ")
		}
		f.Sub = app + " · " + notifyAgo(time.Unix(fi.Mtime, 0).In(now.Location()), now)
		if s.canPreview(fi) {
			f.Thumb = s.prefix + "/index.php/core/preview?fileId=" + strconv.FormatInt(fi.ID, 10) + "&x=320&y=200&a=0"
			f.Kind = "image"
		}
		out.Files = append(out.Files, f)
		if len(out.Files) == 4 {
			break
		}
	}
	return out
}

// dashFileKind picks the little picture of a file without a preview.
func dashFileKind(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.HasSuffix(n, ".xlsx") || strings.HasSuffix(n, ".csv") || strings.HasSuffix(n, ".ods"):
		return "sheet"
	case strings.HasSuffix(n, ".pptx") || strings.HasSuffix(n, ".odp"):
		return "slides"
	case strings.HasSuffix(n, ".excalidraw"):
		return "board"
	case strings.HasSuffix(n, ".docx") || strings.HasSuffix(n, ".md") || strings.HasSuffix(n, ".txt") || strings.HasSuffix(n, ".odt") || strings.HasSuffix(n, ".pdf"):
		return "doc"
	}
	return "file"
}

// --- notifications ---

type dashNotes struct {
	Items  []dashNote
	Unread int
	All    string
}

type dashNote struct {
	Subject, Href, When string
	Icon                template.HTML
	Unread              bool
}

func (s *Server) dashNotes(u *User, now time.Time) *dashNotes {
	out := &dashNotes{Unread: s.unreadNotifications(u.ID), All: s.prefix + "/index.php/apps/notifications/"}
	list, err := s.listNotifications(u.ID, 0)
	if err != nil {
		s.log.Printf("dashboard: %v", err)
		return out
	}
	for _, n := range list {
		icon := iconBell
		switch n.App {
		case "calendar":
			icon = iconCalendar
		case "photos":
			icon = iconPhotos
		case "files":
			icon = iconFiles
		case "tasks":
			icon = iconTasks
		case "contacts":
			icon = iconContacts
		}
		out.Items = append(out.Items, dashNote{Subject: n.Subject, Href: s.notifyHref(n.Link), When: notifyAgo(time.Unix(n.Created, 0).In(now.Location()), now),
			Icon: template.HTML(icon), Unread: !n.Read})
		if len(out.Items) == 4 {
			break
		}
	}
	return out
}

// --- storage ---

type dashStorage struct {
	Used, Total, Files, Other, History string
	Percent                            int
	FilesDash, OtherDash               string // stroke-dasharray of the ring
	OtherOffset                        string
	Unlimited                          bool
}

func (s *Server) dashStorage(u *User) *dashStorage {
	var files int64
	s.db.QueryRow(`SELECT COALESCE(SUM(size),0) FROM files WHERE user_id=? AND is_dir=0`, u.ID).Scan(&files)
	used := s.usedBytes(u.ID)
	other := max(used-files, 0)
	trash, versions := s.historyBytes(u.ID)
	st := &dashStorage{Used: humanSize(used), Files: humanSize(files), Other: humanSize(other), History: humanSize(trash + versions)}
	total := u.Quota
	if total < 0 {
		st.Unlimited = true
		free, _ := diskSpace(s.cfg.DataDir)
		total = used + free
	}
	st.Total = humanSize(total)
	if total > 0 {
		const ring = 364.4 // 2π · 58
		f := float64(files) / float64(total)
		o := float64(other) / float64(total)
		f, o = min(f, 1), min(o, 1-min(f, 1))
		st.Percent = int(min((f+o)*100+0.5, 100))
		st.FilesDash = fmt.Sprintf("%.1f %.1f", f*ring, ring)
		st.OtherDash = fmt.Sprintf("%.1f %.1f", o*ring, ring)
		st.OtherOffset = fmt.Sprintf("%.1f", -f*ring)
	}
	return st
}

// --- system (administrators) ---

type dashSystem struct {
	Backup, BackupHref     string
	BackupOK               bool
	Certs                  string
	CertsOK, CertsOn       bool
	Todo                   int
	DiskFree, DiskUsed     string
	DiskPercent            int
	Admin, StatsURL        string
	BaseURLSet, MailOK     bool
	SettingsHref, MailHref string
}

func (s *Server) dashSystem(now time.Time) *dashSystem {
	sy := &dashSystem{Admin: s.prefix + "/index.php/settings/admin", StatsURL: s.prefix + "/index.php/settings/admin/stats",
		BackupHref: s.prefix + "/index.php/settings/admin/backup", SettingsHref: s.prefix + "/index.php/settings/admin/general",
		MailHref: s.prefix + "/index.php/settings/admin/email"}
	if p := s.backupProblem(now); p != "" {
		sy.Backup = p
		sy.Todo++
	} else {
		sy.BackupOK = true
		if st := s.backupStatus(); st.Success != 0 {
			sy.Backup = "Last one " + notifyAgo(time.Unix(st.Success, 0).In(now.Location()), now)
		} else {
			sy.Backup = "The first one comes soon"
		}
	}
	if s.certs != nil {
		sy.CertsOn = true
		if p := s.certs.problem(); p != "" {
			sy.Certs = p
			sy.Todo++
		} else {
			sy.Certs, sy.CertsOK = "All valid", true
		}
	}
	sy.BaseURLSet, sy.MailOK = s.configuredBaseURL() != "", s.smtp().enabled()
	if !sy.BaseURLSet {
		sy.Todo++
	}
	if !sy.MailOK {
		sy.Todo++
	}
	free, total := diskSpace(s.cfg.DataDir)
	sy.DiskFree = humanSize(free)
	if total > 0 {
		sy.DiskUsed = humanSize(total-free) + " of " + humanSize(total)
		sy.DiskPercent = int(float64(total-free)/float64(total)*100 + 0.5)
	}
	return sy
}

// --- quick create ---

func (s *Server) dashCreateItems(ws *webSession, now time.Time) ([]dashCreate, string) {
	var out []dashCreate
	for i, nt := range s.newFileTypes {
		c := dashCreate{Label: capitalize(nt.Label), Type: i, Post: true, Icon: iconNewFile, Color: "var(--t-muted)"}
		switch strings.ToLower(nt.Ext) {
		case ".docx", ".md":
			c.Icon, c.Color = iconNewDoc, "var(--t-blue)"
		case ".xlsx", ".csv":
			c.Icon, c.Color, c.Label = iconNewSheet, "var(--t-ok)", "Sheet"
		case ".pptx":
			c.Icon, c.Color, c.Label = iconNewSlides, "var(--t-accent)", "Slides"
		case ".excalidraw":
			c.Icon, c.Color = iconNewBoard, "var(--t-violet)"
		}
		out = append(out, c)
	}
	if s.ModuleEnabled("calendar") {
		out = append(out, dashCreate{Label: "Event", Icon: iconNewEvent, Color: "var(--t-teal)",
			Href: s.prefix + calURL + "event?date=" + now.Format("2006-01-02")})
	}
	if s.ModuleEnabled("tasks") {
		out = append(out, dashCreate{Label: "Task", Icon: iconTasks, Color: "var(--t-ok)", Href: s.prefix + tasksURL})
	}
	if s.moduleActive("mail") {
		out = append(out, dashCreate{Label: "Mail", Icon: iconNewMail, Color: "var(--t-blue)", Href: s.prefix + "/index.php/apps/mail/#compose"})
	}
	return out, s.prefix + "/index.php/apps/files/upload?dir=%2F&csrf=" + url.QueryEscape(ws.csrf)
}

// moduleActive tells whether a module is on and did not switch itself off.
func (s *Server) moduleActive(id string) bool {
	for _, m := range s.modules {
		if m.ID == id {
			return m.Enabled && m.Inactive == ""
		}
	}
	return false
}

func capitalize(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return strings.ToUpper(string(r)) + s[n:]
}

const (
	iconNewFile   = `<path d="M6 3h8l5 5v13H6z"/><path d="M14 3v5h5"/>`
	iconNewDoc    = `<path d="M6 3h8l5 5v13H6z"/><path d="M14 3v5h5M9 13h7M9 17h5"/>`
	iconNewSheet  = `<rect x="3.5" y="4" width="17" height="16" rx="2"/><path d="M3.5 9.5h17M3.5 15h17M9.5 4v16"/>`
	iconNewSlides = `<rect x="3" y="4" width="18" height="12" rx="2"/><path d="M12 16v4M8.5 20h7"/>`
	iconNewBoard  = `<rect x="3" y="3" width="18" height="18" rx="3"/><path d="M7 16c2.5-5 4.5 1.5 7-3.5s3-1.5 4-3"/>`
	iconNewEvent  = `<rect x="3.5" y="5" width="17" height="15.5" rx="2.5"/><path d="M3.5 10h17M8 3v4M16 3v4M12 13v5M9.5 15.5h5"/>`
	iconNewMail   = `<path d="M20.5 3.5 3.5 10.5l6.5 2.5 2.5 7z"/><path d="m10 13 4.5-4.5"/>`
	iconUpload    = `<path d="M12 15V4M7.5 8.5 12 4l4.5 4.5"/><path d="M4 15v3.5A1.5 1.5 0 0 0 5.5 20h13a1.5 1.5 0 0 0 1.5-1.5V15"/>`
)

// --- live search ---

// handleDashSearch answers the search field: the first hits per provider.
func (s *Server) handleDashSearch(w http.ResponseWriter, r *http.Request) {
	ws := s.webSessionFromRequest(r)
	if ws == nil || ws.blocked {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Please log in again."})
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if utf8.RuneCountInString(q) > 200 {
		q = string([]rune(q)[:200])
	}
	type hit struct {
		Title   string `json:"title"`
		Sub     string `json:"sub,omitempty"`
		Snippet string `json:"snippet,omitempty"`
		Href    string `json:"href"`
		Thumb   string `json:"thumb,omitempty"`
		Icon    string `json:"icon"`
	}
	type section struct {
		Title string `json:"title"`
		Hits  []hit  `json:"hits"`
		More  bool   `json:"more,omitempty"`
	}
	out := []section{}
	if q != "" && s.ModuleEnabled("search") {
		for _, sec := range s.runSearch(ws.user, q, 4, "") {
			if len(sec.Hits) == 0 {
				continue
			}
			x := section{Title: sec.Title, More: sec.More}
			for _, h := range sec.Hits {
				icon, ok := searchIcons[h.provider]
				if !ok {
					icon = iconApp
				}
				x.Hits = append(x.Hits, hit{Title: h.Title, Sub: h.Subline, Snippet: strings.NewReplacer("\x02", "", "\x03", "").Replace(h.Snippet),
					Href: h.Href, Thumb: h.Thumb, Icon: icon})
			}
			out = append(out, x)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"q": q, "sections": out, "all": s.prefix + "/index.php/apps/search/?" + url.Values{"q": {q}}.Encode()})
}

// --- templates ---

var dashTmpl = template.Must(template.New("dash").Funcs(template.FuncMap{
	"safeIcon":   func(s string) template.HTML { return template.HTML(s) },
	"inc":        func(i int) int { return i + 1 },
	"uploadIcon": func() template.HTML { return template.HTML(iconUpload) },
	"mark":       func() template.HTML { return template.HTML(dashOrbit) },
	"initials":   initials,
	"css":        safeCSSColor,
}).Parse(dashTemplates))

// safeCSSColor lets a colour (#hex, hsl(…), var(--t-…)) into a style
// attribute; anything else becomes a neutral grey.
func safeCSSColor(c string) template.CSS {
	if c == "" || len(c) > 64 {
		return "var(--t-muted)"
	}
	for _, r := range c {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("#(),.%- ", r)) {
			return "var(--t-muted)"
		}
	}
	return template.CSS(c)
}

// dashOrbit is the slowly turning emblem next to the greeting.
const dashOrbit = `<svg viewBox="0 0 220 220" aria-hidden="true">
<circle class="o-dots" cx="110" cy="110" r="100"/>
<g class="o-ring"><circle class="o-line" cx="110" cy="110" r="106"/><circle class="o-sat b" cx="110" cy="4" r="3"/></g>
<g class="o-ring r2"><circle class="o-line a" cx="110" cy="110" r="78"/><circle class="o-sat" cx="188" cy="110" r="4"/></g>
<g class="o-ring r3"><circle class="o-line" cx="110" cy="110" r="52"/><circle class="o-sat t" cx="73.2" cy="73.2" r="2.5"/></g>
<circle class="o-core" cx="110" cy="110" r="30"/>
<g transform="translate(92 91) scale(1.5)"><path class="t-mark-o" d="M12 2 22 20h-4.5L12 9.5 6.5 20H2z"/><path class="t-mark-i" d="M12 9.5 15 15.5H9z"/></g>
</svg>`
