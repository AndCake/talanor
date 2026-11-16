package campfire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"strings"
	"testing"
)

func (c *client) upload(room int64, name string, data []byte) (int, Attachment) {
	c.e.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/index.php/apps/campfire/api/upload?room=%d&name=%s", c.e.url, room, name), bytes.NewReader(data))
	req.Header.Set("requesttoken", c.csrf)
	resp, err := c.c.Do(req)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var a Attachment
	json.NewDecoder(resp.Body).Decode(&a)
	return resp.StatusCode, a
}

func (c *client) fetch(p string) (*http.Response, []byte) {
	c.e.t.Helper()
	resp, err := c.c.Get(c.e.url + p)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func bigJPEG() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 1600, 900))
	for y := 0; y < 900; y++ {
		for x := 0; x < 1600; x++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), uint8(x ^ y), 255})
		}
	}
	var b bytes.Buffer
	jpeg.Encode(&b, img, &jpeg.Options{Quality: 95})
	return b.Bytes()
}

func TestAttachments(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.login("alice", "secret-alice"), e.login("bob", "secret-bob")
	room := lobby(t, alice)

	st, pic := alice.upload(room, "photo.jpg", bigJPEG())
	if st != 200 || pic.Mime != "image/jpeg" || pic.Width != 1600 || !pic.Preview {
		t.Fatalf("picture: %d %+v", st, pic)
	}
	// A page posing as a text file is never served as HTML.
	_, doc := alice.upload(room, "notes.html", []byte("<script>alert(1)</script> hello"))
	if strings.Contains(doc.Mime, "html") {
		t.Fatalf("html upload got %s", doc.Mime)
	}
	// Not yet sent: only the uploader sees it.
	if resp, _ := bob.fetch(fmt.Sprintf("/index.php/apps/campfire/api/file?id=%d", pic.ID)); resp.StatusCode != 404 {
		t.Fatalf("bob sees an unsent upload: %d", resp.StatusCode)
	}
	var msg Message
	if st := alice.post("send", map[string]any{"room": room, "body": "", "files": []int64{pic.ID, doc.ID}}, &msg); st != 200 || len(msg.Files) != 2 {
		t.Fatalf("send: %d %+v", st, msg)
	}
	if st := alice.post("send", map[string]any{"room": room, "files": []int64{pic.ID}}, nil); st != http.StatusBadRequest {
		t.Fatalf("file attached twice: %d", st)
	}
	var page struct {
		Messages []Message `json:"messages"`
	}
	bob.get(fmt.Sprintf("/index.php/apps/campfire/api/messages?room=%d", room), &page)
	if n := len(page.Messages); n == 0 || len(page.Messages[n-1].Files) != 2 {
		t.Fatalf("history without files: %+v", page.Messages)
	}
	resp, prev := bob.fetch(fmt.Sprintf("/index.php/apps/campfire/api/file?id=%d&preview=1", pic.ID))
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/jpeg" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "inline") {
		t.Fatalf("preview: %d %v", resp.StatusCode, resp.Header)
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(prev)); err != nil || cfg.Width != previewSize {
		t.Fatalf("preview size %v %v", cfg, err)
	}
	resp, _ = bob.fetch(fmt.Sprintf("/index.php/apps/campfire/api/file?id=%d", doc.ID))
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("document headers: %v", resp.Header)
	}

	// Private rooms keep their files private.
	var priv Room
	alice.post("rooms/create", map[string]any{"name": "Private", "closed": true}, &priv)
	_, secret := alice.upload(priv.ID, "s.txt", []byte("secret"))
	alice.post("send", map[string]any{"room": priv.ID, "files": []int64{secret.ID}}, nil)
	if resp, _ := bob.fetch(fmt.Sprintf("/index.php/apps/campfire/api/file?id=%d", secret.ID)); resp.StatusCode != 404 {
		t.Fatalf("bob reads a private room's file: %d", resp.StatusCode)
	}
	if st, _ := bob.upload(priv.ID, "x.txt", []byte("x")); st != http.StatusNotFound {
		t.Fatalf("bob uploads into a private room: %d", st)
	}

	// Deleting the message deletes its files.
	alice.post("delete", map[string]any{"id": msg.ID}, nil)
	if resp, _ := alice.fetch(fmt.Sprintf("/index.php/apps/campfire/api/file?id=%d", pic.ID)); resp.StatusCode != 404 {
		t.Fatalf("file of a deleted message: %d", resp.StatusCode)
	}
}

func TestShareFromFiles(t *testing.T) {
	e := newEnv(t)
	alice := e.login("alice", "secret-alice")
	room := lobby(t, alice)
	req, _ := http.NewRequest(http.MethodPut, e.url+"/remote.php/webdav/Plan.pdf", strings.NewReader("%PDF-1.4 test"))
	req.SetBasicAuth("alice", "secret-alice")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode >= 300 {
		t.Fatalf("put: %v %v", err, resp.Status)
	}
	var list struct {
		Entries []struct {
			Name string `json:"name"`
			Path string `json:"path"`
		} `json:"entries"`
	}
	alice.get("/index.php/apps/campfire/api/browse?dir=/", &list)
	found := false
	for _, en := range list.Entries {
		found = found || en.Path == "/Plan.pdf"
	}
	if !found {
		t.Fatalf("browse: %+v", list)
	}
	var a Attachment
	if st := alice.post("share", map[string]any{"room": room, "path": "/Plan.pdf"}, &a); st != 200 || a.Name != "Plan.pdf" || a.Mime != "application/pdf" {
		t.Fatalf("share: %d %+v", st, a)
	}
	if st := alice.post("share", map[string]any{"room": room, "path": "/../../etc/passwd"}, nil); st != http.StatusBadRequest {
		t.Fatalf("share outside files: %d", st)
	}
}

func TestMemberSeesOnlyChat(t *testing.T) {
	e := newEnv(t)
	alice := e.login("alice", "secret-alice")
	if _, err := e.s.CreateLimitedUser("dana", "dana-pass-1", "Dana"); err != nil {
		t.Fatal(err)
	}
	dana := e.login("dana", "dana-pass-1")
	nav := dana.boot()["nav"].(string)
	if strings.Count(nav, "<a ") != 1 || !strings.Contains(nav, "/apps/campfire/") {
		t.Fatalf("member's app bar: %s", nav)
	}
	if !strings.Contains(alice.boot()["nav"].(string), "/apps/files/") {
		t.Fatal("full user's app bar lacks Files")
	}
	if st := dana.post("share", map[string]any{"room": lobby(t, dana), "path": "/x"}, nil); st != http.StatusForbidden {
		t.Fatalf("member shared from Files: %d", st)
	}
	if st := dana.get("/index.php/apps/campfire/api/browse?dir=/", nil); st != http.StatusForbidden {
		t.Fatalf("member browsed Files: %d", st)
	}
	st, _ := dana.upload(lobby(t, dana), "hi.txt", []byte("hello"))
	if st != 200 {
		t.Fatalf("member upload: %d", st)
	}
}
