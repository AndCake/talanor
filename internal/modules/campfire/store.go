package campfire

import (
	"database/sql"
	"errors"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"gonext/internal/server"
)

var schema = []string{`
CREATE TABLE IF NOT EXISTS campfire_rooms (
  id           INTEGER PRIMARY KEY,
  name         TEXT NOT NULL DEFAULT '',
  topic        TEXT NOT NULL DEFAULT '',
  kind         TEXT NOT NULL,              -- open, closed, direct
  creator      INTEGER REFERENCES users(id) ON DELETE SET NULL,
  created      INTEGER NOT NULL,
  last_message INTEGER NOT NULL DEFAULT 0,
  last_at      INTEGER NOT NULL DEFAULT 0  -- unix ms
);
CREATE TABLE IF NOT EXISTS campfire_members (
  room_id INTEGER NOT NULL REFERENCES campfire_rooms(id) ON DELETE CASCADE,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  joined  INTEGER NOT NULL,
  PRIMARY KEY (room_id, user_id)
);
CREATE INDEX IF NOT EXISTS campfire_members_user ON campfire_members(user_id);
CREATE TABLE IF NOT EXISTS campfire_reads (
  room_id   INTEGER NOT NULL REFERENCES campfire_rooms(id) ON DELETE CASCADE,
  user_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  last_read INTEGER NOT NULL,
  PRIMARY KEY (room_id, user_id)
);
CREATE TABLE IF NOT EXISTS campfire_messages (
  id      INTEGER PRIMARY KEY,               -- grows with time
  room_id INTEGER NOT NULL REFERENCES campfire_rooms(id) ON DELETE CASCADE,
  user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
  author  TEXT NOT NULL,                     -- display name when sent (kept for deleted users)
  body    TEXT NOT NULL,
  created INTEGER NOT NULL,                  -- unix ms
  edited  INTEGER NOT NULL DEFAULT 0
);
-- ids grow with time, so (room, id) orders a room's history by time
CREATE INDEX IF NOT EXISTS campfire_messages_room ON campfire_messages(room_id, id);
CREATE TABLE IF NOT EXISTS campfire_invites (
  id         INTEGER PRIMARY KEY,
  token_hash TEXT NOT NULL UNIQUE,
  created_by INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  room_id    INTEGER REFERENCES campfire_rooms(id) ON DELETE SET NULL,
  created    INTEGER NOT NULL,
  expires    INTEGER NOT NULL,
  used_by    INTEGER REFERENCES users(id) ON DELETE SET NULL,
  used_at    INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS campfire_avatars (
  user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  mime    TEXT NOT NULL,
  data    BLOB NOT NULL,
  updated INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS campfire_push (
  id       INTEGER PRIMARY KEY,
  user_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  endpoint TEXT NOT NULL UNIQUE,
  p256dh   TEXT NOT NULL,
  auth     TEXT NOT NULL,
  subject  TEXT NOT NULL,                    -- VAPID contact (the server address)
  created  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS campfire_settings (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);`,
	filesSchema,
	`ALTER TABLE campfire_messages ADD COLUMN kind TEXT NOT NULL DEFAULT '';  -- '' or a note: huddle, huddle-end
CREATE TABLE IF NOT EXISTS campfire_prefs (
  room_id INTEGER NOT NULL REFERENCES campfire_rooms(id) ON DELETE CASCADE,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  notify  TEXT NOT NULL,                     -- everything, mentions, nothing, invisible
  PRIMARY KEY (room_id, user_id)
);`,
}

// Notification levels per person and room (as in 37signals' Campfire):
// everything notifies about every message (and huddles), mentions only
// about @mentions, nothing never notifies, invisible also hides the room
// from the sidebar.
const (
	notifyEverything = "everything"
	notifyMentions   = "mentions"
	notifyNothing    = "nothing"
	notifyInvisible  = "invisible"
)

func defaultNotify(kind string) string {
	if kind == kindDirect {
		return notifyEverything
	}
	return notifyMentions
}

func validNotify(kind, level string) bool {
	switch level {
	case notifyEverything, notifyNothing:
		return true
	case notifyMentions, notifyInvisible:
		return kind != kindDirect
	}
	return false
}

// Notes are messages the server writes into a room.
const (
	noteHuddle    = "huddle"     // someone started a huddle (updated in place when it ends right after)
	noteHuddleEnd = "huddle-end" // the huddle ended (when other messages came in between)
)

const (
	kindOpen   = "open"
	kindClosed = "closed"
	kindDirect = "direct"

	maxBody      = 16 << 10
	maxName      = 80
	maxTopic     = 300
	pageSize     = 60
	inviteTTL    = 7 * 24 * time.Hour
	maxDirect    = 8
	defaultRoom  = "Lobby"
	defaultTopic = "Everyone gathers here."
)

var (
	errNotFound = errors.New("not found")
	errNoAccess = errors.New("you are not in this room")
)

// Room is a chat room as seen by one user.
type Room struct {
	ID          int64   `json:"id"`
	Name        string  `json:"name"`
	Topic       string  `json:"topic"`
	Kind        string  `json:"kind"`
	Creator     int64   `json:"creator"`
	Members     []int64 `json:"members,omitempty"` // closed and direct rooms
	LastMessage int64   `json:"lastMessage"`
	LastAt      int64   `json:"lastAt"`
	LastRead    int64   `json:"lastRead"`
	Unread      int     `json:"unread"`
	Mentioned   bool    `json:"mentioned"`
	Notify      string  `json:"notify,omitempty"` // the person's notification level
}

// self reports whether this is someone's room with themselves (notes).
func (r *Room) self() bool { return r.Kind == kindDirect && len(r.Members) == 1 }

// Message is a chat message.
type Message struct {
	ID      int64        `json:"id"`
	Room    int64        `json:"room"`
	User    int64        `json:"user"` // 0: the account was deleted
	Author  string       `json:"author"`
	Body    string       `json:"body"`
	Created int64        `json:"created"`
	Edited  int64        `json:"edited,omitempty"`
	Kind    string       `json:"kind,omitempty"`   // a note by the server (noteHuddle, …)
	Client  string       `json:"client,omitempty"` // the sender's temporary id, to replace the pending copy
	Files   []Attachment `json:"files,omitempty"`
}

type store struct {
	db     *sql.DB
	selfMu sync.Mutex // one notes room per person
}

func nowMS() int64 { return time.Now().UnixMilli() }

func (st *store) ensureDefaultRoom() error {
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM campfire_rooms`).Scan(&n); err != nil || n > 0 {
		return err
	}
	_, err := st.db.Exec(`INSERT INTO campfire_rooms(name, topic, kind, created) VALUES(?,?,?,?)`,
		defaultRoom, defaultTopic, kindOpen, time.Now().Unix())
	return err
}

func (st *store) room(id int64) (*Room, error) {
	r := &Room{}
	var creator sql.NullInt64
	err := st.db.QueryRow(`SELECT id, name, topic, kind, creator, last_message, last_at FROM campfire_rooms WHERE id=?`, id).
		Scan(&r.ID, &r.Name, &r.Topic, &r.Kind, &creator, &r.LastMessage, &r.LastAt)
	if err == sql.ErrNoRows {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	r.Creator = creator.Int64
	if r.Kind != kindOpen {
		if r.Members, err = st.members(id); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func (st *store) members(room int64) ([]int64, error) {
	rows, err := st.db.Query(`SELECT user_id FROM campfire_members WHERE room_id=? ORDER BY user_id`, room)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		out = append(out, id)
	}
	return out, rows.Err()
}

func (r *Room) has(uid int64) bool {
	if r.Kind == kindOpen {
		return true
	}
	for _, m := range r.Members {
		if m == uid {
			return true
		}
	}
	return false
}

// access loads a room the user may see.
func (st *store) access(id int64, u *server.User) (*Room, error) {
	r, err := st.room(id)
	if err != nil {
		return nil, err
	}
	if !r.has(u.ID) {
		return nil, errNoAccess
	}
	return r, nil
}

// rooms lists the rooms of u with unread counts.
func (st *store) rooms(u *server.User) ([]*Room, error) {
	rows, err := st.db.Query(`SELECT r.id FROM campfire_rooms r WHERE r.kind='open'
		OR EXISTS (SELECT 1 FROM campfire_members m WHERE m.room_id=r.id AND m.user_id=?)`, u.ID)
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
	out := make([]*Room, 0, len(ids))
	for _, id := range ids {
		r, err := st.room(id)
		if err != nil {
			continue
		}
		st.fillUser(r, u)
		out = append(out, r)
	}
	// Rooms first, then direct conversations (your notes first); the latest activity on top.
	sort.SliceStable(out, func(i, j int) bool {
		if di, dj := out[i].Kind == kindDirect, out[j].Kind == kindDirect; di != dj {
			return dj
		}
		if si, sj := out[i].self(), out[j].self(); si != sj {
			return si // your notes on top of the direct conversations
		}
		return out[i].LastAt > out[j].LastAt
	})
	return out, nil
}

// fillUser adds the person's notification level and unread state.
func (st *store) fillUser(r *Room, u *server.User) {
	r.Notify = st.notifyLevel(r, u.ID)
	st.db.QueryRow(`SELECT last_read FROM campfire_reads WHERE room_id=? AND user_id=?`, r.ID, u.ID).Scan(&r.LastRead)
	if r.LastMessage <= r.LastRead {
		return
	}
	st.db.QueryRow(`SELECT COUNT(*) FROM (SELECT 1 FROM campfire_messages WHERE room_id=? AND id>? AND kind='' AND (user_id IS NULL OR user_id!=?) LIMIT 100)`,
		r.ID, r.LastRead, u.ID).Scan(&r.Unread)
	if r.Unread == 0 {
		return
	}
	if r.Kind == kindDirect {
		r.Mentioned = true
		return
	}
	var n int
	st.db.QueryRow(`SELECT COUNT(*) FROM campfire_messages WHERE room_id=? AND id>? AND kind='' AND (user_id IS NULL OR user_id!=?) AND body LIKE ? ESCAPE '\'`,
		r.ID, r.LastRead, u.ID, "%@"+likeEscape(u.Username)+"%").Scan(&n)
	r.Mentioned = n > 0
}

func (st *store) notifyLevel(r *Room, uid int64) string {
	var v string
	if st.db.QueryRow(`SELECT notify FROM campfire_prefs WHERE room_id=? AND user_id=?`, r.ID, uid).Scan(&v) != nil {
		return defaultNotify(r.Kind)
	}
	return v
}

// notifyLevels returns the levels people chose in a room (others: the default).
func (st *store) notifyLevels(r *Room) map[int64]string {
	out := map[int64]string{}
	rows, err := st.db.Query(`SELECT user_id, notify FROM campfire_prefs WHERE room_id=?`, r.ID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var uid int64
		var v string
		if rows.Scan(&uid, &v) == nil {
			out[uid] = v
		}
	}
	return out
}

func (st *store) setNotify(room, uid int64, level string) error {
	_, err := st.db.Exec(`INSERT INTO campfire_prefs(room_id, user_id, notify) VALUES(?,?,?)
		ON CONFLICT(room_id, user_id) DO UPDATE SET notify=excluded.notify`, room, uid, level)
	return err
}

// selfRoom returns the person's room with themselves, made on first use.
func (st *store) selfRoom(u *server.User) (*Room, error) {
	st.selfMu.Lock()
	defer st.selfMu.Unlock()
	r, _, err := st.direct(u, nil)
	return r, err
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func cleanText(s string, max int) string {
	s = strings.TrimSpace(strings.ToValidUTF8(s, ""))
	s = strings.Map(func(r rune) rune {
		if r < 32 && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
	if len(s) > max {
		s = strings.ToValidUTF8(s[:max], "")
	}
	return s
}

func oneLine(s string, max int) string {
	return cleanText(strings.Join(strings.Fields(s), " "), max)
}

func (st *store) createRoom(u *server.User, name, topic, kind string, members []int64) (*Room, error) {
	tx, err := st.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	res, err := tx.Exec(`INSERT INTO campfire_rooms(name, topic, kind, creator, created, last_at) VALUES(?,?,?,?,?,?)`,
		name, topic, kind, u.ID, now, nowMS())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	if kind != kindOpen {
		for _, m := range uniq(append(members, u.ID)) {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO campfire_members(room_id, user_id, joined) VALUES(?,?,?)`, id, m, now); err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return st.room(id)
}

func uniq(ids []int64) []int64 {
	seen := map[int64]bool{}
	var out []int64
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// direct finds or creates the direct conversation of exactly these people.
func (st *store) direct(u *server.User, others []int64) (*Room, bool, error) {
	want := uniq(append(others, u.ID))
	rows, err := st.db.Query(`SELECT r.id FROM campfire_rooms r JOIN campfire_members m ON m.room_id=r.id
		WHERE r.kind='direct' AND m.user_id=?`, u.ID)
	if err != nil {
		return nil, false, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		m, err := st.members(id)
		if err == nil && equalIDs(m, want) {
			r, err := st.room(id)
			return r, false, err
		}
	}
	r, err := st.createRoom(u, "", "", kindDirect, want)
	return r, true, err
}

func equalIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (st *store) addMembers(room int64, ids []int64) error {
	now := time.Now().Unix()
	for _, id := range ids {
		if _, err := st.db.Exec(`INSERT OR IGNORE INTO campfire_members(room_id, user_id, joined) VALUES(?,?,?)`, room, id, now); err != nil {
			return err
		}
	}
	return nil
}

func (st *store) removeMember(room, uid int64) error {
	_, err := st.db.Exec(`DELETE FROM campfire_members WHERE room_id=? AND user_id=?`, room, uid)
	return err
}

func (st *store) deleteRoom(id int64) error {
	_, err := st.db.Exec(`DELETE FROM campfire_rooms WHERE id=?`, id)
	return err
}

// --- messages ---

const msgCols = `id, room_id, COALESCE(user_id, 0), author, body, created, edited, kind`

func scanMessages(rows *sql.Rows, err error) ([]*Message, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Message{}
	for rows.Next() {
		m := &Message{}
		if err := rows.Scan(&m.ID, &m.Room, &m.User, &m.Author, &m.Body, &m.Created, &m.Edited, &m.Kind); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// history returns up to limit messages before (or, with after > 0, after) an id, oldest first.
func (st *store) history(room, before, after int64, limit int) ([]*Message, bool, error) {
	var msgs []*Message
	var err error
	if after > 0 {
		msgs, err = scanMessages(st.db.Query(`SELECT `+msgCols+` FROM campfire_messages WHERE room_id=? AND id>? ORDER BY id LIMIT ?`,
			room, after, limit+1))
		if err != nil {
			return nil, false, err
		}
		more := len(msgs) > limit
		if more {
			msgs = msgs[:limit]
		}
		return msgs, more, st.attach(msgs)
	}
	if before <= 0 {
		before = 1 << 62
	}
	msgs, err = scanMessages(st.db.Query(`SELECT `+msgCols+` FROM campfire_messages WHERE room_id=? AND id<? ORDER BY id DESC LIMIT ?`,
		room, before, limit+1))
	if err != nil {
		return nil, false, err
	}
	more := len(msgs) > limit
	if more {
		msgs = msgs[:limit]
	}
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	return msgs, more, st.attach(msgs)
}

func (st *store) post(room int64, u *server.User, body string, files []int64) (*Message, error) {
	return st.insert(room, u, "", body, files)
}

// note writes a message of the server (by u, or by nobody when nil).
func (st *store) note(room int64, u *server.User, kind, body string) (*Message, error) {
	return st.insert(room, u, kind, body, nil)
}

func (st *store) insert(room int64, u *server.User, kind, body string, files []int64) (*Message, error) {
	m := &Message{Room: room, Body: body, Kind: kind, Created: nowMS()}
	var uid sql.NullInt64
	if u != nil {
		m.User, m.Author = u.ID, u.DisplayName
		uid = sql.NullInt64{Int64: u.ID, Valid: true}
	}
	tx, err := st.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO campfire_messages(room_id, user_id, author, body, created, kind) VALUES(?,?,?,?,?,?)`,
		room, uid, m.Author, body, m.Created, kind)
	if err != nil {
		return nil, err
	}
	m.ID, _ = res.LastInsertId()
	if len(files) > 0 {
		if err := claimFiles(tx, m.ID, room, m.User, files); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(`UPDATE campfire_rooms SET last_message=?, last_at=? WHERE id=?`, m.ID, m.Created, room); err != nil {
		return nil, err
	}
	if u != nil {
		if _, err := tx.Exec(`INSERT INTO campfire_reads(room_id, user_id, last_read) VALUES(?,?,?)
		ON CONFLICT(room_id, user_id) DO UPDATE SET last_read=max(last_read, excluded.last_read)`, room, u.ID, m.ID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return m, st.attach([]*Message{m})
}

func (st *store) message(id int64) (*Message, error) {
	msgs, err := scanMessages(st.db.Query(`SELECT `+msgCols+` FROM campfire_messages WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	if len(msgs) == 0 {
		return nil, errNotFound
	}
	return msgs[0], st.attach(msgs)
}

func (st *store) edit(m *Message, body string) error {
	m.Body, m.Edited = body, nowMS()
	_, err := st.db.Exec(`UPDATE campfire_messages SET body=?, edited=? WHERE id=?`, m.Body, m.Edited, m.ID)
	return err
}

func (st *store) deleteMessage(m *Message) error {
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM campfire_messages WHERE id=?`, m.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE campfire_rooms SET last_message=COALESCE((SELECT MAX(id) FROM campfire_messages WHERE room_id=?), 0) WHERE id=?`,
		m.Room, m.Room); err != nil {
		return err
	}
	return tx.Commit()
}

func (st *store) markRead(room, uid, msg int64) error {
	_, err := st.db.Exec(`INSERT INTO campfire_reads(room_id, user_id, last_read) VALUES(?,?,?)
		ON CONFLICT(room_id, user_id) DO UPDATE SET last_read=max(last_read, excluded.last_read)`, room, uid, msg)
	return err
}

var mentionRe = regexp.MustCompile(`(?:^|[^\w@])@([a-zA-Z0-9_.@-]{1,64})`)

// mentions returns the user names mentioned in a message (lower case).
func mentions(body string) map[string]bool {
	out := map[string]bool{}
	for _, m := range mentionRe.FindAllStringSubmatch(body, 20) {
		out[strings.ToLower(strings.TrimRight(m[1], ".-"))] = true
	}
	return out
}

// --- settings ---

func (st *store) setting(key string, create func() (string, error)) (string, error) {
	var v string
	err := st.db.QueryRow(`SELECT value FROM campfire_settings WHERE key=?`, key).Scan(&v)
	if err == nil {
		return v, nil
	}
	if err != sql.ErrNoRows {
		return "", err
	}
	if v, err = create(); err != nil {
		return "", err
	}
	if _, err := st.db.Exec(`INSERT OR IGNORE INTO campfire_settings(key, value) VALUES(?,?)`, key, v); err != nil {
		return "", err
	}
	err = st.db.QueryRow(`SELECT value FROM campfire_settings WHERE key=?`, key).Scan(&v)
	return v, err
}
