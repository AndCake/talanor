package server

import (
	"database/sql"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// CalDAV and CardDAV share almost all of their logic: a home collection that
// contains collections (calendars / address books) which contain objects
// (events and tasks / vCards).

type pimKind string

const (
	kindCal  pimKind = "cal"
	kindCard pimKind = "card"
)

const syncTokenPrefix = "http://sabre.io/ns/sync/"

type collection struct {
	ID          int64
	Kind        pimKind
	URI         string
	DisplayName string
	Description string
	Color       string
	Components  string
	Order       int
	Timezone    string
	SyncToken   int64

	// Set when the collection belongs to another user and is shared with
	// the requesting user. URI, DisplayName, Color and Order are then the
	// recipient's.
	ShareID   int64
	ReadOnly  bool
	OwnerURI  string // the collection's name in the owner's home
	Owner     string // owner user name
	OwnerName string // owner display name

	defaultName, defaultColor string // of a shared collection, without the recipient's settings
}

func (c *collection) shared() bool { return c.ShareID != 0 }

type pimObject struct {
	ID       int64
	URI      string
	Data     string
	Etag     string
	Size     int64
	LastMod  int64
	CompType string
	UID      string
	First    int64
	Last     int64
}

func (s *Server) homeHref(u *User, kind pimKind) string {
	if kind == kindCal {
		return s.davRoot() + "/calendars/" + encodePath(u.Username) + "/"
	}
	return s.davRoot() + "/addressbooks/users/" + encodePath(u.Username) + "/"
}

func (s *Server) collectionHref(u *User, c *collection) string {
	return s.homeHref(u, c.Kind) + encodePath(c.URI) + "/"
}

func (s *Server) objectHref(u *User, c *collection, uri string) string {
	return s.collectionHref(u, c) + encodePath(uri)
}

// --- storage ---

const collectionCols = `id, kind, uri, displayname, description, color, components, sort_order, timezone, synctoken`

func scanCollection(row interface{ Scan(...any) error }) (*collection, error) {
	c := &collection{}
	err := row.Scan(&c.ID, &c.Kind, &c.URI, &c.DisplayName, &c.Description, &c.Color, &c.Components, &c.Order, &c.Timezone, &c.SyncToken)
	return c, err
}

// listCollections returns the user's own collections followed by the ones
// shared with the user.
func (s *Server) listCollections(u *User, kind pimKind) ([]*collection, error) {
	own, err := s.ownCollections(u, kind)
	if err != nil {
		return nil, err
	}
	shared, err := s.sharedCollections(u, kind, "")
	return append(own, shared...), err
}

func (s *Server) ownCollections(u *User, kind pimKind) ([]*collection, error) {
	rows, err := s.db.Query(`SELECT `+collectionCols+` FROM collections WHERE user_id=? AND kind=? ORDER BY sort_order, id`, u.ID, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*collection
	for rows.Next() {
		c, err := scanCollection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// getCollection returns the user's collection named uri, own or shared.
func (s *Server) getCollection(u *User, kind pimKind, uri string) (*collection, error) {
	c, err := s.ownCollection(u, kind, uri)
	if c != nil || err != nil {
		return c, err
	}
	shared, err := s.sharedCollections(u, kind, uri)
	if len(shared) == 0 {
		return nil, err
	}
	return shared[0], nil
}

func (s *Server) ownCollection(u *User, kind pimKind, uri string) (*collection, error) {
	c, err := scanCollection(s.db.QueryRow(`SELECT `+collectionCols+` FROM collections WHERE user_id=? AND kind=? AND uri=?`, u.ID, kind, uri))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return c, err
}

// defaultCalColor is the colour of new calendars and task lists: the
// theme's amber.
const defaultCalColor = "#f5a623"

func (s *Server) createCollection(u *User, kind pimKind, uri, name, components string) (*collection, error) {
	color := ""
	if kind == kindCal {
		color = defaultCalColor
		if components == "" {
			components = "VEVENT,VTODO"
		}
	}
	_, err := s.db.Exec(`INSERT INTO collections(user_id, kind, uri, displayname, color, components) VALUES(?,?,?,?,?,?)`,
		u.ID, kind, uri, name, color, components)
	if err != nil {
		return nil, err
	}
	return s.ownCollection(u, kind, uri)
}

// saveCollection stores changed properties. For a shared collection only
// the recipient's name, color and order are stored.
func (s *Server) saveCollection(c *collection) error {
	if c.shared() {
		return s.saveShareSettings(c)
	}
	_, err := s.db.Exec(`UPDATE collections SET displayname=?, description=?, color=?, components=?, sort_order=?, timezone=? WHERE id=?`,
		c.DisplayName, c.Description, c.Color, c.Components, c.Order, c.Timezone, c.ID)
	return err
}

const objectCols = `id, uri, data, etag, size, lastmodified, componenttype, uid, firstoccurence, lastoccurence`

func scanObject(row interface{ Scan(...any) error }) (*pimObject, error) {
	o := &pimObject{}
	err := row.Scan(&o.ID, &o.URI, &o.Data, &o.Etag, &o.Size, &o.LastMod, &o.CompType, &o.UID, &o.First, &o.Last)
	return o, err
}

func (s *Server) listObjects(c *collection) ([]*pimObject, error) {
	rows, err := s.db.Query(`SELECT `+objectCols+` FROM objects WHERE collection_id=? ORDER BY uri`, c.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*pimObject
	for rows.Next() {
		o, err := scanObject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Server) getObject(c *collection, uri string) (*pimObject, error) {
	o, err := scanObject(s.db.QueryRow(`SELECT `+objectCols+` FROM objects WHERE collection_id=? AND uri=?`, c.ID, uri))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return o, err
}

// recordChange must run inside tx; it logs the change and advances the token.
func recordChange(tx *sql.Tx, c *collection, uri string, op int) error {
	if _, err := tx.Exec(`INSERT INTO changes(collection_id, uri, synctoken, operation)
		SELECT id, ?, synctoken, ? FROM collections WHERE id=?`, uri, op, c.ID); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE collections SET synctoken = synctoken + 1 WHERE id=?`, c.ID)
	return err
}

func (s *Server) putObject(c *collection, o *pimObject, create bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO objects(collection_id, uri, data, etag, size, lastmodified, componenttype, uid, firstoccurence, lastoccurence)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(collection_id, uri) DO UPDATE SET data=excluded.data, etag=excluded.etag, size=excluded.size,
		lastmodified=excluded.lastmodified, componenttype=excluded.componenttype, uid=excluded.uid,
		firstoccurence=excluded.firstoccurence, lastoccurence=excluded.lastoccurence`,
		c.ID, o.URI, o.Data, o.Etag, o.Size, o.LastMod, o.CompType, o.UID, o.First, o.Last)
	if err != nil {
		return err
	}
	op := 2
	if create {
		op = 1
	}
	if err := recordChange(tx, c, o.URI, op); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) deleteObject(c *collection, uri string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM objects WHERE collection_id=? AND uri=?`, c.ID, uri); err != nil {
		return err
	}
	if err := recordChange(tx, c, uri, 3); err != nil {
		return err
	}
	return tx.Commit()
}

// --- request handling ---

func (s *Server) handlePIM(w http.ResponseWriter, r *http.Request, u *User, kind pimKind, rest string) {
	var segs []string
	if rest != "" {
		segs = strings.Split(rest, "/")
	}
	switch len(segs) {
	case 0:
		s.pimHome(w, r, u, kind)
		return
	case 1, 2:
	default:
		davError(w, http.StatusNotFound, "Not found")
		return
	}
	c, err := s.getCollection(u, kind, segs[0])
	if err != nil {
		s.serverError(w, err)
		return
	}
	if len(segs) == 1 {
		if c == nil {
			switch r.Method {
			case "MKCALENDAR", "MKCOL":
				s.pimCreateCollection(w, r, u, kind, segs[0])
			default:
				davError(w, http.StatusNotFound, "Collection not found")
			}
			return
		}
		s.pimCollection(w, r, u, c)
		return
	}
	if c == nil {
		davError(w, http.StatusNotFound, "Collection not found")
		return
	}
	s.pimObjectRequest(w, r, u, c, segs[1])
}

func (s *Server) pimHome(w http.ResponseWriter, r *http.Request, u *User, kind pimKind) {
	switch r.Method {
	case http.MethodHead:
		w.WriteHeader(http.StatusOK)
		return
	case "PROPFIND":
	case "REPORT":
		writeMultistatus(w, &multistatus{})
		return
	case "PROPPATCH":
		root, _ := parseXMLBody(r)
		writePropPatchResult(w, s.homeHref(u, kind), proppatchNames(root), http.StatusOK)
		return
	default:
		davError(w, http.StatusMethodNotAllowed, "Not allowed")
		return
	}
	pf, err := parsePropfind(r)
	if err != nil {
		davError(w, http.StatusBadRequest, "Invalid PROPFIND body")
		return
	}
	homeProps := func(n xml.Name) (string, bool) {
		if n.Space == nsDAV {
			switch n.Local {
			case "resourcetype":
				return "<d:collection/>", true
			case "current-user-principal", "owner":
				return hrefElem(s.principalHref(u)), true
			case "current-user-privilege-set":
				return privilegeSet, true
			}
		}
		return s.principalProps(u)(n)
	}
	ms := &multistatus{Responses: []davResponse{buildResponse(s.homeHref(u, kind), pf, homeProps, []xml.Name{dav("resourcetype")})}}
	if r.Header.Get("Depth") != "0" {
		cols, err := s.listCollections(u, kind)
		if err != nil {
			s.serverError(w, err)
			return
		}
		for _, c := range cols {
			ms.Responses = append(ms.Responses, buildResponse(s.collectionHref(u, c), pf, s.collectionProps(u, c), collectionAllProps(c.Kind)))
		}
	}
	writeMultistatus(w, ms)
}

func collectionAllProps(kind pimKind) []xml.Name {
	all := []xml.Name{dav("resourcetype"), dav("displayname"), dav("sync-token"), {Space: nsCS, Local: "getctag"}}
	if kind == kindCal {
		all = append(all, xml.Name{Space: nsCal, Local: "supported-calendar-component-set"}, xml.Name{Space: nsApple, Local: "calendar-color"})
	}
	return all
}

func (s *Server) collectionProps(u *User, c *collection) propGetter {
	token := syncTokenPrefix + strconv.FormatInt(c.SyncToken, 10)
	return func(n xml.Name) (string, bool) {
		switch n.Space {
		case nsDAV:
			switch n.Local {
			case "resourcetype":
				if c.Kind == kindCal {
					return "<d:collection/><cal:calendar/>", true
				}
				return "<d:collection/><card:addressbook/>", true
			case "displayname":
				return xmlEsc(c.DisplayName), true
			case "sync-token":
				return xmlEsc(token), true
			case "current-user-principal":
				return hrefElem(s.principalHref(u)), true
			case "owner":
				if c.shared() {
					return hrefElem(s.davRoot() + "/principals/users/" + encodePath(c.Owner) + "/"), true
				}
				return hrefElem(s.principalHref(u)), true
			case "current-user-privilege-set":
				return c.privileges(), true
			case "supported-report-set":
				if c.Kind == kindCal {
					return `<d:supported-report><d:report><cal:calendar-multiget/></d:report></d:supported-report>` +
						`<d:supported-report><d:report><cal:calendar-query/></d:report></d:supported-report>` +
						`<d:supported-report><d:report><d:sync-collection/></d:report></d:supported-report>`, true
				}
				return `<d:supported-report><d:report><card:addressbook-multiget/></d:report></d:supported-report>` +
					`<d:supported-report><d:report><card:addressbook-query/></d:report></d:supported-report>` +
					`<d:supported-report><d:report><d:sync-collection/></d:report></d:supported-report>`, true
			}
		case nsCS:
			if n.Local == "getctag" {
				return xmlEsc(token), true
			}
		case nsCal:
			if c.Kind != kindCal {
				return "", false
			}
			switch n.Local {
			case "calendar-description":
				return xmlEsc(c.Description), true
			case "supported-calendar-component-set":
				var b strings.Builder
				for _, comp := range strings.Split(c.Components, ",") {
					if comp = strings.TrimSpace(comp); comp != "" {
						b.WriteString(`<cal:comp name="` + xmlEsc(comp) + `"/>`)
					}
				}
				return b.String(), true
			case "supported-calendar-data":
				return `<cal:calendar-data content-type="text/calendar" version="2.0"/>`, true
			case "calendar-timezone":
				if c.Timezone == "" {
					return "", false
				}
				return xmlEsc(c.Timezone), true
			case "max-resource-size":
				return "10000000", true
			case "schedule-calendar-transp":
				return "<cal:opaque/>", true
			}
		case nsApple:
			if c.Kind != kindCal {
				return "", false
			}
			switch n.Local {
			case "calendar-color":
				return xmlEsc(c.Color), true
			case "calendar-order":
				return strconv.Itoa(c.Order), true
			}
		case nsCard:
			if c.Kind != kindCard {
				return "", false
			}
			switch n.Local {
			case "addressbook-description":
				return xmlEsc(c.Description), true
			case "supported-address-data":
				return `<card:address-data-type content-type="text/vcard" version="3.0"/>` +
					`<card:address-data-type content-type="text/vcard" version="4.0"/>`, true
			case "max-resource-size":
				return "10000000", true
			}
		}
		return "", false
	}
}

func (c *collection) contentType(o *pimObject) string {
	if c.Kind == kindCard {
		return "text/vcard; charset=utf-8"
	}
	ct := "text/calendar; charset=utf-8"
	if o != nil && o.CompType != "" {
		ct += "; component=" + strings.ToLower(o.CompType)
	}
	return ct
}

func (s *Server) objectProps(c *collection, o *pimObject) propGetter {
	return func(n xml.Name) (string, bool) {
		switch n.Space {
		case nsDAV:
			switch n.Local {
			case "getetag":
				return xmlEsc(`"` + o.Etag + `"`), true
			case "getcontenttype":
				return xmlEsc(c.contentType(o)), true
			case "getcontentlength":
				return strconv.FormatInt(o.Size, 10), true
			case "getlastmodified":
				return time.Unix(o.LastMod, 0).UTC().Format(http.TimeFormat), true
			case "resourcetype":
				return "", true
			case "current-user-privilege-set":
				return c.privileges(), true
			}
		case nsCal:
			if n.Local == "calendar-data" && c.Kind == kindCal {
				return xmlEsc(o.Data), true
			}
		case nsCard:
			if n.Local == "address-data" && c.Kind == kindCard {
				return xmlEsc(o.Data), true
			}
		}
		return "", false
	}
}

var objectAllProps = []xml.Name{dav("getetag"), dav("getcontenttype"), dav("getcontentlength"), dav("getlastmodified"), dav("resourcetype")}

func proppatchNames(root *xmlNode) []xml.Name {
	var names []xml.Name
	if root == nil {
		return nil
	}
	for _, op := range root.Children {
		for _, p := range op.child(nsDAV, "prop").Children {
			names = append(names, p.Name)
		}
	}
	return names
}

// applyCollectionProps applies the known properties from a <d:prop> element.
func applyCollectionProps(c *collection, prop *xmlNode, remove bool) {
	if prop == nil {
		return
	}
	for _, p := range prop.Children {
		v := p.text()
		if remove {
			v = ""
		}
		switch {
		case p.is(nsDAV, "displayname"):
			c.DisplayName = v
		case p.is(nsCal, "calendar-description"), p.is(nsCard, "addressbook-description"):
			c.Description = v
		case p.is(nsApple, "calendar-color"):
			c.Color = v
		case p.is(nsApple, "calendar-order"):
			c.Order, _ = strconv.Atoi(v)
		case p.is(nsCal, "calendar-timezone"):
			c.Timezone = p.Text
			if remove {
				c.Timezone = ""
			}
		case p.is(nsCal, "supported-calendar-component-set") && !remove:
			var comps []string
			for _, comp := range p.children(nsCal, "comp") {
				if name := strings.ToUpper(comp.attr("name")); name != "" {
					comps = append(comps, name)
				}
			}
			if len(comps) > 0 {
				c.Components = strings.Join(comps, ",")
			}
		}
	}
}

func (s *Server) pimCreateCollection(w http.ResponseWriter, r *http.Request, u *User, kind pimKind, uri string) {
	if strings.HasPrefix(uri, ".") || uri == "" {
		davError(w, http.StatusForbidden, "Invalid collection name")
		return
	}
	root, err := parseXMLBody(r)
	if err != nil {
		davError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	var prop *xmlNode
	if root != nil {
		prop = root.child(nsDAV, "set").child(nsDAV, "prop")
	}
	if r.Method == "MKCALENDAR" {
		if kind != kindCal {
			davError(w, http.StatusForbidden, "Calendars can only be created in the calendar home")
			return
		}
	} else if rt := prop.child(nsDAV, "resourcetype"); rt != nil {
		isCal := rt.child(nsCal, "calendar") != nil
		isCard := rt.child(nsCard, "addressbook") != nil
		if (kind == kindCal && !isCal) || (kind == kindCard && !isCard) {
			davError(w, http.StatusForbidden, "Unsupported resource type for this collection")
			return
		}
	} else if kind == kindCal {
		davError(w, http.StatusForbidden, "Use MKCALENDAR to create calendars")
		return
	}
	c, err := s.createCollection(u, kind, uri, uri, "")
	if err != nil {
		s.serverError(w, err)
		return
	}
	applyCollectionProps(c, prop, false)
	if err := s.saveCollection(c); err != nil {
		s.serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func (s *Server) pimCollection(w http.ResponseWriter, r *http.Request, u *User, c *collection) {
	switch r.Method {
	case "PROPFIND":
		pf, err := parsePropfind(r)
		if err != nil {
			davError(w, http.StatusBadRequest, "Invalid PROPFIND body")
			return
		}
		ms := &multistatus{Responses: []davResponse{buildResponse(s.collectionHref(u, c), pf, s.collectionProps(u, c), collectionAllProps(c.Kind))}}
		if r.Header.Get("Depth") == "1" {
			objs, err := s.listObjects(c)
			if err != nil {
				s.serverError(w, err)
				return
			}
			for _, o := range objs {
				ms.Responses = append(ms.Responses, buildResponse(s.objectHref(u, c, o.URI), pf, s.objectProps(c, o), objectAllProps))
			}
		}
		writeMultistatus(w, ms)
	case "PROPPATCH":
		root, err := parseXMLBody(r)
		if err != nil || !root.is(nsDAV, "propertyupdate") {
			davError(w, http.StatusBadRequest, "Invalid PROPPATCH body")
			return
		}
		for _, op := range root.Children {
			applyCollectionProps(c, op.child(nsDAV, "prop"), op.is(nsDAV, "remove"))
		}
		if err := s.saveCollection(c); err != nil {
			s.serverError(w, err)
			return
		}
		writePropPatchResult(w, s.collectionHref(u, c), proppatchNames(root), http.StatusOK)
	case http.MethodDelete:
		// For a calendar shared with the user this only ends the share.
		if err := s.deleteCollection(c); err != nil {
			s.serverError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "REPORT":
		s.pimReport(w, r, u, c)
	case "MKCALENDAR", "MKCOL":
		davError(w, http.StatusMethodNotAllowed, "The resource you tried to create already exists")
	case http.MethodGet, http.MethodHead:
		s.pimExport(w, r, c)
	default:
		davError(w, http.StatusMethodNotAllowed, "Not allowed")
	}
}

var tzidLine = regexp.MustCompile(`(?m)^TZID[^:\r\n]*:([^\r\n]*)`)

// pimExport returns the whole collection as one .ics / .vcf file.
func (s *Server) pimExport(w http.ResponseWriter, r *http.Request, c *collection) {
	objs, err := s.listObjects(c)
	if err != nil {
		s.serverError(w, err)
		return
	}
	var b strings.Builder
	if c.Kind == kindCard {
		w.Header().Set("Content-Type", "text/vcard; charset=utf-8")
		for _, o := range objs {
			b.WriteString(strings.TrimRight(o.Data, "\r\n") + "\r\n")
		}
	} else {
		w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
		b.WriteString("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Talanor//EN\r\n")
		seenTZ := map[string]bool{}
		for _, o := range objs {
			var stack []string
			var block strings.Builder
			for _, line := range unfoldLines(o.Data) {
				p := parseContentLine(line)
				if p.Name == "BEGIN" {
					stack = append(stack, strings.ToUpper(p.Value))
				}
				if len(stack) >= 2 {
					block.WriteString(line + "\r\n")
				}
				if p.Name == "END" && len(stack) > 0 {
					stack = stack[:len(stack)-1]
					if len(stack) == 1 {
						blk := block.String()
						block.Reset()
						if strings.HasPrefix(blk, "BEGIN:VTIMEZONE") {
							// One definition per TZID, even when objects
							// written by different apps define it differently.
							key := blk
							if m := tzidLine.FindStringSubmatch(blk); m != nil {
								key = m[1]
							}
							if seenTZ[key] {
								continue
							}
							seenTZ[key] = true
						}
						b.WriteString(blk)
					}
				}
			}
		}
		b.WriteString("END:VCALENDAR\r\n")
	}
	if r.Method == http.MethodHead {
		return
	}
	io.WriteString(w, b.String())
}

func (s *Server) pimObjectRequest(w http.ResponseWriter, r *http.Request, u *User, c *collection, uri string) {
	o, err := s.getObject(c, uri)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if c.ReadOnly && (r.Method == http.MethodPut || r.Method == http.MethodDelete) {
		davError(w, http.StatusForbidden, "This calendar is shared with you read-only", dav("need-privileges"))
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if o == nil {
			davError(w, http.StatusNotFound, "Object not found")
			return
		}
		w.Header().Set("Content-Type", c.contentType(o))
		w.Header().Set("ETag", `"`+o.Etag+`"`)
		w.Header().Set("Last-Modified", time.Unix(o.LastMod, 0).UTC().Format(http.TimeFormat))
		w.Header().Set("Content-Length", strconv.FormatInt(o.Size, 10))
		if r.Method == http.MethodGet {
			io.WriteString(w, o.Data)
		}
	case http.MethodPut:
		s.pimPut(w, r, u, c, uri, o)
	case http.MethodDelete:
		if o == nil {
			davError(w, http.StatusNotFound, "Object not found")
			return
		}
		if h := r.Header.Get("If-Match"); h != "" && !etagMatches(h, o.Etag) {
			davError(w, http.StatusPreconditionFailed, "Etag does not match")
			return
		}
		var itips []*ITIP
		owner := s.calOwner(u, c)
		if c.Kind == kindCal {
			_, itips = s.planSchedule(owner, o.Data, "")
		}
		if err := s.deleteObject(c, uri); err != nil {
			s.serverError(w, err)
			return
		}
		s.publishITIP(owner, itips)
		w.WriteHeader(http.StatusNoContent)
	case "PROPFIND":
		if o == nil {
			davError(w, http.StatusNotFound, "Object not found")
			return
		}
		pf, err := parsePropfind(r)
		if err != nil {
			davError(w, http.StatusBadRequest, "Invalid PROPFIND body")
			return
		}
		writeMultistatus(w, &multistatus{Responses: []davResponse{buildResponse(s.objectHref(u, c, uri), pf, s.objectProps(c, o), objectAllProps)}})
	case "PROPPATCH":
		root, _ := parseXMLBody(r)
		writePropPatchResult(w, s.objectHref(u, c, uri), proppatchNames(root), http.StatusOK)
	default:
		davError(w, http.StatusMethodNotAllowed, "Not allowed")
	}
}

func (s *Server) pimPut(w http.ResponseWriter, r *http.Request, u *User, c *collection, uri string, existing *pimObject) {
	if strings.HasPrefix(uri, ".") {
		davError(w, http.StatusForbidden, "Invalid name")
		return
	}
	if h := r.Header.Get("If-None-Match"); h != "" && existing != nil && etagMatches(h, existing.Etag) {
		davError(w, http.StatusPreconditionFailed, "Object already exists")
		return
	}
	if h := r.Header.Get("If-Match"); h != "" && (existing == nil || !etagMatches(h, existing.Etag)) {
		davError(w, http.StatusPreconditionFailed, "Etag does not match")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 10_000_001))
	if err != nil {
		davError(w, http.StatusBadRequest, "Could not read body")
		return
	}
	if len(body) > 10_000_000 {
		davError(w, http.StatusRequestEntityTooLarge, "Object too large")
		return
	}
	data := string(body)
	// Scheduling (invitations, answers) for calendar changes; the server may
	// adjust the object (sequence numbers, guests' answers).
	var itips []*ITIP
	var owner *User
	adjusted := false
	if c.Kind == kindCal {
		owner = s.calOwner(u, c)
		old := ""
		if existing != nil {
			old = existing.Data
		}
		var planned string
		planned, itips = s.planSchedule(owner, old, data)
		if planned != data {
			data, body, adjusted = planned, []byte(planned), true
		}
	}
	o := &pimObject{URI: uri, Data: data, Etag: md5Hex(body), Size: int64(len(body)), LastMod: time.Now().Unix()}
	if c.Kind == kindCal {
		o.CompType, o.UID, o.First, o.Last, err = calendarObjectInfo(data)
		if err != nil {
			davError(w, http.StatusUnsupportedMediaType, "Invalid calendar object: "+err.Error(), xml.Name{Space: nsCal, Local: "valid-calendar-data"})
			return
		}
	} else {
		o.UID, err = vcardUID(data)
		if err != nil {
			davError(w, http.StatusUnsupportedMediaType, "Invalid vCard: "+err.Error(), xml.Name{Space: nsCard, Local: "valid-address-data"})
			return
		}
	}
	if err := s.putObject(c, o, existing == nil); err != nil {
		s.serverError(w, err)
		return
	}
	if owner != nil {
		s.publishITIP(owner, itips)
	}
	if !adjusted { // a changed object has no ETag in the answer: the client fetches it again
		w.Header().Set("ETag", `"`+o.Etag+`"`)
	}
	if existing == nil {
		w.WriteHeader(http.StatusCreated)
	} else {
		w.WriteHeader(http.StatusNoContent)
	}
}

// --- REPORT ---

func (s *Server) pimReport(w http.ResponseWriter, r *http.Request, u *User, c *collection) {
	root, err := parseXMLBody(r)
	if err != nil || root == nil {
		davError(w, http.StatusBadRequest, "Invalid REPORT body")
		return
	}
	pf := &propfindRequest{props: childNames(root.child(nsDAV, "prop"))}
	if root.child(nsDAV, "allprop") != nil || len(pf.props) == 0 {
		pf = &propfindRequest{allProp: true}
	}
	ms := &multistatus{}
	addObject := func(o *pimObject) {
		ms.Responses = append(ms.Responses, buildResponse(s.objectHref(u, c, o.URI), pf, s.objectProps(c, o), objectAllProps))
	}

	switch {
	case root.is(nsCal, "calendar-multiget") || root.is(nsCard, "addressbook-multiget"):
		for _, h := range root.children(nsDAV, "href") {
			href := h.text()
			if pu, err := url.Parse(href); err == nil {
				href = pu.Path
			}
			uri := href[strings.LastIndexByte(strings.TrimRight(href, "/"), '/')+1:]
			o, err := s.getObject(c, uri)
			if err != nil {
				s.serverError(w, err)
				return
			}
			if o == nil {
				ms.Responses = append(ms.Responses, davResponse{Href: h.text(), Status: http.StatusNotFound})
				continue
			}
			addObject(o)
		}
	case root.is(nsCal, "calendar-query") || root.is(nsCard, "addressbook-query"):
		objs, err := s.listObjects(c)
		if err != nil {
			s.serverError(w, err)
			return
		}
		limit := -1
		if n, err := strconv.Atoi(root.child(nsCard, "limit").child(nsCard, "nresults").text()); err == nil {
			limit = n
		}
		for _, o := range objs {
			if c.Kind == kindCal && !calendarQueryMatch(root.child(nsCal, "filter"), o) {
				continue
			}
			if limit >= 0 && len(ms.Responses) >= limit {
				break
			}
			addObject(o)
		}
	case root.is(nsDAV, "sync-collection"):
		token := root.child(nsDAV, "sync-token").text()
		ms.SyncToken = syncTokenPrefix + strconv.FormatInt(c.SyncToken, 10)
		if token == "" {
			objs, err := s.listObjects(c)
			if err != nil {
				s.serverError(w, err)
				return
			}
			for _, o := range objs {
				addObject(o)
			}
			break
		}
		since, err := strconv.ParseInt(strings.TrimPrefix(token, syncTokenPrefix), 10, 64)
		if err != nil || since < 1 || since > c.SyncToken {
			davError(w, http.StatusForbidden, "Invalid sync token", dav("valid-sync-token"))
			return
		}
		rows, err := s.db.Query(`SELECT DISTINCT uri FROM changes WHERE collection_id=? AND synctoken>=? AND synctoken<? ORDER BY uri`,
			c.ID, since, c.SyncToken)
		if err != nil {
			s.serverError(w, err)
			return
		}
		var uris []string
		for rows.Next() {
			var uri string
			rows.Scan(&uri)
			uris = append(uris, uri)
		}
		rows.Close()
		for _, uri := range uris {
			o, err := s.getObject(c, uri)
			if err != nil {
				s.serverError(w, err)
				return
			}
			if o == nil {
				ms.Responses = append(ms.Responses, davResponse{Href: s.objectHref(u, c, uri), Status: http.StatusNotFound})
			} else {
				addObject(o)
			}
		}
	default:
		davError(w, http.StatusForbidden, fmt.Sprintf("Report {%s}%s not supported", root.Name.Space, root.Name.Local),
			dav("supported-report"))
		return
	}
	writeMultistatus(w, ms)
}

// calendarQueryMatch evaluates the component and time-range part of a
// calendar-query filter. Property filters are ignored (returning a superset
// is allowed and clients filter again).
func calendarQueryMatch(filter *xmlNode, o *pimObject) bool {
	vcal := filter.child(nsCal, "comp-filter")
	if vcal == nil {
		return true
	}
	for _, cf := range vcal.children(nsCal, "comp-filter") {
		name := strings.ToUpper(cf.attr("name"))
		present := o.CompType == name
		if cf.child(nsCal, "is-not-defined") != nil {
			if present {
				return false
			}
			continue
		}
		if !present {
			return false
		}
		if tr := cf.child(nsCal, "time-range"); tr != nil {
			start, end := minOccurrence, maxOccurrence
			if v, ok := parseUTCStamp(tr.attr("start")); ok {
				start = v
			}
			if v, ok := parseUTCStamp(tr.attr("end")); ok {
				end = v
			}
			if o.First == o.Last {
				if !(start <= o.First && o.First < end) {
					return false
				}
			} else if !(o.First < end && o.Last > start) {
				return false
			}
		}
	}
	return true
}
