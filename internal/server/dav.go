package server

import (
	"encoding/xml"
	"net/http"
	"strings"
)

// handleDAV routes requests below /remote.php/dav.
func (s *Server) handleDAV(w http.ResponseWriter, r *http.Request, p string) {
	if r.Method == http.MethodOptions {
		davOptions(w)
		return
	}
	ai := s.requireAuth(w, r)
	if ai == nil {
		return
	}
	u := ai.user
	trimmed := strings.Trim(p, "/")
	var segs []string
	if trimmed != "" {
		segs = strings.Split(trimmed, "/")
	}
	if len(segs) == 0 {
		switch r.Method {
		case http.MethodHead:
			w.WriteHeader(http.StatusOK)
		case "PROPFIND":
			s.davRootPropfind(w, r, u)
		case "SEARCH":
			s.handleSearch(w, r, s.userView(u))
		default:
			davError(w, http.StatusMethodNotAllowed, "Not allowed")
		}
		return
	}

	// userPart checks that the path addresses the authenticated user and
	// returns everything after the user name.
	userPart := func(idx int) (string, bool) {
		if len(segs) <= idx {
			return "", false
		}
		if !strings.EqualFold(segs[idx], u.Username) {
			davError(w, http.StatusForbidden, "Access to another user's data is not allowed")
			return "", false
		}
		return strings.Join(segs[idx+1:], "/"), true
	}

	switch segs[0] {
	case "files":
		if len(segs) == 1 {
			s.davCollectionPropfind(w, r, u, s.davRoot()+"/files/", []string{s.davRoot() + "/files/" + u.Username + "/"})
			return
		}
		if rest, ok := userPart(1); ok {
			s.handleFiles(w, r, s.userView(u), rest)
		}
	case "trashbin":
		if len(segs) == 1 {
			s.davCollectionPropfind(w, r, u, s.davRoot()+"/trashbin/", []string{s.trashbinHref(u, "")})
			return
		}
		if rest, ok := userPart(1); ok {
			s.handleTrashbinDAV(w, r, u, rest)
		}
	case "versions":
		if len(segs) == 1 {
			s.davCollectionPropfind(w, r, u, s.davRoot()+"/versions/", []string{s.versionsHref(u, "")})
			return
		}
		if rest, ok := userPart(1); ok {
			s.handleVersionsDAV(w, r, u, rest)
		}
	case "photos":
		if rest, ok := userPart(1); ok {
			s.handlePhotos(w, r, u, rest)
		}
	case "uploads":
		if rest, ok := userPart(1); ok {
			s.handleUploads(w, r, u, rest)
		}
	case "principals":
		s.handlePrincipals(w, r, u, segs[1:])
	case "calendars":
		if len(segs) == 1 {
			s.davCollectionPropfind(w, r, u, s.davRoot()+"/calendars/", []string{s.homeHref(u, kindCal)})
			return
		}
		if rest, ok := userPart(1); ok {
			s.handlePIM(w, r, u, kindCal, rest)
		}
	case "addressbooks":
		if len(segs) < 3 || segs[1] != "users" {
			s.davCollectionPropfind(w, r, u, s.davRoot()+"/addressbooks/", []string{s.davRoot() + "/addressbooks/users/"})
			return
		}
		if rest, ok := userPart(2); ok {
			s.handlePIM(w, r, u, kindCard, rest)
		}
	default:
		davError(w, http.StatusNotFound, "Not found")
	}
}

func (s *Server) principalHref(u *User) string {
	return s.davRoot() + "/principals/users/" + encodePath(u.Username) + "/"
}

// plainCollectionProps are used for the various intermediate collections.
func (s *Server) plainCollectionProps(u *User) propGetter {
	return func(n xml.Name) (string, bool) {
		if n.Space != nsDAV {
			return "", false
		}
		switch n.Local {
		case "resourcetype":
			return "<d:collection/>", true
		case "current-user-principal":
			return hrefElem(s.principalHref(u)), true
		case "principal-collection-set":
			return hrefElem(s.davRoot() + "/principals/"), true
		}
		return "", false
	}
}

func (s *Server) davRootPropfind(w http.ResponseWriter, r *http.Request, u *User) {
	children := []string{
		s.davRoot() + "/files/", s.davRoot() + "/principals/",
		s.davRoot() + "/calendars/", s.davRoot() + "/addressbooks/",
	}
	s.davPlainPropfind(w, r, u, s.davRoot()+"/", children)
}

func (s *Server) davCollectionPropfind(w http.ResponseWriter, r *http.Request, u *User, href string, children []string) {
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != "PROPFIND" {
		davError(w, http.StatusMethodNotAllowed, "Not allowed")
		return
	}
	s.davPlainPropfind(w, r, u, href, children)
}

func (s *Server) davPlainPropfind(w http.ResponseWriter, r *http.Request, u *User, href string, children []string) {
	pf, err := parsePropfind(r)
	if err != nil {
		davError(w, http.StatusBadRequest, "Invalid PROPFIND body")
		return
	}
	all := []xml.Name{dav("resourcetype")}
	ms := &multistatus{Responses: []davResponse{buildResponse(href, pf, s.plainCollectionProps(u), all)}}
	if r.Header.Get("Depth") == "1" {
		for _, c := range children {
			ms.Responses = append(ms.Responses, buildResponse(c, pf, s.plainCollectionProps(u), all))
		}
	}
	writeMultistatus(w, ms)
}

// --- principals ---

func (s *Server) principalProps(u *User) propGetter {
	return func(n xml.Name) (string, bool) {
		switch n.Space {
		case nsDAV:
			switch n.Local {
			case "resourcetype":
				return "<d:principal/>", true
			case "displayname":
				return xmlEsc(u.DisplayName), true
			case "current-user-principal", "principal-URL", "owner":
				return hrefElem(s.principalHref(u)), true
			case "principal-collection-set":
				return hrefElem(s.davRoot() + "/principals/"), true
			case "group-membership", "group-member-set", "alternate-URI-set":
				return "", true
			case "current-user-privilege-set":
				return privilegeSet, true
			case "supported-report-set":
				return `<d:supported-report><d:report><d:expand-property/></d:report></d:supported-report>` +
					`<d:supported-report><d:report><d:principal-property-search/></d:report></d:supported-report>`, true
			}
		case nsCal:
			switch n.Local {
			case "calendar-home-set":
				return hrefElem(s.homeHref(u, kindCal)), true
			case "calendar-user-address-set":
				v := ""
				if u.Email != "" {
					v += hrefElem("mailto:" + u.Email)
				}
				return v + hrefElem(s.principalHref(u)), true
			case "calendar-user-type":
				return "INDIVIDUAL", true
			}
		case nsCard:
			if n.Local == "addressbook-home-set" {
				return hrefElem(s.homeHref(u, kindCard)), true
			}
		case nsCS:
			if n.Local == "email-address-set" && u.Email != "" {
				return "<cs:email-address>" + xmlEsc(u.Email) + "</cs:email-address>", true
			}
		case nsSabre:
			if n.Local == "email-address" && u.Email != "" {
				return xmlEsc(u.Email), true
			}
		}
		return "", false
	}
}

var principalAllProps = []xml.Name{
	dav("resourcetype"), dav("displayname"), dav("principal-URL"),
	{Space: nsCal, Local: "calendar-home-set"}, {Space: nsCard, Local: "addressbook-home-set"},
}

func (s *Server) handlePrincipals(w http.ResponseWriter, r *http.Request, u *User, segs []string) {
	switch r.Method {
	case http.MethodHead:
		w.WriteHeader(http.StatusOK)
		return
	case "PROPFIND":
	case "REPORT":
		// principal-property-search / expand-property: answer with an empty result.
		writeMultistatus(w, &multistatus{})
		return
	default:
		davError(w, http.StatusMethodNotAllowed, "Not allowed")
		return
	}
	switch {
	case len(segs) == 0:
		s.davPlainPropfind(w, r, u, s.davRoot()+"/principals/", []string{s.davRoot() + "/principals/users/"})
	case len(segs) == 1 && segs[0] == "users":
		s.davPlainPropfind(w, r, u, s.davRoot()+"/principals/users/", []string{s.principalHref(u)})
	case len(segs) == 2 && segs[0] == "users" && strings.EqualFold(segs[1], u.Username):
		pf, err := parsePropfind(r)
		if err != nil {
			davError(w, http.StatusBadRequest, "Invalid PROPFIND body")
			return
		}
		ms := &multistatus{Responses: []davResponse{buildResponse(s.principalHref(u), pf, s.principalProps(u), principalAllProps)}}
		writeMultistatus(w, ms)
	default:
		davError(w, http.StatusNotFound, "Principal not found")
	}
}
