package server

import (
	"strconv"
	"testing"
	"time"
)

func TestFolderMtimeIsNewestContent(t *testing.T) {
	e := newEnv(t)
	dav := "/remote.php/dav/files/alice"
	u, err := e.s.UserByName("alice")
	if err != nil {
		t.Fatal(err)
	}
	mtime := func(rel string) int64 {
		t.Helper()
		fi, err := e.s.dbGetFile(u.ID, rel)
		if err != nil || fi == nil {
			t.Fatalf("%s: %v %v", rel, fi, err)
		}
		return fi.Mtime
	}
	old, older := time.Now().Add(-48*time.Hour).Unix(), time.Now().Add(-96*time.Hour).Unix()

	e.expect("MKCOL", dav+"/a", "", nil, 201)
	e.expect("MKCOL", dav+"/a/b", "", nil, 201)
	e.expect("PUT", dav+"/a/b/new.txt", "x", map[string]string{"X-OC-Mtime": strconv.FormatInt(old, 10)}, 201)
	e.expect("PUT", dav+"/a/old.txt", "x", map[string]string{"X-OC-Mtime": strconv.FormatInt(older, 10)}, 201)
	if got := mtime("a/b"); got != old {
		t.Errorf("a/b mtime = %d, want %d", got, old)
	}
	if got := mtime("a"); got != old {
		t.Errorf("a mtime = %d, want %d", got, old)
	}

	// Deleting the folder with the newest file makes the folder fall back to the next one.
	e.expect("DELETE", dav+"/a/b", "", nil, 204)
	if got := mtime("a"); got != older {
		t.Errorf("a mtime after delete = %d, want %d", got, older)
	}

	// The one-time fix repairs folders that got the current time.
	e.s.db.Exec(`UPDATE files SET mtime=? WHERE user_id=? AND is_dir=1 AND path IN ('a', '')`, time.Now().Unix(), u.ID)
	etag := func() string { fi, _ := e.s.dbGetFile(u.ID, "a"); return fi.Etag }
	before := etag()
	if _, err := e.s.recomputeDirMtimes(u); err != nil {
		t.Fatal(err)
	}
	if got := mtime("a"); got != older {
		t.Errorf("a mtime after recompute = %d, want %d", got, older)
	}
	if mtime("") < older {
		t.Errorf("root mtime %d older than its content", mtime(""))
	}
	if etag() == before {
		t.Error("etag of a fixed folder should change")
	}
}
