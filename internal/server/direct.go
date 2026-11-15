package server

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Direct links: POST /ocs/v2.php/apps/dav/api/v1/direct (fileId) returns a
// URL that can be fetched without authentication for a few hours. The
// Android app uses this to stream audio and video.

const directLinkTTL = 8 * time.Hour

func (s *Server) ocsDirectLink(w http.ResponseWriter, r *http.Request, ver int, u *User) {
	if r.Method != http.MethodPost {
		s.ocsError(w, r, ver, http.StatusMethodNotAllowed, 405, "Method not allowed")
		return
	}
	id, err := strconv.ParseInt(shareParams(r)["fileId"], 10, 64)
	if err != nil {
		s.ocsError(w, r, ver, http.StatusBadRequest, 400, "Invalid file id")
		return
	}
	n, err := s.userView(u).nodeByID(id)
	if err != nil || n == nil || n.fi.IsDir || n.perms&permRead == 0 {
		s.ocsError(w, r, ver, http.StatusNotFound, 404, "File not found")
		return
	}
	token := randString(60, alnum)
	if _, err := s.db.Exec(`INSERT INTO direct_links(token, user_id, file_id, expires) VALUES(?,?,?,?)`,
		token, u.ID, n.fi.ID, time.Now().Add(directLinkTTL).Unix()); err != nil {
		s.ocsError(w, r, ver, http.StatusInternalServerError, 996, "Could not create link")
		return
	}
	s.ocsOK(w, r, ver, map[string]any{"url": s.baseURL(r) + "/remote.php/direct/" + token})
}

// handleDirect serves /remote.php/direct/<token>.
func (s *Server) handleDirect(w http.ResponseWriter, r *http.Request, token string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var uid, fid int64
	err := s.db.QueryRow(`SELECT user_id, file_id FROM direct_links WHERE token=? AND expires>?`,
		strings.Trim(token, "/"), time.Now().Unix()).Scan(&uid, &fid)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	u, err := s.userByID(uid)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	n, err := s.userView(u).nodeByID(fid)
	if err != nil || n == nil || n.fi.IsDir || n.perms&permRead == 0 {
		http.NotFound(w, r)
		return
	}
	// Direct links work without login, on the server's own origin: only
	// media is shown inline, everything else (HTML, SVG, ...) is downloaded
	// so it cannot run scripts here.
	s.serveFile(w, r, n.owner, n.fi, n.name(), !inlineSafeMime(n.fi.Mime))
}

// inlineSafeMime reports whether a file type can be shown in the browser
// without running scripts.
func inlineSafeMime(m string) bool {
	if m == "image/svg+xml" {
		return false
	}
	return strings.HasPrefix(m, "image/") || strings.HasPrefix(m, "video/") || strings.HasPrefix(m, "audio/")
}
