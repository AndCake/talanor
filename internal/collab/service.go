package collab

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"talanor/internal/server"
)

// Service connects a Hub to the server: it authenticates editors, maps
// them to files, serves the HTTP API below a module's prefix and keeps
// rooms in step with file changes made elsewhere.
//
// API (all take ?file=<file id> or a JSON "file" field):
//
//	GET  events?file=&client=   Server-Sent Events: "init", then updates
//	POST push                   {file, epoch, seed, updates: [base64]}
//	POST awareness              {file, client, data: base64}
//	POST save                   {file, epoch, seq, state: base64, content}
type Service struct {
	Hub    *Hub
	Host   *server.Host
	Source string   // module id, used as event source of the module's own writes
	Exts   []string // file name endings the module edits (".md")
	// Exclude are endings handled by another module (".slides.md").
	Exclude []string
	// Validate checks content before it is written (optional).
	Validate func(content []byte) error
	// Decode turns a file into what the editor seeds from (optional; by
	// default the file content as is). A non-empty notice opens the file
	// read only, e.g. because saving would lose features of the file.
	// Pictures found in the file go into media.
	Decode func(name string, data []byte, media Media) (content, notice string, err error)
	// Encode turns the editor's saved content into the file (optional),
	// taking referenced pictures from media.
	Encode func(name string, content []byte, media Media) ([]byte, error)
	// Images enables the picture API (upload, import from Files, browse).
	Images bool
	// EditURL is the editor address of a file (for "save as").
	EditURL func(vpath string) string

	notices sync.Map // file id -> noticeEntry
}

// NewService wires a hub into a module. The module must have created the
// hub's tables first: h.Migrate(collab.Schema(table), ...).
func NewService(h *server.Host, source, table string, exts []string) (*Service, error) {
	sv := &Service{Hub: New(h.DB(), table), Host: h, Source: source, Exts: exts}
	h.Events().Subscribe(server.EventFileWritten, func(ev server.Event) {
		if ev.Source == source || !sv.Handles(ev.Path) {
			return
		}
		if err := sv.Hub.Reset(ev.FileID); err != nil {
			h.Logf("reset after external change of %s: %v", ev.Path, err)
		}
	})
	h.Events().Subscribe(server.EventFileDeleted, func(ev server.Event) {
		if !ev.IsDir {
			sv.Hub.Delete(ev.FileID)
		}
		// Files inside a deleted folder keep their (small) room rows until
		// they are pruned; their ids are never reused.
	})
	h.Every(time.Hour, func(context.Context) {
		if n, err := sv.Hub.Prune(6 * time.Hour); err != nil {
			h.Logf("prune: %v", err)
		} else if n > 0 {
			h.Logf("pruned %d idle documents", n)
		}
	})
	return sv, nil
}

func (sv *Service) Handles(name string) bool {
	lower := strings.ToLower(name)
	for _, e := range sv.Exclude {
		if strings.HasSuffix(lower, e) {
			return false
		}
	}
	for _, e := range sv.Exts {
		if strings.HasSuffix(lower, e) {
			return true
		}
	}
	return false
}

type noticeEntry struct{ etag, notice string }

// notice tells why a file must stay read only ("" when it can be edited).
func (sv *Service) notice(ref *server.FileRef, fs *server.Files) string {
	if sv.Decode == nil {
		return ""
	}
	if e, ok := sv.notices.Load(ref.ID); ok && e.(noticeEntry).etag == ref.Etag {
		return e.(noticeEntry).notice
	}
	data, err := fs.Read(ref, MaxContent)
	if err != nil {
		return ""
	}
	_, n, err := sv.Decode(ref.Name, data, sv.Hub.Media(ref.ID))
	if err != nil {
		n = err.Error()
	}
	sv.notices.Store(ref.ID, noticeEntry{ref.Etag, n})
	return n
}

var validClient = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

func jsonError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// file resolves the file an API request is about.
func (sv *Service) file(sess *server.Session, id int64) (*server.FileRef, *server.Files, error) {
	fs := sv.Host.Files(sess.User)
	ref, err := fs.ByID(id)
	if err != nil || ref == nil || !sv.Handles(ref.Name) {
		return nil, nil, server.ErrFileNotFound
	}
	return ref, fs, nil
}

// ServeAPI handles the collaboration API; rest is the path below the
// module's API prefix.
func (sv *Service) ServeAPI(w http.ResponseWriter, r *http.Request, rest string) {
	sess := sv.Host.Session(r)
	if sess == nil {
		jsonError(w, http.StatusUnauthorized, "Please log in again.")
		return
	}
	if rest == "events" {
		if r.Method != http.MethodGet {
			jsonError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		sv.serveEvents(w, r, sess)
		return
	}
	if sv.Images && (rest == "media" || rest == "browse") {
		sv.serveMedia(w, r, sess, rest)
		return
	}
	if r.Method != http.MethodPost || !sess.CheckCSRF(r) {
		jsonError(w, http.StatusForbidden, "Invalid request.")
		return
	}
	var in struct {
		File    int64    `json:"file"`
		Epoch   int64    `json:"epoch"`
		Seq     int64    `json:"seq"`
		Seed    bool     `json:"seed"`
		Updates []string `json:"updates"`
		Client  string   `json:"client"`
		Data    string   `json:"data"`
		State   string   `json:"state"`
		Content *string  `json:"content"`
		Name    string   `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 3*MaxContent)).Decode(&in); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid request.")
		return
	}
	ref, fs, err := sv.file(sess, in.File)
	if err != nil {
		jsonError(w, http.StatusNotFound, "The file does not exist (anymore).")
		return
	}
	switch rest {
	case "awareness":
		if !validClient.MatchString(in.Client) {
			jsonError(w, http.StatusBadRequest, "Invalid client.")
			return
		}
		data, err := decodeB64(in.Data)
		if err != nil {
			jsonError(w, http.StatusBadRequest, "Invalid data.")
			return
		}
		sv.Hub.Awareness(ref.ID, in.Client, data)
		writeJSON(w, http.StatusOK, map[string]any{})
	case "saveas":
		sv.saveAs(w, ref, fs, in.Name, in.Content)
	case "push":
		if !ref.CanWrite {
			jsonError(w, http.StatusForbidden, "You may only read this file.")
			return
		}
		if n := sv.notice(ref, fs); n != "" {
			jsonError(w, http.StatusForbidden, n)
			return
		}
		updates := make([][]byte, 0, len(in.Updates))
		for _, u := range in.Updates {
			b, err := decodeB64(u)
			if err != nil {
				jsonError(w, http.StatusBadRequest, "Invalid update.")
				return
			}
			updates = append(updates, b)
		}
		seq, err := sv.Hub.Push(ref.ID, in.Epoch, updates, in.Seed)
		if err != nil {
			sv.hubError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"seq": seq})
	case "save":
		if !ref.CanWrite {
			jsonError(w, http.StatusForbidden, "You may only read this file.")
			return
		}
		if n := sv.notice(ref, fs); n != "" {
			jsonError(w, http.StatusForbidden, n)
			return
		}
		state, err := decodeB64(in.State)
		if err != nil || in.Content == nil {
			jsonError(w, http.StatusBadRequest, "Invalid request.")
			return
		}
		content := []byte(*in.Content)
		if len(content) > MaxContent {
			jsonError(w, http.StatusRequestEntityTooLarge, "The document is too large.")
			return
		}
		if sv.Validate != nil {
			if err := sv.Validate(content); err != nil {
				jsonError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		if sv.Encode != nil {
			if content, err = sv.Encode(ref.Name, content, sv.Hub.Media(ref.ID)); err != nil {
				jsonError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		var newRef *server.FileRef
		saved, err := sv.Hub.Save(ref.ID, in.Epoch, in.Seq, state, func() error {
			var err error
			newRef, err = fs.Write(ref, content, sv.Source)
			return err
		})
		if newRef != nil {
			sv.notices.Store(ref.ID, noticeEntry{newRef.Etag, ""})
		}
		if err != nil {
			sv.hubError(w, err)
			return
		}
		out := map[string]any{"saved": saved}
		if newRef != nil {
			out["etag"], out["mtime"] = newRef.Etag, newRef.Mtime
		}
		writeJSON(w, http.StatusOK, out)
	default:
		jsonError(w, http.StatusNotFound, "Unknown request.")
	}
}

func (sv *Service) hubError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrSeedConflict), errors.Is(err, ErrNotSeeded):
		jsonError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrTooLarge):
		jsonError(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, server.ErrForbidden):
		jsonError(w, http.StatusForbidden, "You may only read this file.")
	default:
		sv.Host.Logf("collab: %v", err)
		jsonError(w, http.StatusInternalServerError, "The change could not be stored. Please try again.")
	}
}

// Init is the first event of a stream.
type Init struct {
	State
	File     int64  `json:"file"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	CanWrite bool   `json:"canWrite"`
	Notice   string `json:"notice,omitempty"`  // why the file is read only
	Content  string `json:"content,omitempty"` // the file, when the room needs seeding
	Seeded   bool   `json:"seeded"`
}

func (sv *Service) serveEvents(w http.ResponseWriter, r *http.Request, sess *server.Session) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("file"), 10, 64)
	client := r.URL.Query().Get("client")
	if !validClient.MatchString(client) {
		jsonError(w, http.StatusBadRequest, "Invalid client.")
		return
	}
	ref, fs, err := sv.file(sess, id)
	if err != nil {
		jsonError(w, http.StatusNotFound, "The file does not exist (anymore).")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		jsonError(w, http.StatusInternalServerError, "Streaming is not supported.")
		return
	}
	sub, st, err := sv.Hub.Join(ref.ID, client)
	if err != nil {
		sv.hubError(w, err)
		return
	}
	defer sv.Hub.Leave(sub)
	init := Init{State: *st, File: ref.ID, Name: ref.Name, Path: ref.Path, CanWrite: ref.CanWrite, Seeded: len(st.Updates) > 0}
	if !init.Seeded {
		b, err := fs.Read(ref, MaxContent)
		if err != nil {
			sv.hubError(w, err)
			return
		}
		init.Content = string(b)
		if sv.Decode != nil {
			content, notice, err := sv.Decode(ref.Name, b, sv.Hub.Media(ref.ID))
			if err != nil {
				jsonError(w, http.StatusUnprocessableEntity, err.Error())
				return
			}
			init.Content = content
			sv.notices.Store(ref.ID, noticeEntry{ref.Etag, notice})
			if notice != "" {
				init.Notice, init.CanWrite = notice, false
			}
		}
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // nginx: do not buffer the stream
	w.WriteHeader(http.StatusOK)
	b, _ := json.Marshal(init)
	io.WriteString(w, "retry: 2000\nevent: init\ndata: "+string(b)+"\n\n")
	flusher.Flush()

	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			io.WriteString(w, ": ping\n\n")
			flusher.Flush()
		case m, ok := <-sub.C:
			if !ok {
				return // dropped (too slow); the browser reconnects and catches up
			}
			if _, err := io.WriteString(w, encodeEvent(m)); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// saveAs stores the editor's content as a new file next to the original
// (or in /Documents when that folder is read only) and returns its editor
// address. Used for "make an editable copy" and "convert to .xlsx".
func (sv *Service) saveAs(w http.ResponseWriter, ref *server.FileRef, fs *server.Files, name string, content *string) {
	name = path.Base(strings.TrimSpace(name))
	if content == nil || sv.EditURL == nil || name == "" || name == "." || name == "/" || !sv.Handles(name) {
		jsonError(w, http.StatusBadRequest, "Invalid request.")
		return
	}
	data := []byte(*content)
	if len(data) > MaxContent {
		jsonError(w, http.StatusRequestEntityTooLarge, "The document is too large.")
		return
	}
	if sv.Encode != nil {
		var err error
		if data, err = sv.Encode(name, data, sv.Hub.Media(ref.ID)); err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	newRef, err := fs.Create(path.Dir(ref.Path), name, data, false)
	if err != nil {
		newRef, err = fs.Create("/Documents", name, data, true)
	}
	if err != nil {
		jsonError(w, http.StatusForbidden, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": sv.Host.URL(sv.EditURL(newRef.Path)), "path": newRef.Path})
}

// --- pictures ---

func (sv *Service) serveMedia(w http.ResponseWriter, r *http.Request, sess *server.Session, rest string) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("file"), 10, 64)
	ref, fs, err := sv.file(sess, id)
	if err != nil {
		jsonError(w, http.StatusNotFound, "The file does not exist (anymore).")
		return
	}
	media := sv.Hub.Media(ref.ID)
	if r.Method == http.MethodGet && rest == "media" {
		mime, data, err := media.Get(r.URL.Query().Get("id"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", mime)
		h.Set("Cache-Control", "private, max-age=31536000, immutable") // ids are content hashes
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'")
		w.Write(data)
		return
	}
	if r.Method == http.MethodGet && rest == "browse" {
		sv.browse(w, fs, r.URL.Query().Get("dir"))
		return
	}
	if r.Method != http.MethodPost || rest != "media" || !sess.CheckCSRF(r) {
		jsonError(w, http.StatusForbidden, "Invalid request.")
		return
	}
	if !ref.CanWrite || sv.notice(ref, fs) != "" {
		jsonError(w, http.StatusForbidden, "You may only read this file.")
		return
	}
	var data []byte
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		// {"path": "/Photos/x.jpg"}: copy a picture from the user's files.
		var in struct {
			Path string `json:"path"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			jsonError(w, http.StatusBadRequest, "Invalid request.")
			return
		}
		if _, data, err = fs.ReadPath(in.Path, MaxImage); err != nil {
			jsonError(w, http.StatusNotFound, "The picture could not be read.")
			return
		}
	} else {
		data, err = io.ReadAll(io.LimitReader(r.Body, MaxImage+1))
		if err != nil {
			jsonError(w, http.StatusBadRequest, "The upload failed.")
			return
		}
	}
	img, err := NormalizeImage(data)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	mid, err := media.Put(img.Mime, img.Data)
	if err != nil {
		sv.hubError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": mid, "src": "media:" + mid, "width": img.Width, "height": img.Height})
}

var imageExts = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".bmp": true}

// browse lists folders and pictures for the "insert from Files" dialog.
func (sv *Service) browse(w http.ResponseWriter, fs *server.Files, dir string) {
	if dir == "" {
		dir = "/"
	}
	list, err := fs.List(dir)
	if err != nil {
		jsonError(w, http.StatusNotFound, "The folder does not exist.")
		return
	}
	type entry struct {
		Name string `json:"name"`
		Path string `json:"path"`
		Size int64  `json:"size,omitempty"`
		ID   int64  `json:"id,omitempty"`
	}
	folders, images := []entry{}, []entry{}
	for _, f := range list {
		if strings.HasPrefix(f.Name, ".") {
			continue
		}
		switch {
		case f.IsDir:
			folders = append(folders, entry{Name: f.Name, Path: f.Path})
		case imageExts[strings.ToLower(path.Ext(f.Name))] && f.Size <= MaxImage:
			images = append(images, entry{Name: f.Name, Path: f.Path, Size: f.Size, ID: f.ID})
		}
	}
	sort.Slice(folders, func(i, j int) bool { return strings.ToLower(folders[i].Name) < strings.ToLower(folders[j].Name) })
	sort.Slice(images, func(i, j int) bool { return strings.ToLower(images[i].Name) < strings.ToLower(images[j].Name) })
	clean := "/" + strings.Trim(path.Clean("/"+dir), "/")
	parent := ""
	if clean != "/" {
		parent = path.Dir(clean)
	}
	writeJSON(w, http.StatusOK, map[string]any{"dir": clean, "parent": parent, "folders": folders, "images": images})
}
