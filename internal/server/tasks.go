package server

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Tasks: a kanban board on top of CalDAV task lists (VTODO), so phones see
// the same data in their task app.
//
// The layout follows Nextcloud Deck's CalDAV representation:
//   - a board is a calendar collection that supports VTODO,
//   - a column ("stack") is a VTODO whose SUMMARY is "List : <title>",
//   - a card is a VTODO with RELATED-TO pointing at its column's UID,
//   - a card's checklist items are VTODOs with RELATED-TO pointing at the card.
//
// Additions: X-APPLE-SORT-ORDER orders columns and cards (also used by
// Nextcloud Tasks and Apple Reminders), and X-GONEXT-DONE-COLUMN marks the
// column that completed tasks belong to.
//
// The board app talks to a small JSON API that sends only changed fields, so
// edits from the board and from phones are merged per field.

const (
	tasksURL         = "/index.php/apps/tasks/"
	columnPrefix     = "List : "
	doneColumnProp   = "X-GONEXT-DONE-COLUMN"
	sortOrderProp    = "X-APPLE-SORT-ORDER"
	appleEpochOffset = 978307200 // 2001-01-01, base of Apple's default sort order
)

func hasTasks(c *collection) bool {
	return c.Components == "" || strings.Contains(strings.ToUpper(c.Components), "VTODO")
}

// taskItem is the JSON form of a column, card or checklist item.
type taskItem struct {
	URI         string   `json:"uri"`
	UID         string   `json:"uid"`
	Etag        string   `json:"etag"`
	Kind        string   `json:"kind"` // "column" or "card"
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Status      string   `json:"status,omitempty"`
	Completed   int64    `json:"completed,omitempty"`
	Percent     int      `json:"percent,omitempty"`
	Priority    int      `json:"priority,omitempty"`
	Due         string   `json:"due,omitempty"` // 2026-10-30 or 2026-10-30T14:00
	Tags        []string `json:"tags,omitempty"`
	Parent      string   `json:"parent,omitempty"` // UID
	Sort        int64    `json:"sort"`
	Done        bool     `json:"done,omitempty"` // column for completed cards
	Created     int64    `json:"created,omitempty"`
	Modified    int64    `json:"modified,omitempty"`

	Attachments []taskAttachment `json:"attachments,omitempty"`
}

// mainTodo returns the VCALENDAR and its main VTODO (not an override of a
// single occurrence), or nil if the object is no task.
func mainTodo(data string) (*vnode, *vnode) {
	cal, err := parseVObject(data, "VCALENDAR")
	if err != nil {
		return nil, nil
	}
	var first *vnode
	for _, t := range cal.children("VTODO") {
		if t.prop("RECURRENCE-ID") == nil {
			return cal, t
		}
		if first == nil {
			first = t
		}
	}
	if first == nil {
		return nil, nil
	}
	return cal, first
}

func parentLine(t *vnode) *vline {
	for _, l := range t.props("RELATED-TO") {
		if rt := strings.ToUpper(l.param("RELTYPE")); rt == "" || rt == "PARENT" {
			return l
		}
	}
	return nil
}

func isColumn(t *vnode) bool {
	return parentLine(t) == nil && strings.HasPrefix(t.text("SUMMARY"), columnPrefix)
}

func stampTime(t *vnode, name string) int64 {
	if l := t.prop(name); l != nil {
		if v, ok := parseUTCStamp(l.Value); ok {
			return v
		}
	}
	return 0
}

func taskFromObject(o *pimObject, loc *time.Location) *taskItem {
	_, t := mainTodo(o.Data)
	if t == nil {
		return nil
	}
	it := &taskItem{URI: o.URI, UID: t.text("UID"), Etag: o.Etag, Kind: "card", Title: t.text("SUMMARY"),
		Description: t.text("DESCRIPTION"), Status: strings.ToUpper(t.text("STATUS")),
		Created: stampTime(t, "CREATED"), Modified: stampTime(t, "LAST-MODIFIED")}
	if isColumn(t) {
		it.Kind = "column"
		it.Title = strings.TrimPrefix(it.Title, columnPrefix)
		it.Done = strings.EqualFold(t.text(doneColumnProp), "TRUE")
	}
	it.Completed = stampTime(t, "COMPLETED")
	it.Attachments = taskAttachments(t)
	it.Percent, _ = strconv.Atoi(t.text("PERCENT-COMPLETE"))
	it.Priority, _ = strconv.Atoi(t.text("PRIORITY"))
	if l := t.prop("DUE"); l != nil {
		if d, allDay, ok := lineTime(l, loc); ok {
			if allDay {
				it.Due = d.Format("2006-01-02")
			} else {
				it.Due = d.In(loc).Format("2006-01-02T15:04")
			}
		}
	}
	for _, l := range t.props("CATEGORIES") {
		for _, c := range splitCompound(l.Value, ',') {
			if c = strings.TrimSpace(c); c != "" {
				it.Tags = append(it.Tags, c)
			}
		}
	}
	if l := parentLine(t); l != nil {
		it.Parent = strings.TrimSpace(l.text())
	}
	if v, err := strconv.ParseInt(strings.TrimSpace(t.text(sortOrderProp)), 10, 64); err == nil {
		it.Sort = v
	} else {
		// Nextcloud Tasks' default: seconds since 2001 at creation.
		created := it.Created
		if created == 0 {
			created = max(stampTime(t, "DTSTAMP"), o.LastMod)
		}
		it.Sort = created - appleEpochOffset
	}
	if it.UID == "" {
		it.UID = o.UID
	}
	return it
}

// taskFields are the changes sent by the board; nil fields stay unchanged.
type taskFields struct {
	Title       *string   `json:"title"`
	Description *string   `json:"description"`
	Status      *string   `json:"status"`
	Priority    *int      `json:"priority"`
	Due         *string   `json:"due"`
	Tags        *[]string `json:"tags"`
	Parent      *string   `json:"parent"`
	Sort        *int64    `json:"sort"`
	Done        *bool     `json:"done"`
}

var taskStatuses = map[string]bool{"NEEDS-ACTION": true, "IN-PROCESS": true, "COMPLETED": true, "CANCELLED": true}

// applyTaskFields changes the task t in cal. now is a UTC iCalendar stamp.
func applyTaskFields(cal, t *vnode, f *taskFields, loc *time.Location, now string) error {
	column := isColumn(t)
	if f.Title != nil {
		title := strings.TrimSpace(strings.ReplaceAll(*f.Title, "\n", " "))
		if title == "" {
			return errors.New("the title is empty")
		}
		if column {
			title = columnPrefix + title
		}
		t.setText("SUMMARY", title)
	}
	if f.Description != nil {
		t.setText("DESCRIPTION", *f.Description)
	}
	if f.Status != nil {
		st := strings.ToUpper(*f.Status)
		if !taskStatuses[st] {
			return fmt.Errorf("invalid status %q", *f.Status)
		}
		if strings.ToUpper(t.text("STATUS")) != st {
			t.setProp("STATUS", newVLine("STATUS", st))
		}
		if st == "COMPLETED" {
			if t.prop("COMPLETED") == nil {
				t.setProp("COMPLETED", newVLine("COMPLETED", now))
			}
			t.setProp("PERCENT-COMPLETE", newVLine("PERCENT-COMPLETE", "100"))
		} else {
			t.removeProps("COMPLETED")
			if t.text("PERCENT-COMPLETE") == "100" {
				t.removeProps("PERCENT-COMPLETE")
			}
		}
	}
	if f.Priority != nil {
		switch p := *f.Priority; {
		case p == 0:
			t.removeProps("PRIORITY")
		case p >= 1 && p <= 9:
			t.setProp("PRIORITY", newVLine("PRIORITY", strconv.Itoa(p)))
		default:
			return errors.New("the priority must be between 0 and 9")
		}
	}
	if f.Due != nil {
		if err := setDue(cal, t, *f.Due, loc); err != nil {
			return err
		}
	}
	if f.Tags != nil {
		var esc []string
		seen := map[string]bool{}
		for _, tag := range *f.Tags {
			tag = strings.TrimSpace(tag)
			if tag != "" && !seen[strings.ToLower(tag)] {
				seen[strings.ToLower(tag)] = true
				esc = append(esc, escapeText(tag))
			}
		}
		old := t.props("CATEGORIES")
		if len(old) != 1 || old[0].Value != strings.Join(esc, ",") || len(esc) == 0 {
			var l *vline
			if len(esc) > 0 {
				l = newVLine("CATEGORIES", strings.Join(esc, ","))
			}
			t.setProp("CATEGORIES", l)
		}
	}
	if f.Parent != nil {
		p := strings.TrimSpace(*f.Parent)
		cur := parentLine(t)
		if cur == nil || strings.TrimSpace(cur.text()) != p {
			if cur != nil {
				t.removeProp(cur)
			}
			if p != "" {
				t.Props = append(t.Props, newVLine("RELATED-TO", escapeText(p)))
			}
		}
	}
	if f.Sort != nil && t.text(sortOrderProp) != strconv.FormatInt(*f.Sort, 10) {
		t.setProp(sortOrderProp, newVLine(sortOrderProp, strconv.FormatInt(*f.Sort, 10)))
	}
	if f.Done != nil {
		if !column && *f.Done {
			return errors.New("only columns can be the done column")
		}
		var l *vline
		if *f.Done {
			l = newVLine(doneColumnProp, "TRUE")
		}
		t.setProp(doneColumnProp, l)
	}
	t.setProp("LAST-MODIFIED", newVLine("LAST-MODIFIED", now))
	t.setProp("DTSTAMP", newVLine("DTSTAMP", now))
	return nil
}

func setDue(cal, t *vnode, due string, loc *time.Location) error {
	due = strings.TrimSpace(due)
	if due == "" {
		t.removeProps("DUE")
		return nil
	}
	var l *vline
	var when time.Time
	if d, err := time.ParseInLocation("2006-01-02", due, loc); err == nil {
		l = newVLine("DUE", d.Format("20060102"), vparam{"VALUE", []string{"DATE"}})
		when = d
	} else if d, err := time.ParseInLocation("2006-01-02T15:04", due, loc); err == nil {
		when = d
		if loc == time.UTC {
			l = newVLine("DUE", d.UTC().Format("20060102T150405Z"))
		} else {
			l = newVLine("DUE", d.Format("20060102T150405"), vparam{"TZID", []string{loc.String()}})
			ensureVTimezone(cal, loc, d.Year())
		}
	} else {
		return fmt.Errorf("invalid due date %q", due)
	}
	if old := t.prop("DUE"); old != nil && old.Value == l.Value && old.param("TZID") == l.param("TZID") {
		return nil
	}
	t.removeProps("DURATION")
	t.setProp("DUE", l)
	// A start after the due date makes the task invalid for clients.
	if s := t.prop("DTSTART"); s != nil {
		if st, _, ok := lineTime(s, loc); ok && st.After(when) {
			t.removeProps("DTSTART")
		}
	}
	return nil
}

func newTaskCalendar(uid, now string, column bool) (*vnode, *vnode) {
	t := &vnode{Name: "VTODO", Props: []*vline{
		newVLine("UID", escapeText(uid)), newVLine("CREATED", now), newVLine("DTSTAMP", now), newVLine("LAST-MODIFIED", now),
	}}
	if !column {
		t.Props = append(t.Props, newVLine("STATUS", "NEEDS-ACTION"))
	}
	cal := &vnode{Name: "VCALENDAR", Props: []*vline{
		newVLine("VERSION", "2.0"), newVLine("PRODID", "-//Talanor//Tasks//EN"),
	}, Children: []*vnode{t}}
	return cal, t
}

// --- API ---

type taskBoard struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Color    string `json:"color"`
	ReadOnly bool   `json:"readOnly,omitempty"`
	Owner    string `json:"owner,omitempty"`
	Token    int64  `json:"token"`
	// Comments per card UID; only in the board list, which the app polls.
	Comments map[string]int `json:"comments,omitempty"`
}

func boardJSON(c *collection) taskBoard {
	b := taskBoard{ID: c.URI, Name: c.DisplayName, Color: webColor(c.Color), ReadOnly: c.ReadOnly, Token: c.SyncToken}
	if b.Name == "" {
		b.Name = c.URI
	}
	if c.shared() {
		b.Owner = c.OwnerName
	}
	return b
}

type taskOp struct {
	ID     string     `json:"id"` // echoed back
	Type   string     `json:"type"`
	URI    string     `json:"uri"`
	UID    string     `json:"uid"`
	Kind   string     `json:"kind"` // create: "column" or "card"
	Fields taskFields `json:"fields"`
}

type taskOpResult struct {
	ID    string    `json:"id"`
	OK    bool      `json:"ok"`
	Item  *taskItem `json:"item,omitempty"`
	Gone  bool      `json:"gone,omitempty"`
	URI   string    `json:"uri,omitempty"`
	Error string    `json:"error,omitempty"`
}

func taskError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// tasksUser authenticates an API request: Basic auth (app password) or the
// web session cookie with the CSRF token in the "requesttoken" header.
func (s *Server) tasksUser(r *http.Request, needCSRF bool) *User {
	if _, _, basic := r.BasicAuth(); basic {
		if ai := s.authenticate(r); ai != nil {
			return ai.user
		}
		return nil
	}
	ws := s.webSessionFromRequest(r)
	if ws == nil {
		return nil
	}
	if needCSRF && subtle.ConstantTimeCompare([]byte(r.Header.Get("requesttoken")), []byte(ws.csrf)) != 1 {
		return nil
	}
	return ws.user
}

func (s *Server) handleTasksAPI(w http.ResponseWriter, r *http.Request, route string) {
	w.Header().Set("Cache-Control", "no-store")
	route = strings.Trim(route, "/")
	// The session call hands the CSRF token to the (cached, static) app.
	segs := strings.Split(route, "/")
	// Attachments are loaded by <img> and links, which cannot send the
	// CSRF header; reading needs none.
	attachGet := r.Method == http.MethodGet && len(segs) == 4 && segs[0] == "boards" && segs[2] == "attachments"
	u := s.tasksUser(r, route != "session" && !attachGet)
	if u == nil {
		taskError(w, http.StatusUnauthorized, "not logged in")
		return
	}
	loc := s.taskLocation(u, r)
	switch {
	case route == "session":
		ws := s.webSessionFromRequest(r)
		csrf := ""
		if ws != nil {
			csrf = ws.csrf
		}
		writeJSON(w, 200, map[string]any{"user": u.Username, "displayName": u.DisplayName, "csrf": csrf})
	case route == "boards" && r.Method == http.MethodGet:
		cols, err := s.listCollections(u, kindCal)
		if err != nil {
			s.serverError(w, err)
			return
		}
		boards := []taskBoard{}
		for _, c := range cols {
			if hasTasks(c) {
				b := boardJSON(c)
				b.Comments = s.boardCommentCounts(c)
				boards = append(boards, b)
			}
		}
		writeJSON(w, 200, map[string]any{"boards": boards})
	case route == "boards" && r.Method == http.MethodPost:
		var in struct{ Name, Color string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
			taskError(w, 400, "invalid request")
			return
		}
		c, err := s.createBoard(u, in.Name, in.Color)
		if err != nil {
			taskError(w, 400, err.Error())
			return
		}
		writeJSON(w, 201, boardJSON(c))
	case len(segs) >= 2 && segs[0] == "boards":
		c, err := s.getCollection(u, kindCal, segs[1])
		if err != nil {
			s.serverError(w, err)
			return
		}
		if c == nil || !hasTasks(c) {
			taskError(w, 404, "board not found")
			return
		}
		switch {
		case len(segs) == 2 && r.Method == http.MethodPatch:
			var in struct{ Name, Color *string }
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
				taskError(w, 400, "invalid request")
				return
			}
			if in.Name != nil {
				if strings.TrimSpace(*in.Name) == "" {
					taskError(w, 400, "the name is empty")
					return
				}
				c.DisplayName = strings.TrimSpace(*in.Name)
			}
			if in.Color != nil {
				if !hexColor.MatchString(*in.Color) {
					taskError(w, 400, "invalid color")
					return
				}
				c.Color = *in.Color
			}
			if err := s.saveCollection(c); err != nil {
				s.serverError(w, err)
				return
			}
			c, _ = s.getCollection(u, kindCal, c.URI)
			writeJSON(w, 200, boardJSON(c))
		case len(segs) == 2 && r.Method == http.MethodDelete:
			if err := s.deleteCollection(c); err != nil {
				s.serverError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case len(segs) == 3 && segs[2] == "changes" && r.Method == http.MethodGet:
			s.taskChanges(w, r, c, loc)
		case len(segs) == 3 && segs[2] == "ops" && r.Method == http.MethodPost:
			s.taskOps(w, r, c, loc)
		case len(segs) == 3 && segs[2] == "attachments" && r.Method == http.MethodPost:
			s.taskAttachUpload(w, r, c, loc)
		case attachGet:
			s.taskAttachGet(w, r, c, segs[3])
		case len(segs) == 4 && segs[2] == "attachments" && r.Method == http.MethodDelete:
			s.taskAttachDelete(w, r, c, segs[3], loc)
		case len(segs) == 3 && segs[2] == "comments":
			s.handleTaskComments(w, r, u, c, "")
		case len(segs) == 4 && segs[2] == "comments":
			s.handleTaskComments(w, r, u, c, segs[3])
		default:
			taskError(w, 404, "not found")
		}
	default:
		taskError(w, 404, "not found")
	}
}

// taskLocation is the time zone for due times: the browser's (sent as
// ?tz=), else the calendar setting.
func (s *Server) taskLocation(u *User, r *http.Request) *time.Location {
	if tz := r.URL.Query().Get("tz"); validTZ(tz) {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	loc, _ := s.webTZ(u)
	return loc
}

// createBoard creates a task list with the default columns.
func (s *Server) createBoard(u *User, name, color string) (*collection, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("please enter a name")
	}
	base := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if base == "" {
		base = "board"
	}
	c, err := s.createCollection(u, kindCal, s.freeCollectionURI(u, kindCal, base), name, "VTODO")
	if err != nil {
		return nil, err
	}
	if hexColor.MatchString(color) {
		c.Color = color
		if err := s.saveCollection(c); err != nil {
			return nil, err
		}
	}
	now := time.Now().UTC().Format("20060102T150405Z")
	for i, col := range []struct {
		title string
		done  bool
	}{{"To do", false}, {"In progress", false}, {"Done", true}} {
		uid := newUID()
		cal, t := newTaskCalendar(uid, now, true)
		title, sort, done := col.title, int64(i+1)*1024, col.done
		t.setText("SUMMARY", columnPrefix+title)
		if err := applyTaskFields(cal, t, &taskFields{Sort: &sort, Done: &done}, time.UTC, now); err != nil {
			return nil, err
		}
		if err := s.storeObject(c, uid+".ics", cal.String(), true); err != nil {
			return nil, err
		}
	}
	return s.ownCollection(u, kindCal, c.URI)
}

// taskChanges returns the tasks changed since the token given as ?since=
// (all tasks when it is missing or no longer valid).
func (s *Server) taskChanges(w http.ResponseWriter, r *http.Request, c *collection, loc *time.Location) {
	res := struct {
		Board   taskBoard   `json:"board"`
		Full    bool        `json:"full"`
		Items   []*taskItem `json:"items"`
		Deleted []string    `json:"deleted"`
	}{Board: boardJSON(c), Items: []*taskItem{}, Deleted: []string{}}
	since, err := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	if err != nil || since < 1 || since > c.SyncToken {
		res.Full = true
		objs, err := s.listObjects(c)
		if err != nil {
			s.serverError(w, err)
			return
		}
		for _, o := range objs {
			if it := taskFromObject(o, loc); it != nil {
				res.Items = append(res.Items, it)
			}
		}
		writeJSON(w, 200, res)
		return
	}
	rows, err := s.db.Query(`SELECT DISTINCT uri FROM changes WHERE collection_id=? AND synctoken>=? AND synctoken<? ORDER BY uri`,
		c.ID, since, c.SyncToken)
	if err != nil {
		s.serverError(w, err)
		return
	}
	var uris []string
	for rows.Next() {
		var uri string
		if rows.Scan(&uri) == nil {
			uris = append(uris, uri)
		}
	}
	rows.Close()
	for _, uri := range uris {
		o, err := s.getObject(c, uri)
		if err != nil {
			s.serverError(w, err)
			return
		}
		if o != nil {
			if it := taskFromObject(o, loc); it != nil {
				res.Items = append(res.Items, it)
				continue
			}
		}
		res.Deleted = append(res.Deleted, uri)
	}
	writeJSON(w, 200, res)
}

// taskOps applies a batch of changes. Each is applied on the current
// version of the task, so concurrent edits of other fields are kept.
func (s *Server) taskOps(w http.ResponseWriter, r *http.Request, c *collection, loc *time.Location) {
	if c.ReadOnly {
		taskError(w, http.StatusForbidden, "this board is shared with you read-only")
		return
	}
	var in struct {
		Ops []taskOp `json:"ops"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&in); err != nil {
		taskError(w, 400, "invalid request")
		return
	}
	results := make([]taskOpResult, 0, len(in.Ops))
	for i := range in.Ops {
		op := &in.Ops[i]
		res := taskOpResult{ID: op.ID}
		item, gone, err := s.applyTaskOp(c, op, loc)
		switch {
		case err != nil:
			res.Error = err.Error()
		case gone:
			res.OK, res.Gone, res.URI = true, true, op.URI
		default:
			res.OK, res.Item = true, item
		}
		results = append(results, res)
	}
	var token int64
	s.db.QueryRow(`SELECT synctoken FROM collections WHERE id=?`, c.ID).Scan(&token)
	writeJSON(w, 200, map[string]any{"results": results, "token": token})
}

func validTaskURI(uri string) bool {
	return strings.HasSuffix(uri, ".ics") && safeURIChars.MatchString(uri) && !strings.HasPrefix(uri, ".")
}

func (s *Server) applyTaskOp(c *collection, op *taskOp, loc *time.Location) (*taskItem, bool, error) {
	if !validTaskURI(op.URI) {
		return nil, false, errors.New("invalid task name")
	}
	o, err := s.getObject(c, op.URI)
	if err != nil {
		return nil, false, err
	}
	now := time.Now().UTC().Format("20060102T150405Z")
	switch op.Type {
	case "delete":
		if o == nil {
			return nil, true, nil
		}
		if err := s.deleteObject(c, op.URI); err != nil {
			return nil, false, err
		}
		// The card's attachment files and comments go with it.
		if _, t := mainTodo(o.Data); t != nil {
			for _, a := range taskAttachments(t) {
				if a.ID != "" {
					s.removeAttachmentFile(c, a.ID)
				}
			}
			if uid := t.text("UID"); uid != "" {
				s.db.Exec(`DELETE FROM task_comments WHERE collection_id=? AND card_uid=?`, c.ID, uid)
			}
		}
		return nil, true, nil
	case "create", "update":
	default:
		return nil, false, fmt.Errorf("unknown change %q", op.Type)
	}
	var cal, t *vnode
	create := o == nil
	if create {
		if op.Type == "update" {
			return nil, true, nil // deleted meanwhile
		}
		uid := strings.TrimSpace(op.UID)
		if uid == "" || strings.ContainsAny(uid, "\r\n") {
			return nil, false, errors.New("missing UID")
		}
		// Retried creates must not duplicate a task.
		if uri, exists := s.objectURIForUID(c, uid, ".ics"); exists {
			op.URI = uri
			o, _ = s.getObject(c, uri)
			create = false
		} else {
			column := op.Kind == "column"
			cal, t = newTaskCalendar(uid, now, column)
			if column {
				t.Props = append(t.Props, newVLine("SUMMARY", escapeText(columnPrefix)))
			}
			if op.Fields.Title == nil {
				return nil, false, errors.New("the title is empty")
			}
		}
	}
	if !create {
		cal, t = mainTodo(o.Data)
		if t == nil {
			return nil, false, errors.New("not a task")
		}
	}
	if err := applyTaskFields(cal, t, &op.Fields, loc, now); err != nil {
		return nil, false, err
	}
	data := cal.String()
	if o != nil && data == o.Data {
		return taskFromObject(o, loc), false, nil
	}
	if err := s.storeObject(c, op.URI, data, create); err != nil {
		return nil, false, err
	}
	o, err = s.getObject(c, op.URI)
	if err != nil || o == nil {
		return nil, false, errors.New("task could not be stored")
	}
	return taskFromObject(o, loc), false, nil
}
