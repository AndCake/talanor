// Package collab relays collaborative editing sessions between browsers.
//
// The editors in the browser keep their document in a CRDT (Yjs), which
// merges concurrent changes on its own. The server does not need to
// understand the updates: it gives them a sequence number, stores them so
// late joiners can catch up, and broadcasts them to everyone editing the
// same file (Server-Sent Events down, POST up). Periodically a client
// saves: it sends the rendered file (Markdown, CSV, …) together with the
// full CRDT state, which replaces the stored update log.
//
// A room belongs to a file id. When the file is changed by someone else
// (WebDAV, a sync client, a rescan), the room is reset: its epoch is
// increased, the update log is dropped and connected editors reload from
// the file. The first editor to open an empty room seeds it from the file.
package collab

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Limits.
const (
	MaxUpdate     = 4 << 20  // one update
	MaxContent    = 16 << 20 // a saved file
	MaxPushBatch  = 64       // updates per push
	subscriberBuf = 256      // queued messages per connection before it is dropped
)

var (
	ErrStale        = errors.New("the document was reset; reload it")
	ErrSeedConflict = errors.New("the document was already started by someone else")
	ErrNotSeeded    = errors.New("the document has not been started yet")
	ErrTooLarge     = errors.New("update too large")
)

// Schema returns the tables of a hub; table is a prefix like "docs".
func Schema(table string) string {
	return fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS %[1]s_rooms (
  file_id    INTEGER PRIMARY KEY,
  epoch      INTEGER NOT NULL DEFAULT 1,
  seq        INTEGER NOT NULL DEFAULT 0,
  saved_seq  INTEGER NOT NULL DEFAULT 0,
  updated    INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS %[1]s_updates (
  file_id INTEGER NOT NULL,
  seq     INTEGER NOT NULL,
  data    BLOB NOT NULL,
  PRIMARY KEY (file_id, seq)
);`, table)
}

// Message is sent to connected editors.
type Message struct {
	Type   string `json:"type"` // "update", "awareness", "leave", "reset", "deleted", "saved"
	Seq    int64  `json:"seq,omitempty"`
	Data   string `json:"data,omitempty"` // base64
	Client string `json:"client,omitempty"`
	Epoch  int64  `json:"epoch,omitempty"`
}

// Sub is one connected editor.
type Sub struct {
	C      chan Message
	client string
	fileID int64
	closed bool
}

type room struct {
	subs map[*Sub]bool
}

// Hub manages the rooms of one module.
type Hub struct {
	db    *sql.DB
	table string
	now   func() time.Time

	mu    sync.Mutex // serializes all room changes (pushes are small and quick)
	rooms map[int64]*room
}

// New returns a hub storing its rooms in the tables created by Schema(table).
func New(db *sql.DB, table string) *Hub {
	return &Hub{db: db, table: table, now: time.Now, rooms: map[int64]*room{}}
}

func (h *Hub) t(name string) string { return h.table + "_" + name }

// State is what a joining editor receives.
type State struct {
	Epoch    int64    `json:"epoch"`
	Seq      int64    `json:"seq"`
	SavedSeq int64    `json:"savedSeq"`
	Updates  []string `json:"updates"` // base64; empty when the room needs seeding
}

func (h *Hub) roomRow(tx interface {
	QueryRow(string, ...any) *sql.Row
	Exec(string, ...any) (sql.Result, error)
}, fileID int64) (epoch, seq, saved int64, err error) {
	err = tx.QueryRow(`SELECT epoch, seq, saved_seq FROM `+h.t("rooms")+` WHERE file_id=?`, fileID).Scan(&epoch, &seq, &saved)
	if err == sql.ErrNoRows {
		_, err = tx.Exec(`INSERT INTO `+h.t("rooms")+`(file_id, updated) VALUES(?, ?)`, fileID, h.now().Unix())
		return 1, 0, 0, err
	}
	return
}

// Join subscribes an editor to a room and returns the current state. No
// update can fall between the state and the first message on the channel.
func (h *Hub) Join(fileID int64, client string) (*Sub, *State, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := &State{Updates: []string{}}
	var err error
	if st.Epoch, st.Seq, st.SavedSeq, err = h.roomRow(h.db, fileID); err != nil {
		return nil, nil, err
	}
	rows, err := h.db.Query(`SELECT data FROM `+h.t("updates")+` WHERE file_id=? ORDER BY seq`, fileID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, nil, err
		}
		st.Updates = append(st.Updates, base64.StdEncoding.EncodeToString(b))
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	r := h.rooms[fileID]
	if r == nil {
		r = &room{subs: map[*Sub]bool{}}
		h.rooms[fileID] = r
	}
	sub := &Sub{C: make(chan Message, subscriberBuf), client: client, fileID: fileID}
	r.subs[sub] = true
	return sub, st, nil
}

// Leave unsubscribes an editor and tells the others (to remove its cursor).
func (h *Hub) Leave(sub *Sub) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(sub)
	if r := h.rooms[sub.fileID]; r != nil {
		h.broadcastLocked(r, Message{Type: "leave", Client: sub.client}, sub.client)
	}
}

func (h *Hub) dropLocked(sub *Sub) {
	r := h.rooms[sub.fileID]
	if r == nil || !r.subs[sub] {
		return
	}
	delete(r.subs, sub)
	if !sub.closed {
		sub.closed = true
		close(sub.C)
	}
	if len(r.subs) == 0 {
		delete(h.rooms, sub.fileID)
	}
}

// broadcastLocked sends m to every editor of the room except skip (a
// client id; "" sends to all). Editors that cannot keep up are dropped;
// they reconnect and catch up from the stored log.
func (h *Hub) broadcastLocked(r *room, m Message, skip string) {
	for sub := range r.subs {
		if skip != "" && sub.client == skip {
			continue
		}
		select {
		case sub.C <- m:
		default:
			h.dropLocked(sub)
		}
	}
}

// Connected returns the number of editors in a room.
func (h *Hub) Connected(fileID int64) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.rooms[fileID]; r != nil {
		return len(r.subs)
	}
	return 0
}

// Push appends updates to the room and broadcasts them to all editors,
// including the sender (who uses the sequence numbers to know what has been
// stored). seed must be set for the first push into an empty room, and
// only one seed can win.
func (h *Hub) Push(fileID, epoch int64, updates [][]byte, seed bool) (int64, error) {
	if len(updates) == 0 || len(updates) > MaxPushBatch {
		return 0, errors.New("invalid number of updates")
	}
	for _, u := range updates {
		if len(u) == 0 || len(u) > MaxUpdate {
			return 0, ErrTooLarge
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	tx, err := h.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	curEpoch, seq, _, err := h.roomRow(tx, fileID)
	if err != nil {
		return 0, err
	}
	if epoch != curEpoch {
		return 0, ErrStale
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM `+h.t("updates")+` WHERE file_id=?`, fileID).Scan(&n); err != nil {
		return 0, err
	}
	if seed && n > 0 {
		return 0, ErrSeedConflict
	}
	if !seed && n == 0 {
		return 0, ErrNotSeeded
	}
	first := seq + 1
	for _, u := range updates {
		seq++
		if _, err := tx.Exec(`INSERT INTO `+h.t("updates")+`(file_id, seq, data) VALUES(?,?,?)`, fileID, seq, u); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(`UPDATE `+h.t("rooms")+` SET seq=?, updated=? WHERE file_id=?`, seq, h.now().Unix(), fileID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if r := h.rooms[fileID]; r != nil {
		for i, u := range updates {
			h.broadcastLocked(r, Message{Type: "update", Seq: first + int64(i), Data: base64.StdEncoding.EncodeToString(u)}, "")
		}
	}
	return seq, nil
}

// Awareness relays presence information (cursors, names); it is not stored.
func (h *Hub) Awareness(fileID int64, client string, data []byte) {
	if len(data) == 0 || len(data) > 64<<10 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.rooms[fileID]; r != nil {
		h.broadcastLocked(r, Message{Type: "awareness", Client: client, Data: base64.StdEncoding.EncodeToString(data)}, client)
	}
}

// Save stores a client's full document state as of seq (replacing the
// update log up to it) and writes the rendered file through write. Saves
// for an older seq than the last one are ignored (reported as false).
func (h *Hub) Save(fileID, epoch, seq int64, state []byte, write func() error) (bool, error) {
	if len(state) == 0 || len(state) > MaxContent {
		return false, ErrTooLarge
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	curEpoch, curSeq, saved, err := h.roomRow(h.db, fileID)
	if err != nil {
		return false, err
	}
	if epoch != curEpoch {
		return false, ErrStale
	}
	if seq > curSeq || seq < 1 {
		return false, errors.New("invalid sequence number")
	}
	if seq <= saved {
		return false, nil
	}
	// Write the file first: if that fails, the log is still complete.
	// Writing happens under the hub lock, so no reset can interleave; the
	// module ignores the file.written event of its own write.
	if err := write(); err != nil {
		return false, err
	}
	tx, err := h.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM `+h.t("updates")+` WHERE file_id=? AND seq<=?`, fileID, seq); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`INSERT INTO `+h.t("updates")+`(file_id, seq, data) VALUES(?,?,?)`, fileID, seq, state); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE `+h.t("rooms")+` SET saved_seq=?, updated=? WHERE file_id=?`, seq, h.now().Unix(), fileID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if r := h.rooms[fileID]; r != nil {
		h.broadcastLocked(r, Message{Type: "saved", Seq: seq}, "")
	}
	return true, nil
}

// Reset drops a room's log after the file was changed elsewhere; editors
// are told to reload.
func (h *Hub) Reset(fileID int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.resetLocked(fileID, "reset")
}

func (h *Hub) resetLocked(fileID int64, typ string) error {
	var epoch int64
	err := h.db.QueryRow(`SELECT epoch FROM `+h.t("rooms")+` WHERE file_id=?`, fileID).Scan(&epoch)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := h.db.Exec(`DELETE FROM `+h.t("updates")+` WHERE file_id=?`, fileID); err != nil {
		return err
	}
	h.dropMedia(fileID) // the file is the source again; its pictures come back from it
	if typ == "deleted" {
		_, err = h.db.Exec(`DELETE FROM `+h.t("rooms")+` WHERE file_id=?`, fileID)
	} else {
		_, err = h.db.Exec(`UPDATE `+h.t("rooms")+` SET epoch=epoch+1, saved_seq=seq, updated=? WHERE file_id=?`, h.now().Unix(), fileID)
	}
	if err != nil {
		return err
	}
	if r := h.rooms[fileID]; r != nil {
		h.broadcastLocked(r, Message{Type: typ, Epoch: epoch + 1}, "")
	}
	return nil
}

// Delete removes a room (the file was deleted).
func (h *Hub) Delete(fileID int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.resetLocked(fileID, "deleted")
}

// Prune forgets the logs of rooms nobody has had open for idle whose
// content is saved: the file is the document again, and the next editor
// seeds from it. Rooms with unsaved changes are kept.
func (h *Hub) Prune(idle time.Duration) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rows, err := h.db.Query(`SELECT file_id, EXISTS (SELECT 1 FROM `+h.t("updates")+` u WHERE u.file_id=r.file_id)
		FROM `+h.t("rooms")+` r WHERE saved_seq>=seq AND updated<?`, h.now().Add(-idle).Unix())
	if err != nil {
		return 0, err
	}
	var ids []int64
	var idle2 []int64 // never edited (e.g. opened read only): only their pictures go
	for rows.Next() {
		var id int64
		var hasUpdates bool
		if rows.Scan(&id, &hasUpdates) == nil && h.rooms[id] == nil {
			if hasUpdates {
				ids = append(ids, id)
			} else {
				idle2 = append(idle2, id)
			}
		}
	}
	rows.Close()
	for _, id := range idle2 {
		h.dropMedia(id)
	}
	// The room row stays with a new epoch, so an editor that comes back
	// from a long sleep cannot push into the freshly seeded document.
	for _, id := range ids {
		h.db.Exec(`DELETE FROM `+h.t("updates")+` WHERE file_id=?`, id)
		h.db.Exec(`UPDATE `+h.t("rooms")+` SET epoch=epoch+1 WHERE file_id=?`, id)
		h.dropMedia(id)
	}
	return len(ids), nil
}

// HasRoom tells whether a file has collaboration state.
func (h *Hub) HasRoom(fileID int64) bool {
	var one int
	return h.db.QueryRow(`SELECT 1 FROM `+h.t("rooms")+` WHERE file_id=?`, fileID).Scan(&one) == nil
}

// --- JSON helpers for the HTTP layer ---

func encodeEvent(m Message) string {
	b, _ := json.Marshal(m)
	return "event: " + m.Type + "\ndata: " + string(b) + "\n\n"
}

func decodeB64(s string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(strings.TrimSpace(s))
}
