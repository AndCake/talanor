package campfire

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"talanor/internal/server"
)

type env struct {
	t   *testing.T
	s   *server.Server
	m   *Module
	ts  *httptest.Server
	url string
}

func newEnv(t *testing.T, opts ...Options) *env {
	t.Helper()
	m := New(opts...).(*Module)
	s, err := server.New(server.Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), Modules: []server.Module{m}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, u := range []string{"alice", "bob"} {
		if _, err := s.CreateUser(u, "secret-"+u, strings.ToUpper(u[:1])+u[1:], ""); err != nil {
			t.Fatal(err)
		}
	}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return &env{t: t, s: s, m: m, ts: ts, url: ts.URL}
}

type client struct {
	e    *env
	c    *http.Client
	csrf string
	me   userInfo
}

func (e *env) anon() *client {
	jar, _ := cookiejar.New(nil)
	return &client{e: e, c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (e *env) login(user, pw string) *client {
	e.t.Helper()
	c := e.anon()
	resp, err := c.c.PostForm(e.url+"/index.php/login", url.Values{"user": {user}, "password": {pw}})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		e.t.Fatalf("login %s: %v %v", user, err, resp.Status)
	}
	resp.Body.Close()
	c.boot()
	return c
}

func (c *client) boot() map[string]any {
	c.e.t.Helper()
	var d map[string]any
	if status := c.get("/index.php/apps/campfire/api/bootstrap", &d); status != 200 {
		c.e.t.Fatalf("bootstrap: %d %v", status, d)
	}
	c.csrf = d["csrf"].(string)
	b, _ := json.Marshal(d["me"])
	json.Unmarshal(b, &c.me)
	return d
}

func (c *client) get(p string, out any) int {
	c.e.t.Helper()
	resp, err := c.c.Get(c.e.url + p)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func (c *client) post(p string, in, out any) int {
	c.e.t.Helper()
	b, _ := json.Marshal(in)
	req, _ := http.NewRequest(http.MethodPost, c.e.url+"/index.php/apps/campfire/api/"+p, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("requesttoken", c.csrf)
	resp, err := c.c.Do(req)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	} else {
		io.Copy(io.Discard, resp.Body)
	}
	return resp.StatusCode
}

// stream opens the event stream and returns a channel of "name data" lines.
func (c *client) stream(id string) <-chan string {
	c.e.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, c.e.url+"/index.php/apps/campfire/api/events?active=1&client="+id, nil)
	resp, err := c.c.Do(req)
	if err != nil || resp.StatusCode != 200 {
		c.e.t.Fatalf("events: %v %v", err, resp)
	}
	ch := make(chan string, 100)
	go func() {
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		name := ""
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				name = line[7:]
			case strings.HasPrefix(line, "data: "):
				ch <- name + " " + line[6:]
			}
		}
		close(ch)
	}()
	c.e.t.Cleanup(func() { resp.Body.Close() })
	return ch
}

func waitFor(t *testing.T, ch <-chan string, prefix string) string {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("stream closed while waiting for %q", prefix)
			}
			if strings.HasPrefix(ev, prefix) {
				return ev
			}
		case <-timeout:
			t.Fatalf("no %q event", prefix)
		}
	}
}

func lobby(t *testing.T, c *client) int64 {
	t.Helper()
	for _, r := range c.boot()["rooms"].([]any) {
		room := r.(map[string]any)
		if room["name"] == defaultRoom {
			return int64(room["id"].(float64))
		}
	}
	t.Fatal("no lobby")
	return 0
}

func TestChatFlow(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.login("alice", "secret-alice"), e.login("bob", "secret-bob")
	room := lobby(t, alice)
	events := bob.stream("bobtab")
	waitFor(t, events, "hello ")

	var msg Message
	if st := alice.post("send", map[string]any{"room": room, "body": "Hi @bob, **welcome**", "client": "tmp1"}, &msg); st != 200 || msg.ID == 0 {
		t.Fatalf("send: %d %+v", st, msg)
	}
	ev := waitFor(t, events, "message ")
	if !strings.Contains(ev, `"client":"tmp1"`) || !strings.Contains(ev, "welcome") {
		t.Fatalf("event %s", ev)
	}

	// Unread count and mention for bob, read marker.
	var mine map[string]any
	for _, r := range bob.boot()["rooms"].([]any) {
		if int64(r.(map[string]any)["id"].(float64)) == room {
			mine = r.(map[string]any)
		}
	}
	if mine["unread"].(float64) != 1 || mine["mentioned"] != true {
		t.Fatalf("bob's room: %v", mine)
	}
	if st := bob.post("read", map[string]any{"room": room, "message": msg.ID}, nil); st != 200 {
		t.Fatal(st)
	}
	waitFor(t, events, "read ")

	// History, edit and delete.
	for i := 0; i < pageSize+5; i++ {
		alice.post("send", map[string]any{"room": room, "body": fmt.Sprint("n", i)}, nil)
	}
	var page struct {
		Messages []Message `json:"messages"`
		More     bool      `json:"more"`
	}
	alice.get(fmt.Sprintf("/index.php/apps/campfire/api/messages?room=%d", room), &page)
	if len(page.Messages) != pageSize || !page.More || page.Messages[len(page.Messages)-1].Body != fmt.Sprint("n", pageSize+4) {
		t.Fatalf("page: %d more=%v", len(page.Messages), page.More)
	}
	alice.get(fmt.Sprintf("/index.php/apps/campfire/api/messages?room=%d&before=%d", room, page.Messages[0].ID), &page)
	if len(page.Messages) != 6 || page.More || page.Messages[0].ID != msg.ID {
		t.Fatalf("older: %d more=%v", len(page.Messages), page.More)
	}
	if st := bob.post("edit", map[string]any{"id": msg.ID, "body": "hijack"}, nil); st != http.StatusForbidden {
		t.Fatalf("bob edited alice's message: %d", st)
	}
	if st := alice.post("edit", map[string]any{"id": msg.ID, "body": "Hi bob"}, nil); st != 200 {
		t.Fatal(st)
	}
	waitFor(t, events, "message-edit ")
	if st := alice.post("delete", map[string]any{"id": msg.ID}, nil); st != 200 {
		t.Fatal(st)
	}
	waitFor(t, events, "message-delete ")

	// Typing and presence.
	alice.post("typing", map[string]any{"room": room}, nil)
	waitFor(t, events, "typing ")
	aliceEvents := alice.stream("alicetab")
	waitFor(t, events, fmt.Sprintf(`presence {"state":"online","user":%d}`, alice.me.ID))
	alice.post("presence", map[string]any{"client": "alicetab", "active": false}, nil)
	waitFor(t, events, fmt.Sprintf(`presence {"state":"away","user":%d}`, alice.me.ID))
	_ = aliceEvents

	// Without CSRF token nothing changes.
	alice.csrf = "wrong"
	if st := alice.post("send", map[string]any{"room": room, "body": "x"}, nil); st != http.StatusForbidden {
		t.Fatalf("send without token: %d", st)
	}
}

func TestPrivateRoomsAndDirect(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.login("alice", "secret-alice"), e.login("bob", "secret-bob")
	if _, err := e.s.CreateUser("carol", "secret-carol", "Carol", ""); err != nil {
		t.Fatal(err)
	}
	carol := e.login("carol", "secret-carol")
	var room Room
	if st := alice.post("rooms/create", map[string]any{"name": " Secret  plans ", "closed": true, "members": []int64{bob.me.ID}}, &room); st != 200 {
		t.Fatal(st)
	}
	if room.Name != "Secret plans" || room.Kind != kindClosed || len(room.Members) != 2 {
		t.Fatalf("room %+v", room)
	}
	path := fmt.Sprintf("/index.php/apps/campfire/api/messages?room=%d", room.ID)
	if st := carol.get(path, nil); st != http.StatusNotFound {
		t.Fatalf("carol reads a private room: %d", st)
	}
	if st := carol.post("send", map[string]any{"room": room.ID, "body": "hi"}, nil); st != http.StatusNotFound {
		t.Fatalf("carol posts in a private room: %d", st)
	}
	if st := bob.post("rooms/members", map[string]any{"room": room.ID, "remove": []int64{alice.me.ID}}, nil); st != http.StatusForbidden {
		t.Fatalf("bob removed the creator: %d", st)
	}
	carolEvents := carol.stream("c1")
	waitFor(t, carolEvents, "hello ")
	if st := alice.post("rooms/members", map[string]any{"room": room.ID, "add": []int64{carol.me.ID}}, nil); st != 200 {
		t.Fatal(st)
	}
	waitFor(t, carolEvents, "room ")
	if st := carol.get(path, nil); st != 200 {
		t.Fatalf("carol after being added: %d", st)
	}
	if st := carol.post("rooms/leave", map[string]any{"room": room.ID}, nil); st != 200 {
		t.Fatal(st)
	}
	waitFor(t, carolEvents, "room-removed ")

	// Direct conversations are found again, in any order.
	var d1, d2 Room
	alice.post("direct", map[string]any{"users": []int64{bob.me.ID}}, &d1)
	bob.post("direct", map[string]any{"users": []int64{alice.me.ID}}, &d2)
	if d1.ID == 0 || d1.ID != d2.ID || d1.Kind != kindDirect {
		t.Fatalf("direct rooms %+v %+v", d1, d2)
	}
	if st := carol.get(fmt.Sprintf("/index.php/apps/campfire/api/messages?room=%d", d1.ID), nil); st != http.StatusNotFound {
		t.Fatalf("carol reads a direct conversation: %d", st)
	}
	if st := bob.post("rooms/delete", map[string]any{"room": room.ID}, nil); st != http.StatusForbidden {
		t.Fatalf("bob deleted alice's room: %d", st)
	}
	if st := alice.post("rooms/delete", map[string]any{"room": room.ID}, nil); st != 200 {
		t.Fatal(st)
	}
	if st := alice.post("rooms/delete", map[string]any{"room": lobby(t, alice)}, nil); st != http.StatusBadRequest {
		t.Fatalf("deleted the last open room: %d", st)
	}
}

var joinRe = regexp.MustCompile(`/index\.php/apps/campfire/join/[A-Za-z0-9_-]+`)

func TestInviteCreatesChatOnlyMember(t *testing.T) {
	e := newEnv(t)
	alice := e.login("alice", "secret-alice")
	var room Room
	alice.post("rooms/create", map[string]any{"name": "Book club", "closed": true}, &room)
	var inv struct {
		URL, QR string
	}
	if st := alice.post("invites/create", map[string]any{"room": room.ID}, &inv); st != 200 || !strings.HasPrefix(inv.QR, "data:image/png;base64,") {
		t.Fatalf("invite: %d %+v", st, inv)
	}
	joinPath := joinRe.FindString(inv.URL)
	if joinPath == "" {
		t.Fatalf("invite url %s", inv.URL)
	}

	guest := e.anon()
	resp, err := guest.c.Get(e.url + joinPath)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("join page: %v %v", err, resp.Status)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Book club") || resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("join page does not name the room")
	}
	form := url.Values{"action": {"create"}, "display": {"Dana D"}, "user": {"dana"}, "password": {"dana-pass-1"}, "repeat": {"dana-pass-1"}}
	bad := url.Values{"action": {"create"}, "display": {"X"}, "user": {"alice"}, "password": {"12345678"}, "repeat": {"12345678"}}
	if resp, _ := guest.c.PostForm(e.url+joinPath, bad); resp.StatusCode != http.StatusConflict {
		t.Fatalf("taken user name: %v", resp.Status)
	}
	resp, err = guest.c.PostForm(e.url+joinPath, form)
	if err != nil || resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), fmt.Sprintf("#room=%d", room.ID)) {
		t.Fatalf("join: %v %v %s", err, resp.Status, resp.Header.Get("Location"))
	}
	resp.Body.Close()
	guest.boot()
	if !guest.me.Limited || guest.me.Name != "Dana D" {
		t.Fatalf("member %+v", guest.me)
	}
	if st := guest.get(fmt.Sprintf("/index.php/apps/campfire/api/messages?room=%d", room.ID), nil); st != 200 {
		t.Fatalf("member cannot read the invite's room: %d", st)
	}
	// One time only.
	other := e.anon()
	if resp, _ := other.c.PostForm(e.url+joinPath, url.Values{"action": {"create"}, "display": {"E"}, "user": {"eve"}, "password": {"12345678"}, "repeat": {"12345678"}}); resp.StatusCode == http.StatusSeeOther {
		t.Fatal("invite used twice")
	}

	// The member only reaches the chat and the account page.
	for p, want := range map[string]int{
		"/index.php/apps/campfire/":   200,
		"/index.php/settings/user":    200,
		"/index.php/apps/files/":      http.StatusSeeOther,
		"/index.php/apps/calendar/":   http.StatusSeeOther,
		"/index.php/apps/tasks/api/x": http.StatusUnauthorized,
	} {
		resp, err := guest.c.Get(e.url + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want && !(want == http.StatusUnauthorized && resp.StatusCode >= 400) {
			t.Errorf("%s: %d, want %d", p, resp.StatusCode, want)
		}
		if want == http.StatusSeeOther && !strings.HasSuffix(resp.Header.Get("Location"), "/apps/campfire/") {
			t.Errorf("%s redirects to %s", p, resp.Header.Get("Location"))
		}
	}
	page, _ := guest.c.Get(e.url + "/index.php/settings/user")
	pb, _ := io.ReadAll(page.Body)
	page.Body.Close()
	if strings.Contains(string(pb), "/apps/files/") || !strings.Contains(string(pb), "/apps/campfire/") || strings.Contains(string(pb), "Create an app password") {
		t.Errorf("member's app bar or account page shows more than the chat:\n%s", pb)
	}
	for _, p := range []string{"/remote.php/dav/files/dana/", "/ocs/v2.php/cloud/user?format=json"} {
		req, _ := http.NewRequest("PROPFIND", e.url+p, nil)
		if strings.HasPrefix(p, "/ocs") {
			req.Method = http.MethodGet
			req.Header.Set("OCS-APIRequest", "true")
		}
		req.SetBasicAuth("dana", "dana-pass-1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s with basic auth: %d", p, resp.StatusCode)
		}
	}
	// No app logins for members (login flow v1 page).
	resp, _ = e.anon().c.PostForm(e.url+"/index.php/login/flow", url.Values{"user": {"dana"}, "password": {"dana-pass-1"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("login flow for a member: %v", resp.Status)
	}
	if st := guest.post("invites/create", map[string]any{}, nil); st != http.StatusForbidden {
		t.Errorf("member created an invite: %d", st)
	}

	// Promotion gives the full suite.
	if err := e.s.PromoteUser("dana"); err != nil {
		t.Fatal(err)
	}
	resp, _ = guest.c.Get(e.url + "/index.php/apps/files/")
	if resp.StatusCode != 200 {
		t.Errorf("promoted user, files: %v", resp.Status)
	}
}

func TestAvatar(t *testing.T) {
	e := newEnv(t)
	alice := e.login("alice", "secret-alice")
	img := appIcon(192) // any PNG
	req, _ := http.NewRequest(http.MethodPost, e.url+"/index.php/apps/campfire/api/avatar", bytes.NewReader(img))
	req.Header.Set("requesttoken", alice.csrf)
	resp, err := alice.c.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("upload: %v %v", err, resp.Status)
	}
	var u userInfo
	json.NewDecoder(resp.Body).Decode(&u)
	resp.Body.Close()
	if u.Avatar == "" {
		t.Fatal("no avatar url")
	}
	resp, _ = alice.c.Get(e.url + u.Avatar)
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.Header.Get("Content-Type") != "image/jpeg" || len(data) < 100 {
		t.Fatalf("avatar: %s %d bytes", resp.Header.Get("Content-Type"), len(data))
	}
	if st := alice.post("avatar", "not an image", nil); st != http.StatusBadRequest {
		t.Fatalf("bad avatar: %d", st)
	}
}

func TestAppAndIcons(t *testing.T) {
	e := newEnv(t)
	alice := e.login("alice", "secret-alice")
	for p, ct := range map[string]string{
		"":                     "text/html",
		"app.mjs":              "text/javascript",
		"sw.js":                "text/javascript",
		"manifest.webmanifest": "application/manifest+json",
		"icon-512.png":         "image/png",
	} {
		resp, err := alice.c.Get(e.url + "/index.php/apps/campfire/" + p)
		if err != nil || resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), ct) {
			t.Errorf("%q: %v %v %s", p, err, resp.Status, resp.Header.Get("Content-Type"))
		}
		resp.Body.Close()
	}
	resp, _ := e.anon().c.Get(e.url + "/index.php/apps/campfire/")
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("logged out: %v", resp.Status)
	}
}

// --- push ---

func TestPushNotifiesMentions(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.login("alice", "secret-alice"), e.login("bob", "secret-bob")

	// bob's browser: a key pair and auth secret.
	uaKey, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	got := make(chan []byte, 4)
	var authHeader string
	push := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Encoding") != "aes128gcm" {
			t.Errorf("encoding %q", r.Header.Get("Content-Encoding"))
		}
		authHeader = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
		got <- b
	}))
	defer push.Close()
	e.m.push.client = push.Client()

	sub := map[string]any{"endpoint": push.URL + "/sub/1", "keys": map[string]string{"p256dh": b64.EncodeToString(uaKey.PublicKey().Bytes()), "auth": b64.EncodeToString(auth)}}
	if st := bob.post("push/subscribe", sub, nil); st != 200 {
		t.Fatal(st)
	}
	room := lobby(t, alice)
	bob.post("rooms/notify", map[string]any{"room": room, "level": notifyMentions}, nil)
	alice.post("send", map[string]any{"room": room, "body": "no mention"}, nil)
	alice.post("send", map[string]any{"room": room, "body": "hey @bob look"}, nil)
	var body []byte
	select {
	case body = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("no push")
	}
	plain, err := decryptPayload(uaKey, auth, body)
	if err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	json.Unmarshal(plain, &p)
	if p["title"] != "Alice in "+defaultRoom || p["body"] != "hey @bob look" {
		t.Fatalf("payload %s", plain)
	}
	m := regexp.MustCompile(`^vapid t=([^,]+), k=(.+)$`).FindStringSubmatch(authHeader)
	if m == nil || m[2] != e.m.push.PublicKey() || !verifyJWT(e.m.push.public, m[1]) {
		t.Fatalf("authorization %q", authHeader)
	}
	select {
	case <-got:
		t.Fatal("pushed a message without a mention")
	case <-time.After(300 * time.Millisecond):
	}

	// Pushed also while bob has the app open somewhere: his phone should
	// ring all the same; each device's service worker decides.
	events := bob.stream("bobtab")
	waitFor(t, events, "hello ")
	alice.post("send", map[string]any{"room": room, "body": "@bob again"}, nil)
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("no push while bob was online on another device")
	}
}

func decryptPayload(ua *ecdh.PrivateKey, auth, body []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, fmt.Errorf("short body")
	}
	salt, rs, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	asPubBytes := body[21 : 21+idlen]
	if rs != 4096 {
		return nil, fmt.Errorf("record size %d", rs)
	}
	asPub, err := ecdh.P256().NewPublicKey(asPubBytes)
	if err != nil {
		return nil, err
	}
	secret, err := ua.ECDH(asPub)
	if err != nil {
		return nil, err
	}
	cek, nonce, err := deriveKeys(secret, auth, salt, ua.PublicKey().Bytes(), asPubBytes)
	if err != nil {
		return nil, err
	}
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[21+idlen:], nil)
	if err != nil {
		return nil, err
	}
	if len(plain) == 0 || plain[len(plain)-1] != 2 {
		return nil, fmt.Errorf("no padding delimiter")
	}
	return plain[:len(plain)-1], nil
}

func verifyJWT(pub []byte, token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil || len(sig) != 64 || len(pub) != 65 {
		return false
	}
	x, y := new(big.Int).SetBytes(pub[1:33]), new(big.Int).SetBytes(pub[33:])
	hash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	return ecdsa.Verify(&ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, hash[:],
		new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
}

func TestMentionsParsing(t *testing.T) {
	got := mentions("hi @Alice, @bob.b. and mail x@carol.com @dave-")
	for _, want := range []string{"alice", "bob.b", "dave"} {
		if !got[want] {
			t.Errorf("missing %s in %v", want, got)
		}
	}
	if got["carol.com"] {
		t.Errorf("e-mail address taken as mention: %v", got)
	}
}
