package server

import (
	"encoding/xml"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// handleSearch implements the subset of WebDAV SEARCH (RFC 5323 basicsearch)
// that the Nextcloud apps use for the media and "recent" views.
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request, v *view) {
	root, err := parseXMLBody(r)
	if err != nil || !root.is(nsDAV, "searchrequest") {
		davError(w, http.StatusBadRequest, "Invalid SEARCH body")
		return
	}
	bs := root.child(nsDAV, "basicsearch")
	if bs == nil {
		davError(w, http.StatusBadRequest, "Only basicsearch is supported")
		return
	}
	pf := &propfindRequest{props: childNames(bs.child(nsDAV, "select").child(nsDAV, "prop"))}
	if len(pf.props) == 0 {
		pf.allProp = true
	}

	scope := bs.child(nsDAV, "from").child(nsDAV, "scope")
	scopeRel, ok := s.searchScope(v, scope.child(nsDAV, "href").text())
	if !ok {
		davError(w, http.StatusBadRequest, "Invalid search scope")
		return
	}
	depthInfinite := scope.child(nsDAV, "depth").text() != "1"

	sn, err := v.stat(scopeRel)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if sn == nil || !sn.fi.IsDir || sn.perms&permRead == 0 {
		davError(w, http.StatusNotFound, "Search scope not found")
		return
	}
	var files []*node
	if depthInfinite {
		files, err = v.walk(sn)
	} else {
		files, err = v.list(sn)
	}
	if err != nil {
		s.serverError(w, err)
		return
	}

	where := bs.child(nsDAV, "where")
	var cond *xmlNode
	if where != nil && len(where.Children) > 0 {
		cond = where.Children[0]
	}
	matched := files[:0]
	for _, n := range files {
		if cond == nil || s.evalSearch(n.owner, cond, n.fi) {
			matched = append(matched, n)
		}
	}

	if ob := bs.child(nsDAV, "orderby"); ob != nil {
		orders := ob.children(nsDAV, "order")
		sort.SliceStable(matched, func(i, j int) bool {
			for _, o := range orders {
				var pn xml.Name
				if p := o.child(nsDAV, "prop"); p != nil && len(p.Children) > 0 {
					pn = p.Children[0].Name
				}
				c := compareSearchValues(searchValue(matched[i].owner, matched[i].fi, pn), searchValue(matched[j].owner, matched[j].fi, pn))
				if c == 0 {
					continue
				}
				if o.child(nsDAV, "descending") != nil {
					return c > 0
				}
				return c < 0
			}
			return false
		})
	}

	if lim := bs.child(nsDAV, "limit"); lim != nil {
		if first, err := strconv.Atoi(lim.child(nsNC, "firstresult").text()); err == nil && first > 0 {
			if first > len(matched) {
				first = len(matched)
			}
			matched = matched[first:]
		}
		if n, err := strconv.Atoi(lim.child(nsDAV, "nresults").text()); err == nil && n >= 0 && n < len(matched) {
			matched = matched[:n]
		}
	}

	ms := &multistatus{}
	for _, n := range matched {
		ms.Responses = append(ms.Responses, buildResponse(v.href(n), pf, s.nodeProps(v, n), fileAllProps))
	}
	writeMultistatus(w, ms)
}

// searchScope maps the scope href ("/files/<user>/path", possibly as a full
// URL path) to a path relative to the user's files.
func (s *Server) searchScope(v *view, href string) (string, bool) {
	if pu, err := url.Parse(href); err == nil {
		href = pu.Path
	}
	if v.user == nil {
		// public link: scope is relative to the share root
		return cleanRel(strings.TrimPrefix(href, v.hrefBase))
	}
	u := v.user
	href = strings.TrimPrefix(href, s.davRoot())
	href = strings.TrimPrefix(href, "/remote.php/dav")
	href = strings.Trim(href, "/")
	parts := strings.SplitN(href, "/", 3)
	if len(parts) < 2 || parts[0] != "files" || !strings.EqualFold(parts[1], u.Username) {
		return "", false
	}
	rest := ""
	if len(parts) == 3 {
		rest = parts[2]
	}
	return cleanRel(rest)
}

// searchValue returns a comparable value (string or int64) for a property.
func searchValue(u *User, fi *fileInfo, n xml.Name) any {
	switch n.Local {
	case "getcontenttype":
		return fi.Mime
	case "getlastmodified", "creationdate", "upload_time", "creation_time", "last_activity":
		return fi.Mtime
	case "displayname", "name":
		return strings.ToLower(fi.Name)
	case "getcontentlength", "size":
		return fi.Size
	case "fileid", "id":
		return fi.ID
	case "favorite":
		if fi.Favorite {
			return int64(1)
		}
		return int64(0)
	case "owner-id":
		return strings.ToLower(u.Username)
	case "resourcetype":
		if fi.IsDir {
			return "collection"
		}
		return ""
	}
	return nil
}

func compareSearchValues(a, b any) int {
	switch av := a.(type) {
	case int64:
		bv, _ := b.(int64)
		switch {
		case av < bv:
			return -1
		case av > bv:
			return 1
		}
		return 0
	case string:
		bv, _ := b.(string)
		return strings.Compare(av, bv)
	}
	return 0
}

// literalValue converts a literal to the type of the property value.
func literalValue(prop any, lit string) any {
	switch prop.(type) {
	case int64:
		if n, err := strconv.ParseInt(lit, 10, 64); err == nil {
			return n
		}
		for _, layout := range []string{time.RFC3339, http.TimeFormat, "2006-01-02T15:04:05", "2006-01-02"} {
			if t, err := time.Parse(layout, lit); err == nil {
				return t.Unix()
			}
		}
		return int64(0)
	case string:
		if _, ok := prop.(string); ok {
			return strings.ToLower(lit)
		}
	}
	return lit
}

func likeToRegexp(pattern string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("(?is)^")
	for _, r := range pattern {
		switch r {
		case '%':
			b.WriteString(".*")
		case '_':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return regexp.MustCompile("^$")
	}
	return re
}

func (s *Server) evalSearch(u *User, n *xmlNode, fi *fileInfo) bool {
	if n.Name.Space != nsDAV {
		return true
	}
	switch n.Name.Local {
	case "and":
		for _, c := range n.Children {
			if !s.evalSearch(u, c, fi) {
				return false
			}
		}
		return true
	case "or":
		for _, c := range n.Children {
			if s.evalSearch(u, c, fi) {
				return true
			}
		}
		return len(n.Children) == 0
	case "not":
		return len(n.Children) == 0 || !s.evalSearch(u, n.Children[0], fi)
	case "is-collection":
		return fi.IsDir
	case "is-defined":
		return true
	}
	var pn xml.Name
	if p := n.child(nsDAV, "prop"); p != nil && len(p.Children) > 0 {
		pn = p.Children[0].Name
	}
	val := searchValue(u, fi, pn)
	if val == nil {
		return false
	}
	litText := strings.TrimSpace(n.child(nsDAV, "literal").Text)
	switch n.Name.Local {
	case "like":
		str, _ := val.(string)
		if pn.Local == "getcontenttype" {
			str = fi.Mime
		}
		return likeToRegexp(litText).MatchString(str)
	case "eq":
		if s, ok := val.(string); ok && pn.Local == "getcontenttype" {
			return strings.EqualFold(s, litText)
		}
		return compareSearchValues(val, literalValue(val, litText)) == 0
	case "gt":
		return compareSearchValues(val, literalValue(val, litText)) > 0
	case "gte":
		return compareSearchValues(val, literalValue(val, litText)) >= 0
	case "lt":
		return compareSearchValues(val, literalValue(val, litText)) < 0
	case "lte":
		return compareSearchValues(val, literalValue(val, litText)) <= 0
	}
	return true
}
