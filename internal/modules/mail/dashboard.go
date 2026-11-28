package mail

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"

	"talanor/internal/server"
)

// The Mail card of the dashboard: unread messages in the Inbox.

func (m *Module) addDashboard(h *server.Host) {
	h.AddDashboard(server.DashboardCard{ID: "mail", Title: "Mail", Order: 20, Link: appPath, LinkText: "Inbox", Load: m.dashboard})
}

func (m *Module) dashboard(ctx context.Context, u *server.User) (*server.DashboardContent, error) {
	if u.Limited {
		return nil, nil // no mailbox
	}
	if err := m.st.ensureMailboxes(u.ID); err != nil {
		return nil, err
	}
	var inbox int64
	if err := m.st.db.QueryRowContext(ctx, `SELECT id FROM mail_mailboxes WHERE user_id=? AND special=?`, u.ID, boxInbox).Scan(&inbox); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	var unread int
	if err := m.st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mail_messages WHERE mailbox_id=? AND seen=0 AND deleted=0`, inbox).Scan(&unread); err != nil {
		return nil, err
	}
	out := &server.DashboardContent{Empty: "No new mail."}
	if unread == 0 {
		return out, nil
	}
	out.Badge = strconv.Itoa(unread) + " unread"
	word := "unread mails"
	if unread == 1 {
		word = "unread mail"
	}
	out.Facts = []server.DashboardFact{{N: unread, Text: word, Link: appPath}}
	rows, err := m.st.db.QueryContext(ctx, `SELECT id, date, from_name, from_addr, subject, snippet FROM mail_messages
		WHERE mailbox_id=? AND seen=0 AND deleted=0 ORDER BY date DESC, id DESC LIMIT 4`, inbox)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := time.Now().In(m.h.UserTimezone(u))
	for rows.Next() {
		var id, date int64
		var name, addr, subject, snippet string
		if err := rows.Scan(&id, &date, &name, &addr, &subject, &snippet); err != nil {
			return nil, err
		}
		from := strings.TrimSpace(name)
		if from == "" {
			from = addr
		}
		if subject == "" {
			subject = "(no subject)"
		}
		text := subject
		if sn := strings.Join(strings.Fields(snippet), " "); sn != "" {
			text += " · " + sn
		}
		out.Items = append(out.Items, server.DashboardItem{
			Title: from, Text: text, Time: server.ShortTime(time.Unix(date, 0), now), Unread: true,
			Link:     appPath + "#box/" + strconv.FormatInt(inbox, 10) + "/" + strconv.FormatInt(id, 10),
			Initials: server.Initials(from), Color: server.AvatarColor(addr),
		})
	}
	return out, rows.Err()
}
