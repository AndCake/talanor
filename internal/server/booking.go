package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Booking pages (like Calendly): a calendar owner publishes a page where
// anyone can pick a free time of an allowed length within the owner's
// weekly hours. Free means no busy event in the calendars that are checked
// for conflicts. A booking becomes an event in the page's calendar with the
// visitor as guest, so the visitor gets an invitation when Mail is set up.
// The visitor gets a secret link to cancel.
//
// Public addresses: /index.php/book/<link>, /index.php/book/cancel/<token>.
// The pages are edited on the calendar's settings page.

const bookURL = "/index.php/book/"

type bookingState struct {
	mu      sync.Mutex  // check for conflicts + store, so a slot is booked once
	limiter failLimiter // bookings per client address and per page
}

const (
	bookPerClient = 6  // bookings within about half an hour per client address
	bookPerPage   = 30 // and per page
)

var bookingMigrations = []string{
	`CREATE TABLE booking_pages (
  id           INTEGER PRIMARY KEY,
  user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  collection_id INTEGER NOT NULL REFERENCES collections(id) ON DELETE CASCADE,
  slug         TEXT NOT NULL UNIQUE,
  title        TEXT NOT NULL,
  description  TEXT NOT NULL DEFAULT '',
  location     TEXT NOT NULL DEFAULT '',
  durations    TEXT NOT NULL,
  hours        TEXT NOT NULL,
  tz           TEXT NOT NULL,
  notice       INTEGER NOT NULL DEFAULT 240,
  horizon      INTEGER NOT NULL DEFAULT 60,
  buf_before   INTEGER NOT NULL DEFAULT 0,
  buf_after    INTEGER NOT NULL DEFAULT 0,
  step         INTEGER NOT NULL DEFAULT 0,
  max_per_day  INTEGER NOT NULL DEFAULT 0,
  free_cals    TEXT NOT NULL DEFAULT '[]',
  notify       INTEGER NOT NULL DEFAULT 1,
  enabled      INTEGER NOT NULL DEFAULT 1,
  created      INTEGER NOT NULL
);
CREATE TABLE booking_bookings (
  id           INTEGER PRIMARY KEY,
  page_id      INTEGER NOT NULL REFERENCES booking_pages(id) ON DELETE CASCADE,
  collection_id INTEGER NOT NULL,
  object_uri   TEXT NOT NULL,
  token_hash   TEXT NOT NULL UNIQUE,
  start        INTEGER NOT NULL,
  end          INTEGER NOT NULL,
  name         TEXT NOT NULL,
  email        TEXT NOT NULL,
  notes        TEXT NOT NULL DEFAULT '',
  created      INTEGER NOT NULL,
  cancelled    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX booking_bookings_page ON booking_bookings(page_id, start);`,
}

// bookingPage is a booking page as stored.
type bookingPage struct {
	ID, UserID, CollectionID int64
	Slug, Title, Description string
	Location, TZ             string
	Durations                []int     // minutes, the lengths a visitor may choose
	Hours                    [7]string // per time.Weekday: "09:00-12:00, 13:00-17:00"
	Notice                   int       // minutes from now before the first bookable time
	Horizon                  int       // days ahead that can be booked
	BufBefore, BufAfter      int       // minutes kept free around other events
	Step                     int       // minutes between start times (0 = the duration)
	MaxPerDay                int       // 0 = no limit
	FreeCals                 []string  // calendars (URIs as the owner sees them) not checked for conflicts
	Notify, Enabled          bool
	Created                  int64
}

var bookingCols = `id, user_id, collection_id, slug, title, description, location, durations, hours, tz, notice, horizon, buf_before, buf_after, step, max_per_day, free_cals, notify, enabled, created`

func scanBookingPage(sc interface{ Scan(...any) error }) (*bookingPage, error) {
	var p bookingPage
	var durs, hours, free string
	if err := sc.Scan(&p.ID, &p.UserID, &p.CollectionID, &p.Slug, &p.Title, &p.Description, &p.Location, &durs, &hours, &p.TZ,
		&p.Notice, &p.Horizon, &p.BufBefore, &p.BufAfter, &p.Step, &p.MaxPerDay, &free, &p.Notify, &p.Enabled, &p.Created); err != nil {
		return nil, err
	}
	p.Durations, _ = parseDurations(durs)
	var h []string
	json.Unmarshal([]byte(hours), &h)
	copy(p.Hours[:], h)
	json.Unmarshal([]byte(free), &p.FreeCals)
	return &p, nil
}

func (s *Server) bookingPages(where string, args ...any) ([]*bookingPage, error) {
	rows, err := s.db.Query(`SELECT `+bookingCols+` FROM booking_pages WHERE `+where+` ORDER BY title COLLATE NOCASE, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*bookingPage
	for rows.Next() {
		p, err := scanBookingPage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Server) bookingPage(where string, args ...any) *bookingPage {
	p, err := scanBookingPage(s.db.QueryRow(`SELECT `+bookingCols+` FROM booking_pages WHERE `+where, args...))
	if err != nil {
		return nil
	}
	return p
}

func (s *Server) saveBookingPage(p *bookingPage) error {
	hours, _ := json.Marshal(p.Hours[:])
	free, _ := json.Marshal(append([]string{}, p.FreeCals...))
	durs := make([]string, len(p.Durations))
	for i, d := range p.Durations {
		durs[i] = strconv.Itoa(d)
	}
	args := []any{p.CollectionID, p.Slug, p.Title, p.Description, p.Location, strings.Join(durs, ","), string(hours), p.TZ,
		p.Notice, p.Horizon, p.BufBefore, p.BufAfter, p.Step, p.MaxPerDay, string(free), p.Notify, p.Enabled}
	if p.ID == 0 {
		p.Created = time.Now().Unix()
		res, err := s.db.Exec(`INSERT INTO booking_pages(collection_id, slug, title, description, location, durations, hours, tz, notice, horizon,
buf_before, buf_after, step, max_per_day, free_cals, notify, enabled, user_id, created) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			append(args, p.UserID, p.Created)...)
		if err != nil {
			return err
		}
		p.ID, _ = res.LastInsertId()
		return nil
	}
	_, err := s.db.Exec(`UPDATE booking_pages SET collection_id=?, slug=?, title=?, description=?, location=?, durations=?, hours=?, tz=?,
notice=?, horizon=?, buf_before=?, buf_after=?, step=?, max_per_day=?, free_cals=?, notify=?, enabled=? WHERE id=? AND user_id=?`,
		append(args, p.ID, p.UserID)...)
	return err
}

// --- parsing the settings ---

func parseDurations(v string) ([]int, error) {
	var out []int
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		f = strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(f), "min"), "m")
		n, err := strconv.Atoi(f)
		if err != nil || n < 5 || n > 12*60 {
			return nil, fmt.Errorf("%q is not a length in minutes (5 to 720)", f)
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("please enter at least one length in minutes, e.g. 30")
	}
	if len(out) > 8 {
		return nil, errors.New("at most 8 lengths")
	}
	sort.Ints(out)
	return out, nil
}

// parseClock reads "9", "9:30", "09:30" or "17.15" as minutes after midnight.
func parseClock(v string) (int, bool) {
	v = strings.TrimSpace(v)
	h, m := v, "0"
	if i := strings.IndexAny(v, ":."); i >= 0 {
		h, m = v[:i], v[i+1:]
	}
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if err1 != nil || err2 != nil || hh < 0 || mm < 0 || mm > 59 || hh > 24 || (hh == 24 && mm > 0) {
		return 0, false
	}
	return hh*60 + mm, true
}

// parseRanges reads "09:00-12:00, 13:00-17:00" (empty = not available).
func parseRanges(v string) ([][2]int, error) {
	var out [][2]int
	for _, part := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ';' }) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		a, b, ok := strings.Cut(strings.NewReplacer("–", "-", "—", "-", " to ", "-").Replace(part), "-")
		from, ok1 := parseClock(a)
		to, ok2 := parseClock(b)
		if !ok || !ok1 || !ok2 || to <= from {
			return nil, fmt.Errorf("%q is not a time range like 09:00-17:00", part)
		}
		out = append(out, [2]int{from, to})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out, nil
}

func fmtRanges(rs [][2]int) string {
	parts := make([]string, len(rs))
	for i, r := range rs {
		parts[i] = fmt.Sprintf("%02d:%02d-%02d:%02d", r[0]/60, r[0]%60, r[1]/60, r[1]%60)
	}
	return strings.Join(parts, ", ")
}

var bookSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}[a-z0-9]$`)

// freeBookingSlug derives an unused link name from base.
func (s *Server) freeBookingSlug(base string, except int64) string {
	base = strings.Trim(slugRe.ReplaceAllString(strings.ToLower(base), "-"), "-")
	if len(base) > 50 {
		base = strings.Trim(base[:50], "-")
	}
	if len(base) < 3 {
		base = "book-" + randHex(3)
	}
	slug := base
	for i := 2; ; i++ {
		var id int64
		if s.db.QueryRow(`SELECT id FROM booking_pages WHERE slug=?`, slug).Scan(&id) != nil || id == except {
			if slug != "cancel" {
				return slug
			}
		}
		slug = fmt.Sprintf("%s-%d", base, i)
	}
}

// --- free times ---

func (p *bookingPage) loc() *time.Location {
	if loc, err := time.LoadLocation(p.TZ); err == nil {
		return loc
	}
	return time.UTC
}

type span struct{ start, end time.Time }

// busyTimes returns the busy spans of owner in [from, to): events of the
// calendars checked for conflicts that are not free (TRANSP), cancelled or
// declined.
func (s *Server) busyTimes(owner *User, p *bookingPage, from, to time.Time) []span {
	cols, _ := s.listCollections(owner, kindCal)
	var check []*collection
	for _, c := range cols {
		if c.ID == p.CollectionID || (hasEvents(c) && !slices.Contains(p.FreeCals, c.URI)) {
			check = append(check, c)
		}
	}
	mine := s.myAddresses(owner)
	loc := p.loc()
	var out []span
	for _, in := range s.calInstances(check, from.Add(-24*time.Hour), to.Add(24*time.Hour), loc) {
		if eventStatus(in.ev) == "CANCELLED" || strings.EqualFold(strings.TrimSpace(in.ev.text("TRANSP")), "TRANSPARENT") {
			continue
		}
		if guest, answer := inviteStatus(in.ev, mine); guest && answer == "DECLINED" {
			continue
		}
		end := in.end
		if !end.After(in.start) {
			if !in.allDay {
				continue
			}
			end = in.start.AddDate(0, 0, 1)
		}
		out = append(out, span{in.start, end})
	}
	return out
}

// bookedPerDay counts the live bookings of the page per day (in the page's
// time zone) from from on.
func (s *Server) bookedPerDay(p *bookingPage, from time.Time) map[string]int {
	out := map[string]int{}
	if p.MaxPerDay <= 0 {
		return out
	}
	rows, err := s.db.Query(`SELECT b.start FROM booking_bookings b JOIN objects o ON o.collection_id=b.collection_id AND o.uri=b.object_uri
WHERE b.page_id=? AND b.cancelled=0 AND b.start>=?`, p.ID, from.Add(-24*time.Hour).Unix())
	if err != nil {
		return out
	}
	defer rows.Close()
	loc := p.loc()
	for rows.Next() {
		var t int64
		rows.Scan(&t)
		out[time.Unix(t, 0).In(loc).Format("2006-01-02")]++
	}
	return out
}

// bookingSlots returns the start times of free slots of dur minutes in
// [from, to).
func (s *Server) bookingSlots(owner *User, p *bookingPage, dur int, from, to time.Time) []time.Time {
	now := time.Now()
	earliest := now.Add(time.Duration(p.Notice) * time.Minute)
	latest := now.AddDate(0, 0, p.Horizon)
	if from.Before(earliest) {
		from = earliest
	}
	if to.After(latest) {
		to = latest
	}
	if !from.Before(to) {
		return nil
	}
	step := p.Step
	if step <= 0 {
		step = dur
	}
	loc := p.loc()
	busy := s.busyTimes(owner, p, from, to)
	perDay := s.bookedPerDay(p, from)
	var out []time.Time
	f := from.In(loc)
	for day := time.Date(f.Year(), f.Month(), f.Day(), 0, 0, 0, 0, loc); day.Before(to); day = day.AddDate(0, 0, 1) {
		if p.MaxPerDay > 0 && perDay[day.Format("2006-01-02")] >= p.MaxPerDay {
			continue
		}
		ranges, _ := parseRanges(p.Hours[day.Weekday()])
		for _, r := range ranges {
			end := day.Add(time.Duration(r[1]) * time.Minute)
			// Clock times, so days with a DST change keep their hours.
			for m := r[0]; m+dur <= r[1]; m += step {
				t := time.Date(day.Year(), day.Month(), day.Day(), m/60, m%60, 0, 0, loc)
				tEnd := t.Add(time.Duration(dur) * time.Minute)
				if tEnd.After(end) || t.Before(from) || !t.Before(to) {
					continue
				}
				a, b := t.Add(-time.Duration(p.BufBefore)*time.Minute), tEnd.Add(time.Duration(p.BufAfter)*time.Minute)
				free := true
				for _, x := range busy {
					if x.start.Before(b) && x.end.After(a) {
						free = false
						break
					}
				}
				if free {
					out = append(out, t)
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return slices.CompactFunc(out, func(a, b time.Time) bool { return a.Equal(b) })
}

// --- booking ---

var errSlotTaken = errors.New("this time was just taken; please choose another one")

type bookingRequest struct {
	Start              time.Time
	Dur                int
	Name, Email, Notes string
}

// book stores a booking: the event (with the visitor as guest when the
// owner has an address to invite from) and the cancel token.
func (s *Server) book(r *http.Request, p *bookingPage, owner *User, req bookingRequest) (string, error) {
	cols, _ := s.ownCollections(owner, kindCal)
	var col *collection
	for _, c := range cols {
		if c.ID == p.CollectionID {
			col = c
		}
	}
	if col == nil {
		return "", errors.New("this booking page is not available")
	}
	s.bookings.mu.Lock()
	defer s.bookings.mu.Unlock()
	if !slices.ContainsFunc(s.bookingSlots(owner, p, req.Dur, req.Start, req.Start.Add(time.Second)), req.Start.Equal) {
		return "", errSlotTaken
	}
	token := randHex(24)
	cancelURL := s.linkBase(r) + bookURL + "cancel/" + token
	loc := p.loc()
	end := req.Start.Add(time.Duration(req.Dur) * time.Minute)

	now := time.Now().UTC().Format("20060102T150405Z")
	uid := newUID()
	ev := &vnode{Name: "VEVENT", Props: []*vline{newVLine("UID", uid), newVLine("CREATED", now), newVLine("DTSTAMP", now)}}
	cal := &vnode{Name: "VCALENDAR", Props: []*vline{newVLine("VERSION", "2.0"), newVLine("PRODID", "-//Talanor//Booking//EN"), newVLine("CALSCALE", "GREGORIAN")},
		Children: []*vnode{ev}}
	ev.setText("SUMMARY", p.Title+" with "+req.Name)
	ev.setText("LOCATION", p.Location)
	desc := ""
	if req.Notes != "" {
		desc = req.Notes + "\n\n"
	}
	desc += "Booked through “" + p.Title + "” by " + req.Name + " <" + req.Email + ">.\nTo cancel: " + cancelURL
	ev.setText("DESCRIPTION", desc)
	if loc == time.UTC {
		ev.setProp("DTSTART", newVLine("DTSTART", req.Start.UTC().Format("20060102T150405Z")))
		ev.setProp("DTEND", newVLine("DTEND", end.UTC().Format("20060102T150405Z")))
	} else {
		tz := vparam{"TZID", []string{loc.String()}}
		ev.setProp("DTSTART", newVLine("DTSTART", req.Start.In(loc).Format("20060102T150405"), tz))
		ev.setProp("DTEND", newVLine("DTEND", end.In(loc).Format("20060102T150405"), tz))
		ensureVTimezone(cal, loc, req.Start.In(loc).Year())
	}
	invited := false
	if len(s.myAddresses(owner)) > 0 {
		name := strings.Map(func(r rune) rune {
			if strings.ContainsRune(",;<>\"\r\n", r) {
				return ' '
			}
			return r
		}, req.Name)
		if err := s.applyGuests(owner, ev, strings.Join(strings.Fields(name), " ")+" <"+req.Email+">"); err != nil {
			return "", err
		}
		invited = s.schedulingOn()
	}
	uri := s.freeObjectURI(col, uid, ".ics")
	if err := s.storeScheduled(owner, "", cal.String(), func(data string) error { return s.storeObject(col, uri, data, true) }); err != nil {
		return "", err
	}
	if _, err := s.db.Exec(`INSERT INTO booking_bookings(page_id, collection_id, object_uri, token_hash, start, end, name, email, notes, created)
VALUES(?,?,?,?,?,?,?,?,?,?)`, p.ID, col.ID, uri, sha256Hex(token), req.Start.Unix(), end.Unix(), req.Name, req.Email, req.Notes, time.Now().Unix()); err != nil {
		return "", err
	}

	when := req.Start.In(loc).Format("Monday, 2 January 2006, 15:04") + " (" + loc.String() + ")"
	if s.smtp().enabled() {
		if p.Notify {
			if to := s.notifyAddress(owner); to != "" {
				body := req.Name + " <" + req.Email + "> booked “" + p.Title + "”:\n\n" + when + ", " + strconv.Itoa(req.Dur) + " minutes\n"
				if req.Notes != "" {
					body += "\n" + req.Notes + "\n"
				}
				body += "\nThe event is in your calendar " + col.DisplayName + ".\n"
				go s.logMailErr(s.sendMail(to, "New booking: "+p.Title+" with "+req.Name, body))
			}
		}
		if !invited {
			body := "Hello " + req.Name + ",\n\nyour booking of “" + p.Title + "” with " + owner.DisplayName + " is confirmed:\n\n" + when + ", " +
				strconv.Itoa(req.Dur) + " minutes\n"
			if p.Location != "" {
				body += p.Location + "\n"
			}
			body += "\nTo cancel: " + cancelURL + "\n"
			go s.logMailErr(s.sendMail(req.Email, "Booked: "+p.Title+" with "+owner.DisplayName, body))
		}
	}
	return token, nil
}

func (s *Server) logMailErr(err error) {
	if err != nil {
		s.log.Printf("booking: email: %v", err)
	}
}

// notifyAddress is where u gets notices: the account's email address, else
// the first scheduling address.
func (s *Server) notifyAddress(u *User) string {
	if u.Email != "" {
		return u.Email
	}
	if a := s.myAddresses(u); len(a) > 0 {
		return a[0]
	}
	return ""
}

type booking struct {
	ID, PageID, CollectionID int64
	URI                      string
	Start, End               time.Time
	Name, Email, Notes       string
	Cancelled                bool
}

func (s *Server) bookingByToken(token string) *booking {
	var b booking
	var st, en int64
	if s.db.QueryRow(`SELECT id, page_id, collection_id, object_uri, start, end, name, email, notes, cancelled FROM booking_bookings WHERE token_hash=?`,
		sha256Hex(token)).Scan(&b.ID, &b.PageID, &b.CollectionID, &b.URI, &st, &en, &b.Name, &b.Email, &b.Notes, &b.Cancelled) != nil {
		return nil
	}
	b.Start, b.End = time.Unix(st, 0), time.Unix(en, 0)
	return &b
}

// upcomingBookings lists the live bookings of a page from now on.
func (s *Server) upcomingBookings(p *bookingPage, owner *User) []booking {
	rows, err := s.db.Query(`SELECT b.id, b.object_uri, b.start, b.end, b.name, b.email, b.notes FROM booking_bookings b
JOIN objects o ON o.collection_id=b.collection_id AND o.uri=b.object_uri
WHERE b.page_id=? AND b.cancelled=0 AND b.end>=? ORDER BY b.start LIMIT 50`, p.ID, time.Now().Unix())
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []booking
	for rows.Next() {
		var b booking
		var st, en int64
		rows.Scan(&b.ID, &b.URI, &st, &en, &b.Name, &b.Email, &b.Notes)
		b.Start, b.End = time.Unix(st, 0), time.Unix(en, 0)
		out = append(out, b)
	}
	return out
}

// --- public pages ---

var bookTmpl = template.Must(template.Must(webTmpl.Clone()).Parse(`
{{define "book-head"}}<style>
.bk{max-width:760px;margin:0 auto}
.bk h1{margin-bottom:4px}
.bk .who{color:var(--muted);margin:0 0 8px}
.bk .desc{white-space:pre-wrap}
.bk-days{display:grid;grid-template-columns:repeat(auto-fill,minmax(150px,1fr));gap:14px;margin-top:12px}
.bk-day h3{font-size:14px;margin:0 0 6px;font-weight:600}
.bk-day .none{color:var(--muted);font-size:13px}
.slot{display:block;text-align:center;padding:7px 4px;margin:0 0 6px;border:1px solid var(--c);color:var(--link);border-radius:8px;text-decoration:none;font-size:14px;font-weight:600}
.slot:hover{background:var(--c);color:var(--on-c)}
.bk-nav{display:flex;gap:8px;align-items:center;flex-wrap:wrap;margin-top:6px}
.bk-nav .grow{flex:1}
.bk .when{font-size:17px;font-weight:600;margin:6px 0 2px}
.hp{position:absolute;left:-10000px;width:1px;height:1px;overflow:hidden}
.bk-foot{text-align:center;color:var(--muted);font-size:12px;margin:24px 0 8px}
</style>{{end}}

{{define "book"}}{{template "top" .}}<div class="bk">
<div class="card"><p class="who">{{.Owner}}</p><h1>{{.P.Title}}</h1>
{{if .P.Description}}<p class="desc">{{.P.Description}}</p>{{end}}
{{if .P.Location}}<p class="muted">📍 {{.P.Location}}</p>{{end}}
{{if gt (len .Durs) 1}}<div class="chips" role="group" aria-label="Length">{{range .Durs}}<a class="chip{{if .On}} on{{end}}" href="{{.Href}}">{{.Label}}</a>{{end}}</div>
{{else}}<p class="muted">{{.DurLabel}}</p>{{end}}
</div>
{{if .Slot}}<div class="card"><a href="{{.Back}}" class="muted">← Other times</a>
<p class="when">{{.SlotLabel}}</p><p class="muted">{{.DurLabel}} · times in {{.TZ}}</p>
<form method="post" class="stack" action="{{.Action}}" style="max-width:440px">
<input type="hidden" name="start" value="{{.Slot}}"><input type="hidden" name="d" value="{{.Dur}}"><input type="hidden" name="tz" value="{{.TZ}}">
<label>Your name<input type="text" name="name" value="{{.Name}}" required maxlength="100" autocomplete="name"></label>
<label>Email<input type="email" name="email" value="{{.Email}}" required maxlength="254" autocomplete="email"></label>
<label>Anything to prepare? (optional)<textarea name="notes" rows="3" maxlength="2000">{{.Notes}}</textarea></label>
<label class="hp" aria-hidden="true">Leave empty<input type="text" name="website" tabindex="-1" autocomplete="off"></label>
<button class="btn">Book</button></form></div>
{{else}}<div class="card">
<div class="bk-nav"><b class="grow">{{.Range}}</b>
{{if .Prev}}<a class="btn light small" href="{{.Prev}}">‹ Earlier</a>{{end}}{{if .Next}}<a class="btn light small" href="{{.Next}}">Later ›</a>{{end}}</div>
<div class="bk-days">{{range .Days}}<div class="bk-day"><h3>{{.Label}}</h3>{{range .Slots}}<a class="slot" href="{{.Href}}">{{.Label}}</a>{{else}}<span class="none">–</span>{{end}}</div>{{end}}</div>
{{if not .Any}}<p class="muted">No free times in these days.{{if .Next}} <a href="{{.Next}}">Look later</a>.{{end}}</p>{{end}}
<form class="row" method="get" action="{{.Action}}" style="margin-top:16px"><input type="hidden" name="d" value="{{.Dur}}">
<span class="muted">Times in</span><input type="text" name="tz" id="tz" value="{{.TZ}}" style="flex:1;max-width:260px" aria-label="Time zone"><button class="btn small light">Change</button></form>
</div>
{{if .AutoTZ}}<script>try{var z=Intl.DateTimeFormat().resolvedOptions().timeZone;if(z&&z!=={{.TZ}}){var u=new URL(location.href);u.searchParams.set('tz',z);location.replace(u)}}catch(e){}</script>{{end}}
{{end}}</div><p class="bk-foot">Made with Talanor</p>{{template "bottom" .}}{{end}}

{{define "booked"}}{{template "top" .}}<div class="bk"><div class="card">
{{if .Cancelled}}<h1>Cancelled</h1><p>The appointment “{{.P.Title}}” with {{.Owner}} on {{.SlotLabel}} is cancelled.</p>
{{if .Book}}<p><a class="btn light" href="{{.Book}}">Book another time</a></p>{{end}}
{{else}}<h1>{{if .Fresh}}You're booked{{else}}Your appointment{{end}}</h1>
<p class="when">{{.SlotLabel}}</p><p class="muted">{{.DurLabel}} · {{.TZ}}</p>
<p>{{.P.Title}} with <b>{{.Owner}}</b>{{if .P.Location}} · {{.P.Location}}{{end}}</p>
{{if .Fresh}}<p class="muted">{{if .Invited}}An invitation is on its way to {{.Email}}.{{else if .Mailed}}A confirmation is on its way to {{.Email}}.{{end}}
Keep this page's address to cancel later.</p>{{end}}
<div class="row"><a class="btn light" href="{{.ICS}}">Add to calendar (.ics)</a>
{{if .CanCancel}}<form method="post" action="{{.Action}}" onsubmit="return confirm('Cancel this appointment?')"><button class="btn danger" name="cancel" value="1">Cancel appointment</button></form>{{end}}</div>
{{end}}</div></div><p class="bk-foot">Made with Talanor</p>{{template "bottom" .}}{{end}}
`))

type bookLink struct {
	Label, Href string
	On          bool
}

type bookDay struct {
	Label string
	Slots []bookLink
}

type bookView struct {
	webPage
	P                                  *bookingPage
	Owner, TZ, DurLabel, Action, Range string
	Durs                               []bookLink
	Dur                                int
	Days                               []bookDay
	Prev, Next                         string
	Any, AutoTZ                        bool
	// Chosen slot
	Slot, SlotLabel, Back  string
	Name, Email, Notes     string
	Fresh, Invited, Mailed bool
	Cancelled, CanCancel   bool
	ICS, Book              string
}

func durLabel(m int) string {
	switch {
	case m%60 == 0 && m >= 60:
		if m == 60 {
			return "1 hour"
		}
		return strconv.Itoa(m/60) + " hours"
	case m > 60:
		return fmt.Sprintf("%d h %d min", m/60, m%60)
	}
	return strconv.Itoa(m) + " min"
}

func (s *Server) renderBook(w http.ResponseWriter, status int, name string, v bookView) {
	v.Server, v.Prefix = s.name(), s.prefix
	v.Head = template.HTML("")
	var b strings.Builder
	bookTmpl.ExecuteTemplate(&b, "book-head", nil)
	v.Head = template.HTML(b.String())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	if err := bookTmpl.ExecuteTemplate(w, name, v); err != nil {
		s.log.Printf("template %s: %v", name, err)
	}
}

// handleBook serves /index.php/book/<link> and /index.php/book/cancel/<token>.
func (s *Server) handleBook(w http.ResponseWriter, r *http.Request, rest string) {
	if tok, ok := strings.CutPrefix(rest, "cancel/"); ok {
		s.handleBookingCancel(w, r, tok)
		return
	}
	p := s.bookingPage(`slug=? AND enabled=1`, strings.TrimSuffix(rest, "/"))
	var owner *User
	if p != nil {
		owner, _ = s.userByID(p.UserID)
	}
	if p == nil || owner == nil || owner.Limited {
		s.renderBook(w, http.StatusNotFound, "page", bookView{webPage: webPage{Title: "Not found", Body: `<div class="card"><h1>Not found</h1><p>This booking page does not exist (anymore).</p></div>`}})
		return
	}
	q := r.URL.Query()
	if r.Method == http.MethodPost {
		r.ParseForm()
		q = r.PostForm
	}
	v := bookView{webPage: webPage{Title: p.Title, Msg: q.Get("msg")}, P: p, Owner: owner.DisplayName, Action: s.prefix + bookURL + p.Slug}
	v.TZ = strings.TrimSpace(q.Get("tz"))
	view, err := time.LoadLocation(v.TZ)
	if v.TZ == "" || err != nil || v.TZ == "Local" {
		v.AutoTZ = v.TZ == ""
		view, v.TZ = p.loc(), p.loc().String()
	}
	v.Dur = p.Durations[0]
	if d, err := strconv.Atoi(q.Get("d")); err == nil && slices.Contains(p.Durations, d) {
		v.Dur = d
	}
	v.DurLabel = durLabel(v.Dur)
	link := func(extra url.Values) string {
		x := url.Values{"d": {strconv.Itoa(v.Dur)}, "tz": {v.TZ}}
		for k, vv := range extra {
			x[k] = vv
		}
		return v.Action + "?" + x.Encode()
	}
	for _, d := range p.Durations {
		v.Durs = append(v.Durs, bookLink{Label: durLabel(d), On: d == v.Dur, Href: v.Action + "?" + url.Values{"d": {strconv.Itoa(d)}, "tz": {v.TZ}}.Encode()})
	}

	if st, err := strconv.ParseInt(q.Get("start"), 10, 64); err == nil {
		start := time.Unix(st, 0)
		v.Slot, v.SlotLabel = strconv.FormatInt(st, 10), start.In(view).Format("Monday, 2 January 2006, 15:04")
		v.Back = link(url.Values{"date": {start.In(view).Format("2006-01-02")}})
		if r.Method == http.MethodPost {
			v.Name = strings.TrimSpace(q.Get("name"))
			v.Email = strings.ToLower(strings.TrimSpace(q.Get("email")))
			v.Notes = strings.TrimSpace(q.Get("notes"))
			ip := "ip:" + s.clientIP(r).String()
			pk := "page:" + strconv.FormatInt(p.ID, 10)
			switch {
			case q.Get("website") != "":
				err = errors.New("please try again")
			case v.Name == "" || len(v.Name) > 100:
				err = errors.New("please enter your name")
			case !bookerEmail(v.Email):
				err = errors.New("please enter a valid email address")
			case len(v.Notes) > 2000:
				err = errors.New("the note is too long")
			case s.bookings.limiter.score(ip) >= bookPerClient || s.bookings.limiter.score(pk) >= bookPerPage:
				err = errors.New("too many bookings at once; please try again later")
			}
			if err == nil {
				var token string
				token, err = s.book(r, p, owner, bookingRequest{Start: start, Dur: v.Dur, Name: v.Name, Email: v.Email, Notes: v.Notes})
				if err == nil {
					s.bookings.limiter.add(ip, 1)
					s.bookings.limiter.add(pk, 1)
					http.Redirect(w, r, s.prefix+bookURL+"cancel/"+token+"?new=1&tz="+url.QueryEscape(v.TZ), http.StatusSeeOther)
					return
				}
				if errors.Is(err, errSlotTaken) {
					http.Redirect(w, r, link(url.Values{"date": {start.In(view).Format("2006-01-02")}, "msg": {err.Error()}}), http.StatusSeeOther)
					return
				}
			}
			v.Err = err.Error()
			s.renderBook(w, http.StatusBadRequest, "book", v)
			return
		}
		if !slices.ContainsFunc(s.bookingSlots(owner, p, v.Dur, start, start.Add(time.Second)), start.Equal) {
			http.Redirect(w, r, link(url.Values{"date": {start.In(view).Format("2006-01-02")}, "msg": {"This time is no longer free; please choose another one."}}), http.StatusSeeOther)
			return
		}
		s.renderBook(w, http.StatusOK, "book", v)
		return
	}

	// A week of days in the visitor's time zone.
	now := time.Now().In(view)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, view)
	first := today
	explicit := false
	if d, err := time.ParseInLocation("2006-01-02", q.Get("date"), view); err == nil && !d.Before(today) {
		first, explicit = d, true
	}
	lastDay := today.AddDate(0, 0, p.Horizon+1)
	var slots []time.Time
	for {
		slots = s.bookingSlots(owner, p, v.Dur, first, first.AddDate(0, 0, 7))
		if len(slots) > 0 || explicit || !first.AddDate(0, 0, 7).Before(lastDay) {
			break
		}
		first = first.AddDate(0, 0, 7) // show the first week with free times
	}
	end := first.AddDate(0, 0, 7)
	v.Range = first.Format("2 Jan") + " – " + end.AddDate(0, 0, -1).Format("2 Jan 2006")
	if first.After(today) {
		prev := first.AddDate(0, 0, -7)
		if prev.Before(today) {
			prev = today
		}
		v.Prev = link(url.Values{"date": {prev.Format("2006-01-02")}})
	}
	if end.Before(lastDay) {
		v.Next = link(url.Values{"date": {end.Format("2006-01-02")}})
	}
	for d := first; d.Before(end); d = d.AddDate(0, 0, 1) {
		day := bookDay{Label: d.Format("Mon, 2 Jan")}
		for _, t := range slots {
			if sameDay(t.In(view), d) {
				day.Slots = append(day.Slots, bookLink{Label: t.In(view).Format("15:04"), Href: link(url.Values{"start": {strconv.FormatInt(t.Unix(), 10)}})})
				v.Any = true
			}
		}
		v.Days = append(v.Days, day)
	}
	s.renderBook(w, http.StatusOK, "book", v)
}

func bookerEmail(a string) bool {
	at := strings.LastIndexByte(a, '@')
	return len(a) <= 254 && at > 0 && at < len(a)-3 && strings.Contains(a[at:], ".") && !strings.ContainsAny(a, " ,;<>\"()[]\\\r\n\t")
}

// handleBookingCancel shows a booking to the visitor (the secret link) and
// cancels it.
func (s *Server) handleBookingCancel(w http.ResponseWriter, r *http.Request, token string) {
	b := s.bookingByToken(token)
	var p *bookingPage
	var owner *User
	if b != nil {
		p = s.bookingPage(`id=?`, b.PageID)
	}
	if p != nil {
		owner, _ = s.userByID(p.UserID)
	}
	if b == nil || p == nil || owner == nil {
		s.renderBook(w, http.StatusNotFound, "page", bookView{webPage: webPage{Title: "Not found", Body: `<div class="card"><h1>Not found</h1><p>This appointment does not exist (anymore).</p></div>`}})
		return
	}
	var col *collection
	if cols, _ := s.ownCollections(owner, kindCal); cols != nil {
		for _, c := range cols {
			if c.ID == b.CollectionID {
				col = c
			}
		}
	}
	var o *pimObject
	if col != nil {
		o, _ = s.getObject(col, b.URI)
	}
	view, err := time.LoadLocation(r.FormValue("tz"))
	if err != nil || r.FormValue("tz") == "" {
		view = p.loc()
	}
	self := s.prefix + bookURL + "cancel/" + token
	if r.URL.Query().Get("ics") != "" && o != nil {
		w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="appointment.ics"`)
		w.Write([]byte(o.Data))
		return
	}
	if r.Method == http.MethodPost && r.FormValue("cancel") != "" && o != nil && !b.Cancelled && b.Start.After(time.Now()) {
		err := s.storeScheduled(owner, o.Data, "", func(string) error { return s.deleteObject(col, o.URI) })
		if err == nil {
			s.db.Exec(`UPDATE booking_bookings SET cancelled=1 WHERE id=?`, b.ID)
			if p.Notify && s.smtp().enabled() {
				if to := s.notifyAddress(owner); to != "" {
					go s.logMailErr(s.sendMail(to, "Cancelled: "+p.Title+" with "+b.Name,
						b.Name+" <"+b.Email+"> cancelled “"+p.Title+"” on "+b.Start.In(p.loc()).Format("Monday, 2 January 2006, 15:04")+
							" ("+p.TZ+"). The event was removed from your calendar.\n"))
				}
			}
			http.Redirect(w, r, self+"?tz="+url.QueryEscape(view.String()), http.StatusSeeOther)
			return
		}
		s.log.Printf("booking: cancel: %v", err)
	}
	v := bookView{webPage: webPage{Title: p.Title}, P: p, Owner: owner.DisplayName, TZ: view.String(), Action: self + "?tz=" + url.QueryEscape(view.String()),
		SlotLabel: b.Start.In(view).Format("Monday, 2 January 2006, 15:04"), DurLabel: durLabel(int(b.End.Sub(b.Start).Minutes())),
		Email: b.Email, Fresh: r.URL.Query().Get("new") != "", ICS: self + "?ics=1",
		Cancelled: b.Cancelled || o == nil, CanCancel: b.Start.After(time.Now())}
	v.Invited = s.schedulingOn() && len(s.myAddresses(owner)) > 0
	v.Mailed = !v.Invited && s.smtp().enabled()
	if p.Enabled {
		v.Book = s.prefix + bookURL + p.Slug
	}
	s.renderBook(w, http.StatusOK, "booked", v)
}

// --- settings (on the calendar's settings page) ---

// bookingFromForm reads the booking page form into p.
func (s *Server) bookingFromForm(owner *User, p *bookingPage, r *http.Request) error {
	p.Title = strings.TrimSpace(r.FormValue("title"))
	if p.Title == "" {
		return errors.New("please enter a title")
	}
	if len(p.Title) > 120 {
		return errors.New("the title is too long")
	}
	p.Description = strings.TrimSpace(r.FormValue("description"))
	p.Location = strings.TrimSpace(r.FormValue("location"))
	var err error
	if p.Durations, err = parseDurations(r.FormValue("durations")); err != nil {
		return err
	}
	any := false
	for d := range 7 {
		rs, err := parseRanges(r.FormValue("hours" + strconv.Itoa(d)))
		if err != nil {
			return fmt.Errorf("%s: %v", time.Weekday(d), err)
		}
		p.Hours[d] = fmtRanges(rs)
		any = any || len(rs) > 0
	}
	if !any {
		return errors.New("please enter the hours you are available on at least one day")
	}
	num := func(name string, def, lo, hi int, label string) (int, error) {
		v := strings.TrimSpace(r.FormValue(name))
		if v == "" {
			return def, nil
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < lo || n > hi {
			return 0, fmt.Errorf("%s: please enter a number from %d to %d", label, lo, hi)
		}
		return n, nil
	}
	var notice int
	if notice, err = num("notice", 4, 0, 24*90, "Minimum notice"); err != nil {
		return err
	}
	p.Notice = notice * 60
	if p.Horizon, err = num("horizon", 60, 1, 730, "Bookable ahead"); err != nil {
		return err
	}
	if p.BufBefore, err = num("buf_before", 0, 0, 240, "Buffer before"); err != nil {
		return err
	}
	if p.BufAfter, err = num("buf_after", 0, 0, 240, "Buffer after"); err != nil {
		return err
	}
	if p.Step, err = num("step", 0, 0, 720, "Start times every"); err != nil {
		return err
	}
	if p.Step != 0 && p.Step < 5 {
		return errors.New("start times: at least every 5 minutes")
	}
	if p.MaxPerDay, err = num("max_per_day", 0, 0, 100, "Bookings per day"); err != nil {
		return err
	}
	if tz := strings.TrimSpace(r.FormValue("tz")); validTZ(tz) {
		p.TZ = tz
	} else if tz != "" {
		return errors.New("unknown time zone (use a name like Europe/Berlin)")
	}
	if p.TZ == "" {
		loc, _ := s.webTZ(owner)
		p.TZ = loc.String()
	}
	// Calendars not checked for conflicts: those listed but not ticked.
	p.FreeCals = nil
	checked := r.Form["busy"]
	for _, c := range r.Form["cals"] {
		if !slices.Contains(checked, c) {
			p.FreeCals = append(p.FreeCals, c)
		}
	}
	p.Notify = r.FormValue("notify") != ""
	p.Enabled = r.FormValue("enabled") != ""
	slug := strings.ToLower(strings.TrimSpace(r.FormValue("slug")))
	switch {
	case slug == "":
		p.Slug = s.freeBookingSlug(owner.Username+"-"+p.Title, p.ID)
	case !bookSlugRe.MatchString(slug) || slug == "cancel":
		return errors.New("the link name may contain lower case letters, digits and dashes (3 to 64)")
	default:
		var id int64
		if s.db.QueryRow(`SELECT id FROM booking_pages WHERE slug=?`, slug).Scan(&id) == nil && id != p.ID {
			return errors.New("this link name is taken; please choose another one")
		}
		p.Slug = slug
	}
	return nil
}

func defaultBookingPage(owner *User, c *collection, tz string) *bookingPage {
	p := &bookingPage{UserID: owner.ID, CollectionID: c.ID, Title: "Meeting", Durations: []int{30}, TZ: tz,
		Notice: 240, Horizon: 60, Notify: true, Enabled: true}
	for d := time.Monday; d <= time.Friday; d++ {
		p.Hours[d] = "09:00-17:00"
	}
	return p
}

// deleteBookingPage removes a page; booked events stay in the calendar.
func (s *Server) deleteBookingPage(owner *User, id int64) error {
	res, err := s.db.Exec(`DELETE FROM booking_pages WHERE id=? AND user_id=?`, id, owner.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}
