package campfire

import (
	"context"
	"fmt"
	"mime"
	"strconv"
	"strings"
	"time"

	"talanor/internal/server"
)

// Email about missed messages (like Slack): when someone was written to
// (a direct message or an @mention) and has not read it after a few
// minutes, they get one email per round with what they missed. Nothing is
// sent while they are online, for rooms they muted, for messages they read
// meanwhile (on any device) or older than a day. Everyone can turn it off
// in their profile; it needs outgoing email and an address for the account.

const (
	emailDelay  = 5 * time.Minute
	emailWindow = 24 * time.Hour
	emailMaxMsg = 8 // messages per room in one email
)

var emailSchema = `
CREATE TABLE IF NOT EXISTS campfire_mailprefs (
  user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  email   INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS campfire_mailed (
  room_id INTEGER NOT NULL REFERENCES campfire_rooms(id) ON DELETE CASCADE,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  last_id INTEGER NOT NULL,                  -- messages up to here were mailed (or skipped)
  PRIMARY KEY (room_id, user_id)
);`

// emailOn tells whether the person wants emails (the default).
func (st *store) emailOn(uid int64) bool {
	var v int
	if st.db.QueryRow(`SELECT email FROM campfire_mailprefs WHERE user_id=?`, uid).Scan(&v) != nil {
		return true
	}
	return v != 0
}

func (st *store) setEmail(uid int64, on bool) error {
	v := 0
	if on {
		v = 1
	}
	_, err := st.db.Exec(`INSERT INTO campfire_mailprefs(user_id, email) VALUES(?,?)
		ON CONFLICT(user_id) DO UPDATE SET email=excluded.email`, uid, v)
	return err
}

type missed struct {
	room *Room
	msgs []*Message
	more int
}

// emailMissed sends the emails that are due at now.
func (m *Module) emailMissed(now time.Time) {
	if !m.h.MailConfigured() {
		return
	}
	users, err := m.h.Users()
	if err != nil {
		return
	}
	for _, u := range users {
		if m.hub.presence(u.ID) == presenceOnline || !m.st.emailOn(u.ID) {
			continue
		}
		to := m.h.NotifyAddress(u)
		if to == "" {
			continue
		}
		list, marks := m.missedFor(u, now)
		if len(list) == 0 {
			if len(marks) > 0 {
				m.st.markMailed(u.ID, marks)
			}
			continue
		}
		subject, body := m.emailText(list)
		if err := m.h.SendMail(to, mime.QEncoding.Encode("utf-8", subject), body); err != nil {
			m.h.Logf("chat email to %s: %v", u.Username, err)
			continue // tried again next round
		}
		m.st.markMailed(u.ID, marks)
	}
}

func (st *store) markMailed(uid int64, marks map[int64]int64) {
	for room, id := range marks {
		st.db.Exec(`INSERT INTO campfire_mailed(room_id, user_id, last_id) VALUES(?,?,?)
			ON CONFLICT(room_id, user_id) DO UPDATE SET last_id=max(last_id, excluded.last_id)`, room, uid, id)
	}
}

// missedFor finds what u missed: the rooms with the messages worth an
// email, and per room the id up to which the messages are handled.
func (m *Module) missedFor(u *server.User, now time.Time) ([]missed, map[int64]int64) {
	rooms, err := m.st.rooms(u)
	if err != nil {
		return nil, nil
	}
	marks := map[int64]int64{}
	var out []missed
	from, to := now.Add(-emailWindow).UnixMilli(), now.Add(-emailDelay).UnixMilli()
	for _, r := range rooms {
		if r.Unread == 0 || r.self() || r.Notify == notifyNothing || r.Notify == notifyInvisible {
			continue
		}
		var mailed int64
		m.st.db.QueryRow(`SELECT last_id FROM campfire_mailed WHERE room_id=? AND user_id=?`, r.ID, u.ID).Scan(&mailed)
		after := max(r.LastRead, mailed)
		rows, err := m.st.db.Query(`SELECT id FROM campfire_messages WHERE room_id=? AND id>? AND kind=''
			AND (user_id IS NULL OR user_id!=?) AND created>=? AND created<=? ORDER BY id`, r.ID, after, u.ID, from, to)
		if err != nil {
			continue
		}
		var ids []int64
		for rows.Next() {
			var id int64
			rows.Scan(&id)
			ids = append(ids, id)
		}
		rows.Close()
		var hit []*Message
		for _, id := range ids {
			msg, err := m.st.message(id)
			if err != nil {
				continue
			}
			if r.Kind == kindDirect && r.Notify != notifyMentions || mentions(msg.Body)[strings.ToLower(u.Username)] {
				hit = append(hit, msg)
			}
		}
		if len(ids) > 0 {
			marks[r.ID] = ids[len(ids)-1]
		}
		if len(hit) == 0 {
			continue
		}
		mm := missed{room: r, msgs: hit}
		if len(hit) > emailMaxMsg {
			mm.more, mm.msgs = len(hit)-emailMaxMsg, hit[len(hit)-emailMaxMsg:]
		}
		out = append(out, mm)
	}
	return out, marks
}

func (m *Module) emailText(list []missed) (subject, body string) {
	total := 0
	for _, l := range list {
		total += len(l.msgs) + l.more
	}
	if len(list) == 1 && len(list[0].msgs) == 1 {
		msg := list[0].msgs[0]
		subject = msg.Author + " wrote to you"
		if list[0].room.Kind != kindDirect {
			subject = msg.Author + " mentioned you in " + list[0].room.Name
		}
	} else {
		subject = fmt.Sprintf("%d new messages for you in %s", total, m.h.ServerName())
		if total == 1 {
			subject = "A new message for you in " + m.h.ServerName()
		}
	}
	var b strings.Builder
	b.WriteString("You have messages in " + m.h.ServerName() + " Chat that you have not read yet.\n")
	for _, l := range list {
		b.WriteString("\n")
		if l.room.Kind == kindDirect {
			b.WriteString("Direct messages\n")
		} else {
			b.WriteString(l.room.Name + "\n")
		}
		if l.more > 0 {
			fmt.Fprintf(&b, "  … and %d earlier\n", l.more)
		}
		for _, msg := range l.msgs {
			text := snippet(msg.Body, 300)
			if text == "" && len(msg.Files) > 0 {
				text = "Sent a file: " + msg.Files[0].Name
			}
			fmt.Fprintf(&b, "  %s: %s\n", msg.Author, text)
		}
		if link := m.h.AbsURL(appPath) + "#room=" + strconv.FormatInt(l.room.ID, 10); m.h.AbsURL(appPath) != "" {
			b.WriteString("  " + link + "\n")
		}
	}
	b.WriteString("\nYou get these emails only for direct messages and @mentions, and only while you are away.\n" +
		"Turn them off in your profile in Chat (click your picture).\n")
	return subject, b.String()
}

func (m *Module) startEmail() {
	m.h.Every(time.Minute, func(context.Context) { m.emailMissed(time.Now()) })
}
