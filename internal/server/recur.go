package server

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Expansion of recurrence rules (RFC 5545 RRULE) for the calendar web view.
// Supported: FREQ=DAILY/WEEKLY/MONTHLY/YEARLY with INTERVAL, COUNT, UNTIL,
// BYDAY, BYMONTHDAY, BYMONTH and WKST. Other parts make parseRRule fail and
// the caller then shows only the first occurrence.

var icalDayNames = [7]string{"SU", "MO", "TU", "WE", "TH", "FR", "SA"}

func icalWeekday(s string) (time.Weekday, bool) {
	for i, n := range icalDayNames {
		if n == s {
			return time.Weekday(i), true
		}
	}
	return 0, false
}

func daysIn(year int, m time.Month) int {
	return time.Date(year, m+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// nthWeekday returns the day of the n-th (negative: counted from the end)
// weekday wd in the month, or 0 when there is none.
func nthWeekday(year int, m time.Month, wd time.Weekday, n int) int {
	days := daysIn(year, m)
	if n > 0 {
		first := time.Date(year, m, 1, 0, 0, 0, 0, time.UTC).Weekday()
		d := 1 + (int(wd)-int(first)+7)%7 + 7*(n-1)
		if d > days {
			return 0
		}
		return d
	}
	last := time.Date(year, m, days, 0, 0, 0, 0, time.UTC).Weekday()
	d := days - (int(last)-int(wd)+7)%7 + 7*(n+1)
	if d < 1 {
		return 0
	}
	return d
}

type weekdayNum struct {
	n  int // 0 = every such weekday
	wd time.Weekday
}

type rrule struct {
	freq       string
	interval   int
	count      int
	until      time.Time
	hasUntil   bool
	byDay      []weekdayNum
	byMonthDay []int
	byMonth    []int
	wkst       time.Weekday
}

// parseRRule parses a rule; floating and date values of UNTIL are read in loc.
func parseRRule(v string, loc *time.Location) (*rrule, error) {
	r := &rrule{interval: 1, wkst: time.Monday}
	for _, part := range strings.Split(v, ";") {
		k, val, _ := strings.Cut(part, "=")
		k, val = strings.ToUpper(strings.TrimSpace(k)), strings.ToUpper(strings.TrimSpace(val))
		var err error
		switch k {
		case "":
		case "FREQ":
			r.freq = val
		case "INTERVAL":
			r.interval, err = strconv.Atoi(val)
			if err == nil && r.interval < 1 {
				err = errors.New("invalid INTERVAL")
			}
		case "COUNT":
			r.count, err = strconv.Atoi(val)
			if err == nil && r.count < 1 {
				err = errors.New("invalid COUNT")
			}
		case "UNTIL":
			r.until, r.hasUntil = parseUntil(val, loc)
			if !r.hasUntil {
				err = errors.New("invalid UNTIL")
			}
		case "BYDAY":
			for _, item := range strings.Split(val, ",") {
				if len(item) < 2 {
					return nil, errors.New("invalid BYDAY")
				}
				wd, ok := icalWeekday(item[len(item)-2:])
				if !ok {
					return nil, errors.New("invalid BYDAY")
				}
				n := 0
				if num := item[:len(item)-2]; num != "" {
					if n, err = strconv.Atoi(strings.TrimPrefix(num, "+")); err != nil || n == 0 || n < -53 || n > 53 {
						return nil, errors.New("invalid BYDAY")
					}
				}
				r.byDay = append(r.byDay, weekdayNum{n, wd})
			}
		case "BYMONTHDAY":
			r.byMonthDay, err = intList(val, -31, 31)
		case "BYMONTH":
			r.byMonth, err = intList(val, 1, 12)
		case "WKST":
			var ok bool
			if r.wkst, ok = icalWeekday(val); !ok {
				err = errors.New("invalid WKST")
			}
		default:
			return nil, fmt.Errorf("%s is not supported", k)
		}
		if err != nil {
			return nil, err
		}
	}
	switch r.freq {
	case "DAILY", "WEEKLY", "MONTHLY", "YEARLY":
		return r, nil
	}
	return nil, fmt.Errorf("FREQ=%s is not supported", r.freq)
}

func intList(v string, lo, hi int) ([]int, error) {
	var out []int
	for _, s := range strings.Split(v, ",") {
		n, err := strconv.Atoi(strings.TrimPrefix(s, "+"))
		if err != nil || n == 0 || n < lo || n > hi {
			return nil, fmt.Errorf("invalid value %q", s)
		}
		out = append(out, n)
	}
	return out, nil
}

func parseUntil(v string, loc *time.Location) (time.Time, bool) {
	switch {
	case len(v) == 8:
		t, err := time.ParseInLocation("20060102", v, loc)
		return t.Add(24*time.Hour - time.Second), err == nil
	case strings.HasSuffix(v, "Z"):
		t, err := time.Parse("20060102T150405Z", v)
		return t, err == nil
	default:
		t, err := time.ParseInLocation("20060102T150405", v, loc)
		return t, err == nil
	}
}

func (r *rrule) weekdayOK(wd time.Weekday) bool {
	if len(r.byDay) == 0 {
		return true
	}
	for _, x := range r.byDay {
		if x.wd == wd {
			return true
		}
	}
	return false
}

// monthDays returns the matching days of a month, sorted.
func (r *rrule) monthDays(y int, m time.Month, defDay int) []int {
	if len(r.byMonth) > 0 && !slices.Contains(r.byMonth, int(m)) {
		return nil
	}
	n := daysIn(y, m)
	var days []int
	switch {
	case len(r.byMonthDay) > 0:
		for _, v := range r.byMonthDay {
			d := v
			if v < 0 {
				d = n + v + 1
			}
			if d >= 1 && d <= n && r.weekdayOK(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Weekday()) {
				days = append(days, d)
			}
		}
	case len(r.byDay) > 0:
		for _, x := range r.byDay {
			if x.n != 0 {
				if d := nthWeekday(y, m, x.wd, x.n); d > 0 {
					days = append(days, d)
				}
				continue
			}
			for d := 1; d <= n; d++ {
				if time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Weekday() == x.wd {
					days = append(days, d)
				}
			}
		}
	default:
		if defDay <= n {
			days = append(days, defDay)
		}
	}
	slices.Sort(days)
	return slices.Compact(days)
}

// yearDays handles YEARLY rules with BYDAY but without BYMONTH/BYMONTHDAY,
// where BYDAY counts within the year.
func (r *rrule) yearDays(y int) []time.Time {
	var out []time.Time
	jan1 := time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC)
	total := 365
	if daysIn(y, 2) == 29 {
		total = 366
	}
	for _, x := range r.byDay {
		var all []time.Time
		for i := 0; i < total; i++ {
			if d := jan1.AddDate(0, 0, i); d.Weekday() == x.wd {
				all = append(all, d)
			}
		}
		switch {
		case x.n == 0:
			out = append(out, all...)
		case x.n > 0 && x.n <= len(all):
			out = append(out, all[x.n-1])
		case x.n < 0 && -x.n <= len(all):
			out = append(out, all[len(all)+x.n])
		}
	}
	return out
}

// overlaps reports whether an occurrence starting at s with length dur
// touches [from, to).
func overlaps(s time.Time, dur time.Duration, from, to time.Time) bool {
	if !s.Before(to) {
		return false
	}
	if dur <= 0 {
		return !s.Before(from)
	}
	return s.Add(dur).After(from)
}

// starts returns the start times of the occurrences (DTSTART included) that
// overlap [from, to), at most limit of them. Times keep the wall clock of
// start in its location, so occurrences follow daylight saving changes.
func (r *rrule) starts(start time.Time, dur time.Duration, from, to time.Time, limit int) []time.Time {
	var out []time.Time
	if overlaps(start, dur, from, to) {
		out = append(out, start)
	}
	n := 1
	loc := start.Location()
	y, m, d := start.Date()
	h, mi, s := start.Clock()
	at := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, h, mi, s, 0, loc) }
	for p := 0; p < 200000; p++ {
		step := p * r.interval
		var base time.Time
		var cands []time.Time
		switch r.freq {
		case "DAILY":
			base = at(y, m, d+step)
			if (len(r.byMonth) == 0 || slices.Contains(r.byMonth, int(base.Month()))) && r.weekdayOK(base.Weekday()) &&
				(len(r.byMonthDay) == 0 || slices.Contains(r.byMonthDay, base.Day()) ||
					slices.Contains(r.byMonthDay, base.Day()-daysIn(base.Year(), base.Month())-1)) {
				cands = append(cands, base)
			}
		case "WEEKLY":
			off := (int(start.Weekday()) - int(r.wkst) + 7) % 7
			base = at(y, m, d-off+7*step)
			wds := []time.Weekday{start.Weekday()}
			if len(r.byDay) > 0 {
				wds = wds[:0]
				for _, x := range r.byDay {
					wds = append(wds, x.wd)
				}
			}
			for _, wd := range wds {
				c := at(base.Year(), base.Month(), base.Day()+(int(wd)-int(r.wkst)+7)%7)
				if len(r.byMonth) == 0 || slices.Contains(r.byMonth, int(c.Month())) {
					cands = append(cands, c)
				}
			}
		case "MONTHLY":
			base = at(y, m+time.Month(step), 1)
			for _, dd := range r.monthDays(base.Year(), base.Month(), d) {
				cands = append(cands, at(base.Year(), base.Month(), dd))
			}
		case "YEARLY":
			yy := y + step
			base = at(yy, 1, 1)
			if len(r.byDay) > 0 && len(r.byMonth) == 0 && len(r.byMonthDay) == 0 {
				for _, c := range r.yearDays(yy) {
					cands = append(cands, at(c.Year(), c.Month(), c.Day()))
				}
				break
			}
			months := r.byMonth
			if len(months) == 0 {
				months = []int{int(m)}
			}
			for _, mm := range months {
				for _, dd := range r.monthDays(yy, time.Month(mm), d) {
					cands = append(cands, at(yy, time.Month(mm), dd))
				}
			}
		}
		if !base.Before(to) || base.Year() > 9999 {
			break
		}
		slices.SortFunc(cands, func(a, b time.Time) int { return a.Compare(b) })
		for _, c := range cands {
			if !c.After(start) {
				continue
			}
			if (r.hasUntil && c.After(r.until)) || (r.count > 0 && n >= r.count) || !c.Before(to) {
				return out
			}
			n++
			if overlaps(c, dur, from, to) {
				out = append(out, c)
				if len(out) >= limit {
					return out
				}
			}
		}
	}
	return out
}

var (
	freqUnits    = map[string][2]string{"DAILY": {"day", "days"}, "WEEKLY": {"week", "weeks"}, "MONTHLY": {"month", "months"}, "YEARLY": {"year", "years"}}
	dayShort     = [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
	ordinalNames = map[int]string{1: "first", 2: "second", 3: "third", 4: "fourth", 5: "fifth", -1: "last", -2: "second to last"}
)

// describeRRule returns a short English description of a rule, or the rule
// itself when it can't be described.
func describeRRule(v string) string {
	r, err := parseRRule(v, time.UTC)
	if err != nil {
		return v
	}
	unit := freqUnits[r.freq]
	out := "Every " + unit[0]
	if r.interval > 1 {
		out = fmt.Sprintf("Every %d %s", r.interval, unit[1])
	}
	if len(r.byMonth) > 0 {
		var ms []string
		for _, m := range r.byMonth {
			ms = append(ms, time.Month(m).String()[:3])
		}
		out += " in " + strings.Join(ms, ", ")
	}
	if len(r.byDay) > 0 {
		var ds []string
		for _, d := range r.byDay {
			name := dayShort[d.wd]
			if d.n != 0 {
				ord, ok := ordinalNames[d.n]
				if !ok {
					return v
				}
				name = "the " + ord + " " + name
			}
			ds = append(ds, name)
		}
		out += " on " + strings.Join(ds, ", ")
	}
	if len(r.byMonthDay) > 0 {
		var ds []string
		for _, d := range r.byMonthDay {
			if d == -1 {
				ds = append(ds, "the last day")
			} else if d > 0 {
				ds = append(ds, strconv.Itoa(d))
			} else {
				return v
			}
		}
		out += " on day " + strings.Join(ds, ", ")
	}
	switch {
	case r.count > 0:
		out += fmt.Sprintf(", %d times", r.count)
	case r.hasUntil:
		out += ", until " + r.until.Format("2 Jan 2006")
	}
	return out
}
