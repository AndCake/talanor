package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// OCS Share API (apps/files_sharing/api/v1) for user shares and public links.
// Response fields follow Nextcloud's ShareAPIController; the Android app
// parses them from OCS XML, the iOS app from JSON.

const tokenAlphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func parseFlag(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// shareParams collects parameters from a form, JSON body or query string.
func shareParams(r *http.Request) map[string]string {
	out := map[string]string{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var m map[string]any
		dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
		dec.UseNumber()
		if dec.Decode(&m) == nil {
			for k, v := range m {
				switch t := v.(type) {
				case string:
					out[k] = t
				case bool:
					out[k] = strconv.FormatBool(t)
				case json.Number:
					out[k] = t.String()
				case nil:
					out[k] = ""
				default:
					b, _ := json.Marshal(t)
					out[k] = string(b)
				}
			}
		}
	} else {
		r.ParseForm()
		for k := range r.Form {
			out[k] = r.Form.Get(k)
		}
	}
	for k, vals := range r.URL.Query() {
		if _, ok := out[k]; !ok && len(vals) > 0 {
			out[k] = vals[0]
		}
	}
	return out
}

// parseExpireDate accepts "YYYY-MM-DD" (optionally followed by a time).
func parseExpireDate(v string) (int64, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, nil
	}
	if len(v) >= 10 {
		if t, err := time.Parse("2006-01-02", v[:10]); err == nil {
			if t.Unix()+86400 <= time.Now().Unix() {
				return 0, errors.New("Expiration date is in the past")
			}
			return t.Unix(), nil
		}
	}
	return 0, errors.New("Invalid date, date format must be YYYY-MM-DD")
}

func normalizePerms(p int, isDir bool, shareType int) int {
	p &= permAll &^ permShare // resharing is not supported
	if !isDir {
		p &= permRead | permUpdate
	}
	if p&permRead == 0 && !(shareType == shareTypeLink && isDir && p == permCreate) {
		p |= permRead // only a file drop link may lack read access
	}
	return p
}

func (s *Server) handleSharingOCS(w http.ResponseWriter, r *http.Request, ver int, u *User, rest string) {
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	switch {
	case parts[0] == "shares" && len(parts) == 1:
		switch r.Method {
		case http.MethodGet:
			s.ocsListShares(w, r, ver, u)
		case http.MethodPost:
			s.ocsCreateShare(w, r, ver, u)
		default:
			s.ocsError(w, r, ver, http.StatusMethodNotAllowed, 405, "Method not allowed")
		}
	case parts[0] == "shares" && len(parts) >= 2 && parts[1] == "pending":
		s.ocsOK(w, r, ver, []any{}) // shares are accepted automatically
	case parts[0] == "shares" && len(parts) == 2:
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			s.ocsError(w, r, ver, http.StatusNotFound, 404, "Wrong share ID, share does not exist")
			return
		}
		s.ocsShareByID(w, r, ver, u, id)
	case parts[0] == "sharees":
		s.ocsSharees(w, r, ver, u, false)
	case parts[0] == "sharees_recommended":
		s.ocsSharees(w, r, ver, u, true)
	case parts[0] == "deletedshares" || parts[0] == "remote_shares":
		s.ocsOK(w, r, ver, []any{})
	default:
		s.ocsError(w, r, ver, http.StatusNotFound, 998, "Invalid query")
	}
}

func (s *Server) ocsListShares(w http.ResponseWriter, r *http.Request, ver int, u *User) {
	q := r.URL.Query()
	v := s.userView(u)
	base := s.baseURL(r)
	var shares []*share
	var err error
	path := q.Get("path")
	switch {
	case parseFlag(q.Get("shared_with_me")):
		shares, err = s.loadShares(`share_type=0 AND share_with=?`, u.ID)
		if err == nil && path != "" {
			vp, _ := cleanRel(path)
			filtered := shares[:0]
			for _, sh := range shares {
				if sh.Target == vp {
					filtered = append(filtered, sh)
				}
			}
			shares = filtered
		}
	case path != "":
		vp, ok := cleanRel(path)
		if !ok {
			s.ocsError(w, r, ver, http.StatusBadRequest, 400, "Invalid path")
			return
		}
		n, serr := v.stat(vp)
		if serr != nil || n == nil {
			s.ocsError(w, r, ver, http.StatusNotFound, 404, "Wrong path, file/folder does not exist")
			return
		}
		if n.mount != nil {
			break // a received share: the viewer did not create any shares on it
		}
		if parseFlag(q.Get("subfiles")) && n.fi.IsDir {
			shares, err = s.loadShares(`owner_id=? AND file_id IN (SELECT id FROM files WHERE user_id=? AND parent=?)`,
				u.ID, u.ID, n.fi.Path)
		} else {
			shares, err = s.loadShares(`owner_id=? AND file_id=?`, u.ID, n.fi.ID)
		}
	default:
		shares, err = s.loadShares(`owner_id=?`, u.ID)
	}
	if err != nil {
		s.ocsError(w, r, ver, http.StatusInternalServerError, 996, "Could not load shares")
		return
	}
	out := []any{}
	for _, sh := range shares {
		if sh.expired() {
			continue
		}
		if m, err := s.formatShare(u, sh, base); err == nil {
			out = append(out, m)
		}
	}
	s.ocsOK(w, r, ver, out)
}

// createShare creates a share from API-style parameters (path, shareType,
// shareWith, permissions, password, expireDate, publicUpload, note, label, ...).
func (s *Server) createShare(u *User, p map[string]string) (*share, error) {
	vp, ok := cleanRel(p["path"])
	if !ok || p["path"] == "" {
		return nil, newShareError(http.StatusNotFound, 404, "Please specify a file or folder path")
	}
	v := s.userView(u)
	n, err := v.stat(vp)
	if err != nil || n == nil {
		return nil, newShareError(http.StatusNotFound, 404, "Wrong path, file/folder does not exist")
	}
	if vp == "" {
		return nil, newShareError(http.StatusForbidden, 403, "You cannot share your root folder")
	}
	if n.mount != nil {
		return nil, newShareError(http.StatusForbidden, 403, "Resharing is not allowed on this server")
	}
	shareType, err := strconv.Atoi(p["shareType"])
	if err != nil {
		return nil, newShareError(http.StatusBadRequest, 400, "Unknown share type")
	}
	sh := &share{Type: shareType, OwnerID: u.ID, FileID: n.fi.ID, Note: p["note"], Label: p["label"],
		Attributes: p["attributes"], HideDownload: parseFlag(p["hideDownload"]), STime: time.Now().Unix()}
	if sh.Expiration, err = parseExpireDate(p["expireDate"]); err != nil {
		return nil, newShareError(http.StatusBadRequest, 400, err.Error())
	}
	perms := -1
	if v := p["permissions"]; v != "" {
		if perms, err = strconv.Atoi(v); err != nil || perms < 0 {
			return nil, newShareError(http.StatusBadRequest, 400, "Invalid permissions")
		}
	}

	switch shareType {
	case shareTypeUser:
		recipient, err := s.UserByName(p["shareWith"])
		if err != nil {
			return nil, newShareError(http.StatusNotFound, 404, "Please specify a valid user")
		}
		if recipient.ID == u.ID {
			return nil, newShareError(http.StatusForbidden, 403, "You cannot share with yourself")
		}
		var dup int
		s.db.QueryRow(`SELECT COUNT(*) FROM shares WHERE share_type=0 AND file_id=? AND share_with=?`, n.fi.ID, recipient.ID).Scan(&dup)
		if dup > 0 {
			return nil, newShareError(http.StatusForbidden, 403,
				fmt.Sprintf("Sharing %s failed, because this item is already shared with user %s", n.name(), recipient.Username))
		}
		if perms < 0 {
			perms = permAll
		}
		sh.ShareWith = recipient.ID
		sh.Target = s.userView(recipient).uniqueTarget(n.name(), 0)
	case shareTypeLink:
		if perms < 0 {
			perms = permRead
			if parseFlag(p["publicUpload"]) && n.fi.IsDir {
				perms = permRead | permUpdate | permCreate | permDelete
			}
		}
		sh.Token = randString(15, tokenAlphabet)
		if pw := p["password"]; pw != "" {
			hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
			if err != nil {
				return nil, newShareError(http.StatusInternalServerError, 996, "Could not set password")
			}
			sh.PasswordHash = string(hash)
		}
	default:
		return nil, newShareError(http.StatusBadRequest, 400, "Unknown share type")
	}
	sh.Perms = normalizePerms(perms, n.fi.IsDir, shareType)

	var token any
	if sh.Token != "" {
		token = sh.Token
	}
	var shareWith any
	if sh.ShareWith != 0 {
		shareWith = sh.ShareWith
	}
	res, err := s.db.Exec(`INSERT INTO shares(share_type, owner_id, file_id, share_with, file_target, permissions, token,
		password_hash, expiration, note, label, hide_download, attributes, stime) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		sh.Type, sh.OwnerID, sh.FileID, shareWith, sh.Target, sh.Perms, token, sh.PasswordHash, sh.Expiration,
		sh.Note, sh.Label, sh.HideDownload, sh.Attributes, sh.STime)
	if err != nil {
		s.log.Printf("create share: %v", err)
		return nil, newShareError(http.StatusInternalServerError, 996, "Could not create share")
	}
	sh.ID, _ = res.LastInsertId()
	if sh.Type == shareTypeUser {
		s.bumpEtags(sh.ShareWith, parentOf(sh.Target))
		if to, err := s.userByID(sh.ShareWith); err == nil {
			what, link := "the file", s.filesLink(parentOf(sh.Target))
			if n.fi.IsDir {
				what, link = "the folder", s.filesLink(sh.Target)
			}
			s.notifyShared(u, to, "files", what, n.name(), link, "share", strconv.FormatInt(sh.ID, 10))
		}
	}
	return sh, nil
}

func (s *Server) ocsCreateShare(w http.ResponseWriter, r *http.Request, ver int, u *User) {
	sh, err := s.createShare(u, shareParams(r))
	if err != nil {
		e := err.(*shareError)
		s.ocsError(w, r, ver, e.status, e.code, e.msg)
		return
	}
	m, err := s.formatShare(u, sh, s.baseURL(r))
	if err != nil {
		s.ocsError(w, r, ver, http.StatusInternalServerError, 996, "Could not load share")
		return
	}
	s.ocsOK(w, r, ver, m)
}

func (s *Server) ocsShareByID(w http.ResponseWriter, r *http.Request, ver int, u *User, id int64) {
	sh, err := s.shareByID(id)
	if err != nil || sh == nil || (sh.OwnerID != u.ID && sh.ShareWith != u.ID) {
		s.ocsError(w, r, ver, http.StatusNotFound, 404, "Wrong share ID, share does not exist")
		return
	}
	switch r.Method {
	case http.MethodGet:
		m, err := s.formatShare(u, sh, s.baseURL(r))
		if err != nil {
			s.ocsError(w, r, ver, http.StatusNotFound, 404, "Wrong share ID, share does not exist")
			return
		}
		s.ocsOK(w, r, ver, []any{m})
	case http.MethodDelete:
		if err := s.deleteShare(sh); err != nil {
			s.ocsError(w, r, ver, http.StatusInternalServerError, 996, "Could not delete share")
			return
		}
		s.ocsOK(w, r, ver, []any{})
	case http.MethodPut:
		if sh.OwnerID != u.ID {
			s.ocsError(w, r, ver, http.StatusForbidden, 403, "You are not allowed to edit incoming shares")
			return
		}
		s.ocsUpdateShare(w, r, ver, u, sh)
	default:
		s.ocsError(w, r, ver, http.StatusMethodNotAllowed, 405, "Method not allowed")
	}
}

// updateShare changes a share the user owns (permissions, password, expireDate,
// note, label, hideDownload, publicUpload, attributes).
func (s *Server) updateShare(u *User, sh *share, p map[string]string) error {
	fi, err := s.dbGetFileByID(u.ID, sh.FileID)
	if err != nil || fi == nil {
		return newShareError(http.StatusNotFound, 404, "Wrong share ID, share does not exist")
	}
	if v, ok := p["permissions"]; ok && v != "" {
		perms, err := strconv.Atoi(v)
		if err != nil || perms < 0 {
			return newShareError(http.StatusBadRequest, 400, "Invalid permissions")
		}
		sh.Perms = perms
	} else if v, ok := p["publicUpload"]; ok && sh.Type == shareTypeLink && fi.IsDir {
		if parseFlag(v) {
			sh.Perms = permRead | permUpdate | permCreate | permDelete
		} else {
			sh.Perms = permRead
		}
	}
	sh.Perms = normalizePerms(sh.Perms, fi.IsDir, sh.Type)
	if v, ok := p["password"]; ok && sh.Type == shareTypeLink {
		switch {
		case v == "":
			sh.PasswordHash = ""
		case v != sh.PasswordHash: // clients may send back the hash they got
			hash, err := bcrypt.GenerateFromPassword([]byte(v), bcrypt.DefaultCost)
			if err != nil {
				return newShareError(http.StatusInternalServerError, 996, "Could not set password")
			}
			sh.PasswordHash = string(hash)
		}
	}
	if v, ok := p["expireDate"]; ok {
		exp, err := parseExpireDate(v)
		if err != nil {
			return newShareError(http.StatusBadRequest, 400, err.Error())
		}
		sh.Expiration = exp
	}
	if v, ok := p["note"]; ok {
		sh.Note = v
	}
	if v, ok := p["label"]; ok {
		sh.Label = v
	}
	if v, ok := p["hideDownload"]; ok {
		sh.HideDownload = parseFlag(v)
	}
	if v, ok := p["attributes"]; ok {
		sh.Attributes = v
	}
	if _, err := s.db.Exec(`UPDATE shares SET permissions=?, password_hash=?, expiration=?, note=?, label=?,
		hide_download=?, attributes=? WHERE id=?`,
		sh.Perms, sh.PasswordHash, sh.Expiration, sh.Note, sh.Label, sh.HideDownload, sh.Attributes, sh.ID); err != nil {
		return newShareError(http.StatusInternalServerError, 996, "Could not update share")
	}
	if sh.Type == shareTypeUser {
		s.bumpEtags(sh.ShareWith, parentOf(sh.Target))
	}
	return nil
}

func (s *Server) ocsUpdateShare(w http.ResponseWriter, r *http.Request, ver int, u *User, sh *share) {
	if err := s.updateShare(u, sh, shareParams(r)); err != nil {
		e := err.(*shareError)
		s.ocsError(w, r, ver, e.status, e.code, e.msg)
		return
	}
	m, err := s.formatShare(u, sh, s.baseURL(r))
	if err != nil {
		s.ocsError(w, r, ver, http.StatusInternalServerError, 996, "Could not load share")
		return
	}
	s.ocsOK(w, r, ver, m)
}

// shareError carries the HTTP status and OCS code of a failed share operation.
type shareError struct {
	status, code int
	msg          string
}

func (e *shareError) Error() string { return e.msg }

func newShareError(status, code int, msg string) *shareError {
	return &shareError{status: status, code: code, msg: msg}
}

func (s *Server) deleteShare(sh *share) error {
	if _, err := s.db.Exec(`DELETE FROM shares WHERE id=?`, sh.ID); err != nil {
		return err
	}
	if sh.Type == shareTypeUser {
		s.bumpEtags(sh.ShareWith, parentOf(sh.Target))
	}
	return nil
}

// formatShare renders a share like Nextcloud's ShareAPIController does,
// from the point of view of viewer (owner or recipient).
func (s *Server) formatShare(viewer *User, sh *share, base string) (map[string]any, error) {
	owner, err := s.userByID(sh.OwnerID)
	if err != nil {
		return nil, err
	}
	fi, err := s.dbGetFileByID(owner.ID, sh.FileID)
	if err != nil || fi == nil {
		return nil, errors.New("shared file not found")
	}
	var parentID int64
	if p, _ := s.dbGetFile(owner.ID, parentOf(fi.Path)); p != nil {
		parentID = p.ID
	}
	itemType := "file"
	size := fi.Size
	itemPerms := permRead | permUpdate | permShare
	if fi.IsDir {
		itemType = "folder"
		size = s.dirSize(owner.ID, fi.Path)
		itemPerms = permAll
	}
	path := "/" + fi.Path
	fileTarget := "/" + fi.Name
	if sh.Type == shareTypeUser {
		fileTarget = "/" + sh.Target
	}
	if viewer.ID != owner.ID {
		path = "/" + sh.Target
		itemPerms = sh.Perms
	}
	var expiration, token, attributes any
	if sh.Expiration > 0 {
		expiration = time.Unix(sh.Expiration, 0).UTC().Format("2006-01-02 15:04:05")
	}
	if sh.Token != "" {
		token = sh.Token
	}
	if sh.Attributes != "" {
		attributes = sh.Attributes
	}
	hide := 0
	if sh.HideDownload {
		hide = 1
	}
	m := map[string]any{
		"id":                     sh.ID,
		"share_type":             sh.Type,
		"uid_owner":              owner.Username,
		"displayname_owner":      owner.DisplayName,
		"permissions":            sh.Perms,
		"can_edit":               viewer.ID == owner.ID,
		"can_delete":             true,
		"stime":                  sh.STime,
		"parent":                 nil,
		"expiration":             expiration,
		"token":                  token,
		"uid_file_owner":         owner.Username,
		"note":                   sh.Note,
		"label":                  sh.Label,
		"displayname_file_owner": owner.DisplayName,
		"path":                   path,
		"item_type":              itemType,
		"item_permissions":       itemPerms,
		"mimetype":               fi.Mime,
		"has_preview":            s.canPreview(fi),
		"storage_id":             "home::" + owner.Username,
		"storage":                1,
		"item_source":            fi.ID,
		"file_source":            fi.ID,
		"file_parent":            parentID,
		"file_target":            fileTarget,
		"item_size":              size,
		"item_mtime":             fi.Mtime,
		"mail_send":              0,
		"hide_download":          hide,
		"attributes":             attributes,
		"send_password_by_talk":  false,
		"status":                 []any{},
		"is-mount-root":          false,
		"mount-type":             "",
	}
	switch sh.Type {
	case shareTypeUser:
		if rcpt, err := s.userByID(sh.ShareWith); err == nil {
			m["share_with"] = rcpt.Username
			m["share_with_displayname"] = rcpt.DisplayName
			unique := rcpt.Email
			if unique == "" {
				unique = rcpt.Username
			}
			m["share_with_displayname_unique"] = unique
		}
	case shareTypeLink:
		var with any
		if sh.PasswordHash != "" {
			with = sh.PasswordHash
			m["password"] = sh.PasswordHash
		}
		m["share_with"] = with
		label := sh.Label
		if label == "" {
			label = "(Shared link)"
		}
		m["share_with_displayname"] = label
		m["url"] = base + "/index.php/s/" + sh.Token
	}
	return m, nil
}

func (s *Server) ocsSharees(w http.ResponseWriter, r *http.Request, ver int, u *User, recommended bool) {
	q := r.URL.Query()
	search := strings.TrimSpace(q.Get("search"))
	perPage, err := strconv.Atoi(q.Get("perPage"))
	if err != nil || perPage <= 0 || perPage > 200 {
		perPage = 200
	}
	page, err := strconv.Atoi(q.Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	exact, partial := []any{}, []any{}
	if !recommended || search != "" {
		esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(search)
		like := "%" + esc + "%"
		rows, err := s.db.Query(`SELECT `+userCols+` FROM users WHERE id != ? AND
			(username LIKE ? ESCAPE '\' OR display_name LIKE ? ESCAPE '\' OR email LIKE ? ESCAPE '\')
			ORDER BY username LIMIT ? OFFSET ?`, u.ID, like, like, like, perPage, (page-1)*perPage)
		if err == nil {
			var users []*User
			for rows.Next() {
				if su, err := scanUser(rows); err == nil {
					users = append(users, su)
				}
			}
			rows.Close()
			for _, su := range users {
				unique := su.Email
				if unique == "" {
					unique = su.Username
				}
				entry := map[string]any{
					"label":                      su.DisplayName,
					"name":                       su.DisplayName,
					"icon":                       "icon-user",
					"subline":                    "",
					"shareWithDisplayNameUnique": unique,
					"status":                     []any{},
					"value":                      map[string]any{"shareType": shareTypeUser, "shareWith": su.Username},
				}
				if strings.EqualFold(search, su.Username) || strings.EqualFold(search, su.Email) || strings.EqualFold(search, su.DisplayName) {
					exact = append(exact, entry)
				} else {
					partial = append(partial, entry)
				}
			}
		}
	}
	empty := func() []any { return []any{} }
	s.ocsOK(w, r, ver, map[string]any{
		"exact": map[string]any{
			"users": exact, "groups": empty(), "remotes": empty(), "remote_groups": empty(),
			"emails": empty(), "circles": empty(), "rooms": empty(), "lookup": empty(),
		},
		"users": partial, "groups": empty(), "remotes": empty(), "remote_groups": empty(),
		"emails": empty(), "circles": empty(), "rooms": empty(), "lookup": empty(),
		"lookupEnabled": false,
	})
}
