package server

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The settings page of one calendar (/index.php/apps/calendar/settings?col=…):
// name and color, sharing, booking pages, import / export, the sync address
// and deleting.

var calSetTmpl = template.Must(template.Must(calTmpl.Clone()).Parse(`
{{define "calsettings"}}{{template "top" .}}
<style>
.cs{max-width:760px}
.cs .bp{padding:10px 0;border-top:1px solid var(--line)}.cs .bp:first-of-type{border-top:0}
.cs .bp-h{display:flex;gap:10px;align-items:center;flex-wrap:wrap}.cs .bp-h b{flex:1;min-width:160px}.cs .bp-h form{margin:0}
.cs .bk-list{margin:6px 0 0;padding-left:18px;font-size:14px}.cs .bk-list a{color:inherit}
.cs .hours{display:grid;grid-template-columns:110px minmax(0,1fr);gap:6px 10px;align-items:center;margin:6px 0 12px}
.cs .hours input{margin:0!important}
.cs .chk{display:flex;gap:8px;align-items:center;margin:4px 0}
.cs .off{opacity:.6}
.cs code.link{font-size:13px}
</style>
<div class="cs">
<div class="crumbs"><a href="{{.Back}}">← Calendar</a></div>
<div class="card"><h1><span class="swatch" style="--ec:{{.Cal.Color}}"></span>{{.Cal.Name}}</h1>
<p class="muted">{{.Cal.Count}} item{{if ne .Cal.Count 1}}s{{end}}{{if .Cal.Owner}} · shared by {{.Cal.Owner}}{{if .Cal.ReadOnly}} · read only{{end}}{{end}}</p>
<form class="row" method="post" action="{{.Self}}"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="col" value="{{.Cal.URI}}"><input type="hidden" name="action" value="update">
<input type="text" name="name" value="{{.Cal.Name}}" required aria-label="Name" style="flex:1;min-width:180px"><input type="color" name="color" value="{{.Cal.Color}}" aria-label="Color"><button class="btn small">Save</button></form>
{{if .Cal.Owner}}<p class="muted">Name and color are only changed for you.</p>{{end}}
</div>

{{if not .Cal.Owner}}<div class="card" id="sharing"><h2>Sharing</h2>
{{range .Cal.Shares}}<div class="row share-row"><span class="grow">{{.UserName}} <span class="muted">({{.User}})</span></span>
<form method="post" action="{{$.Self}}"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="col" value="{{$.Cal.URI}}"><input type="hidden" name="action" value="share-access"><input type="hidden" name="share" value="{{.ID}}">
<select name="access" onchange="this.form.submit()" aria-label="Access for {{.User}}"><option value="read" {{if not .ReadWrite}}selected{{end}}>Can view</option><option value="write" {{if .ReadWrite}}selected{{end}}>Can edit</option></select><noscript><button class="btn small light">Change</button></noscript></form>
<form method="post" action="{{$.Self}}"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="col" value="{{$.Cal.URI}}"><input type="hidden" name="action" value="unshare"><input type="hidden" name="share" value="{{.ID}}"><button class="btn small light">Unshare</button></form></div>
{{else}}<p class="muted">Not shared with anyone.</p>{{end}}
<form class="row" method="post" action="{{.Self}}" style="margin-top:10px"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="col" value="{{.Cal.URI}}"><input type="hidden" name="action" value="share">
<input type="text" name="user" list="cal-users" placeholder="User name" required autocapitalize="none" aria-label="Share with user" style="flex:1;min-width:140px">
<select name="access" aria-label="Access"><option value="read">Can view</option><option value="write">Can edit</option></select>
<button class="btn small">Share</button></form>
<datalist id="cal-users">{{range .Users}}<option value="{{.Username}}">{{.DisplayName}}</option>{{end}}</datalist>
</div>

{{if .CanBook}}<div class="card" id="booking"><h2>Booking pages</h2>
<p class="muted">Let people book a time with you, within the hours you set, when you have nothing else in your calendars. Bookings are added to this calendar.</p>
{{with .Edit}}<form method="post" class="stack" action="{{$.Self}}" style="border:1px solid var(--line);border-radius:10px;padding:14px;margin:10px 0">
<input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="col" value="{{$.Cal.URI}}"><input type="hidden" name="action" value="booking-save"><input type="hidden" name="booking" value="{{.P.ID}}">
<h3 style="margin:0 0 10px">{{if .New}}New booking page{{else}}Edit “{{.P.Title}}”{{end}}</h3>
<label>Title<input type="text" name="title" value="{{.P.Title}}" required maxlength="120" placeholder="e.g. Intro call"></label>
<label>Description (optional)<textarea name="description" rows="2">{{.P.Description}}</textarea></label>
<label>Location or call link (optional)<input type="text" name="location" value="{{.P.Location}}"></label>
<label>Lengths people can choose, in minutes<input type="text" name="durations" value="{{.Durations}}" required placeholder="30, 60"></label>
<b style="font-size:14px">Available hours</b> <span class="muted">(e.g. 09:00-12:00, 13:00-17:00; empty = not bookable that day)</span>
<div class="hours">{{range .Days}}<label for="h{{.Idx}}">{{.Name}}</label><input type="text" id="h{{.Idx}}" name="hours{{.Idx}}" value="{{.Value}}" placeholder="not available">{{end}}</div>
<label>Time zone of these hours<input type="text" name="tz" value="{{.P.TZ}}" required></label>
<div class="frow">
<label>Minimum notice (hours)<input type="text" inputmode="numeric" name="notice" value="{{.NoticeHours}}"></label>
<label>Bookable ahead (days)<input type="text" inputmode="numeric" name="horizon" value="{{.P.Horizon}}"></label>
<label>Start times every (min)<input type="text" inputmode="numeric" name="step" value="{{if .P.Step}}{{.P.Step}}{{end}}" placeholder="length"></label>
</div>
<div class="frow">
<label>Free before (min)<input type="text" inputmode="numeric" name="buf_before" value="{{.P.BufBefore}}"></label>
<label>Free after (min)<input type="text" inputmode="numeric" name="buf_after" value="{{.P.BufAfter}}"></label>
<label>Bookings per day<input type="text" inputmode="numeric" name="max_per_day" value="{{if .P.MaxPerDay}}{{.P.MaxPerDay}}{{end}}" placeholder="no limit"></label>
</div>
<b style="font-size:14px">Check for conflicts in</b>
<div style="margin:4px 0 12px">{{range .Cals}}<input type="hidden" name="cals" value="{{.URI}}"><label class="chk"><input type="checkbox" name="busy" value="{{.URI}}" {{if .Checked}}checked{{end}} {{if .Fixed}}disabled{{end}}><span class="swatch" style="--ec:{{.Color}}"></span>{{.Name}}{{if .Fixed}} <span class="muted">(bookings go here)</span>{{end}}</label>{{end}}</div>
<label>Link name<input type="text" name="slug" value="{{.P.Slug}}" placeholder="chosen from the title" autocapitalize="none" pattern="[a-z0-9][a-z0-9-]{1,62}[a-z0-9]"></label>
<p class="muted" style="margin-top:-6px">The page is at <code class="link">{{.LinkBase}}<i>link-name</i></code></p>
<label class="chk"><input type="checkbox" name="notify" value="1" {{if .P.Notify}}checked{{end}}> Email me about new and cancelled bookings{{if not $.MailOn}} <span class="muted">(needs outgoing email in Administration)</span>{{end}}</label>
<label class="chk"><input type="checkbox" name="enabled" value="1" {{if .P.Enabled}}checked{{end}}> Page is open for bookings</label>
{{if not $.CanInvite}}<p class="muted">People who book get {{if $.MailOn}}a confirmation email{{else}}no email (outgoing email is not set up){{end}}; with Mail set up they get a calendar invitation.</p>{{end}}
<div class="row" style="margin-top:8px"><button class="btn">Save</button><a class="btn light" href="{{$.Self}}?col={{$.Cal.URI}}#booking">Cancel</a></div>
</form>{{end}}
{{range .Pages}}<div class="bp{{if not .P.Enabled}} off{{end}}"><div class="bp-h"><b>{{.P.Title}}</b>
<span class="muted">{{.Durs}}{{if not .P.Enabled}} · closed{{end}}</span>
<a class="btn small light" href="{{.Link}}" target="_blank" rel="noopener">Open</a>
<a class="btn small light" href="{{.EditHref}}">Edit</a>
<form method="post" action="{{$.Self}}" onsubmit="return confirm('Delete the booking page {{.P.Title}}? Booked appointments stay in the calendar.')"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="col" value="{{$.Cal.URI}}"><input type="hidden" name="action" value="booking-delete"><input type="hidden" name="booking" value="{{.P.ID}}"><button class="btn small light">Delete</button></form></div>
<div class="muted" style="margin-top:4px"><code class="link">{{.Full}}</code></div>
{{if .Upcoming}}<ul class="bk-list">{{range .Upcoming}}<li><a href="{{.Href}}">{{.When}}</a> · {{.Name}} <span class="muted">{{.Email}}</span></li>{{end}}</ul>{{end}}
</div>{{else}}{{if not .Edit}}<p class="muted">No booking pages yet.</p>{{end}}{{end}}
{{if not .Edit}}<a class="btn small" href="{{.Self}}?col={{.Cal.URI}}&amp;booking=new#booking">New booking page</a>{{end}}
</div>{{end}}{{end}}

<div class="card"><h2>Import and export</h2>
{{if not .Cal.ReadOnly}}<form data-import class="row" method="post" enctype="multipart/form-data" action="{{.Prefix}}/index.php/apps/calendar/import"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="col" value="{{.Cal.URI}}"><input type="hidden" name="back" value="{{.Self}}?col={{.Cal.URI}}">
<input type="file" name="file" accept=".ics,text/calendar" required><button class="btn small light">Import .ics</button></form>{{end}}
<p><a class="btn small light" href="{{.Cal.ExportHref}}">Export .ics</a></p>
<p class="muted">Sync address (CalDAV): <code>{{.Cal.DavURL}}</code></p>
</div>

<div class="card">
{{if .Cal.Owner}}<form method="post" action="{{.Self}}" onsubmit="return confirm('Remove {{.Cal.Name}} from your calendars? {{.Cal.Owner}} keeps it; you can be invited again.')"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="col" value="{{.Cal.URI}}"><input type="hidden" name="action" value="delete"><button class="btn danger">Remove from my calendars</button></form>
{{else}}<form method="post" action="{{.Self}}" onsubmit="return confirm('Delete the calendar {{.Cal.Name}} with all its {{.Cal.Count}} items? Synced devices will remove it too{{if .Cal.Shares}}, also for the people it is shared with{{end}}{{if .Pages}}, and its booking pages{{end}}.')"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="col" value="{{.Cal.URI}}"><input type="hidden" name="action" value="delete"><button class="btn danger">Delete calendar</button></form>{{end}}
</div>
</div>
{{template "bottom" .}}{{end}}
`))

type bookingRow struct {
	P                          *bookingPage
	Link, Full, EditHref, Durs string
	Upcoming                   []bookingItem
}

type bookingItem struct{ When, Name, Email, Href string }

type busyCal struct {
	URI, Name, Color string
	Checked, Fixed   bool
}

type dayHours struct {
	Idx         int
	Name, Value string
}

type bookingEdit struct {
	P                   *bookingPage
	New                 bool
	Durations, LinkBase string
	NoticeHours         int
	Days                []dayHours
	Cals                []busyCal
}

type calSettingsPage struct {
	webPage
	Cal                        calRow
	Users                      []*User
	Back, Self                 string
	CanBook, MailOn, CanInvite bool
	Pages                      []bookingRow
	Edit                       *bookingEdit
}

// handleCalSettings serves the settings page of one calendar.
func (s *Server) handleCalSettings(w http.ResponseWriter, r *http.Request) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	u := ws.user
	self := s.prefix + calURL + "settings"
	c, _ := s.getCollection(u, kindCal, r.FormValue("col"))
	if c == nil {
		redirectWith(w, r, s.prefix+calURL, "", errors.New("calendar not found"))
		return
	}
	back := self + "?col=" + url.QueryEscape(c.URI)
	var formErr error
	var formPage *bookingPage
	if r.Method == http.MethodPost {
		if !ws.csrfOK(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		var msg string
		var err error
		switch r.FormValue("action") {
		case "share", "share-access", "unshare":
			msg, err = s.calShareAction(u, r)
			back += "#sharing"
		case "delete":
			msg, err = s.collectionAction(u, kindCal, r)
			if err == nil {
				back = s.prefix + calURL
			}
		case "booking-save":
			if c.shared() {
				err = errors.New("booking pages are only for your own calendars")
				break
			}
			id, _ := strconv.ParseInt(r.FormValue("booking"), 10, 64)
			loc, _ := s.webTZ(u)
			p := defaultBookingPage(u, c, loc.String())
			if id != 0 {
				if p = s.bookingPage(`id=? AND user_id=?`, id, u.ID); p == nil {
					err = errors.New("booking page not found")
					break
				}
			}
			r.ParseForm()
			if err = s.bookingFromForm(u, p, r); err == nil {
				err = s.saveBookingPage(p)
			}
			if err != nil {
				formErr, formPage = err, p
				break
			}
			msg, back = "Booking page saved.", back+"#booking"
		case "booking-delete":
			id, _ := strconv.ParseInt(r.FormValue("booking"), 10, 64)
			if err = s.deleteBookingPage(u, id); err == nil {
				msg = "Booking page deleted."
			}
			back += "#booking"
		default:
			msg, err = s.collectionAction(u, kindCal, r)
		}
		if formErr == nil {
			redirectWith(w, r, back, msg, err)
			return
		}
	}

	page := calSettingsPage{webPage: s.newWebPage(ws, c.DisplayName, "calendar"), Back: s.prefix + calURL, Self: self,
		MailOn: s.smtp().enabled(), CanInvite: s.schedulingOn() && len(s.myAddresses(u)) > 0}
	page.Msg, page.Err = r.URL.Query().Get("msg"), r.URL.Query().Get("err")
	page.Cal = calRow{URI: c.URI, Name: c.DisplayName, Color: webColor(c.Color), Events: hasEvents(c),
		ExportHref: s.prefix + calURL + "export?col=" + url.QueryEscape(c.URI), DavURL: s.collectionHref(u, c)}
	if page.Cal.Name == "" {
		page.Cal.Name = c.URI
	}
	page.Title = page.Cal.Name
	s.db.QueryRow(`SELECT COUNT(*) FROM objects WHERE collection_id=?`, c.ID).Scan(&page.Cal.Count)
	if c.shared() {
		page.Cal.Owner, page.Cal.ReadOnly = c.OwnerName, c.ReadOnly
	} else {
		page.Cal.Shares, _ = s.collectionShares(c)
		page.CanBook = page.Cal.Events
		if users, err := s.ListUsers(); err == nil {
			for _, x := range users {
				if x.ID != u.ID && !x.Limited {
					page.Users = append(page.Users, x)
				}
			}
		}
	}

	if page.CanBook {
		pages, _ := s.bookingPages(`user_id=? AND collection_id=?`, u.ID, c.ID)
		base := s.linkBase(r) + bookURL
		for _, p := range pages {
			row := bookingRow{P: p, Link: s.prefix + bookURL + p.Slug, Full: base + p.Slug,
				EditHref: self + "?col=" + url.QueryEscape(c.URI) + "&booking=" + strconv.FormatInt(p.ID, 10) + "#booking"}
			var ds []string
			for _, d := range p.Durations {
				ds = append(ds, durLabel(d))
			}
			row.Durs = strings.Join(ds, ", ")
			loc, _ := s.webTZ(u)
			for _, b := range s.upcomingBookings(p, u) {
				row.Upcoming = append(row.Upcoming, bookingItem{When: b.Start.In(loc).Format("Mon, 2 Jan 15:04"), Name: b.Name, Email: b.Email,
					Href: s.prefix + calURL + "event?col=" + url.QueryEscape(c.URI) + "&uri=" + url.QueryEscape(b.URI)})
			}
			page.Pages = append(page.Pages, row)
		}
		edit := formPage
		if edit == nil {
			switch id := r.URL.Query().Get("booking"); id {
			case "":
			case "new":
				loc, _ := s.webTZ(u)
				edit = defaultBookingPage(u, c, loc.String())
			default:
				n, _ := strconv.ParseInt(id, 10, 64)
				edit = s.bookingPage(`id=? AND user_id=? AND collection_id=?`, n, u.ID, c.ID)
			}
		}
		if edit != nil {
			page.Edit = s.bookingEditView(u, c, edit, base)
		}
	}
	status := http.StatusOK
	if formErr != nil {
		page.Err, page.Msg = formErr.Error(), ""
		status = http.StatusBadRequest
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := calSetTmpl.ExecuteTemplate(w, "calsettings", page); err != nil {
		s.log.Printf("template calsettings: %v", err)
	}
}

func (s *Server) bookingEditView(u *User, c *collection, p *bookingPage, linkBase string) *bookingEdit {
	e := &bookingEdit{P: p, New: p.ID == 0, LinkBase: linkBase, NoticeHours: p.Notice / 60}
	ds := make([]string, len(p.Durations))
	for i, d := range p.Durations {
		ds[i] = strconv.Itoa(d)
	}
	e.Durations = strings.Join(ds, ", ")
	for _, d := range []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday, time.Sunday} {
		e.Days = append(e.Days, dayHours{Idx: int(d), Name: d.String(), Value: p.Hours[d]})
	}
	cols, _ := s.listCollections(u, kindCal)
	for _, x := range cols {
		if !hasEvents(x) {
			continue
		}
		name := x.DisplayName
		if name == "" {
			name = x.URI
		}
		fixed := x.ID == c.ID && !x.shared()
		e.Cals = append(e.Cals, busyCal{URI: x.URI, Name: name, Color: webColor(x.Color), Fixed: fixed, Checked: fixed || !slices.Contains(p.FreeCals, x.URI)})
	}
	return e
}
