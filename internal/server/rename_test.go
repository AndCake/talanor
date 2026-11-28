package server

import (
	"context"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Data from servers before the rename to Talanor keeps working: the
// database file, backup folders and session cookies with the old names.

func TestLegacyDatabaseAdopted(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{DataDir: dir, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser("alice", "secret", "Alice A.", ""); err != nil {
		t.Fatal(err)
	}
	s.Close()
	// What an older server leaves behind.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Rename(filepath.Join(dir, dbFile+suffix), filepath.Join(dir, legacyDBFile+suffix)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}

	s, err = New(Config{DataDir: dir, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.UserByName("alice"); err != nil {
		t.Fatalf("the account from gonext.db is gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, dbFile)); err != nil {
		t.Fatal("talanor.db was not created from gonext.db")
	}
	if _, err := os.Stat(filepath.Join(dir, legacyDBFile)); !os.IsNotExist(err) {
		t.Fatal("gonext.db is still there")
	}
}

func TestLegacyBackups(t *testing.T) {
	e := newEnv(t)
	e.expect("PUT", "/remote.php/dav/files/alice/a.txt", strings.Repeat("a", 3000), nil, 201)
	dest := t.TempDir()
	ctx := context.Background()
	one, err := e.s.BackupTo(ctx, dest, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(one.Name, "talanor-") {
		t.Fatalf("backup name %q", one.Name)
	}
	// Turn it into a backup an older server made.
	stamp, _ := backupStamp(one.Name)
	old := filepath.Join(dest, legacyBackupPrefix+stamp)
	if err := os.Rename(filepath.Join(dest, one.Name), old); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(old, dbFile), filepath.Join(old, legacyDBFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(old); err != nil {
		t.Fatalf("old backup does not verify: %v", err)
	}

	// The next backup builds on it (hard links) and sorts after it.
	time.Sleep(1100 * time.Millisecond)
	two, err := e.s.BackupTo(ctx, dest, 5)
	if err != nil {
		t.Fatal(err)
	}
	if two.Copied != 0 {
		t.Fatalf("the new backup copied %d bytes instead of linking to the old one", two.Copied)
	}
	list, err := ListBackups(dest)
	if err != nil || len(list) != 2 || list[0].Name != filepath.Base(old) || list[1].Name != two.Name {
		t.Fatalf("list: %+v %v", list, err)
	}

	// Restoring the old backup gives a working data folder.
	data := filepath.Join(t.TempDir(), "restored")
	if _, err := RestoreBackup(old, data); err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{DataDir: data, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.UserByName("alice"); err != nil {
		t.Fatal(err)
	}
}

func TestLegacySessionCookie(t *testing.T) {
	e := newEnv(t)
	cookie, csrf := e.webLogin(t, "alice", "secret")
	if !strings.HasPrefix(cookie["Cookie"], webCookieName+"=") {
		t.Fatalf("session cookie %q", cookie["Cookie"])
	}
	old := map[string]string{"Cookie": legacyWebCookie + strings.TrimPrefix(cookie["Cookie"], webCookieName)}
	anon := e.as("", "")
	mustContain(t, anon.expect("GET", "/index.php/settings/user", "", old, 200), "Alice A.")

	// Logging out with the old cookie ends the session and clears both names.
	resp, _ := anon.do("POST", "/index.php/logout", "csrf="+csrf, map[string]string{"Cookie": old["Cookie"], "Content-Type": formHdr})
	cleared := map[string]bool{}
	for _, c := range resp.Cookies() {
		if c.MaxAge < 0 {
			cleared[c.Name] = true
		}
	}
	if !cleared[webCookieName] || !cleared[legacyWebCookie] {
		t.Fatalf("logout cleared %v", cleared)
	}
	resp, _ = anon.do("GET", "/index.php/settings/user", "", cookie)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("still logged in after logout: %d", resp.StatusCode)
	}
}

func TestThemeAssets(t *testing.T) {
	e := newEnv(t)
	anon := e.as("", "")
	resp, css := anon.do("GET", "/index.php/core/theme.css", "", nil)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/css") {
		t.Fatalf("theme.css: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	mustContain(t, css, "--t-accent: #F5A623", `:root[data-scheme="light"]`, ".appnav")
	resp, js := anon.do("GET", "/index.php/core/theme.js", "", nil)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/javascript") {
		t.Fatalf("theme.js: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	mustContain(t, js, "talanor.theme", "data-theme-toggle")

	// Every kind of page loads the theme: login, logged in, login flow.
	login := anon.expect("GET", "/index.php/login", "", nil, 200)
	mustContain(t, login, "/index.php/core/theme.css", "/index.php/core/theme.js", "data-theme-toggle", `class="t-emblem"`)
	cookie, _ := e.webLogin(t, "alice", "secret")
	page := anon.expect("GET", "/index.php/settings/user", "", cookie, 200)
	mustContain(t, page, `<header class="appnav">`, `class="t-mark"`, "data-theme-toggle", `<body class="t-page">`)
	mustContain(t, anon.expect("GET", "/index.php/login/flow", "", nil, 200), "/index.php/core/theme.css")

	resp, fav := anon.do("GET", "/index.php/favicon.ico", "", nil)
	if resp.Header.Get("Content-Type") != "image/svg+xml" || !strings.Contains(fav, "#F5A623") {
		t.Fatalf("favicon: %s %s", resp.Header.Get("Content-Type"), fav)
	}
}

func TestThemeOpenToLimitedAccounts(t *testing.T) {
	s := &Server{}
	for _, p := range []string{"/core/theme.css", "/core/theme.js"} {
		if !s.limitedPathOK(p) {
			t.Fatalf("%s is closed to chat-only members", p)
		}
	}
}
