package server

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // make time zones available on systems without zoneinfo
)

const (
	minOccurrence int64 = 0
	maxOccurrence int64 = 253402300799 // 9999-12-31
)

type icalProp struct {
	Name   string
	Params map[string]string
	Value  string
}

// unfoldLines splits iCalendar / vCard data into logical content lines.
func unfoldLines(data string) []string {
	data = strings.ReplaceAll(data, "\r\n", "\n")
	data = strings.ReplaceAll(data, "\r", "\n")
	var out []string
	for _, line := range strings.Split(data, "\n") {
		if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') && len(out) > 0 {
			out[len(out)-1] += line[1:]
			continue
		}
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func parseContentLine(line string) icalProp {
	p := parseContentLineRaw(line)
	// Strip a group prefix ("item1.EMAIL").
	if i := strings.IndexByte(p.Name, '.'); i >= 0 {
		p.Name = p.Name[i+1:]
	}
	return p
}

func parseContentLineRaw(line string) icalProp {
	p := icalProp{Params: map[string]string{}}
	inQuote := false
	nameEnd, valueStart := -1, -1
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '"':
			inQuote = !inQuote
		case c == ';' && !inQuote && nameEnd < 0:
			nameEnd = i
		case c == ':' && !inQuote:
			valueStart = i + 1
		}
		if valueStart >= 0 {
			break
		}
	}
	if valueStart < 0 {
		p.Name = strings.ToUpper(line)
		return p
	}
	head := line[:valueStart-1]
	p.Value = line[valueStart:]
	if nameEnd < 0 {
		p.Name = strings.ToUpper(head)
		return p
	}
	p.Name = strings.ToUpper(head[:nameEnd])
	for _, param := range splitParams(head[nameEnd+1:]) {
		if k, v, ok := strings.Cut(param, "="); ok {
			p.Params[strings.ToUpper(k)] = strings.Trim(v, `"`)
		}
	}
	return p
}

func splitParams(s string) []string {
	var out []string
	inQuote := false
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inQuote = !inQuote
		case ';':
			if !inQuote {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

type icalComponent struct {
	Name  string
	Props []icalProp
}

func (c *icalComponent) prop(name string) *icalProp {
	for i := range c.Props {
		if c.Props[i].Name == name {
			return &c.Props[i]
		}
	}
	return nil
}

// topComponents returns the components directly inside VCALENDAR (except
// VTIMEZONE), with their own properties (sub-components like VALARM skipped).
func topComponents(data string) ([]*icalComponent, error) {
	var (
		out   []*icalComponent
		stack []string
		cur   *icalComponent
	)
	for _, line := range unfoldLines(data) {
		p := parseContentLine(line)
		switch p.Name {
		case "BEGIN":
			name := strings.ToUpper(strings.TrimSpace(p.Value))
			stack = append(stack, name)
			if len(stack) == 2 && stack[0] == "VCALENDAR" && name != "VTIMEZONE" {
				cur = &icalComponent{Name: name}
				out = append(out, cur)
			}
		case "END":
			if len(stack) == 0 {
				return nil, errors.New("unbalanced END")
			}
			if len(stack) == 2 {
				cur = nil
			}
			stack = stack[:len(stack)-1]
		default:
			if cur != nil && len(stack) == 2 {
				cur.Props = append(cur.Props, p)
			}
		}
	}
	if len(stack) != 0 {
		return nil, errors.New("unterminated component")
	}
	return out, nil
}

// calendarObjectInfo extracts what is needed to store and filter a calendar
// object: component type, UID and the (approximate, never too small) time
// span covered by all occurrences.
func calendarObjectInfo(data string) (comp, uid string, first, last int64, err error) {
	if !strings.Contains(strings.ToUpper(data), "BEGIN:VCALENDAR") {
		return "", "", 0, 0, errors.New("not an iCalendar object")
	}
	comps, err := topComponents(data)
	if err != nil {
		return "", "", 0, 0, err
	}
	if len(comps) == 0 {
		return "", "", 0, 0, errors.New("no calendar component found")
	}
	comp = comps[0].Name
	first, last = maxOccurrence, minOccurrence
	for _, c := range comps {
		if c.Name != comp {
			continue
		}
		if uid == "" {
			if p := c.prop("UID"); p != nil {
				uid = p.Value
			}
		}
		f, l := componentSpan(c)
		if f < first {
			first = f
		}
		if l > last {
			last = l
		}
	}
	if first > last {
		first, last = minOccurrence, maxOccurrence
	}
	return comp, uid, first, last, nil
}

func componentSpan(c *icalComponent) (int64, int64) {
	start, startDate, startOK, startFloat := parseICalTime(c.prop("DTSTART"))
	var (
		end             time.Time
		endOK, endFloat bool
	)
	switch c.Name {
	case "VEVENT":
		if t, _, ok, fl := parseICalTime(c.prop("DTEND")); ok {
			end, endOK, endFloat = t, true, fl
		} else if d, ok := parseDuration(c.prop("DURATION")); ok && startOK {
			end, endOK = start.Add(d), true
		} else if startOK && startDate {
			end, endOK = start.Add(24*time.Hour), true
		}
	case "VTODO":
		if t, _, ok, fl := parseICalTime(c.prop("DUE")); ok {
			end, endOK, endFloat = t, true, fl
			if !startOK {
				start, startOK = t, true
			}
		} else if d, ok := parseDuration(c.prop("DURATION")); ok && startOK {
			end, endOK = start.Add(d), true
		}
		if !startOK {
			return minOccurrence, maxOccurrence
		}
	default:
		if startOK && startDate {
			end, endOK = start.Add(24*time.Hour), true
		}
	}
	if !startOK {
		return minOccurrence, maxOccurrence
	}
	if !endOK || end.Before(start) {
		end = start
	}
	first, last := start.Unix(), end.Unix()
	// Floating times / unknown zones: widen by the maximum UTC offset.
	if startFloat || endFloat {
		first -= 14 * 3600
		last += 14 * 3600
	}
	if rr := c.prop("RRULE"); rr != nil {
		last = recurrenceEnd(rr.Value, start, end.Sub(start))
	} else if c.prop("RDATE") != nil {
		last = maxOccurrence
	}
	return first, last
}

// parseICalTime parses DATE / DATE-TIME values. floating is true when the
// exact instant is unknown (no zone or an unknown TZID).
func parseICalTime(p *icalProp) (t time.Time, isDate, ok, floating bool) {
	if p == nil {
		return
	}
	v := strings.TrimSpace(p.Value)
	if len(v) == 8 || p.Params["VALUE"] == "DATE" {
		if t, err := time.Parse("20060102", v[:min(8, len(v))]); err == nil {
			return t, true, true, true
		}
		return
	}
	if strings.HasSuffix(v, "Z") {
		if t, err := time.Parse("20060102T150405Z", v); err == nil {
			return t, false, true, false
		}
		return
	}
	loc := time.UTC
	floating = true
	if tz := p.Params["TZID"]; tz != "" {
		if l, err := loadTZ(tz); err == nil {
			loc, floating = l, false
		}
	}
	t, err := time.ParseInLocation("20060102T150405", v, loc)
	if err != nil {
		return time.Time{}, false, false, false
	}
	return t, false, true, floating
}

func loadTZ(tz string) (*time.Location, error) {
	if l, err := time.LoadLocation(tz); err == nil {
		return l, nil
	}
	// e.g. "/mozilla.org/20050126_1/Europe/Berlin"
	parts := strings.Split(strings.Trim(tz, "/"), "/")
	for i := range parts {
		if l, err := time.LoadLocation(strings.Join(parts[i:], "/")); err == nil {
			return l, nil
		}
	}
	return nil, errors.New("unknown time zone")
}

var durationRe = regexp.MustCompile(`^([+-])?P(?:(\d+)W)?(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+)S)?)?$`)

func parseDuration(p *icalProp) (time.Duration, bool) {
	if p == nil {
		return 0, false
	}
	m := durationRe.FindStringSubmatch(strings.TrimSpace(p.Value))
	if m == nil {
		return 0, false
	}
	n := func(s string) time.Duration { v, _ := strconv.Atoi(s); return time.Duration(v) }
	d := n(m[2])*7*24*time.Hour + n(m[3])*24*time.Hour + n(m[4])*time.Hour + n(m[5])*time.Minute + n(m[6])*time.Second
	if m[1] == "-" {
		d = -d
	}
	return d, true
}

// recurrenceEnd returns an upper bound for the end of the last occurrence.
func recurrenceEnd(rrule string, start time.Time, length time.Duration) int64 {
	params := map[string]string{}
	for _, part := range strings.Split(rrule, ";") {
		if k, v, ok := strings.Cut(part, "="); ok {
			params[strings.ToUpper(k)] = strings.ToUpper(v)
		}
	}
	if until := params["UNTIL"]; until != "" {
		p := &icalProp{Value: until, Params: map[string]string{}}
		if t, _, ok, _ := parseICalTime(p); ok {
			return t.Add(length).Unix() + 14*3600
		}
		return maxOccurrence
	}
	count, err := strconv.ParseInt(params["COUNT"], 10, 64)
	if err != nil || count <= 0 {
		return maxOccurrence
	}
	interval, err := strconv.ParseInt(params["INTERVAL"], 10, 64)
	if err != nil || interval <= 0 {
		interval = 1
	}
	var step int64
	switch params["FREQ"] {
	case "SECONDLY":
		step = 1
	case "MINUTELY":
		step = 60
	case "HOURLY":
		step = 3600
	case "DAILY":
		step = 86400
	case "WEEKLY":
		step = 7 * 86400
	case "MONTHLY":
		step = 4 * 31 * 86400 // generous: BY* rules may skip months
	case "YEARLY":
		step = 4 * 366 * 86400
	default:
		return maxOccurrence
	}
	end := start.Unix() + count*interval*step + int64(length.Seconds()) + 14*3600
	if end > maxOccurrence || end < 0 {
		return maxOccurrence
	}
	return end
}

func parseUTCStamp(v string) (int64, bool) {
	t, err := time.Parse("20060102T150405Z", strings.TrimSpace(v))
	if err != nil {
		return 0, false
	}
	return t.Unix(), true
}

// vcardUID returns the UID of a vCard (empty if none).
func vcardUID(data string) (string, error) {
	if !strings.Contains(strings.ToUpper(data), "BEGIN:VCARD") {
		return "", errors.New("not a vCard")
	}
	for _, line := range unfoldLines(data) {
		p := parseContentLine(line)
		if p.Name == "UID" {
			return p.Value, nil
		}
	}
	return "", nil
}
