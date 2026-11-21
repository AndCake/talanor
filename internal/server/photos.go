package server

// Photos web app (/apps/photos/): a timeline of all pictures and videos in
// the user's files, albums (own and shared with them; members add their
// own pictures), public album links and a map of the places pictures were
// taken. The date and position come from photo_meta, filled in the
// background by indexPhotos from the files' EXIF / movie headers.

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const photosSchema = `
CREATE TABLE IF NOT EXISTS photo_meta (
  file_id INTEGER PRIMARY KEY REFERENCES files(id) ON DELETE CASCADE,
  etag    TEXT NOT NULL,
  taken   INTEGER NOT NULL DEFAULT 0,
  lat     REAL,
  lon     REAL
);
`

const defaultMapTiles = "https://tile.openstreetmap.org/{z}/{x}/{y}.png"

func (s *Server) photosSettings(h *Host) {
	h.AddSettings(SettingsSection{
		Title:       "Photos",
		Description: "The map of the Photos app.",
		Order:       120,
		Fields: []SettingField{
			{Key: "map_tiles", Label: "Map tiles", Default: defaultMapTiles, Placeholder: defaultMapTiles,
				Help: "URL of the map images with {z}, {x} and {y} (and optionally {s}). The browser loads them directly from that server, " +
					"so it learns which areas are looked at. Leave empty to turn the map off.",
				Validate: validTileURL},
			{Key: "map_attribution", Label: "Map attribution", Default: "© OpenStreetMap contributors",
				Help: "Credit shown on the map, as required by the tile provider."},
		},
	})
}

func validTileURL(v string) error {
	if v == "" {
		return nil
	}
	u, err := url.Parse(strings.ReplaceAll(v, "{s}", "a"))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("must be an https:// address")
	}
	for _, p := range []string{"{z}", "{x}", "{y}"} {
		if !strings.Contains(v, p) {
			return fmt.Errorf("must contain %s", p)
		}
	}
	return nil
}

// tileOrigin is the CSP source for the map tiles ("" when the map is off).
func tileOrigin(tiles string) string {
	if validTileURL(tiles) != nil || tiles == "" {
		return ""
	}
	u, _ := url.Parse(strings.ReplaceAll(tiles, "{s}", "SUBDOMAIN"))
	host := strings.ReplaceAll(u.Host, "SUBDOMAIN", "*")
	if strings.Contains(host, "{") || strings.Contains(host, "*") && !strings.HasPrefix(host, "*.") {
		return ""
	}
	return "https://" + host
}

// --- metadata index ---

func (s *Server) kickPhotoIndex() {
	select {
	case s.photoKick <- struct{}{}:
	default:
	}
}

// photoIndexLoop keeps photo_meta up to date until ctx ends.
func (s *Server) photoIndexLoop(ctx context.Context) {
	if !s.waitScanned(ctx) {
		return
	}
	t := time.NewTicker(15 * time.Minute)
	defer t.Stop()
	for {
		s.indexPhotos(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.photoKick:
			// Let a burst of uploads finish before reading them.
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		case <-t.C:
		}
	}
}

const mediaWhere = `f.is_dir=0 AND (f.mimetype LIKE 'image/%' OR f.mimetype LIKE 'video/%') AND f.mimetype<>'image/svg+xml'`

// indexPhotos reads the metadata of media files that are new or changed.
func (s *Server) indexPhotos(ctx context.Context) int {
	users := map[int64]*User{}
	done := 0
	for ctx.Err() == nil {
		rows, err := s.db.Query(`SELECT f.id, f.user_id, f.path, f.etag, f.mimetype FROM files f
			LEFT JOIN photo_meta m ON m.file_id=f.id
			WHERE ` + mediaWhere + ` AND (m.file_id IS NULL OR m.etag<>f.etag) LIMIT 200`)
		if err != nil {
			s.log.Printf("photos: %v", err)
			return done
		}
		type job struct {
			id, uid          int64
			path, etag, mime string
		}
		var jobs []job
		for rows.Next() {
			var j job
			if rows.Scan(&j.id, &j.uid, &j.path, &j.etag, &j.mime) == nil {
				jobs = append(jobs, j)
			}
		}
		rows.Close()
		if len(jobs) == 0 {
			return done
		}
		for _, j := range jobs {
			if ctx.Err() != nil {
				return done
			}
			u, ok := users[j.uid]
			if !ok {
				u, _ = s.userByID(j.uid)
				users[j.uid] = u
			}
			var m photoMeta
			if u != nil {
				tz, _ := s.webTZ(u)
				m = readPhotoMeta(s.absPath(u, j.path), j.mime, tz)
			}
			var lat, lon any
			if m.GPS {
				lat, lon = m.Lat, m.Lon
			}
			if _, err := s.db.Exec(`INSERT INTO photo_meta(file_id, etag, taken, lat, lon) VALUES(?,?,?,?,?)
				ON CONFLICT(file_id) DO UPDATE SET etag=excluded.etag, taken=excluded.taken, lat=excluded.lat, lon=excluded.lon`,
				j.id, j.etag, m.Taken, lat, lon); err != nil {
				s.log.Printf("photos: %v", err)
				return done
			}
			done++
		}
	}
	return done
}

// --- library ---

// photoItem is a picture or video as the Photos app gets it.
type photoItem struct {
	ID    int64    `json:"id"`
	Name  string   `json:"n"`
	Dir   string   `json:"d,omitempty"` // folder in the owner's files ("" for album items of others)
	Taken int64    `json:"t"`
	Video bool     `json:"v,omitempty"`
	Live  int64    `json:"l,omitempty"` // the video of a Live Photo
	Lat   *float64 `json:"la,omitempty"`
	Lon   *float64 `json:"lo,omitempty"`
	Size  int64    `json:"s"`
	Mime  string   `json:"m"`
	By    string   `json:"by,omitempty"` // album: who added it, when not the viewer
	Mine  bool     `json:"mine,omitempty"`
}

type mediaRow struct {
	fi       fileInfo
	taken    int64
	lat, lon sql.NullFloat64
}

func photoHiddenPath(p string) bool {
	return strings.HasPrefix(p, ".") || strings.Contains(p, "/.")
}

// mediaQuery returns media rows of the files table with their metadata.
func (s *Server) mediaQuery(where string, args ...any) ([]mediaRow, error) {
	rows, err := s.db.Query(`SELECT f.id, f.user_id, f.path, f.name, f.size, f.mtime, f.etag, f.mimetype,
		COALESCE(m.taken,0), m.lat, m.lon FROM files f LEFT JOIN photo_meta m ON m.file_id=f.id
		WHERE `+mediaWhere+` AND `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []mediaRow
	for rows.Next() {
		var r mediaRow
		if err := rows.Scan(&r.fi.ID, &r.fi.OwnerID, &r.fi.Path, &r.fi.Name, &r.fi.Size, &r.fi.Mtime, &r.fi.Etag, &r.fi.Mime,
			&r.taken, &r.lat, &r.lon); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Server) photoItemOf(r mediaRow, tz *time.Location) photoItem {
	it := photoItem{ID: r.fi.ID, Name: r.fi.Name, Taken: r.taken, Video: strings.HasPrefix(r.fi.Mime, "video/"), Size: r.fi.Size, Mime: r.fi.Mime}
	if it.Taken == 0 {
		it.Taken = wallClock(time.Unix(r.fi.Mtime, 0).In(tz))
	}
	if r.lat.Valid && r.lon.Valid {
		la, lo := r.lat.Float64, r.lon.Float64
		it.Lat, it.Lon = &la, &lo
	}
	return it
}

func stem(name string) string {
	return strings.ToLower(strings.TrimSuffix(name, path.Ext(name)))
}

// photoLibrary lists u's own pictures and videos, newest first. The video
// half of a Live Photo (same folder and name as a picture) is not listed
// on its own but as the picture's Live video.
func (s *Server) photoLibrary(u *User) ([]photoItem, error) {
	rows, err := s.mediaQuery(`f.user_id=?`, u.ID)
	if err != nil {
		return nil, err
	}
	tz, _ := s.webTZ(u)
	images := map[string]int{} // folder + stem -> index in out
	var out []photoItem
	var videos []mediaRow
	for _, r := range rows {
		if photoHiddenPath(r.fi.Path) {
			continue
		}
		if strings.HasPrefix(r.fi.Mime, "video/") {
			videos = append(videos, r)
			continue
		}
		it := s.photoItemOf(r, tz)
		it.Dir = parentDir(r.fi.Path)
		images[it.Dir+"/"+stem(it.Name)] = len(out)
		out = append(out, it)
	}
	for _, r := range videos {
		dir := parentDir(r.fi.Path)
		if i, ok := images[dir+"/"+stem(r.fi.Name)]; ok && out[i].Live == 0 && r.fi.Size < 50<<20 {
			out[i].Live = r.fi.ID
			continue
		}
		it := s.photoItemOf(r, tz)
		it.Dir = dir
		out = append(out, it)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Taken != out[j].Taken {
			return out[i].Taken > out[j].Taken
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

// --- albums ---

const (
	albumNone = iota
	albumMember
	albumOwner
)

// albumRole tells whether u owns a, is a collaborator, or neither.
func (s *Server) albumRole(u *User, a *album) int {
	if a.UserID == u.ID {
		return albumOwner
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM album_collaborators WHERE album_id=? AND type=? AND user_id=?`, a.ID, shareTypeUser, u.ID).Scan(&n)
	if n > 0 {
		return albumMember
	}
	return albumNone
}

func (s *Server) albumByID(id int64) (*album, error) {
	a := &album{}
	err := s.db.QueryRow(`SELECT id, user_id, name, location, created FROM albums WHERE id=?`, id).
		Scan(&a.ID, &a.UserID, &a.Name, &a.Location, &a.Created)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return a, err
}

// albumMembers are the owner and the users the album is shared with.
func (s *Server) albumMembers(a *album) map[int64]bool {
	m := map[int64]bool{a.UserID: true}
	for _, c := range s.albumCollaborators(a.ID) {
		if c.Type == shareTypeUser {
			m[c.UserID] = true
		}
	}
	return m
}

// albumItemNode finds one item of an album as seen by the member who added
// it (nil when it is not in the album or no longer visible).
func (s *Server) albumItemNode(a *album, fileID int64) (*node, error) {
	var by int64
	err := s.db.QueryRow(`SELECT added_by FROM album_files WHERE album_id=? AND file_id=?`, a.ID, fileID).Scan(&by)
	if err == sql.ErrNoRows {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if by == 0 {
		by = a.UserID
	}
	if !s.albumMembers(a)[by] {
		return nil, nil
	}
	u, err := s.userByID(by)
	if err != nil {
		return nil, nil
	}
	n, err := s.userView(u).nodeByID(fileID)
	if err != nil || n == nil || n.fi.IsDir {
		return nil, err
	}
	return n, nil
}

type albumJSON struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Owner   string `json:"owner,omitempty"` // display name, for albums shared with the viewer
	Count   int    `json:"count"`
	Cover   int64  `json:"cover,omitempty"`
	Created int64  `json:"created"`
	Shared  bool   `json:"shared,omitempty"`
	Link    bool   `json:"link,omitempty"`
}

func (s *Server) albumSummary(a *album) albumJSON {
	out := albumJSON{ID: a.ID, Name: a.Name, Created: a.Created}
	for _, c := range s.albumCollaborators(a.ID) {
		if c.Type == shareTypeLink {
			out.Link = true
		} else {
			out.Shared = true
		}
	}
	members := s.albumMembers(a)
	rows, err := s.db.Query(`SELECT af.file_id, af.added_by, f.user_id FROM album_files af JOIN files f ON f.id=af.file_id
		WHERE af.album_id=? ORDER BY af.added DESC, af.file_id DESC`, a.ID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, by, owner int64
		rows.Scan(&id, &by, &owner)
		if by == 0 {
			by = a.UserID
		}
		if !members[by] {
			continue
		}
		out.Count++
		if out.Cover == 0 {
			out.Cover = id
		}
	}
	return out
}

func (s *Server) handlePhotosApp(w http.ResponseWriter, r *http.Request) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	page := s.newWebPage(ws, "Photos", "photos")
	page.Full = true
	tiles := s.Setting("photos.map_tiles")
	csp := "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:"
	if o := tileOrigin(tiles); o != "" {
		csp += " " + o
	} else {
		tiles = ""
	}
	csp += "; media-src 'self'; connect-src 'self'; frame-src 'self'; form-action 'self'; frame-ancestors 'self'; base-uri 'none'; object-src 'none'"
	w.Header().Set("Content-Security-Policy", csp)
	attr := template.HTMLEscapeString
	page.Head = template.HTML(`<link rel="stylesheet" href="` + s.prefix + `/index.php/apps/photos/js/photos.css">` +
		`<script type="module" src="` + s.prefix + `/index.php/apps/photos/js/photos.mjs"></script>`)
	page.Body = template.HTML(`<div id="ph" data-base="` + attr(s.prefix+"/index.php/apps/photos/") + `" data-csrf="` + attr(ws.csrf) +
		`" data-files="` + attr(s.prefix+"/index.php/apps/files/") + `" data-me="` + attr(ws.user.Username) +
		`" data-tiles="` + attr(tiles) + `" data-attribution="` + attr(s.Setting("photos.map_attribution")) +
		`"><p class="ph-loading">Loading photos…</p></div>`)
	s.renderWeb(w, http.StatusOK, "page", page)
}

func (s *Server) handlePhotosAPI(w http.ResponseWriter, r *http.Request, rest string) {
	ws := s.webSessionFromRequest(r)
	if ws == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Please log in again."})
		return
	}
	u := ws.user
	if r.Method == http.MethodPost && subtle.ConstantTimeCompare([]byte(r.Header.Get("requesttoken")), []byte(ws.csrf)) != 1 {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Invalid request."})
		return
	}
	q := r.URL.Query()
	id, _ := strconv.ParseInt(q.Get("id"), 10, 64)
	albumID, _ := strconv.ParseInt(q.Get("album"), 10, 64)
	switch rest {
	case "library":
		items, err := s.photoLibrary(u)
		if err != nil {
			s.serverError(w, err)
			return
		}
		if items == nil {
			items = []photoItem{}
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case "albums":
		s.photosAlbumsJSON(w, u)
	case "album":
		if r.Method == http.MethodPost {
			s.photosAlbumAction(w, r, u)
			return
		}
		s.photosAlbumJSON(w, u, albumID)
	case "users":
		users, err := s.ListUsers()
		if err != nil {
			s.serverError(w, err)
			return
		}
		type uj struct {
			Name    string `json:"name"`
			Display string `json:"display"`
		}
		out := []uj{}
		for _, o := range users {
			if o.ID != u.ID && !o.Limited {
				out = append(out, uj{o.Username, o.DisplayName})
			}
		}
		writeJSON(w, http.StatusOK, out)
	case "preview", "file":
		n := s.photoNode(u, id, albumID)
		if n == nil {
			http.NotFound(w, r)
			return
		}
		if rest == "file" {
			s.serveViewable(w, r, n.owner, n.fi, n.name(), q.Get("dl") == "1")
			return
		}
		x, _ := strconv.Atoi(q.Get("x"))
		y, _ := strconv.Atoi(q.Get("y"))
		s.servePreview(w, r, n.owner, n.fi, x, y, q.Get("a") != "1")
	default:
		http.NotFound(w, r)
	}
}

// photoNode finds a picture the user may see: in their files, or in an
// album they own or are a member of.
func (s *Server) photoNode(u *User, id, albumID int64) *node {
	if albumID == 0 {
		n, err := s.userView(u).nodeByID(id)
		if err != nil || n == nil || n.fi.IsDir {
			return nil
		}
		return n
	}
	a, err := s.albumByID(albumID)
	if err != nil || a == nil || s.albumRole(u, a) == albumNone {
		return nil
	}
	n, _ := s.albumItemNode(a, id)
	return n
}

func (s *Server) photosAlbumsJSON(w http.ResponseWriter, u *User) {
	own, err := s.listAlbums(u.ID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := struct {
		Own    []albumJSON `json:"own"`
		Shared []albumJSON `json:"shared"`
	}{Own: []albumJSON{}, Shared: []albumJSON{}}
	for _, a := range own {
		out.Own = append(out.Own, s.albumSummary(a))
	}
	rows, err := s.db.Query(`SELECT a.id, a.user_id, a.name, a.location, a.created, u.display_name FROM album_collaborators c
		JOIN albums a ON a.id=c.album_id JOIN users u ON u.id=a.user_id
		WHERE c.type=? AND c.user_id=? ORDER BY a.created DESC`, shareTypeUser, u.ID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	type shared struct {
		a     album
		owner string
	}
	var list []shared
	for rows.Next() {
		var x shared
		rows.Scan(&x.a.ID, &x.a.UserID, &x.a.Name, &x.a.Location, &x.a.Created, &x.owner)
		list = append(list, x)
	}
	rows.Close()
	for _, x := range list {
		j := s.albumSummary(&x.a)
		j.Owner, j.Shared, j.Link = x.owner, true, false
		out.Shared = append(out.Shared, j)
	}
	sort.SliceStable(out.Own, func(i, j int) bool { return out.Own[i].Created > out.Own[j].Created })
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) photosAlbumJSON(w http.ResponseWriter, u *User, id int64) {
	a, err := s.albumByID(id)
	if err != nil {
		s.serverError(w, err)
		return
	}
	role := albumNone
	if a != nil {
		role = s.albumRole(u, a)
	}
	if role == albumNone {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "This album does not exist or is no longer shared with you."})
		return
	}
	owner, _ := s.userByID(a.UserID)
	tz, _ := s.webTZ(u)
	members := s.albumMembers(a)
	type member struct {
		Name    string `json:"name"`
		Display string `json:"display"`
	}
	out := struct {
		albumJSON
		Owner   member      `json:"owner"`
		IsOwner bool        `json:"isOwner"`
		Members []member    `json:"members"`
		Link    string      `json:"linkURL,omitempty"`
		Items   []photoItem `json:"items"`
	}{albumJSON: s.albumSummary(a), IsOwner: role == albumOwner, Members: []member{}, Items: []photoItem{}}
	if owner != nil {
		out.Owner = member{owner.Username, owner.DisplayName}
	}
	for _, c := range s.albumCollaborators(a.ID) {
		switch c.Type {
		case shareTypeUser:
			if cu, err := s.userByID(c.UserID); err == nil {
				out.Members = append(out.Members, member{cu.Username, cu.DisplayName})
			}
		case shareTypeLink:
			if role == albumOwner {
				out.Link = s.prefix + "/index.php/apps/photos/public/" + url.PathEscape(c.Token)
			}
		}
	}
	// Items: the files the members added, still visible to them.
	rows, err := s.db.Query(`SELECT file_id, added_by FROM album_files WHERE album_id=? ORDER BY added DESC`, a.ID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	adder := map[int64]int64{}
	var ids []int64
	for rows.Next() {
		var fid, by int64
		rows.Scan(&fid, &by)
		if by == 0 {
			by = a.UserID
		}
		if members[by] {
			adder[fid] = by
			ids = append(ids, fid)
		}
	}
	rows.Close()
	names := map[int64]string{}
	views := map[int64]*view{}
	for _, fid := range ids {
		by := adder[fid]
		v := views[by]
		if v == nil {
			bu, err := s.userByID(by)
			if err != nil {
				continue
			}
			v = s.userView(bu)
			views[by] = v
			names[by] = bu.DisplayName
		}
		n, err := v.nodeByID(fid)
		if err != nil || n == nil || n.fi.IsDir || !isMedia(n.fi) {
			continue
		}
		mr, err := s.mediaQuery(`f.id=?`, n.fi.ID)
		if err != nil || len(mr) == 0 {
			continue
		}
		it := s.photoItemOf(mr[0], tz)
		it.Name = n.name()
		it.Mine = by == u.ID
		if !it.Mine {
			it.By = names[by]
		} else if n.owner != nil && n.owner.ID == u.ID {
			it.Dir = parentDir(n.fi.Path)
		}
		out.Items = append(out.Items, it)
	}
	sort.SliceStable(out.Items, func(i, j int) bool { return out.Items[i].Taken > out.Items[j].Taken })
	out.Count = len(out.Items)
	writeJSON(w, http.StatusOK, out)
}

type albumActionReq struct {
	Action string   `json:"action"`
	ID     int64    `json:"id"`
	Name   string   `json:"name"`
	Files  []int64  `json:"files"`
	Users  []string `json:"users"`
	Link   bool     `json:"link"`
}

func validAlbumName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 120 || strings.ContainsAny(name, "/\\") || strings.ContainsFunc(name, func(r rune) bool { return r < 32 }) {
		return "", errors.New("Album names cannot be empty, longer than 120 characters or contain / or \\.")
	}
	return name, nil
}

func (s *Server) photosAlbumAction(w http.ResponseWriter, r *http.Request, u *User) {
	var in albumActionReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request."})
		return
	}
	fail := func(status int, msg string) { writeJSON(w, status, map[string]string{"error": msg}) }
	if in.Action == "create" {
		name, err := validAlbumName(in.Name)
		if err != nil {
			fail(http.StatusBadRequest, err.Error())
			return
		}
		res, err := s.db.Exec(`INSERT INTO albums(user_id, name, location, created) VALUES(?,?,'',?)`, u.ID, name, time.Now().Unix())
		if err != nil {
			fail(http.StatusConflict, "You already have an album with this name.")
			return
		}
		aid, _ := res.LastInsertId()
		if len(in.Files) > 0 {
			a, _ := s.albumByID(aid)
			s.addToAlbum(u, a, in.Files)
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": aid})
		return
	}
	a, err := s.albumByID(in.ID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	role := albumNone
	if a != nil {
		role = s.albumRole(u, a)
	}
	if role == albumNone {
		fail(http.StatusNotFound, "This album does not exist or is no longer shared with you.")
		return
	}
	ownerOnly := func() bool {
		if role != albumOwner {
			fail(http.StatusForbidden, "Only the owner of the album can do that.")
			return false
		}
		return true
	}
	switch in.Action {
	case "add":
		n := s.addToAlbum(u, a, in.Files)
		writeJSON(w, http.StatusOK, map[string]any{"added": n})
	case "remove":
		removed := 0
		for _, fid := range in.Files {
			q := `DELETE FROM album_files WHERE album_id=? AND file_id=?`
			args := []any{a.ID, fid}
			if role != albumOwner { // members remove only what they added
				q += ` AND added_by=?`
				args = append(args, u.ID)
			}
			if res, err := s.db.Exec(q, args...); err == nil {
				n, _ := res.RowsAffected()
				removed += int(n)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
	case "rename":
		if !ownerOnly() {
			return
		}
		name, err := validAlbumName(in.Name)
		if err != nil {
			fail(http.StatusBadRequest, err.Error())
			return
		}
		if _, err := s.db.Exec(`UPDATE albums SET name=? WHERE id=?`, name, a.ID); err != nil {
			fail(http.StatusConflict, "You already have an album with this name.")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "delete":
		if !ownerOnly() {
			return
		}
		if _, err := s.db.Exec(`DELETE FROM albums WHERE id=?`, a.ID); err != nil {
			s.serverError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "leave":
		if role != albumMember {
			fail(http.StatusBadRequest, "You own this album.")
			return
		}
		s.db.Exec(`DELETE FROM album_collaborators WHERE album_id=? AND type=? AND user_id=?`, a.ID, shareTypeUser, u.ID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "share":
		if !ownerOnly() {
			return
		}
		type collab struct {
			ID    string `json:"id"`
			Label string `json:"label"`
			Type  int    `json:"type"`
		}
		var list []collab
		for _, name := range in.Users {
			cu, err := s.UserByName(name)
			if err != nil || cu.Limited || cu.ID == u.ID {
				fail(http.StatusBadRequest, "Unknown user: "+name)
				return
			}
			list = append(list, collab{ID: cu.Username, Type: shareTypeUser})
		}
		if in.Link {
			tok := ""
			for _, c := range s.albumCollaborators(a.ID) {
				if c.Type == shareTypeLink {
					tok = c.Token
				}
			}
			list = append(list, collab{ID: tok, Type: shareTypeLink})
		}
		before := s.albumMembers(a)
		b, _ := json.Marshal(list)
		if err := s.setAlbumCollaborators(u, a, string(b)); err != nil {
			s.serverError(w, err)
			return
		}
		for id := range s.albumMembers(a) {
			if !before[id] {
				if to, err := s.userByID(id); err == nil {
					s.notifyShared(u, to, "photos", "the album", a.Name, "/apps/photos/#/album/"+strconv.FormatInt(a.ID, 10), "album", strconv.FormatInt(a.ID, 10))
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		fail(http.StatusBadRequest, "Unknown action.")
	}
}

// addToAlbum adds pictures and videos u can see (own or shared with them)
// to a; it returns how many were new.
func (s *Server) addToAlbum(u *User, a *album, ids []int64) int {
	v := s.userView(u)
	now := time.Now().Unix()
	added := 0
	for _, id := range ids {
		n, err := v.nodeByID(id)
		if err != nil || n == nil || n.fi.IsDir || !isMedia(n.fi) {
			continue
		}
		by := u.ID
		if u.ID == a.UserID {
			by = 0
		}
		res, err := s.db.Exec(`INSERT OR IGNORE INTO album_files(album_id, file_id, added, added_by) VALUES(?,?,?,?)`, a.ID, n.fi.ID, now, by)
		if err == nil {
			if c, _ := res.RowsAffected(); c > 0 {
				added++
			}
		}
	}
	return added
}

// waitScanned waits until Run's first scan of the files is done (indexing
// earlier would miss files and slow the scan down); false when ctx ends.
func (s *Server) waitScanned(ctx context.Context) bool {
	select {
	case <-s.scanned:
		return true
	case <-ctx.Done():
		return false
	}
}
