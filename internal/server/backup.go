package server

// Backups (Administration → Backup, `talanor backup`, `talanor restore`).
//
// A backup is a folder talanor-YYYYMMDD-HHMMSS in the backup folder with a
// consistent copy of the database (VACUUM INTO), every other file of the
// data folder, and BACKUP.json. Files that did not change since the
// previous backup are hard links to it (like rsync --link-dest), so every
// backup is complete on its own but only changed files take space. A
// backup is written to .partial-<name>, checked (the database's integrity
// check) and only then renamed; the oldest are removed beyond the number
// to keep.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const backupPrefix = "talanor-"

// legacyBackupPrefix names backups made before the rename to Talanor; they
// are listed, pruned and used as the base for hard links like new ones.
const legacyBackupPrefix = "gonext-"

// backupStamp returns the time part of a backup folder name (sortable).
func backupStamp(name string) (string, bool) {
	for _, p := range []string{backupPrefix, legacyBackupPrefix} {
		if strings.HasPrefix(name, p) {
			return name[len(p):], true
		}
	}
	return "", false
}

// backupDB returns the database file of a backup folder: talanor.db, or
// gonext.db in backups made before the rename.
func backupDB(dir string) string {
	if _, err := os.Stat(filepath.Join(dir, legacyDBFile)); err == nil {
		if _, err := os.Stat(filepath.Join(dir, dbFile)); err != nil {
			return legacyDBFile
		}
	}
	return dbFile
}

// BackupInfo describes one backup (BACKUP.json).
type BackupInfo struct {
	Name     string `json:"name"`
	Created  int64  `json:"created"`
	Server   string `json:"server"`
	Files    int    `json:"files"`
	Bytes    int64  `json:"bytes"`  // size of all files
	Copied   int64  `json:"copied"` // bytes written (the rest are links to the previous backup)
	Users    int    `json:"users"`
	Duration string `json:"duration"`
}

// backupStatus is the outcome of the last run, kept in the config table.
type backupStatus struct {
	Time    int64       `json:"time"`
	OK      bool        `json:"ok"`
	Error   string      `json:"error,omitempty"`
	Last    *BackupInfo `json:"last,omitempty"`
	Success int64       `json:"success,omitempty"` // time of the last successful backup
}

type backupState struct {
	runMu   sync.Mutex // guards running
	running bool
}

func (s *Server) backupSettings() {
	s.addSettingsSection(SettingsSection{ID: "backup", Title: "Backup", Order: 18,
		Description: "Regular copies of everything: the database, all files, mail and settings. Each backup is complete on its own; files that did not change are hard links to the previous backup, so they take no extra space.",
		Fields: []SettingField{
			{Key: "dir", Label: "Backup folder", Placeholder: "/mnt/backup/talanor",
				Help:     "Absolute path of a folder on another disk (a USB disk, a NAS mount). Empty turns backups off. Copy it somewhere else from time to time, too: a backup on the same machine does not help against fire or theft.",
				Validate: s.validBackupDir},
			{Key: "interval", Label: "How often", Type: SettingDuration, Default: "24h",
				Help: "Time between backups, e.g. 24h or 6h. 0 means only when started by hand."},
			{Key: "keep", Label: "Backups to keep", Type: SettingNumber, Default: "14",
				Help: "The oldest are removed when there are more.",
				Validate: func(v string) error {
					if n, err := strconv.Atoi(v); err != nil || n < 1 || n > 1000 {
						return errors.New("enter a number from 1 to 1000")
					}
					return nil
				}},
		},
		Extra:  s.backupAdminExtra,
		Action: s.backupAdminAction,
	})
}

func (s *Server) validBackupDir(v string) error {
	if v == "" {
		return nil
	}
	if !filepath.IsAbs(v) {
		return errors.New("enter an absolute path (starting with /)")
	}
	data, _ := filepath.Abs(s.cfg.DataDir)
	clean := filepath.Clean(v)
	if clean == data || strings.HasPrefix(clean, data+string(filepath.Separator)) {
		return errors.New("the backup folder must be outside the data folder")
	}
	return nil
}

func (s *Server) backupDir() string { return s.Setting("backup.dir") }

func (s *Server) backupStatus() backupStatus {
	var st backupStatus
	var v string
	if s.db.QueryRow(`SELECT value FROM config WHERE key='backup:status'`).Scan(&v) == nil {
		json.Unmarshal([]byte(v), &st)
	}
	return st
}

func (s *Server) saveBackupStatus(st backupStatus) {
	b, _ := json.Marshal(st)
	s.db.Exec(`INSERT INTO config(key, value) VALUES('backup:status', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(b))
}

// backupLoop starts the scheduled backups until ctx ends.
func (s *Server) backupLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if s.backupDue(time.Now()) {
			s.Backup(ctx)
		}
	}
}

func (s *Server) backupDue(now time.Time) bool {
	if s.backupDir() == "" {
		return false
	}
	iv, err := parseSettingDuration(s.Setting("backup.interval"))
	if err != nil || iv <= 0 {
		return false
	}
	st := s.backupStatus()
	if !st.OK && st.Time != 0 {
		// After a failure try again after an hour, not at every tick.
		return now.Unix()-st.Time >= 3600
	}
	return now.Unix()-st.Success >= int64(iv.Seconds())
}

func parseSettingDuration(v string) (time.Duration, error) {
	if v == "" || v == "0" {
		return 0, nil
	}
	return time.ParseDuration(v)
}

// Backup makes a backup into the configured folder now.
func (s *Server) Backup(ctx context.Context) (*BackupInfo, error) {
	dir := s.backupDir()
	if dir == "" {
		return nil, errors.New("no backup folder is set (Administration → Backup)")
	}
	keep, _ := strconv.Atoi(s.Setting("backup.keep"))
	return s.BackupTo(ctx, dir, keep)
}

// BackupTo makes a backup into dest and keeps the newest keep backups
// there (all when keep < 1).
func (s *Server) BackupTo(ctx context.Context, dest string, keep int) (*BackupInfo, error) {
	s.backup.runMu.Lock()
	if s.backup.running {
		s.backup.runMu.Unlock()
		return nil, errors.New("a backup is already running")
	}
	s.backup.running = true
	s.backup.runMu.Unlock()
	defer func() {
		s.backup.runMu.Lock()
		s.backup.running = false
		s.backup.runMu.Unlock()
	}()
	start := time.Now()
	info, err := s.backupTo(ctx, dest, keep)
	st := s.backupStatus()
	st.Time, st.OK, st.Error = start.Unix(), err == nil, ""
	if err != nil {
		st.Error = err.Error()
		s.log.Printf("backup: %v", err)
	} else {
		st.Last, st.Success = info, start.Unix()
		s.log.Printf("backup %s: %d files, %s, %s written in %s", info.Name, info.Files, humanSize(info.Bytes), humanSize(info.Copied), info.Duration)
	}
	s.saveBackupStatus(st)
	return info, err
}

func (s *Server) backupRunning() bool {
	s.backup.runMu.Lock()
	defer s.backup.runMu.Unlock()
	return s.backup.running
}

func (s *Server) backupTo(ctx context.Context, dest string, keep int) (*BackupInfo, error) {
	start := time.Now()
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return nil, err
	}
	name := backupPrefix + start.UTC().Format("20060102-150405")
	if _, err := os.Stat(filepath.Join(dest, name)); err == nil {
		return nil, errors.New("a backup was just made; try again in a second")
	}
	prev := ""
	if list, _ := ListBackups(dest); len(list) > 0 {
		prev = filepath.Join(dest, list[len(list)-1].Name)
	}
	// Leftovers of interrupted runs.
	if entries, err := os.ReadDir(dest); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".partial-") {
				os.RemoveAll(filepath.Join(dest, e.Name()))
			}
		}
	}
	tmp := filepath.Join(dest, ".partial-"+name)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			os.RemoveAll(tmp)
		}
	}()
	info := &BackupInfo{Name: name, Created: start.Unix(), Server: s.name()}

	// The database: a consistent copy while the server keeps running.
	dbCopy := filepath.Join(tmp, dbFile)
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, dbCopy); err != nil {
		return nil, fmt.Errorf("copying the database: %w", err)
	}
	os.Chmod(dbCopy, 0o600)

	// Everything else in the data folder.
	data, err := filepath.Abs(s.cfg.DataDir)
	if err != nil {
		return nil, err
	}
	destAbs, _ := filepath.Abs(dest)
	err = filepath.WalkDir(data, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) { // removed while walking
				return nil
			}
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, _ := filepath.Rel(data, p)
		if rel == "." {
			return nil
		}
		if p == destAbs || d.IsDir() && rel == "cache" {
			return filepath.SkipDir // the backup itself, caches
		}
		// Caches and unfinished uploads: made again / restarted by the clients.
		if d.IsDir() {
			if parts := strings.Split(rel, string(filepath.Separator)); len(parts) == 3 && parts[0] == "users" && (parts[2] == "previews" || parts[2] == "uploads") {
				return filepath.SkipDir
			}
		}
		if !d.IsDir() && (strings.HasPrefix(rel, dbFile) || strings.HasPrefix(rel, legacyDBFile)) && !strings.Contains(rel, string(filepath.Separator)) {
			return nil // copied above
		}
		target := filepath.Join(tmp, rel)
		fi, err := d.Info()
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(target, fi.Mode().Perm()|0o700)
		case !fi.Mode().IsRegular():
			return nil // sockets, links
		}
		info.Files++
		info.Bytes += fi.Size()
		if prev != "" {
			if pf, err := os.Stat(filepath.Join(prev, rel)); err == nil && pf.Mode().IsRegular() &&
				pf.Size() == fi.Size() && pf.ModTime().Equal(fi.ModTime()) {
				if os.Link(filepath.Join(prev, rel), target) == nil {
					return nil
				}
			}
		}
		n, err := copyFileTo(p, target, fi)
		if os.IsNotExist(err) { // removed while walking
			info.Files--
			info.Bytes -= fi.Size()
			return nil
		}
		info.Copied += n
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("copying files: %w", err)
	}

	// Check the copy before it counts.
	users, err := verifyBackupDB(dbCopy)
	if err != nil {
		return nil, err
	}
	info.Users = users
	info.Duration = time.Since(start).Round(time.Second).String()
	b, _ := json.MarshalIndent(info, "", "  ")
	if err := os.WriteFile(filepath.Join(tmp, "BACKUP.json"), b, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, filepath.Join(dest, name)); err != nil {
		return nil, err
	}
	ok = true
	if keep > 0 {
		if list, err := ListBackups(dest); err == nil && len(list) > keep {
			for _, old := range list[:len(list)-keep] {
				os.RemoveAll(filepath.Join(dest, old.Name))
			}
		}
	}
	return info, nil
}

func copyFileTo(src, dst string, fi fs.FileInfo) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode().Perm())
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return n, err
	}
	return n, os.Chtimes(dst, fi.ModTime(), fi.ModTime())
}

// verifyBackupDB runs SQLite's integrity check on a copied database and
// returns the number of accounts in it.
func verifyBackupDB(path string) (int, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var res string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&res); err != nil {
		return 0, fmt.Errorf("checking the database copy: %w", err)
	}
	if res != "ok" {
		return 0, fmt.Errorf("the database copy is damaged: %s", res)
	}
	var users int
	if err := db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&users); err != nil {
		return 0, fmt.Errorf("the database copy has no accounts table: %w", err)
	}
	return users, nil
}

// ListBackups returns the completed backups in dir, oldest first.
func ListBackups(dir string) ([]BackupInfo, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []BackupInfo
	for _, e := range entries {
		if _, ok := backupStamp(e.Name()); !e.IsDir() || !ok {
			continue
		}
		info := BackupInfo{Name: e.Name()}
		if b, err := os.ReadFile(filepath.Join(dir, e.Name(), "BACKUP.json")); err == nil {
			json.Unmarshal(b, &info)
			info.Name = e.Name()
		} else {
			continue // not finished or not ours
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		a, _ := backupStamp(out[i].Name)
		b, _ := backupStamp(out[j].Name)
		return a < b
	})
	return out, nil
}

// VerifyBackup checks a backup folder: its description, the database's
// integrity, and that the files it lists are there.
func VerifyBackup(dir string) (*BackupInfo, error) {
	b, err := os.ReadFile(filepath.Join(dir, "BACKUP.json"))
	if err != nil {
		return nil, fmt.Errorf("not a complete backup (no BACKUP.json): %w", err)
	}
	var info BackupInfo
	if err := json.Unmarshal(b, &info); err != nil {
		return nil, fmt.Errorf("BACKUP.json: %w", err)
	}
	dbName := backupDB(dir)
	users, err := verifyBackupDB(filepath.Join(dir, dbName))
	if err != nil {
		return nil, err
	}
	if users != info.Users {
		return nil, fmt.Errorf("the database has %d accounts, the backup recorded %d", users, info.Users)
	}
	files, size := 0, int64(0)
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() || rel == "BACKUP.json" || rel == dbName {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if fi.Mode().IsRegular() {
			files++
			size += fi.Size()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if files != info.Files || size != info.Bytes {
		return nil, fmt.Errorf("the backup should have %d files (%s) but has %d (%s)", info.Files, humanSize(info.Bytes), files, humanSize(size))
	}
	return &info, nil
}

// RestoreBackup copies a backup into an empty data folder.
func RestoreBackup(src, dataDir string) (*BackupInfo, error) {
	info, err := VerifyBackup(src)
	if err != nil {
		return nil, err
	}
	if entries, err := os.ReadDir(dataDir); err == nil && len(entries) > 0 {
		return nil, fmt.Errorf("%s is not empty; restore into a new folder and point talanor serve -data at it", dataDir)
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, err
	}
	err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if rel == "." || rel == "BACKUP.json" {
			return nil
		}
		target := filepath.Join(dataDir, rel)
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(target, fi.Mode().Perm()|0o700)
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		_, err = copyFileTo(p, target, fi)
		return err
	})
	if err != nil {
		return nil, err
	}
	return info, nil
}

// backupProblem is the overview checklist's warning ("" when fine).
func (s *Server) backupProblem(now time.Time) string {
	if s.backupDir() == "" {
		return "Backups are off: set a backup folder"
	}
	st := s.backupStatus()
	if st.Time != 0 && !st.OK {
		return "The last backup failed: " + st.Error
	}
	iv, _ := parseSettingDuration(s.Setting("backup.interval"))
	if st.Success == 0 {
		if iv > 0 {
			return "" // the first one comes soon
		}
		return "No backup made yet"
	}
	if iv > 0 && now.Unix()-st.Success > int64(2*iv.Seconds())+3600 {
		return "The last backup is from " + time.Unix(st.Success, 0).Format("2 Jan 2006 15:04")
	}
	return ""
}

var backupExtraTmpl = template.Must(template.New("b").Parse(`
<div class="card"><h2>Backups</h2>
{{if .Running}}<p><b>A backup is running…</b> Reload the page to see when it is done.</p>{{end}}
{{with .Status}}{{if .Time}}<p>{{if .OK}}<span class="ok">✓</span> Last backup {{call $.When .Time}}{{with .Last}}: {{.Files}} files, {{call $.Size .Bytes}} ({{call $.Size .Copied}} new), {{.Duration}}{{end}}.{{else}}<span class="todo">!</span> The backup {{call $.When .Time}} failed: {{.Error}}{{end}}</p>{{end}}{{end}}
{{if .Dir}}<form method="post"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="run"><button class="btn small"{{if .Running}} disabled{{end}}>Back up now</button></form>
{{if .List}}<table style="margin-top:12px"><tr><td><b>Backup</b></td><td class="r"><b>Files</b></td><td class="r"><b>Size</b></td><td class="r"><b>New data</b></td></tr>
{{range .List}}<tr><td class="n"><code>{{.Name}}</code></td><td class="r">{{.Files}}</td><td class="r">{{call $.Size .Bytes}}</td><td class="r">{{call $.Size .Copied}}</td></tr>{{end}}</table>{{end}}
{{if .ListErr}}<p class="muted">{{.ListErr}}</p>{{end}}{{else}}<p class="muted">Set a backup folder above to turn backups on.</p>{{end}}
<h3 style="margin-top:18px;font-size:15px">Restoring</h3>
<p class="muted">Stop the server, then restore a backup into a new, empty folder and start the server with it (it finds changed files by itself):</p>
<pre style="white-space:pre-wrap;font-size:13px;background:var(--bg);padding:8px 10px;border-radius:8px">talanor backup verify {{if .Dir}}{{.Dir}}/{{end}}talanor-YYYYMMDD-HHMMSS
talanor restore -from {{if .Dir}}{{.Dir}}/{{end}}talanor-YYYYMMDD-HHMMSS -data /path/to/new-data
talanor serve -data /path/to/new-data …</pre>
</div>`))

func (s *Server) backupAdminExtra(r *http.Request, sess *Session) template.HTML {
	data := struct {
		CSRF, Dir, ListErr string
		Running            bool
		Status             backupStatus
		List               []BackupInfo
		When               func(int64) string
		Size               func(int64) string
	}{CSRF: sess.CSRF, Dir: s.backupDir(), Running: s.backupRunning(), Status: s.backupStatus(),
		When: func(t int64) string { return "on " + time.Unix(t, 0).Format("2 Jan 2006 at 15:04") },
		Size: humanSize}
	if data.Dir != "" {
		list, err := ListBackups(data.Dir)
		if err != nil && !os.IsNotExist(err) {
			data.ListErr = err.Error()
		}
		for i := len(list) - 1; i >= 0; i-- {
			data.List = append(data.List, list[i])
		}
	}
	var b strings.Builder
	if err := backupExtraTmpl.Execute(&b, data); err != nil {
		return template.HTML(template.HTMLEscapeString(err.Error()))
	}
	return template.HTML(b.String())
}

func (s *Server) backupAdminAction(r *http.Request, sess *Session, action string) (string, error) {
	if action != "run" {
		return "", errors.New("unknown action")
	}
	if s.backupDir() == "" {
		return "", errors.New("set a backup folder first")
	}
	if s.backupRunning() {
		return "", errors.New("a backup is already running")
	}
	go s.Backup(context.Background())
	return "The backup was started.", nil
}
