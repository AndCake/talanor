package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Nextcloud Notes API (v1, plus the older v0.2) on top of plain Markdown
// files in the user's notes folder, exactly like the Notes app does it.
// A note's id is the file id; its category is the sub folder.

type notesSettings struct {
	NotesPath  string `json:"notesPath"`
	FileSuffix string `json:"fileSuffix"`
	NoteMode   string `json:"noteMode"`
}

func (s *Server) getNotesSettings(u *User) notesSettings {
	return notesSettings{
		NotesPath:  s.userSetting(u.ID, "notes.path", "Notes"),
		FileSuffix: s.userSetting(u.ID, "notes.suffix", ".md"),
		NoteMode:   s.userSetting(u.ID, "notes.mode", "edit"),
	}
}

type note struct {
	fi       *fileInfo
	title    string
	category string
	etag     string
}

func (n *note) modified() int64 { return n.fi.Mtime }

func noteEtag(fi *fileInfo, title, category string) string {
	return md5Hex([]byte(fmt.Sprintf("%d|%s|%s|%t|%d|%s", fi.ID, title, category, fi.Favorite, fi.Mtime, fi.Etag)))
}

func isNoteFile(name, suffix string) bool {
	if strings.HasPrefix(name, ".") {
		return false
	}
	ext := strings.ToLower(path.Ext(name))
	return ext == ".md" || ext == ".txt" || ext == ".markdown" || (suffix != "" && ext == strings.ToLower(suffix))
}

func (s *Server) noteFromFile(fi *fileInfo, notesDir string) *note {
	ext := path.Ext(fi.Name)
	n := &note{fi: fi, title: strings.TrimSuffix(fi.Name, ext)}
	parent := parentOf(fi.Path)
	if parent != notesDir && isAncestor(notesDir, parent) {
		n.category = strings.TrimPrefix(parent, notesDir+"/")
		if notesDir == "" {
			n.category = parent
		}
	}
	n.etag = noteEtag(fi, n.title, n.category)
	return n
}

func (s *Server) notesDir(u *User) (string, error) {
	st := s.getNotesSettings(u)
	dir, ok := cleanRel(st.NotesPath)
	if !ok {
		return "", errors.New("invalid notes path")
	}
	if err := s.ensureDirs(u, dir); err != nil {
		return "", err
	}
	return dir, nil
}

func (s *Server) listNotes(u *User) ([]*note, string, error) {
	dir, err := s.notesDir(u)
	if err != nil {
		return nil, "", err
	}
	if err := s.scanTree(u, dir); err != nil {
		return nil, "", err
	}
	cond, args := descendantsWhere(dir)
	files, err := collectFiles(s.db.Query(`SELECT `+fileCols+` FROM files WHERE user_id=? AND is_dir=0 AND `+cond,
		append([]any{u.ID}, args...)...))
	if err != nil {
		return nil, "", err
	}
	s.applyFavorites(u.ID, files)
	suffix := s.getNotesSettings(u).FileSuffix
	var notes []*note
	for _, fi := range files {
		if isNoteFile(fi.Name, suffix) && !hiddenPath(fi.Path, dir) {
			notes = append(notes, s.noteFromFile(fi, dir))
		}
	}
	return notes, dir, nil
}

// hiddenPath reports whether any path element below dir starts with a dot.
func hiddenPath(p, dir string) bool {
	rest := strings.TrimPrefix(p, dir)
	for _, seg := range strings.Split(rest, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func (s *Server) getNote(u *User, id int64) (*note, string, error) {
	dir, err := s.notesDir(u)
	if err != nil {
		return nil, "", err
	}
	fi, err := s.dbGetFileByID(u.ID, id)
	if err != nil || fi == nil {
		return nil, dir, err
	}
	// Make sure the cached metadata is current.
	if fi, err = s.statSync(u, fi.Path); err != nil || fi == nil {
		return nil, dir, err
	}
	s.applyFavorites(u.ID, []*fileInfo{fi})
	if fi.IsDir || !isAncestor(dir, fi.Path) || !isNoteFile(fi.Name, s.getNotesSettings(u).FileSuffix) {
		return nil, dir, nil
	}
	return s.noteFromFile(fi, dir), dir, nil
}

func (s *Server) noteJSON(u *User, n *note, exclude map[string]bool) map[string]any {
	m := map[string]any{
		"id":        n.fi.ID,
		"etag":      n.etag,
		"readonly":  false,
		"modified":  n.fi.Mtime,
		"title":     n.title,
		"category":  n.category,
		"favorite":  n.fi.Favorite,
		"error":     false,
		"errorType": "",
	}
	if !exclude["content"] {
		data, err := os.ReadFile(s.absPath(u, n.fi.Path))
		if err != nil {
			m["error"] = true
			m["errorType"] = "file_read_error"
		}
		m["content"] = string(data)
	}
	for k := range exclude {
		if k != "id" {
			delete(m, k)
		}
	}
	return m
}

type noteInput struct {
	Title    *string `json:"title"`
	Content  *string `json:"content"`
	Category *string `json:"category"`
	Modified *int64  `json:"modified"`
	Favorite *bool   `json:"favorite"`
}

func notesError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"status": status, "message": msg})
}

func (s *Server) handleNotes(w http.ResponseWriter, r *http.Request, rest string) {
	ai := s.authenticate(r)
	if ai == nil {
		w.Header().Set("WWW-Authenticate", `Basic realm="Nextcloud", charset="UTF-8"`)
		notesError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	u := ai.user
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) < 2 || (parts[0] != "v1" && parts[0] != "v0.2") {
		notesError(w, http.StatusNotFound, "Unknown API version")
		return
	}
	legacy := parts[0] == "v0.2"
	switch {
	case parts[1] == "settings" && len(parts) == 2 && !legacy:
		s.notesSettingsHandler(w, r, u)
	case parts[1] == "notes" && len(parts) == 2:
		switch r.Method {
		case http.MethodGet:
			s.notesList(w, r, u)
		case http.MethodPost:
			s.notesCreate(w, r, u, legacy)
		default:
			notesError(w, http.StatusMethodNotAllowed, "Method not allowed")
		}
	case parts[1] == "notes" && len(parts) == 3:
		id, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			if parts[2] == "undo" {
				notesError(w, http.StatusNotFound, "Not supported")
				return
			}
			notesError(w, http.StatusBadRequest, "Invalid note id")
			return
		}
		switch r.Method {
		case http.MethodGet:
			s.notesGet(w, r, u, id)
		case http.MethodPut:
			s.notesUpdate(w, r, u, id, legacy)
		case http.MethodDelete:
			s.notesDelete(w, r, u, id)
		default:
			notesError(w, http.StatusMethodNotAllowed, "Method not allowed")
		}
	default:
		notesError(w, http.StatusNotFound, "Not found")
	}
}

func parseExclude(r *http.Request) map[string]bool {
	ex := map[string]bool{}
	for _, f := range strings.Split(r.URL.Query().Get("exclude"), ",") {
		if f = strings.TrimSpace(f); f != "" {
			ex[f] = true
		}
	}
	return ex
}

func (s *Server) notesList(w http.ResponseWriter, r *http.Request, u *User) {
	notes, _, err := s.listNotes(u)
	if err != nil {
		s.log.Printf("notes: %v", err)
		notesError(w, http.StatusInternalServerError, "Could not list notes")
		return
	}
	q := r.URL.Query()
	if cat, ok := q["category"]; ok {
		filtered := notes[:0]
		for _, n := range notes {
			if n.category == cat[0] {
				filtered = append(filtered, n)
			}
		}
		notes = filtered
	}
	sort.Slice(notes, func(i, j int) bool {
		if notes[i].modified() != notes[j].modified() {
			return notes[i].modified() > notes[j].modified()
		}
		return notes[i].fi.ID < notes[j].fi.ID
	})

	// The list etag covers all notes and the query parameters.
	h := []byte(r.URL.RawQuery)
	for _, n := range notes {
		h = append(h, n.etag...)
	}
	listEtag := `"` + md5Hex(h) + `"`
	if inm := r.Header.Get("If-None-Match"); inm != "" && etagMatches(inm, strings.Trim(listEtag, `"`)) {
		w.Header().Set("ETag", listEtag)
		w.WriteHeader(http.StatusNotModified)
		return
	}

	exclude := parseExclude(r)
	pruneBefore, _ := strconv.ParseInt(q.Get("pruneBefore"), 10, 64)
	chunkSize, _ := strconv.Atoi(q.Get("chunkSize"))
	offset, _ := strconv.Atoi(q.Get("chunkCursor"))
	chunkStart, chunkEnd := 0, len(notes)
	if chunkSize > 0 {
		chunkStart = min(offset, len(notes))
		chunkEnd = min(chunkStart+chunkSize, len(notes))
		if chunkEnd < len(notes) {
			w.Header().Set("X-Notes-Chunk-Cursor", strconv.Itoa(chunkEnd))
		}
	}
	out := make([]any, 0, len(notes))
	for i, n := range notes {
		inChunk := i >= chunkStart && i < chunkEnd
		if !inChunk || (pruneBefore > 0 && n.modified() < pruneBefore) {
			out = append(out, map[string]any{"id": n.fi.ID})
			continue
		}
		out = append(out, s.noteJSON(u, n, exclude))
	}
	w.Header().Set("ETag", listEtag)
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) notesGet(w http.ResponseWriter, r *http.Request, u *User, id int64) {
	n, _, err := s.getNote(u, id)
	if err != nil {
		notesError(w, http.StatusInternalServerError, "Could not read note")
		return
	}
	if n == nil {
		notesError(w, http.StatusNotFound, "Note not found")
		return
	}
	if inm := r.Header.Get("If-None-Match"); inm != "" && etagMatches(inm, n.etag) {
		w.Header().Set("ETag", `"`+n.etag+`"`)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("ETag", `"`+n.etag+`"`)
	writeJSON(w, http.StatusOK, s.noteJSON(u, n, parseExclude(r)))
}

func readNoteInput(r *http.Request) (*noteInput, error) {
	in := &noteInput{}
	body, err := io.ReadAll(io.LimitReader(r.Body, 50<<20))
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return in, nil
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		r.Body = io.NopCloser(bytes.NewReader(body))
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		set := func(k string) *string {
			if _, ok := r.PostForm[k]; ok {
				v := r.PostForm.Get(k)
				return &v
			}
			return nil
		}
		in.Title, in.Content, in.Category = set("title"), set("content"), set("category")
		if v := set("modified"); v != nil {
			n, _ := strconv.ParseInt(*v, 10, 64)
			in.Modified = &n
		}
		if v := set("favorite"); v != nil {
			b := *v == "1" || *v == "true"
			in.Favorite = &b
		}
		return in, nil
	}
	// Tolerate "favorite": 0/1 and "modified" as string.
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	str := func(k string) *string {
		v, ok := raw[k]
		if !ok || string(v) == "null" {
			return nil
		}
		var s string
		if json.Unmarshal(v, &s) != nil {
			s = strings.Trim(string(v), `"`)
		}
		return &s
	}
	in.Title, in.Content, in.Category = str("title"), str("content"), str("category")
	if v := str("modified"); v != nil {
		if n, err := strconv.ParseInt(*v, 10, 64); err == nil {
			in.Modified = &n
		}
	}
	if v := str("favorite"); v != nil {
		b := *v == "1" || *v == "true"
		in.Favorite = &b
	}
	return in, nil
}

var titleReplacer = strings.NewReplacer("/", "-", "\\", "-", ":", "-", "*", "-", "?", "-", `"`, "-", "<", "-", ">", "-", "|", "-", "\x00", "", "\n", " ", "\r", " ", "\t", " ")

func sanitizeTitle(t string) string {
	t = strings.TrimSpace(titleReplacer.Replace(t))
	t = strings.TrimLeft(t, ".")
	for utf8.RuneCountInString(t) > 100 {
		_, size := utf8.DecodeLastRuneInString(t)
		t = t[:len(t)-size]
	}
	t = strings.TrimSpace(t)
	if t == "" {
		t = "New note"
	}
	return t
}

// titleFromContent derives a title from the first non-empty line, like the
// Notes app does.
func titleFromContent(content string) string {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimLeft(line, "#*+-> ")
		line = strings.Trim(line, "*_~` ")
		if line != "" {
			return line
		}
	}
	return ""
}

func sanitizeCategory(c string) string {
	c = strings.ReplaceAll(c, "\\", "/")
	var segs []string
	for _, seg := range strings.Split(c, "/") {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		segs = append(segs, sanitizeTitle(seg))
	}
	return strings.Join(segs, "/")
}

// noteTarget finds a free file name for a note in the given category.
// self is the note's current path (allowed to be reused), or "".
func (s *Server) noteTarget(u *User, notesDir, category, title, suffix, self string) (string, error) {
	dir := joinRel(notesDir, category)
	if err := s.ensureDirs(u, dir); err != nil {
		return "", err
	}
	if suffix == "" {
		suffix = ".md"
	}
	for i := 1; i < 1000; i++ {
		name := title + suffix
		if i > 1 {
			name = fmt.Sprintf("%s (%d)%s", title, i, suffix)
		}
		rel := joinRel(dir, name)
		if rel == self {
			return rel, nil
		}
		if _, err := os.Lstat(s.absPath(u, rel)); errors.Is(err, os.ErrNotExist) {
			return rel, nil
		}
	}
	return "", errors.New("no free file name")
}

func (s *Server) notesCreate(w http.ResponseWriter, r *http.Request, u *User, legacy bool) {
	in, err := readNoteInput(r)
	if err != nil {
		notesError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	dir, err := s.notesDir(u)
	if err != nil {
		notesError(w, http.StatusInternalServerError, err.Error())
		return
	}
	content := ""
	if in.Content != nil {
		content = *in.Content
	}
	title := ""
	if in.Title != nil && !legacy {
		title = *in.Title
	}
	if title == "" {
		title = titleFromContent(content)
	}
	category := ""
	if in.Category != nil {
		category = sanitizeCategory(*in.Category)
	}
	rel, err := s.noteTarget(u, dir, category, sanitizeTitle(title), s.getNotesSettings(u).FileSuffix, "")
	if err != nil {
		notesError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var mtime int64
	if in.Modified != nil && *in.Modified > 0 {
		mtime = *in.Modified
	}
	fi, _, err := s.storeFile(u, rel, strings.NewReader(content), uploadOpts{expected: -1, mtime: mtime})
	if errors.Is(err, errQuota) {
		notesError(w, http.StatusInsufficientStorage, "Not enough storage space")
		return
	}
	if err != nil {
		notesError(w, http.StatusInternalServerError, "Could not save note")
		return
	}
	if in.Favorite != nil && *in.Favorite {
		s.setFavorite(u.ID, fi.ID, true)
		fi.Favorite = true
	}
	n := s.noteFromFile(fi, dir)
	w.Header().Set("ETag", `"`+n.etag+`"`)
	writeJSON(w, http.StatusOK, s.noteJSON(u, n, nil))
}

func (s *Server) notesUpdate(w http.ResponseWriter, r *http.Request, u *User, id int64, legacy bool) {
	n, dir, err := s.getNote(u, id)
	if err != nil {
		notesError(w, http.StatusInternalServerError, "Could not read note")
		return
	}
	if n == nil {
		notesError(w, http.StatusNotFound, "Note not found")
		return
	}
	if im := r.Header.Get("If-Match"); im != "" && !etagMatches(im, n.etag) {
		writeJSON(w, http.StatusPreconditionFailed, s.noteJSON(u, n, nil))
		return
	}
	in, err := readNoteInput(r)
	if err != nil {
		notesError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	rel := n.fi.Path
	if in.Content != nil {
		if _, _, err := s.storeFile(u, rel, strings.NewReader(*in.Content), uploadOpts{expected: -1}); err != nil {
			if errors.Is(err, errQuota) {
				notesError(w, http.StatusInsufficientStorage, "Not enough storage space")
				return
			}
			notesError(w, http.StatusInternalServerError, "Could not save note")
			return
		}
	}
	title, category := n.title, n.category
	if in.Title != nil && *in.Title != "" && !legacy {
		title = sanitizeTitle(*in.Title)
	} else if legacy && in.Content != nil {
		title = sanitizeTitle(titleFromContent(*in.Content))
	}
	if in.Category != nil {
		category = sanitizeCategory(*in.Category)
	}
	if title != n.title || category != n.category {
		suffix := path.Ext(n.fi.Name)
		target, err := s.noteTarget(u, dir, category, title, suffix, rel)
		if err != nil {
			notesError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if target != rel {
			if err := s.movePath(u, rel, target); err != nil {
				notesError(w, http.StatusInternalServerError, "Could not rename note")
				return
			}
			rel = target
		}
	}
	if in.Modified != nil && *in.Modified > 0 {
		s.setMtime(u, rel, *in.Modified)
	} else if in.Content == nil && (title != n.title || category != n.category) {
		// keep the original modification time for pure renames
		s.setMtime(u, rel, n.fi.Mtime)
	}
	if in.Favorite != nil {
		s.setFavorite(u.ID, n.fi.ID, *in.Favorite)
	}
	fi, err := s.statSync(u, rel)
	if err != nil || fi == nil {
		notesError(w, http.StatusInternalServerError, "Could not read note")
		return
	}
	s.applyFavorites(u.ID, []*fileInfo{fi})
	updated := s.noteFromFile(fi, dir)
	w.Header().Set("ETag", `"`+updated.etag+`"`)
	writeJSON(w, http.StatusOK, s.noteJSON(u, updated, nil))
}

func (s *Server) notesDelete(w http.ResponseWriter, r *http.Request, u *User, id int64) {
	n, _, err := s.getNote(u, id)
	if err != nil {
		notesError(w, http.StatusInternalServerError, "Could not read note")
		return
	}
	if n == nil {
		notesError(w, http.StatusNotFound, "Note not found")
		return
	}
	if err := s.trashPath(u, n.fi.Path, u.ID); err != nil {
		notesError(w, http.StatusInternalServerError, "Could not delete note")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (s *Server) notesSettingsHandler(w http.ResponseWriter, r *http.Request, u *User) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.getNotesSettings(u))
	case http.MethodPut, http.MethodPost:
		var in map[string]any
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
			notesError(w, http.StatusBadRequest, "Invalid request body")
			return
		}
		if v, ok := in["notesPath"].(string); ok {
			if p, ok := cleanRel(v); ok && p != "" {
				s.setUserSetting(u.ID, "notes.path", p)
			}
		}
		if v, ok := in["fileSuffix"].(string); ok {
			if v == ".md" || v == ".txt" || (strings.HasPrefix(v, ".") && len(v) <= 10 && !strings.ContainsAny(v, "/\\")) {
				s.setUserSetting(u.ID, "notes.suffix", v)
			}
		}
		if v, ok := in["noteMode"].(string); ok && (v == "edit" || v == "preview" || v == "rich") {
			s.setUserSetting(u.ID, "notes.mode", v)
		}
		writeJSON(w, http.StatusOK, s.getNotesSettings(u))
	default:
		notesError(w, http.StatusMethodNotAllowed, "Method not allowed")
	}
}
