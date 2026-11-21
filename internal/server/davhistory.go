package server

import (
	"encoding/xml"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Nextcloud's DAV endpoints for the trash bin and versions, as used by the
// Nextcloud apps and the desktop client:
//
//	/remote.php/dav/trashbin/<user>/trash/<name>.d<id>[/sub/path]
//	   PROPFIND, GET, DELETE (purge), MOVE to …/trashbin/<user>/restore/<x>
//	/remote.php/dav/trashbin/<user>/trash          DELETE empties the trash
//	/remote.php/dav/versions/<user>/versions/<file id>/<mtime>
//	   PROPFIND, GET, DELETE, MOVE to …/versions/<user>/restore/target

var trashAllProps = []xml.Name{
	dav("resourcetype"), dav("getcontentlength"), dav("getcontenttype"), dav("getlastmodified"), dav("getetag"),
	oc("id"), oc("fileid"), oc("size"), oc("permissions"), nc("has-preview"),
	nc("trashbin-filename"), nc("trashbin-original-location"), nc("trashbin-deletion-time"),
	nc("trashbin-deleted-by-id"), nc("trashbin-deleted-by-display-name"),
}

// trashItemName is the name of a deleted item in the DAV collection.
func trashItemName(t *trashItem) string { return t.Name + ".d" + strconv.FormatInt(t.ID, 10) }

func parseTrashItemName(name string) (int64, bool) {
	i := strings.LastIndex(name, ".d")
	if i < 0 {
		return 0, false
	}
	id, err := strconv.ParseInt(name[i+2:], 10, 64)
	return id, err == nil && id > 0
}

func (s *Server) trashbinHref(u *User, sub string) string {
	return s.davRoot() + "/trashbin/" + encodePath(u.Username) + "/" + sub
}

func (s *Server) handleTrashbinDAV(w http.ResponseWriter, r *http.Request, u *User, rest string) {
	segs := strings.Split(strings.Trim(rest, "/"), "/")
	switch {
	case rest == "" || rest == "/":
		s.davCollectionPropfind(w, r, u, s.trashbinHref(u, ""), []string{s.trashbinHref(u, "trash/"), s.trashbinHref(u, "restore/")})
		return
	case segs[0] == "restore" && len(segs) == 1:
		s.davCollectionPropfind(w, r, u, s.trashbinHref(u, "restore/"), nil)
		return
	case segs[0] != "trash":
		davError(w, http.StatusNotFound, "Not found")
		return
	}
	if len(segs) == 1 {
		switch r.Method {
		case "PROPFIND":
			s.trashPropfindRoot(w, r, u)
		case http.MethodDelete:
			if err := s.emptyTrash(u); err != nil {
				s.serverError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case http.MethodHead:
			w.WriteHeader(http.StatusOK)
		default:
			davError(w, http.StatusMethodNotAllowed, "Not allowed")
		}
		return
	}
	id, ok := parseTrashItemName(segs[1])
	item, err := s.trashGet(u, id)
	if !ok || err != nil {
		davError(w, http.StatusNotFound, "Not in the trash")
		return
	}
	sub := strings.Join(segs[2:], "/")
	switch r.Method {
	case "PROPFIND":
		s.trashPropfindItem(w, r, u, item, sub)
	case http.MethodGet, http.MethodHead:
		p, st, err := s.trashChild(u, item, sub)
		if err != nil {
			davError(w, http.StatusNotFound, "Not in the trash")
			return
		}
		if st.IsDir() {
			davError(w, http.StatusMethodNotAllowed, "Cannot download a folder")
			return
		}
		s.serveTrashFile(w, r, p, st)
	case http.MethodDelete:
		if sub != "" {
			davError(w, http.StatusForbidden, "Only whole items can be deleted from the trash")
			return
		}
		if err := s.purgeTrash(u, item.ID); err != nil {
			s.serverError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "MOVE":
		dst, _ := parseURLPath(r.Header.Get("Destination"))
		prefix := s.davRoot() + "/trashbin/"
		d := strings.TrimPrefix(dst, prefix)
		parts := strings.SplitN(d, "/", 3)
		if sub != "" || !strings.HasPrefix(dst, prefix) || len(parts) < 2 || parts[1] != "restore" {
			davError(w, http.StatusForbidden, "Items can only be restored (MOVE to …/trashbin/<user>/restore/…)")
			return
		}
		if name, _ := url.PathUnescape(parts[0]); !strings.EqualFold(name, u.Username) {
			davError(w, http.StatusForbidden, "Access to another user's data is not allowed")
			return
		}
		if _, err := s.restoreTrash(u, item.ID); err != nil {
			if errors.Is(err, errTrashNotFound) {
				davError(w, http.StatusNotFound, "Not in the trash")
				return
			}
			s.serverError(w, err)
			return
		}
		w.WriteHeader(http.StatusCreated)
	default:
		davError(w, http.StatusMethodNotAllowed, "Not allowed")
	}
}

func (s *Server) serveTrashFile(w http.ResponseWriter, r *http.Request, p string, st os.FileInfo) {
	f, err := os.Open(p)
	if err != nil {
		s.serverError(w, err)
		return
	}
	defer f.Close()
	name := filepath.Base(p)
	w.Header().Set("Content-Type", mimeFor(name, false))
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("Content-Disposition", "attachment")
	http.ServeContent(w, r, "", st.ModTime(), f)
}

func (s *Server) trashPropfindRoot(w http.ResponseWriter, r *http.Request, u *User) {
	pf, err := parsePropfind(r)
	if err != nil {
		davError(w, http.StatusBadRequest, "Invalid PROPFIND body")
		return
	}
	ms := &multistatus{Responses: []davResponse{buildResponse(s.trashbinHref(u, "trash/"), pf, s.plainCollectionProps(u), []xml.Name{dav("resourcetype")})}}
	if r.Header.Get("Depth") != "0" {
		items, err := s.trashList(u)
		if err != nil {
			s.serverError(w, err)
			return
		}
		for _, t := range items {
			ms.Responses = append(ms.Responses, s.trashEntryResponse(u, t, "", pf))
		}
	}
	writeMultistatus(w, ms)
}

func (s *Server) trashPropfindItem(w http.ResponseWriter, r *http.Request, u *User, item *trashItem, sub string) {
	pf, err := parsePropfind(r)
	if err != nil {
		davError(w, http.StatusBadRequest, "Invalid PROPFIND body")
		return
	}
	p, st, err := s.trashChild(u, item, sub)
	if err != nil {
		davError(w, http.StatusNotFound, "Not in the trash")
		return
	}
	sub, _ = cleanRel(sub)
	ms := &multistatus{Responses: []davResponse{s.trashEntryResponse(u, item, sub, pf)}}
	if st.IsDir() && r.Header.Get("Depth") != "0" {
		entries, _ := os.ReadDir(p)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), tmpPrefix) {
				continue
			}
			ms.Responses = append(ms.Responses, s.trashEntryResponse(u, item, joinRel(sub, e.Name()), pf))
		}
	}
	writeMultistatus(w, ms)
}

// trashEntryResponse describes a deleted item (sub "") or something inside
// a deleted folder.
func (s *Server) trashEntryResponse(u *User, item *trashItem, sub string, pf *propfindRequest) davResponse {
	href := s.trashbinHref(u, "trash/"+encodePath(trashItemName(item)))
	name, isDir, size, mtime, mime, fileID := item.Name, item.IsDir, item.Size, item.Mtime, item.Mime, item.FileID
	if sub != "" {
		href += "/" + encodePath(sub)
		name = baseName(sub)
		_, st, err := s.trashChild(u, item, sub)
		if err != nil {
			return davResponse{Href: href, Status: http.StatusNotFound}
		}
		isDir, size, mtime, mime = st.IsDir(), st.Size(), st.ModTime().Unix(), mimeFor(name, st.IsDir())
		fileID = 0
		s.db.QueryRow(`SELECT file_id FROM trash_files WHERE trash_id=? AND rel=?`, item.ID, sub).Scan(&fileID)
		if isDir {
			size = 0
		}
	}
	if isDir {
		href += "/"
	}
	by := ""
	if item.DeletedBy > 0 {
		if du, err := s.userByID(item.DeletedBy); err == nil && du != nil {
			by = du.DisplayName
		}
	}
	get := func(n xml.Name) (string, bool) {
		switch n.Space {
		case nsDAV:
			switch n.Local {
			case "resourcetype":
				if isDir {
					return "<d:collection/>", true
				}
				return "", true
			case "getcontentlength":
				if isDir {
					return "", false
				}
				return strconv.FormatInt(size, 10), true
			case "getcontenttype":
				return xmlEsc(mime), true
			case "getlastmodified":
				return time.Unix(mtime, 0).UTC().Format(http.TimeFormat), true
			case "getetag":
				return xmlEsc(`"trash-` + strconv.FormatInt(item.ID, 10) + "-" + strconv.FormatInt(mtime, 10) + `"`), true
			}
		case nsOC:
			switch n.Local {
			case "id":
				if fileID == 0 {
					return "", false
				}
				return s.formatFileID(fileID), true
			case "fileid":
				if fileID == 0 {
					return "", false
				}
				return strconv.FormatInt(fileID, 10), true
			case "size":
				return strconv.FormatInt(size, 10), true
			case "permissions":
				return "GD", true
			}
		case nsNC:
			switch n.Local {
			case "has-preview":
				return "false", true
			case "trashbin-filename":
				return xmlEsc(name), true
			case "trashbin-original-location":
				return xmlEsc(joinRel(item.OriginalPath(), sub)), true
			case "trashbin-deletion-time":
				return strconv.FormatInt(item.Deleted, 10), true
			case "trashbin-deleted-by-id":
				if by == "" {
					return "", false
				}
				du, _ := s.userByID(item.DeletedBy)
				return xmlEsc(du.Username), true
			case "trashbin-deleted-by-display-name":
				if by == "" {
					return "", false
				}
				return xmlEsc(by), true
			}
		}
		return "", false
	}
	return buildResponse(href, pf, get, trashAllProps)
}

// --- versions ---

var versionAllProps = []xml.Name{
	dav("resourcetype"), dav("getcontentlength"), dav("getcontenttype"), dav("getlastmodified"), dav("getetag"),
	oc("size"), nc("has-preview"), nc("version-label"),
}

func (s *Server) versionsHref(u *User, sub string) string {
	return s.davRoot() + "/versions/" + encodePath(u.Username) + "/" + sub
}

func (s *Server) handleVersionsDAV(w http.ResponseWriter, r *http.Request, u *User, rest string) {
	segs := strings.Split(strings.Trim(rest, "/"), "/")
	switch {
	case rest == "" || rest == "/":
		s.davCollectionPropfind(w, r, u, s.versionsHref(u, ""), []string{s.versionsHref(u, "versions/"), s.versionsHref(u, "restore/")})
		return
	case segs[0] == "restore":
		s.davCollectionPropfind(w, r, u, s.versionsHref(u, rest), nil)
		return
	case segs[0] != "versions":
		davError(w, http.StatusNotFound, "Not found")
		return
	case len(segs) == 1:
		s.davCollectionPropfind(w, r, u, s.versionsHref(u, "versions/"), nil)
		return
	}
	fileID, err := strconv.ParseInt(segs[1], 10, 64)
	if err != nil {
		davError(w, http.StatusNotFound, "File not found")
		return
	}
	v := s.userView(u)
	n, err := v.nodeByID(fileID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if n == nil || n.fi.IsDir || n.perms&permRead == 0 {
		davError(w, http.StatusNotFound, "File not found")
		return
	}
	if len(segs) == 2 {
		if r.Method != "PROPFIND" {
			davError(w, http.StatusMethodNotAllowed, "Not allowed")
			return
		}
		pf, err := parsePropfind(r)
		if err != nil {
			davError(w, http.StatusBadRequest, "Invalid PROPFIND body")
			return
		}
		base := s.versionsHref(u, "versions/"+strconv.FormatInt(fileID, 10)+"/")
		ms := &multistatus{Responses: []davResponse{buildResponse(base, pf, s.plainCollectionProps(u), []xml.Name{dav("resourcetype")})}}
		if r.Header.Get("Depth") != "0" {
			vs, err := s.listVersions(fileID)
			if err != nil {
				s.serverError(w, err)
				return
			}
			for _, ver := range vs {
				ms.Responses = append(ms.Responses, buildResponse(base+strconv.FormatInt(ver.Mtime, 10), pf, versionProps(n.fi, ver), versionAllProps))
			}
		}
		writeMultistatus(w, ms)
		return
	}
	mtime, err := strconv.ParseInt(segs[2], 10, 64)
	var ver *fileVersion
	if err == nil && len(segs) == 3 {
		ver, err = s.versionByMtime(fileID, mtime)
	}
	if err != nil || ver == nil {
		davError(w, http.StatusNotFound, "Version not found")
		return
	}
	switch r.Method {
	case "PROPFIND":
		pf, err := parsePropfind(r)
		if err != nil {
			davError(w, http.StatusBadRequest, "Invalid PROPFIND body")
			return
		}
		href := s.versionsHref(u, "versions/"+strconv.FormatInt(fileID, 10)+"/"+strconv.FormatInt(ver.Mtime, 10))
		writeMultistatus(w, &multistatus{Responses: []davResponse{buildResponse(href, pf, versionProps(n.fi, ver), versionAllProps)}})
	case http.MethodGet, http.MethodHead:
		p := s.versionPath(n.owner, fileID, ver.ID)
		st, err := os.Stat(p)
		if err != nil {
			davError(w, http.StatusNotFound, "Version not found")
			return
		}
		s.serveTrashFile(w, r, p, st)
	case http.MethodDelete:
		if n.perms&permUpdate == 0 {
			davError(w, http.StatusForbidden, "Not allowed to change this file")
			return
		}
		s.dropVersion(n.owner, fileID, ver.ID)
		w.WriteHeader(http.StatusNoContent)
	case "MOVE":
		dst, _ := parseURLPath(r.Header.Get("Destination"))
		prefix := s.davRoot() + "/versions/"
		parts := strings.SplitN(strings.TrimPrefix(dst, prefix), "/", 3)
		if !strings.HasPrefix(dst, prefix) || len(parts) < 2 || parts[1] != "restore" {
			davError(w, http.StatusForbidden, "Versions can only be restored (MOVE to …/versions/<user>/restore/target)")
			return
		}
		if name, _ := url.PathUnescape(parts[0]); !strings.EqualFold(name, u.Username) {
			davError(w, http.StatusForbidden, "Access to another user's data is not allowed")
			return
		}
		if n.perms&permUpdate == 0 {
			davError(w, http.StatusForbidden, "Not allowed to change this file")
			return
		}
		fi, err := s.restoreVersion(n.owner, n.fi, ver)
		if !s.writeStoreError(w, err, n.vpath) {
			return
		}
		s.setFileHeaders(w, fi)
		w.WriteHeader(http.StatusCreated)
	default:
		davError(w, http.StatusMethodNotAllowed, "Not allowed")
	}
}

func versionProps(fi *fileInfo, ver *fileVersion) propGetter {
	return func(n xml.Name) (string, bool) {
		switch n.Space {
		case nsDAV:
			switch n.Local {
			case "resourcetype":
				return "", true
			case "getcontentlength":
				return strconv.FormatInt(ver.Size, 10), true
			case "getcontenttype":
				return xmlEsc(fi.Mime), true
			case "getlastmodified":
				return time.Unix(ver.Mtime, 0).UTC().Format(http.TimeFormat), true
			case "getetag":
				return xmlEsc(`"v` + strconv.FormatInt(ver.ID, 10) + `"`), true
			}
		case nsOC:
			if n.Local == "size" {
				return strconv.FormatInt(ver.Size, 10), true
			}
		case nsNC:
			switch n.Local {
			case "has-preview":
				return "false", true
			case "version-label":
				return "", true
			}
		}
		return "", false
	}
}
