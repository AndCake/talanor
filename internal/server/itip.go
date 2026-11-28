package server

import (
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Scheduling: invitations between calendars by email (iTIP over iMIP,
// RFC 5546 / 6047), done by the server like CalDAV "implicit scheduling"
// (RFC 6638).
//
// Outgoing: every change to an event made through CalDAV, the web
// calendar or an answer to an invitation is compared with the previous
// version (planSchedule). The organizer's changes become REQUEST / CANCEL
// messages for the guests, a guest's changed answer becomes a REPLY to the
// organizer. The messages are published as EventCalendarITIP; the Mail
// module sends them.
//
// Incoming: the Mail module hands invitation emails to Calendar.Process,
// which adds or updates the event (REQUEST), marks it cancelled (CANCEL) or
// records a guest's answer (REPLY), but only when the message comes from the
// organizer (or that guest). Writes made by Process never schedule anything.

// EventCalendarITIP is published for every scheduling message to send
// (Data: *ITIP, UserID: the calendar's owner).
const EventCalendarITIP = "calendar.itip"

// ITIP is a scheduling message to be sent by email.
type ITIP struct {
	Method      string   // REQUEST, CANCEL or REPLY
	From        string   // address of the organizer (REQUEST, CANCEL) or the answering guest (REPLY)
	To          []string // recipient addresses
	ICS         string   // the iCalendar object with METHOD
	UID         string
	Summary     string
	Location    string
	Description string
	Start       time.Time // first occurrence (dates of all-day events at midnight UTC)
	AllDay      bool
	Updated     bool   // REQUEST for an event the guests were invited to before
	PartStat    string // REPLY: the answer (ACCEPTED, TENTATIVE, DECLINED)
	Occurrence  bool   // the message is about one occurrence of a repeating event
}

// Attendee is a guest (or the organizer) of an event.
type Attendee struct {
	Name   string `json:"name,omitempty"`
	Email  string `json:"email"`
	Status string `json:"status,omitempty"` // ACCEPTED, DECLINED, TENTATIVE, NEEDS-ACTION, DELEGATED
	Role   string `json:"role,omitempty"`
}

// Label is the answer in words.
func (a Attendee) Label() string {
	switch a.Status {
	case "ACCEPTED":
		return "accepted"
	case "DECLINED":
		return "declined"
	case "TENTATIVE":
		return "maybe"
	case "DELEGATED":
		return "delegated"
	}
	return "not answered yet"
}

// Icon is a one-character mark for the answer.
func (a Attendee) Icon() string {
	switch a.Status {
	case "ACCEPTED":
		return "✓"
	case "DECLINED":
		return "✗"
	case "TENTATIVE":
		return "~"
	}
	return "?"
}

// Display is the name, or the address.
func (a Attendee) Display() string {
	if a.Name != "" {
		return a.Name
	}
	return a.Email
}

// --- addresses ---

// AddAddresses registers where users' email addresses come from (the Mail
// module: username@domain and aliases). Scheduling is on once a source is
// registered; the first address is used as organizer of new invitations.
func (h *Host) AddAddresses(fn func(u *User) []string) {
	h.s.addrSources = append(h.s.addrSources, fn)
}

func (s *Server) schedulingOn() bool { return len(s.addrSources) > 0 }

// myAddresses are the user's addresses, lower case, first the preferred one.
func (s *Server) myAddresses(u *User) []string {
	var out []string
	add := func(a string) {
		a = strings.ToLower(strings.TrimSpace(a))
		if a != "" && strings.Contains(a, "@") && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	for _, fn := range s.addrSources {
		for _, a := range fn(u) {
			add(a)
		}
	}
	add(u.Email)
	return out
}

// calAddr is the email address of an ORGANIZER / ATTENDEE line.
func calAddr(l *vline) string {
	if l == nil {
		return ""
	}
	v := strings.TrimSpace(l.Value)
	if len(v) >= 7 && strings.EqualFold(v[:7], "mailto:") {
		v = v[7:]
	}
	return strings.ToLower(strings.TrimSpace(v))
}

func partstat(l *vline) string {
	if l == nil {
		return ""
	}
	if p := strings.ToUpper(l.param("PARTSTAT")); p != "" {
		return p
	}
	return "NEEDS-ACTION"
}

func lineAttendee(l *vline) Attendee {
	return Attendee{Name: l.param("CN"), Email: calAddr(l), Status: partstat(l), Role: strings.ToUpper(l.param("ROLE"))}
}

func organizerOf(ev *vnode) string {
	if ev == nil {
		return ""
	}
	return calAddr(ev.prop("ORGANIZER"))
}

// attendeeLine returns the ATTENDEE line of one of addrs.
func attendeeLine(ev *vnode, addrs []string) *vline {
	if ev == nil {
		return nil
	}
	for _, l := range ev.props("ATTENDEE") {
		if slices.Contains(addrs, calAddr(l)) {
			return l
		}
	}
	return nil
}

func eventStatus(ev *vnode) string {
	if ev == nil {
		return ""
	}
	return strings.ToUpper(strings.TrimSpace(ev.text("STATUS")))
}

func sequence(ev *vnode) int {
	if ev == nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(ev.text("SEQUENCE")))
	return n
}

func cloneNode(n *vnode) *vnode {
	c, err := parseVObject(n.String(), n.Name)
	if err != nil {
		return &vnode{Name: n.Name}
	}
	return c
}

var (
	timeProps   = []string{"DTSTART", "DTEND", "DURATION", "RRULE", "RDATE"}
	detailProps = []string{"SUMMARY", "LOCATION", "DESCRIPTION", "STATUS"}
)

// changed tells whether any of the properties differ.
func changed(a, b *vnode, names []string) bool {
	for _, n := range names {
		var x, y []string
		for _, l := range a.props(n) {
			x = append(x, strings.Join(paramPairs(l), ";")+":"+l.Value)
		}
		for _, l := range b.props(n) {
			y = append(y, strings.Join(paramPairs(l), ";")+":"+l.Value)
		}
		if !slices.Equal(x, y) {
			return true
		}
	}
	return false
}

func paramPairs(l *vline) []string {
	var out []string
	for _, p := range l.Params {
		out = append(out, p.Name+"="+strings.Join(p.Values, ","))
	}
	slices.Sort(out)
	return out
}

// overrideKeys describes the moved / changed occurrences of an event.
func overrideKeys(cal *vnode) []string {
	if cal == nil {
		return nil
	}
	_, ovs := splitEvents(cal)
	var out []string
	for _, o := range ovs {
		k := o.prop("RECURRENCE-ID").Value
		for _, n := range append(slices.Clone(timeProps), detailProps...) {
			for _, l := range o.props(n) {
				k += "|" + n + ":" + l.Value
			}
		}
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// exdates are the excluded occurrences as (value, params) keyed by value.
func exdates(ev *vnode) map[string]*vline {
	out := map[string]*vline{}
	if ev == nil {
		return out
	}
	for _, l := range ev.props("EXDATE") {
		for _, v := range strings.Split(l.Value, ",") {
			if v = strings.TrimSpace(v); v != "" {
				out[v] = &vline{Name: "RECURRENCE-ID", Params: slices.Clone(l.Params), Value: v}
			}
		}
	}
	return out
}

// itipCalendar builds a VCALENDAR with METHOD around events, with the
// time zones they use.
func itipCalendar(method string, src *vnode, events ...*vnode) string {
	out := &vnode{Name: "VCALENDAR", Props: []*vline{
		newVLine("VERSION", "2.0"), newVLine("PRODID", "-//talanor//Calendar//EN"), newVLine("METHOD", method)}}
	tzids := map[string]bool{}
	for _, ev := range events {
		for _, l := range ev.Props {
			if t := l.param("TZID"); t != "" {
				tzids[t] = true
			}
		}
	}
	if src != nil {
		for _, tz := range src.children("VTIMEZONE") {
			if tzids[tz.text("TZID")] {
				out.Children = append(out.Children, tz)
			}
		}
	}
	out.Children = append(out.Children, events...)
	return out.String()
}

func utcStamp() string { return time.Now().UTC().Format("20060102T150405Z") }

// fillITIP sets the descriptive fields of a message from an event.
func fillITIP(m *ITIP, ev *vnode) *ITIP {
	m.UID, m.Summary, m.Location, m.Description = ev.text("UID"), ev.text("SUMMARY"), ev.text("LOCATION"), ev.text("DESCRIPTION")
	if l := ev.prop("RECURRENCE-ID"); l != nil {
		m.Occurrence = true
		if t, allDay, ok := lineTime(l, time.UTC); ok {
			m.Start, m.AllDay = t, allDay
		}
	}
	if m.Start.IsZero() {
		if t, allDay, ok := lineTime(ev.prop("DTSTART"), time.UTC); ok {
			m.Start, m.AllDay = t, allDay
		}
	}
	return m
}

// --- outgoing ---

// calOwner is the user whose calendar c is (the scheduling identity).
func (s *Server) calOwner(u *User, c *collection) *User {
	if c != nil && c.shared() {
		if o, err := s.UserByName(c.Owner); err == nil {
			return o
		}
	}
	return u
}

// planSchedule compares two versions of a calendar object of owner ("" =
// does not exist) and returns the data to store (sequence numbers and
// answers adjusted) and the messages to send after storing it.
func (s *Server) planSchedule(owner *User, oldData, newData string) (string, []*ITIP) {
	if !s.schedulingOn() || owner == nil {
		return newData, nil
	}
	var oldCal, newCal, oldM, newM *vnode
	if oldData != "" {
		if c, err := parseVObject(oldData, "VCALENDAR"); err == nil {
			oldCal = c
			oldM, _ = splitEvents(c)
		}
	}
	if newData != "" {
		c, err := parseVObject(newData, "VCALENDAR")
		if err != nil {
			return newData, nil
		}
		newCal = c
		newM, _ = splitEvents(c)
	}
	ref := newM
	if ref == nil {
		ref = oldM
	}
	org := organizerOf(ref)
	if org == "" {
		return newData, nil
	}
	mine := s.myAddresses(owner)
	if slices.Contains(mine, org) {
		return s.planOrganizer(mine, org, oldCal, newCal, oldM, newM, newData)
	}
	return newData, planAttendee(mine, org, oldCal, newCal, oldM, newM)
}

// guests are the ATTENDEE lines the server schedules for, by address.
func guests(ev *vnode, mine []string) map[string]*vline {
	out := map[string]*vline{}
	if ev == nil {
		return out
	}
	for _, l := range ev.props("ATTENDEE") {
		a := calAddr(l)
		if a == "" || !strings.Contains(a, "@") || slices.Contains(mine, a) || strings.EqualFold(l.param("SCHEDULE-AGENT"), "CLIENT") {
			continue
		}
		if strings.EqualFold(l.param("CUTYPE"), "ROOM") || strings.EqualFold(l.param("CUTYPE"), "RESOURCE") {
			continue
		}
		out[a] = l
	}
	return out
}

func sortedKeys(m map[string]*vline) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (s *Server) planOrganizer(mine []string, org string, oldCal, newCal, oldM, newM *vnode, newData string) (string, []*ITIP) {
	var msgs []*ITIP
	og, ng := guests(oldM, mine), guests(newM, mine)
	cancel := func(cal, ev *vnode, to []string) {
		if len(to) == 0 {
			return
		}
		c := cloneNode(ev)
		c.removeProps("RRULE")
		c.removeProps("RDATE")
		c.removeProps("EXDATE")
		c.Children = nil
		c.setProp("STATUS", newVLine("STATUS", "CANCELLED"))
		c.setProp("SEQUENCE", newVLine("SEQUENCE", strconv.Itoa(sequence(ev)+1)))
		c.setProp("DTSTAMP", newVLine("DTSTAMP", utcStamp()))
		if ev.prop("RRULE") != nil {
			c.Props = append(c.Props, ev.props("RRULE")...)
		}
		msgs = append(msgs, fillITIP(&ITIP{Method: "CANCEL", From: org, To: to, ICS: itipCalendar("CANCEL", cal, c)}, c))
	}
	if newM == nil { // deleted
		if oldM != nil && eventStatus(oldM) != "CANCELLED" {
			cancel(oldCal, oldM, sortedKeys(og))
		}
		return newData, msgs
	}
	all := ng
	if eventStatus(newM) == "CANCELLED" {
		if oldM == nil || eventStatus(oldM) != "CANCELLED" {
			merged := map[string]*vline{}
			for k, v := range og {
				merged[k] = v
			}
			for k, v := range ng {
				merged[k] = v
			}
			cancel(newCal, newM, sortedKeys(merged))
		}
		return newData, msgs
	}
	adjusted := false
	timeChg := oldM != nil && (changed(oldM, newM, timeProps) || !slices.Equal(overrideKeys(oldCal), overrideKeys(newCal)))
	detChg := oldM != nil && changed(oldM, newM, detailProps)
	if (timeChg || detChg) && sequence(newM) <= sequence(oldM) {
		newM.setProp("SEQUENCE", newVLine("SEQUENCE", strconv.Itoa(sequence(oldM)+1)))
		adjusted = true
	}
	for a, l := range ng {
		_, known := og[a]
		if (timeChg && partstat(l) != "NEEDS-ACTION") || (!known && l.param("PARTSTAT") == "") {
			l.setParam("PARTSTAT", "NEEDS-ACTION")
			l.setParam("RSVP", "TRUE")
			adjusted = true
		}
	}
	if adjusted {
		newData = newCal.String()
	}
	// Guests that were removed.
	var removed []string
	for a := range og {
		if _, ok := ng[a]; !ok {
			removed = append(removed, a)
		}
	}
	slices.Sort(removed)
	if len(removed) > 0 {
		cancel(newCal, newM, removed)
	}
	// Occurrences that were deleted.
	if len(all) > 0 {
		oldEx := exdates(oldM)
		newEx := exdates(newM)
		var keys []string
		for k := range newEx {
			if _, ok := oldEx[k]; !ok {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			c := cloneNode(newM)
			for _, n := range []string{"RRULE", "RDATE", "EXDATE"} {
				c.removeProps(n)
			}
			c.Children = nil
			c.Props = append(c.Props, newEx[k])
			c.setProp("STATUS", newVLine("STATUS", "CANCELLED"))
			c.setProp("DTSTAMP", newVLine("DTSTAMP", utcStamp()))
			msgs = append(msgs, fillITIP(&ITIP{Method: "CANCEL", From: org, To: sortedKeys(all), ICS: itipCalendar("CANCEL", newCal, c)}, c))
		}
	}
	// Invitations: everybody after a change, otherwise the new guests.
	var to []string
	for a := range ng {
		if _, known := og[a]; !known || timeChg || detChg {
			to = append(to, a)
		}
	}
	slices.Sort(to)
	if len(to) > 0 {
		evs := []*vnode{}
		for _, ch := range newCal.children("VEVENT") {
			c := cloneNode(ch)
			c.setProp("DTSTAMP", newVLine("DTSTAMP", utcStamp()))
			evs = append(evs, c)
		}
		msgs = append(msgs, fillITIP(&ITIP{Method: "REQUEST", From: org, To: to, ICS: itipCalendar("REQUEST", newCal, evs...),
			Updated: oldM != nil && (timeChg || detChg)}, newM))
	}
	return newData, msgs
}

// reply builds a REPLY for ev (the master or one occurrence) with my answer.
func reply(cal, ev *vnode, me *vline, ps, org string) *ITIP {
	c := &vnode{Name: "VEVENT"}
	for _, n := range []string{"UID", "SEQUENCE", "RECURRENCE-ID", "DTSTART", "DTEND", "DURATION", "SUMMARY", "LOCATION", "ORGANIZER"} {
		for _, l := range ev.props(n) {
			c.Props = append(c.Props, l)
		}
	}
	c.Props = append(c.Props, newVLine("DTSTAMP", utcStamp()))
	a := &vline{Name: "ATTENDEE", Params: slices.Clone(me.Params), Value: me.Value}
	a.setParam("PARTSTAT", ps)
	a.delParam("RSVP")
	c.Props = append(c.Props, a)
	return fillITIP(&ITIP{Method: "REPLY", From: calAddr(me), To: []string{org}, ICS: itipCalendar("REPLY", cal, c), PartStat: ps}, c)
}

func planAttendee(mine []string, org string, oldCal, newCal, oldM, newM *vnode) []*ITIP {
	if newM == nil { // deleted: decline, unless it was cancelled or declined anyway
		me := attendeeLine(oldM, mine)
		if me == nil || eventStatus(oldM) == "CANCELLED" || partstat(me) == "DECLINED" {
			return nil
		}
		return []*ITIP{reply(oldCal, oldM, me, "DECLINED", org)}
	}
	var msgs []*ITIP
	if me := attendeeLine(newM, mine); me != nil {
		was := "NEEDS-ACTION"
		if old := attendeeLine(oldM, mine); old != nil {
			was = partstat(old)
		}
		if ps := partstat(me); ps != was && ps != "NEEDS-ACTION" {
			msgs = append(msgs, reply(newCal, newM, me, ps, org))
		}
	}
	// Answers for single occurrences.
	oldOv := map[string]*vnode{}
	if oldCal != nil {
		_, ovs := splitEvents(oldCal)
		for _, o := range ovs {
			oldOv[o.prop("RECURRENCE-ID").Value] = o
		}
	}
	_, ovs := splitEvents(newCal)
	for _, o := range ovs {
		me := attendeeLine(o, mine)
		if me == nil {
			continue
		}
		was := ""
		if prev := oldOv[o.prop("RECURRENCE-ID").Value]; prev != nil {
			was = partstat(attendeeLine(prev, mine))
		} else if m := attendeeLine(newM, mine); m != nil {
			was = partstat(m)
		}
		if ps := partstat(me); ps != was && ps != "NEEDS-ACTION" {
			msgs = append(msgs, reply(newCal, o, me, ps, org))
		}
	}
	return msgs
}

func (s *Server) publishITIP(owner *User, msgs []*ITIP) {
	loc, _ := s.webTZ(owner)
	for _, m := range msgs {
		if !m.AllDay && !m.Start.IsZero() {
			m.Start = m.Start.In(loc) // shown in the sender's time zone
		}
		s.events.Publish(Event{Topic: EventCalendarITIP, UserID: owner.ID, Source: "calendar", Data: m})
	}
}

// storeScheduled stores a new version of a calendar object of owner and
// sends the scheduling messages the change causes.
func (s *Server) storeScheduled(owner *User, old, data string, store func(data string) error) error {
	data, msgs := s.planSchedule(owner, old, data)
	if err := store(data); err != nil {
		return err
	}
	s.publishITIP(owner, msgs)
	return nil
}

// --- incoming ---

// Calendar gives a module access to a user's calendars for scheduling.
type Calendar struct {
	s *Server
	u *User
}

// Calendar returns the scheduling access for u.
func (h *Host) Calendar(u *User) *Calendar { return &Calendar{s: h.s, u: u} }

// Invite describes a scheduling message and how it relates to the user's
// calendar.
type Invite struct {
	Method      string     `json:"method"`
	UID         string     `json:"uid"`
	Summary     string     `json:"summary"`
	Location    string     `json:"location,omitempty"`
	Description string     `json:"description,omitempty"`
	Start       int64      `json:"start"` // all-day events: midnight UTC of the date
	End         int64      `json:"end"`
	AllDay      bool       `json:"allDay"`
	Recurring   bool       `json:"recurring,omitempty"`
	Occurrence  bool       `json:"occurrence,omitempty"` // about one occurrence only
	Organizer   Attendee   `json:"organizer"`
	Attendees   []Attendee `json:"attendees"`
	Replier     *Attendee  `json:"replier,omitempty"` // REPLY: who answered
	MyAddress   string     `json:"myAddress,omitempty"`
	MyStatus    string     `json:"myStatus,omitempty"`
	// State: new (not in the calendar yet), updated (newer than the
	// calendar's version), current, outdated, cancelled, pending (CANCEL or
	// REPLY not applied yet), missing (the event is not in the calendar).
	State     string   `json:"state"`
	Trusted   bool     `json:"trusted"` // sent by the organizer (or the answering guest)
	EventURL  string   `json:"eventUrl,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"`
}

var errNoEvent = errors.New("the calendar data contains no event")

func parseITIP(ics []byte) (string, *vnode, error) {
	roots, err := parseVObjects(string(ics))
	if err != nil {
		return "", nil, err
	}
	for _, r := range roots {
		if r.Name == "VCALENDAR" {
			if len(r.children("VEVENT")) == 0 {
				return "", nil, errNoEvent
			}
			m := strings.ToUpper(strings.TrimSpace(r.text("METHOD")))
			if m == "" {
				m = "PUBLISH"
			}
			return m, r, nil
		}
	}
	return "", nil, errNoEvent
}

// find returns the user's stored event with this UID (in a calendar the
// user may change).
func (c *Calendar) find(uid string) (*collection, *pimObject) {
	if uid == "" {
		return nil, nil
	}
	cols, err := c.s.listCollections(c.u, kindCal)
	if err != nil {
		return nil, nil
	}
	for _, col := range cols {
		if col.ReadOnly {
			continue
		}
		var uri string
		if c.s.db.QueryRow(`SELECT uri FROM objects WHERE collection_id=? AND uid=?`, col.ID, uid).Scan(&uri) != nil {
			continue
		}
		if o, err := c.s.getObject(col, uri); err == nil && o != nil {
			return col, o
		}
	}
	return nil, nil
}

// defaultCalendar is where new invitations go: the first own calendar with events.
func (c *Calendar) defaultCalendar() *collection {
	cols, _ := c.s.listCollections(c.u, kindCal)
	for _, col := range cols {
		if !col.ReadOnly && !col.shared() && hasEvents(col) {
			return col
		}
	}
	for _, col := range cols {
		if !col.ReadOnly && hasEvents(col) {
			return col
		}
	}
	return nil
}

func (c *Calendar) eventURL(col *collection, o *pimObject) string {
	return c.s.prefix + calURL + "event?col=" + url.QueryEscape(col.URI) + "&uri=" + url.QueryEscape(o.URI)
}

// Inspect describes an iTIP message without changing anything. sender is
// the email's From address.
func (c *Calendar) Inspect(ics []byte, sender string) (*Invite, error) {
	method, cal, err := parseITIP(ics)
	if err != nil {
		return nil, err
	}
	master, ovs := splitEvents(cal)
	ev := master
	if ev == nil {
		ev = ovs[0]
	}
	mine := c.s.myAddresses(c.u)
	inv := &Invite{Method: method, UID: ev.text("UID"), Summary: ev.text("SUMMARY"), Location: ev.text("LOCATION"),
		Description: ev.text("DESCRIPTION"), Recurring: ev.prop("RRULE") != nil, Occurrence: master == nil, Attendees: []Attendee{}}
	if l := ev.prop("ORGANIZER"); l != nil {
		inv.Organizer = lineAttendee(l)
		inv.Organizer.Status = ""
	}
	for _, l := range ev.props("ATTENDEE") {
		a := lineAttendee(l)
		inv.Attendees = append(inv.Attendees, a)
		if inv.MyAddress == "" && slices.Contains(mine, a.Email) {
			inv.MyAddress, inv.MyStatus = a.Email, a.Status
		}
	}
	loc, _ := c.s.webTZ(c.u)
	if st, allDay, ok := lineTime(ev.prop("DTSTART"), loc); ok {
		en := eventEnd(ev, st, allDay, loc)
		inv.AllDay = allDay
		if allDay {
			inv.Start = time.Date(st.Year(), st.Month(), st.Day(), 0, 0, 0, 0, time.UTC).Unix()
			inv.End = time.Date(en.Year(), en.Month(), en.Day(), 0, 0, 0, 0, time.UTC).Unix()
		} else {
			inv.Start, inv.End = st.Unix(), en.Unix()
		}
	}
	sender = strings.ToLower(strings.TrimSpace(sender))
	switch method {
	case "REQUEST", "CANCEL", "ADD":
		inv.Trusted = inv.Organizer.Email != "" && sender == inv.Organizer.Email
	case "REPLY":
		if l := ev.prop("ATTENDEE"); l != nil {
			a := lineAttendee(l)
			inv.Replier = &a
			inv.Trusted = sender == a.Email
		}
	}
	col, o := c.find(inv.UID)
	if o == nil {
		switch method {
		case "REQUEST", "ADD", "PUBLISH":
			inv.State = "new"
		default:
			inv.State = "missing"
		}
		c.conflicts(inv, nil, nil, loc)
		return inv, nil
	}
	inv.EventURL = c.eventURL(col, o)
	stored, err := parseVObject(o.Data, "VCALENDAR")
	if err != nil {
		return inv, nil
	}
	sm, sovs := splitEvents(stored)
	if sm == nil && len(sovs) > 0 {
		sm = sovs[0]
	}
	if me := attendeeLine(sm, mine); me != nil && method != "REPLY" {
		inv.MyAddress, inv.MyStatus = calAddr(me), partstat(me)
	}
	switch method {
	case "REQUEST", "ADD", "PUBLISH":
		inSeq, stSeq := sequence(ev), sequence(sm)
		switch {
		case eventStatus(sm) == "CANCELLED":
			inv.State = "cancelled"
		case master == nil:
			inv.State = "updated" // one occurrence: merged on Process
			for _, so := range sovs {
				if so.prop("RECURRENCE-ID").Value == ev.prop("RECURRENCE-ID").Value && sequence(so) >= inSeq && !changed(so, ev, timeProps) {
					inv.State = "current"
				}
			}
		case inSeq < stSeq:
			inv.State = "outdated"
		case inSeq > stSeq || ev.text("DTSTAMP") > sm.text("DTSTAMP") && changed(sm, ev, append(slices.Clone(timeProps), detailProps...)):
			inv.State = "updated"
		default:
			inv.State = "current"
		}
	case "CANCEL":
		inv.State = "pending"
		if master != nil && eventStatus(sm) == "CANCELLED" {
			inv.State = "cancelled"
		}
		if master == nil {
			rid := ev.prop("RECURRENCE-ID").Value
			if _, ok := exdates(sm)[rid]; ok {
				inv.State = "cancelled"
			}
			for _, so := range sovs {
				if so.prop("RECURRENCE-ID").Value == rid && eventStatus(so) == "CANCELLED" {
					inv.State = "cancelled"
				}
			}
		}
	case "REPLY":
		// Show the guest list as it is in the calendar.
		inv.Attendees = []Attendee{}
		for _, l := range sm.props("ATTENDEE") {
			inv.Attendees = append(inv.Attendees, lineAttendee(l))
		}
		inv.State = "current"
		if inv.Replier != nil {
			cur := attendeeLine(sm, []string{inv.Replier.Email})
			if cur == nil || partstat(cur) != inv.Replier.Status {
				inv.State = "pending"
			}
		}
	default:
		inv.State = "current"
	}
	c.conflicts(inv, col, o, loc)
	return inv, nil
}

// conflicts lists other events overlapping the (first) occurrence.
func (c *Calendar) conflicts(inv *Invite, col *collection, o *pimObject, loc *time.Location) {
	if inv.Start == 0 || inv.Method == "REPLY" || inv.Method == "CANCEL" {
		return
	}
	from, to := time.Unix(inv.Start, 0), time.Unix(inv.End, 0)
	if inv.AllDay {
		from = time.Date(from.UTC().Year(), from.UTC().Month(), from.UTC().Day(), 0, 0, 0, 0, loc)
		to = time.Date(to.UTC().Year(), to.UTC().Month(), to.UTC().Day(), 0, 0, 0, 0, loc)
	}
	if !to.After(from) {
		to = from.Add(time.Minute)
	}
	cols, _ := c.s.listCollections(c.u, kindCal)
	var shown []*collection
	for _, x := range cols {
		if hasEvents(x) {
			shown = append(shown, x)
		}
	}
	mine := c.s.myAddresses(c.u)
	for _, in := range c.s.calInstances(shown, from, to, loc) {
		if (col != nil && in.col.ID == col.ID && in.uri == o.URI) || in.allDay != inv.AllDay || !in.start.Before(to) || !in.end.After(from) {
			continue
		}
		if in.ev != nil {
			if eventStatus(in.ev) == "CANCELLED" || partstat(attendeeLine(in.ev, mine)) == "DECLINED" || in.ev.text("UID") == inv.UID {
				continue
			}
		}
		t := in.summary
		if t == "" {
			t = "(no title)"
		}
		if !slices.Contains(inv.Conflicts, t) && len(inv.Conflicts) < 3 {
			inv.Conflicts = append(inv.Conflicts, t)
		}
	}
}

// Process applies an iTIP message received by email from sender: a new or
// changed invitation is put into the calendar (unanswered), a cancellation
// marks the event cancelled, a guest's answer is recorded. Messages that do
// not come from the organizer (or the answering guest) change nothing.
func (c *Calendar) Process(ics []byte, sender string) (*Invite, error) {
	inv, err := c.Inspect(ics, sender)
	if err != nil || !inv.Trusted {
		return inv, err
	}
	_, cal, _ := parseITIP(ics)
	switch {
	case (inv.Method == "REQUEST" || inv.Method == "ADD") && (inv.State == "new" || inv.State == "updated"):
		err = c.applyRequest(cal)
	case inv.Method == "CANCEL" && inv.State == "pending":
		err = c.applyCancel(cal)
	case inv.Method == "REPLY" && inv.State == "pending":
		err = c.applyReply(cal)
	default:
		return inv, nil
	}
	if err != nil {
		return inv, err
	}
	return c.Inspect(ics, sender)
}

func (c *Calendar) applyRequest(in *vnode) error {
	in = cloneNode(in)
	in.removeProps("METHOD")
	inM, inOv := splitEvents(in)
	ev := inM
	if ev == nil {
		ev = inOv[0]
	}
	uid := ev.text("UID")
	col, o := c.find(uid)
	if o == nil {
		target := c.defaultCalendar()
		if target == nil {
			return errors.New("there is no calendar for events")
		}
		return c.s.storeObject(target, c.s.freeObjectURI(target, uid, ".ics"), in.String(), true)
	}
	st, err := parseVObject(o.Data, "VCALENDAR")
	if err != nil {
		return err
	}
	stM, _ := splitEvents(st)
	mine := c.s.myAddresses(c.u)
	var data string
	if inM != nil {
		if stM != nil {
			// Keep my answer unless the time changed, and my reminders.
			if old := attendeeLine(stM, mine); old != nil && !changed(stM, inM, timeProps) {
				if me := attendeeLine(inM, mine); me != nil {
					me.setParam("PARTSTAT", partstat(old))
					me.delParam("RSVP")
				}
			}
			if len(inM.children("VALARM")) == 0 {
				inM.Children = append(inM.Children, stM.children("VALARM")...)
			}
		}
		data = in.String()
	} else {
		// One occurrence changed: replace that override.
		for _, ov := range inOv {
			rid := ov.prop("RECURRENCE-ID").Value
			kept := st.Children[:0]
			for _, ch := range st.Children {
				if ch.Name == "VEVENT" && ch.prop("RECURRENCE-ID") != nil && ch.prop("RECURRENCE-ID").Value == rid {
					continue
				}
				kept = append(kept, ch)
			}
			st.Children = append(kept, ov)
		}
		have := map[string]bool{}
		for _, tz := range st.children("VTIMEZONE") {
			have[tz.text("TZID")] = true
		}
		for _, tz := range in.children("VTIMEZONE") {
			if !have[tz.text("TZID")] {
				st.Children = append([]*vnode{tz}, st.Children...)
			}
		}
		data = st.String()
	}
	return c.s.storeObject(col, o.URI, data, false)
}

func (c *Calendar) applyCancel(in *vnode) error {
	inM, inOv := splitEvents(in)
	ev := inM
	if ev == nil {
		ev = inOv[0]
	}
	col, o := c.find(ev.text("UID"))
	if o == nil {
		return nil
	}
	st, err := parseVObject(o.Data, "VCALENDAR")
	if err != nil {
		return err
	}
	stM, stOv := splitEvents(st)
	if inM != nil || stM == nil {
		target := stM
		if target == nil {
			target = stOv[0]
		}
		target.setProp("STATUS", newVLine("STATUS", "CANCELLED"))
		if sequence(ev) > sequence(target) {
			target.setProp("SEQUENCE", newVLine("SEQUENCE", strconv.Itoa(sequence(ev))))
		}
	} else {
		for _, ov := range inOv {
			rid := ov.prop("RECURRENCE-ID")
			done := false
			for _, so := range stOv {
				if so.prop("RECURRENCE-ID").Value == rid.Value {
					so.setProp("STATUS", newVLine("STATUS", "CANCELLED"))
					done = true
				}
			}
			if !done {
				stM.Props = append(stM.Props, &vline{Name: "EXDATE", Params: slices.Clone(rid.Params), Value: rid.Value})
			}
		}
	}
	return c.s.storeObject(col, o.URI, st.String(), false)
}

func (c *Calendar) applyReply(in *vnode) error {
	inM, inOv := splitEvents(in)
	ev := inM
	if ev == nil {
		ev = inOv[0]
	}
	att := ev.prop("ATTENDEE")
	if att == nil {
		return nil
	}
	col, o := c.find(ev.text("UID"))
	if o == nil {
		return nil
	}
	st, err := parseVObject(o.Data, "VCALENDAR")
	if err != nil {
		return err
	}
	stM, stOv := splitEvents(st)
	target := stM
	if rid := ev.prop("RECURRENCE-ID"); rid != nil {
		for _, so := range stOv {
			if so.prop("RECURRENCE-ID").Value == rid.Value {
				target = so
			}
		}
	}
	if target == nil {
		return nil
	}
	addr := calAddr(att)
	if l := attendeeLine(target, []string{addr}); l != nil {
		l.setParam("PARTSTAT", partstat(att))
		l.delParam("RSVP")
		if cn := att.param("CN"); cn != "" && l.param("CN") == "" {
			l.setParam("CN", cn)
		}
	} else {
		target.Props = append(target.Props, &vline{Name: "ATTENDEE", Params: slices.Clone(att.Params), Value: att.Value})
	}
	return c.s.storeObject(col, o.URI, st.String(), false)
}

var errNotGuest = errors.New("you are not on the guest list of this event")

// Respond answers an invitation from an email (ACCEPTED, TENTATIVE,
// DECLINED): the event is added to the calendar if needed, the answer
// stored and sent to the organizer.
func (c *Calendar) Respond(ics []byte, sender, answer string) (*Invite, error) {
	answer = strings.ToUpper(answer)
	if answer != "ACCEPTED" && answer != "TENTATIVE" && answer != "DECLINED" {
		return nil, errors.New("invalid answer")
	}
	method, cal, err := parseITIP(ics)
	if err != nil {
		return nil, err
	}
	if method != "REQUEST" && method != "ADD" {
		return nil, errors.New("only invitations can be answered")
	}
	m, ovs := splitEvents(cal)
	ev := m
	if ev == nil {
		ev = ovs[0]
	}
	col, o := c.find(ev.text("UID"))
	if o == nil {
		if err := c.applyRequest(cal); err != nil {
			return nil, err
		}
		if col, o = c.find(ev.text("UID")); o == nil {
			return nil, errors.New("the event could not be added to your calendar")
		}
	}
	if err := c.s.respondEvent(c.u, col, o, answer); err != nil {
		return nil, err
	}
	return c.Inspect(ics, sender)
}

// respondEvent stores the user's answer to an invitation in the calendar
// and sends it to the organizer.
func (s *Server) respondEvent(u *User, col *collection, o *pimObject, answer string) error {
	answer = strings.ToUpper(answer)
	if answer != "ACCEPTED" && answer != "TENTATIVE" && answer != "DECLINED" {
		return errors.New("invalid answer")
	}
	if col.ReadOnly {
		return errors.New("this calendar is shared with you read-only")
	}
	owner := s.calOwner(u, col)
	cal, err := parseVObject(o.Data, "VCALENDAR")
	if err != nil {
		return err
	}
	m, _ := splitEvents(cal)
	me := attendeeLine(m, s.myAddresses(owner))
	if me == nil {
		return errNotGuest
	}
	me.setParam("PARTSTAT", answer)
	me.delParam("RSVP")
	m.setProp("DTSTAMP", newVLine("DTSTAMP", utcStamp()))
	return s.storeScheduled(owner, o.Data, cal.String(), func(data string) error {
		return s.storeObject(col, o.URI, data, false)
	})
}

// inviteStatus tells how the user relates to an event: as organizer (or
// with no guests), or as a guest with an answer.
func inviteStatus(ev *vnode, mine []string) (guest bool, answer string) {
	org := organizerOf(ev)
	if org == "" || slices.Contains(mine, org) {
		return false, ""
	}
	me := attendeeLine(ev, mine)
	if me == nil {
		return false, ""
	}
	return true, partstat(me)
}
