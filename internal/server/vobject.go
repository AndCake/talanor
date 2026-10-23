package server

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// A small tree model of iCalendar / vCard data for the web UI. Objects are
// edited in place so that properties and components the UI does not know
// about (alarms, attendees, custom labels, …) survive a save unchanged.

type vparam struct {
	Name   string // upper case
	Values []string
}

type vline struct {
	Group  string // vCard group ("item1"), original case
	Name   string // upper case
	Params []vparam
	Value  string // raw, still escaped
	raw    string // original line; cleared when the line is changed
}

type vnode struct {
	Name     string // upper case
	Props    []*vline
	Children []*vnode
}

// parseVObjects parses all top level components of data.
func parseVObjects(data string) ([]*vnode, error) {
	var roots, stack []*vnode
	for _, line := range unfoldLines(data) {
		l := parseVLine(line)
		switch l.Name {
		case "BEGIN":
			n := &vnode{Name: strings.ToUpper(strings.TrimSpace(l.Value))}
			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				parent.Children = append(parent.Children, n)
			} else {
				roots = append(roots, n)
			}
			stack = append(stack, n)
		case "END":
			if len(stack) == 0 || stack[len(stack)-1].Name != strings.ToUpper(strings.TrimSpace(l.Value)) {
				return nil, errors.New("unbalanced END")
			}
			stack = stack[:len(stack)-1]
		default:
			if len(stack) > 0 {
				top := stack[len(stack)-1]
				top.Props = append(top.Props, l)
			}
		}
	}
	if len(stack) != 0 {
		return nil, errors.New("unterminated component")
	}
	return roots, nil
}

// parseVObject parses data that must contain exactly one component named name.
func parseVObject(data, name string) (*vnode, error) {
	roots, err := parseVObjects(data)
	if err != nil {
		return nil, err
	}
	if len(roots) != 1 || roots[0].Name != name {
		return nil, fmt.Errorf("expected one %s", name)
	}
	return roots[0], nil
}

func parseVLine(line string) *vline {
	l := &vline{raw: line}
	i := strings.IndexAny(line, ";:")
	if i < 0 {
		l.Name = strings.ToUpper(line)
		return l
	}
	name := line[:i]
	if g, n, ok := strings.Cut(name, "."); ok {
		l.Group, name = g, n
	}
	l.Name = strings.ToUpper(name)
	rest := line[i:]
	for len(rest) > 0 && rest[0] == ';' {
		rest = rest[1:]
		j := strings.IndexAny(rest, "=;:")
		if j < 0 {
			rest = ""
			break
		}
		pname := strings.ToUpper(rest[:j])
		if rest[j] != '=' {
			// vCard 2.1 style ";WORK;VOICE"
			l.Params = append(l.Params, vparam{Name: "TYPE", Values: []string{pname}})
			rest = rest[j:]
			continue
		}
		rest = rest[j+1:]
		p := vparam{Name: pname}
		for {
			var v string
			if len(rest) > 0 && rest[0] == '"' {
				k := strings.IndexByte(rest[1:], '"')
				if k < 0 {
					v, rest = rest[1:], ""
				} else {
					v, rest = rest[1:1+k], rest[2+k:]
				}
			} else {
				k := strings.IndexAny(rest, ",;:")
				if k < 0 {
					v, rest = rest, ""
				} else {
					v, rest = rest[:k], rest[k:]
				}
			}
			p.Values = append(p.Values, v)
			if len(rest) > 0 && rest[0] == ',' {
				rest = rest[1:]
				continue
			}
			break
		}
		l.Params = append(l.Params, p)
	}
	if len(rest) > 0 && rest[0] == ':' {
		l.Value = rest[1:]
	}
	return l
}

func newVLine(name, value string, params ...vparam) *vline {
	return &vline{Name: name, Value: value, Params: params}
}

func (l *vline) String() string {
	if l.raw != "" {
		return l.raw
	}
	var b strings.Builder
	if l.Group != "" {
		b.WriteString(l.Group + ".")
	}
	b.WriteString(l.Name)
	for _, p := range l.Params {
		b.WriteString(";" + p.Name + "=")
		for i, v := range p.Values {
			if i > 0 {
				b.WriteByte(',')
			}
			v = strings.ReplaceAll(v, `"`, "'")
			if strings.ContainsAny(v, ";:,") {
				v = `"` + v + `"`
			}
			b.WriteString(v)
		}
	}
	b.WriteString(":" + l.Value)
	return b.String()
}

// param returns the first value of a parameter.
func (l *vline) param(name string) string {
	for _, p := range l.Params {
		if p.Name == name && len(p.Values) > 0 {
			return p.Values[0]
		}
	}
	return ""
}

// paramValues returns all values of a parameter (also split at commas
// inside quoted values), lower case.
func (l *vline) paramValues(name string) []string {
	var out []string
	for _, p := range l.Params {
		if p.Name != name {
			continue
		}
		for _, v := range p.Values {
			for _, x := range strings.Split(v, ",") {
				if x = strings.ToLower(strings.TrimSpace(x)); x != "" {
					out = append(out, x)
				}
			}
		}
	}
	return out
}

func (l *vline) setParam(name string, values ...string) {
	l.delParam(name)
	if len(values) > 0 {
		l.Params = append(l.Params, vparam{Name: name, Values: values})
	}
	l.raw = ""
}

func (l *vline) delParam(name string) {
	out := l.Params[:0]
	for _, p := range l.Params {
		if p.Name != name {
			out = append(out, p)
		}
	}
	l.Params = out
	l.raw = ""
}

func (l *vline) setValue(v string) {
	l.Value = v
	l.raw = ""
}

func (l *vline) text() string { return unescapeText(l.Value) }

// foldLine folds a content line at 75 octets without splitting characters.
func foldLine(s string) string {
	if len(s) <= 75 {
		return s + "\r\n"
	}
	var b strings.Builder
	limit := 75
	for len(s) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		b.WriteString(s[:cut])
		b.WriteString("\r\n ")
		s = s[cut:]
		limit = 74
	}
	b.WriteString(s + "\r\n")
	return b.String()
}

func (n *vnode) String() string {
	var b strings.Builder
	n.write(&b)
	return b.String()
}

func (n *vnode) write(b *strings.Builder) {
	b.WriteString("BEGIN:" + n.Name + "\r\n")
	for _, p := range n.Props {
		b.WriteString(foldLine(p.String()))
	}
	for _, c := range n.Children {
		c.write(b)
	}
	b.WriteString("END:" + n.Name + "\r\n")
}

func (n *vnode) prop(name string) *vline {
	for _, p := range n.Props {
		if p.Name == name {
			return p
		}
	}
	return nil
}

func (n *vnode) props(name string) []*vline {
	var out []*vline
	for _, p := range n.Props {
		if p.Name == name {
			out = append(out, p)
		}
	}
	return out
}

func (n *vnode) text(name string) string {
	if p := n.prop(name); p != nil {
		return p.text()
	}
	return ""
}

func (n *vnode) removeProps(name string) {
	out := n.Props[:0]
	for _, p := range n.Props {
		if p.Name != name {
			out = append(out, p)
		}
	}
	n.Props = out
}

func (n *vnode) removeProp(l *vline) {
	out := n.Props[:0]
	for _, p := range n.Props {
		if p != l {
			out = append(out, p)
		}
	}
	n.Props = out
}

// setProp replaces all name properties with l (or removes them if l is nil),
// keeping the position of the first one.
func (n *vnode) setProp(name string, l *vline) {
	var out []*vline
	done := false
	for _, p := range n.Props {
		if p.Name != name {
			out = append(out, p)
			continue
		}
		if !done && l != nil {
			out = append(out, l)
		}
		done = true
	}
	if !done && l != nil {
		out = append(out, l)
	}
	n.Props = out
}

// setText sets a text property, leaving it untouched when the value is the
// same. An empty value removes the property.
func (n *vnode) setText(name, value string) bool {
	value = strings.TrimSpace(strings.ReplaceAll(value, "\r\n", "\n"))
	p := n.prop(name)
	switch {
	case p != nil && p.text() == value:
		return false
	case value == "":
		if p == nil {
			return false
		}
		n.removeProps(name)
	case p != nil:
		p.setValue(escapeText(value))
	default:
		n.Props = append(n.Props, newVLine(name, escapeText(value)))
	}
	return true
}

func (n *vnode) children(name string) []*vnode {
	var out []*vnode
	for _, c := range n.Children {
		if c.Name == name {
			out = append(out, c)
		}
	}
	return out
}

var textEscaper = strings.NewReplacer(`\`, `\\`, ";", `\;`, ",", `\,`, "\r\n", `\n`, "\n", `\n`, "\r", `\n`)

func escapeText(s string) string { return textEscaper.Replace(s) }

func unescapeText(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			if s[i] == 'n' || s[i] == 'N' {
				b.WriteByte('\n')
			} else {
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// splitCompound splits a structured value (N, ADR) at unescaped sep and
// unescapes the parts.
func splitCompound(v string, sep byte) []string {
	var out []string
	start := 0
	for i := 0; i < len(v); i++ {
		if v[i] == '\\' {
			i++
			continue
		}
		if v[i] == sep {
			out = append(out, unescapeText(v[start:i]))
			start = i + 1
		}
	}
	return append(out, unescapeText(v[start:]))
}

func joinCompound(parts []string) string {
	esc := make([]string, len(parts))
	for i, p := range parts {
		esc[i] = escapeText(strings.TrimSpace(p))
	}
	return strings.Join(esc, ";")
}

func newUID() string {
	h := randHex(16)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// --- time zones ---

// vtimezone builds a VTIMEZONE for loc from Go's zone data. The transitions
// of the given year become yearly rules when the next year follows them.
func vtimezone(loc *time.Location, year int) *vnode {
	tz := &vnode{Name: "VTIMEZONE", Props: []*vline{newVLine("TZID", loc.String())}}
	trans := zoneTransitions(loc, year)
	if len(trans) == 0 {
		name, off := time.Date(year, 1, 1, 0, 0, 0, 0, loc).Zone()
		tz.Children = append(tz.Children, observance("STANDARD", "19700101T000000", "", off, off, name))
		return tz
	}
	next := zoneTransitions(loc, year+1)
	for _, tr := range trans {
		_, from := tr.Add(-time.Second).Zone()
		name, to := tr.Zone()
		wall := tr.In(time.FixedZone("", from))
		kind := "STANDARD"
		if tr.IsDST() {
			kind = "DAYLIGHT"
		}
		start, rule := wall.Format("20060102T150405"), ""
		for _, n := range weekdayRuleCandidates(wall) {
			if ruleMatches(next, from, to, wall, n) {
				d := nthWeekday(1970, wall.Month(), wall.Weekday(), n)
				start = fmt.Sprintf("1970%02d%02dT%s", wall.Month(), d, wall.Format("150405"))
				rule = fmt.Sprintf("FREQ=YEARLY;BYMONTH=%d;BYDAY=%d%s", wall.Month(), n, icalDayNames[wall.Weekday()])
				break
			}
		}
		tz.Children = append(tz.Children, observance(kind, start, rule, from, to, name))
	}
	return tz
}

func zoneTransitions(loc *time.Location, year int) []time.Time {
	var out []time.Time
	t := time.Date(year, 1, 1, 0, 0, 0, 0, loc)
	for range 10 {
		_, end := t.ZoneBounds()
		if end.IsZero() || end.Year() > year {
			break
		}
		out = append(out, end)
		t = end
	}
	return out
}

func weekdayRuleCandidates(wall time.Time) []int {
	n := (wall.Day()-1)/7 + 1
	if wall.Day()+7 > daysIn(wall.Year(), wall.Month()) {
		return []int{-1, n}
	}
	return []int{n}
}

func ruleMatches(next []time.Time, from, to int, wall time.Time, n int) bool {
	for _, tr := range next {
		_, f := tr.Add(-time.Second).Zone()
		_, t := tr.Zone()
		w := tr.In(time.FixedZone("", f))
		if f == from && t == to && w.Month() == wall.Month() {
			return w.Day() == nthWeekday(w.Year(), w.Month(), wall.Weekday(), n) && w.Format("150405") == wall.Format("150405")
		}
	}
	return false
}

func observance(kind, start, rule string, from, to int, name string) *vnode {
	o := &vnode{Name: kind, Props: []*vline{
		newVLine("TZOFFSETFROM", utcOffset(from)),
		newVLine("TZOFFSETTO", utcOffset(to)),
		newVLine("TZNAME", escapeText(name)),
		newVLine("DTSTART", start),
	}}
	if rule != "" {
		o.Props = append(o.Props, newVLine("RRULE", rule))
	}
	return o
}

func utcOffset(sec int) string {
	sign := "+"
	if sec < 0 {
		sign, sec = "-", -sec
	}
	s := fmt.Sprintf("%s%02d%02d", sign, sec/3600, sec/60%60)
	if sec%60 != 0 {
		s += fmt.Sprintf("%02d", sec%60)
	}
	return s
}

// ensureVTimezone adds a VTIMEZONE for loc to a VCALENDAR when missing.
func ensureVTimezone(cal *vnode, loc *time.Location, year int) {
	if loc == time.UTC {
		return
	}
	for _, tz := range cal.children("VTIMEZONE") {
		if tz.text("TZID") == loc.String() {
			return
		}
	}
	tz := vtimezone(loc, year)
	// VTIMEZONEs go before the components that use them.
	cal.Children = append([]*vnode{tz}, cal.Children...)
}
