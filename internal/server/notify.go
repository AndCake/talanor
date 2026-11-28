package server

// Notifications: one list per user (/apps/notifications/, the bell in the
// app bar, and the Nextcloud notifications API for the mobile apps).
// Anything can add one with Host.Notify; every new notification is also
// published as EventNotification, so the Chat module sends it as Web Push
// to the devices where chat notifications are on.
//
// Calendar reminders: a job looks once a minute for VALARMs of events and
// tasks that are due and notifies the calendar owner (and emails them when
// they chose that). reminders_sent keeps every alarm from firing twice.

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const notifySchema = `
CREATE TABLE IF NOT EXISTS notifications (
  id          INTEGER PRIMARY KEY,
  user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  app         TEXT NOT NULL,
  subject     TEXT NOT NULL,
  message     TEXT NOT NULL DEFAULT '',
  link        TEXT NOT NULL DEFAULT '',
  object_type TEXT NOT NULL DEFAULT '',
  object_id   TEXT NOT NULL DEFAULT '',
  created     INTEGER NOT NULL,
  read        INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS notifications_user ON notifications(user_id, read);
CREATE TABLE IF NOT EXISTS reminders_sent (
  user_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  object_id INTEGER NOT NULL REFERENCES objects(id) ON DELETE CASCADE,
  fire_at   INTEGER NOT NULL,
  alarm     TEXT NOT NULL,
  PRIMARY KEY (user_id, object_id, fire_at, alarm)
);
`

// EventNotification is published for every new notification; Data is the
// *Notification, UserID its recipient.
const EventNotification = "notification.created"

// Notification is an entry in a user's notification list.
type Notification struct {
	ID      int64
	App     string // module id: "calendar", "photos", "files", …
	Subject string
	Message string
	// Link is a path below /index.php ("/apps/calendar/event?…"), or an
	// absolute URL.
	Link string
	// A notification with the same App, ObjectType and ObjectID replaces
	// an earlier one (e.g. a reminder fired again after a change).
	ObjectType, ObjectID string
	Created              int64
	Read                 bool
}

const notifyKeep = 300 // notifications kept per user

// Notify adds a notification for u (and sends it to u's devices through
// the modules listening to EventNotification).
func (h *Host) Notify(u *User, n Notification) error { return h.s.notify(u, n) }

func (s *Server) notify(u *User, n Notification) error {
	if !s.notifyOn || u == nil {
		return nil
	}
	n.Created = time.Now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if n.ObjectID != "" {
		tx.Exec(`DELETE FROM notifications WHERE user_id=? AND app=? AND object_type=? AND object_id=?`, u.ID, n.App, n.ObjectType, n.ObjectID)
	}
	res, err := tx.Exec(`INSERT INTO notifications(user_id, app, subject, message, link, object_type, object_id, created) VALUES(?,?,?,?,?,?,?,?)`,
		u.ID, n.App, n.Subject, n.Message, n.Link, n.ObjectType, n.ObjectID, n.Created)
	if err != nil {
		return err
	}
	n.ID, _ = res.LastInsertId()
	tx.Exec(`DELETE FROM notifications WHERE user_id=? AND id NOT IN (SELECT id FROM notifications WHERE user_id=? ORDER BY id DESC LIMIT ?)`, u.ID, u.ID, notifyKeep)
	if err := tx.Commit(); err != nil {
		return err
	}
	s.events.Publish(Event{Topic: EventNotification, UserID: u.ID, Data: &n})
	return nil
}

// NotificationURL is where a notification's link points, for a page of
// this server ("/index.php/…" with the prefix) or the absolute link.
func (h *Host) NotificationURL(n *Notification) string { return h.s.notifyHref(n.Link) }

func (s *Server) notifyHref(link string) string {
	if link == "" || strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "http://") {
		return link
	}
	return s.prefix + "/index.php" + link
}

func (s *Server) unreadNotifications(uid int64) int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM notifications WHERE user_id=? AND read=0`, uid).Scan(&n)
	return n
}

func (s *Server) listNotifications(uid int64, id int64) ([]Notification, error) {
	q := `SELECT id, app, subject, message, link, object_type, object_id, created, read FROM notifications WHERE user_id=?`
	args := []any{uid}
	if id != 0 {
		q += ` AND id=?`
		args = append(args, id)
	}
	rows, err := s.db.Query(q+` ORDER BY id DESC LIMIT ?`, append(args, notifyKeep)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.ID, &n.App, &n.Subject, &n.Message, &n.Link, &n.ObjectType, &n.ObjectID, &n.Created, &n.Read); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// --- reminders ---

type reminderState struct {
	mu   sync.Mutex
	last time.Time // alarms up to here have been looked at
}

// reminderLead is how far before an occurrence alarms are looked for.
const reminderLead = 8 * 24 * time.Hour

// checkReminders notifies about alarms due in (last check, now].
func (s *Server) checkReminders(now time.Time) {
	s.reminders.mu.Lock()
	defer s.reminders.mu.Unlock()
	from := s.reminders.last
	if from.IsZero() || now.Sub(from) > time.Hour {
		from = now.Add(-15 * time.Minute) // after a restart: catch up a little, never flood
	}
	if !from.Before(now) {
		return
	}
	rows, err := s.db.Query(`SELECT o.id, o.uri, o.data, o.componenttype, c.id, c.uri, c.user_id, c.displayname FROM objects o
		JOIN collections c ON c.id=o.collection_id
		WHERE c.kind='cal' AND o.componenttype IN ('VEVENT','VTODO') AND o.data LIKE '%BEGIN:VALARM%'
		AND o.lastoccurence >= ? AND o.firstoccurence <= ?`,
		now.Add(-48*time.Hour).Unix(), now.Add(reminderLead).Unix())
	if err != nil {
		s.log.Printf("reminders: %v", err)
		return
	}
	type cand struct {
		id              int64
		uri, data, comp string
		colID           int64
		colURI          string
		uid             int64
		calName         string
	}
	var cands []cand
	for rows.Next() {
		var c cand
		if rows.Scan(&c.id, &c.uri, &c.data, &c.comp, &c.colID, &c.colURI, &c.uid, &c.calName) == nil {
			cands = append(cands, c)
		}
	}
	rows.Close()
	users := map[int64]*User{}
	for _, c := range cands {
		u, ok := users[c.uid]
		if !ok {
			u, _ = s.userByID(c.uid)
			users[c.uid] = u
		}
		if u == nil || s.userSetting(u.ID, "notify.reminders", "1") != "1" {
			continue
		}
		cal, err := parseVObject(c.data, "VCALENDAR")
		if err != nil {
			continue
		}
		loc, _ := s.webTZ(u)
		col := &collection{ID: c.colID, URI: c.colURI}
		for _, d := range dueAlarms(cal, c.comp, from, now, loc) {
			res, err := s.db.Exec(`INSERT OR IGNORE INTO reminders_sent(user_id, object_id, fire_at, alarm) VALUES(?,?,?,?)`, u.ID, c.id, d.fire.Unix(), d.key)
			if err != nil {
				continue
			}
			if n, _ := res.RowsAffected(); n == 0 {
				continue
			}
			s.sendReminder(u, col, c.uri, c.id, d, loc)
		}
	}
	s.reminders.last = now
}

type dueAlarm struct {
	fire        time.Time
	key         string
	summary     string
	location    string
	start, end  time.Time
	allDay      bool
	occ         int64
	todo        bool
	description string
}

// dueAlarms returns the alarms of a calendar object that fire in (from, to].
func dueAlarms(cal *vnode, comp string, from, to time.Time, loc *time.Location) []dueAlarm {
	var out []dueAlarm
	check := func(ev *vnode, start, end time.Time, allDay bool, occ int64, todo bool) {
		for i, a := range ev.children("VALARM") {
			trig := a.prop("TRIGGER")
			if trig == nil {
				continue
			}
			var fire time.Time
			v := strings.TrimLeft(strings.TrimSpace(trig.Value), "+-")
			if strings.EqualFold(trig.param("VALUE"), "DATE-TIME") || !strings.HasPrefix(v, "P") {
				t, _, ok := lineTime(trig, loc)
				if !ok {
					continue
				}
				fire = t
			} else {
				d, ok := parseDuration(&icalProp{Value: trig.Value})
				if !ok {
					continue
				}
				base := start
				if strings.EqualFold(trig.param("RELATED"), "END") {
					base = end
				}
				fire = base.Add(d)
			}
			if !fire.After(from) || fire.After(to) {
				continue
			}
			// Dismissed on a device (RFC 9074).
			if ack, _, ok := lineTime(a.prop("ACKNOWLEDGED"), loc); ok && !ack.Before(fire) {
				continue
			}
			key := a.text("UID")
			if key == "" {
				key = strconv.Itoa(i) + ":" + strings.TrimSpace(trig.Value)
			}
			out = append(out, dueAlarm{fire: fire, key: key, summary: ev.text("SUMMARY"), location: ev.text("LOCATION"),
				start: start, end: end, allDay: allDay, occ: occ, todo: todo})
		}
	}
	if comp == "VTODO" {
		for _, td := range cal.children("VTODO") {
			if strings.EqualFold(td.text("STATUS"), "COMPLETED") || strings.EqualFold(td.text("STATUS"), "CANCELLED") || td.prop("COMPLETED") != nil {
				continue
			}
			due, dueAllDay, dueOK := lineTime(td.prop("DUE"), loc)
			start, allDay, ok := lineTime(td.prop("DTSTART"), loc)
			if !ok {
				start, allDay, ok = due, dueAllDay, dueOK
			}
			if !ok {
				continue
			}
			end := start
			if dueOK {
				end = due
			}
			check(td, start, end, allDay, 0, true)
		}
		return out
	}
	for _, in := range expandEvents(cal, from.Add(-48*time.Hour), to.Add(reminderLead), loc) {
		if strings.EqualFold(in.ev.text("STATUS"), "CANCELLED") {
			continue
		}
		check(in.ev, in.start, in.end, in.allDay, in.occ, false)
	}
	return out
}

func (s *Server) sendReminder(u *User, col *collection, uri string, objID int64, d dueAlarm, loc *time.Location) {
	title := d.summary
	if title == "" {
		title = "Untitled event"
		if d.todo {
			title = "Untitled task"
		}
	}
	when := reminderWhen(d, loc, time.Now().In(loc))
	msg := when
	if d.location != "" {
		msg += " · " + d.location
	}
	link := strings.TrimPrefix(calURL, "/index.php") + "event?col=" + url.QueryEscape(col.URI) + "&uri=" + url.QueryEscape(uri)
	if d.occ != 0 {
		link += "&occ=" + strconv.FormatInt(d.occ, 10)
	}
	if d.todo {
		link = "/apps/tasks/"
	}
	n := Notification{App: "calendar", Subject: title, Message: msg, Link: link,
		ObjectType: "reminder", ObjectID: fmt.Sprintf("%d-%d", objID, d.occ)}
	if d.todo {
		n.App = "tasks"
	}
	if err := s.notify(u, n); err != nil {
		s.log.Printf("reminder for %s: %v", u.Username, err)
	}
	if s.userSetting(u.ID, "notify.reminder_email", "0") == "1" && s.smtp().enabled() {
		if to := s.notifyAddress(u); to != "" {
			body := title + "\n" + msg + "\n\n" + strings.TrimRight(s.configuredBaseURL(), "/") + s.notifyHref(link) + "\n"
			go func() {
				if err := s.sendMail(to, "Reminder: "+title, body); err != nil {
					s.log.Printf("reminder mail to %s: %v", u.Username, err)
				}
			}()
		}
	}
}

// reminderWhen describes when an event or task is: "Today 14:00–15:00",
// "Tomorrow (all day)", "Mon 3 Jun 09:30", "Due today 17:00".
func reminderWhen(d dueAlarm, loc *time.Location, now time.Time) string {
	start, end := d.start.In(loc), d.end.In(loc)
	day := func(t time.Time) string {
		y1, m1, d1 := now.Date()
		y2, m2, d2 := t.Date()
		today := time.Date(y1, m1, d1, 0, 0, 0, 0, loc)
		that := time.Date(y2, m2, d2, 0, 0, 0, 0, loc)
		switch int(that.Sub(today).Hours() / 24) {
		case 0:
			return "Today"
		case 1:
			return "Tomorrow"
		case -1:
			return "Yesterday"
		}
		if y1 == y2 {
			return t.Format("Mon 2 Jan")
		}
		return t.Format("Mon 2 Jan 2006")
	}
	if d.todo {
		if d.allDay {
			return "Due " + strings.ToLower(day(end))
		}
		return "Due " + strings.ToLower(day(end)) + " " + end.Format("15:04")
	}
	if d.allDay {
		return day(start) + " (all day)"
	}
	s := day(start) + " " + start.Format("15:04")
	if end.After(start) {
		if sameDay(start, end) {
			s += "–" + end.Format("15:04")
		} else {
			s += " – " + day(end) + " " + end.Format("15:04")
		}
	}
	return s
}

// cleanupNotifications drops old read notifications and old reminder records.
func (s *Server) cleanupNotifications(now time.Time) {
	s.db.Exec(`DELETE FROM notifications WHERE read=1 AND created < ?`, now.AddDate(0, 0, -60).Unix())
	s.db.Exec(`DELETE FROM reminders_sent WHERE fire_at < ?`, now.AddDate(0, 0, -30).Unix())
}

// --- "shared with you" notifications ---

func (s *Server) notifyShared(owner *User, to *User, app, what, name, link, objType, objID string) {
	s.notify(to, Notification{App: app, Subject: owner.DisplayName + " shared " + what + " “" + name + "” with you",
		Link: link, ObjectType: objType, ObjectID: objID})
}

// --- web page ---

var notifyTmpl = template.Must(template.New("n").Parse(`
<style>
.nt{max-width:760px;margin:0 auto}
.nt-item{display:flex;gap:12px;align-items:flex-start;padding:12px 4px;border-top:1px solid var(--line)}
.nt-item:first-of-type{border-top:0}
.nt-item.new{background:linear-gradient(90deg,color-mix(in srgb,var(--c) 10%,transparent),transparent 60%);border-radius:8px}
.nt-dot{width:9px;height:9px;border-radius:50%;margin-top:7px;flex:none;background:transparent}
.nt-item.new .nt-dot{background:var(--c)}
.nt-body{flex:1;min-width:0}
.nt-body a{color:inherit;text-decoration:none}.nt-body a:hover b{text-decoration:underline}
.nt-body b{display:block;word-break:break-word}
.nt-body p{margin:2px 0 0;color:var(--muted);font-size:14px;word-break:break-word}
.nt-meta{font-size:12px;color:var(--muted);margin-top:3px}
.nt-item form{margin:0}
.nt-x{background:none;border:0;color:var(--muted);font-size:20px;line-height:1;cursor:pointer;padding:2px 8px;border-radius:6px}
.nt-x:hover{background:var(--hover);color:var(--fg)}
</style>
<div class="nt">
<div class="card">
<div class="row" style="justify-content:space-between"><h1 style="margin:0">Notifications</h1>
{{if .Items}}<form method="post" action="{{.Self}}"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="clear"><button class="btn small light">Clear all</button></form>{{end}}</div>
{{range .Items}}<div class="nt-item{{if not .Read}} new{{end}}"><span class="nt-dot" aria-hidden="true"></span>
<div class="nt-body">{{if .Href}}<a href="{{.Href}}">{{end}}<b>{{.Subject}}</b>{{if .Message}}<p>{{.Message}}</p>{{end}}{{if .Href}}</a>{{end}}
<div class="nt-meta">{{.App}} · {{.When}}{{if not .Read}} · <span style="color:var(--link)">new</span>{{end}}</div></div>
<form method="post" action="{{$.Self}}"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="delete"><input type="hidden" name="id" value="{{.ID}}"><button class="nt-x" title="Dismiss" aria-label="Dismiss">×</button></form></div>
{{else}}<p class="muted">No notifications. Reminders of events and tasks, and things people share with you, show up here.</p>{{end}}
</div>
<div class="card"><h2>Reminders</h2>
<form method="post" action="{{.Self}}" class="stack"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="settings">
<label class="row" style="gap:8px"><input type="checkbox" name="reminders" value="1"{{if .Reminders}} checked{{end}}> Show reminders of calendar events and tasks here</label>
<label class="row" style="gap:8px;margin-top:6px"><input type="checkbox" name="email" value="1"{{if .Email}} checked{{end}}{{if not .CanEmail}} disabled{{end}}> Also send them by email{{if .Address}} to {{.Address}}{{end}}</label>
{{if not .CanEmail}}<p class="muted">{{if .Address}}Email is not set up on this server.{{else}}Add an email address to your account to get reminders by email.{{end}}</p>{{end}}
<p class="muted">Phones and computers that sync the calendar show reminders themselves. To get these notifications on a device as well, turn on notifications in the Chat app there.</p>
<button class="btn small" style="margin-top:8px">Save</button></form></div>
</div>`))

type notifyItem struct {
	Notification
	Href, When string
}

func notifyAgo(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	case d < 7*24*time.Hour:
		return t.Format("Mon 15:04")
	}
	return t.Format("2 Jan 2006")
}

func (s *Server) handleNotificationsPage(w http.ResponseWriter, r *http.Request) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	u := ws.user
	self := s.prefix + "/index.php/apps/notifications/"
	if r.Method == http.MethodPost {
		if !ws.csrfOK(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		switch r.FormValue("action") {
		case "delete":
			id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
			s.db.Exec(`DELETE FROM notifications WHERE user_id=? AND id=?`, u.ID, id)
		case "clear":
			s.db.Exec(`DELETE FROM notifications WHERE user_id=?`, u.ID)
		case "settings":
			on := map[bool]string{true: "1", false: "0"}
			s.setUserSetting(u.ID, "notify.reminders", on[r.FormValue("reminders") == "1"])
			s.setUserSetting(u.ID, "notify.reminder_email", on[r.FormValue("email") == "1"])
		}
		http.Redirect(w, r, self, http.StatusSeeOther)
		return
	}
	list, err := s.listNotifications(u.ID, 0)
	if err != nil {
		s.serverError(w, err)
		return
	}
	loc, _ := s.webTZ(u)
	now := time.Now().In(loc)
	data := struct {
		Self, CSRF, Address        string
		Items                      []notifyItem
		Reminders, Email, CanEmail bool
	}{Self: self, CSRF: ws.csrf, Address: s.notifyAddress(u),
		Reminders: s.userSetting(u.ID, "notify.reminders", "1") == "1",
		Email:     s.userSetting(u.ID, "notify.reminder_email", "0") == "1"}
	data.CanEmail = data.Address != "" && s.smtp().enabled()
	for _, n := range list {
		data.Items = append(data.Items, notifyItem{Notification: n, Href: s.notifyHref(n.Link), When: notifyAgo(time.Unix(n.Created, 0).In(loc), now)})
	}
	var b bytes.Buffer
	if err := notifyTmpl.Execute(&b, data); err != nil {
		s.serverError(w, err)
		return
	}
	// Seen now: the badge goes away, the list still marks them as new once.
	s.db.Exec(`UPDATE notifications SET read=1 WHERE user_id=? AND read=0`, u.ID)
	page := s.newWebPage(ws, "Notifications", "notifications")
	page.NavItems = s.navFor(u) // without the badge
	page.Body = template.HTML(b.String())
	s.renderWeb(w, http.StatusOK, "page", page)
}

// --- Nextcloud notifications API (mobile apps) ---

func (s *Server) ocsNotifications(w http.ResponseWriter, r *http.Request, ver int, u *User, rest string) {
	rest = strings.Trim(rest, "/")
	var id int64
	if rest != "" {
		var err error
		if id, err = strconv.ParseInt(rest, 10, 64); err != nil || id <= 0 {
			s.ocsError(w, r, ver, http.StatusNotFound, 404, "Not found")
			return
		}
	}
	switch r.Method {
	case http.MethodDelete:
		if id == 0 {
			s.db.Exec(`DELETE FROM notifications WHERE user_id=?`, u.ID)
		} else {
			s.db.Exec(`DELETE FROM notifications WHERE user_id=? AND id=?`, u.ID, id)
		}
		s.ocsOK(w, r, ver, []any{})
		return
	case http.MethodGet:
	default:
		s.ocsError(w, r, ver, http.StatusMethodNotAllowed, 405, "Method not allowed")
		return
	}
	if !s.notifyOn {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	list, err := s.listNotifications(u.ID, id)
	if err != nil {
		s.ocsError(w, r, ver, http.StatusInternalServerError, 500, "Internal error")
		return
	}
	base := s.baseURL(r)
	out := []any{}
	for _, n := range list {
		link := n.Link
		if link != "" && !strings.HasPrefix(link, "http") {
			link = base + "/index.php" + link
		}
		out = append(out, map[string]any{
			"notification_id": n.ID, "app": n.App, "user": u.Username,
			"datetime":    time.Unix(n.Created, 0).UTC().Format(time.RFC3339),
			"object_type": n.ObjectType, "object_id": n.ObjectID,
			"subject": n.Subject, "message": n.Message, "link": link,
			"subjectRich": "", "subjectRichParameters": []any{}, "messageRich": "", "messageRichParameters": []any{},
			"icon": "", "shouldNotify": !n.Read, "actions": []any{},
		})
	}
	if id != 0 {
		if len(out) == 0 {
			s.ocsError(w, r, ver, http.StatusNotFound, 404, "Not found")
			return
		}
		s.ocsOK(w, r, ver, out[0])
		return
	}
	s.ocsOK(w, r, ver, out)
}

// notificationsModule wires notifications into the server (a built-in
// module, so it can be switched off).
func (s *Server) notificationsModule(h *Host) {
	s.notifyOn = true
	h.AddNav(NavItem{Title: "Notifications", Icon: iconBell, Path: "/apps/notifications/", Order: 1000, ID: "notifications", End: true})
	h.Handle("/apps/notifications", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, s.prefix+"/index.php/apps/notifications/", http.StatusMovedPermanently)
	})
	h.Handle("/apps/notifications/", s.handleNotificationsPage)
	h.Every(time.Minute, func(context.Context) { s.checkReminders(time.Now()) })
	h.Every(time.Hour, func(context.Context) { s.cleanupNotifications(time.Now()) })
	// Unread counts on the bell.
	s.navBadges = append(s.navBadges, navBadge{id: "notifications", count: s.unreadNotifications})
}

// filesLink is the notification link to a folder of the Files app.
func (s *Server) filesLink(dir string) string {
	return "/apps/files/?dir=" + url.QueryEscape("/"+strings.Trim(dir, "/"))
}

func (s *Server) notifyCapability() any {
	if !s.notifyOn {
		return []any{}
	}
	return map[string]any{"ocs-endpoints": []string{"list", "get", "delete", "delete-all"}, "push": []string{}, "admin-notifications": []string{}}
}
