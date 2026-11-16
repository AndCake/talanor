package campfire

import (
	"encoding/json"
	"sync"
	"time"
)

// hub keeps the open event streams (one per browser tab) and the presence
// derived from them: online when a tab is in use, away when tabs are open
// but hidden or idle, offline without tabs. Nothing here is stored.
type hub struct {
	mu         sync.Mutex
	clients    map[int64]map[*conn]bool // user id -> streams
	onPresence func(uid int64, state string)
	onGone     func(uid int64, client string) // a tab's stream ended
}

type conn struct {
	user   int64
	id     string
	ch     chan []byte
	active bool
	closed bool
}

const (
	presenceOnline  = "online"
	presenceAway    = "away"
	presenceOffline = "offline"
)

func newHub() *hub { return &hub{clients: map[int64]map[*conn]bool{}} }

func (h *hub) presenceLocked(uid int64) string {
	cs := h.clients[uid]
	if len(cs) == 0 {
		return presenceOffline
	}
	for c := range cs {
		if c.active {
			return presenceOnline
		}
	}
	return presenceAway
}

func (h *hub) presence(uid int64) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.presenceLocked(uid)
}

// presenceAll returns the state of everyone who is not offline.
func (h *hub) presenceAll() map[int64]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[int64]string{}
	for uid := range h.clients {
		if p := h.presenceLocked(uid); p != presenceOffline {
			out[uid] = p
		}
	}
	return out
}

// change runs fn under the lock and reports a presence change of uid.
func (h *hub) change(uid int64, fn func()) {
	h.mu.Lock()
	before := h.presenceLocked(uid)
	fn()
	after := h.presenceLocked(uid)
	h.mu.Unlock()
	if before != after && h.onPresence != nil {
		h.onPresence(uid, after)
	}
}

func (h *hub) join(uid int64, id string, active bool) *conn {
	c := &conn{user: uid, id: id, ch: make(chan []byte, 256), active: active}
	h.change(uid, func() {
		if h.clients[uid] == nil {
			h.clients[uid] = map[*conn]bool{}
		}
		h.clients[uid][c] = true
	})
	return c
}

func (h *hub) leave(c *conn) {
	h.change(c.user, func() { h.dropLocked(c) })
	if h.onGone != nil && !h.hasClient(c.user, c.id) {
		h.onGone(c.user, c.id)
	}
}

func (h *hub) hasClient(uid int64, id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients[uid] {
		if c.id == id && !c.closed {
			return true
		}
	}
	return false
}

// sendClient delivers an event to one tab (all its streams).
func (h *hub) sendClient(uid int64, id string, name string, v any) {
	msg := encodeEvent(name, v)
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients[uid] {
		if c.id != id || c.closed {
			continue
		}
		select {
		case c.ch <- msg:
		default:
			h.dropLocked(c)
		}
	}
}

func (h *hub) dropLocked(c *conn) {
	if c.closed {
		return
	}
	c.closed = true
	close(c.ch)
	delete(h.clients[c.user], c)
	if len(h.clients[c.user]) == 0 {
		delete(h.clients, c.user)
	}
}

// setActive records whether the tab with this id is in use.
func (h *hub) setActive(uid int64, id string, active bool) {
	h.change(uid, func() {
		for c := range h.clients[uid] {
			if c.id == id {
				c.active = active
			}
		}
	})
}

// kick closes all streams of a user (deleted account).
func (h *hub) kick(uid int64) {
	h.change(uid, func() {
		for c := range h.clients[uid] {
			h.dropLocked(c)
		}
	})
}

func encodeEvent(name string, v any) []byte {
	b, _ := json.Marshal(v)
	return []byte("event: " + name + "\ndata: " + string(b) + "\n\n")
}

// send delivers an event to the given users (nil: everyone), except the
// stream skip. A stream that cannot keep up is closed; the browser
// reconnects and catches up.
func (h *hub) send(users []int64, name string, v any, skip *conn) {
	msg := encodeEvent(name, v)
	var dropped []int64
	h.mu.Lock()
	deliver := func(c *conn) {
		if c == skip || c.closed {
			return
		}
		select {
		case c.ch <- msg:
		default:
			h.dropLocked(c)
			dropped = append(dropped, c.user)
		}
	}
	if users == nil {
		for _, cs := range h.clients {
			for c := range cs {
				deliver(c)
			}
		}
	} else {
		for _, uid := range users {
			for c := range h.clients[uid] {
				deliver(c)
			}
		}
	}
	h.mu.Unlock()
	for _, uid := range dropped {
		// Presence may have changed; report the current state.
		if h.onPresence != nil {
			h.onPresence(uid, h.presence(uid))
		}
	}
}

// typing remembers who typed recently, to throttle the events.
type typingState struct {
	mu   sync.Mutex
	last map[[2]int64]time.Time
}

func (t *typingState) allow(room, uid int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last = map[[2]int64]time.Time{}
	}
	k := [2]int64{room, uid}
	if time.Since(t.last[k]) < 2*time.Second {
		return false
	}
	t.last[k] = time.Now()
	if len(t.last) > 1000 {
		for k, v := range t.last {
			if time.Since(v) > time.Minute {
				delete(t.last, k)
			}
		}
	}
	return true
}
