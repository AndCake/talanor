package campfire

import (
	"bytes"
	"database/sql"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"mime"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	xdraw "golang.org/x/image/draw"

	"talanor/internal/server"
)

// Files in messages: pictures (shown inline, with a scaled preview) and
// any other file (shown as a download). They belong to the chat, not to
// anyone's Files: chat-only members have no storage of their own, and a
// shared document stays readable after the original changes. People with a
// full account can also attach files from their Files ("share").
//
// Uploads are stored first and claimed by the message that is sent with
// them; unclaimed uploads are removed after a day.

const (
	maxFile      = 25 << 20
	maxFiles     = 10 // per message
	previewSize  = 720
	unclaimedTTL = 24 * time.Hour
)

var filesSchema = `
CREATE TABLE IF NOT EXISTS campfire_files (
  id         INTEGER PRIMARY KEY,
  room_id    INTEGER NOT NULL REFERENCES campfire_rooms(id) ON DELETE CASCADE,
  message_id INTEGER REFERENCES campfire_messages(id) ON DELETE CASCADE,
  user_id    INTEGER REFERENCES users(id) ON DELETE SET NULL,
  name       TEXT NOT NULL,
  mime       TEXT NOT NULL,
  size       INTEGER NOT NULL,
  width      INTEGER NOT NULL DEFAULT 0,
  height     INTEGER NOT NULL DEFAULT 0,
  data       BLOB NOT NULL,
  preview    BLOB,
  created    INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS campfire_files_message ON campfire_files(message_id);`

// Attachment is a file in a message.
type Attachment struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Mime    string `json:"mime"`
	Size    int64  `json:"size"`
	Width   int    `json:"width,omitempty"`
	Height  int    `json:"height,omitempty"`
	Preview bool   `json:"preview,omitempty"` // a scaled picture exists
}

// inlineImage are the picture types browsers show safely inline.
var inlineImage = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

func cleanFileName(name string) string {
	name = path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	name = oneLine(name, 200)
	if name == "" || name == "." || name == "/" {
		name = "file"
	}
	return name
}

// fileType decides the type from the content (not the browser's claim).
func fileType(name string, data []byte) string {
	sniffed := http.DetectContentType(data)
	if i := strings.IndexByte(sniffed, ';'); i > 0 && !strings.HasPrefix(sniffed, "text/") {
		sniffed = sniffed[:i]
	}
	if inlineImage[sniffed] || sniffed == "application/pdf" {
		return sniffed
	}
	if byExt := mime.TypeByExtension(strings.ToLower(path.Ext(name))); byExt != "" {
		if i := strings.IndexByte(byExt, ';'); i > 0 {
			byExt = byExt[:i]
		}
		// Never claim to be a picture or a page when the content is not.
		if !strings.HasPrefix(byExt, "image/") && !strings.Contains(byExt, "html") && !strings.Contains(byExt, "javascript") {
			return byExt
		}
	}
	if strings.HasPrefix(sniffed, "text/plain") {
		return "text/plain"
	}
	return "application/octet-stream"
}

// storeFile keeps an upload until a message claims it.
func (m *Module) storeFile(room int64, u *server.User, name string, data []byte) (*Attachment, error) {
	if len(data) == 0 {
		return nil, errors.New("the file is empty")
	}
	if len(data) > maxFile {
		return nil, errors.New("files can be at most 25 MB")
	}
	a := &Attachment{Name: cleanFileName(name), Size: int64(len(data))}
	a.Mime = fileType(a.Name, data)
	var preview []byte
	if inlineImage[a.Mime] {
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil && cfg.Width > 0 && cfg.Height > 0 && cfg.Width*cfg.Height <= 60_000_000 {
			a.Width, a.Height = cfg.Width, cfg.Height
			// Big pictures get a smaller copy for the conversation; GIFs
			// stay as they are (they may be animated).
			if a.Mime != "image/gif" && (cfg.Width > previewSize || cfg.Height > previewSize || len(data) > 400<<10) {
				preview = scaledJPEG(data, previewSize)
			}
		} else {
			a.Mime = "application/octet-stream" // claims to be a picture but is not readable
		}
	}
	a.Preview = preview != nil
	res, err := m.st.db.Exec(`INSERT INTO campfire_files(room_id, user_id, name, mime, size, width, height, data, preview, created)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, room, u.ID, a.Name, a.Mime, a.Size, a.Width, a.Height, data, preview, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	a.ID, _ = res.LastInsertId()
	return a, nil
}

func scaledJPEG(data []byte, max int) []byte {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w > h {
		w, h = max, h*max/w
	} else {
		w, h = w*max/h, max
	}
	if w < 1 || h < 1 {
		return nil
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Over, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 82}); err != nil {
		return nil
	}
	return buf.Bytes()
}

// claimFiles attaches uploads to a new message (inside its transaction).
func claimFiles(tx *sql.Tx, msg, room, uid int64, ids []int64) error {
	for _, id := range ids {
		res, err := tx.Exec(`UPDATE campfire_files SET message_id=? WHERE id=? AND room_id=? AND user_id=? AND message_id IS NULL`,
			msg, id, room, uid)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errors.New("an attached file is missing; please attach it again")
		}
	}
	return nil
}

// attach fills in the files of messages.
func (st *store) attach(msgs []*Message) error {
	if len(msgs) == 0 {
		return nil
	}
	byID := map[int64]*Message{}
	args := make([]any, 0, len(msgs))
	marks := make([]string, 0, len(msgs))
	for _, m := range msgs {
		byID[m.ID] = m
		args = append(args, m.ID)
		marks = append(marks, "?")
	}
	rows, err := st.db.Query(`SELECT id, message_id, name, mime, size, width, height, preview IS NOT NULL
		FROM campfire_files WHERE message_id IN (`+strings.Join(marks, ",")+`) ORDER BY id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a Attachment
		var msg int64
		if err := rows.Scan(&a.ID, &msg, &a.Name, &a.Mime, &a.Size, &a.Width, &a.Height, &a.Preview); err != nil {
			return err
		}
		if m := byID[msg]; m != nil {
			m.Files = append(m.Files, a)
		}
	}
	return rows.Err()
}

func (m *Module) pruneFiles() {
	m.st.db.Exec(`DELETE FROM campfire_files WHERE message_id IS NULL AND created < ?`, time.Now().Add(-unclaimedTTL).Unix())
}

// --- HTTP ---

func (m *Module) upload(w http.ResponseWriter, r *http.Request, u *server.User) {
	roomID, _ := strconv.ParseInt(r.URL.Query().Get("room"), 10, 64)
	room, err := m.st.access(roomID, u)
	if err != nil {
		m.fail(w, err)
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxFile+1))
	if err != nil {
		jsonError(w, http.StatusBadRequest, "The upload failed.")
		return
	}
	if len(data) > maxFile {
		jsonError(w, http.StatusRequestEntityTooLarge, "Files can be at most 25 MB.")
		return
	}
	a, err := m.storeFile(room.ID, u, r.URL.Query().Get("name"), data)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// shareFromFiles copies a file from the user's Files into the chat.
func (m *Module) shareFromFiles(w http.ResponseWriter, u *server.User, roomID int64, vpath string) {
	if u.Limited {
		jsonError(w, http.StatusForbidden, "Not allowed.")
		return
	}
	room, err := m.st.access(roomID, u)
	if err != nil {
		m.fail(w, err)
		return
	}
	ref, data, err := m.h.Files(u).ReadPath(vpath, maxFile)
	if err != nil {
		jsonError(w, http.StatusBadRequest, "The file could not be read (files can be at most 25 MB).")
		return
	}
	a, err := m.storeFile(room.ID, u, ref.Name, data)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// browse lists a folder of the user's Files for the "attach from Files" dialog.
func (m *Module) browse(w http.ResponseWriter, r *http.Request, u *server.User) {
	if u.Limited {
		jsonError(w, http.StatusForbidden, "Not allowed.")
		return
	}
	dir := r.URL.Query().Get("dir")
	if dir == "" {
		dir = "/"
	}
	list, err := m.h.Files(u).List(dir)
	if err != nil {
		jsonError(w, http.StatusNotFound, "The folder does not exist.")
		return
	}
	type entry struct {
		Name  string `json:"name"`
		Path  string `json:"path"`
		Dir   bool   `json:"dir,omitempty"`
		Size  int64  `json:"size,omitempty"`
		Mtime int64  `json:"mtime,omitempty"`
	}
	out := []entry{}
	for _, f := range list {
		if strings.HasPrefix(f.Name, ".") {
			continue
		}
		out = append(out, entry{Name: f.Name, Path: f.Path, Dir: f.IsDir, Size: f.Size, Mtime: f.Mtime})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	clean := "/" + strings.Trim(path.Clean("/"+dir), "/")
	parent := ""
	if clean != "/" {
		parent = path.Dir(clean)
	}
	writeJSON(w, http.StatusOK, map[string]any{"dir": clean, "parent": parent, "entries": out})
}

// serveFile sends an attachment to someone in its room.
func (m *Module) serveFile(w http.ResponseWriter, r *http.Request, u *server.User) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	var room, owner sql.NullInt64
	var msg sql.NullInt64
	var name, typ string
	var data, preview []byte
	q := `SELECT room_id, message_id, user_id, name, mime, NULL, preview FROM campfire_files WHERE id=?`
	wantPreview := r.URL.Query().Get("preview") == "1"
	if !wantPreview {
		q = `SELECT room_id, message_id, user_id, name, mime, data, NULL FROM campfire_files WHERE id=?`
	}
	if err := m.st.db.QueryRow(q, id).Scan(&room, &msg, &owner, &name, &typ, &data, &preview); err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := m.st.access(room.Int64, u); err != nil || (!msg.Valid && owner.Int64 != u.ID) {
		http.NotFound(w, r)
		return
	}
	if wantPreview {
		if preview == nil {
			// No smaller copy: the picture itself is small enough.
			m.st.db.QueryRow(`SELECT data FROM campfire_files WHERE id=?`, id).Scan(&data)
		} else {
			data, typ = preview, "image/jpeg"
		}
	}
	hd := w.Header()
	hd.Set("Content-Type", typ)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	hd.Set("Cache-Control", "private, max-age=31536000, immutable") // files never change
	disp := "attachment"
	if inlineImage[typ] && r.URL.Query().Get("dl") != "1" {
		disp = "inline"
	}
	hd.Set("Content-Disposition", mime.FormatMediaType(disp, map[string]string{"filename": name}))
	hd.Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method != http.MethodHead {
		w.Write(data)
	}
}
