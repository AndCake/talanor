package mail

import (
	"encoding/json"
	"errors"
	"sync"

	"talanor/internal/server"
)

// EventReceived is published when a message arrives in someone's Inbox
// (Data: *Summary).
const EventReceived = "mail.received"

var errQuota = errors.New("not enough storage space")

type deliverOpts struct {
	spam  float64
	auth  string
	why   string // JSON spamWhy
	seen  bool
	draft bool
}

// deliver stores a message in one of the user's standard mailboxes.
func (m *Module) deliver(u *server.User, special string, raw []byte, o deliverOpts) (*Summary, error) {
	box, err := m.st.special(u.ID, special)
	if err != nil {
		return nil, err
	}
	s, err := m.deliverTo(u, box, raw, o)
	if err == nil && special == boxInbox && s.Invite != "" {
		// Invitations, answers and cancellations go into the calendar
		// (only when they come from the organizer / that guest).
		if ics := calendarPart(raw); ics != nil {
			if _, err := m.h.Calendar(u).Process(ics, s.From.Email); err != nil {
				m.h.Logf("invitation for %s: %v", u.Username, err)
			}
		}
	}
	if err == nil && special == boxInbox && !o.seen {
		m.h.Events().Publish(server.Event{Topic: EventReceived, UserID: u.ID, Source: "mail", Data: s})
	}
	return s, err
}

func (m *Module) deliverTo(u *server.User, box int64, raw []byte, o deliverOpts) (*Summary, error) {
	if free := m.h.QuotaAvailable(u); free >= 0 && int64(len(raw)) > free {
		return nil, errQuota
	}
	blob, err := m.st.writeBlob(u.ID, raw)
	if err != nil {
		return nil, err
	}
	s, err := m.st.insert(newMessage{user: u.ID, mailbox: box, blob: blob, size: int64(len(raw)),
		p: parseMessage(raw), seen: o.seen, draft: o.draft, spam: o.spam, auth: o.auth, why: o.why})
	if err != nil {
		m.st.removeBlob(u.ID, blob)
		return nil, err
	}
	m.hub.send(u.ID, "added", s)
	return s, nil
}

// --- live updates (one Server-Sent Events stream per tab) ---

type hub struct {
	mu       sync.Mutex
	clients  map[int64]map[chan []byte]bool
	watchers map[int64]map[chan struct{}]bool // IMAP sessions in IDLE
}

func newHub() *hub {
	return &hub{clients: map[int64]map[chan []byte]bool{}, watchers: map[int64]map[chan struct{}]bool{}}
}

// watch returns a channel that is signalled whenever something changes in
// the user's mail (every send); IMAP IDLE waits on it.
func (h *hub) watch(uid int64) chan struct{} {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.watchers[uid] == nil {
		h.watchers[uid] = map[chan struct{}]bool{}
	}
	h.watchers[uid][ch] = true
	return ch
}

func (h *hub) unwatch(uid int64, ch chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.watchers[uid], ch)
	if len(h.watchers[uid]) == 0 {
		delete(h.watchers, uid)
	}
}

func (h *hub) join(uid int64) chan []byte {
	ch := make(chan []byte, 64)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients[uid] == nil {
		h.clients[uid] = map[chan []byte]bool{}
	}
	h.clients[uid][ch] = true
	return ch
}

func (h *hub) leave(uid int64, ch chan []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(uid, ch)
}

func (h *hub) dropLocked(uid int64, ch chan []byte) {
	if !h.clients[uid][ch] {
		return
	}
	delete(h.clients[uid], ch)
	close(ch)
	if len(h.clients[uid]) == 0 {
		delete(h.clients, uid)
	}
}

// send delivers an event to all tabs of a user; a tab that cannot keep up
// is disconnected (it reconnects and reloads).
func (h *hub) send(uid int64, name string, v any) {
	b, _ := json.Marshal(v)
	msg := []byte("event: " + name + "\ndata: " + string(b) + "\n\n")
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.clients[uid] {
		select {
		case ch <- msg:
		default:
			h.dropLocked(uid, ch)
		}
	}
	for ch := range h.watchers[uid] {
		select {
		case ch <- struct{}{}:
		default: // already signalled
		}
	}
}

func (h *hub) kick(uid int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.clients[uid] {
		h.dropLocked(uid, ch)
	}
}
