package main

import (
	"fmt"
	"strconv"
	"strings"
)

// A small implementation of npm's semver ranges, enough for resolving
// dependency trees: ^ ~ x-ranges, comparators, hyphen ranges and ||.
// Prereleases only match comparators naming the same major.minor.patch.

type version struct {
	major, minor, patch int
	pre                 string
}

func parseVersion(s string) (version, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	s = strings.TrimPrefix(s, "=")
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i] // build metadata
	}
	var v version
	if i := strings.IndexByte(s, '-'); i >= 0 {
		v.pre, s = s[i+1:], s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return v, fmt.Errorf("invalid version %q", s)
	}
	nums := []*int{&v.major, &v.minor, &v.patch}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, fmt.Errorf("invalid version %q", s)
		}
		*nums[i] = n
	}
	return v, nil
}

func (v version) String() string {
	s := fmt.Sprintf("%d.%d.%d", v.major, v.minor, v.patch)
	if v.pre != "" {
		s += "-" + v.pre
	}
	return s
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func (v version) compare(o version) int {
	if c := cmpInt(v.major, o.major); c != 0 {
		return c
	}
	if c := cmpInt(v.minor, o.minor); c != 0 {
		return c
	}
	if c := cmpInt(v.patch, o.patch); c != 0 {
		return c
	}
	switch {
	case v.pre == o.pre:
		return 0
	case v.pre == "":
		return 1
	case o.pre == "":
		return -1
	}
	return comparePre(v.pre, o.pre)
}

func comparePre(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		an, aerr := strconv.Atoi(as[i])
		bn, berr := strconv.Atoi(bs[i])
		switch {
		case aerr == nil && berr == nil:
			if c := cmpInt(an, bn); c != 0 {
				return c
			}
		case aerr == nil:
			return -1
		case berr == nil:
			return 1
		default:
			if c := strings.Compare(as[i], bs[i]); c != 0 {
				return c
			}
		}
	}
	return cmpInt(len(as), len(bs))
}

type comparator struct {
	op string // ">=", ">", "<", "<=", "="
	v  version
}

func (c comparator) test(v version) bool {
	d := v.compare(c.v)
	switch c.op {
	case ">=":
		return d >= 0
	case ">":
		return d > 0
	case "<":
		return d < 0
	case "<=":
		return d <= 0
	}
	return d == 0
}

// partial is a version that may have missing or wildcard parts.
type partial struct {
	nums [3]int
	n    int // number of given parts (0..3)
	pre  string
}

func parsePartial(s string) (partial, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	var p partial
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '-'); i >= 0 {
		p.pre, s = s[i+1:], s[:i]
	}
	if s == "" || s == "*" || s == "x" || s == "X" {
		return p, nil
	}
	for _, part := range strings.Split(s, ".") {
		if part == "x" || part == "X" || part == "*" {
			break
		}
		if p.n == 3 {
			return p, fmt.Errorf("invalid version %q", s)
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return p, fmt.Errorf("invalid version %q", s)
		}
		p.nums[p.n] = n
		p.n++
	}
	return p, nil
}

func (p partial) lower() version {
	v := version{p.nums[0], p.nums[1], p.nums[2], ""}
	if p.n == 3 {
		v.pre = p.pre
	}
	return v
}

// next returns the smallest version above everything p matches.
func (p partial) next() version {
	switch p.n {
	case 1:
		return version{major: p.nums[0] + 1, pre: "0"}
	case 2:
		return version{major: p.nums[0], minor: p.nums[1] + 1, pre: "0"}
	}
	return version{p.nums[0], p.nums[1], p.nums[2] + 1, "0"}
}

func any0() []comparator { return []comparator{{">=", version{}}} }

func parseComparatorSet(set string) ([]comparator, error) {
	set = strings.TrimSpace(set)
	if set == "" || set == "*" || set == "x" || set == "latest" {
		return any0(), nil
	}
	if a, b, ok := strings.Cut(set, " - "); ok {
		lo, err := parsePartial(a)
		if err != nil {
			return nil, err
		}
		hi, err := parsePartial(b)
		if err != nil {
			return nil, err
		}
		out := []comparator{{">=", lo.lower()}}
		if hi.n == 3 {
			out = append(out, comparator{"<=", hi.lower()})
		} else if hi.n > 0 {
			out = append(out, comparator{"<", hi.next()})
		}
		return out, nil
	}
	// Join "> = 1.2" style separated operators.
	fields := strings.Fields(set)
	var toks []string
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if strings.Trim(f, "<>=~^") == "" && i+1 < len(fields) {
			f += fields[i+1]
			i++
		}
		toks = append(toks, f)
	}
	var out []comparator
	for _, t := range toks {
		cs, err := parseComparator(t)
		if err != nil {
			return nil, err
		}
		out = append(out, cs...)
	}
	return out, nil
}

func parseComparator(t string) ([]comparator, error) {
	op := ""
	for _, o := range []string{">=", "<=", ">", "<", "=", "^", "~>", "~"} {
		if strings.HasPrefix(t, o) {
			op, t = o, t[len(o):]
			break
		}
	}
	p, err := parsePartial(t)
	if err != nil {
		return nil, err
	}
	lo := p.lower()
	switch op {
	case "", "=":
		if p.n == 0 {
			return any0(), nil
		}
		if p.n == 3 {
			return []comparator{{"=", lo}}, nil
		}
		return []comparator{{">=", lo}, {"<", p.next()}}, nil
	case "^":
		var hi version
		switch {
		case p.n == 0:
			return any0(), nil
		case p.nums[0] > 0 || p.n == 1:
			hi = version{major: p.nums[0] + 1, pre: "0"}
		case p.nums[1] > 0 || p.n == 2:
			hi = version{minor: p.nums[1] + 1, pre: "0"}
		default:
			hi = version{patch: p.nums[2] + 1, pre: "0"}
		}
		return []comparator{{">=", lo}, {"<", hi}}, nil
	case "~", "~>":
		if p.n == 0 {
			return any0(), nil
		}
		if p.n == 1 {
			return []comparator{{">=", lo}, {"<", version{major: p.nums[0] + 1, pre: "0"}}}, nil
		}
		return []comparator{{">=", lo}, {"<", version{major: p.nums[0], minor: p.nums[1] + 1, pre: "0"}}}, nil
	case ">=":
		return []comparator{{">=", lo}}, nil
	case "<":
		return []comparator{{"<", lo}}, nil
	case ">":
		if p.n < 3 {
			return []comparator{{">=", p.next()}}, nil
		}
		return []comparator{{">", lo}}, nil
	case "<=":
		if p.n < 3 {
			return []comparator{{"<", p.next()}}, nil
		}
		return []comparator{{"<=", lo}}, nil
	}
	return nil, fmt.Errorf("invalid range %q", t)
}

type versionRange [][]comparator

func parseRange(s string) (versionRange, error) {
	var r versionRange
	for _, set := range strings.Split(s, "||") {
		cs, err := parseComparatorSet(set)
		if err != nil {
			return nil, err
		}
		r = append(r, cs)
	}
	return r, nil
}

func (r versionRange) satisfies(v version) bool {
	for _, set := range r {
		ok := true
		for _, c := range set {
			if !c.test(v) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		if v.pre == "" {
			return true
		}
		// A prerelease only matches when a comparator names the same tuple.
		for _, c := range set {
			if c.v.pre != "" && c.v.major == v.major && c.v.minor == v.minor && c.v.patch == v.patch {
				return true
			}
		}
	}
	return false
}
