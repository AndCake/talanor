package server

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

func (s *Server) handleLegacyWebDAV(w http.ResponseWriter, r *http.Request, rest string) {
	if r.Method == http.MethodOptions {
		davOptions(w)
		return
	}
	ai := s.requireAuth(w, r)
	if ai == nil {
		return
	}
	v := s.userView(ai.user)
	v.hrefBase = s.prefix + "/remote.php/webdav"
	s.handleFiles(w, r, v, rest)
}

// handleFiles serves WebDAV requests for a file tree (a user's files or a
// public link share).
func (s *Server) handleFiles(w http.ResponseWriter, r *http.Request, v *view, rest string) {
	vpath, ok := cleanRel(rest)
	if !ok {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodOptions:
		davOptions(w)
	case "PROPFIND":
		s.filesPropfind(w, r, v, vpath)
	case http.MethodGet, http.MethodHead:
		s.filesGet(w, r, v, vpath)
	case http.MethodPut:
		s.filesPut(w, r, v, vpath)
	case "MKCOL":
		s.filesMkcol(w, r, v, vpath)
	case http.MethodDelete:
		s.filesDelete(w, r, v, vpath)
	case "MOVE", "COPY":
		s.filesMoveCopy(w, r, v, vpath)
	case "PROPPATCH":
		s.filesProppatch(w, r, v, vpath)
	case "REPORT":
		s.filesReport(w, r, v, vpath)
	case "SEARCH":
		s.handleSearch(w, r, v)
	default:
		w.Header().Set("Allow", "OPTIONS, GET, HEAD, DELETE, PROPFIND, PUT, PROPPATCH, COPY, MOVE, REPORT, MKCOL, SEARCH")
		davError(w, http.StatusMethodNotAllowed, "Method not supported")
	}
}

func (v *view) href(n *node) string {
	h := v.hrefBase + "/" + encodePath(n.vpath)
	if n.fi.IsDir && n.vpath != "" {
		h += "/"
	}
	return h
}

func (s *Server) formatFileID(id int64) string {
	return fmt.Sprintf("%08d%s", id, s.instanceID)
}

func (s *Server) quotaAvailable(u *User) int64 {
	if u.Quota < 0 {
		return -3 // unlimited
	}
	free := u.Quota - s.usedBytes(u.ID)
	if free < 0 {
		free = 0
	}
	return free
}

var fileAllProps = []xml.Name{
	dav("getlastmodified"), dav("getetag"), dav("getcontenttype"), dav("resourcetype"),
	dav("getcontentlength"), dav("quota-used-bytes"), dav("quota-available-bytes"),
	oc("id"), oc("fileid"), oc("permissions"), oc("size"), oc("favorite"),
	oc("owner-id"), oc("owner-display-name"), nc("has-preview"),
}

func (s *Server) nodeProps(v *view, n *node) propGetter {
	fi := n.fi
	var size *int64
	getSize := func() int64 {
		if size == nil {
			x := fi.Size
			if fi.IsDir {
				x = s.dirSize(n.owner.ID, fi.Path)
			}
			size = &x
		}
		return *size
	}
	return func(name xml.Name) (string, bool) {
		switch name.Space {
		case nsDAV:
			switch name.Local {
			case "getlastmodified":
				return time.Unix(fi.Mtime, 0).UTC().Format(http.TimeFormat), true
			case "creationdate":
				t := fi.Ctime
				if t == 0 {
					t = fi.Mtime
				}
				return time.Unix(t, 0).UTC().Format(time.RFC3339), true
			case "getetag":
				return xmlEsc(`"` + fi.Etag + `"`), true
			case "getcontenttype":
				return xmlEsc(fi.Mime), true
			case "resourcetype":
				if fi.IsDir {
					return "<d:collection/>", true
				}
				return "", true
			case "getcontentlength":
				if fi.IsDir {
					return "", false
				}
				return strconv.FormatInt(fi.Size, 10), true
			case "displayname":
				return xmlEsc(n.name()), true
			case "quota-used-bytes":
				if !fi.IsDir {
					return "", false
				}
				return strconv.FormatInt(getSize(), 10), true
			case "quota-available-bytes":
				if !fi.IsDir {
					return "", false
				}
				return strconv.FormatInt(s.quotaAvailable(n.owner), 10), true
			case "current-user-principal":
				if v.user == nil {
					return "", false
				}
				return hrefElem(s.principalHref(v.user)), true
			}
		case nsOC:
			switch name.Local {
			case "id":
				return s.formatFileID(fi.ID), true
			case "fileid":
				return strconv.FormatInt(fi.ID, 10), true
			case "permissions":
				return v.permString(n), true
			case "size":
				return strconv.FormatInt(getSize(), 10), true
			case "favorite":
				if fi.Favorite {
					return "1", true
				}
				return "0", true
			case "owner-id":
				return xmlEsc(n.owner.Username), true
			case "owner-display-name":
				return xmlEsc(n.owner.DisplayName), true
			case "share-types":
				var b strings.Builder
				seen := map[int]bool{}
				for _, sh := range v.outgoingShares(fi.ID) {
					if !seen[sh.Type] {
						seen[sh.Type] = true
						fmt.Fprintf(&b, "<oc:share-type>%d</oc:share-type>", sh.Type)
					}
				}
				return b.String(), true
			case "checksums":
				if fi.Checksum == "" {
					return "", true
				}
				return "<oc:checksum>" + xmlEsc(fi.Checksum) + "</oc:checksum>", true
			case "comments-href", "downloadURL", "dDC", "data-fingerprint":
				return "", true
			case "comments-count", "comments-unread":
				return "0", true
			}
		case nsNC:
			switch name.Local {
			case "has-preview":
				return strconv.FormatBool(s.canPreview(fi)), true
			case "mount-type":
				if n.mount != nil {
					return "shared", true
				}
				return "", true
			case "is-mount-root":
				return strconv.FormatBool(n.mountRoot), true
			case "note":
				if n.mountRoot {
					return xmlEsc(n.mount.share.Note), true
				}
				return "", true
			case "sharees":
				var b strings.Builder
				for _, sh := range v.outgoingShares(fi.ID) {
					if sh.Type != shareTypeUser {
						continue
					}
					if ru, err := s.userByID(sh.ShareWith); err == nil {
						b.WriteString("<nc:sharee><nc:id>" + xmlEsc(ru.Username) + "</nc:id><nc:display-name>" +
							xmlEsc(ru.DisplayName) + "</nc:display-name><nc:type>0</nc:type></nc:sharee>")
					}
				}
				return b.String(), true
			case "rich-workspace", "rich-workspace-file", "system-tags":
				return "", true
			case "is-encrypted":
				return "0", true
			case "hidden":
				return "false", true
			case "creation_time":
				return strconv.FormatInt(fi.Ctime, 10), true
			case "upload_time":
				return strconv.FormatInt(fi.UploadTime, 10), true
			case "share-attributes":
				return "[]", true
			case "contained-folder-count", "contained-file-count":
				if !fi.IsDir {
					return "", false
				}
				d, f := s.childCounts(n.owner.ID, fi.Path)
				if name.Local == "contained-folder-count" {
					return strconv.FormatInt(d, 10), true
				}
				return strconv.FormatInt(f, 10), true
			}
		case nsOCS:
			if name.Local == "share-permissions" {
				return strconv.Itoa(v.sharePermissions(n)), true
			}
		}
		return "", false
	}
}

func (s *Server) filesPropfind(w http.ResponseWriter, r *http.Request, v *view, vpath string) {
	pf, err := parsePropfind(r)
	if err != nil {
		davError(w, http.StatusBadRequest, "Invalid PROPFIND body: "+err.Error())
		return
	}
	n, err := v.stat(vpath)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if n == nil {
		davError(w, http.StatusNotFound, "File not found: "+vpath)
		return
	}
	if n.perms&permRead == 0 && vpath != "" {
		davError(w, http.StatusForbidden, "Not allowed to list this folder")
		return
	}
	depth := r.Header.Get("Depth")
	var children []*node
	if n.fi.IsDir && depth != "0" && n.perms&permRead != 0 {
		if depth == "infinity" {
			if err = s.scanTree(n.owner, n.fi.Path); err == nil {
				children, err = v.walk(n)
			}
		} else {
			children, err = v.list(n)
		}
		if err != nil {
			s.serverError(w, err)
			return
		}
		// The folder's etag may have changed while syncing its children.
		if n, err = v.stat(vpath); err != nil || n == nil {
			s.serverError(w, fmt.Errorf("folder vanished: %v", err))
			return
		}
	}
	ms := &multistatus{}
	ms.Responses = append(ms.Responses, buildResponse(v.href(n), pf, s.nodeProps(v, n), fileAllProps))
	for _, c := range children {
		ms.Responses = append(ms.Responses, buildResponse(v.href(c), pf, s.nodeProps(v, c), fileAllProps))
	}
	writeMultistatus(w, ms)
}

func (s *Server) setFileHeaders(w http.ResponseWriter, fi *fileInfo) {
	w.Header().Set("ETag", `"`+fi.Etag+`"`)
	w.Header().Set("OC-ETag", `"`+fi.Etag+`"`)
	w.Header().Set("OC-FileId", s.formatFileID(fi.ID))
}

func (s *Server) filesGet(w http.ResponseWriter, r *http.Request, v *view, vpath string) {
	n, err := v.stat(vpath)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if n == nil {
		davError(w, http.StatusNotFound, "File not found")
		return
	}
	if n.fi.IsDir {
		// HEAD on a folder is used by the apps as an existence check.
		if r.Method == http.MethodHead {
			s.setFileHeaders(w, n.fi)
			w.Header().Set("Content-Type", dirMime)
			w.WriteHeader(http.StatusOK)
			return
		}
		davError(w, http.StatusMethodNotAllowed, "Cannot download a folder")
		return
	}
	if n.perms&permRead == 0 {
		davError(w, http.StatusForbidden, "Not allowed to download this file")
		return
	}
	s.serveFile(w, r, n.owner, n.fi, n.name(), true)
}

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, owner *User, fi *fileInfo, name string, attachment bool) {
	f, err := os.Open(s.absPath(owner, fi.Path))
	if err != nil {
		s.serverError(w, err)
		return
	}
	defer f.Close()
	s.setFileHeaders(w, fi)
	if fi.Checksum != "" {
		w.Header().Set("OC-Checksum", fi.Checksum)
	}
	w.Header().Set("Content-Type", fi.Mime)
	// User content must never run as a page of this site.
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'unsafe-inline'")
	disp := "inline"
	if attachment {
		disp = "attachment"
	}
	w.Header().Set("Content-Disposition", disp+"; filename*=UTF-8''"+url.PathEscape(name))
	http.ServeContent(w, r, name, time.Unix(fi.Mtime, 0), f)
}

func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		part = strings.TrimPrefix(part, "W/")
		if part == "*" || strings.Trim(part, `"`) == etag {
			return true
		}
	}
	return false
}

// timeHeader reads X-OC-Mtime / X-OC-CTime style headers (unix seconds,
// possibly with a fractional part).
func timeHeader(r *http.Request, name string) int64 {
	v := r.Header.Get(name)
	if v == "" {
		return 0
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 {
		return 0
	}
	return int64(f)
}

func mtimeHeader(r *http.Request) int64 { return timeHeader(r, "X-OC-Mtime") }

// uploadOptions collects the upload metadata headers sent by the clients.
func uploadOptions(r *http.Request, expected int64) (uploadOpts, error) {
	opts := uploadOpts{
		expected: expected,
		mtime:    mtimeHeader(r),
		ctime:    timeHeader(r, "X-OC-CTime"),
		checksum: r.Header.Get("OC-Checksum"),
	}
	if v := r.Header.Get("OC-Total-Length"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return opts, errors.New("invalid OC-Total-Length header")
		}
		if opts.expected >= 0 && opts.expected != n {
			return opts, errors.New("OC-Total-Length does not match the request size")
		}
		opts.expected = n
	}
	return opts, nil
}

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.HasPrefix(name, tmpPrefix) &&
		!strings.EqualFold(name, ".htaccess") && !strings.ContainsAny(name, "\\\x00")
}

// mkdirAll creates vpath and missing parents, honouring share permissions.
func (s *Server) mkdirAll(v *view, vpath string) (*node, error) {
	n, err := v.stat(vpath)
	if err != nil || n != nil {
		if n != nil && !n.fi.IsDir {
			return nil, errNoParent
		}
		return n, err
	}
	if vpath == "" || !validName(baseName(vpath)) {
		return nil, errNoParent
	}
	parent, err := s.mkdirAll(v, parentOf(vpath))
	if err != nil {
		return nil, err
	}
	if parent.perms&permCreate == 0 {
		return nil, errForbidden
	}
	t := v.resolve(vpath)
	if _, err := s.makeDir(t.owner, t.rel); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	return v.stat(vpath)
}

var errForbidden = errors.New("forbidden")

// prepareWrite checks that a file may be written at vpath and returns where
// it is stored. With autoMkcol, missing parent folders are created.
func (s *Server) prepareWrite(v *view, vpath string, autoMkcol bool) (target, *fileInfo, int, string) {
	t := v.resolve(vpath)
	existing, err := s.statSync(t.owner, t.rel)
	if err != nil {
		return t, nil, http.StatusInternalServerError, "Internal error"
	}
	if existing != nil {
		if existing.IsDir {
			return t, nil, http.StatusConflict, "A folder with this name exists"
		}
		if t.perms&permUpdate == 0 {
			return t, nil, http.StatusForbidden, "Not allowed to overwrite this file"
		}
		return t, existing, 0, ""
	}
	if vpath == "" || !validName(baseName(vpath)) {
		return t, nil, http.StatusForbidden, "Invalid file name"
	}
	parent, err := v.stat(parentOf(vpath))
	if err == nil && parent == nil && autoMkcol {
		parent, err = s.mkdirAll(v, parentOf(vpath))
		if errors.Is(err, errForbidden) {
			return t, nil, http.StatusForbidden, "Not allowed to create folders here"
		}
	}
	if err != nil || parent == nil || !parent.fi.IsDir {
		return t, nil, http.StatusConflict, "Parent folder does not exist"
	}
	if parent.perms&permCreate == 0 {
		return t, nil, http.StatusForbidden, "Not allowed to create files here"
	}
	return v.resolve(vpath), nil, 0, ""
}

func (s *Server) filesPut(w http.ResponseWriter, r *http.Request, v *view, vpath string) {
	t, existing, code, msg := s.prepareWrite(v, vpath, r.Header.Get("X-NC-WebDAV-Auto-Mkcol") == "1")
	if code != 0 {
		davError(w, code, msg)
		return
	}
	if h := r.Header.Get("If-Match"); h != "" && (existing == nil || !etagMatches(h, existing.Etag)) {
		davError(w, http.StatusPreconditionFailed, "Etag does not match")
		return
	}
	if h := r.Header.Get("If-None-Match"); h != "" && existing != nil && etagMatches(h, existing.Etag) {
		davError(w, http.StatusPreconditionFailed, "File already exists")
		return
	}
	opts, err := uploadOptions(r, r.ContentLength)
	if err != nil {
		davError(w, http.StatusBadRequest, err.Error())
		return
	}
	fi, created, err := s.storeFile(t.owner, t.rel, r.Body, opts)
	if !s.writeStoreError(w, err, vpath) {
		return
	}
	if opts.mtime > 0 {
		w.Header().Set("X-OC-MTime", "accepted")
	}
	s.setFileHeaders(w, fi)
	if created {
		w.WriteHeader(http.StatusCreated)
	} else {
		w.WriteHeader(http.StatusNoContent)
	}
}

// writeStoreError reports a storeFile error; it returns true when err is nil.
func (s *Server) writeStoreError(w http.ResponseWriter, err error, vpath string) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, errNoParent):
		davError(w, http.StatusConflict, "Parent folder does not exist")
	case errors.Is(err, errIsDir):
		davError(w, http.StatusConflict, "A folder with this name exists")
	case errors.Is(err, errQuota):
		davError(w, http.StatusInsufficientStorage, "Insufficient storage")
	case errors.Is(err, errChecksum):
		davError(w, http.StatusBadRequest, "The computed checksum does not match the one received from the client.")
	default:
		s.log.Printf("upload %s failed: %v", vpath, err)
		davError(w, http.StatusBadRequest, "Upload failed: "+err.Error())
	}
	return false
}

func (s *Server) filesMkcol(w http.ResponseWriter, r *http.Request, v *view, vpath string) {
	if r.ContentLength > 0 {
		davError(w, http.StatusUnsupportedMediaType, "MKCOL with body is not supported here")
		return
	}
	if vpath == "" || !validName(baseName(vpath)) {
		davError(w, http.StatusMethodNotAllowed, "Invalid folder name")
		return
	}
	if n, err := v.stat(vpath); err != nil || n != nil {
		davError(w, http.StatusMethodNotAllowed, "The resource you tried to create already exists")
		return
	}
	parent, err := v.stat(parentOf(vpath))
	if err != nil || parent == nil || !parent.fi.IsDir {
		davError(w, http.StatusConflict, "Parent folder does not exist")
		return
	}
	if parent.perms&permCreate == 0 {
		davError(w, http.StatusForbidden, "Not allowed to create folders here")
		return
	}
	t := v.resolve(vpath)
	fi, err := s.makeDir(t.owner, t.rel)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			davError(w, http.StatusMethodNotAllowed, "The resource you tried to create already exists")
			return
		}
		s.serverError(w, err)
		return
	}
	s.setFileHeaders(w, fi)
	w.WriteHeader(http.StatusCreated)
}

func (s *Server) filesDelete(w http.ResponseWriter, r *http.Request, v *view, vpath string) {
	if vpath == "" {
		davError(w, http.StatusForbidden, "Cannot delete the root folder")
		return
	}
	n, err := v.stat(vpath)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if n == nil {
		davError(w, http.StatusNotFound, "File not found")
		return
	}
	if h := r.Header.Get("If-Match"); h != "" && !etagMatches(h, n.fi.Etag) {
		davError(w, http.StatusPreconditionFailed, "Etag does not match")
		return
	}
	if n.mountRoot {
		// Deleting a received share means leaving it.
		if err := s.deleteShare(n.mount.share); err != nil {
			s.serverError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if n.perms&permDelete == 0 {
		davError(w, http.StatusForbidden, "Not allowed to delete this file")
		return
	}
	if err := s.trashPath(n.owner, n.fi.Path, v.viewerID()); err != nil {
		s.serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func parseURLPath(d string) (string, error) {
	u, err := url.Parse(d)
	if err != nil {
		return "", err
	}
	return u.Path, nil
}

func (s *Server) filesMoveCopy(w http.ResponseWriter, r *http.Request, v *view, vpath string) {
	if vpath == "" {
		davError(w, http.StatusForbidden, "Cannot move the root folder")
		return
	}
	if r.Header.Get("Destination") == "" {
		davError(w, http.StatusBadRequest, "Missing Destination header")
		return
	}
	// Copying a photo into an album only adds a reference to it.
	if r.Method == "COPY" && v.user != nil {
		if albumName, ok := s.albumFromDestination(v.user, r.Header.Get("Destination")); ok {
			s.copyToAlbum(w, r, v, vpath, albumName)
			return
		}
	}
	dst, err := v.parseDestination(r.Header.Get("Destination"))
	if err != nil || dst == "" {
		davError(w, http.StatusBadRequest, "Invalid destination")
		return
	}
	if !validName(baseName(dst)) {
		davError(w, http.StatusForbidden, "Invalid file name")
		return
	}
	res, err := s.moveCopy(v, vpath, dst, r.Method == "MOVE", r.Header.Get("Overwrite") != "F")
	if err != nil {
		s.serverError(w, err)
		return
	}
	if res.code != 0 {
		davError(w, res.code, res.msg)
		return
	}
	fi := res.fi
	if mt := mtimeHeader(r); mt > 0 && fi != nil && !fi.IsDir && !res.share {
		if f, err := s.setMtime(res.owner, res.rel, mt); err == nil {
			fi = f
			w.Header().Set("X-OC-MTime", "accepted")
		}
	}
	if fi != nil {
		s.setFileHeaders(w, fi)
	}
	if res.existed {
		w.WriteHeader(http.StatusNoContent)
	} else {
		w.WriteHeader(http.StatusCreated)
	}
}

// moveResult is the outcome of moveCopy: code/msg describe a refusal.
type moveResult struct {
	code           int
	msg            string
	fi             *fileInfo // the moved or copied file
	owner          *User
	rel            string
	existed, share bool
}

// moveCopy moves or copies vpath to dst within the view (WebDAV MOVE/COPY
// rules; also used by the web interface).
func (s *Server) moveCopy(v *view, vpath, dst string, isMove, overwrite bool) (moveResult, error) {
	refuse := func(code int, msg string) (moveResult, error) { return moveResult{code: code, msg: msg}, nil }
	if vpath == "" {
		return refuse(http.StatusForbidden, "Cannot move the root folder")
	}
	if !validName(baseName(dst)) {
		return refuse(http.StatusForbidden, "Invalid file name")
	}
	src, err := v.stat(vpath)
	if err != nil {
		return moveResult{}, err
	}
	if src == nil {
		return refuse(http.StatusNotFound, "Source not found")
	}
	if dst == vpath {
		return refuse(http.StatusForbidden, "Source and destination are the same")
	}
	if isAncestor(vpath, dst) {
		return refuse(http.StatusConflict, "Cannot move a folder into itself")
	}
	parent, err := v.stat(parentOf(dst))
	if err != nil || parent == nil || !parent.fi.IsDir {
		return refuse(http.StatusConflict, "Destination folder does not exist")
	}
	dt := v.resolve(dst)
	existing, err := s.statSync(dt.owner, dt.rel)
	if err != nil {
		return moveResult{}, err
	}
	if dt.mountRoot {
		return refuse(http.StatusForbidden, "Cannot overwrite a shared folder")
	}

	// Moving a received share only changes where it is mounted.
	if isMove && src.mountRoot {
		if dt.mount != nil || existing != nil {
			return refuse(http.StatusForbidden, "A shared item can only be moved within your own files")
		}
		sh := src.mount.share
		s.db.Exec(`UPDATE shares SET file_target=? WHERE id=?`, dst, sh.ID)
		s.bumpEtags(v.user.ID, parentOf(vpath))
		s.bumpEtags(v.user.ID, parentOf(dst))
		return moveResult{fi: src.fi, share: true}, nil
	}

	// Permission checks
	if src.perms&permRead == 0 {
		return refuse(http.StatusForbidden, "Not allowed to read the source")
	}
	if isMove {
		if parentOf(vpath) == parentOf(dst) && src.target.mount == dt.mount {
			if src.perms&permUpdate == 0 {
				return refuse(http.StatusForbidden, "Not allowed to rename this file")
			}
		} else if src.perms&permDelete == 0 {
			return refuse(http.StatusForbidden, "Not allowed to move this file")
		}
	}
	if existing != nil {
		if !overwrite {
			return refuse(http.StatusPreconditionFailed, "Destination exists")
		}
		if dt.perms&permDelete == 0 && dt.perms&permUpdate == 0 {
			return refuse(http.StatusForbidden, "Not allowed to overwrite the destination")
		}
	} else if parent.perms&permCreate == 0 {
		return refuse(http.StatusForbidden, "Not allowed to create files in the destination")
	}

	if existing != nil {
		// The overwritten file or folder can be restored from the trash.
		if err := s.trashPath(dt.owner, dt.rel, v.viewerID()); err != nil {
			return moveResult{}, err
		}
	}
	sameStorage := src.owner.ID == dt.owner.ID
	switch {
	case isMove && sameStorage:
		err = s.movePath(src.owner, src.fi.Path, dt.rel)
		if err == nil && src.mount == nil && dt.mount == nil && v.user != nil {
			s.moveMountTargets(v.user.ID, vpath, dst)
		}
	default:
		err = s.copyPath(src.owner, src.fi.Path, dt.owner, dt.rel)
		if err == nil && isMove {
			err = s.deletePath(src.owner, src.fi.Path)
		}
	}
	if err != nil {
		return moveResult{}, err
	}
	fi, _ := s.statSync(dt.owner, dt.rel)
	return moveResult{fi: fi, owner: dt.owner, rel: dt.rel, existed: existing != nil}, nil
}

func (s *Server) filesProppatch(w http.ResponseWriter, r *http.Request, v *view, vpath string) {
	n, err := v.stat(vpath)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if n == nil {
		davError(w, http.StatusNotFound, "File not found")
		return
	}
	root, err := parseXMLBody(r)
	if err != nil || !root.is(nsDAV, "propertyupdate") {
		davError(w, http.StatusBadRequest, "Invalid PROPPATCH body")
		return
	}
	var names []xml.Name
	for _, op := range root.Children {
		remove := op.is(nsDAV, "remove")
		if !remove && !op.is(nsDAV, "set") {
			continue
		}
		for _, p := range op.child(nsDAV, "prop").Children {
			names = append(names, p.Name)
			switch {
			case p.is(nsOC, "favorite"):
				if v.user != nil {
					val := p.text()
					s.setFavorite(v.user.ID, n.fi.ID, !remove && (val == "1" || val == "true"))
				}
			case p.is(nsDAV, "lastmodified") || p.is(nsDAV, "getlastmodified"):
				if remove || n.perms&permUpdate == 0 {
					continue
				}
				if t, err := http.ParseTime(p.text()); err == nil {
					s.setMtime(n.owner, n.fi.Path, t.Unix())
				} else if sec, err := strconv.ParseInt(p.text(), 10, 64); err == nil {
					s.setMtime(n.owner, n.fi.Path, sec)
				}
			}
			// Other properties are accepted and ignored.
		}
	}
	writePropPatchResult(w, v.href(n), names, http.StatusOK)
}

// filesReport implements oc:filter-files (used for the favorites list).
func (s *Server) filesReport(w http.ResponseWriter, r *http.Request, v *view, vpath string) {
	root, err := parseXMLBody(r)
	if err != nil || root == nil {
		davError(w, http.StatusBadRequest, "Invalid REPORT body")
		return
	}
	if !root.is(nsOC, "filter-files") {
		davError(w, http.StatusNotImplemented, "Report not supported")
		return
	}
	pf := &propfindRequest{props: childNames(root.child(nsDAV, "prop"))}
	if len(pf.props) == 0 {
		pf.allProp = true
	}
	rules := root.child(nsOC, "filter-rules")
	ms := &multistatus{}
	fav := rules.child(nsOC, "favorite")
	if v.user != nil && fav != nil && (fav.text() == "1" || fav.text() == "true") && rules.child(nsOC, "systemtag") == nil {
		files, err := collectFiles(s.db.Query(`SELECT `+prefixCols(fileCols, "f.")+` FROM favorites fav
			JOIN files f ON f.id = fav.file_id WHERE fav.user_id=? ORDER BY f.path`, v.user.ID))
		if err != nil {
			s.serverError(w, err)
			return
		}
		for _, fi := range files {
			vp, ok := v.vpathFor(fi.OwnerID, fi.Path)
			if !ok || !(vp == vpath || isAncestor(vpath, vp)) || vp == vpath {
				continue
			}
			n := v.nodeFor(fi, vp)
			fi.Favorite = true
			ms.Responses = append(ms.Responses, buildResponse(v.href(n), pf, s.nodeProps(v, n), fileAllProps))
		}
	}
	writeMultistatus(w, ms)
}

func prefixCols(cols, prefix string) string {
	parts := strings.Split(cols, ",")
	for i, p := range parts {
		parts[i] = prefix + strings.TrimSpace(p)
	}
	return strings.Join(parts, ", ")
}

func (s *Server) serverError(w http.ResponseWriter, err error) {
	s.log.Printf("error: %v", err)
	davError(w, http.StatusInternalServerError, "Internal server error")
}
