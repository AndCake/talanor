package server

import (
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Chunked uploads (Nextcloud "chunking v2", also compatible with the older
// v1 naming used by some clients):
//
//	MKCOL  /remote.php/dav/uploads/<user>/<id>
//	PUT    /remote.php/dav/uploads/<user>/<id>/<chunk>
//	MOVE   /remote.php/dav/uploads/<user>/<id>/.file   (Destination: target file)
//	DELETE /remote.php/dav/uploads/<user>/<id>          (abort)

func (s *Server) uploadsRoot(u *User) string { return filepath.Join(s.userDir(u), "uploads") }

func (s *Server) handleUploads(w http.ResponseWriter, r *http.Request, u *User, rest string) {
	rel, ok := cleanRel(rest)
	if !ok {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	hrefBase := s.davRoot() + "/uploads/" + u.Username
	var parts []string
	if rel != "" {
		parts = strings.Split(rel, "/")
	}
	if len(parts) > 2 {
		davError(w, http.StatusNotFound, "Not found")
		return
	}
	if len(parts) == 0 {
		if r.Method != "PROPFIND" {
			davError(w, http.StatusMethodNotAllowed, "Not allowed")
			return
		}
		s.uploadsPropfind(w, r, s.uploadsRoot(u), hrefBase+"/", r.Header.Get("Depth") != "0")
		return
	}
	id := parts[0]
	if strings.HasPrefix(id, ".") {
		davError(w, http.StatusForbidden, "Invalid upload id")
		return
	}
	dir := filepath.Join(s.uploadsRoot(u), id)

	if len(parts) == 1 {
		switch r.Method {
		case "MKCOL":
			if err := os.MkdirAll(dir, 0o750); err != nil {
				s.serverError(w, err)
				return
			}
			w.WriteHeader(http.StatusCreated)
		case "PROPFIND":
			if _, err := os.Stat(dir); err != nil {
				davError(w, http.StatusNotFound, "Upload not found")
				return
			}
			s.uploadsPropfind(w, r, dir, hrefBase+"/"+encodePath(id)+"/", r.Header.Get("Depth") != "0")
		case http.MethodDelete:
			os.RemoveAll(dir)
			w.WriteHeader(http.StatusNoContent)
		default:
			davError(w, http.StatusMethodNotAllowed, "Not allowed")
		}
		return
	}

	chunk := parts[1]
	switch {
	case r.Method == http.MethodPut && !strings.HasPrefix(chunk, "."):
		if err := os.MkdirAll(dir, 0o750); err != nil {
			s.serverError(w, err)
			return
		}
		// Chunks count against the quota (together with the other pending
		// chunks) and the free disk space before they are assembled.
		limit := s.writeLimit(u, 0)
		if limit >= 0 {
			limit = max(limit-dirSize(s.uploadsRoot(u)), 0)
		}
		if err := writeChunk(dir, chunk, limitWrite(r.Body, limit), r.ContentLength); err != nil {
			if errors.Is(err, errQuota) {
				davError(w, http.StatusInsufficientStorage, "Insufficient storage")
				return
			}
			davError(w, http.StatusBadRequest, "Chunk upload failed: "+err.Error())
			return
		}
		w.WriteHeader(http.StatusCreated)
	case r.Method == "MOVE" && chunk == ".file":
		s.assembleUpload(w, r, u, dir)
	case r.Method == http.MethodDelete:
		os.Remove(filepath.Join(dir, chunk))
		w.WriteHeader(http.StatusNoContent)
	case r.Method == "PROPFIND":
		st, err := os.Stat(filepath.Join(dir, chunk))
		if err != nil {
			davError(w, http.StatusNotFound, "Chunk not found")
			return
		}
		pf, _ := parsePropfind(r)
		if pf == nil {
			pf = &propfindRequest{allProp: true}
		}
		ms := &multistatus{Responses: []davResponse{buildResponse(hrefBase+"/"+encodePath(id)+"/"+encodePath(chunk), pf, osFileProps(st), osAllProps)}}
		writeMultistatus(w, ms)
	default:
		davError(w, http.StatusMethodNotAllowed, "Not allowed")
	}
}

func writeChunk(dir, name string, body io.Reader, expected int64) error {
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	n, err := io.Copy(tmp, body)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil && expected >= 0 && n != expected {
		err = errors.New("size mismatch")
	}
	if err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}

var osAllProps = []xml.Name{dav("getlastmodified"), dav("getetag"), dav("resourcetype"), dav("getcontentlength")}

func osFileProps(st os.FileInfo) propGetter {
	return func(n xml.Name) (string, bool) {
		if n.Space != nsDAV {
			return "", false
		}
		switch n.Local {
		case "getlastmodified":
			return st.ModTime().UTC().Format(http.TimeFormat), true
		case "getetag":
			return `"` + strconv.FormatInt(st.ModTime().UnixNano(), 36) + strconv.FormatInt(st.Size(), 36) + `"`, true
		case "resourcetype":
			if st.IsDir() {
				return "<d:collection/>", true
			}
			return "", true
		case "getcontentlength":
			if st.IsDir() {
				return "", false
			}
			return strconv.FormatInt(st.Size(), 10), true
		}
		return "", false
	}
}

func (s *Server) uploadsPropfind(w http.ResponseWriter, r *http.Request, dir, href string, withChildren bool) {
	pf, err := parsePropfind(r)
	if err != nil {
		davError(w, http.StatusBadRequest, "Invalid PROPFIND body")
		return
	}
	st, err := os.Stat(dir)
	if err != nil {
		davError(w, http.StatusNotFound, "Not found")
		return
	}
	ms := &multistatus{Responses: []davResponse{buildResponse(href, pf, osFileProps(st), osAllProps)}}
	if withChildren {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			h := href + encodePath(e.Name())
			if info.IsDir() {
				h += "/"
			}
			ms.Responses = append(ms.Responses, buildResponse(h, pf, osFileProps(info), osAllProps))
		}
	}
	writeMultistatus(w, ms)
}

// chunkKey sorts chunk names numerically by their leading number, which
// covers "1".."10000" (v2) as well as "<start>-<end>" names (v1).
func chunkKey(name string) int64 {
	end := 0
	for end < len(name) && name[end] >= '0' && name[end] <= '9' {
		end++
	}
	n, err := strconv.ParseInt(name[:end], 10, 64)
	if err != nil {
		return -1
	}
	return n
}

func (s *Server) assembleUpload(w http.ResponseWriter, r *http.Request, u *User, dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		davError(w, http.StatusNotFound, "Upload not found")
		return
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool {
		ki, kj := chunkKey(names[i]), chunkKey(names[j])
		if ki != kj {
			return ki < kj
		}
		return names[i] < names[j]
	})
	v := s.userView(u)
	dst, err := v.parseDestination(r.Header.Get("Destination"))
	if err != nil || dst == "" {
		davError(w, http.StatusBadRequest, "Invalid destination")
		return
	}
	t, existing, code, msg := s.prepareWrite(v, dst, r.Header.Get("X-NC-WebDAV-Auto-Mkcol") == "1")
	if code != 0 {
		davError(w, code, msg)
		return
	}
	if h := r.Header.Get("If-Match"); h != "" && (existing == nil || !etagMatches(h, existing.Etag)) {
		davError(w, http.StatusPreconditionFailed, "Etag does not match")
		return
	}

	var files []*os.File
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	readers := make([]io.Reader, 0, len(names))
	for _, n := range names {
		f, err := os.Open(filepath.Join(dir, n))
		if err != nil {
			s.serverError(w, err)
			return
		}
		files = append(files, f)
		readers = append(readers, f)
	}
	opts, err := uploadOptions(r, -1)
	if err != nil {
		davError(w, http.StatusBadRequest, err.Error())
		return
	}
	fi, created, err := s.storeFile(t.owner, t.rel, io.MultiReader(readers...), opts)
	if !s.writeStoreError(w, err, dst) {
		return
	}
	for _, f := range files {
		f.Close()
	}
	files = nil
	os.RemoveAll(dir)
	if opts.mtime > 0 {
		w.Header().Set("X-OC-MTime", "accepted")
	}
	s.setFileHeaders(w, fi)
	if created {
		w.WriteHeader(http.StatusCreated)
	} else {
		w.WriteHeader(http.StatusNoContent)
	}
}

// cleanupUploads removes abandoned chunked uploads.
func (s *Server) cleanupUploads(u *User) {
	entries, err := os.ReadDir(s.uploadsRoot(u))
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > 48*time.Hour {
			os.RemoveAll(filepath.Join(s.uploadsRoot(u), e.Name()))
		}
	}
}

// dirSize returns the total size of the files below dir.
func dirSize(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}
