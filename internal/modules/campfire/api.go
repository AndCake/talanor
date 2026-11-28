package campfire

import (
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pion/webrtc/v4"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"talanor/internal/server"
)

// API below /index.php/apps/campfire/api/ (JSON; POSTs need the
// "requesttoken" header):
//
//	GET  bootstrap                  me, rooms, people, presence, push key
//	GET  version                    the app's version (open apps reload when it changed)
//	GET  events?client=&active=     Server-Sent Events stream
//	GET  messages?room=&before=|&after=
//	POST send {room, body, client}  edit {id, body}  delete {id}
//	POST typing {room}  read {room, message}  presence {client, active}
//	POST rooms/create {name, topic, closed, members}  rooms/update {room, name, topic}
//	POST rooms/members {room, add, remove}  rooms/leave {room}  rooms/delete {room}
//	POST rooms/notify {room, level}  (everything, mentions, nothing, invisible)
//	POST direct {users}
//	GET  invites  POST invites/create {room}  invites/revoke {id}
//	GET  roomlink?room=
//	GET  avatar?u=  POST avatar (image body)  avatar/delete
//	POST push/subscribe {endpoint, keys}  push/unsubscribe {endpoint}
//	POST email {on}  (emails about missed direct messages and mentions)
//	POST huddle/join {room, client}  huddle/answer {room, client, sdp}
//	POST huddle/ice {room, client, candidate}  huddle/mute {room, client, muted}
//	POST huddle/resync {room, client}  huddle/leave {client}  huddle/screen {room, client, on}  huddle/camera {room, client, on}

var validClient = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func jsonError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

type userInfo struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Name     string `json:"name"`
	Avatar   string `json:"avatar,omitempty"`
	Limited  bool   `json:"limited,omitempty"`
}

func (m *Module) userInfo(u *server.User) userInfo {
	ui := userInfo{ID: u.ID, Username: u.Username, Name: u.DisplayName, Limited: u.Limited}
	var updated int64
	if m.st.db.QueryRow(`SELECT updated FROM campfire_avatars WHERE user_id=?`, u.ID).Scan(&updated) == nil {
		ui.Avatar = m.h.URL(appPath+"api/avatar") + "?u=" + strconv.FormatInt(u.ID, 10) + "&v=" + strconv.FormatInt(updated, 10)
	}
	return ui
}

// audience is who sees events of a room (nil: everyone).
func audience(r *Room) []int64 {
	if r.Kind == kindOpen {
		return nil
	}
	return r.Members
}

func (m *Module) serveAPI(w http.ResponseWriter, r *http.Request, rest string) {
	sess := m.h.Session(r)
	if sess == nil {
		jsonError(w, http.StatusUnauthorized, "Please log in again.")
		return
	}
	u := sess.User
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		switch rest {
		case "bootstrap":
			m.bootstrap(w, sess)
		case "version":
			writeJSON(w, http.StatusOK, map[string]any{"version": m.version()})
		case "events":
			m.serveEvents(w, r, u)
		case "messages":
			m.getMessages(w, r, u)
		case "invites":
			m.listInvites(w, u)
		case "roomlink":
			m.roomLink(w, r, u)
		case "avatar":
			m.getAvatar(w, r)
		case "file":
			m.serveFile(w, r, u)
		case "browse":
			m.browse(w, r, u)
		default:
			jsonError(w, http.StatusNotFound, "Unknown request.")
		}
		return
	}
	if r.Method != http.MethodPost || !sess.CheckCSRF(r) {
		jsonError(w, http.StatusForbidden, "Invalid request.")
		return
	}
	if rest == "avatar" {
		m.putAvatar(w, r, u)
		return
	}
	if rest == "upload" {
		m.upload(w, r, u)
		return
	}
	var in struct {
		Room     int64   `json:"room"`
		ID       int64   `json:"id"`
		Message  int64   `json:"message"`
		Body     string  `json:"body"`
		Client   string  `json:"client"`
		Active   bool    `json:"active"`
		Name     string  `json:"name"`
		Topic    string  `json:"topic"`
		Closed   bool    `json:"closed"`
		Members  []int64 `json:"members"`
		Users    []int64 `json:"users"`
		Add      []int64 `json:"add"`
		Remove   []int64 `json:"remove"`
		Endpoint string  `json:"endpoint"`
		Keys     struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
		Files     []int64                    `json:"files"`
		Path      string                     `json:"path"`
		Muted     bool                       `json:"muted"`
		On        bool                       `json:"on"`
		Level     string                     `json:"level"`
		SDP       *webrtc.SessionDescription `json:"sdp"`
		Candidate *webrtc.ICECandidateInit   `json:"candidate"`
	}
	if strings.HasPrefix(rest, "huddle/") && !m.sfu.enabled() {
		jsonError(w, http.StatusNotFound, errHuddlesOff.Error())
		return
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2*maxBody+4096)).Decode(&in); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid request.")
		return
	}
	switch rest {
	case "send":
		m.send(w, u, in.Room, in.Body, in.Client, in.Files)
	case "share":
		m.shareFromFiles(w, u, in.Room, in.Path)
	case "edit", "delete":
		msg, err := m.st.message(in.ID)
		if err != nil {
			jsonError(w, http.StatusNotFound, "The message does not exist (anymore).")
			return
		}
		room, err := m.st.access(msg.Room, u)
		if err != nil || msg.User != u.ID || msg.Kind != "" {
			jsonError(w, http.StatusForbidden, "You can only change your own messages.")
			return
		}
		if rest == "edit" {
			body := cleanText(in.Body, maxBody)
			if body == "" && len(msg.Files) == 0 {
				jsonError(w, http.StatusBadRequest, "The message is empty.")
				return
			}
			if err := m.st.edit(msg, body); err != nil {
				m.fail(w, err)
				return
			}
			m.hub.send(audience(room), "message-edit", msg, nil)
			writeJSON(w, http.StatusOK, msg)
		} else {
			if err := m.st.deleteMessage(msg); err != nil {
				m.fail(w, err)
				return
			}
			m.hub.send(audience(room), "message-delete", map[string]any{"id": msg.ID, "room": msg.Room}, nil)
			writeJSON(w, http.StatusOK, map[string]any{})
		}
	case "typing":
		room, err := m.st.access(in.Room, u)
		if err != nil {
			jsonError(w, http.StatusNotFound, "Unknown room.")
			return
		}
		if m.typing.allow(room.ID, u.ID) {
			m.hub.send(audience(room), "typing", map[string]any{"room": room.ID, "user": u.ID}, nil)
		}
		writeJSON(w, http.StatusOK, map[string]any{})
	case "read":
		if _, err := m.st.access(in.Room, u); err != nil {
			jsonError(w, http.StatusNotFound, "Unknown room.")
			return
		}
		if err := m.st.markRead(in.Room, u.ID, in.Message); err != nil {
			m.fail(w, err)
			return
		}
		m.hub.send([]int64{u.ID}, "read", map[string]any{"room": in.Room, "message": in.Message}, nil)
		writeJSON(w, http.StatusOK, map[string]any{})
	case "presence":
		if !validClient.MatchString(in.Client) {
			jsonError(w, http.StatusBadRequest, "Invalid client.")
			return
		}
		m.hub.setActive(u.ID, in.Client, in.Active)
		writeJSON(w, http.StatusOK, map[string]any{})
	case "rooms/create":
		m.createRoom(w, u, in.Name, in.Topic, in.Closed, in.Members)
	case "rooms/update":
		room, err := m.st.access(in.Room, u)
		if err != nil || room.Kind == kindDirect {
			jsonError(w, http.StatusNotFound, "Unknown room.")
			return
		}
		name, topic := oneLine(in.Name, maxName), oneLine(in.Topic, maxTopic)
		if name == "" {
			jsonError(w, http.StatusBadRequest, "Please give the room a name.")
			return
		}
		if _, err := m.st.db.Exec(`UPDATE campfire_rooms SET name=?, topic=? WHERE id=?`, name, topic, room.ID); err != nil {
			m.fail(w, err)
			return
		}
		room.Name, room.Topic = name, topic
		m.hub.send(audience(room), "room", room, nil)
		writeJSON(w, http.StatusOK, room)
	case "rooms/members":
		m.changeMembers(w, u, in.Room, in.Add, in.Remove)
	case "rooms/leave":
		room, err := m.st.access(in.Room, u)
		if err != nil {
			jsonError(w, http.StatusNotFound, "Unknown room.")
			return
		}
		if room.Kind == kindOpen {
			jsonError(w, http.StatusBadRequest, "Everyone is in open rooms.")
			return
		}
		if room.self() {
			jsonError(w, http.StatusBadRequest, "Your notes stay with you.")
			return
		}
		m.changeMembers(w, u, in.Room, nil, []int64{u.ID})
	case "rooms/delete":
		m.deleteRoom(w, u, in.Room)
	case "rooms/notify":
		room, err := m.st.access(in.Room, u)
		if err != nil {
			m.fail(w, err)
			return
		}
		if room.self() || !validNotify(room.Kind, in.Level) {
			jsonError(w, http.StatusBadRequest, "Unknown notification setting.")
			return
		}
		if err := m.st.setNotify(room.ID, u.ID, in.Level); err != nil {
			m.fail(w, err)
			return
		}
		m.hub.send([]int64{u.ID}, "notify", map[string]any{"room": room.ID, "level": in.Level}, nil)
		writeJSON(w, http.StatusOK, map[string]any{"room": room.ID, "level": in.Level})
	case "direct":
		m.direct(w, u, in.Users)
	case "invites/create":
		m.createInvite(w, r, u, in.Room)
	case "invites/revoke":
		if u.Limited {
			jsonError(w, http.StatusForbidden, "Not allowed.")
			return
		}
		m.st.db.Exec(`DELETE FROM campfire_invites WHERE id=? AND created_by=? AND used_at=0`, in.ID, u.ID)
		writeJSON(w, http.StatusOK, map[string]any{})
	case "avatar/delete":
		m.st.db.Exec(`DELETE FROM campfire_avatars WHERE user_id=?`, u.ID)
		m.hub.send(nil, "user", m.userInfo(u), nil)
		writeJSON(w, http.StatusOK, map[string]any{})
	case "push/subscribe":
		err := m.push.subscribe(u.ID, subscription{Endpoint: in.Endpoint, P256dh: in.Keys.P256dh, Auth: in.Keys.Auth, Subject: m.h.BaseURL(r)})
		if err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{})
	case "email":
		if err := m.st.setEmail(u.ID, in.On); err != nil {
			m.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{})
	case "push/unsubscribe":
		m.push.unsubscribe(u.ID, in.Endpoint)
		writeJSON(w, http.StatusOK, map[string]any{})
	case "huddle/join", "huddle/answer", "huddle/ice", "huddle/mute", "huddle/resync", "huddle/leave", "huddle/screen", "huddle/camera":
		flag := in.Muted
		if rest == "huddle/screen" || rest == "huddle/camera" {
			flag = in.On
		}
		m.huddleAPI(w, u, rest, in.Room, in.Client, flag, in.SDP, in.Candidate)
	default:
		jsonError(w, http.StatusNotFound, "Unknown request.")
	}
}

func (m *Module) huddleAPI(w http.ResponseWriter, u *server.User, op string, roomID int64, client string, flag bool,
	sdp *webrtc.SessionDescription, cand *webrtc.ICECandidateInit) {
	if !validClient.MatchString(client) {
		jsonError(w, http.StatusBadRequest, "Invalid client.")
		return
	}
	if op == "huddle/leave" {
		m.sfu.leave(u.ID, client)
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	room, err := m.st.access(roomID, u)
	if err != nil {
		m.fail(w, err)
		return
	}
	switch op {
	case "huddle/join":
		if room.self() {
			jsonError(w, http.StatusBadRequest, "There is nobody to talk to in your notes.")
			return
		}
		if !m.hub.hasClient(u.ID, client) {
			jsonError(w, http.StatusConflict, "The connection to the server is not ready yet. Please try again.")
			return
		}
		err = m.sfu.join(u.ID, client, room)
	case "huddle/answer":
		if sdp == nil {
			err = errors.New("missing answer")
		} else {
			err = m.sfu.answer(u.ID, client, room.ID, *sdp)
		}
	case "huddle/ice":
		if cand == nil {
			err = errors.New("missing candidate")
		} else {
			err = m.sfu.candidate(u.ID, client, room.ID, *cand)
		}
	case "huddle/mute":
		err = m.sfu.mute(u.ID, client, room.ID, flag)
	case "huddle/screen":
		err = m.sfu.screen(u.ID, client, room.ID, flag)
	case "huddle/camera":
		err = m.sfu.camera(u.ID, client, room.ID, flag)
	case "huddle/resync":
		err = m.sfu.resync(u.ID, client, room.ID)
	}
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (m *Module) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound), errors.Is(err, errNoAccess):
		jsonError(w, http.StatusNotFound, "Unknown room.")
	default:
		m.h.Logf("%v", err)
		jsonError(w, http.StatusInternalServerError, "That did not work. Please try again.")
	}
}

func (m *Module) bootstrap(w http.ResponseWriter, sess *server.Session) {
	u := sess.User
	if _, err := m.st.selfRoom(u); err != nil {
		m.fail(w, err)
		return
	}
	rooms, err := m.st.rooms(u)
	if err != nil {
		m.fail(w, err)
		return
	}
	users, err := m.h.Users()
	if err != nil {
		m.fail(w, err)
		return
	}
	people := make([]userInfo, 0, len(users))
	for _, x := range users {
		people = append(people, m.userInfo(x))
	}
	visible := map[int64]bool{}
	for _, r := range rooms {
		visible[r.ID] = true
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"huddles":    m.sfu.states(func(room int64) bool { return visible[room] }),
		"version":    m.version(),
		"huddleOn":   m.sfu.enabled(),
		"iceServers": m.sfu.iceServers(),
		"me":         m.userInfo(u),
		"csrf":       sess.CSRF,
		"server":     m.h.ServerName(),
		"rooms":      rooms,
		"users":      people,
		"presence":   m.hub.presenceAll(),
		"vapidKey":   m.push.PublicKey(),
		"email":      m.emailState(u),
		"canInvite":  !u.Limited,
		"nav":        string(m.h.NavLinks(u, "campfire")),
		"account":    m.h.URL("/settings/user"),
		"logout":     m.h.URL("/logout"),
	})
}

func (m *Module) serveEvents(w http.ResponseWriter, r *http.Request, u *server.User) {
	client := r.URL.Query().Get("client")
	if !validClient.MatchString(client) {
		jsonError(w, http.StatusBadRequest, "Invalid client.")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		jsonError(w, http.StatusInternalServerError, "Streaming is not supported.")
		return
	}
	c := m.hub.join(u.ID, client, r.URL.Query().Get("active") == "1")
	defer m.hub.leave(c)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("retry: 3000\n"))
	w.Write(encodeEvent("hello", map[string]any{"presence": m.hub.presenceAll()}))
	flusher.Flush()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case msg, ok := <-c.ch:
			if !ok {
				return
			}
			if _, err := w.Write(msg); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (m *Module) getMessages(w http.ResponseWriter, r *http.Request, u *server.User) {
	q := r.URL.Query()
	id, _ := strconv.ParseInt(q.Get("room"), 10, 64)
	room, err := m.st.access(id, u)
	if err != nil {
		m.fail(w, err)
		return
	}
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
	msgs, more, err := m.st.history(room.ID, before, after, pageSize)
	if err != nil {
		m.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs, "more": more})
}

func (m *Module) send(w http.ResponseWriter, u *server.User, roomID int64, body, client string, files []int64) {
	room, err := m.st.access(roomID, u)
	if err != nil {
		m.fail(w, err)
		return
	}
	if len(body) > maxBody {
		jsonError(w, http.StatusRequestEntityTooLarge, "The message is too long.")
		return
	}
	body = cleanText(body, maxBody)
	files = uniq(files)
	if body == "" && len(files) == 0 {
		jsonError(w, http.StatusBadRequest, "The message is empty.")
		return
	}
	if len(files) > maxFiles {
		jsonError(w, http.StatusBadRequest, "At most 10 files per message.")
		return
	}
	if client != "" && !validClient.MatchString(client) {
		client = ""
	}
	msg, err := m.st.post(room.ID, u, body, files)
	if err != nil {
		if strings.Contains(err.Error(), "attached file") {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		m.fail(w, err)
		return
	}
	msg.Client = client
	room.LastMessage, room.LastAt = msg.ID, msg.Created
	m.hub.send(audience(room), "message", msg, nil)
	writeJSON(w, http.StatusOK, msg)
	go m.notify(room, u, msg)
}

// notify sends push notifications as the people chose per room. Every
// device decides itself whether to show one: its service worker skips it
// while the chat is on screen there (the page plays a sound instead), so
// a phone still rings while the same person has a desktop window open.
func (m *Module) notify(room *Room, from *server.User, msg *Message) {
	users, err := m.h.Users()
	if err != nil {
		return
	}
	mentioned := mentions(msg.Body)
	title := from.DisplayName
	if room.Kind != kindDirect {
		title += " in " + room.Name
	}
	text := snippet(msg.Body, 180)
	if text == "" && len(msg.Files) > 0 {
		text = "Sent a file: " + msg.Files[0].Name
		if strings.HasPrefix(msg.Files[0].Mime, "image/") {
			text = "Sent a picture"
		}
	}
	payload := map[string]any{
		"title": title, "body": text, "room": room.ID,
		"tag": "room-" + strconv.FormatInt(room.ID, 10), "url": m.h.URL(appPath) + "#room=" + strconv.FormatInt(room.ID, 10),
	}
	levels := m.st.notifyLevels(room)
	for _, x := range users {
		if x.ID == from.ID || !room.has(x.ID) {
			continue
		}
		level := levels[x.ID]
		if level == "" {
			level = defaultNotify(room.Kind)
		}
		switch level {
		case notifyEverything:
		case notifyMentions:
			if !mentioned[strings.ToLower(x.Username)] {
				continue
			}
		default:
			continue
		}
		m.push.notify(x.ID, payload)
	}
}

var mdNoise = strings.NewReplacer("**", "", "__", "", "~~", "", "`", "", "> ", "")

func snippet(body string, max int) string {
	s := strings.Join(strings.Fields(mdNoise.Replace(body)), " ")
	if utf8.RuneCountInString(s) > max {
		r := []rune(s)
		s = string(r[:max]) + "…"
	}
	return s
}

// --- rooms ---

func (m *Module) validUsers(ids []int64) ([]int64, error) {
	var out []int64
	for _, id := range uniq(ids) {
		if _, err := m.h.UserByID(id); err != nil {
			return nil, errors.New("unknown person")
		}
		out = append(out, id)
	}
	return out, nil
}

func (m *Module) createRoom(w http.ResponseWriter, u *server.User, name, topic string, closed bool, members []int64) {
	name, topic = oneLine(name, maxName), oneLine(topic, maxTopic)
	if name == "" {
		jsonError(w, http.StatusBadRequest, "Please give the room a name.")
		return
	}
	kind := kindOpen
	if closed {
		kind = kindClosed
	}
	members, err := m.validUsers(members)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	room, err := m.st.createRoom(u, name, topic, kind, members)
	if err != nil {
		m.fail(w, err)
		return
	}
	m.hub.send(audience(room), "room", room, nil)
	writeJSON(w, http.StatusOK, room)
}

func (m *Module) changeMembers(w http.ResponseWriter, u *server.User, id int64, add, remove []int64) {
	room, err := m.st.access(id, u)
	if err != nil {
		m.fail(w, err)
		return
	}
	if room.Kind != kindClosed {
		if !(room.Kind == kindDirect && len(add) == 0 && len(remove) == 1 && remove[0] == u.ID) {
			jsonError(w, http.StatusBadRequest, "Only private rooms have a member list.")
			return
		}
	}
	add, err = m.validUsers(add)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	for _, x := range remove {
		if x != u.ID && room.Creator != u.ID {
			jsonError(w, http.StatusForbidden, "Only the person who made the room can remove others.")
			return
		}
	}
	before := room.Members
	if err := m.st.addMembers(room.ID, add); err != nil {
		m.fail(w, err)
		return
	}
	for _, x := range remove {
		if err := m.st.removeMember(room.ID, x); err != nil {
			m.fail(w, err)
			return
		}
	}
	updated, err := m.st.room(room.ID)
	if err != nil {
		m.fail(w, err)
		return
	}
	if len(updated.Members) == 0 {
		m.st.deleteRoom(room.ID)
	} else {
		m.hub.send(updated.Members, "room", updated, nil)
	}
	var gone []int64
	for _, x := range before {
		if !updated.has(x) || len(updated.Members) == 0 {
			gone = append(gone, x)
		}
	}
	if len(gone) > 0 {
		m.sfu.dropUsers(room.ID, gone)
		m.hub.send(gone, "room-removed", map[string]any{"id": room.ID}, nil)
	}
	writeJSON(w, http.StatusOK, updated)
}

func (m *Module) deleteRoom(w http.ResponseWriter, u *server.User, id int64) {
	room, err := m.st.access(id, u)
	if err != nil {
		m.fail(w, err)
		return
	}
	if room.Kind == kindDirect || (room.Creator != u.ID && (room.Creator != 0 || u.Limited)) {
		jsonError(w, http.StatusForbidden, "Only the person who made the room can delete it.")
		return
	}
	if room.Kind == kindOpen {
		var n int
		m.st.db.QueryRow(`SELECT COUNT(*) FROM campfire_rooms WHERE kind='open'`).Scan(&n)
		if n <= 1 {
			jsonError(w, http.StatusBadRequest, "The last open room cannot be deleted.")
			return
		}
	}
	if err := m.st.deleteRoom(room.ID); err != nil {
		m.fail(w, err)
		return
	}
	m.sfu.endRoom(room.ID)
	m.hub.send(audience(room), "room-removed", map[string]any{"id": room.ID}, nil)
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (m *Module) direct(w http.ResponseWriter, u *server.User, users []int64) {
	others, err := m.validUsers(users)
	if err != nil || len(others) == 0 || len(others) > maxDirect {
		jsonError(w, http.StatusBadRequest, "Choose up to 8 people.")
		return
	}
	room, created, err := m.st.direct(u, others)
	if err != nil {
		m.fail(w, err)
		return
	}
	if created {
		m.hub.send(room.Members, "room", room, nil)
	}
	writeJSON(w, http.StatusOK, room)
}

func (m *Module) roomLink(w http.ResponseWriter, r *http.Request, u *server.User) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("room"), 10, 64)
	room, err := m.st.access(id, u)
	if err != nil {
		m.fail(w, err)
		return
	}
	link := m.h.BaseURL(r) + m.h.URL(appPath) + "#room=" + strconv.FormatInt(room.ID, 10)
	writeJSON(w, http.StatusOK, map[string]any{"url": link, "qr": m.h.QRCode(link)})
}

// --- avatars ---

const maxAvatarUpload = 10 << 20

func (m *Module) getAvatar(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("u"), 10, 64)
	var mime string
	var data []byte
	if err := m.st.db.QueryRow(`SELECT mime, data FROM campfire_avatars WHERE user_id=?`, id).Scan(&mime, &data); err != nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", mime)
	h.Set("Cache-Control", "private, max-age=31536000, immutable") // the URL changes with the picture
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'")
	w.Write(data)
}

func (m *Module) putAvatar(w http.ResponseWriter, r *http.Request, u *server.User) {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxAvatarUpload+1))
	if err != nil || len(data) > maxAvatarUpload {
		jsonError(w, http.StatusRequestEntityTooLarge, "The picture is too large (at most 10 MB).")
		return
	}
	out, err := avatarImage(data)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := m.st.db.Exec(`INSERT INTO campfire_avatars(user_id, mime, data, updated) VALUES(?,?,?,?)
		ON CONFLICT(user_id) DO UPDATE SET mime=excluded.mime, data=excluded.data, updated=excluded.updated`,
		u.ID, "image/jpeg", out, nowMS()); err != nil {
		m.fail(w, err)
		return
	}
	info := m.userInfo(u)
	m.hub.send(nil, "user", info, nil)
	writeJSON(w, http.StatusOK, info)
}

// avatarImage crops a picture to a square and scales it to 192 pixels.
func avatarImage(data []byte) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("this is not a picture in a supported format (PNG, JPEG, GIF, WebP)")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > 50_000_000 {
		return nil, errors.New("the picture is too large")
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("the picture could not be read")
	}
	b := src.Bounds()
	side := min(b.Dx(), b.Dy())
	crop := image.Rect(b.Min.X+(b.Dx()-side)/2, b.Min.Y+(b.Dy()-side)/2, 0, 0)
	crop.Max = crop.Min.Add(image.Pt(side, side))
	const size = 192
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, crop, xdraw.Over, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 86}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// emailState is what the profile shows about emails for missed messages:
// whether they are possible (outgoing email and an address) and on.
func (m *Module) emailState(u *server.User) map[string]any {
	return map[string]any{"available": m.h.MailConfigured() && m.h.NotifyAddress(u) != "", "on": m.st.emailOn(u.ID)}
}
