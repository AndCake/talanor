package mail

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"talanor/internal/server"
)

// Storage follows the IMAP model so an IMAP server can be added later:
// every mailbox has a UIDVALIDITY and hands out increasing UIDs; a message
// moved to another mailbox gets a new UID there; every change bumps the
// mailbox's modseq (CONDSTORE). Message contents are immutable .eml files
// below data/users/<name>/mail/; the database keeps what lists and search
// need.

var schema = []string{`
CREATE TABLE mail_mailboxes (
	id          INTEGER PRIMARY KEY,
	user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name        TEXT NOT NULL,
	special     TEXT NOT NULL DEFAULT '',
	uidvalidity INTEGER NOT NULL,
	uidnext     INTEGER NOT NULL DEFAULT 1,
	modseq      INTEGER NOT NULL DEFAULT 1,
	subscribed  INTEGER NOT NULL DEFAULT 1,
	UNIQUE(user_id, name)
);
CREATE TABLE mail_messages (
	id          INTEGER PRIMARY KEY,
	user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	mailbox_id  INTEGER NOT NULL REFERENCES mail_mailboxes(id) ON DELETE CASCADE,
	uid         INTEGER NOT NULL,
	modseq      INTEGER NOT NULL,
	blob        TEXT NOT NULL,
	size        INTEGER NOT NULL,
	received    INTEGER NOT NULL,
	date        INTEGER NOT NULL,
	message_id  TEXT NOT NULL DEFAULT '',
	in_reply_to TEXT NOT NULL DEFAULT '',
	refs        TEXT NOT NULL DEFAULT '',
	thread_id   INTEGER NOT NULL DEFAULT 0,
	subject     TEXT NOT NULL DEFAULT '',
	from_addr   TEXT NOT NULL DEFAULT '',
	from_name   TEXT NOT NULL DEFAULT '',
	to_json     TEXT NOT NULL DEFAULT '[]',
	cc_json     TEXT NOT NULL DEFAULT '[]',
	snippet     TEXT NOT NULL DEFAULT '',
	attachments INTEGER NOT NULL DEFAULT 0,
	seen        INTEGER NOT NULL DEFAULT 0,
	flagged     INTEGER NOT NULL DEFAULT 0,
	answered    INTEGER NOT NULL DEFAULT 0,
	draft       INTEGER NOT NULL DEFAULT 0,
	keywords    TEXT NOT NULL DEFAULT '',
	spam        REAL NOT NULL DEFAULT 0,
	auth        TEXT NOT NULL DEFAULT '',
	moved       INTEGER NOT NULL DEFAULT 0,
	UNIQUE(mailbox_id, uid)
);
CREATE INDEX mail_messages_list ON mail_messages(mailbox_id, date DESC, id DESC);
CREATE INDEX mail_messages_msgid ON mail_messages(user_id, message_id);
CREATE INDEX mail_messages_thread ON mail_messages(user_id, thread_id);
CREATE VIRTUAL TABLE mail_fts USING fts5(subject, addrs, body, content='', contentless_delete=1, tokenize='unicode61 remove_diacritics 2');
CREATE TABLE mail_aliases (
	address TEXT PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE
);
CREATE TABLE mail_outbox (
	id         INTEGER PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	env_from   TEXT NOT NULL,
	rcpts      TEXT NOT NULL,
	data       BLOB NOT NULL,
	subject    TEXT NOT NULL DEFAULT '',
	created    INTEGER NOT NULL,
	attempts   INTEGER NOT NULL DEFAULT 0,
	next_try   INTEGER NOT NULL,
	last_error TEXT NOT NULL DEFAULT ''
);
CREATE TABLE mail_uploads (
	id      TEXT PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name    TEXT NOT NULL,
	type    TEXT NOT NULL,
	data    BLOB NOT NULL,
	created INTEGER NOT NULL
);`,
	// 2: invitations (METHOD of the calendar part)
	`ALTER TABLE mail_messages ADD COLUMN itip TEXT NOT NULL DEFAULT ''`,
	// 3: IMAP (\Deleted until EXPUNGE; changes since a modseq)
	`ALTER TABLE mail_messages ADD COLUMN deleted INTEGER NOT NULL DEFAULT 0;
CREATE INDEX mail_messages_modseq ON mail_messages(mailbox_id, modseq);`,
	// 4: junk filter (spam.go, bayes.go, greylist.go)
	`ALTER TABLE mail_messages ADD COLUMN spam_why TEXT NOT NULL DEFAULT '';
ALTER TABLE mail_messages ADD COLUMN learned INTEGER NOT NULL DEFAULT 0;
CREATE TABLE mail_senders (
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	pattern TEXT NOT NULL,
	action  TEXT NOT NULL,
	created INTEGER NOT NULL,
	PRIMARY KEY(user_id, pattern)
);
CREATE TABLE mail_bayes (
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	token   TEXT NOT NULL,
	spam    INTEGER NOT NULL DEFAULT 0,
	ham     INTEGER NOT NULL DEFAULT 0,
	updated INTEGER NOT NULL,
	PRIMARY KEY(user_id, token)
) WITHOUT ROWID;
CREATE TABLE mail_bayes_users (
	user_id      INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
	spam         INTEGER NOT NULL DEFAULT 0,
	ham          INTEGER NOT NULL DEFAULT 0,
	bootstrapped INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE mail_greylist (
	key    TEXT PRIMARY KEY,
	first  INTEGER NOT NULL,
	last   INTEGER NOT NULL,
	passed INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE mail_greylist_nets (
	net    TEXT PRIMARY KEY,
	passes INTEGER NOT NULL DEFAULT 0,
	last   INTEGER NOT NULL
);`,
}

// Special mailboxes (IMAP SPECIAL-USE), created for every account.
const (
	boxInbox   = "inbox"
	boxDrafts  = "drafts"
	boxSent    = "sent"
	boxArchive = "archive"
	boxJunk    = "junk"
	boxTrash   = "trash"
)

var defaultBoxes = []struct{ special, name string }{
	{boxInbox, "INBOX"}, {boxDrafts, "Drafts"}, {boxSent, "Sent"},
	{boxArchive, "Archive"}, {boxJunk, "Junk"}, {boxTrash, "Trash"},
}

var (
	errNotFound = errors.New("not found")
	errInvalid  = errors.New("invalid request")
)

type store struct {
	db *sql.DB
	h  *server.Host
}

// Addr is a mail address with display name.
type Addr struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email"`
}

// Mailbox as listed in the web client.
type Mailbox struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Special string `json:"special,omitempty"`
	Unread  int    `json:"unread"`
	Total   int    `json:"total"`
}

// Summary is a message as shown in lists.
type Summary struct {
	ID          int64   `json:"id"`
	Mailbox     int64   `json:"mailbox"`
	UID         int64   `json:"uid"`
	Date        int64   `json:"date"`
	From        Addr    `json:"from"`
	To          []Addr  `json:"to"`
	Cc          []Addr  `json:"cc,omitempty"`
	Subject     string  `json:"subject"`
	Snippet     string  `json:"snippet"`
	Seen        bool    `json:"seen"`
	Flagged     bool    `json:"flagged"`
	Answered    bool    `json:"answered"`
	Draft       bool    `json:"draft"`
	Attachments bool    `json:"hasAttachments"`
	Thread      int64   `json:"thread"`
	Size        int64   `json:"size"`
	Spam        float64 `json:"spam,omitempty"`
	MessageID   string  `json:"messageId,omitempty"`
	Invite      string  `json:"invite,omitempty"` // METHOD of an invitation (REQUEST, REPLY, CANCEL)
	blob        string
	refs        string
	inReplyTo   string
}

const summaryCols = `id, mailbox_id, uid, date, from_addr, from_name, to_json, cc_json, subject, snippet,
	seen, flagged, answered, draft, attachments, thread_id, size, spam, message_id, blob, refs, in_reply_to, itip`

func scanSummary(row interface{ Scan(...any) error }) (*Summary, error) {
	s := &Summary{}
	var to, cc string
	if err := row.Scan(&s.ID, &s.Mailbox, &s.UID, &s.Date, &s.From.Email, &s.From.Name, &to, &cc, &s.Subject, &s.Snippet,
		&s.Seen, &s.Flagged, &s.Answered, &s.Draft, &s.Attachments, &s.Thread, &s.Size, &s.Spam, &s.MessageID,
		&s.blob, &s.refs, &s.inReplyTo, &s.Invite); err != nil {
		return nil, err
	}
	json.Unmarshal([]byte(to), &s.To)
	json.Unmarshal([]byte(cc), &s.Cc)
	if s.To == nil {
		s.To = []Addr{}
	}
	return s, nil
}

func randID(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// --- blobs ---

func (st *store) mailDir(uid int64) (string, error) {
	u, err := st.h.UserByID(uid)
	if err != nil {
		return "", err
	}
	return st.h.UserDataDir(u, "mail"), nil
}

// writeBlob stores a message file and returns its name relative to the
// user's mail directory.
func (st *store) writeBlob(uid int64, raw []byte) (string, error) {
	dir, err := st.mailDir(uid)
	if err != nil {
		return "", err
	}
	rel := time.Now().UTC().Format("200601") + "/" + randID(12) + ".eml"
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return "", err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		os.Remove(p)
		return "", err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(p)
		return "", err
	}
	return rel, f.Close()
}

func (st *store) blobPath(uid int64, rel string) (string, error) {
	dir, err := st.mailDir(uid)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.FromSlash(rel)), nil
}

func (st *store) readBlob(uid int64, rel string) ([]byte, error) {
	p, err := st.blobPath(uid, rel)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

func (st *store) removeBlob(uid int64, rel string) {
	if p, err := st.blobPath(uid, rel); err == nil {
		os.Remove(p)
	}
}

// usage is the mail storage of a user (counted towards the quota).
func (st *store) usage(uid int64) int64 {
	var n sql.NullInt64
	st.db.QueryRow(`SELECT SUM(size) FROM mail_messages WHERE user_id=?`, uid).Scan(&n)
	return n.Int64
}

// --- mailboxes ---

// ensureMailboxes creates the standard mailboxes of a user.
func (st *store) ensureMailboxes(uid int64) error {
	var n int
	st.db.QueryRow(`SELECT COUNT(*) FROM mail_mailboxes WHERE user_id=? AND special<>''`, uid).Scan(&n)
	if n >= len(defaultBoxes) {
		return nil
	}
	now := time.Now().Unix()
	for _, b := range defaultBoxes {
		if _, err := st.db.Exec(`INSERT INTO mail_mailboxes(user_id, name, special, uidvalidity) VALUES(?, ?, ?, ?)
			ON CONFLICT(user_id, name) DO UPDATE SET special=excluded.special WHERE special=''`, uid, b.name, b.special, now); err != nil {
			return err
		}
	}
	return nil
}

func (st *store) mailboxes(uid int64) ([]Mailbox, error) {
	if err := st.ensureMailboxes(uid); err != nil {
		return nil, err
	}
	rows, err := st.db.Query(`SELECT b.id, b.name, b.special,
		(SELECT COUNT(*) FROM mail_messages m WHERE m.mailbox_id=b.id AND m.seen=0),
		(SELECT COUNT(*) FROM mail_messages m WHERE m.mailbox_id=b.id)
		FROM mail_mailboxes b WHERE b.user_id=?`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	order := map[string]int{}
	for i, b := range defaultBoxes {
		order[b.special] = i
	}
	var out []Mailbox
	for rows.Next() {
		var b Mailbox
		if err := rows.Scan(&b.ID, &b.Name, &b.Special, &b.Unread, &b.Total); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	// Standard mailboxes first (in their usual order), then by name.
	sortBoxes(out, order)
	return out, rows.Err()
}

func sortBoxes(bs []Mailbox, order map[string]int) {
	rank := func(b Mailbox) int {
		if b.Special != "" {
			return order[b.Special]
		}
		return 100
	}
	for i := 1; i < len(bs); i++ {
		for j := i; j > 0; j-- {
			a, b := bs[j-1], bs[j]
			if rank(a) < rank(b) || rank(a) == rank(b) && strings.ToLower(a.Name) <= strings.ToLower(b.Name) {
				break
			}
			bs[j-1], bs[j] = b, a
		}
	}
}

// special returns the id of a standard mailbox.
func (st *store) special(uid int64, special string) (int64, error) {
	if err := st.ensureMailboxes(uid); err != nil {
		return 0, err
	}
	var id int64
	err := st.db.QueryRow(`SELECT id FROM mail_mailboxes WHERE user_id=? AND special=?`, uid, special).Scan(&id)
	return id, err
}

// mailbox checks that a mailbox belongs to the user and returns its special use.
func (st *store) mailbox(uid, id int64) (string, error) {
	var sp string
	err := st.db.QueryRow(`SELECT special FROM mail_mailboxes WHERE id=? AND user_id=?`, id, uid).Scan(&sp)
	if err == sql.ErrNoRows {
		return "", errNotFound
	}
	return sp, err
}

func validBoxName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 || strings.EqualFold(name, "INBOX") {
		return false
	}
	return !strings.ContainsAny(name, "/\\%*\"\r\n\x00")
}

func (st *store) createMailbox(uid int64, name string) (int64, error) {
	name = strings.TrimSpace(name)
	if !validBoxName(name) {
		return 0, errInvalid
	}
	res, err := st.db.Exec(`INSERT INTO mail_mailboxes(user_id, name, uidvalidity) VALUES(?, ?, ?)`, uid, name, time.Now().Unix())
	if err != nil {
		return 0, errInvalid // duplicate name
	}
	return res.LastInsertId()
}

func (st *store) renameMailbox(uid, id int64, name string) error {
	name = strings.TrimSpace(name)
	if sp, err := st.mailbox(uid, id); err != nil {
		return err
	} else if sp != "" || !validBoxName(name) {
		return errInvalid
	}
	// A renamed mailbox is a different mailbox to IMAP clients.
	if _, err := st.db.Exec(`UPDATE mail_mailboxes SET name=?, uidvalidity=uidvalidity+1 WHERE id=? AND user_id=?`, name, id, uid); err != nil {
		return errInvalid
	}
	return nil
}

// deleteMailbox moves the messages to Trash and removes the mailbox.
func (st *store) deleteMailbox(uid, id int64) error {
	if sp, err := st.mailbox(uid, id); err != nil {
		return err
	} else if sp != "" {
		return errInvalid
	}
	trash, err := st.special(uid, boxTrash)
	if err != nil {
		return err
	}
	var ids []int64
	rows, err := st.db.Query(`SELECT id FROM mail_messages WHERE mailbox_id=?`, id)
	if err != nil {
		return err
	}
	for rows.Next() {
		var x int64
		rows.Scan(&x)
		ids = append(ids, x)
	}
	rows.Close()
	if _, err := st.move(uid, ids, trash); err != nil {
		return err
	}
	_, err = st.db.Exec(`DELETE FROM mail_mailboxes WHERE id=? AND user_id=?`, id, uid)
	return err
}

// --- messages ---

// newMessage is a message to be added to a mailbox.
type newMessage struct {
	user    int64
	mailbox int64
	blob    string
	size    int64
	p       *parsed
	seen    bool
	draft   bool
	spam    float64
	auth    string
	// set by IMAP APPEND and COPY
	flagged, answered, deleted bool
	keywords                   string
	received                   int64  // 0: now
	why                        string // spam check reasons (JSON spamWhy)
}

// insert adds a message and returns its summary.
func (st *store) insert(n newMessage) (*Summary, error) {
	tx, err := st.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var uidNext, modseq int64
	if err := tx.QueryRow(`UPDATE mail_mailboxes SET uidnext=uidnext+1, modseq=modseq+1 WHERE id=? AND user_id=?
		RETURNING uidnext-1, modseq`, n.mailbox, n.user).Scan(&uidNext, &modseq); err != nil {
		return nil, err
	}
	p := n.p
	received := n.received
	if received == 0 {
		received = time.Now().Unix()
	}
	thread := st.findThread(tx, n.user, p)
	to, _ := json.Marshal(p.to)
	cc, _ := json.Marshal(p.cc)
	res, err := tx.Exec(`INSERT INTO mail_messages(user_id, mailbox_id, uid, modseq, blob, size, received, date, message_id,
		in_reply_to, refs, thread_id, subject, from_addr, from_name, to_json, cc_json, snippet, attachments, seen, draft, spam, auth, itip,
		flagged, answered, deleted, keywords, spam_why)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.user, n.mailbox, uidNext, modseq, n.blob, n.size, received, p.date.Unix(), p.messageID,
		p.inReplyTo, strings.Join(p.refs, " "), thread, p.subject, p.from.Email, p.from.Name, string(to), string(cc),
		p.snippet, p.attachments, n.seen, n.draft, n.spam, n.auth, p.itip,
		n.flagged, n.answered, n.deleted, n.keywords, n.why)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	if thread == 0 {
		thread = id
		if _, err := tx.Exec(`UPDATE mail_messages SET thread_id=? WHERE id=?`, id, id); err != nil {
			return nil, err
		}
	}
	// Replies that arrived before this message join its thread.
	if p.messageID != "" {
		if _, err := tx.Exec(`UPDATE mail_messages SET thread_id=? WHERE user_id=? AND thread_id<>? AND
			(in_reply_to=? OR (' ' || refs || ' ') LIKE ? ESCAPE '\')`,
			thread, n.user, thread, p.messageID, "% "+likeEscape(p.messageID)+" %"); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(`INSERT INTO mail_fts(rowid, subject, addrs, body) VALUES(?, ?, ?, ?)`,
		id, p.subject, p.addrText(), p.text); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return st.get(n.user, id)
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// findThread returns the thread of the messages this one refers to (0: new thread).
func (st *store) findThread(tx *sql.Tx, uid int64, p *parsed) int64 {
	ids := append([]string{}, p.refs...)
	if p.inReplyTo != "" {
		ids = append(ids, p.inReplyTo)
	}
	if p.messageID != "" {
		ids = append(ids, p.messageID) // a copy of the same message (Sent + local delivery)
	}
	// Newest reference first.
	for i := len(ids) - 1; i >= 0; i-- {
		var t int64
		if tx.QueryRow(`SELECT thread_id FROM mail_messages WHERE user_id=? AND message_id=? AND thread_id<>0 LIMIT 1`,
			uid, ids[i]).Scan(&t) == nil {
			return t
		}
	}
	return 0
}

func (st *store) get(uid, id int64) (*Summary, error) {
	s, err := scanSummary(st.db.QueryRow(`SELECT `+summaryCols+` FROM mail_messages WHERE id=? AND user_id=?`, id, uid))
	if err == sql.ErrNoRows {
		return nil, errNotFound
	}
	return s, err
}

// cursor pages through a list: messages older than (date, id).
type cursor struct{ date, id int64 }

func parseCursor(s string) cursor {
	d, i, ok := strings.Cut(s, ":")
	if !ok {
		return cursor{}
	}
	c := cursor{}
	c.date, _ = strconv.ParseInt(d, 10, 64)
	c.id, _ = strconv.ParseInt(i, 10, 64)
	return c
}

func (c cursor) String() string {
	return strconv.FormatInt(c.date, 10) + ":" + strconv.FormatInt(c.id, 10)
}

func (st *store) list(uid, mailbox int64, before cursor, limit int) ([]*Summary, string, error) {
	q := `SELECT ` + summaryCols + ` FROM mail_messages WHERE mailbox_id=? AND user_id=?`
	args := []any{mailbox, uid}
	if before.id > 0 {
		q += ` AND (date < ? OR date = ? AND id < ?)`
		args = append(args, before.date, before.date, before.id)
	}
	q += ` ORDER BY date DESC, id DESC LIMIT ?`
	args = append(args, limit+1)
	return st.query(q, args, limit)
}

func (st *store) query(q string, args []any, limit int) ([]*Summary, string, error) {
	rows, err := st.db.Query(q, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []*Summary{}
	for rows.Next() {
		s, err := scanSummary(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, s)
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[limit-1]
		next = cursor{last.Date, last.ID}.String()
	}
	return out, next, rows.Err()
}

// ftsQuery turns user input into an FTS5 query: every word must match
// (as a prefix), quoted so no FTS syntax gets through.
func ftsQuery(q string) string {
	var parts []string
	for _, w := range strings.Fields(q) {
		w = strings.ReplaceAll(w, `"`, "")
		if w == "" {
			continue
		}
		parts = append(parts, `"`+w+`"*`)
		if len(parts) == 10 {
			break
		}
	}
	return strings.Join(parts, " ")
}

// search finds messages in one mailbox, or (mailbox 0) in all but Junk and Trash.
func (st *store) search(uid, mailbox int64, text string, before cursor, limit int) ([]*Summary, string, error) {
	fq := ftsQuery(text)
	if fq == "" {
		return []*Summary{}, "", nil
	}
	q := `SELECT ` + summaryCols + ` FROM mail_messages WHERE user_id=? AND id IN (SELECT rowid FROM mail_fts WHERE mail_fts MATCH ?)`
	args := []any{uid, fq}
	if mailbox > 0 {
		q += ` AND mailbox_id=?`
		args = append(args, mailbox)
	} else {
		q += ` AND mailbox_id NOT IN (SELECT id FROM mail_mailboxes WHERE user_id=? AND special IN ('junk', 'trash'))`
		args = append(args, uid)
	}
	if before.id > 0 {
		q += ` AND (date < ? OR date = ? AND id < ?)`
		args = append(args, before.date, before.date, before.id)
	}
	q += ` ORDER BY date DESC, id DESC LIMIT ?`
	args = append(args, limit+1)
	return st.query(q, args, limit)
}

// thread returns the messages of a thread, oldest first. Messages in Trash
// and Junk are left out unless the thread is opened from there.
func (st *store) thread(uid, thread int64, withHidden bool) ([]*Summary, error) {
	q := `SELECT ` + summaryCols + ` FROM mail_messages WHERE user_id=? AND thread_id=?`
	args := []any{uid, thread}
	if !withHidden {
		q += ` AND mailbox_id NOT IN (SELECT id FROM mail_mailboxes WHERE user_id=? AND special IN ('junk', 'trash'))`
		args = append(args, uid)
	}
	out, _, err := st.query(q+` ORDER BY date, id LIMIT 201`, args, 200)
	return out, err
}

// owned filters ids down to the user's messages.
func (st *store) owned(uid int64, ids []int64) ([]*Summary, error) {
	var out []*Summary
	for _, id := range ids {
		s, err := st.get(uid, id)
		if err == errNotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// setFlags changes flags (nil = unchanged) and returns the changed messages.
func (st *store) setFlags(uid int64, ids []int64, seen, flagged, answered *bool) ([]*Summary, error) {
	msgs, err := st.owned(uid, ids)
	if err != nil {
		return nil, err
	}
	tx, err := st.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var changed []*Summary
	for _, s := range msgs {
		ns, nf, na := s.Seen, s.Flagged, s.Answered
		if seen != nil {
			ns = *seen
		}
		if flagged != nil {
			nf = *flagged
		}
		if answered != nil {
			na = *answered
		}
		if ns == s.Seen && nf == s.Flagged && na == s.Answered {
			continue
		}
		var modseq int64
		if err := tx.QueryRow(`UPDATE mail_mailboxes SET modseq=modseq+1 WHERE id=? RETURNING modseq`, s.Mailbox).Scan(&modseq); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`UPDATE mail_messages SET seen=?, flagged=?, answered=?, modseq=? WHERE id=?`, ns, nf, na, modseq, s.ID); err != nil {
			return nil, err
		}
		s.Seen, s.Flagged, s.Answered = ns, nf, na
		changed = append(changed, s)
	}
	return changed, tx.Commit()
}

// move puts messages into another mailbox (new UIDs there).
func (st *store) move(uid int64, ids []int64, target int64) ([]*Summary, error) {
	if _, err := st.mailbox(uid, target); err != nil {
		return nil, err
	}
	msgs, err := st.owned(uid, ids)
	if err != nil {
		return nil, err
	}
	tx, err := st.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var moved []*Summary
	now := time.Now().Unix()
	for _, s := range msgs {
		if s.Mailbox == target {
			continue
		}
		if _, err := tx.Exec(`UPDATE mail_mailboxes SET modseq=modseq+1 WHERE id=?`, s.Mailbox); err != nil {
			return nil, err
		}
		var newUID, modseq int64
		if err := tx.QueryRow(`UPDATE mail_mailboxes SET uidnext=uidnext+1, modseq=modseq+1 WHERE id=? RETURNING uidnext-1, modseq`,
			target).Scan(&newUID, &modseq); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`UPDATE mail_messages SET mailbox_id=?, uid=?, modseq=?, moved=? WHERE id=?`,
			target, newUID, modseq, now, s.ID); err != nil {
			return nil, err
		}
		s.Mailbox, s.UID = target, newUID
		moved = append(moved, s)
	}
	return moved, tx.Commit()
}

// remove deletes messages for good.
func (st *store) remove(uid int64, ids []int64) ([]*Summary, error) {
	msgs, err := st.owned(uid, ids)
	if err != nil {
		return nil, err
	}
	tx, err := st.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, s := range msgs {
		if _, err := tx.Exec(`UPDATE mail_mailboxes SET modseq=modseq+1 WHERE id=?`, s.Mailbox); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM mail_messages WHERE id=?`, s.ID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM mail_fts WHERE rowid=?`, s.ID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for _, s := range msgs {
		st.removeBlob(uid, s.blob)
	}
	return msgs, nil
}

// purgeOld deletes messages that were moved to Trash or Junk (or arrived
// in Junk) before cutoff.
func (st *store) purgeOld(cutoff int64) error {
	rows, err := st.db.Query(`SELECT m.user_id, m.id FROM mail_messages m JOIN mail_mailboxes b ON b.id=m.mailbox_id
		WHERE b.special IN ('trash', 'junk') AND MAX(m.moved, m.received) < ?`, cutoff)
	if err != nil {
		return err
	}
	byUser := map[int64][]int64{}
	for rows.Next() {
		var u, id int64
		rows.Scan(&u, &id)
		byUser[u] = append(byUser[u], id)
	}
	rows.Close()
	for u, ids := range byUser {
		if _, err := st.remove(u, ids); err != nil {
			return err
		}
	}
	return nil
}

// recentAddresses suggests addresses the user exchanged mail with.
func (st *store) recentAddresses(uid int64, q string, limit int) ([]Addr, error) {
	q = "%" + likeEscape(strings.ToLower(q)) + "%"
	rows, err := st.db.Query(`SELECT from_addr, from_name, to_json, cc_json FROM mail_messages WHERE user_id=?
		AND (lower(from_addr) LIKE ? ESCAPE '\' OR lower(from_name) LIKE ? ESCAPE '\' OR lower(to_json) LIKE ? ESCAPE '\' OR lower(cc_json) LIKE ? ESCAPE '\')
		ORDER BY date DESC LIMIT 300`, uid, q, q, q, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	out := []Addr{}
	needle := strings.Trim(q, "%")
	needle = strings.NewReplacer(`\\`, `\`, `\%`, `%`, `\_`, `_`).Replace(needle)
	add := func(a Addr) {
		k := strings.ToLower(a.Email)
		if a.Email == "" || seen[k] || len(out) >= limit {
			return
		}
		if !strings.Contains(k, needle) && !strings.Contains(strings.ToLower(a.Name), needle) {
			return
		}
		seen[k] = true
		out = append(out, a)
	}
	for rows.Next() {
		var fa, fn, to, cc string
		rows.Scan(&fa, &fn, &to, &cc)
		add(Addr{fn, fa})
		var list []Addr
		json.Unmarshal([]byte(to), &list)
		var ccs []Addr
		json.Unmarshal([]byte(cc), &ccs)
		for _, a := range append(list, ccs...) {
			add(a)
		}
	}
	return out, rows.Err()
}

// --- aliases ---

func (st *store) addAlias(address string, uid int64) error {
	_, err := st.db.Exec(`INSERT INTO mail_aliases(address, user_id) VALUES(?, ?)
		ON CONFLICT(address) DO UPDATE SET user_id=excluded.user_id`, strings.ToLower(address), uid)
	return err
}

func (st *store) deleteAlias(address string) (bool, error) {
	res, err := st.db.Exec(`DELETE FROM mail_aliases WHERE address=?`, strings.ToLower(address))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// AliasEntry is an alias and the account it delivers to.
type AliasEntry struct {
	Address string
	UserID  int64
}

func (st *store) aliases() ([]AliasEntry, error) {
	rows, err := st.db.Query(`SELECT address, user_id FROM mail_aliases ORDER BY address`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AliasEntry
	for rows.Next() {
		var a AliasEntry
		rows.Scan(&a.Address, &a.UserID)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (st *store) aliasesOf(uid int64) []string {
	rows, err := st.db.Query(`SELECT address FROM mail_aliases WHERE user_id=? ORDER BY address`, uid)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		rows.Scan(&a)
		out = append(out, a)
	}
	return out
}

func (st *store) aliasUser(address string) (int64, bool) {
	var uid int64
	err := st.db.QueryRow(`SELECT user_id FROM mail_aliases WHERE address=?`, strings.ToLower(address)).Scan(&uid)
	return uid, err == nil
}

// --- uploads (attachments while composing) ---

func (st *store) putUpload(uid int64, name, typ string, data []byte) (string, error) {
	id := randID(12)
	_, err := st.db.Exec(`INSERT INTO mail_uploads(id, user_id, name, type, data, created) VALUES(?, ?, ?, ?, ?, ?)`,
		id, uid, name, typ, data, time.Now().Unix())
	return id, err
}

func (st *store) upload(uid int64, id string) (name, typ string, data []byte, err error) {
	err = st.db.QueryRow(`SELECT name, type, data FROM mail_uploads WHERE id=? AND user_id=?`, id, uid).Scan(&name, &typ, &data)
	if err == sql.ErrNoRows {
		err = errNotFound
	}
	return
}

// --- outbox ---

type outItem struct {
	id       int64
	user     int64
	envFrom  string
	rcpts    []string
	data     []byte
	subject  string
	created  int64
	attempts int
}

func (st *store) queue(uid int64, envFrom string, rcpts []string, data []byte, subject string) error {
	r, _ := json.Marshal(rcpts)
	now := time.Now().Unix()
	_, err := st.db.Exec(`INSERT INTO mail_outbox(user_id, env_from, rcpts, data, subject, created, next_try) VALUES(?, ?, ?, ?, ?, ?, ?)`,
		uid, envFrom, string(r), data, subject, now, now)
	return err
}

func (st *store) due(now int64) ([]outItem, error) {
	rows, err := st.db.Query(`SELECT id, user_id, env_from, rcpts, data, subject, created, attempts FROM mail_outbox
		WHERE next_try <= ? ORDER BY next_try LIMIT 50`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []outItem
	for rows.Next() {
		var it outItem
		var r string
		if err := rows.Scan(&it.id, &it.user, &it.envFrom, &r, &it.data, &it.subject, &it.created, &it.attempts); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(r), &it.rcpts)
		out = append(out, it)
	}
	return out, rows.Err()
}

// pending lists the user's queued messages (shown in the client).
func (st *store) pending(uid int64) ([]map[string]any, error) {
	rows, err := st.db.Query(`SELECT id, rcpts, subject, created, attempts, next_try, last_error FROM mail_outbox WHERE user_id=? ORDER BY created`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, created, next int64
		var attempts int
		var r, subj, lastErr string
		rows.Scan(&id, &r, &subj, &created, &attempts, &next, &lastErr)
		var rc []string
		json.Unmarshal([]byte(r), &rc)
		out = append(out, map[string]any{"id": id, "to": rc, "subject": subj, "created": created,
			"attempts": attempts, "nextTry": next, "error": lastErr})
	}
	return out, rows.Err()
}
