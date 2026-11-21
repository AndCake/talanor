package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// Task attachments are normal files of the board owner, stored in
// "Tasks/<board name>/". The card references them with an ATTACH property
// (the WebDAV URL, so other clients can open it) carrying the file id.
//
// task_attachments records which files were attached to which board: only
// those can be fetched or deleted through the board, so a board member
// cannot reach other files of the owner by writing an ATTACH line by hand.

const (
	taskAttachFolder = "Tasks"
	attachIDParam    = "X-GONEXT-FILEID"
)

type taskAttachment struct {
	ID   string `json:"id,omitempty"` // file id; empty for links added by other apps
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
	Size int64  `json:"size,omitempty"`
	URL  string `json:"url,omitempty"` // only for links without file id
}

func taskAttachments(t *vnode) []taskAttachment {
	var out []taskAttachment
	for _, l := range t.props("ATTACH") {
		if strings.EqualFold(l.param("VALUE"), "BINARY") || l.param("ENCODING") != "" {
			continue // inline data: not supported
		}
		a := taskAttachment{ID: l.param(attachIDParam), Name: l.param("FILENAME"), Type: l.param("FMTTYPE")}
		a.Size, _ = strconv.ParseInt(l.param("SIZE"), 10, 64)
		val := strings.TrimSpace(l.Value)
		if _, err := strconv.ParseInt(a.ID, 10, 64); err != nil {
			a.ID = ""
		}
		if a.Name == "" {
			if u, err := url.Parse(val); err == nil {
				a.Name = path.Base(u.Path)
			}
		}
		if a.ID == "" {
			if !strings.HasPrefix(val, "https://") && !strings.HasPrefix(val, "http://") {
				continue
			}
			a.URL = val
		}
		if a.Name == "" || a.Name == "/" || a.Name == "." {
			a.Name = "attachment"
		}
		out = append(out, a)
	}
	return out
}

// boardOwner returns the user who owns the board's collection.
func (s *Server) boardOwner(c *collection) (*User, error) {
	var uid int64
	if err := s.db.QueryRow(`SELECT user_id FROM collections WHERE id=?`, c.ID).Scan(&uid); err != nil {
		return nil, err
	}
	return s.userByID(uid)
}

// attachFolder is the owner's folder for the board's attachments.
func (s *Server) attachFolder(c *collection) string {
	var name, uri string
	s.db.QueryRow(`SELECT displayname, uri FROM collections WHERE id=?`, c.ID).Scan(&name, &uri)
	if strings.TrimSpace(name) == "" {
		name = uri
	}
	name = strings.Trim(strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r < 32 {
			return '-'
		}
		return r
	}, strings.TrimSpace(name)), ". ")
	if !validName(name) {
		name = "Board"
	}
	return joinRel(taskAttachFolder, name)
}

// freeFileName returns name, or "name (2).ext", … if it exists in dir.
func freeFileName(v *view, dir, name string) string {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if ext == name {
		ext, base = "", name
	}
	cand := name
	for i := 2; ; i++ {
		if n, _ := v.stat(joinRel(dir, cand)); n == nil {
			return cand
		}
		cand = fmt.Sprintf("%s (%d)%s", base, i, ext)
	}
}

// loadCard returns a card of the board for changing it.
func (s *Server) loadCard(c *collection, uri string) (*pimObject, *vnode, *vnode, error) {
	if !validTaskURI(uri) {
		return nil, nil, nil, errors.New("invalid card")
	}
	o, err := s.getObject(c, uri)
	if err != nil {
		return nil, nil, nil, err
	}
	if o == nil {
		return nil, nil, nil, errors.New("the card does not exist (yet)")
	}
	cal, t := mainTodo(o.Data)
	if t == nil || isColumn(t) {
		return nil, nil, nil, errors.New("not a card")
	}
	return o, cal, t, nil
}

// taskAttachUpload stores the uploaded file (multipart, one file) and
// attaches it to the card ?card=.
func (s *Server) taskAttachUpload(w http.ResponseWriter, r *http.Request, c *collection, loc *time.Location) {
	if c.ReadOnly {
		taskError(w, http.StatusForbidden, "this board is shared with you read-only")
		return
	}
	cardURI := r.URL.Query().Get("card")
	if _, _, _, err := s.loadCard(c, cardURI); err != nil {
		taskError(w, http.StatusNotFound, err.Error())
		return
	}
	owner, err := s.boardOwner(c)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if owner.Quota >= 0 && r.ContentLength > s.quotaAvailable(owner) {
		taskError(w, http.StatusInsufficientStorage, "not enough storage space left")
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		taskError(w, 400, "invalid upload")
		return
	}
	var part io.ReadCloser
	var name string
	for {
		p, err := mr.NextPart()
		if err != nil {
			taskError(w, 400, "no file in the upload")
			return
		}
		if p.FormName() == "file" && p.FileName() != "" {
			part, name = p, path.Base(strings.ReplaceAll(p.FileName(), "\\", "/"))
			break
		}
		p.Close()
	}
	defer part.Close()
	if !validName(name) {
		taskError(w, 400, "invalid file name")
		return
	}
	ov := s.userView(owner)
	folder := s.attachFolder(c)
	if _, err := s.mkdirAll(ov, folder); err != nil {
		taskError(w, http.StatusConflict, "the attachment folder "+folder+" could not be created")
		return
	}
	rel := joinRel(folder, freeFileName(ov, folder, name))
	fi, _, err := s.storeFile(owner, rel, part, uploadOpts{expected: -1})
	if errors.Is(err, errQuota) {
		taskError(w, http.StatusInsufficientStorage, "not enough storage space left")
		return
	}
	if err != nil {
		s.log.Printf("task attachment %s: %v", rel, err)
		taskError(w, http.StatusInternalServerError, "the upload failed")
		return
	}
	s.db.Exec(`INSERT OR IGNORE INTO task_attachments(collection_id, file_id) VALUES(?,?)`, c.ID, fi.ID)

	// Re-read the card: it may have changed during the upload.
	o, cal, t, err := s.loadCard(c, cardURI)
	if err != nil {
		s.deletePath(owner, rel)
		taskError(w, http.StatusNotFound, err.Error())
		return
	}
	href := s.baseURL(r) + s.prefix + "/remote.php/dav/files/" + url.PathEscape(owner.Username) + "/" + encodePath(rel)
	t.Props = append(t.Props, newVLine("ATTACH", href,
		vparam{"FILENAME", []string{baseName(rel)}}, vparam{"FMTTYPE", []string{fi.Mime}},
		vparam{"SIZE", []string{strconv.FormatInt(fi.Size, 10)}}, vparam{attachIDParam, []string{strconv.FormatInt(fi.ID, 10)}}))
	s.saveCard(w, c, o, cal, t, loc, http.StatusCreated)
}

func (s *Server) saveCard(w http.ResponseWriter, c *collection, o *pimObject, cal, t *vnode, loc *time.Location, status int) {
	now := time.Now().UTC().Format("20060102T150405Z")
	t.setProp("LAST-MODIFIED", newVLine("LAST-MODIFIED", now))
	t.setProp("DTSTAMP", newVLine("DTSTAMP", now))
	if err := s.storeObject(c, o.URI, cal.String(), false); err != nil {
		s.serverError(w, err)
		return
	}
	o, err := s.getObject(c, o.URI)
	if err != nil || o == nil {
		taskError(w, http.StatusInternalServerError, "the card could not be stored")
		return
	}
	writeJSON(w, status, map[string]any{"item": taskFromObject(o, loc)})
}

// boardFile returns an attachment file of the board.
func (s *Server) boardFile(c *collection, idStr string) (*User, *fileInfo) {
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		return nil, nil
	}
	var ok int
	if s.db.QueryRow(`SELECT 1 FROM task_attachments WHERE collection_id=? AND file_id=?`, c.ID, id).Scan(&ok) != nil {
		return nil, nil
	}
	owner, err := s.boardOwner(c)
	if err != nil {
		return nil, nil
	}
	fi, err := s.dbGetFileAnyOwner(id)
	if err != nil || fi == nil || fi.OwnerID != owner.ID || fi.IsDir {
		return nil, nil
	}
	return owner, fi
}

// taskAttachGet serves an attachment: ?preview=<px> for a thumbnail,
// ?download=1 as a download, else for viewing.
func (s *Server) taskAttachGet(w http.ResponseWriter, r *http.Request, c *collection, id string) {
	owner, fi := s.boardFile(c, id)
	if fi == nil {
		taskError(w, http.StatusNotFound, "attachment not found")
		return
	}
	q := r.URL.Query()
	if px, err := strconv.Atoi(q.Get("preview")); err == nil {
		s.servePreview(w, r, owner, fi, px, px, q.Get("crop") == "1")
		return
	}
	s.serveViewable(w, r, owner, fi, fi.Name, q.Get("download") == "1")
}

// taskAttachDelete removes the attachment from the card ?card= and deletes
// its file.
func (s *Server) taskAttachDelete(w http.ResponseWriter, r *http.Request, c *collection, id string, loc *time.Location) {
	if c.ReadOnly {
		taskError(w, http.StatusForbidden, "this board is shared with you read-only")
		return
	}
	o, cal, t, err := s.loadCard(c, r.URL.Query().Get("card"))
	if err != nil {
		taskError(w, http.StatusNotFound, err.Error())
		return
	}
	// Links added by other apps have no file id: they are given as ?url=.
	link := r.URL.Query().Get("url")
	found := false
	for _, l := range t.props("ATTACH") {
		if (id != "-" && l.param(attachIDParam) == id) || (id == "-" && link != "" && strings.TrimSpace(l.Value) == link) {
			t.removeProp(l)
			found = true
		}
	}
	if !found {
		taskError(w, http.StatusNotFound, "attachment not found")
		return
	}
	s.removeAttachmentFile(c, id)
	s.saveCard(w, c, o, cal, t, loc, http.StatusOK)
}

// removeAttachmentFile deletes the file of an attachment of the board.
func (s *Server) removeAttachmentFile(c *collection, id string) {
	owner, fi := s.boardFile(c, id)
	if fi == nil {
		return
	}
	if err := s.trashPath(owner, fi.Path, 0); err != nil {
		s.log.Printf("deleting task attachment %s: %v", fi.Path, err)
	}
	s.db.Exec(`DELETE FROM task_attachments WHERE collection_id=? AND file_id=?`, c.ID, fi.ID)
}
