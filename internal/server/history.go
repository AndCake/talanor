package server

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Trash bin and file versions.
//
// Deleting a file or folder moves it to data/users/<name>/trash/<id>; its
// file rows go to trash_files so that a restore brings back the same file
// ids (and with them shares-free metadata and the versions). Overwriting a
// file keeps the old content as a version in
// data/users/<name>/versions/<file id>/<version id> (a hard link when the
// file system allows it). Versions are thinned out like Nextcloud does
// (more of them for recent changes), both expire after the configured
// number of days, and together with the files they never take more than
// the user's quota: the oldest go first when space is needed. They are not
// shown as used space.

var errTrashNotFound = errors.New("not in the trash")

func (s *Server) trashDir(u *User) string    { return filepath.Join(s.userDir(u), "trash") }
func (s *Server) versionsDir(u *User) string { return filepath.Join(s.userDir(u), "versions") }

func (s *Server) trashItemPath(u *User, id int64) string {
	return filepath.Join(s.trashDir(u), strconv.FormatInt(id, 10))
}

func (s *Server) versionPath(u *User, fileID, id int64) string {
	return filepath.Join(s.versionsDir(u), strconv.FormatInt(fileID, 10), strconv.FormatInt(id, 10))
}

// trashDays is how long deleted items are kept; 0 deletes them right away.
func (s *Server) trashDays() int { return s.settingDays("files.trash_days", 30) }

// versionDays is how long old versions are kept; 0 keeps none.
func (s *Server) versionDays() int { return s.settingDays("files.version_days", 365) }

func (s *Server) settingDays(key string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s.Setting(key)))
	if err != nil || n < 0 {
		return def
	}
	return n
}

// --- trash ---

type trashItem struct {
	ID        int64
	UserID    int64
	Name      string
	Location  string // original parent folder in the owner's storage
	IsDir     bool
	Size      int64
	Mtime     int64
	Mime      string
	Deleted   int64
	DeletedBy int64
	FileID    int64 // id the item had (and gets back when restored)
}

// OriginalPath is where the item was, relative to the owner's files.
func (t *trashItem) OriginalPath() string { return joinRel(t.Location, t.Name) }

const trashCols = `t.id, t.user_id, t.name, t.location, t.is_dir, t.size, t.mtime, t.mimetype, t.deleted, t.deleted_by,
	COALESCE((SELECT file_id FROM trash_files f WHERE f.trash_id=t.id AND f.rel=''), 0)`

func scanTrash(row interface{ Scan(...any) error }) (*trashItem, error) {
	t := &trashItem{}
	err := row.Scan(&t.ID, &t.UserID, &t.Name, &t.Location, &t.IsDir, &t.Size, &t.Mtime, &t.Mime, &t.Deleted, &t.DeletedBy, &t.FileID)
	return t, err
}

// trashList returns u's deleted items, newest first.
func (s *Server) trashList(u *User) ([]*trashItem, error) {
	rows, err := s.db.Query(`SELECT `+trashCols+` FROM trash t WHERE t.user_id=? ORDER BY t.deleted DESC, t.id DESC`, u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*trashItem
	for rows.Next() {
		t, err := scanTrash(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Server) trashGet(u *User, id int64) (*trashItem, error) {
	t, err := scanTrash(s.db.QueryRow(`SELECT `+trashCols+` FROM trash t WHERE t.user_id=? AND t.id=?`, u.ID, id))
	if err == sql.ErrNoRows {
		return nil, errTrashNotFound
	}
	return t, err
}

// trashPath moves rel (a file or folder in u's storage) to u's trash. by is
// the user who deleted it (0 for public link visitors). Without a trash
// (setting 0 days) the item is deleted right away.
func (s *Server) trashPath(u *User, rel string, by int64) error {
	if rel == "" || s.trashDays() == 0 {
		return s.deletePath(u, rel)
	}
	fi, err := s.statSync(u, rel)
	if err != nil {
		return err
	}
	if fi == nil {
		return s.deletePath(u, rel)
	}
	ids, err := s.trashPathNoEvent(u, rel, by)
	if err != nil {
		return err
	}
	for _, id := range ids {
		s.removePreviews(u, id)
	}
	s.events.Publish(Event{Topic: EventFileDeleted, UserID: u.ID, FileID: fi.ID, Path: rel, IsDir: fi.IsDir, Source: SourceAPI})
	s.trimHistory(u)
	return nil
}

func (s *Server) trashPathNoEvent(u *User, rel string, by int64) ([]int64, error) {
	s.fsMu.Lock()
	recipients := s.recipientsUnder(u.ID, rel)
	defer s.fsMu.Unlock()
	defer func() {
		for _, r := range recipients {
			s.bumpEtags(r[0].(int64), parentOf(r[1].(string)))
		}
	}()
	item, err := s.dbGetFile(u.ID, rel)
	if err != nil {
		return nil, err
	}
	if item == nil {
		return nil, fs.ErrNotExist
	}
	cond, args := descendantsWhere(rel)
	all, err := collectFiles(s.db.Query(`SELECT `+fileCols+` FROM files WHERE user_id=? AND (path=? OR (`+cond+`))`,
		append([]any{u.ID, rel}, args...)...))
	if err != nil {
		return nil, err
	}
	size := item.Size
	if item.IsDir {
		size = 0
		for _, f := range all {
			if !f.IsDir {
				size += f.Size
			}
		}
	}
	if err := os.MkdirAll(s.trashDir(u), 0o750); err != nil {
		return nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO trash(user_id, name, location, is_dir, size, mtime, mimetype, deleted, deleted_by)
		VALUES(?,?,?,?,?,?,?,?,?)`, u.ID, item.Name, parentDir(rel), item.IsDir, size, item.Mtime, item.Mime, time.Now().Unix(), by)
	if err != nil {
		return nil, err
	}
	tid, _ := res.LastInsertId()
	ids := make([]int64, 0, len(all))
	for _, f := range all {
		sub := ""
		if f.Path != rel {
			sub = strings.TrimPrefix(f.Path, rel+"/")
		}
		if _, err := tx.Exec(`INSERT INTO trash_files(trash_id, rel, file_id, is_dir, size, mtime, ctime, upload_time, checksum)
			VALUES(?,?,?,?,?,?,?,?,?)`, tid, sub, f.ID, f.IsDir, f.Size, f.Mtime, f.Ctime, f.UploadTime, f.Checksum); err != nil {
			return nil, err
		}
		ids = append(ids, f.ID)
	}
	if _, err := tx.Exec(`DELETE FROM files WHERE user_id=? AND (path=? OR (`+cond+`))`, append([]any{u.ID, rel}, args...)...); err != nil {
		return nil, err
	}
	if err := os.Rename(s.absPath(u, rel), s.trashItemPath(u, tid)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		os.Rename(s.trashItemPath(u, tid), s.absPath(u, rel))
		return nil, err
	}
	return ids, s.bumpEtags(u.ID, parentOf(rel))
}

// restoreTrash puts a deleted item back where it was (recreating missing
// folders) and returns its new path. When the name is taken there, the
// restored item is called "name (restored).ext".
func (s *Server) restoreTrash(u *User, id int64) (string, error) {
	item, err := s.trashGet(u, id)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(s.trashItemPath(u, id)); err != nil {
		s.purgeTrash(u, id)
		return "", errTrashNotFound
	}
	loc := item.Location
	if err := s.ensureDirs(u, loc); err != nil {
		loc = "" // e.g. a file now has the folder's name: restore to the top
	}
	dest, err := s.freeRestoreName(u, loc, item.Name)
	if err != nil {
		return "", err
	}
	if err := s.restoreTrashLocked(u, item, dest); err != nil {
		return "", err
	}
	if err := s.scanTree(u, dest); err != nil {
		return dest, err
	}
	cond, args := descendantsWhere(dest)
	restored, _ := collectFiles(s.db.Query(`SELECT `+fileCols+` FROM files WHERE user_id=? AND is_dir=0 AND (path=? OR (`+cond+`))`,
		append([]any{u.ID, dest}, args...)...))
	for _, f := range restored {
		s.events.Publish(Event{Topic: EventFileWritten, UserID: u.ID, FileID: f.ID, Path: f.Path, Source: SourceAPI})
	}
	return dest, nil
}

func (s *Server) restoreTrashLocked(u *User, item *trashItem, dest string) error {
	s.fsMu.Lock()
	defer s.fsMu.Unlock()
	if _, err := os.Lstat(s.absPath(u, dest)); err == nil {
		return fs.ErrExist
	}
	rows, err := s.db.Query(`SELECT rel, file_id, is_dir, size, mtime, ctime, upload_time, checksum FROM trash_files WHERE trash_id=?`, item.ID)
	if err != nil {
		return err
	}
	type entry struct {
		rel                           string
		id, size, mtime, ctime, uptim int64
		isDir                         bool
		checksum                      string
	}
	var entries []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.rel, &e.id, &e.isDir, &e.size, &e.mtime, &e.ctime, &e.uptim, &e.checksum); err != nil {
			rows.Close()
			return err
		}
		entries = append(entries, e)
	}
	rows.Close()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, e := range entries {
		p := joinRel(dest, e.rel)
		// OR IGNORE: a row for the path (or id) appearing meanwhile wins; the
		// scan below reconciles it with the disk.
		if _, err := tx.Exec(`INSERT OR IGNORE INTO files(id, user_id, path, parent, name, is_dir, size, mtime, etag, mimetype, ctime, upload_time, checksum)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, e.id, u.ID, p, parentOf(p), baseName(p), e.isDir, e.size, e.mtime, newEtag(),
			mimeFor(baseName(p), e.isDir), e.ctime, e.uptim, e.checksum); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM trash WHERE id=?`, item.ID); err != nil {
		return err
	}
	if err := os.Rename(s.trashItemPath(u, item.ID), s.absPath(u, dest)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		os.Rename(s.absPath(u, dest), s.trashItemPath(u, item.ID))
		return err
	}
	return s.bumpEtags(u.ID, parentOf(dest))
}

// freeRestoreName returns dir/name, or dir/"name (restored).ext" (then
// " (restored 2)", …) when something with that name exists.
func (s *Server) freeRestoreName(u *User, dir, name string) (string, error) {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if base == "" {
		base, ext = name, ""
	}
	for i := 0; i < 1000; i++ {
		cand := name
		switch {
		case i == 1:
			cand = base + " (restored)" + ext
		case i > 1:
			cand = fmt.Sprintf("%s (restored %d)%s", base, i, ext)
		}
		p := joinRel(dir, cand)
		fi, err := s.statSync(u, p)
		if err != nil {
			return "", err
		}
		if fi == nil {
			return p, nil
		}
	}
	return "", fs.ErrExist
}

// purgeTrash deletes a trashed item for good, with the versions of its files.
func (s *Server) purgeTrash(u *User, id int64) error {
	var ids []int64
	rows, err := s.db.Query(`SELECT file_id FROM trash_files WHERE trash_id=? AND is_dir=0`, id)
	if err != nil {
		return err
	}
	for rows.Next() {
		var fid int64
		rows.Scan(&fid)
		ids = append(ids, fid)
	}
	rows.Close()
	res, err := s.db.Exec(`DELETE FROM trash WHERE user_id=? AND id=?`, u.ID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errTrashNotFound
	}
	if err := os.RemoveAll(s.trashItemPath(u, id)); err != nil {
		return err
	}
	s.dropVersions(u, ids)
	return nil
}

// emptyTrash purges all of u's deleted items.
func (s *Server) emptyTrash(u *User) error {
	items, err := s.trashList(u)
	if err != nil {
		return err
	}
	for _, t := range items {
		if err := s.purgeTrash(u, t.ID); err != nil && !errors.Is(err, errTrashNotFound) {
			return err
		}
	}
	return nil
}

// trashChild resolves sub (a path inside a trashed folder) on disk.
func (s *Server) trashChild(u *User, item *trashItem, sub string) (string, os.FileInfo, error) {
	sub, ok := cleanRel(sub)
	if !ok {
		return "", nil, fs.ErrNotExist
	}
	p := filepath.Join(s.trashItemPath(u, item.ID), filepath.FromSlash(sub))
	st, err := os.Stat(p)
	return p, st, err
}

// --- versions ---

type fileVersion struct {
	ID      int64
	FileID  int64
	Mtime   int64 // when this content was written
	Size    int64
	Created int64 // when it was replaced
}

// keepVersion saves the current content of the file at rel (row fi) as a
// version before it is replaced, and returns its id (0 when none was kept).
// The version is a hard link to the old content, so the caller must replace
// the file by a rename, or drop the version when that fails. Called with
// fsMu held.
func (s *Server) keepVersion(u *User, fi *fileInfo, abs string) int64 {
	if fi == nil || fi.IsDir || s.versionDays() == 0 {
		return 0
	}
	st, err := os.Stat(abs)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		return 0
	}
	mtime := st.ModTime().Unix()
	// A version with the same time is the same content (or a second save
	// within one second): keep only the newer one.
	var old []int64
	if rows, err := s.db.Query(`SELECT id FROM file_versions WHERE file_id=? AND mtime=?`, fi.ID, mtime); err == nil {
		for rows.Next() {
			var id int64
			rows.Scan(&id)
			old = append(old, id)
		}
		rows.Close()
	}
	for _, id := range old {
		s.dropVersion(u, fi.ID, id)
	}
	if err := os.MkdirAll(filepath.Dir(s.versionPath(u, fi.ID, 0)), 0o750); err != nil {
		s.log.Printf("versions of %s: %v", fi.Path, err)
		return 0
	}
	res, err := s.db.Exec(`INSERT INTO file_versions(user_id, file_id, mtime, size, created) VALUES(?,?,?,?,?)`,
		u.ID, fi.ID, mtime, st.Size(), time.Now().Unix())
	if err != nil {
		s.log.Printf("versions of %s: %v", fi.Path, err)
		return 0
	}
	id, _ := res.LastInsertId()
	dst := s.versionPath(u, fi.ID, id)
	// The file is replaced by a rename, so a hard link keeps the old content
	// without copying it.
	if err := os.Link(abs, dst); err != nil {
		err = copyFile(abs, dst)
		if err != nil {
			os.Remove(dst)
			s.db.Exec(`DELETE FROM file_versions WHERE id=?`, id)
			s.log.Printf("versions of %s: %v", fi.Path, err)
			return 0
		}
	}
	return id
}

func (s *Server) listVersions(fileID int64) ([]*fileVersion, error) {
	rows, err := s.db.Query(`SELECT id, file_id, mtime, size, created FROM file_versions WHERE file_id=? ORDER BY mtime DESC, id DESC`, fileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*fileVersion
	for rows.Next() {
		v := &fileVersion{}
		if err := rows.Scan(&v.ID, &v.FileID, &v.Mtime, &v.Size, &v.Created); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// versionByMtime finds the version of a file by its time (the name used
// in the versions DAV collection).
func (s *Server) versionByMtime(fileID, mtime int64) (*fileVersion, error) {
	v := &fileVersion{}
	err := s.db.QueryRow(`SELECT id, file_id, mtime, size, created FROM file_versions WHERE file_id=? AND mtime=? ORDER BY id DESC LIMIT 1`,
		fileID, mtime).Scan(&v.ID, &v.FileID, &v.Mtime, &v.Size, &v.Created)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return v, err
}

func (s *Server) versionByID(fileID, id int64) (*fileVersion, error) {
	v := &fileVersion{}
	err := s.db.QueryRow(`SELECT id, file_id, mtime, size, created FROM file_versions WHERE file_id=? AND id=?`,
		fileID, id).Scan(&v.ID, &v.FileID, &v.Mtime, &v.Size, &v.Created)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return v, err
}

// restoreVersion makes version ver the current content of the file fi in
// owner's storage. The content it replaces becomes a version itself.
func (s *Server) restoreVersion(owner *User, fi *fileInfo, ver *fileVersion) (*fileInfo, error) {
	f, err := os.Open(s.versionPath(owner, fi.ID, ver.ID))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	nfi, _, err := s.storeFile(owner, fi.Path, f, uploadOpts{expected: ver.Size})
	if err != nil {
		return nil, err
	}
	s.dropVersion(owner, fi.ID, ver.ID)
	return nfi, nil
}

func (s *Server) dropVersion(u *User, fileID, id int64) {
	s.db.Exec(`DELETE FROM file_versions WHERE id=?`, id)
	os.Remove(s.versionPath(u, fileID, id))
	os.Remove(filepath.Dir(s.versionPath(u, fileID, id))) // only when empty
}

// dropVersions deletes all versions of the given files.
func (s *Server) dropVersions(u *User, fileIDs []int64) {
	for _, fid := range fileIDs {
		s.db.Exec(`DELETE FROM file_versions WHERE file_id=?`, fid)
		os.RemoveAll(filepath.Join(s.versionsDir(u), strconv.FormatInt(fid, 10)))
	}
}

// versionStep is the smallest distance kept between two versions of the
// given age: every 2 s in the first 10 s, then every 10 s for a minute,
// every minute for an hour, every hour for a day, every day for 30 days
// and every week after that.
func versionStep(age int64) int64 {
	switch {
	case age < 10:
		return 2
	case age < 60:
		return 10
	case age < 3600:
		return 60
	case age < 86400:
		return 3600
	case age < 30*86400:
		return 86400
	}
	return 7 * 86400
}

// expireVersions thins out the versions of one file and removes those
// older than the configured age.
func (s *Server) expireVersions(u *User, fileID int64) {
	vs, err := s.listVersions(fileID)
	if err != nil {
		return
	}
	now := time.Now().Unix()
	maxAge := int64(s.versionDays()) * 86400
	last := int64(-1)
	for _, v := range vs {
		age := now - v.Mtime
		if maxAge == 0 || age > maxAge || (last >= 0 && last-v.Mtime < versionStep(age)) {
			s.dropVersion(u, fileID, v.ID)
			continue
		}
		last = v.Mtime
	}
}

func (s *Server) historyBytes(uid int64) (trash, versions int64) {
	s.db.QueryRow(`SELECT COALESCE(SUM(size),0) FROM trash WHERE user_id=?`, uid).Scan(&trash)
	s.db.QueryRow(`SELECT COALESCE(SUM(size),0) FROM file_versions WHERE user_id=?`, uid).Scan(&versions)
	return
}

// trimHistory keeps files, trash and versions within u's quota together:
// the oldest versions and deleted items go first.
func (s *Server) trimHistory(u *User) {
	if fresh, err := s.userByID(u.ID); err == nil && fresh != nil {
		u = fresh
	}
	if u.Quota < 0 {
		return
	}
	t, v := s.historyBytes(u.ID)
	if t+v == 0 {
		return
	}
	over := s.usedBytes(u.ID) + t + v - u.Quota
	if over <= 0 {
		return
	}
	rows, err := s.db.Query(`SELECT 'v', id, file_id, created AS t, size FROM file_versions WHERE user_id=?
		UNION ALL SELECT 't', id, 0, deleted AS t, size FROM trash WHERE user_id=? ORDER BY t, id`, u.ID, u.ID)
	if err != nil {
		return
	}
	type cand struct {
		kind             string
		id, fileID, size int64
	}
	var cs []cand
	for rows.Next() {
		var c cand
		var ts int64
		rows.Scan(&c.kind, &c.id, &c.fileID, &ts, &c.size)
		cs = append(cs, c)
	}
	rows.Close()
	for _, c := range cs {
		if over <= 0 {
			break
		}
		if c.kind == "v" {
			s.dropVersion(u, c.fileID, c.id)
		} else {
			s.purgeTrash(u, c.id)
		}
		over -= c.size
	}
}

// expireHistory runs hourly: expired trash and versions, versions of files
// that no longer exist, leftovers on disk, and the quota.
func (s *Server) expireHistory(u *User) {
	{
		cutoff := time.Now().Add(-time.Duration(s.trashDays()) * 24 * time.Hour).Unix()
		rows, err := s.db.Query(`SELECT id FROM trash WHERE user_id=? AND deleted <= ?`, u.ID, cutoff)
		if err == nil {
			var ids []int64
			for rows.Next() {
				var id int64
				rows.Scan(&id)
				ids = append(ids, id)
			}
			rows.Close()
			for _, id := range ids {
				if err := s.purgeTrash(u, id); err != nil {
					s.log.Printf("trash of %s: %v", u.Username, err)
				}
			}
		}
	}
	// Versions: thinning and age, and those of files that are gone.
	rows, err := s.db.Query(`SELECT DISTINCT v.file_id,
		EXISTS(SELECT 1 FROM files f WHERE f.id=v.file_id AND f.user_id=v.user_id)
		OR EXISTS(SELECT 1 FROM trash_files tf JOIN trash t ON t.id=tf.trash_id WHERE tf.file_id=v.file_id AND t.user_id=v.user_id)
		FROM file_versions v WHERE v.user_id=?`, u.ID)
	if err == nil {
		var live, gone []int64
		for rows.Next() {
			var id int64
			var ok bool
			rows.Scan(&id, &ok)
			if ok {
				live = append(live, id)
			} else {
				gone = append(gone, id)
			}
		}
		rows.Close()
		s.dropVersions(u, gone)
		for _, id := range live {
			s.expireVersions(u, id)
		}
	}
	s.sweepHistoryDirs(u)
	s.trimHistory(u)
}

// sweepHistoryDirs removes files in the trash and versions folders that the
// database does not know (e.g. after a crash in the middle of a delete).
func (s *Server) sweepHistoryDirs(u *User) {
	s.fsMu.Lock() // trashing renames before its row is committed
	defer s.fsMu.Unlock()
	known := func(q string, args ...any) bool {
		var x int
		return s.db.QueryRow(q, args...).Scan(&x) == nil
	}
	if entries, err := os.ReadDir(s.trashDir(u)); err == nil {
		for _, e := range entries {
			id, err := strconv.ParseInt(e.Name(), 10, 64)
			if err != nil || !known(`SELECT 1 FROM trash WHERE user_id=? AND id=?`, u.ID, id) {
				if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
					os.RemoveAll(filepath.Join(s.trashDir(u), e.Name()))
				}
			}
		}
	}
	dirs, err := os.ReadDir(s.versionsDir(u))
	if err != nil {
		return
	}
	for _, d := range dirs {
		dir := filepath.Join(s.versionsDir(u), d.Name())
		fid, err := strconv.ParseInt(d.Name(), 10, 64)
		if err != nil || !d.IsDir() {
			os.RemoveAll(dir)
			continue
		}
		files, _ := os.ReadDir(dir)
		for _, f := range files {
			id, err := strconv.ParseInt(f.Name(), 10, 64)
			if err != nil || !known(`SELECT 1 FROM file_versions WHERE user_id=? AND file_id=? AND id=?`, u.ID, fid, id) {
				if info, err := f.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
					os.Remove(filepath.Join(dir, f.Name()))
				}
			}
		}
		os.Remove(dir) // only when empty
	}
}
