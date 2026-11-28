package server

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Shared parts of the calendar and contacts web pages: storing objects,
// managing collections, import and export.

// storeObject validates data like a CalDAV/CardDAV PUT does and stores it.
func (s *Server) storeObject(c *collection, uri, data string, create bool) error {
	o := &pimObject{URI: uri, Data: data, Etag: md5Hex([]byte(data)), Size: int64(len(data)), LastMod: time.Now().Unix()}
	var err error
	if c.Kind == kindCal {
		o.CompType, o.UID, o.First, o.Last, err = calendarObjectInfo(data)
	} else {
		o.UID, err = vcardUID(data)
	}
	if err != nil {
		return err
	}
	return s.putObject(c, o, create)
}

// objectURIForUID returns the URI of the object with this UID, or a new one.
func (s *Server) objectURIForUID(c *collection, uid, ext string) (uri string, exists bool) {
	if uid != "" {
		if err := s.db.QueryRow(`SELECT uri FROM objects WHERE collection_id=? AND uid=?`, c.ID, uid).Scan(&uri); err == nil {
			return uri, true
		}
	}
	return s.freeObjectURI(c, uid, ext), false
}

var safeURIChars = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,180}$`)

// freeObjectURI derives an unused object name from base (usually the UID).
func (s *Server) freeObjectURI(c *collection, base, ext string) string {
	if !safeURIChars.MatchString(base) || strings.HasPrefix(base, ".") {
		base = newUID()
	}
	uri := base + ext
	for i := 2; ; i++ {
		if o, _ := s.getObject(c, uri); o == nil {
			return uri
		}
		uri = fmt.Sprintf("%s-%d%s", base, i, ext)
	}
}

// moveObject moves an object to another collection of the same kind.
func (s *Server) moveObject(from, to *collection, uri, data string) (string, error) {
	newURI := uri
	if o, _ := s.getObject(to, uri); o != nil {
		newURI = s.freeObjectURI(to, "", ".ics")
		if to.Kind == kindCard {
			newURI = s.freeObjectURI(to, "", ".vcf")
		}
	}
	if err := s.storeObject(to, newURI, data, true); err != nil {
		return "", err
	}
	return newURI, s.deleteObject(from, uri)
}

var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}([0-9a-fA-F]{2})?$`)

// webColor returns a #rrggbb color for the page (clients also use #rrggbbaa).
func webColor(c string) string {
	if !hexColor.MatchString(c) {
		return defaultCalColor
	}
	return strings.ToLower(c[:7])
}

// textOn returns a readable text color on background bg (#rrggbb).
func textOn(bg string) string {
	r, _ := strconv.ParseUint(bg[1:3], 16, 8)
	g, _ := strconv.ParseUint(bg[3:5], 16, 8)
	b, _ := strconv.ParseUint(bg[5:7], 16, 8)
	if 0.299*float64(r)+0.587*float64(g)+0.114*float64(b) > 165 {
		return "#1f2328"
	}
	return "#ffffff"
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

// collectionAction handles create / update / delete of calendars and
// address books from the web pages.
func (s *Server) collectionAction(u *User, kind pimKind, r *http.Request) (string, error) {
	what := "Calendar"
	if kind == kindCard {
		what = "Address book"
	}
	name := strings.TrimSpace(r.FormValue("name"))
	switch r.FormValue("action") {
	case "create":
		if name == "" {
			return "", errors.New("please enter a name")
		}
		// The URL name can be given to match collections of another server.
		uri := strings.TrimSpace(r.FormValue("uri"))
		if uri != "" {
			if !safeURIChars.MatchString(uri) || strings.HasPrefix(uri, ".") {
				return "", errors.New("the name in the URL may only contain letters, digits and . _ @ -")
			}
			if c, _ := s.getCollection(u, kind, uri); c != nil {
				return "", fmt.Errorf("%q already exists", uri)
			}
		} else {
			base := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(name), "-"), "-")
			if base == "" {
				base = strings.ToLower(what)[:4]
			}
			uri = base
			for i := 2; ; i++ {
				if c, _ := s.getCollection(u, kind, uri); c == nil {
					break
				}
				uri = fmt.Sprintf("%s-%d", base, i)
			}
		}
		c, err := s.createCollection(u, kind, uri, name, "")
		if err != nil {
			return "", err
		}
		if kind == kindCal && hexColor.MatchString(r.FormValue("color")) {
			c.Color = r.FormValue("color")
			s.saveCollection(c)
		}
		return what + " created.", nil
	case "update":
		c, err := s.getCollection(u, kind, r.FormValue("col"))
		if err != nil || c == nil {
			return "", errors.New(strings.ToLower(what) + " not found")
		}
		if name == "" {
			return "", errors.New("please enter a name")
		}
		c.DisplayName = name
		if kind == kindCal && hexColor.MatchString(r.FormValue("color")) {
			c.Color = r.FormValue("color")
		}
		return what + " saved.", s.saveCollection(c)
	case "delete":
		c, err := s.getCollection(u, kind, r.FormValue("col"))
		if err != nil || c == nil {
			return "", errors.New(strings.ToLower(what) + " not found")
		}
		if err := s.deleteCollection(c); err != nil {
			return "", err
		}
		if c.shared() {
			return fmt.Sprintf("Removed %q (shared by %s) from your calendars.", c.DisplayName, c.OwnerName), nil
		}
		return fmt.Sprintf("%s %q deleted.", what, c.DisplayName), nil
	}
	return "", errors.New("unknown action")
}

// importObjects stores the events / contacts of an .ics or .vcf file.
// Objects whose UID already exists in the collection are updated.
func (s *Server) importObjects(c *collection, data string) (added, updated, skipped int, err error) {
	roots, err := parseVObjects(data)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("the file could not be read: %v", err)
	}
	store := func(uid, ext, data string) {
		uri, exists := s.objectURIForUID(c, uid, ext)
		if err := s.storeObject(c, uri, data, !exists); err != nil {
			skipped++
		} else if exists {
			updated++
		} else {
			added++
		}
	}
	found := false
	for _, root := range roots {
		switch {
		case c.Kind == kindCard && root.Name == "VCARD":
			found = true
			uid := root.text("UID")
			if uid == "" {
				uid = newUID()
				root.Props = append(root.Props, newVLine("UID", escapeText(uid)))
			}
			if root.prop("VERSION") == nil {
				root.Props = append([]*vline{newVLine("VERSION", "3.0")}, root.Props...)
			}
			store(uid, ".vcf", root.String())
		case c.Kind == kindCal && root.Name == "VCALENDAR":
			found = true
			for _, g := range splitCalendar(root) {
				store(g.uid, ".ics", g.cal.String())
			}
		}
	}
	if !found {
		if c.Kind == kindCal {
			return 0, 0, 0, errors.New("no calendar data found (expected an .ics file)")
		}
		return 0, 0, 0, errors.New("no contacts found (expected a .vcf file)")
	}
	return added, updated, skipped, nil
}

type calGroup struct {
	uid string
	cal *vnode
}

// splitCalendar splits a VCALENDAR into one calendar object per UID (an
// event with its changed occurrences), each with the time zones it uses.
func splitCalendar(root *vnode) []calGroup {
	tzs := map[string]*vnode{}
	for _, tz := range root.children("VTIMEZONE") {
		tzs[tz.text("TZID")] = tz
	}
	var order []string
	byUID := map[string][]*vnode{}
	for _, comp := range root.Children {
		switch comp.Name {
		case "VEVENT", "VTODO", "VJOURNAL":
		default:
			continue
		}
		uid := comp.text("UID")
		if uid == "" {
			uid = newUID()
			comp.Props = append(comp.Props, newVLine("UID", escapeText(uid)))
		}
		if _, ok := byUID[uid]; !ok {
			order = append(order, uid)
		}
		byUID[uid] = append(byUID[uid], comp)
	}
	prodid := root.prop("PRODID")
	if prodid == nil {
		prodid = newVLine("PRODID", "-//Talanor//Web//EN")
	}
	var out []calGroup
	for _, uid := range order {
		cal := &vnode{Name: "VCALENDAR", Props: []*vline{newVLine("VERSION", "2.0"), prodid}}
		if cs := root.prop("CALSCALE"); cs != nil {
			cal.Props = append(cal.Props, cs)
		}
		used := map[string]bool{}
		for _, comp := range byUID[uid] {
			collectTZIDs(comp, used)
		}
		for _, tz := range root.children("VTIMEZONE") {
			if used[tz.text("TZID")] {
				cal.Children = append(cal.Children, tz)
			}
		}
		cal.Children = append(cal.Children, byUID[uid]...)
		out = append(out, calGroup{uid, cal})
	}
	return out
}

func collectTZIDs(n *vnode, used map[string]bool) {
	for _, p := range n.Props {
		if tz := p.param("TZID"); tz != "" {
			used[tz] = true
		}
	}
	for _, c := range n.Children {
		collectTZIDs(c, used)
	}
}

// readImportFile reads the uploaded file of an import form (CSRF checked).
func (s *Server) readImportFile(w http.ResponseWriter, r *http.Request, ws *webSession) (string, error) {
	const maxImport = 64 << 20
	r.Body = http.MaxBytesReader(w, r.Body, maxImport)
	if err := r.ParseMultipartForm(maxImport); err != nil {
		log.Printf("import upload by %s failed (Content-Length %d, browser sent %q bytes): %v",
			ws.user.Username, r.ContentLength, r.Header.Get("X-Import-Size"), err)
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return "", fmt.Errorf("the file is too large (max. %d MB)", maxImport>>20)
		}
		return "", fmt.Errorf("the upload was interrupted or incomplete (%v)", err)
	}
	if !ws.csrfOK(r) {
		return "", errors.New("invalid request, please reload the page")
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		return "", errors.New("please choose a file")
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		return "", errors.New("the file could not be read")
	}
	return string(b), nil
}

// exportCollection sends a whole calendar / address book as a download.
func (s *Server) exportCollection(w http.ResponseWriter, r *http.Request, c *collection) {
	ext := ".ics"
	if c.Kind == kindCard {
		ext = ".vcf"
	}
	name := c.DisplayName
	if name == "" {
		name = c.URI
	}
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name+ext))
	s.pimExport(w, r, c)
}

// withMessage adds a message or error to target, for the page to show.
func withMessage(target, msg string, err error) string {
	frag := ""
	if i := strings.IndexByte(target, '#'); i >= 0 {
		target, frag = target[:i], target[i:]
	}
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	if err != nil {
		target += sep + "err=" + url.QueryEscape(err.Error())
	} else if msg != "" {
		target += sep + "msg=" + url.QueryEscape(msg)
	}
	return target + frag
}

// redirectWith redirects to target, adding a message or error.
func redirectWith(w http.ResponseWriter, r *http.Request, target, msg string, err error) {
	http.Redirect(w, r, withMessage(target, msg, err), http.StatusSeeOther)
}

// importReply answers an import: a redirect for the plain form, JSON for the
// fetch upload of the page script ({"location"} on success, plus "error").
func importReply(w http.ResponseWriter, r *http.Request, target, msg string, err error) {
	if r.Header.Get("X-Requested-With") != "fetch" {
		redirectWith(w, r, target, msg, err)
		return
	}
	res := map[string]string{"location": withMessage(target, msg, err)}
	status := http.StatusOK
	if err != nil {
		res["error"] = err.Error()
		status = http.StatusBadRequest
	}
	writeJSON(w, status, res)
}
