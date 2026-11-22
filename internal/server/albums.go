package server

import (
	"archive/zip"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Photo albums, compatible with the Nextcloud Photos DAV API used by the
// Android app:
//
//	/remote.php/dav/photos/<user>/albums/                 albums (PROPFIND)
//	/remote.php/dav/photos/<user>/albums/<name>/          MKCOL, PROPFIND, PROPPATCH, MOVE, DELETE
//	/remote.php/dav/photos/<user>/albums/<name>/<id>-<f>  GET, PROPFIND, PROPPATCH (favorite), DELETE
//	COPY /remote.php/dav/files/<user>/<path>  →  Destination: …/albums/<name>/<file>   adds a photo
//
// Albums reference files; they never contain copies.

type album struct {
	ID       int64
	UserID   int64
	Name     string
	Location string
	Created  int64
}

type albumCollaborator struct {
	Type   int
	UserID int64
	Token  string
	Label  string
}

type albumItem struct {
	n     *node
	added int64
}

func (s *Server) photosHref(u *User) string {
	return s.davRoot() + "/photos/" + encodePath(u.Username)
}

func (s *Server) albumHref(u *User, a *album) string {
	return s.photosHref(u) + "/albums/" + encodePath(a.Name) + "/"
}

func (s *Server) getAlbum(uid int64, name string) (*album, error) {
	a := &album{}
	err := s.db.QueryRow(`SELECT id, user_id, name, location, created FROM albums WHERE user_id=? AND name=?`, uid, name).
		Scan(&a.ID, &a.UserID, &a.Name, &a.Location, &a.Created)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return a, err
}

func (s *Server) listAlbums(uid int64) ([]*album, error) {
	rows, err := s.db.Query(`SELECT id, user_id, name, location, created FROM albums WHERE user_id=? ORDER BY name`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*album
	for rows.Next() {
		a := &album{}
		if err := rows.Scan(&a.ID, &a.UserID, &a.Name, &a.Location, &a.Created); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// albumItems returns the album's files, most recently added first. Each
// file is looked up as seen by the member who added it (v is the owner's
// view); files added by people the album is no longer shared with, or that
// they can no longer see, are left out.
func (s *Server) albumItems(v *view, a *album) []albumItem {
	rows, err := s.db.Query(`SELECT file_id, added, added_by FROM album_files WHERE album_id=? ORDER BY added DESC, file_id DESC`, a.ID)
	if err != nil {
		return nil
	}
	type ref struct{ id, added, by int64 }
	var refs []ref
	for rows.Next() {
		var r ref
		rows.Scan(&r.id, &r.added, &r.by)
		refs = append(refs, r)
	}
	rows.Close()
	var members map[int64]bool
	views := map[int64]*view{}
	var out []albumItem
	for _, r := range refs {
		rv := v
		if r.by != 0 && r.by != a.UserID {
			if members == nil {
				members = s.albumMembers(a)
			}
			if !members[r.by] {
				continue
			}
			if rv = views[r.by]; rv == nil {
				bu, err := s.userByID(r.by)
				if err != nil {
					continue
				}
				rv = s.userView(bu)
				views[r.by] = rv
			}
		}
		if n, err := rv.nodeByID(r.id); err == nil && n != nil && !n.fi.IsDir {
			out = append(out, albumItem{n: n, added: r.added})
		}
	}
	return out
}

func (s *Server) albumCollaborators(albumID int64) []albumCollaborator {
	rows, err := s.db.Query(`SELECT type, COALESCE(user_id,0), COALESCE(token,''), label FROM album_collaborators WHERE album_id=? ORDER BY id`, albumID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []albumCollaborator
	for rows.Next() {
		var c albumCollaborator
		rows.Scan(&c.Type, &c.UserID, &c.Token, &c.Label)
		out = append(out, c)
	}
	return out
}

func albumItemName(n *node) string { return fmt.Sprintf("%d-%s", n.fi.ID, n.name()) }

func isMedia(fi *fileInfo) bool {
	return strings.HasPrefix(fi.Mime, "image/") || strings.HasPrefix(fi.Mime, "video/")
}

func (s *Server) albumProps(u *User, a *album, items []albumItem) propGetter {
	return func(n xml.Name) (string, bool) {
		switch n.Space {
		case nsDAV:
			switch n.Local {
			case "resourcetype":
				return "<d:collection/>", true
			case "displayname":
				return xmlEsc(a.Name), true
			case "getlastmodified":
				t := a.Created
				if len(items) > 0 && items[0].added > t {
					t = items[0].added
				}
				return time.Unix(t, 0).UTC().Format(http.TimeFormat), true
			case "getetag":
				h := fmt.Sprintf("%d|%s|%s", a.ID, a.Name, a.Location)
				for _, it := range items {
					h += fmt.Sprintf("|%d:%s", it.n.fi.ID, it.n.fi.Etag)
				}
				for _, c := range s.albumCollaborators(a.ID) {
					h += fmt.Sprintf("|c%d:%d:%s", c.Type, c.UserID, c.Token)
				}
				return xmlEsc(`"` + md5Hex([]byte(h)) + `"`), true
			}
		case nsNC:
			switch n.Local {
			case "last-photo":
				if len(items) == 0 {
					return "-1", true
				}
				return strconv.FormatInt(items[0].n.fi.ID, 10), true
			case "nbItems":
				return strconv.Itoa(len(items)), true
			case "location":
				return xmlEsc(a.Location), true
			case "dateRange":
				if len(items) == 0 {
					return xmlEsc(`{"start":null,"end":null}`), true
				}
				start, end := items[0].n.fi.Mtime, items[0].n.fi.Mtime
				for _, it := range items {
					start, end = min(start, it.n.fi.Mtime), max(end, it.n.fi.Mtime)
				}
				return xmlEsc(fmt.Sprintf(`{"start":%d,"end":%d}`, start, end)), true
			case "collaborators":
				var b strings.Builder
				for _, c := range s.albumCollaborators(a.ID) {
					id := c.Token
					if c.Type == shareTypeUser {
						if cu, err := s.userByID(c.UserID); err == nil {
							id = cu.Username
						}
					}
					// The Android app reads the child elements by their plain tag name.
					fmt.Fprintf(&b, "<nc:collaborator><id>%s</id><label>%s</label><type>%d</type></nc:collaborator>",
						xmlEsc(id), xmlEsc(c.Label), c.Type)
				}
				return b.String(), true
			}
		}
		return "", false
	}
}

var albumAllProps = []xml.Name{
	dav("resourcetype"), dav("displayname"), dav("getetag"), dav("getlastmodified"),
	nc("last-photo"), nc("nbItems"), nc("location"), nc("dateRange"), nc("collaborators"),
}

// handlePhotos serves /remote.php/dav/photos/<user>/...
func (s *Server) handlePhotos(w http.ResponseWriter, r *http.Request, u *User, rest string) {
	rel, ok := cleanRel(rest)
	if !ok {
		davError(w, http.StatusBadRequest, "Invalid path")
		return
	}
	var segs []string
	if rel != "" {
		segs = strings.Split(rel, "/")
	}
	if r.Method == http.MethodHead && len(segs) < 3 {
		w.WriteHeader(http.StatusOK)
		return
	}
	base := s.photosHref(u)
	switch {
	case len(segs) == 0:
		s.photosCollection(w, r, u, base+"/", []string{base + "/albums/", base + "/sharedalbums/"})
	case segs[0] == "sharedalbums" && len(segs) == 1:
		s.photosCollection(w, r, u, base+"/sharedalbums/", nil)
	case segs[0] != "albums":
		davError(w, http.StatusNotFound, "Not found")
	case len(segs) == 1:
		s.albumsPropfind(w, r, u)
	case len(segs) == 2:
		s.albumRequest(w, r, u, segs[1])
	case len(segs) == 3:
		s.albumItemRequest(w, r, u, segs[1], segs[2])
	default:
		davError(w, http.StatusNotFound, "Not found")
	}
}

func (s *Server) photosCollection(w http.ResponseWriter, r *http.Request, u *User, href string, children []string) {
	if r.Method != "PROPFIND" {
		davError(w, http.StatusMethodNotAllowed, "Not allowed")
		return
	}
	s.davPlainPropfind(w, r, u, href, children)
}

func (s *Server) albumsPropfind(w http.ResponseWriter, r *http.Request, u *User) {
	if r.Method != "PROPFIND" {
		davError(w, http.StatusMethodNotAllowed, "Not allowed")
		return
	}
	pf, err := parsePropfind(r)
	if err != nil {
		davError(w, http.StatusBadRequest, "Invalid PROPFIND body")
		return
	}
	ms := &multistatus{Responses: []davResponse{buildResponse(s.photosHref(u)+"/albums/", pf, s.plainCollectionProps(u), []xml.Name{dav("resourcetype")})}}
	if r.Header.Get("Depth") != "0" {
		albums, err := s.listAlbums(u.ID)
		if err != nil {
			s.serverError(w, err)
			return
		}
		v := s.userView(u)
		for _, a := range albums {
			ms.Responses = append(ms.Responses, buildResponse(s.albumHref(u, a), pf, s.albumProps(u, a, s.albumItems(v, a)), albumAllProps))
		}
	}
	writeMultistatus(w, ms)
}

func (s *Server) albumRequest(w http.ResponseWriter, r *http.Request, u *User, name string) {
	a, err := s.getAlbum(u.ID, name)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if r.Method == "MKCOL" {
		if a != nil {
			davError(w, http.StatusMethodNotAllowed, "The album already exists")
			return
		}
		if !validName(name) {
			davError(w, http.StatusForbidden, "Invalid album name")
			return
		}
		if _, err := s.db.Exec(`INSERT INTO albums(user_id, name, created) VALUES(?,?,?)`, u.ID, name, time.Now().Unix()); err != nil {
			s.serverError(w, err)
			return
		}
		w.WriteHeader(http.StatusCreated)
		return
	}
	if a == nil {
		davError(w, http.StatusNotFound, "Album not found")
		return
	}
	v := s.userView(u)
	switch r.Method {
	case "PROPFIND":
		pf, err := parsePropfind(r)
		if err != nil {
			davError(w, http.StatusBadRequest, "Invalid PROPFIND body")
			return
		}
		items := s.albumItems(v, a)
		ms := &multistatus{Responses: []davResponse{buildResponse(s.albumHref(u, a), pf, s.albumProps(u, a, items), albumAllProps)}}
		if r.Header.Get("Depth") != "0" {
			for _, it := range items {
				ms.Responses = append(ms.Responses, buildResponse(s.albumHref(u, a)+encodePath(albumItemName(it.n)), pf,
					s.nodeProps(v, it.n), fileAllProps))
			}
		}
		writeMultistatus(w, ms)
	case http.MethodDelete:
		if _, err := s.db.Exec(`DELETE FROM albums WHERE id=?`, a.ID); err != nil {
			s.serverError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "MOVE":
		p, err := parseURLPath(r.Header.Get("Destination"))
		prefix := s.photosHref(u) + "/albums/"
		if err != nil || !strings.HasPrefix(p, prefix) {
			davError(w, http.StatusBadRequest, "Invalid destination")
			return
		}
		newName := strings.Trim(strings.TrimPrefix(p, prefix), "/")
		if !validName(newName) || strings.Contains(newName, "/") {
			davError(w, http.StatusBadRequest, "Invalid album name")
			return
		}
		if newName == a.Name {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if other, _ := s.getAlbum(u.ID, newName); other != nil {
			davError(w, http.StatusPreconditionFailed, "An album with this name exists")
			return
		}
		if _, err := s.db.Exec(`UPDATE albums SET name=? WHERE id=?`, newName, a.ID); err != nil {
			s.serverError(w, err)
			return
		}
		w.WriteHeader(http.StatusCreated)
	case "PROPPATCH":
		root, err := parseXMLBody(r)
		if err != nil || !root.is(nsDAV, "propertyupdate") {
			davError(w, http.StatusBadRequest, "Invalid PROPPATCH body")
			return
		}
		for _, op := range root.Children {
			remove := op.is(nsDAV, "remove")
			for _, p := range op.child(nsDAV, "prop").Children {
				switch {
				case p.is(nsNC, "location"):
					loc := p.text()
					if remove {
						loc = ""
					}
					s.db.Exec(`UPDATE albums SET location=? WHERE id=?`, loc, a.ID)
				case p.is(nsNC, "collaborators"):
					val := p.text()
					if remove {
						val = "[]"
					}
					if err := s.setAlbumCollaborators(u, a, val); err != nil {
						davError(w, http.StatusBadRequest, err.Error())
						return
					}
				}
			}
		}
		writePropPatchResult(w, s.albumHref(u, a), proppatchNames(root), http.StatusOK)
	default:
		davError(w, http.StatusMethodNotAllowed, "Not allowed")
	}
}

// setAlbumCollaborators applies a JSON list like
// [{"id":"bob","label":"Bob","type":0},{"id":"","label":"Public link","type":3}].
func (s *Server) setAlbumCollaborators(u *User, a *album, value string) error {
	var list []struct {
		ID    string `json:"id"`
		Label string `json:"label"`
		Type  int    `json:"type"`
	}
	if strings.TrimSpace(value) == "" {
		value = "[]"
	}
	if err := json.Unmarshal([]byte(value), &list); err != nil {
		return fmt.Errorf("invalid collaborators: %v", err)
	}
	existing := s.albumCollaborators(a.ID)
	oldToken := ""
	for _, c := range existing {
		if c.Type == shareTypeLink {
			oldToken = c.Token
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM album_collaborators WHERE album_id=?`, a.ID); err != nil {
		return err
	}
	link := false
	for _, c := range list {
		switch c.Type {
		case shareTypeUser:
			cu, err := s.UserByName(c.ID)
			if err != nil || cu.ID == u.ID {
				continue
			}
			tx.Exec(`INSERT INTO album_collaborators(album_id, type, user_id, label) VALUES(?,?,?,?)`, a.ID, shareTypeUser, cu.ID, cu.DisplayName)
		case shareTypeLink:
			if link {
				continue
			}
			link = true
			token := c.ID
			if token == "" || token != oldToken {
				token = oldToken
			}
			if token == "" {
				token = randString(15, tokenAlphabet)
			}
			label := c.Label
			if label == "" {
				label = "Public link"
			}
			tx.Exec(`INSERT INTO album_collaborators(album_id, type, token, label) VALUES(?,?,?,?)`, a.ID, shareTypeLink, token, label)
		}
	}
	return tx.Commit()
}

func (s *Server) albumItemRequest(w http.ResponseWriter, r *http.Request, u *User, albumName, item string) {
	a, err := s.getAlbum(u.ID, albumName)
	if err != nil || a == nil {
		davError(w, http.StatusNotFound, "Album not found")
		return
	}
	idStr, _, _ := strings.Cut(item, "-")
	fid, err := strconv.ParseInt(idStr, 10, 64)
	var inAlbum int
	if err == nil {
		s.db.QueryRow(`SELECT COUNT(*) FROM album_files WHERE album_id=? AND file_id=?`, a.ID, fid).Scan(&inAlbum)
	}
	if inAlbum == 0 {
		davError(w, http.StatusNotFound, "File not found in album")
		return
	}
	if r.Method == http.MethodDelete {
		s.db.Exec(`DELETE FROM album_files WHERE album_id=? AND file_id=?`, a.ID, fid)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	v := s.userView(u)
	n, err := s.albumItemNode(a, fid) // also pictures that members added
	if err != nil || n == nil {
		davError(w, http.StatusNotFound, "File not found")
		return
	}
	href := s.albumHref(u, a) + encodePath(albumItemName(n))
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.serveFile(w, r, n.owner, n.fi, n.name(), true)
	case "PROPFIND":
		pf, err := parsePropfind(r)
		if err != nil {
			davError(w, http.StatusBadRequest, "Invalid PROPFIND body")
			return
		}
		writeMultistatus(w, &multistatus{Responses: []davResponse{buildResponse(href, pf, s.nodeProps(v, n), fileAllProps)}})
	case "PROPPATCH":
		root, err := parseXMLBody(r)
		if err != nil || !root.is(nsDAV, "propertyupdate") {
			davError(w, http.StatusBadRequest, "Invalid PROPPATCH body")
			return
		}
		for _, op := range root.Children {
			for _, p := range op.child(nsDAV, "prop").Children {
				if p.is(nsOC, "favorite") {
					val := p.text()
					s.setFavorite(u.ID, n.fi.ID, op.is(nsDAV, "set") && (val == "1" || val == "true"))
				}
			}
		}
		writePropPatchResult(w, href, proppatchNames(root), http.StatusOK)
	default:
		davError(w, http.StatusMethodNotAllowed, "Not allowed")
	}
}

// albumFromDestination returns the album name if a COPY destination points
// into one of the user's albums.
func (s *Server) albumFromDestination(u *User, dest string) (string, bool) {
	p, err := parseURLPath(dest)
	if err != nil {
		return "", false
	}
	prefix := s.davRoot() + "/photos/"
	if !strings.HasPrefix(p, prefix) {
		return "", false
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(p, prefix), "/"), "/")
	if len(parts) < 3 || !strings.EqualFold(parts[0], u.Username) || parts[1] != "albums" {
		return "", false
	}
	return parts[2], true
}

// copyToAlbum adds a file (or the photos and videos inside a folder) to an album.
func (s *Server) copyToAlbum(w http.ResponseWriter, r *http.Request, v *view, vpath, albumName string) {
	a, err := s.getAlbum(v.user.ID, albumName)
	if err != nil || a == nil {
		davError(w, http.StatusNotFound, "Album not found")
		return
	}
	src, err := v.stat(vpath)
	if err != nil || src == nil {
		davError(w, http.StatusNotFound, "Source not found")
		return
	}
	var files []*node
	if src.fi.IsDir {
		all, err := v.walk(src)
		if err != nil {
			s.serverError(w, err)
			return
		}
		for _, n := range all {
			if !n.fi.IsDir && isMedia(n.fi) {
				files = append(files, n)
			}
		}
	} else if isMedia(src.fi) {
		files = []*node{src}
	} else {
		davError(w, http.StatusUnsupportedMediaType, "Only photos and videos can be added to albums")
		return
	}
	added := false
	now := time.Now().Unix()
	for i, n := range files {
		res, err := s.db.Exec(`INSERT OR IGNORE INTO album_files(album_id, file_id, added) VALUES(?,?,?)`, a.ID, n.fi.ID, now+int64(i))
		if err != nil {
			s.serverError(w, err)
			return
		}
		if c, _ := res.RowsAffected(); c > 0 {
			added = true
		}
	}
	if added {
		w.WriteHeader(http.StatusCreated)
	} else {
		w.WriteHeader(http.StatusNoContent)
	}
}

// --- public album links: /index.php/apps/photos/public/<token> ---

func (s *Server) handlePublicAlbum(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.SplitN(strings.Trim(rest, "/"), "/", 2)
	token, sub := parts[0], ""
	if len(parts) == 2 {
		sub = parts[1]
	}
	a := &album{}
	err := s.db.QueryRow(`SELECT a.id, a.user_id, a.name, a.location, a.created FROM album_collaborators c
		JOIN albums a ON a.id = c.album_id WHERE c.type=3 AND c.token=?`, token).
		Scan(&a.ID, &a.UserID, &a.Name, &a.Location, &a.Created)
	if err != nil || token == "" {
		s.renderPublic(w, http.StatusNotFound, publicPage{Missing: true})
		return
	}
	owner, err := s.userByID(a.UserID)
	if err != nil {
		s.renderPublic(w, http.StatusNotFound, publicPage{Missing: true})
		return
	}
	v := s.userView(owner)
	items := s.albumItems(v, a)
	base := s.prefix + "/index.php/apps/photos/public/" + url.PathEscape(token)
	find := func() *albumItem {
		id, _ := strconv.ParseInt(r.URL.Query().Get("fileId"), 10, 64)
		for i := range items {
			if items[i].n.fi.ID == id {
				return &items[i]
			}
		}
		return nil
	}
	switch sub {
	case "preview":
		it := find()
		if it == nil {
			http.NotFound(w, r)
			return
		}
		x, _ := strconv.Atoi(r.URL.Query().Get("x"))
		y, _ := strconv.Atoi(r.URL.Query().Get("y"))
		s.servePreview(w, r, it.n.owner, it.n.fi, x, y, r.URL.Query().Get("a") != "1")
	case "download":
		if r.URL.Query().Get("fileId") != "" {
			it := find()
			if it == nil {
				http.NotFound(w, r)
				return
			}
			s.serveFile(w, r, it.n.owner, it.n.fi, it.n.name(), true)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(a.Name+".zip"))
		zw := zip.NewWriter(w)
		seen := map[string]bool{}
		for _, it := range items {
			name := it.n.name()
			if seen[name] {
				name = albumItemName(it.n)
			}
			seen[name] = true
			n := *it.n
			n.vpath = name // used as the name inside the zip
			if err := s.zipNode(zw, &n); err != nil {
				break
			}
		}
		zw.Close()
	case "":
		page := publicPage{Title: a.Name, Owner: owner.DisplayName, Note: a.Location, Base: base,
			CanList: true, CanDownload: true}
		sorted := append([]albumItem(nil), items...)
		sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].n.fi.Mtime > sorted[j].n.fi.Mtime })
		for _, it := range sorted {
			id := strconv.FormatInt(it.n.fi.ID, 10)
			e := publicEntry{Name: it.n.name(), Size: it.n.fi.Size, Mtime: it.n.fi.Mtime,
				Download: base + "/download?fileId=" + id}
			e.Href = e.Download
			if s.canPreview(it.n.fi) {
				e.Thumb = base + "/preview?fileId=" + id + "&x=96&y=96&a=0"
				if strings.HasPrefix(it.n.fi.Mime, "image/") {
					e.Href = base + "/preview?fileId=" + id + "&x=1600&y=1600&a=1"
				}
			}
			page.Entries = append(page.Entries, e)
		}
		page.Crumbs = []crumb{{Name: a.Name, Href: base}}
		s.renderPublic(w, http.StatusOK, page)
	default:
		s.renderPublic(w, http.StatusNotFound, publicPage{Missing: true})
	}
}
