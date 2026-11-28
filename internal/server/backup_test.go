package server

import (
	"context"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupAndRestore(t *testing.T) {
	e := newEnv(t)
	dav := "/remote.php/dav/files/alice"
	e.expect("MKCOL", dav+"/Docs", "", nil, 201)
	e.expect("PUT", dav+"/Docs/a.txt", "first file", nil, 201)
	e.expect("PUT", dav+"/Docs/b.txt", strings.Repeat("b", 5000), nil, 201)
	dest := t.TempDir()
	ctx := context.Background()

	one, err := e.s.BackupTo(ctx, dest, 2)
	if err != nil {
		t.Fatal(err)
	}
	if one.Users != 1 || one.Files < 2 || one.Copied != one.Bytes {
		t.Fatalf("first backup: %+v", one)
	}
	if _, err := VerifyBackup(filepath.Join(dest, one.Name)); err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join("users", "alice", "files", "Docs", "b.txt")

	// Nothing changed: everything is a link to the first backup.
	time.Sleep(1100 * time.Millisecond) // backups are named by the second
	two, err := e.s.BackupTo(ctx, dest, 2)
	if err != nil {
		t.Fatal(err)
	}
	if two.Copied != 0 || two.Files != one.Files {
		t.Fatalf("second backup copied %d bytes: %+v", two.Copied, two)
	}
	f1, _ := os.Stat(filepath.Join(dest, one.Name, rel))
	f2, _ := os.Stat(filepath.Join(dest, two.Name, rel))
	if !os.SameFile(f1, f2) {
		t.Fatal("unchanged file was copied, not linked")
	}

	// One change: only that file is copied; the oldest backup goes (keep 2).
	e.expect("PUT", dav+"/Docs/a.txt", "second version", nil, 204)
	time.Sleep(1100 * time.Millisecond)
	three, err := e.s.BackupTo(ctx, dest, 2)
	if err != nil {
		t.Fatal(err)
	}
	if three.Copied == 0 || three.Copied >= 5000 {
		t.Fatalf("third backup copied %d bytes", three.Copied)
	}
	list, _ := ListBackups(dest)
	if len(list) != 2 || list[0].Name != two.Name || list[1].Name != three.Name {
		t.Fatalf("kept backups: %+v", list)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, two.Name, "users", "alice", "files", "Docs", "a.txt")); string(got) != "first file" {
		t.Fatalf("older backup changed: %q", got)
	}
	st := e.s.backupStatus()
	if !st.OK || st.Last == nil || st.Last.Name != three.Name || st.Success == 0 {
		t.Fatalf("status: %+v", st)
	}

	// A damaged backup is noticed.
	broken := filepath.Join(dest, two.Name)
	os.Remove(filepath.Join(broken, rel))
	if _, err := VerifyBackup(broken); err == nil || !strings.Contains(err.Error(), "files") {
		t.Fatalf("verify of a damaged backup: %v", err)
	}

	// Restore into a new folder and run a server on it.
	target := filepath.Join(t.TempDir(), "restored")
	if _, err := RestoreBackup(filepath.Join(dest, three.Name), target); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreBackup(filepath.Join(dest, three.Name), target); err == nil {
		t.Fatal("restored into a folder that is not empty")
	}
	s2, err := New(Config{DataDir: target, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	ts := httptest.NewServer(s2)
	defer ts.Close()
	r := &testEnv{t: t, s: s2, ts: ts, user: "alice", pass: "secret"}
	if got := r.expect("GET", dav+"/Docs/a.txt", "", nil, 200); got != "second version" {
		t.Fatalf("restored file: %q", got)
	}
	r.expect("PROPFIND", "/remote.php/dav/calendars/alice/personal/", "", map[string]string{"Depth": "0"}, 207)
}

func TestBackupSchedule(t *testing.T) {
	e, anon, form, csrf := adminEnv(t)
	now := time.Now()
	if e.s.backupDue(now) {
		t.Fatal("due without a folder")
	}
	if p := e.s.backupProblem(now); !strings.Contains(p, "Backups are off") {
		t.Fatalf("problem without a folder: %q", p)
	}
	// The folder must be outside the data folder.
	b := anon.expect("POST", "/index.php/settings/admin/backup", "csrf="+csrf+"&action=save&f_dir="+filepath.Join(e.s.cfg.DataDir, "bk")+"&f_interval=24h&f_keep=3", form, 400)
	mustContain(t, b, "outside the data folder")
	anon.expect("POST", "/index.php/settings/admin/backup", "csrf="+csrf+"&action=save&f_dir=relative/path&f_interval=24h&f_keep=3", form, 400)
	dest := t.TempDir()
	resp, _ := anon.do("POST", "/index.php/settings/admin/backup", "csrf="+csrf+"&action=save&f_dir="+dest+"&f_interval=24h&f_keep=3", form)
	if resp.StatusCode != 303 {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	if !e.s.backupDue(now) || e.s.backupProblem(now) != "" {
		t.Fatalf("first backup: due %v, problem %q", e.s.backupDue(now), e.s.backupProblem(now))
	}
	if _, err := e.s.Backup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.s.backupDue(now.Add(23*time.Hour)) || !e.s.backupDue(now.Add(25*time.Hour)) {
		t.Fatal("interval not respected")
	}
	if p := e.s.backupProblem(now.Add(72 * time.Hour)); !strings.Contains(p, "The last backup is from") {
		t.Fatalf("old backup: %q", p)
	}
	// A failure is shown and retried after an hour, not at every tick.
	os.RemoveAll(dest)
	os.WriteFile(dest, []byte("not a folder"), 0o600)
	if _, err := e.s.Backup(context.Background()); err == nil {
		t.Fatal("backup into a file worked")
	}
	if p := e.s.backupProblem(time.Now()); !strings.Contains(p, "The last backup failed") {
		t.Fatalf("failure: %q", p)
	}
	later := time.Now().Add(30 * time.Minute)
	if e.s.backupDue(later) {
		t.Fatal("retried too soon after a failure")
	}
	if !e.s.backupDue(time.Now().Add(61 * time.Minute)) {
		t.Fatal("not retried after a failure")
	}
	page := anon.expect("GET", "/index.php/settings/admin/backup", "", map[string]string{"Cookie": form["Cookie"]}, 200)
	mustContain(t, page, "Back up now", "failed", "talanor restore -from")
	page = anon.expect("GET", "/index.php/settings/admin", "", map[string]string{"Cookie": form["Cookie"]}, 200)
	mustContain(t, page, "The last backup failed")
}
