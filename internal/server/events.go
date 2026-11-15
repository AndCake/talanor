package server

import (
	"strings"
	"sync"
)

// The event bus lets modules react to what happens elsewhere in the server
// without depending on each other: the core publishes file and user events,
// modules subscribe to them and may publish their own topics.
//
// Delivery is synchronous, in subscription order, after the change has been
// committed and outside of internal locks. Handlers must be quick; anything
// slow belongs in a goroutine. A panicking handler is logged and skipped.

// Event topics published by the core.
const (
	EventFileWritten = "file.written" // a file's content changed (upload, edit, external change found by a scan)
	EventFileDeleted = "file.deleted" // a file or folder was deleted
	EventFileMoved   = "file.moved"   // a file or folder was renamed / moved (file ids are kept)
	EventUserCreated = "user.created"
	EventUserDeleted = "user.deleted"
)

// Event sources for file events.
const (
	SourceAPI  = "api"  // WebDAV, web UI, apps
	SourceScan = "scan" // change made outside the server, found by a rescan
)

// Event is what subscribers receive. Fields that do not apply are zero.
type Event struct {
	Topic   string
	UserID  int64  // the user the event is about (for files: the owner of the storage)
	FileID  int64  // file id in the owner's storage
	Path    string // path in the owner's storage
	OldPath string // file.moved: the previous path
	IsDir   bool
	// Source tells where a change came from: SourceAPI, SourceScan or a
	// module name for changes a module made itself (so it can ignore them).
	Source string
	Data   any // topic specific payload for module events
}

// EventHandler handles a published event.
type EventHandler func(Event)

// EventBus is a small synchronous publish/subscribe hub.
type EventBus struct {
	mu   sync.RWMutex
	subs map[string][]EventHandler // topic or "prefix.*" -> handlers
	logf func(string, ...any)
}

func newEventBus(logf func(string, ...any)) *EventBus {
	return &EventBus{subs: map[string][]EventHandler{}, logf: logf}
}

// Subscribe registers h for topic. A topic ending in ".*" matches every
// topic with that prefix ("file.*"), and "*" matches everything.
func (b *EventBus) Subscribe(topic string, h EventHandler) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subs[topic] = append(b.subs[topic], h)
}

// Publish delivers ev to all matching subscribers.
func (b *EventBus) Publish(ev Event) {
	b.mu.RLock()
	var hs []EventHandler
	for pattern, list := range b.subs {
		if topicMatches(pattern, ev.Topic) {
			hs = append(hs, list...)
		}
	}
	b.mu.RUnlock()
	for _, h := range hs {
		b.call(h, ev)
	}
}

func (b *EventBus) call(h EventHandler, ev Event) {
	defer func() {
		if rec := recover(); rec != nil && b.logf != nil {
			b.logf("event %s: handler panicked: %v", ev.Topic, rec)
		}
	}()
	h(ev)
}

func topicMatches(pattern, topic string) bool {
	if pattern == "*" || pattern == topic {
		return true
	}
	if p, ok := strings.CutSuffix(pattern, ".*"); ok {
		return strings.HasPrefix(topic, p+".")
	}
	return false
}
