package campfire

import (
	"crypto/ecdh"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func roomsOf(c *client) []map[string]any {
	var out []map[string]any
	for _, r := range c.boot()["rooms"].([]any) {
		out = append(out, r.(map[string]any))
	}
	return out
}

func TestSelfRoomAndOrder(t *testing.T) {
	e := newEnv(t)
	alice := e.login("alice", "secret-alice")
	rooms := roomsOf(alice)
	roomsOf(alice) // a second start makes no second notes room
	var self []map[string]any
	for _, r := range roomsOf(alice) {
		if r["kind"] == kindDirect {
			self = append(self, r)
		}
	}
	if len(self) != 1 || len(self[0]["members"].([]any)) != 1 {
		t.Fatalf("notes room: %v (of %v)", self, rooms)
	}
	id := int64(self[0]["id"].(float64))
	if st := alice.post("send", map[string]any{"room": id, "body": "buy milk"}, nil); st != 200 {
		t.Fatalf("note to self: %d", st)
	}
	if st := alice.post("rooms/leave", map[string]any{"room": id}, nil); st != http.StatusBadRequest {
		t.Fatalf("left the notes room: %d", st)
	}
	bob := e.login("bob", "secret-bob")
	if st := bob.get("/index.php/apps/campfire/api/messages?room="+itoa(id), nil); st != http.StatusNotFound {
		t.Fatalf("bob reads alice's notes: %d", st)
	}

	// The room with the latest message comes first.
	var zeta Room
	alice.post("rooms/create", map[string]any{"name": "Zeta"}, &zeta)
	if r := roomsOf(alice)[0]; r["name"] != "Zeta" {
		t.Fatalf("new room not on top: %v", r["name"])
	}
	alice.post("send", map[string]any{"room": lobby(t, alice), "body": "hi"}, nil)
	if r := roomsOf(alice)[0]; r["name"] != defaultRoom {
		t.Fatalf("busy room not on top: %v", r["name"])
	}
	// Notes stay first among the direct conversations.
	alice.post("direct", map[string]any{"users": []int64{bob.me.ID}}, nil)
	var dm Room
	alice.post("direct", map[string]any{"users": []int64{bob.me.ID}}, &dm)
	alice.post("send", map[string]any{"room": dm.ID, "body": "newer"}, nil)
	for _, r := range roomsOf(alice) {
		if r["kind"] == kindDirect {
			if int64(r["id"].(float64)) != id {
				t.Fatalf("notes room not first: %v", r)
			}
			break
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestNotificationLevels(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.login("alice", "secret-alice"), e.login("bob", "secret-bob")
	room := lobby(t, alice)

	uaKey, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	got := make(chan string, 8)
	push := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		got <- r.URL.Path
	}))
	defer push.Close()
	e.m.push.client = push.Client()
	sub := map[string]any{"endpoint": push.URL + "/sub/1", "keys": map[string]string{"p256dh": b64.EncodeToString(uaKey.PublicKey().Bytes()), "auth": b64.EncodeToString(auth)}}
	bob.post("push/subscribe", sub, nil)

	expect := func(want bool, what string) {
		t.Helper()
		select {
		case <-got:
			if !want {
				t.Fatalf("pushed: %s", what)
			}
		case <-time.After(400 * time.Millisecond):
			if want {
				t.Fatalf("no push: %s", what)
			}
		}
	}
	level := func(c *client, id int64) string {
		for _, r := range roomsOf(c) {
			if int64(r["id"].(float64)) == id {
				return r["notify"].(string)
			}
		}
		return ""
	}
	if l := level(bob, room); l != notifyEverything {
		t.Fatalf("default level %q", l)
	}
	alice.post("send", map[string]any{"room": room, "body": "plain"}, nil)
	expect(true, "plain message at everything")

	if st := bob.post("rooms/notify", map[string]any{"room": room, "level": notifyMentions}, nil); st != 200 {
		t.Fatal(st)
	}
	alice.post("send", map[string]any{"room": room, "body": "plain again"}, nil)
	expect(false, "plain message at mentions")
	alice.post("send", map[string]any{"room": room, "body": "hi @bob"}, nil)
	expect(true, "mention at mentions")

	bob.post("rooms/notify", map[string]any{"room": room, "level": notifyNothing}, nil)
	alice.post("send", map[string]any{"room": room, "body": "@bob hello"}, nil)
	expect(false, "mention at nothing")
	if l := level(bob, room); l != notifyNothing {
		t.Fatalf("level %q", l)
	}
	if l := level(alice, room); l != notifyEverything {
		t.Fatalf("alice's level changed: %q", l)
	}

	var dm Room
	alice.post("direct", map[string]any{"users": []int64{bob.me.ID}}, &dm)
	if st := bob.post("rooms/notify", map[string]any{"room": dm.ID, "level": notifyInvisible}, nil); st != http.StatusBadRequest {
		t.Fatalf("invisible direct conversation: %d", st)
	}
	alice.post("send", map[string]any{"room": dm.ID, "body": "psst"}, nil)
	expect(true, "direct message")
	bob.post("rooms/notify", map[string]any{"room": dm.ID, "level": notifyNothing}, nil)
	alice.post("send", map[string]any{"room": dm.ID, "body": "psst again"}, nil)
	expect(false, "direct message at nothing")
	if st := bob.post("rooms/notify", map[string]any{"room": dm.ID, "level": notifyMentions}, nil); st != 200 {
		t.Fatalf("mentions only in a direct conversation: %d", st)
	}
	alice.post("send", map[string]any{"room": dm.ID, "body": "still there?"}, nil)
	expect(false, "direct message at mentions")
	alice.post("send", map[string]any{"room": dm.ID, "body": "@bob still there?"}, nil)
	expect(true, "mention in a direct conversation")
	if st := bob.post("rooms/notify", map[string]any{"room": room, "level": "loud"}, nil); st != http.StatusBadRequest {
		t.Fatalf("unknown level: %d", st)
	}
}

func TestAppVersion(t *testing.T) {
	e := newEnv(t)
	alice := e.login("alice", "secret-alice")
	var v struct {
		Version string `json:"version"`
	}
	if st := alice.get("/index.php/apps/campfire/api/version", &v); st != 200 || v.Version == "" {
		t.Fatalf("version: %d %+v", st, v)
	}
	if b := alice.boot()["version"]; b != v.Version {
		t.Fatalf("bootstrap version %v, want %s", b, v.Version)
	}
	// The page and the service worker carry the same version.
	for _, p := range []string{"/index.php/apps/campfire/", "/index.php/apps/campfire/sw.js"} {
		resp, body := alice.fetch(p)
		if resp.StatusCode != 200 || !strings.Contains(string(body), v.Version) {
			t.Fatalf("%s: %d, no version %s", p, resp.StatusCode, v.Version)
		}
	}
}
