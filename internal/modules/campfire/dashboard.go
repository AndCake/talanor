package campfire

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	"talanor/internal/server"
)

// The Chat card of the dashboard: a huddle going on, then direct messages
// and mentions, then rooms with new messages.

func (m *Module) addDashboard(h *server.Host) {
	h.AddDashboard(server.DashboardCard{ID: "chat", Title: "Chat", Order: 30, Link: appPath, LinkText: "Open", Load: m.dashboard})
}

func (m *Module) dashboard(ctx context.Context, u *server.User) (*server.DashboardContent, error) {
	rooms, err := m.st.rooms(u)
	if err != nil {
		return nil, err
	}
	names := map[int64]string{}
	name := func(id int64) string {
		if n, ok := names[id]; ok {
			return n
		}
		n := "Someone"
		if x, err := m.h.UserByID(id); err == nil && x != nil {
			n = x.DisplayName
			if n == "" {
				n = x.Username
			}
		}
		names[id] = n
		return n
	}
	title := func(r *Room) string {
		if r.Kind != kindDirect {
			if r.Kind == kindOpen {
				return "#" + r.Name
			}
			return r.Name
		}
		var others []string
		for _, id := range r.Members {
			if id != u.ID {
				others = append(others, name(id))
			}
		}
		if len(others) == 0 {
			return "Your notes"
		}
		return strings.Join(others, ", ")
	}
	out := &server.DashboardContent{Empty: "No new messages."}
	byID := map[int64]*Room{}
	for _, r := range rooms {
		byID[r.ID] = r
	}
	// A huddle going on.
	huddles := m.sfu.states(func(room int64) bool { return byID[room] != nil })
	sort.Slice(huddles, func(i, j int) bool { return len(huddles[i].Participants) > len(huddles[j].Participants) })
	for _, hs := range huddles {
		r := byID[hs.Room]
		if r.Notify == notifyInvisible || len(hs.Participants) == 0 {
			continue
		}
		var who []string
		in := false
		for _, p := range hs.Participants {
			if p.User == u.ID {
				in = true
			}
			if len(who) < 2 {
				who = append(who, firstName(name(p.User)))
			}
		}
		text := strings.Join(who, ", ")
		if n := len(hs.Participants) - len(who); n > 0 {
			text += " + " + strconv.Itoa(n)
		}
		button := "Join"
		if in {
			button = "Open"
		}
		label := title(r)
		out.Live = &server.DashboardLive{Title: label + " huddle", Text: text, Button: button, Link: appPath + "#room=" + strconv.FormatInt(r.ID, 10)}
		out.Facts = append(out.Facts, server.DashboardFact{Live: true, Text: "Huddle live in " + label, Link: out.Live.Link})
		break
	}
	// Unread conversations: for you (direct, mentions) first, then the latest.
	var unread []*Room
	total, forYou := 0, 0
	for _, r := range rooms {
		if r.Unread == 0 || r.self() || r.Notify == notifyInvisible {
			continue
		}
		unread = append(unread, r)
		total += r.Unread
		if r.Mentioned {
			forYou++
		}
	}
	sort.SliceStable(unread, func(i, j int) bool {
		if unread[i].Mentioned != unread[j].Mentioned {
			return unread[i].Mentioned
		}
		return unread[i].LastAt > unread[j].LastAt
	})
	if total > 0 {
		out.Badge = strconv.Itoa(total) + " new"
		if total >= 100 {
			out.Badge = "99+ new"
		}
	}
	if forYou > 0 {
		out.Facts = append(out.Facts, server.DashboardFact{N: forYou, Text: "for you in Chat", Link: appPath})
	}
	now := time.Now().In(m.h.UserTimezone(u))
	for _, r := range unread {
		if len(out.Items) == 4 {
			break
		}
		if ctx.Err() != nil {
			return out, nil
		}
		link := appPath + "#room=" + strconv.FormatInt(r.ID, 10)
		it := server.DashboardItem{Link: link, Time: server.ShortTime(time.UnixMilli(r.LastAt), now), Unread: r.Mentioned}
		switch {
		case r.Kind == kindDirect:
			it.Title = title(r)
			it.Initials, it.Color = server.Initials(it.Title), server.AvatarColor(it.Title)
			if author, body := m.latest(r.ID, r.LastRead, ""); body != "" {
				it.Text = body
				if len(r.Members) > 2 {
					it.Text = firstName(author) + ": " + body
				}
			}
		case r.Mentioned:
			it.Mark = "@"
			author, body := m.latest(r.ID, r.LastRead, "%@"+likeEscape(u.Username)+"%")
			it.Title = title(r)
			if author != "" {
				it.Title += " · " + firstName(author)
			}
			it.Text = body
		default:
			it.Mark = "#"
			it.Title = strings.TrimPrefix(title(r), "#")
			it.Text = strconv.Itoa(r.Unread) + " new"
			if r.Unread >= 100 {
				it.Text = "99+ new"
			}
			if author, body := m.latest(r.ID, r.LastRead, ""); body != "" {
				it.Text += " · " + firstName(author) + ": " + body
			}
		}
		out.Items = append(out.Items, it)
	}
	return out, nil
}

// latest is the newest message after id in a room (matching like when given).
func (m *Module) latest(room, after int64, like string) (author, body string) {
	q := `SELECT author, body FROM campfire_messages WHERE room_id=? AND id>? AND kind=''`
	args := []any{room, after}
	if like != "" {
		q += ` AND body LIKE ? ESCAPE '\'`
		args = append(args, like)
	}
	m.st.db.QueryRow(q+` ORDER BY id DESC LIMIT 1`, args...).Scan(&author, &body)
	return author, oneLine(body, 120)
}

func firstName(n string) string {
	if f := strings.Fields(n); len(f) > 0 {
		return f[0]
	}
	return n
}
