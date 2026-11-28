package server

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"hash"
	"hash/adler32"
	"io"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// fileInfo is the cached metadata of a file or folder below a user's
// "files" directory. Paths are relative to that directory, use "/" as
// separator and have no leading or trailing slash; the root is "".
type fileInfo struct {
	ID         int64
	OwnerID    int64
	Path       string
	Name       string
	IsDir      bool
	Size       int64
	Mtime      int64
	Etag       string
	Mime       string
	Favorite   bool // per viewer, filled by applyFavorites
	Ctime      int64
	UploadTime int64
	Checksum   string // e.g. "SHA1:0a4d55a8d778e5022fab701977c5d840bbc486d0"
}

const dirMime = "httpd/unix-directory"

// rootParent is stored as parent of the root row, so that children of the
// root (parent "") never include the root itself.
const rootParent = "/"

// tmpPrefix starts the names of files being written. It keeps the name from
// before the rename to Talanor, so leftovers of interrupted writes made by
// older servers stay hidden and are cleaned up.
const tmpPrefix = ".gonext-"

const fileCols = `id, user_id, path, name, is_dir, size, mtime, etag, mimetype, ctime, upload_time, checksum`

func scanFileRow(row interface{ Scan(...any) error }) (*fileInfo, error) {
	fi := &fileInfo{}
	err := row.Scan(&fi.ID, &fi.OwnerID, &fi.Path, &fi.Name, &fi.IsDir, &fi.Size, &fi.Mtime, &fi.Etag, &fi.Mime,
		&fi.Ctime, &fi.UploadTime, &fi.Checksum)
	return fi, err
}

// dbGetFileAnyOwner looks a file up by id regardless of its owner.
func (s *Server) dbGetFileAnyOwner(id int64) (*fileInfo, error) {
	fi, err := scanFileRow(s.db.QueryRow(`SELECT `+fileCols+` FROM files WHERE id=?`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return fi, err
}

func collectFiles(rows *sql.Rows, err error) ([]*fileInfo, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*fileInfo
	for rows.Next() {
		fi, err := scanFileRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, fi)
	}
	return out, rows.Err()
}

// cleanRel normalizes a client supplied path. ".." can never escape the root
// because the path is cleaned as an absolute path first.
func cleanRel(p string) (string, bool) {
	if strings.ContainsRune(p, 0) {
		return "", false
	}
	p = path.Clean("/" + p)
	return strings.TrimPrefix(p, "/"), true
}

func parentOf(rel string) string {
	if rel == "" {
		return rootParent
	}
	if i := strings.LastIndexByte(rel, '/'); i >= 0 {
		return rel[:i]
	}
	return ""
}

func baseName(rel string) string {
	if i := strings.LastIndexByte(rel, '/'); i >= 0 {
		return rel[i+1:]
	}
	return rel
}

func joinRel(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "/" + b
}

func isAncestor(anc, p string) bool {
	return anc == "" || strings.HasPrefix(p, anc+"/")
}

// descendantsWhere returns an SQL condition (and args) matching all rows
// below rel. It uses a range on the path index instead of LIKE.
func descendantsWhere(rel string) (string, []any) {
	if rel == "" {
		return "path != ''", nil
	}
	return "path > ? AND path < ?", []any{rel + "/", rel + "0"} // '0' sorts right after '/'
}

func newEtag() string { return randHex(8) }

var extraMime = map[string]string{
	".md": "text/markdown", ".markdown": "text/markdown", ".txt": "text/plain",
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif",
	".webp": "image/webp", ".heic": "image/heic", ".heif": "image/heif", ".bmp": "image/bmp",
	".tif": "image/tiff", ".tiff": "image/tiff", ".svg": "image/svg+xml", ".dng": "image/x-dcraw",
	".mp4": "video/mp4", ".m4v": "video/x-m4v", ".mov": "video/quicktime", ".mkv": "video/x-matroska",
	".webm": "video/webm", ".avi": "video/x-msvideo", ".3gp": "video/3gpp",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".flac": "audio/flac", ".ogg": "audio/ogg",
	".opus": "audio/ogg", ".wav": "audio/wav", ".aac": "audio/aac",
	".pdf": "application/pdf", ".zip": "application/zip", ".gz": "application/gzip",
	".tar": "application/x-tar", ".7z": "application/x-7z-compressed",
	".doc": "application/msword", ".xls": "application/vnd.ms-excel", ".ppt": "application/vnd.ms-powerpoint",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".odt":  "application/vnd.oasis.opendocument.text", ".ods": "application/vnd.oasis.opendocument.spreadsheet",
	".odp": "application/vnd.oasis.opendocument.presentation",
	".ics": "text/calendar", ".vcf": "text/vcard", ".csv": "text/csv", ".json": "application/json",
	".html": "text/html", ".htm": "text/html", ".xml": "application/xml", ".epub": "application/epub+zip",
	".apk": "application/vnd.android.package-archive",
}

func mimeFor(name string, isDir bool) string {
	if isDir {
		return dirMime
	}
	ext := strings.ToLower(path.Ext(name))
	if m, ok := extraMime[ext]; ok {
		return m
	}
	if m := mime.TypeByExtension(ext); m != "" {
		if i := strings.IndexByte(m, ';'); i >= 0 {
			m = m[:i]
		}
		return m
	}
	return "application/octet-stream"
}

func (s *Server) filesRoot(u *User) string { return filepath.Join(s.userDir(u), "files") }

func (s *Server) absPath(u *User, rel string) string {
	return filepath.Join(s.filesRoot(u), filepath.FromSlash(rel))
}

// --- database primitives (callers must hold s.fsMu for changes) ---

func (s *Server) dbGetFile(uid int64, rel string) (*fileInfo, error) {
	fi, err := scanFileRow(s.db.QueryRow(`SELECT `+fileCols+` FROM files WHERE user_id=? AND path=?`, uid, rel))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return fi, err
}

func (s *Server) dbGetFileByID(uid, id int64) (*fileInfo, error) {
	fi, err := scanFileRow(s.db.QueryRow(`SELECT `+fileCols+` FROM files WHERE user_id=? AND id=?`, uid, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return fi, err
}

func (s *Server) dbChildren(uid int64, rel string) ([]*fileInfo, error) {
	return collectFiles(s.db.Query(`SELECT `+fileCols+` FROM files WHERE user_id=? AND parent=? ORDER BY name`, uid, rel))
}

// dbUpsert creates or updates the row for rel, keeping its id and favorite
// flag, and assigns a new etag.
func (s *Server) dbUpsert(uid int64, rel string, isDir bool, size, mtime int64) (*fileInfo, error) {
	_, err := s.db.Exec(`INSERT INTO files(user_id, path, parent, name, is_dir, size, mtime, etag, mimetype, upload_time)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(user_id, path) DO UPDATE SET is_dir=excluded.is_dir, size=excluded.size,
		mtime=excluded.mtime, etag=excluded.etag, mimetype=excluded.mimetype, checksum=''`,
		uid, rel, parentOf(rel), baseName(rel), isDir, size, mtime, newEtag(), mimeFor(baseName(rel), isDir), time.Now().Unix())
	if err != nil {
		return nil, err
	}
	return s.dbGetFile(uid, rel)
}

// dbDeleteTree removes rel and everything below it, returning the removed ids.
func (s *Server) dbDeleteTree(uid int64, rel string) ([]int64, error) {
	cond, args := descendantsWhere(rel)
	rows, err := s.db.Query(`SELECT id FROM files WHERE user_id=? AND (path=? OR (`+cond+`))`,
		append([]any{uid, rel}, args...)...)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	_, err = s.db.Exec(`DELETE FROM files WHERE user_id=? AND (path=? OR (`+cond+`))`, append([]any{uid, rel}, args...)...)
	return ids, err
}

// dbMove renames rel to dst (and all descendants), keeping file ids.
func (s *Server) dbMove(uid int64, from, to string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE files SET path=?, parent=?, name=?, mimetype=CASE WHEN is_dir=1 THEN mimetype ELSE ? END
		WHERE user_id=? AND path=?`,
		to, parentOf(to), baseName(to), mimeFor(baseName(to), false), uid, from); err != nil {
		return err
	}
	if from != "" {
		cut := utf8.RuneCountInString(from) + 1
		cond, args := descendantsWhere(from)
		if _, err := tx.Exec(`UPDATE files SET path = ? || substr(path, ?), parent = ? || substr(parent, ?)
			WHERE user_id=? AND `+cond, append([]any{to, cut, to, cut, uid}, args...)...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// bumpEtags gives dir and all of its ancestors a new etag, so clients notice
// that something below them changed, and refreshes their mtimes.
func (s *Server) bumpEtags(uid int64, dir string) error {
	return s.bumpEtagsSeen(uid, dir, map[string]bool{})
}

func (s *Server) bumpEtagsSeen(uid int64, dir string, seen map[string]bool) error {
	if dir == rootParent {
		return nil
	}
	key := strconv.FormatInt(uid, 10) + "\x00" + dir
	if seen[key] {
		return nil
	}
	seen[key] = true
	paths := []any{dir}
	for p := dir; p != ""; {
		p = parentOf(p)
		paths = append(paths, p)
	}
	// paths runs from dir up to the root, so every folder is refreshed after
	// the child folder on the chain.
	etag := newEtag()
	for _, p := range paths {
		if _, err := s.db.Exec(`UPDATE files SET etag=?, mtime=`+dirMtimeExpr+` WHERE user_id=? AND is_dir=1 AND path=?`,
			etag, uid, p, uid, p); err != nil {
			return err
		}
	}
	in := `(?` + strings.Repeat(",?", len(paths)-1) + `)`
	// Users who received a share of anything along this chain (or of a
	// direct child of dir) must see their own folders change as well.
	rows, err := s.db.Query(`SELECT s.share_with, s.file_target FROM shares s JOIN files f ON f.id = s.file_id
		WHERE s.owner_id=? AND s.share_type=0 AND (f.path IN `+in+` OR f.parent=?)`,
		append(append([]any{uid}, paths...), dir)...)
	if err != nil {
		return err
	}
	type rcpt struct {
		uid    int64
		target string
	}
	var rs []rcpt
	for rows.Next() {
		var r rcpt
		rows.Scan(&r.uid, &r.target)
		rs = append(rs, r)
	}
	rows.Close()
	for _, r := range rs {
		s.bumpEtagsSeen(r.uid, parentOf(r.target), seen)
	}
	return nil
}

// dirMtimeExpr is the mtime of a folder: the newest mtime of its direct
// children (which in turn hold the newest mtime of their own subtree), or
// the folder's current mtime when it is empty. It takes (uid, path).
const dirMtimeExpr = `COALESCE((SELECT MAX(c.mtime) FROM files c WHERE c.user_id=? AND c.parent=?), mtime)`

// recomputeDirMtimes sets the mtime of every folder of u to the newest mtime
// in its subtree. Empty folders get their mtime from the disk. Folders whose
// mtime changes get a new etag so clients fetch the new value.
func (s *Server) recomputeDirMtimes(u *User) (changed int, err error) {
	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	type dir struct {
		path  string
		mtime int64
	}
	rows, err := tx.Query(`SELECT path, mtime FROM files WHERE user_id=? AND is_dir=1`, u.ID)
	if err != nil {
		return 0, err
	}
	var dirs []dir
	for rows.Next() {
		var d dir
		if err := rows.Scan(&d.path, &d.mtime); err != nil {
			rows.Close()
			return 0, err
		}
		dirs = append(dirs, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	// Deepest folders first, the root ("") last.
	depth := func(p string) int {
		if p == "" {
			return -1
		}
		return strings.Count(p, "/")
	}
	sort.Slice(dirs, func(i, j int) bool { return depth(dirs[i].path) > depth(dirs[j].path) })
	for _, d := range dirs {
		var newest sql.NullInt64
		if err := tx.QueryRow(`SELECT MAX(mtime) FROM files WHERE user_id=? AND parent=?`, u.ID, d.path).Scan(&newest); err != nil {
			return 0, err
		}
		mtime := newest.Int64
		if !newest.Valid {
			st, err := os.Stat(s.absPath(u, d.path))
			if err != nil {
				continue
			}
			mtime = st.ModTime().Unix()
		}
		if mtime == d.mtime {
			continue
		}
		if _, err := tx.Exec(`UPDATE files SET mtime=?, etag=? WHERE user_id=? AND path=?`, mtime, newEtag(), u.ID, d.path); err != nil {
			return 0, err
		}
		changed++
	}
	return changed, tx.Commit()
}

// recipientsUnder lists the user shares of rel or anything below it.
func (s *Server) recipientsUnder(uid int64, rel string) [][2]any {
	cond, args := descendantsWhere(rel)
	cond = strings.ReplaceAll(cond, "path", "f.path")
	rows, err := s.db.Query(`SELECT s.share_with, s.file_target FROM shares s JOIN files f ON f.id = s.file_id
		WHERE s.owner_id=? AND s.share_type=0 AND (f.path=? OR (`+cond+`))`, append([]any{uid, rel}, args...)...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out [][2]any
	for rows.Next() {
		var id int64
		var t string
		rows.Scan(&id, &t)
		out = append(out, [2]any{id, t})
	}
	return out
}

// setFavorite marks a file as favorite for the viewing user.
func (s *Server) setFavorite(viewerID, fileID int64, fav bool) error {
	var err error
	if fav {
		_, err = s.db.Exec(`INSERT OR IGNORE INTO favorites(user_id, file_id) VALUES(?,?)`, viewerID, fileID)
	} else {
		_, err = s.db.Exec(`DELETE FROM favorites WHERE user_id=? AND file_id=?`, viewerID, fileID)
	}
	return err
}

// applyFavorites sets fileInfo.Favorite for the given viewer.
func (s *Server) applyFavorites(viewerID int64, files []*fileInfo) {
	for _, f := range files {
		f.Favorite = false
	}
	if viewerID == 0 || len(files) == 0 {
		return
	}
	byID := make(map[int64][]*fileInfo, len(files))
	for _, f := range files {
		byID[f.ID] = append(byID[f.ID], f)
	}
	rows, err := s.db.Query(`SELECT file_id FROM favorites WHERE user_id=?`, viewerID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		for _, f := range byID[id] {
			f.Favorite = true
		}
	}
}

func (s *Server) usedBytes(uid int64) int64 {
	var n sql.NullInt64
	s.db.QueryRow(`SELECT SUM(size) FROM files WHERE user_id=? AND is_dir=0`, uid).Scan(&n)
	used := n.Int64
	for _, fn := range s.usage {
		used += fn(uid)
	}
	return used
}

func (s *Server) dirSize(uid int64, rel string) int64 {
	cond, args := descendantsWhere(rel)
	var n sql.NullInt64
	s.db.QueryRow(`SELECT SUM(size) FROM files WHERE user_id=? AND is_dir=0 AND `+cond, append([]any{uid}, args...)...).Scan(&n)
	return n.Int64
}

func (s *Server) childCounts(uid int64, rel string) (dirs, files int64) {
	s.db.QueryRow(`SELECT COALESCE(SUM(is_dir),0), COALESCE(SUM(1-is_dir),0) FROM files WHERE user_id=? AND parent=?`, uid, rel).Scan(&dirs, &files)
	return
}

// --- keeping the cache in sync with the disk ---

// statSync returns the up to date metadata for rel, updating the cache from
// the disk if needed. It returns (nil, nil) when the path does not exist.
func (s *Server) statSync(u *User, rel string) (*fileInfo, error) {
	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	return s.statSyncLocked(u, rel)
}

func (s *Server) statSyncLocked(u *User, rel string) (*fileInfo, error) {
	st, err := os.Stat(s.absPath(u, rel))
	row, dberr := s.dbGetFile(u.ID, rel)
	if dberr != nil {
		return nil, dberr
	}
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return nil, err
		}
		if row != nil {
			s.dbDeleteTree(u.ID, rel)
			s.bumpEtags(u.ID, parentOf(rel))
		}
		return nil, nil
	}
	if rel != "" && strings.HasPrefix(baseName(rel), tmpPrefix) {
		return nil, nil
	}
	return s.reconcileEntry(u, rel, row, st)
}

func (s *Server) reconcileEntry(u *User, rel string, row *fileInfo, st os.FileInfo) (*fileInfo, error) {
	isDir := st.IsDir()
	size := st.Size()
	if isDir {
		size = 0
	}
	switch {
	case row == nil:
	case row.IsDir != isDir:
		s.dbDeleteTree(u.ID, rel)
	case isDir || (row.Size == size && row.Mtime == st.ModTime().Unix()):
		return row, nil
	}
	fi, err := s.dbUpsert(u.ID, rel, isDir, size, st.ModTime().Unix())
	if err != nil {
		return nil, err
	}
	if rel != "" {
		s.bumpEtags(u.ID, parentOf(rel))
	}
	if !isDir {
		// Called with fsMu held: deliver later so handlers may use the files.
		ev := Event{Topic: EventFileWritten, UserID: u.ID, FileID: fi.ID, Path: rel, Source: SourceScan}
		go s.events.Publish(ev)
	}
	return fi, nil
}

// syncDir reconciles the direct children of the folder rel and returns them.
func (s *Server) syncDir(u *User, rel string) ([]*fileInfo, error) {
	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	entries, err := os.ReadDir(s.absPath(u, rel))
	if err != nil {
		return nil, err
	}
	rows, err := s.dbChildren(u.ID, rel)
	if err != nil {
		return nil, err
	}
	known := make(map[string]*fileInfo, len(rows))
	for _, r := range rows {
		known[r.Name] = r
	}
	out := make([]*fileInfo, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		childRel := joinRel(rel, name)
		if strings.HasPrefix(name, tmpPrefix) {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > 24*time.Hour {
				os.RemoveAll(s.absPath(u, childRel))
			}
			continue
		}
		if !utf8.ValidString(name) {
			continue
		}
		st, err := os.Stat(s.absPath(u, childRel)) // follows symlinks
		if err != nil {
			continue
		}
		row := known[name]
		delete(known, name)
		fi, err := s.reconcileEntry(u, childRel, row, st)
		if err != nil {
			return nil, err
		}
		out = append(out, fi)
	}
	for _, gone := range known {
		s.dbDeleteTree(u.ID, gone.Path)
		s.bumpEtags(u.ID, rel)
		ev := Event{Topic: EventFileDeleted, UserID: u.ID, FileID: gone.ID, Path: gone.Path, IsDir: gone.IsDir, Source: SourceScan}
		go s.events.Publish(ev)
	}
	return out, nil
}

// scanTree recursively reconciles everything below rel.
func (s *Server) scanTree(u *User, rel string) error {
	fi, err := s.statSync(u, rel)
	if err != nil || fi == nil || !fi.IsDir {
		return err
	}
	children, err := s.syncDir(u, rel)
	if err != nil {
		return err
	}
	for _, c := range children {
		if c.IsDir {
			if err := s.scanTree(u, c.Path); err != nil {
				return err
			}
		}
	}
	return nil
}

// --- high level operations shared by WebDAV, uploads and notes ---

var errIsDir = errors.New("target is a directory")
var errNoParent = errors.New("parent folder does not exist")

// uploadOpts carries the optional metadata clients send with an upload.
type uploadOpts struct {
	expected int64  // expected size, < 0 if unknown
	mtime    int64  // modification time, <= 0 keeps the current time
	ctime    int64  // creation time (X-OC-CTime), <= 0 if unknown
	checksum string // OC-Checksum header, e.g. "SHA1:abc..."
	source   string // event source (SourceAPI when empty)
}

var errChecksum = errors.New("the computed checksum does not match the one received from the client")

// storeFile atomically writes src to rel. It returns the new metadata and
// whether the file was newly created.
func (s *Server) storeFile(u *User, rel string, src io.Reader, opts uploadOpts) (*fileInfo, bool, error) {
	fi, created, err := s.storeFileNoEvent(u, rel, src, opts)
	if err == nil {
		if !created {
			s.expireVersions(u, fi.ID)
		}
		s.trimHistory(u)
		src := opts.source
		if src == "" {
			src = SourceAPI
		}
		s.events.Publish(Event{Topic: EventFileWritten, UserID: u.ID, FileID: fi.ID, Path: rel, Source: src})
	}
	return fi, created, err
}

func (s *Server) storeFileNoEvent(u *User, rel string, src io.Reader, opts uploadOpts) (*fileInfo, bool, error) {
	expected, mtime := opts.expected, opts.mtime
	verify, stored := newChecksum(opts.checksum)
	// Quota and free disk space. An overwritten file frees its old size.
	var replacing int64
	if old, err := s.dbGetFile(u.ID, rel); err == nil && old != nil && !old.IsDir {
		replacing = old.Size
	}
	limit := s.writeLimit(u, replacing)
	if limit >= 0 && expected > limit {
		return nil, false, errQuota
	}
	src = limitWrite(src, limit)
	parentAbs := s.absPath(u, parentOf(rel))
	if st, err := os.Stat(parentAbs); err != nil || !st.IsDir() {
		return nil, false, errNoParent
	}
	tmp, err := os.CreateTemp(parentAbs, tmpPrefix+"upload-*")
	if err != nil {
		return nil, false, err
	}
	var w io.Writer = tmp
	if verify != nil {
		w = io.MultiWriter(tmp, verify.h)
	}
	n, err := io.Copy(w, src)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil && expected >= 0 && n != expected {
		err = errors.New("size mismatch")
	}
	if err == nil && verify != nil && !verify.matches() {
		err = errChecksum
	}
	if err == nil && mtime > 0 {
		t := time.Unix(mtime, 0)
		err = os.Chtimes(tmp.Name(), t, t)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return nil, false, err
	}

	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	abs := s.absPath(u, rel)
	created := true
	var version int64
	if st, err := os.Stat(abs); err == nil {
		if st.IsDir() {
			os.Remove(tmp.Name())
			return nil, false, errIsDir
		}
		created = false
		if old, err := s.dbGetFile(u.ID, rel); err == nil && old != nil {
			version = s.keepVersion(u, old, abs)
			defer func() {
				if version != 0 && old != nil {
					s.dropVersion(u, old.ID, version) // the old content stayed
				}
			}()
		}
	}
	if err := os.Rename(tmp.Name(), abs); err != nil {
		os.Remove(tmp.Name())
		return nil, false, err
	}
	version = 0 // replaced: the version holds the old content now
	st, err := os.Stat(abs)
	if err != nil {
		return nil, false, err
	}
	fi, err := s.dbUpsert(u.ID, rel, false, st.Size(), st.ModTime().Unix())
	if err != nil {
		return nil, false, err
	}
	if stored != "" || opts.ctime > 0 {
		s.db.Exec(`UPDATE files SET checksum=?, ctime=CASE WHEN ?>0 THEN ? ELSE ctime END WHERE id=?`,
			stored, opts.ctime, opts.ctime, fi.ID)
		fi.Checksum = stored
		if opts.ctime > 0 {
			fi.Ctime = opts.ctime
		}
	}
	s.bumpEtags(u.ID, parentOf(rel))
	return fi, created, nil
}

type checksumVerifier struct {
	h    hash.Hash
	want string
}

func (c *checksumVerifier) matches() bool {
	return strings.EqualFold(hex.EncodeToString(c.h.Sum(nil)), c.want)
}

// newChecksum parses an OC-Checksum header ("SHA1:<hex>", also MD5, SHA256
// and Adler32). Known algorithms are verified; the value is stored either way.
func newChecksum(header string) (*checksumVerifier, string) {
	header = strings.TrimSpace(header)
	algo, sum, ok := strings.Cut(header, ":")
	if !ok || sum == "" {
		return nil, ""
	}
	var h hash.Hash
	switch strings.ToUpper(algo) {
	case "SHA1":
		h = sha1.New()
	case "MD5":
		h = md5.New()
	case "SHA256":
		h = sha256.New()
	case "ADLER32":
		h = adler32.New()
	default:
		return nil, header
	}
	return &checksumVerifier{h: h, want: sum}, strings.ToUpper(algo) + ":" + strings.ToLower(sum)
}

func (s *Server) makeDir(u *User, rel string) (*fileInfo, error) {
	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	if err := os.Mkdir(s.absPath(u, rel), 0o750); err != nil {
		return nil, err
	}
	st, err := os.Stat(s.absPath(u, rel))
	if err != nil {
		return nil, err
	}
	fi, err := s.dbUpsert(u.ID, rel, true, 0, st.ModTime().Unix())
	if err != nil {
		return nil, err
	}
	s.bumpEtags(u.ID, parentOf(rel))
	return fi, nil
}

// ensureDirs creates rel and any missing parents.
func (s *Server) ensureDirs(u *User, rel string) error {
	if rel == "" {
		return nil
	}
	if err := s.ensureDirs(u, parentOf(rel)); err != nil {
		return err
	}
	fi, err := s.statSync(u, rel)
	if err != nil {
		return err
	}
	if fi != nil {
		if !fi.IsDir {
			return errors.New("not a directory: " + rel)
		}
		return nil
	}
	_, err = s.makeDir(u, rel)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	return err
}

func (s *Server) deletePath(u *User, rel string) error {
	var ev *Event
	if fi, err := s.dbGetFile(u.ID, rel); err == nil && fi != nil {
		ev = &Event{Topic: EventFileDeleted, UserID: u.ID, FileID: fi.ID, Path: rel, IsDir: fi.IsDir, Source: SourceAPI}
	}
	err := s.deletePathNoEvent(u, rel)
	if err == nil && ev != nil {
		s.events.Publish(*ev)
	}
	return err
}

func (s *Server) deletePathNoEvent(u *User, rel string) error {
	s.fsMu.Lock()
	recipients := s.recipientsUnder(u.ID, rel)
	ids, err := func() ([]int64, error) {
		defer s.fsMu.Unlock()
		defer func() {
			for _, r := range recipients {
				s.bumpEtags(r[0].(int64), parentOf(r[1].(string)))
			}
		}()
		if err := os.RemoveAll(s.absPath(u, rel)); err != nil {
			return nil, err
		}
		ids, err := s.dbDeleteTree(u.ID, rel)
		if err != nil {
			return nil, err
		}
		return ids, s.bumpEtags(u.ID, parentOf(rel))
	}()
	for _, id := range ids {
		s.removePreviews(u, id)
	}
	s.dropVersions(u, ids)
	return err
}

// movePath renames from to to. The destination must not exist.
func (s *Server) movePath(u *User, from, to string) error {
	if err := s.movePathNoEvent(u, from, to); err != nil {
		return err
	}
	if fi, err := s.dbGetFile(u.ID, to); err == nil && fi != nil {
		s.events.Publish(Event{Topic: EventFileMoved, UserID: u.ID, FileID: fi.ID, Path: to, OldPath: from, IsDir: fi.IsDir, Source: SourceAPI})
	}
	return nil
}

func (s *Server) movePathNoEvent(u *User, from, to string) error {
	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	if err := os.Rename(s.absPath(u, from), s.absPath(u, to)); err != nil {
		return err
	}
	if err := s.dbMove(u.ID, from, to); err != nil {
		return err
	}
	s.bumpEtags(u.ID, parentOf(from))
	return s.bumpEtags(u.ID, parentOf(to))
}

// copyPath recursively copies from (in src's storage) to to (in dst's
// storage). The destination must not exist.
func (s *Server) copyPath(srcU *User, from string, dstU *User, to string) error {
	src, dst := s.absPath(srcU, from), s.absPath(dstU, to)
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		r, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, r)
		if d.IsDir() {
			return os.Mkdir(target, 0o750)
		}
		if strings.HasPrefix(d.Name(), tmpPrefix) {
			return nil
		}
		return copyFile(p, target)
	})
	if err != nil {
		os.RemoveAll(dst)
		return err
	}
	return s.scanTree(dstU, to)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chtimes(dst, st.ModTime(), st.ModTime())
}

func (s *Server) setMtime(u *User, rel string, mtime int64) (*fileInfo, error) {
	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	t := time.Unix(mtime, 0)
	if err := os.Chtimes(s.absPath(u, rel), t, t); err != nil {
		return nil, err
	}
	if _, err := s.db.Exec(`UPDATE files SET mtime=?, etag=? WHERE user_id=? AND path=?`, mtime, newEtag(), u.ID, rel); err != nil {
		return nil, err
	}
	s.bumpEtags(u.ID, parentOf(rel))
	return s.dbGetFile(u.ID, rel)
}
