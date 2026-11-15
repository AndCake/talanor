package collab

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func newHub(t *testing.T) *Hub {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "t.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(Schema("t")); err != nil {
		t.Fatal(err)
	}
	return New(db, "t")
}

func recv(t *testing.T, s *Sub) Message {
	t.Helper()
	select {
	case m, ok := <-s.C:
		if !ok {
			t.Fatal("channel closed")
		}
		return m
	case <-time.After(time.Second):
		t.Fatal("no message")
	}
	return Message{}
}

func TestSeedPushSaveReset(t *testing.T) {
	h := newHub(t)
	a, st, err := h.Join(7, "a")
	if err != nil || st.Epoch != 1 || len(st.Updates) != 0 {
		t.Fatalf("join: %v %+v", err, st)
	}
	b, _, _ := h.Join(7, "b")

	if _, err := h.Push(7, 1, [][]byte{{1}}, false); !errors.Is(err, ErrNotSeeded) {
		t.Fatalf("unseeded push: %v", err)
	}
	if seq, err := h.Push(7, 1, [][]byte{{1, 1}}, true); err != nil || seq != 1 {
		t.Fatalf("seed: %d %v", seq, err)
	}
	if _, err := h.Push(7, 1, [][]byte{{9}}, true); !errors.Is(err, ErrSeedConflict) {
		t.Fatalf("second seed: %v", err)
	}
	// Both editors, including the sender, get the numbered update.
	for _, s := range []*Sub{a, b} {
		if m := recv(t, s); m.Type != "update" || m.Seq != 1 {
			t.Fatalf("got %+v", m)
		}
	}
	if seq, err := h.Push(7, 1, [][]byte{{2}, {3}}, false); err != nil || seq != 3 {
		t.Fatalf("push: %d %v", seq, err)
	}
	recv(t, a)
	recv(t, a)
	if _, err := h.Push(7, 2, [][]byte{{4}}, false); !errors.Is(err, ErrStale) {
		t.Fatalf("stale epoch: %v", err)
	}

	// Saving up to seq 2 replaces updates 1..2 by the state; 3 stays.
	wrote := 0
	ok, err := h.Save(7, 1, 2, []byte("STATE"), func() error { wrote++; return nil })
	if err != nil || !ok || wrote != 1 {
		t.Fatalf("save: %v %v %d", ok, err, wrote)
	}
	if ok, _ := h.Save(7, 1, 2, []byte("STATE"), func() error { wrote++; return nil }); ok || wrote != 1 {
		t.Fatal("old save was not ignored")
	}
	if _, err := h.Save(7, 1, 9, []byte("X"), func() error { return nil }); err == nil {
		t.Fatal("save beyond the log accepted")
	}
	c, st, _ := h.Join(7, "c")
	if len(st.Updates) != 2 || st.Seq != 3 || st.SavedSeq != 2 {
		t.Fatalf("after save: %+v", st)
	}
	h.Leave(c)

	// External change: reset with a new epoch, editors are told.
	recv(t, a) // "saved"
	if err := h.Reset(7); err != nil {
		t.Fatal(err)
	}
	for m := recv(t, a); m.Type != "reset"; m = recv(t, a) {
	}
	_, st, _ = h.Join(7, "d")
	if st.Epoch != 2 || len(st.Updates) != 0 || st.Seq != 3 {
		t.Fatalf("after reset: %+v", st)
	}
	if seq, err := h.Push(7, 2, [][]byte{{5}}, true); err != nil || seq != 4 {
		t.Fatalf("reseed: %d %v", seq, err)
	}
}

func TestPrune(t *testing.T) {
	h := newHub(t)
	s, _, _ := h.Join(1, "a")
	h.Push(1, 1, [][]byte{{1}}, true)
	h.Leave(s)
	clock := time.Now().Add(time.Hour)
	h.now = func() time.Time { return clock }
	// Unsaved changes are kept.
	if n, _ := h.Prune(time.Minute); n != 0 {
		t.Fatalf("pruned unsaved room")
	}
	h.now = time.Now
	h.Save(1, 1, 1, []byte("S"), func() error { return nil })
	h.now = func() time.Time { return clock }
	if n, _ := h.Prune(time.Minute); n != 1 {
		t.Fatalf("pruned %d", n)
	}
	_, st, _ := h.Join(1, "b")
	if st.Epoch != 2 || len(st.Updates) != 0 {
		t.Fatalf("after prune: %+v", st)
	}
}

func TestSlowSubscriberIsDropped(t *testing.T) {
	h := newHub(t)
	slow, _, _ := h.Join(1, "slow")
	h.Push(1, 1, [][]byte{{1}}, true)
	for i := 0; i < subscriberBuf+5; i++ {
		h.Awareness(1, "x", []byte{1})
	}
	n := 0
	for range slow.C {
		n++
	}
	if n != subscriberBuf {
		t.Fatalf("got %d messages before close", n)
	}
	h.Leave(slow) // must not panic
}
