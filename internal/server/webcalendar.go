package server

import (
	"errors"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Calendar web UI (/index.php/apps/calendar/): a month view, an event
// editor, calendar management and .ics import / export. Events are edited
// in place, so alarms, attendees and other properties set by other apps are
// kept.

const (
	calTZSetting     = "calendar.timezone"
	calHiddenSetting = "calendar.hidden"
	calURL           = "/index.php/apps/calendar/"
)

var calTmpl = template.Must(template.Must(webTmpl.Clone()).Parse(`
{{define "calendar"}}{{template "top" .}}
{{if not .TZSet}}<form id="tz-auto" method="post" action="{{.Prefix}}/index.php/apps/calendar/" hidden>
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="timezone"><input type="hidden" name="auto" value="1">
<input type="hidden" name="date" value="{{.Date}}"><input type="hidden" name="tz"></form>
<script>try{var z=Intl.DateTimeFormat().resolvedOptions().timeZone,f=document.getElementById('tz-auto');if(z&&!sessionStorage.getItem('tzauto')){sessionStorage.setItem('tzauto','1');f.tz.value=z;f.submit()}}catch(e){}</script>{{end}}
{{if .Invites}}<div class="card invites"><h2>Invitations</h2>
{{range .Invites}}<div class="inv-row"><a class="grow" href="{{.Href}}"><b>{{.Title}}</b> <span class="muted">{{.When}}{{if .Organizer}} · from {{.Organizer}}{{end}}</span></a>
<form method="post" action="{{$.Prefix}}/index.php/apps/calendar/" class="rsvp"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="rsvp"><input type="hidden" name="date" value="{{$.Date}}"><input type="hidden" name="col" value="{{.Col}}"><input type="hidden" name="uri" value="{{.URI}}">
<button class="btn small" name="status" value="ACCEPTED">Yes</button><button class="btn small light" name="status" value="TENTATIVE">Maybe</button><button class="btn small light" name="status" value="DECLINED">No</button></form></div>{{end}}
</div>{{end}}
<div class="card">
<div class="cal-nav">
<h1>{{.Month}}</h1>
<a class="btn light small" href="{{.Prev}}" title="Previous month">‹</a>
<a class="btn light small" href="{{.Today}}">Today</a>
<a class="btn light small" href="{{.Next}}" title="Next month">›</a>
{{if .CanAdd}}<a class="btn small" href="{{.NewHref}}">New event</a>{{end}}
</div>
<div class="cal-grid">
{{range .Weekdays}}<div class="wd">{{.}}</div>{{end}}
{{range .Days}}<div class="cal-day{{if not .InMonth}} out{{end}}{{if .Today}} today{{end}}">
<div class="num"><b>{{.Num}}</b>{{if $.CanAdd}}<a class="add" href="{{.NewHref}}" title="New event on {{.Label}}">+</a>{{end}}</div>
{{range .Events}}<a class="ev{{if .AllDay}} all{{end}}{{if .Invite}} inv{{end}}{{if .Cancelled}} cxl{{end}}" style="--ec:{{.Color}};--et:{{.TextColor}}" href="{{.Href}}" title="{{.Tip}}">{{if .Time}}<span class="t">{{.Time}}</span> {{end}}{{.Title}}</a>{{end}}
</div>{{end}}
</div>
<div class="agenda">
{{range .Days}}{{if and .InMonth .Events}}<div class="ag-day{{if .Today}} today{{end}}"><div class="ag-date">{{.Label}}</div>
{{range .Events}}<a class="ag-ev{{if .Invite}} inv{{end}}{{if .Cancelled}} cxl{{end}}" href="{{.Href}}"><span class="swatch" style="--ec:{{.Color}}"></span><span class="ag-t">{{if .AllDay}}All day{{else}}{{.Range}}{{end}}</span> <b>{{.Title}}</b>{{if .Location}} <span class="muted">· {{.Location}}</span>{{end}}</a>{{end}}
</div>{{end}}{{else}}{{end}}
{{if not .HasEvents}}<p class="muted">No events this month.</p>{{end}}
</div>
</div>

<div class="card"><h2>Calendars</h2>
<table>
{{range $cal := .Cals}}<tr id="cal-{{.URI}}"><td style="width:1%;vertical-align:top;padding-top:10px"><form method="post" action="{{$.Prefix}}/index.php/apps/calendar/"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="toggle"><input type="hidden" name="col" value="{{.URI}}"><input type="hidden" name="date" value="{{$.Date}}">
<button class="vis{{if .Hidden}} off{{end}}" style="--ec:{{.Color}}" title="{{if .Hidden}}Show{{else}}Hide{{end}} in the month view" aria-label="{{if .Hidden}}Show{{else}}Hide{{end}} {{.Name}}"></button></form></td>
<td class="n"><b>{{.Name}}</b> <span class="muted">{{.Count}} item{{if ne .Count 1}}s{{end}}{{if not .Events}} · tasks only{{end}}</span>
{{if .Owner}}<span class="badge">shared by {{.Owner}}{{if .ReadOnly}} · read only{{end}}</span>{{else if .Shares}}<span class="badge">shared with {{len .Shares}}</span>{{end}}
<details><summary>Manage</summary><div style="margin-top:8px">
<form class="row" method="post" action="{{$.Prefix}}/index.php/apps/calendar/"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="col" value="{{.URI}}"><input type="hidden" name="date" value="{{$.Date}}"><input type="hidden" name="action" value="update">
<input type="text" name="name" value="{{.Name}}" required aria-label="Name"><input type="color" name="color" value="{{.Color}}" aria-label="Color"><button class="btn small light">Save</button></form>
{{if .Owner}}<p class="muted">Name and color are only changed for you.</p>{{end}}
{{if not .ReadOnly}}<form data-import class="row" method="post" enctype="multipart/form-data" action="{{$.Prefix}}/index.php/apps/calendar/import" style="margin-top:8px"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="col" value="{{.URI}}"><input type="hidden" name="date" value="{{$.Date}}">
<input type="file" name="file" accept=".ics,text/calendar" required><button class="btn small light">Import .ics</button></form>{{end}}
<div class="row" style="margin-top:8px"><a class="btn small light" href="{{.ExportHref}}">Export .ics</a>
{{if .Owner}}<form method="post" action="{{$.Prefix}}/index.php/apps/calendar/" onsubmit="return confirm('Remove {{.Name}} from your calendars? {{.Owner}} keeps it; you can be invited again.')"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="col" value="{{.URI}}"><input type="hidden" name="date" value="{{$.Date}}"><input type="hidden" name="action" value="delete"><button class="btn small danger">Remove from my calendars</button></form>
{{else}}<form method="post" action="{{$.Prefix}}/index.php/apps/calendar/" onsubmit="return confirm('Delete the calendar {{.Name}} with all its {{.Count}} items? Synced devices will remove it too{{if .Shares}}, also for the people it is shared with{{end}}.')"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="col" value="{{.URI}}"><input type="hidden" name="date" value="{{$.Date}}"><input type="hidden" name="action" value="delete"><button class="btn small danger">Delete</button></form>{{end}}</div>
{{if not .Owner}}<div class="share-box"><b>Sharing</b>
{{range .Shares}}<div class="row share-row"><span class="grow">{{.UserName}} <span class="muted">({{.User}})</span></span>
<form method="post" action="{{$.Prefix}}/index.php/apps/calendar/"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="col" value="{{$cal.URI}}"><input type="hidden" name="date" value="{{$.Date}}"><input type="hidden" name="action" value="share-access"><input type="hidden" name="share" value="{{.ID}}">
<select name="access" onchange="this.form.submit()" aria-label="Access for {{.User}}"><option value="read" {{if not .ReadWrite}}selected{{end}}>Can view</option><option value="write" {{if .ReadWrite}}selected{{end}}>Can edit</option></select><noscript><button class="btn small light">Change</button></noscript></form>
<form method="post" action="{{$.Prefix}}/index.php/apps/calendar/"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="col" value="{{$cal.URI}}"><input type="hidden" name="date" value="{{$.Date}}"><input type="hidden" name="action" value="unshare"><input type="hidden" name="share" value="{{.ID}}"><button class="btn small light">Unshare</button></form></div>
{{end}}
<form class="row" method="post" action="{{$.Prefix}}/index.php/apps/calendar/" style="margin-top:6px"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="col" value="{{.URI}}"><input type="hidden" name="date" value="{{$.Date}}"><input type="hidden" name="action" value="share">
<input type="text" name="user" list="cal-users" placeholder="User name" required autocapitalize="none" aria-label="Share with user" style="flex:1;min-width:140px">
<select name="access" aria-label="Access"><option value="read">Can view</option><option value="write">Can edit</option></select>
<button class="btn small">Share</button></form></div>{{end}}
<p class="muted">URL: <code>{{.DavURL}}</code></p>
</div></details></td></tr>{{else}}<tr><td class="muted">No calendars yet.</td></tr>{{end}}
</table>
<datalist id="cal-users">{{range .Users}}<option value="{{.Username}}">{{.DisplayName}}</option>{{end}}</datalist>
<details style="margin-top:12px"><summary>New calendar</summary>
<form class="stack" method="post" action="{{.Prefix}}/index.php/apps/calendar/" style="max-width:420px;margin-top:10px"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="create"><input type="hidden" name="date" value="{{.Date}}">
<label>Name<input type="text" name="name" required></label>
<label>Color <input type="color" name="color" value="#0082c9"></label>
<label>Name in the URL (optional)<input type="text" name="uri" placeholder="e.g. personal" autocapitalize="none"></label>
<p class="muted">Only needed to match a calendar of another server, so synced devices find it again.</p>
<button class="btn" type="submit">Create</button></form></details>
</div>

<div class="card" style="max-width:520px"><details><summary>Time zone: {{.TZ}}</summary>
<form class="row" method="post" action="{{.Prefix}}/index.php/apps/calendar/" style="margin-top:10px"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="timezone"><input type="hidden" name="date" value="{{.Date}}">
<input type="text" name="tz" id="tz" value="{{.TZ}}" placeholder="Europe/Berlin" style="flex:1" required>
<button type="button" class="btn small light" onclick="try{document.getElementById('tz').value=Intl.DateTimeFormat().resolvedOptions().timeZone}catch(e){}">This device</button>
<button class="btn small">Save</button></form>
<p class="muted">Events are shown and entered in this time zone.</p></details></div>
{{template "bottom" .}}{{end}}

{{define "event"}}{{template "top" .}}
<div class="card" style="max-width:640px">
<div class="crumbs"><a href="{{.Back}}">← Calendar</a></div>
<h1>{{if .IsNew}}New event{{else if .IsInvite}}Invitation{{else if .ReadOnly}}Event{{else}}Edit event{{end}}</h1>
{{if .CancelledNote}}<p class="notice-cxl">This event was cancelled{{if .IsInvite}} by the organizer{{end}}.</p>{{end}}
{{if .IsInvite}}<div class="invite-box"><p>Invitation from <b>{{.Organizer.Display}}</b>{{if .Organizer.Name}} <span class="muted">&lt;{{.Organizer.Email}}&gt;</span>{{end}}</p>
{{if not .CancelledNote}}{{if not .ReadOnly}}<form method="post" action="{{.Prefix}}/index.php/apps/calendar/" class="rsvp"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="rsvp"><input type="hidden" name="col" value="{{.F.Col}}"><input type="hidden" name="uri" value="{{.F.URI}}"><input type="hidden" name="date" value="{{.F.StartDate}}"><input type="hidden" name="back" value="{{.Prefix}}/index.php/apps/calendar/event?col={{.F.Col}}&amp;uri={{.F.URI}}">
<span class="muted">Going?</span>
<button class="btn small{{if ne .MyStatus "ACCEPTED"}} light{{end}}" name="status" value="ACCEPTED">Yes</button><button class="btn small{{if ne .MyStatus "TENTATIVE"}} light{{end}}" name="status" value="TENTATIVE">Maybe</button><button class="btn small{{if ne .MyStatus "DECLINED"}} light{{end}}" name="status" value="DECLINED">No</button></form>{{end}}{{end}}</div>{{end}}
{{if .ReadOnly}}<p class="muted">This calendar is shared with you by {{.Owner}} and can't be changed.</p>{{else if .Recurring}}<p class="muted">This is a repeating event. Changes apply to all occurrences.</p>{{end}}
<form method="post" class="stack" action="{{.Prefix}}/index.php/apps/calendar/event">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="save">
<input type="hidden" name="col" value="{{.F.Col}}"><input type="hidden" name="uri" value="{{.F.URI}}"><input type="hidden" name="etag" value="{{.F.Etag}}">
<fieldset class="plain"{{if or .ReadOnly .IsInvite}} disabled{{end}}>
<label>Title<input type="text" name="title" value="{{.F.Title}}" required {{if .IsNew}}autofocus{{end}}></label>
<label class="row" style="margin:0 0 10px"><input type="checkbox" name="allday" id="allday" value="1" {{if .F.AllDay}}checked{{end}}> All day</label>
<div class="frow"><label>Starts<input type="date" name="sdate" value="{{.F.StartDate}}" required></label><label class="tm">&nbsp;<input type="time" name="stime" value="{{.F.StartTime}}"></label></div>
<div class="frow"><label>Ends<input type="date" name="edate" value="{{.F.EndDate}}" required></label><label class="tm">&nbsp;<input type="time" name="etime" value="{{.F.EndTime}}"></label></div>
<p class="muted tm">Times are in {{.TZ}}.</p>
<label>Location<input type="text" name="location" value="{{.F.Location}}"></label>
<label>Description<textarea name="description" rows="4">{{.F.Description}}</textarea></label>
{{if not .IsInvite}}<label>Guests<input type="text" name="guests" value="{{.F.Guests}}" placeholder="name@example.com, …" autocomplete="off" autocapitalize="none"></label>
{{if not .CanInvite}}<p class="muted">Guests are not notified: Mail is not set up on this server.</p>{{else}}<p class="muted">Guests get an invitation by email; their answers show up here.</p>{{end}}{{end}}
{{if .Attendees}}<div class="guests"><b>Guests</b><ul>{{range .Attendees}}<li class="g-{{.Status}}"><span class="gi" title="{{.Label}}">{{.Icon}}</span> {{.Display}}{{if .Name}} <span class="muted">{{.Email}}</span>{{end}}{{if eq .Role "CHAIR"}} <span class="muted">· organizer</span>{{end}} <span class="muted">· {{.Label}}</span></li>{{end}}</ul></div>{{end}}
<label>Repeat<select name="repeat">
{{range .RepeatOptions}}<option value="{{.Value}}" {{if eq .Value $.F.Repeat}}selected{{end}}>{{.Label}}</option>{{end}}
</select></label>
<label>Calendar<select name="target">{{range .Cals}}<option value="{{.URI}}" {{if eq .URI $.F.Col}}selected{{end}}>{{.DisplayName}}</option>{{end}}</select></label>
</fieldset>
<div class="row">{{if not (or .ReadOnly .IsInvite)}}<button class="btn" type="submit">Save</button><a class="btn light" href="{{.Back}}">Cancel</a>{{else}}<a class="btn light" href="{{.Back}}">Back</a>{{end}}</div>
</form>
<script>(function(){var a=document.getElementById('allday');function u(){document.querySelectorAll('.tm').forEach(function(e){e.style.display=a.checked?'none':''})}a.addEventListener('change',u);u()})()</script>
</div>
{{if not (or .IsNew .ReadOnly)}}<div class="card row" style="max-width:640px">
{{if .OccLabel}}<form method="post" action="{{.Prefix}}/index.php/apps/calendar/event" onsubmit="return confirm('Delete the occurrence on {{.OccLabel}}?')"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="delete-occ"><input type="hidden" name="col" value="{{.F.Col}}"><input type="hidden" name="uri" value="{{.F.URI}}"><input type="hidden" name="occ" value="{{.Occ}}"><button class="btn danger">Delete only {{.OccLabel}}</button></form>{{end}}
<form method="post" action="{{.Prefix}}/index.php/apps/calendar/event" onsubmit="return confirm('Delete this event{{if .Recurring}} and all its occurrences{{end}}?{{if .IsInvite}}{{if ne .MyStatus "DECLINED"}} The organizer is told that you decline.{{end}}{{else if .Attendees}} The guests are told that it is cancelled.{{end}}')"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="delete"><input type="hidden" name="col" value="{{.F.Col}}"><input type="hidden" name="uri" value="{{.F.URI}}"><button class="btn danger">{{if .Recurring}}Delete all occurrences{{else}}Delete event{{end}}</button></form>
</div>{{end}}
{{template "bottom" .}}{{end}}
`))

type calDay struct {
	Date, Label, NewHref string
	Num                  int
	InMonth, Today       bool
	Events               []calEv
	t                    time.Time
}

type calEv struct {
	Time, Range, Title, Location, Tip, Color, TextColor, Href string
	AllDay, Invite, Cancelled                                 bool
	start                                                     time.Time
}

type calRow struct {
	URI, Name, Color, ExportHref, DavURL string
	Owner                                string // set for calendars shared with the user
	Count                                int
	Hidden, Events, ReadOnly             bool
	Shares                               []calShare
}

type calInvite struct {
	Title, When, Href, Col, URI, Organizer string
	start                                  time.Time
}

type calPage struct {
	webPage
	Invites                                     []calInvite
	Month, Date, Prev, Next, Today, NewHref, TZ string
	TZSet, CanAdd, HasEvents                    bool
	Weekdays                                    []string
	Days                                        []calDay
	Cals                                        []calRow
	Users                                       []*User
}

type eventForm struct {
	Col, URI, Etag               string
	Title, Location, Description string
	Guests                       string // comma separated addresses
	GuestsSet                    bool   // the form had a guests field
	AllDay                       bool
	StartDate, StartTime         string
	EndDate, EndTime, Repeat     string
}

type option struct{ Value, Label string }

type eventPage struct {
	webPage
	F                       eventForm
	ReadOnly                bool
	Owner                   string
	Cals                    []*collection
	IsNew, Recurring        bool
	TZ, Back, OccLabel, Occ string
	RepeatOptions           []option
	// Guests and invitations.
	Organizer     *Attendee
	Attendees     []Attendee
	IsInvite      bool // someone else's invitation: answer it instead of editing
	MyStatus      string
	CanInvite     bool // invitations are sent (Mail is set up)
	CancelledNote bool
}

func (s *Server) renderCal(w http.ResponseWriter, name string, p any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "same-origin")
	if err := calTmpl.ExecuteTemplate(w, name, p); err != nil {
		s.log.Printf("template %s: %v", name, err)
	}
}

// webTZ returns the time zone the user's calendar is shown in.
func (s *Server) webTZ(u *User) (*time.Location, bool) {
	if name := s.userSetting(u.ID, calTZSetting, ""); name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc, true
		}
	}
	return time.UTC, false
}

func validTZ(name string) bool {
	if name == "" || name == "Local" {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}

func (s *Server) hiddenCals(u *User) []string {
	v := s.userSetting(u.ID, calHiddenSetting, "")
	if v == "" {
		return nil
	}
	return strings.Split(v, "/")
}

func calMonthURL(prefix, date string) string {
	if date == "" {
		return prefix + calURL
	}
	return prefix + calURL + "?date=" + url.QueryEscape(date)
}

func hasEvents(c *collection) bool {
	return c.Components == "" || strings.Contains(strings.ToUpper(c.Components), "VEVENT")
}

// handleWebCalendar serves /index.php/apps/calendar/ (month view and
// calendar management).
func (s *Server) handleWebCalendar(w http.ResponseWriter, r *http.Request) {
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
		back := calMonthURL(s.prefix, r.FormValue("date"))
		var msg string
		var err error
		switch r.FormValue("action") {
		case "timezone":
			tz := strings.TrimSpace(r.FormValue("tz"))
			switch {
			case validTZ(tz):
				err = s.setUserSetting(u.ID, calTZSetting, tz)
				if r.FormValue("auto") == "" {
					msg = "Time zone saved."
				}
			case r.FormValue("auto") != "":
				err = s.setUserSetting(u.ID, calTZSetting, "UTC")
			default:
				err = errors.New("unknown time zone (use a name like Europe/Berlin)")
			}
		case "toggle":
			hidden := s.hiddenCals(u)
			col := r.FormValue("col")
			if i := slices.Index(hidden, col); i >= 0 {
				hidden = slices.Delete(hidden, i, i+1)
			} else {
				hidden = append(hidden, col)
			}
			err = s.setUserSetting(u.ID, calHiddenSetting, strings.Join(hidden, "/"))
		case "share", "share-access", "unshare":
			msg, err = s.calShareAction(u, r)
		case "rsvp":
			c, _ := s.getCollection(u, kindCal, r.FormValue("col"))
			var o *pimObject
			if c != nil {
				o, _ = s.getObject(c, r.FormValue("uri"))
			}
			if o == nil {
				err = errors.New("the event no longer exists")
				break
			}
			if err = s.respondEvent(u, c, o, r.FormValue("status")); err == nil {
				msg = map[string]string{"ACCEPTED": "You accepted the invitation.", "TENTATIVE": "You answered maybe.",
					"DECLINED": "You declined the invitation."}[strings.ToUpper(r.FormValue("status"))]
				if s.schedulingOn() {
					msg += " The organizer is told by email."
				}
			}
			if back2 := r.FormValue("back"); err == nil && strings.HasPrefix(back2, s.prefix+calURL) {
				back = back2
			}
		default:
			msg, err = s.collectionAction(u, kindCal, r)
		}
		redirectWith(w, r, back, msg, err)
		return
	}

	loc, tzSet := s.webTZ(u)
	now := time.Now().In(loc)
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc)
	if d, err := time.ParseInLocation("2006-01-02", r.URL.Query().Get("date"), loc); err == nil {
		month = time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, loc)
	}
	gridStart := month.AddDate(0, 0, -((int(month.Weekday()) + 6) % 7))
	monthEnd := month.AddDate(0, 1, 0)
	weeks := int(math.Ceil(float64(monthEnd.Sub(gridStart).Hours()/24-0.5) / 7))
	gridEnd := gridStart.AddDate(0, 0, 7*weeks)

	page := calPage{webPage: s.newWebPage(ws, "Calendar", "calendar"), TZ: loc.String(), TZSet: tzSet,
		Month: month.Format("January 2006"), Date: month.Format("2006-01-02"),
		Prev:     calMonthURL(s.prefix, month.AddDate(0, -1, 0).Format("2006-01-02")),
		Next:     calMonthURL(s.prefix, month.AddDate(0, 1, 0).Format("2006-01-02")),
		Today:    calMonthURL(s.prefix, ""),
		Weekdays: []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}}
	page.Wide = true
	page.Prefix, page.Server = s.prefix, s.cfg.Name
	page.Msg, page.Err = r.URL.Query().Get("msg"), r.URL.Query().Get("err")

	cols, err := s.listCollections(u, kindCal)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	hidden := s.hiddenCals(u)
	var shown []*collection
	for _, c := range cols {
		row := calRow{URI: c.URI, Name: c.DisplayName, Color: webColor(c.Color), Hidden: slices.Contains(hidden, c.URI), Events: hasEvents(c),
			ExportHref: s.prefix + calURL + "export?col=" + url.QueryEscape(c.URI), DavURL: s.collectionHref(u, c)}
		if row.Name == "" {
			row.Name = c.URI
		}
		s.db.QueryRow(`SELECT COUNT(*) FROM objects WHERE collection_id=?`, c.ID).Scan(&row.Count)
		if c.shared() {
			row.Owner, row.ReadOnly = c.OwnerName, c.ReadOnly
		} else {
			row.Shares, _ = s.collectionShares(c)
		}
		page.Cals = append(page.Cals, row)
		if row.Events && !row.ReadOnly {
			page.CanAdd = true
		}
		if row.Events {
			if !row.Hidden {
				shown = append(shown, c)
			}
		}
	}

	if users, err := s.ListUsers(); err == nil {
		for _, x := range users {
			if x.ID != u.ID {
				page.Users = append(page.Users, x)
			}
		}
	}

	newHref := func(d time.Time) string {
		return s.prefix + calURL + "event?date=" + d.Format("2006-01-02")
	}
	page.NewHref = newHref(now)
	if now.Before(month) || !now.Before(monthEnd) {
		page.NewHref = newHref(month)
	}
	for d := gridStart; d.Before(gridEnd); d = d.AddDate(0, 0, 1) {
		page.Days = append(page.Days, calDay{t: d, Date: d.Format("2006-01-02"), Num: d.Day(), Label: d.Format("Mon, 2 Jan"),
			InMonth: d.Month() == month.Month(), Today: sameDay(d, now), NewHref: newHref(d)})
	}
	mine := s.myAddresses(u)
	for _, in := range s.calInstances(shown, gridStart, gridEnd, loc) {
		guest, answer := inviteStatus(in.ev, mine)
		if guest && answer == "DECLINED" {
			continue
		}
		color := webColor(in.col.Color)
		first, last := in.days(loc)
		for i := range page.Days {
			day := &page.Days[i]
			if day.t.Before(first) || day.t.After(last) {
				continue
			}
			ev := calEv{Title: in.summary, Location: in.location, Color: color, TextColor: textOn(color), AllDay: in.allDay,
				Href: in.href(s.prefix), start: in.start, Invite: guest && answer == "NEEDS-ACTION", Cancelled: eventStatus(in.ev) == "CANCELLED"}
			if ev.Title == "" {
				ev.Title = "(no title)"
			}
			if !in.allDay {
				st, en := in.start.In(loc), in.end.In(loc)
				ev.Range = st.Format("15:04") + "–" + en.Format("15:04")
				if sameDay(day.t, st) {
					ev.Time = st.Format("15:04")
				} else {
					ev.Time, ev.Range = "…", "until "+en.Format("15:04")
					if !sameDay(day.t, en) {
						ev.AllDay, ev.Time = true, ""
					}
				}
			}
			ev.Tip = ev.Title
			if ev.Range != "" && !ev.AllDay {
				ev.Tip = ev.Range + " " + ev.Title
			}
			if ev.Location != "" {
				ev.Tip += " · " + ev.Location
			}
			if ev.Invite {
				ev.Tip += " (invitation, not answered yet)"
			} else if ev.Cancelled {
				ev.Tip += " (cancelled)"
			}
			day.Events = append(day.Events, ev)
			if day.InMonth {
				page.HasEvents = true
			}
		}
	}
	page.Invites = s.pendingInvites(u, cols, loc)
	for i := range page.Days {
		slices.SortStableFunc(page.Days[i].Events, func(a, b calEv) int {
			if a.AllDay != b.AllDay {
				if a.AllDay {
					return -1
				}
				return 1
			}
			return a.start.Compare(b.start)
		})
	}
	s.renderCal(w, "calendar", page)
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

// --- reading events ---

type calInstance struct {
	start, end        time.Time
	allDay            bool
	summary, location string
	col               *collection
	uri               string
	occ               int64  // start of this occurrence (recurring events only)
	ev                *vnode // the VEVENT (master or override)
}

func (in *calInstance) href(prefix string) string {
	h := prefix + calURL + "event?col=" + url.QueryEscape(in.col.URI) + "&uri=" + url.QueryEscape(in.uri)
	if in.occ != 0 {
		h += "&occ=" + strconv.FormatInt(in.occ, 10)
	}
	return h
}

// days returns the first and last day (midnight in loc) the instance covers.
func (in *calInstance) days(loc *time.Location) (time.Time, time.Time) {
	midnight := func(t time.Time) time.Time {
		t = t.In(loc)
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	}
	first := midnight(in.start)
	switch {
	case in.allDay:
		last := midnight(in.end).AddDate(0, 0, -1)
		if last.Before(first) {
			last = first
		}
		return first, last
	case in.end.After(in.start):
		return first, midnight(in.end.Add(-time.Nanosecond))
	}
	return first, first
}

// calInstances returns the event occurrences in [from, to).
func (s *Server) calInstances(cols []*collection, from, to time.Time, view *time.Location) []calInstance {
	var out []calInstance
	for _, c := range cols {
		// Stored spans are approximate (floating times); widen the query.
		rows, err := s.db.Query(`SELECT uri, data FROM objects WHERE collection_id=? AND componenttype='VEVENT' AND firstoccurence < ? AND lastoccurence >= ?`,
			c.ID, to.Unix()+86400, from.Unix()-86400)
		if err != nil {
			s.log.Printf("calendar: %v", err)
			continue
		}
		type obj struct{ uri, data string }
		var objs []obj
		for rows.Next() {
			var o obj
			rows.Scan(&o.uri, &o.data)
			objs = append(objs, o)
		}
		rows.Close()
		for _, o := range objs {
			cal, err := parseVObject(o.data, "VCALENDAR")
			if err != nil {
				continue
			}
			for _, in := range expandEvents(cal, from, to, view) {
				in.col, in.uri = c, o.uri
				out = append(out, in)
			}
		}
	}
	return out
}

// lineTime parses a DATE / DATE-TIME property. Dates and floating times are
// read in view.
func lineTime(l *vline, view *time.Location) (t time.Time, allDay, ok bool) {
	if l == nil {
		return
	}
	v := strings.TrimSpace(l.Value)
	if strings.EqualFold(l.param("VALUE"), "DATE") || len(v) == 8 {
		if len(v) < 8 {
			return
		}
		d, err := time.ParseInLocation("20060102", v[:8], view)
		return d, true, err == nil
	}
	if strings.HasSuffix(v, "Z") {
		t, err := time.Parse("20060102T150405Z", v)
		return t, false, err == nil
	}
	loc := view
	if tz := l.param("TZID"); tz != "" {
		if lz, err := loadTZ(tz); err == nil {
			loc = lz
		}
	}
	t, err := time.ParseInLocation("20060102T150405", v, loc)
	return t, false, err == nil
}

// lineTimes parses all values of a multi-valued property (EXDATE, RDATE).
func lineTimes(l *vline, view *time.Location) []time.Time {
	var out []time.Time
	for _, v := range strings.Split(l.Value, ",") {
		single := &vline{Name: l.Name, Params: l.Params, Value: v}
		if t, _, ok := lineTime(single, view); ok {
			out = append(out, t)
		}
	}
	return out
}

// eventEnd returns the end of an event starting at start.
func eventEnd(ev *vnode, start time.Time, allDay bool, view *time.Location) time.Time {
	if e, _, ok := lineTime(ev.prop("DTEND"), view); ok && e.After(start) {
		if allDay {
			days := int(math.Round(e.Sub(start).Hours() / 24))
			return start.AddDate(0, 0, max(days, 1))
		}
		return e
	}
	if p := ev.prop("DURATION"); p != nil {
		if d, ok := parseDuration(&icalProp{Value: p.Value}); ok && d > 0 {
			if allDay {
				return start.AddDate(0, 0, max(int(math.Round(d.Hours()/24)), 1))
			}
			return start.Add(d)
		}
	}
	if allDay {
		return start.AddDate(0, 0, 1)
	}
	return start
}

// splitEvents returns the main VEVENT and the changed occurrences.
func splitEvents(cal *vnode) (master *vnode, overrides []*vnode) {
	for _, c := range cal.children("VEVENT") {
		if c.prop("RECURRENCE-ID") != nil {
			overrides = append(overrides, c)
		} else if master == nil {
			master = c
		}
	}
	return
}

func expandEvents(cal *vnode, from, to time.Time, view *time.Location) []calInstance {
	master, overrides := splitEvents(cal)
	var out []calInstance
	moved := map[int64]bool{}
	for _, o := range overrides {
		if t, _, ok := lineTime(o.prop("RECURRENCE-ID"), view); ok {
			moved[t.Unix()] = true
		}
	}
	add := func(ev *vnode, start, end time.Time, allDay bool, occ int64) {
		if !overlaps(start, end.Sub(start), from, to) {
			return
		}
		out = append(out, calInstance{start: start, end: end, allDay: allDay, occ: occ,
			summary: ev.text("SUMMARY"), location: ev.text("LOCATION"), ev: ev})
	}
	if master != nil {
		if start, allDay, ok := lineTime(master.prop("DTSTART"), view); ok {
			first := eventEnd(master, start, allDay, view)
			dur, days := first.Sub(start), int(math.Round(first.Sub(start).Hours()/24))
			starts := []time.Time{start}
			recurring := false
			if rr := master.prop("RRULE"); rr != nil {
				if rule, err := parseRRule(rr.Value, start.Location()); err == nil {
					starts, recurring = rule.starts(start, dur, from, to, 1000), true
				}
			}
			for _, rd := range master.props("RDATE") {
				starts, recurring = append(starts, lineTimes(rd, view)...), true
			}
			excluded := map[int64]bool{}
			for _, ex := range master.props("EXDATE") {
				for _, t := range lineTimes(ex, view) {
					excluded[t.Unix()] = true
				}
			}
			seen := map[int64]bool{}
			for _, st := range starts {
				k := st.Unix()
				if excluded[k] || moved[k] || seen[k] {
					continue
				}
				seen[k] = true
				occ := int64(0)
				if recurring {
					occ = k
				}
				end := st.Add(dur)
				if allDay {
					end = st.AddDate(0, 0, days) // stays at midnight across DST changes
				}
				add(master, st, end, allDay, occ)
			}
		}
	}
	for _, o := range overrides {
		if strings.EqualFold(o.text("STATUS"), "CANCELLED") {
			continue
		}
		rid, _, ok := lineTime(o.prop("RECURRENCE-ID"), view)
		if start, allDay, ok2 := lineTime(o.prop("DTSTART"), view); ok && ok2 {
			add(o, start, eventEnd(o, start, allDay, view), allDay, rid.Unix())
		}
	}
	return out
}

// --- event editor ---

var repeatOptions = []option{{"none", "Does not repeat"}, {"daily", "Every day"}, {"weekly", "Every week"}, {"monthly", "Every month"}, {"yearly", "Every year"}}

// repeatOf classifies an RRULE for the simple repeat select.
func repeatOf(ev *vnode) (key, label string) {
	rr := ev.prop("RRULE")
	if rr == nil {
		return "none", ""
	}
	parts := map[string]string{}
	for _, p := range strings.Split(strings.ToUpper(rr.Value), ";") {
		if k, v, ok := strings.Cut(p, "="); ok {
			parts[k] = v
		}
	}
	delete(parts, "WKST")
	if parts["INTERVAL"] == "1" {
		delete(parts, "INTERVAL")
	}
	if f := parts["FREQ"]; len(parts) == 1 && slices.Contains([]string{"DAILY", "WEEKLY", "MONTHLY", "YEARLY"}, f) {
		return strings.ToLower(f), ""
	}
	return "keep", describeRRule(rr.Value)
}

func formFromEvent(ev *vnode, loc *time.Location) eventForm {
	f := eventForm{Title: ev.text("SUMMARY"), Location: ev.text("LOCATION"), Description: ev.text("DESCRIPTION")}
	f.Repeat, _ = repeatOf(ev)
	start, allDay, ok := lineTime(ev.prop("DTSTART"), loc)
	if !ok {
		return f
	}
	end := eventEnd(ev, start, allDay, loc)
	f.AllDay = allDay
	if allDay {
		f.StartDate = start.Format("2006-01-02")
		f.EndDate = end.AddDate(0, 0, -1).Format("2006-01-02")
		return f
	}
	start, end = start.In(loc), end.In(loc)
	f.StartDate, f.StartTime = start.Format("2006-01-02"), start.Format("15:04")
	f.EndDate, f.EndTime = end.Format("2006-01-02"), end.Format("15:04")
	return f
}

func formFromRequest(r *http.Request) eventForm {
	return eventForm{Col: r.FormValue("col"), URI: r.FormValue("uri"), Etag: r.FormValue("etag"),
		Title: strings.TrimSpace(r.FormValue("title")), Location: r.FormValue("location"), Description: r.FormValue("description"),
		AllDay: r.FormValue("allday") != "", StartDate: r.FormValue("sdate"), StartTime: r.FormValue("stime"),
		EndDate: r.FormValue("edate"), EndTime: r.FormValue("etime"), Repeat: r.FormValue("repeat"),
		Guests: r.FormValue("guests"), GuestsSet: r.Form.Has("guests")}
}

func (f *eventForm) sameTimes(o eventForm) bool {
	if f.AllDay != o.AllDay || f.StartDate != o.StartDate || f.EndDate != o.EndDate {
		return false
	}
	return f.AllDay || (f.StartTime == o.StartTime && f.EndTime == o.EndTime)
}

// handleWebEvent serves /index.php/apps/calendar/event.
func (s *Server) handleWebEvent(w http.ResponseWriter, r *http.Request) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	u := ws.user
	loc, _ := s.webTZ(u)
	page := eventPage{webPage: s.newWebPage(ws, "Event", "calendar"), TZ: loc.String(), RepeatOptions: repeatOptions, CanInvite: s.schedulingOn()}
	page.Prefix, page.Server = s.prefix, s.cfg.Name
	cols, _ := s.listCollections(u, kindCal)
	for _, c := range cols {
		if hasEvents(c) && !c.ReadOnly {
			if c.DisplayName == "" {
				c.DisplayName = c.URI
			}
			page.Cals = append(page.Cals, c)
		}
	}
	readOnly := errors.New("this calendar is shared with you read-only")
	if len(page.Cals) == 0 && r.URL.Query().Get("uri") == "" {
		redirectWith(w, r, s.prefix+calURL, "", errors.New("create a calendar first"))
		return
	}

	if r.Method == http.MethodPost {
		if !ws.csrfOK(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		f := formFromRequest(r)
		var c *collection
		var o *pimObject
		if f.URI != "" {
			c, _ = s.getCollection(u, kindCal, f.Col)
			if c != nil {
				o, _ = s.getObject(c, f.URI)
			}
			if o == nil {
				redirectWith(w, r, s.prefix+calURL, "", errors.New("the event no longer exists"))
				return
			}
			if c.ReadOnly {
				redirectWith(w, r, s.prefix+calURL, "", readOnly)
				return
			}
		}
		var back string
		if d, err := time.Parse("2006-01-02", f.StartDate); err == nil {
			back = calMonthURL(s.prefix, d.Format("2006-01-02"))
		} else {
			back = s.prefix + calURL
		}
		switch r.FormValue("action") {
		case "delete":
			if o == nil {
				break
			}
			err := s.storeScheduled(s.calOwner(u, c), o.Data, "", func(string) error { return s.deleteObject(c, o.URI) })
			redirectWith(w, r, s.prefix+calURL, "Event deleted.", err)
			return
		case "delete-occ":
			if o == nil {
				break
			}
			occ, _ := strconv.ParseInt(r.FormValue("occ"), 10, 64)
			err := s.deleteOccurrence(u, c, o, occ, loc)
			redirectWith(w, r, calMonthURL(s.prefix, time.Unix(occ, 0).In(loc).Format("2006-01-02")), "Occurrence deleted.", err)
			return
		case "save":
			target, _ := s.getCollection(u, kindCal, r.FormValue("target"))
			if target == nil && len(page.Cals) > 0 {
				target = page.Cals[0]
			}
			if target == nil || target.ReadOnly {
				redirectWith(w, r, s.prefix+calURL, "", readOnly)
				return
			}
			if err := s.saveEvent(u, c, o, target, f, loc); err != nil {
				page.Err = err.Error()
				page.F, page.IsNew = f, o == nil
				page.F.Col = target.URI
				page.Back = back
				if f.Repeat == "keep" && o != nil {
					if cal, err := parseVObject(o.Data, "VCALENDAR"); err == nil {
						if m, _ := splitEvents(cal); m != nil {
							_, label := repeatOf(m)
							page.RepeatOptions = append(slices.Clone(repeatOptions), option{"keep", label})
						}
					}
				}
				w.WriteHeader(http.StatusBadRequest)
				s.renderCal(w, "event", page)
				return
			}
			redirectWith(w, r, back, "Event saved.", nil)
			return
		}
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}

	q := r.URL.Query()
	if uri := q.Get("uri"); uri != "" {
		c, _ := s.getCollection(u, kindCal, q.Get("col"))
		var o *pimObject
		if c != nil {
			o, _ = s.getObject(c, uri)
		}
		var cal *vnode
		if o != nil {
			cal, _ = parseVObject(o.Data, "VCALENDAR")
		}
		var master *vnode
		if cal != nil {
			master, _ = splitEvents(cal)
		}
		if master == nil {
			redirectWith(w, r, s.prefix+calURL, "", errors.New("this event can't be edited here"))
			return
		}
		page.F = formFromEvent(master, loc)
		page.F.Col, page.F.URI, page.F.Etag = c.URI, o.URI, o.Etag
		mine := s.myAddresses(s.calOwner(u, c))
		if l := master.prop("ORGANIZER"); l != nil {
			a := lineAttendee(l)
			a.Status = ""
			page.Organizer = &a
		}
		var guestList []string
		for _, l := range master.props("ATTENDEE") {
			a := lineAttendee(l)
			page.Attendees = append(page.Attendees, a)
			if page.Organizer == nil || a.Email != page.Organizer.Email {
				guestList = append(guestList, a.Email)
			}
		}
		page.F.Guests = strings.Join(guestList, ", ")
		page.IsInvite, page.MyStatus = inviteStatus(master, mine)
		page.CancelledNote = eventStatus(master) == "CANCELLED"
		if c.ReadOnly {
			page.ReadOnly, page.Owner = true, c.OwnerName
			page.Cals = []*collection{c}
		}
		page.Recurring = master.prop("RRULE") != nil || master.prop("RDATE") != nil
		if key, label := repeatOf(master); key == "keep" {
			page.RepeatOptions = append(slices.Clone(repeatOptions), option{"keep", label})
		}
		page.Back = calMonthURL(s.prefix, page.F.StartDate)
		if occ, err := strconv.ParseInt(q.Get("occ"), 10, 64); err == nil && occ != 0 && page.Recurring {
			t := time.Unix(occ, 0).In(loc)
			page.Back = calMonthURL(s.prefix, t.Format("2006-01-02"))
			page.Occ = strconv.FormatInt(occ, 10)
			page.OccLabel = t.Format("Mon, 2 Jan 2006")
			if !page.F.AllDay {
				page.OccLabel += t.Format(" 15:04")
			}
		}
		s.renderCal(w, "event", page)
		return
	}
	day := time.Now().In(loc)
	if d, err := time.ParseInLocation("2006-01-02", q.Get("date"), loc); err == nil {
		day = d
	}
	start := time.Date(day.Year(), day.Month(), day.Day(), 9, 0, 0, 0, loc)
	if now := time.Now().In(loc); sameDay(now, day) && now.Hour() >= 8 && now.Hour() < 23 {
		start = time.Date(day.Year(), day.Month(), day.Day(), now.Hour()+1, 0, 0, 0, loc)
	}
	end := start.Add(time.Hour)
	page.IsNew = true
	page.F = eventForm{Col: page.Cals[0].URI, Repeat: "none", StartDate: start.Format("2006-01-02"), StartTime: start.Format("15:04"),
		EndDate: end.Format("2006-01-02"), EndTime: end.Format("15:04")}
	if c := q.Get("col"); c != "" {
		page.F.Col = c
	}
	page.Back = calMonthURL(s.prefix, start.Format("2006-01-02"))
	s.renderCal(w, "event", page)
}

// saveEvent creates or updates an event from the form. c and o are nil for
// new events.
func (s *Server) saveEvent(u *User, c *collection, o *pimObject, target *collection, f eventForm, loc *time.Location) error {
	owner := s.calOwner(u, target)
	if f.Title == "" {
		return errors.New("please enter a title")
	}
	var start, end time.Time
	var err error
	if f.AllDay {
		start, err = time.ParseInLocation("2006-01-02", f.StartDate, loc)
		if err == nil {
			end, err = time.ParseInLocation("2006-01-02", f.EndDate, loc)
		}
		if err != nil {
			return errors.New("please enter valid dates")
		}
		if end.Before(start) {
			return errors.New("the event ends before it starts")
		}
		end = end.AddDate(0, 0, 1)
	} else {
		start, err = time.ParseInLocation("2006-01-02 15:04", f.StartDate+" "+f.StartTime, loc)
		if err == nil {
			end, err = time.ParseInLocation("2006-01-02 15:04", f.EndDate+" "+f.EndTime, loc)
		}
		if err != nil {
			return errors.New("please enter valid dates and times")
		}
		if end.Before(start) {
			return errors.New("the event ends before it starts")
		}
	}

	var cal, ev *vnode
	now := time.Now().UTC().Format("20060102T150405Z")
	if o != nil {
		if f.Etag != "" && f.Etag != o.Etag {
			return errors.New("this event was changed on another device in the meantime; reload the page and try again")
		}
		if cal, err = parseVObject(o.Data, "VCALENDAR"); err != nil {
			return errors.New("this event can't be edited here")
		}
		if ev, _ = splitEvents(cal); ev == nil {
			return errors.New("this event can't be edited here")
		}
		if guest, _ := inviteStatus(ev, s.myAddresses(s.calOwner(u, c))); guest {
			return errors.New("this is an invitation from someone else; answer it instead of changing it")
		}
	} else {
		cal = &vnode{Name: "VCALENDAR", Props: []*vline{newVLine("VERSION", "2.0"), newVLine("PRODID", "-//GoNext//Web//EN"), newVLine("CALSCALE", "GREGORIAN")}}
		ev = &vnode{Name: "VEVENT", Props: []*vline{newVLine("UID", newUID()), newVLine("CREATED", now)}}
		cal.Children = append(cal.Children, ev)
	}
	ev.setText("SUMMARY", f.Title)
	ev.setText("LOCATION", f.Location)
	ev.setText("DESCRIPTION", f.Description)
	if f.GuestsSet {
		if err := s.applyGuests(owner, ev, f.Guests); err != nil {
			return err
		}
	}

	if old := formFromEvent(ev, loc); o == nil || !f.sameTimes(old) {
		var ds, de *vline
		switch {
		case f.AllDay:
			ds = newVLine("DTSTART", start.Format("20060102"), vparam{"VALUE", []string{"DATE"}})
			de = newVLine("DTEND", end.Format("20060102"), vparam{"VALUE", []string{"DATE"}})
		case loc == time.UTC:
			ds = newVLine("DTSTART", start.UTC().Format("20060102T150405Z"))
			de = newVLine("DTEND", end.UTC().Format("20060102T150405Z"))
		default:
			tz := vparam{"TZID", []string{loc.String()}}
			ds = newVLine("DTSTART", start.Format("20060102T150405"), tz)
			de = newVLine("DTEND", end.Format("20060102T150405"), tz)
			ensureVTimezone(cal, loc, start.Year())
		}
		ev.setProp("DTSTART", ds)
		ev.removeProps("DURATION")
		ev.setProp("DTEND", de)
	}
	if cur, _ := repeatOf(ev); f.Repeat != "keep" && f.Repeat != cur {
		switch f.Repeat {
		case "none":
			ev.removeProps("RRULE")
		case "daily", "weekly", "monthly", "yearly":
			ev.setProp("RRULE", newVLine("RRULE", "FREQ="+strings.ToUpper(f.Repeat)))
		default:
			return errors.New("invalid repeat option")
		}
	}
	ev.setProp("DTSTAMP", newVLine("DTSTAMP", now))
	if o != nil {
		ev.setProp("LAST-MODIFIED", newVLine("LAST-MODIFIED", now))
		seq, _ := strconv.Atoi(ev.text("SEQUENCE"))
		ev.setProp("SEQUENCE", newVLine("SEQUENCE", strconv.Itoa(seq+1)))
	}
	old := ""
	if o != nil {
		old = o.Data
	}
	return s.storeScheduled(owner, old, cal.String(), func(data string) error {
		if o == nil {
			return s.storeObject(target, s.freeObjectURI(target, ev.text("UID"), ".ics"), data, true)
		}
		if target.ID != c.ID {
			_, err := s.moveObject(c, target, o.URI, data)
			return err
		}
		return s.storeObject(c, o.URI, data, false)
	})
}

// applyGuests sets the guest list of an event from a comma separated list
// of addresses. The first guest makes the user the organizer; guests that
// stay keep their answers.
func (s *Server) applyGuests(owner *User, ev *vnode, list string) error {
	mine := s.myAddresses(owner)
	var emails []string
	names := map[string]string{}
	for _, part := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ';' || r == '\n' }) {
		a := strings.ToLower(strings.TrimSpace(part))
		name := ""
		if i := strings.LastIndexByte(a, '<'); i >= 0 {
			name = strings.Trim(strings.TrimSpace(strings.TrimSpace(part)[:i]), `"' `)
			a = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(a[i+1:]), ">"))
		}
		a = strings.Trim(a, "<>\" ")
		if a == "" || slices.Contains(emails, a) || slices.Contains(mine, a) {
			continue
		}
		if !strings.Contains(a, "@") || strings.ContainsAny(a, " ,;<>\"") || strings.HasPrefix(a, "@") || strings.HasSuffix(a, "@") {
			return fmt.Errorf("%q is not an email address", part)
		}
		emails = append(emails, a)
		if name != "" {
			names[a] = name
		}
	}
	if len(emails) > 100 {
		return errors.New("too many guests (at most 100)")
	}
	existing := map[string]*vline{}
	for _, l := range ev.props("ATTENDEE") {
		existing[calAddr(l)] = l
	}
	if len(emails) == 0 {
		if len(existing) > 0 || ev.prop("ORGANIZER") != nil {
			ev.removeProps("ATTENDEE")
			ev.removeProps("ORGANIZER")
		}
		return nil
	}
	org := organizerOf(ev)
	if org == "" {
		if len(mine) == 0 {
			return errors.New("your account has no email address to send invitations from")
		}
		org = mine[0]
		ev.setProp("ORGANIZER", newVLine("ORGANIZER", "mailto:"+org, vparam{"CN", []string{owner.DisplayName}}))
	}
	var lines []*vline
	if l := existing[org]; l != nil {
		lines = append(lines, l)
	} else {
		lines = append(lines, newVLine("ATTENDEE", "mailto:"+org, vparam{"CN", []string{owner.DisplayName}},
			vparam{"ROLE", []string{"CHAIR"}}, vparam{"PARTSTAT", []string{"ACCEPTED"}}))
	}
	for _, a := range emails {
		if l := existing[a]; l != nil {
			lines = append(lines, l)
			continue
		}
		var params []vparam
		if names[a] != "" {
			params = append(params, vparam{"CN", []string{names[a]}})
		}
		params = append(params, vparam{"ROLE", []string{"REQ-PARTICIPANT"}}, vparam{"PARTSTAT", []string{"NEEDS-ACTION"}}, vparam{"RSVP", []string{"TRUE"}})
		lines = append(lines, newVLine("ATTENDEE", "mailto:"+a, params...))
	}
	ev.removeProps("ATTENDEE")
	ev.Props = append(ev.Props, lines...)
	return nil
}

// deleteOccurrence removes one occurrence of a repeating event (EXDATE).
func (s *Server) deleteOccurrence(u *User, c *collection, o *pimObject, occ int64, view *time.Location) error {
	cal, err := parseVObject(o.Data, "VCALENDAR")
	if err != nil {
		return err
	}
	master, overrides := splitEvents(cal)
	if master == nil || occ == 0 {
		return errors.New("this occurrence can't be deleted")
	}
	start, allDay, ok := lineTime(master.prop("DTSTART"), view)
	if !ok {
		return errors.New("this occurrence can't be deleted")
	}
	t := time.Unix(occ, 0)
	ds := master.prop("DTSTART")
	var ex *vline
	switch {
	case allDay:
		ex = newVLine("EXDATE", t.In(view).Format("20060102"), vparam{"VALUE", []string{"DATE"}})
	case strings.HasSuffix(ds.Value, "Z"):
		ex = newVLine("EXDATE", t.UTC().Format("20060102T150405Z"))
	case ds.param("TZID") != "":
		ex = newVLine("EXDATE", t.In(start.Location()).Format("20060102T150405"), vparam{"TZID", []string{ds.param("TZID")}})
	default:
		ex = newVLine("EXDATE", t.In(start.Location()).Format("20060102T150405"))
	}
	master.Props = append(master.Props, ex)
	for _, ov := range overrides {
		if rid, _, ok := lineTime(ov.prop("RECURRENCE-ID"), view); ok && rid.Unix() == occ {
			kept := cal.Children[:0]
			for _, ch := range cal.Children {
				if ch != ov {
					kept = append(kept, ch)
				}
			}
			cal.Children = kept
		}
	}
	return s.storeScheduled(s.calOwner(u, c), o.Data, cal.String(), func(data string) error {
		return s.storeObject(c, o.URI, data, false)
	})
}

// handleCalendarFile serves /index.php/apps/calendar/import and /export.
func (s *Server) handleCalendarFile(w http.ResponseWriter, r *http.Request, sub string) {
	s.handlePIMFile(w, r, kindCal, sub, s.prefix+calURL)
}

// handlePIMFile handles import (POST) and export (GET) for both kinds.
func (s *Server) handlePIMFile(w http.ResponseWriter, r *http.Request, kind pimKind, sub, base string) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	if sub == "export" {
		c, _ := s.getCollection(ws.user, kind, r.URL.Query().Get("col"))
		if c == nil {
			http.NotFound(w, r)
			return
		}
		s.exportCollection(w, r, c)
		return
	}
	if r.Method != http.MethodPost {
		http.Redirect(w, r, base, http.StatusSeeOther)
		return
	}
	data, err := s.readImportFile(w, r, ws)
	back := base
	if kind == kindCal {
		back = calMonthURL(s.prefix, r.FormValue("date"))
	} else if b := r.FormValue("col"); b != "" {
		back = base + "?book=" + url.QueryEscape(b)
	}
	if err != nil {
		importReply(w, r, back, "", err)
		return
	}
	c, _ := s.getCollection(ws.user, kind, r.FormValue("col"))
	if c == nil {
		importReply(w, r, back, "", errors.New("not found"))
		return
	}
	if c.ReadOnly {
		importReply(w, r, back, "", errors.New("this calendar is shared with you read-only"))
		return
	}
	added, updated, skipped, err := s.importObjects(c, data)
	if err != nil {
		importReply(w, r, back, "", err)
		return
	}
	msg := "Imported: " + strconv.Itoa(added) + " new, " + strconv.Itoa(updated) + " updated"
	if skipped > 0 {
		msg += ", " + strconv.Itoa(skipped) + " skipped (invalid)"
	}
	importReply(w, r, back, msg+".", nil)
}

// calShareAction handles the sharing forms of the calendar page.
func (s *Server) calShareAction(u *User, r *http.Request) (string, error) {
	c, err := s.ownCollection(u, kindCal, r.FormValue("col"))
	if err != nil || c == nil {
		return "", errors.New("calendar not found")
	}
	write := r.FormValue("access") == "write"
	switch r.FormValue("action") {
	case "share":
		sharee, err := s.shareCollection(u, c, r.FormValue("user"), write)
		if err != nil {
			return "", err
		}
		return "Shared " + c.DisplayName + " with " + sharee.DisplayName + ".", nil
	case "share-access":
		id, _ := strconv.ParseInt(r.FormValue("share"), 10, 64)
		return "Access changed.", s.updateCalShare(c, id, &write)
	default:
		id, _ := strconv.ParseInt(r.FormValue("share"), 10, 64)
		return "No longer shared.", s.updateCalShare(c, id, nil)
	}
}

// pendingInvites lists upcoming invitations the user has not answered.
func (s *Server) pendingInvites(u *User, cols []*collection, loc *time.Location) []calInvite {
	var evCols []*collection
	for _, c := range cols {
		if hasEvents(c) && !c.ReadOnly {
			evCols = append(evCols, c)
		}
	}
	mine := s.myAddresses(u)
	now := time.Now()
	seen := map[string]bool{}
	var out []calInvite
	for _, in := range s.calInstances(evCols, now, now.AddDate(1, 0, 0), loc) {
		if in.ev == nil || eventStatus(in.ev) == "CANCELLED" {
			continue
		}
		guest, answer := inviteStatus(in.ev, mine)
		k := strconv.FormatInt(in.col.ID, 10) + "/" + in.uri
		if !guest || answer != "NEEDS-ACTION" || seen[k] {
			continue
		}
		seen[k] = true
		inv := calInvite{Title: in.summary, Href: in.href(s.prefix), Col: in.col.URI, URI: in.uri, start: in.start}
		if inv.Title == "" {
			inv.Title = "(no title)"
		}
		st := in.start.In(loc)
		if in.allDay {
			inv.When = in.start.Format("Mon, 2 Jan 2006")
		} else {
			inv.When = st.Format("Mon, 2 Jan 2006, 15:04")
		}
		if l := in.ev.prop("ORGANIZER"); l != nil {
			inv.Organizer = lineAttendee(l).Display()
		}
		out = append(out, inv)
	}
	slices.SortStableFunc(out, func(a, b calInvite) int { return a.start.Compare(b.start) })
	if len(out) > 10 {
		out = out[:10]
	}
	return out
}
