package mail

import (
	"context"
	"encoding/json"
	"errors"
	"net/textproto"
	"strings"
	"time"

	"talanor/internal/server"
)

// Outgoing mail to other domains waits in mail_outbox until the smarthost
// took it. Temporary failures are retried with growing pauses for up to
// three days; permanent ones (5xx) and expired messages produce a failure
// notice in the sender's Inbox.

const outboxLifetime = 3 * 24 * time.Hour

func backoff(attempts int) time.Duration {
	d := time.Minute << min(attempts, 9) // 2, 4, 8 … minutes
	return min(d, 4*time.Hour)
}

func permanent(err error) bool {
	var te *textproto.Error
	return errors.As(err, &te) && te.Code >= 500
}

func (m *Module) processOutbox(ctx context.Context) {
	m.sendMu.Lock()
	defer m.sendMu.Unlock()
	items, err := m.st.due(time.Now().Unix())
	if err != nil {
		m.h.Logf("outbox: %v", err)
		return
	}
	for _, it := range items {
		if ctx.Err() != nil {
			return
		}
		m.sendItem(it)
	}
}

func (m *Module) sendItem(it outItem) {
	u, err := m.h.UserByID(it.user)
	if err != nil {
		m.st.db.Exec(`DELETE FROM mail_outbox WHERE id=?`, it.id)
		return
	}
	now := time.Now()
	if !m.h.MailConfigured() {
		m.retry(it, it.rcpts, "No SMTP server is configured for outgoing mail.", now)
		return
	}
	err = m.h.SendRaw(it.envFrom, it.rcpts, it.data)
	if err == nil {
		m.st.db.Exec(`DELETE FROM mail_outbox WHERE id=?`, it.id)
		m.hub.send(it.user, "outbox", nil)
		return
	}
	m.h.Logf("outbox: message %d (%s): %v", it.id, u.Username, err)
	var failed []string // permanently refused
	var later []string  // to try again
	reasons := []string{}
	var re *server.RcptError
	if errors.As(err, &re) {
		for i, r := range re.Rcpts {
			if permanent(re.Errs[i]) {
				failed = append(failed, r)
				reasons = append(reasons, r+": "+re.Errs[i].Error())
			} else {
				later = append(later, r)
			}
		}
		// Recipients that were not refused got the message (unless
		// nobody was accepted, which RcptError reports as all refused).
	} else if permanent(err) {
		failed = it.rcpts
		reasons = append(reasons, err.Error())
	} else {
		later = it.rcpts
	}
	if len(later) > 0 && now.Sub(time.Unix(it.created, 0)) > outboxLifetime {
		failed = append(failed, later...)
		reasons = append(reasons, "Delivery was retried for three days without success: "+err.Error())
		later = nil
	}
	if len(failed) > 0 {
		m.bounce(u, it.subject, failed, strings.Join(reasons, "\n"))
	}
	if len(later) > 0 {
		m.retry(it, later, err.Error(), now)
		return
	}
	m.st.db.Exec(`DELETE FROM mail_outbox WHERE id=?`, it.id)
	m.hub.send(it.user, "outbox", nil)
}

func (m *Module) retry(it outItem, rcpts []string, reason string, now time.Time) {
	r, _ := json.Marshal(rcpts)
	m.st.db.Exec(`UPDATE mail_outbox SET rcpts=?, attempts=attempts+1, next_try=?, last_error=? WHERE id=?`,
		string(r), now.Add(backoff(it.attempts)).Unix(), reason, it.id)
	m.hub.send(it.user, "outbox", nil)
}
