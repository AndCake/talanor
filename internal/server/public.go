package server

import (
	"archive/zip"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Public link shares: web page (/index.php/s/<token>), downloads, uploads
// (file drop), previews and public WebDAV (/public.php/...).

func (s *Server) linkShare(token string) *share {
	if token == "" {
		return nil
	}
	shares, err := s.loadShares(`share_type=3 AND token=?`, token)
	if err != nil || len(shares) == 0 || shares[0].expired() {
		return nil
	}
	return shares[0]
}

func (s *Server) shareCookieName(sh *share) string { return "talanor_share_" + sh.Token }

func (s *Server) shareCookieValue(sh *share) string {
	m := hmac.New(sha256.New, []byte(s.secret))
	fmt.Fprintf(m, "%d|%s", sh.ID, sh.PasswordHash)
	return hex.EncodeToString(m.Sum(nil))
}

// checkSharePassword checks the password of a protected link, rate
// limited per client and per share.
func (s *Server) checkSharePassword(r *http.Request, sh *share, pw string) (bool, error) {
	if pw == "" {
		return false, nil
	}
	att, err := s.beginAttempt(r, acctKey("share", sh.Token))
	if err != nil {
		return false, err
	}
	ok := bcryptMatch(sh.PasswordHash, pw)
	att.done(ok)
	return ok, nil
}

// publicAuthorized checks the password of a protected link (cookie from the
// web page, or HTTP basic auth for WebDAV clients).
func (s *Server) publicAuthorized(r *http.Request, sh *share) bool {
	if sh.PasswordHash == "" {
		return true
	}
	if c, err := r.Cookie(s.shareCookieName(sh)); err == nil && hmac.Equal([]byte(c.Value), []byte(s.shareCookieValue(sh))) {
		return true
	}
	if _, pw, ok := r.BasicAuth(); ok {
		if ok, _ := s.checkSharePassword(r, sh, pw); ok {
			return true
		}
	}
	return false
}

func publicUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="Nextcloud", charset="UTF-8"`)
	http.Error(w, "Unauthorized", http.StatusUnauthorized)
}

// --- public WebDAV ---

// handlePublicDAV serves /public.php/webdav (token as user name) and
// /public.php/dav/files/<token>.
func (s *Server) handlePublicDAV(w http.ResponseWriter, r *http.Request, p string) {
	if r.Method == http.MethodOptions {
		davOptions(w)
		return
	}
	var (
		token, rest, base string
	)
	if strings.HasPrefix(p, "/public.php/webdav") {
		user, _, ok := r.BasicAuth()
		if !ok {
			publicUnauthorized(w)
			return
		}
		token, rest, base = user, strings.TrimPrefix(p, "/public.php/webdav"), s.prefix+"/public.php/webdav"
	} else {
		parts := strings.SplitN(strings.TrimPrefix(p, "/public.php/dav/files/"), "/", 2)
		token = parts[0]
		if len(parts) == 2 {
			rest = parts[1]
		}
		base = s.prefix + "/public.php/dav/files/" + token
	}
	sh := s.linkShare(token)
	if sh == nil {
		davError(w, http.StatusNotFound, "Share not found")
		return
	}
	if !s.publicAuthorized(r, sh) {
		publicUnauthorized(w)
		return
	}
	v, err := s.publicView(sh, base, base)
	if err != nil || v == nil {
		davError(w, http.StatusNotFound, "Share not found")
		return
	}
	if r.Method == http.MethodGet && sh.HideDownload {
		davError(w, http.StatusForbidden, "Downloads are disabled for this share")
		return
	}
	s.handleFiles(w, r, v, rest)
}

func (s *Server) handlePublicPreview(w http.ResponseWriter, r *http.Request, token string) {
	sh := s.linkShare(strings.Trim(token, "/"))
	if sh == nil || !s.publicAuthorized(r, sh) {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	v, err := s.publicView(sh, "", "")
	if err != nil || v == nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	s.previewFromQuery(w, r, v)
}

// --- web page ---

var publicTmpl = template.Must(template.New("public").Funcs(template.FuncMap{
	"size": humanSize,
	"date": func(t int64) string { return time.Unix(t, 0).Format("2006-01-02 15:04") },
}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow">
<title>{{.Title}} – {{.Server}}</title>
<meta name="theme-color" content="#131D31">
<link rel="icon" type="image/svg+xml" href="{{.Prefix}}/index.php/favicon.ico">
<link rel="stylesheet" href="{{.Prefix}}/index.php/core/theme.css">
<script src="{{.Prefix}}/index.php/core/theme.js"></script>
<style>
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--fg)}
main{max-width:960px;margin:24px auto;padding:0 16px}
.card{padding:20px}
h1{font-size:22px;margin:0 0 4px;word-break:break-word}
.muted{color:var(--muted);font-size:14px}
.note{border-left:3px solid var(--c);padding:6px 12px;margin:14px 0;white-space:pre-wrap}
.crumbs{margin:12px 0;font-size:14px}.crumbs a{color:var(--link);text-decoration:none}
table{width:100%;border-collapse:collapse;margin-top:8px}
td{padding:8px 6px;border-top:1px solid var(--line);vertical-align:middle;font-size:15px}
td.n{width:100%;word-break:break-all}td.n a{color:inherit;text-decoration:none}
td.r{text-align:right;white-space:nowrap;color:var(--muted);font-size:13px}
.thumb{width:36px;height:36px;border-radius:7px;object-fit:cover;display:block;background:var(--t-surface-2)}
.icon{width:36px;height:36px;border-radius:7px;display:flex;align-items:center;justify-content:center;background:var(--t-surface-2);border:1px solid var(--t-line-soft);font-size:18px}
td{transition:background .15s}tr:hover td{background:var(--hover)}
.btn{padding:10px 16px;font-size:15px;text-decoration:none;cursor:pointer;font-family:inherit}
.btn.small{padding:6px 10px;font-size:13px}
.row{display:flex;gap:10px;flex-wrap:wrap;align-items:center;margin-top:16px}
.preview{max-width:100%;max-height:70vh;border-radius:8px;margin-top:14px;display:block}
input[type=password]{width:100%;padding:11px 12px;border-radius:8px;font-size:16px;margin:10px 0;font-family:inherit}
.err{padding:10px 12px;border-radius:8px;margin:10px 0;font-size:14px}
.drop{border:2px dashed var(--line);border-radius:10px;padding:16px;margin-top:18px}
@media (max-width:600px){td.hide{display:none}}
</style></head><body class="t-page">
<header class="appnav"><span class="t-brand">` + markSVG + `<span>{{.Server}}</span></span><span class="sp"></span><button type="button" class="t-theme" data-theme-toggle aria-label="Theme"></button></header>
<main><div class="card">
{{if .NeedPassword}}
  <h1>This share is password protected</h1>
  {{if .Error}}<div class="err">{{.Error}}</div>{{end}}
  <form method="post" action="{{.Base}}">
    <input type="password" name="password" placeholder="Password" autofocus required>
    <button class="btn" type="submit">Continue</button>
  </form>
{{else if .Missing}}
  <h1>Share not found</h1>
  <p class="muted">This link does not exist, has been removed or has expired.</p>
{{else}}
  <h1>{{.Title}}</h1>
  <div class="muted">Shared by {{.Owner}}</div>
  {{if .Note}}<div class="note">{{.Note}}</div>{{end}}
  {{if .IsFile}}
    <div class="muted" style="margin-top:8px">{{size .Size}} · {{date .Mtime}}</div>
    {{if .HasPreview}}<img class="preview" src="{{.PreviewBase}}?file=/&amp;x=1600&amp;y=1600&amp;a=1" alt="">{{end}}
    {{if .CanDownload}}<div class="row"><a class="btn" href="{{.Base}}/download">Download</a></div>{{end}}
  {{else}}
    {{if .CanList}}
    <div class="crumbs">{{range $i, $c := .Crumbs}}{{if $i}} / {{end}}<a href="{{$c.Href}}">{{$c.Name}}</a>{{end}}</div>
    {{if .CanDownload}}<div class="row"><a class="btn" href="{{.Base}}/download?path={{.Path}}">Download all</a></div>{{end}}
    <table>
    {{range .Entries}}
      <tr>
        <td>{{if .Thumb}}<img class="thumb" loading="lazy" src="{{.Thumb}}" alt="">{{else}}<div class="icon">{{if .IsDir}}📁{{else}}📄{{end}}</div>{{end}}</td>
        <td class="n"><a href="{{.Href}}">{{.Name}}</a></td>
        <td class="r hide">{{date .Mtime}}</td>
        <td class="r">{{size .Size}}</td>
        <td class="r">{{if $.CanDownload}}<a class="btn small" href="{{.Download}}">↓</a>{{end}}</td>
      </tr>
    {{else}}
      <tr><td colspan="5" class="muted">This folder is empty.</td></tr>
    {{end}}
    </table>
    {{end}}
    {{if .CanUpload}}
    <form class="drop" method="post" enctype="multipart/form-data" action="{{.Base}}/upload?path={{.Path}}">
      <div style="margin-bottom:10px"><b>Upload files</b></div>
      <input type="file" name="files" multiple required>
      <div class="row"><button class="btn" type="submit">Upload</button></div>
    </form>
    {{if .Uploaded}}<p class="muted">{{.Uploaded}} file(s) uploaded.</p>{{end}}
    {{end}}
  {{end}}
{{end}}
</div></main></body></html>`))

type publicEntry struct {
	Name, Href, Download, Thumb string
	IsDir                       bool
	Size, Mtime                 int64
}

type crumb struct{ Name, Href string }

type publicPage struct {
	Server, Prefix, Title, Owner, Note, Error, Base, PreviewBase, Path string
	NeedPassword, Missing, IsFile, HasPreview                          bool
	CanDownload, CanList, CanUpload                                    bool
	Size, Mtime                                                        int64
	Uploaded                                                           int
	Crumbs                                                             []crumb
	Entries                                                            []publicEntry
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

func (s *Server) renderPublic(w http.ResponseWriter, status int, p publicPage) {
	p.Server, p.Prefix = s.name(), s.prefix
	if p.Title == "" {
		p.Title = s.name()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	publicTmpl.Execute(w, p)
}

// handlePublicShare serves /index.php/s/<token>[/download|/upload].
func (s *Server) handlePublicShare(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.SplitN(strings.Trim(rest, "/"), "/", 2)
	token, sub := parts[0], ""
	if len(parts) == 2 {
		sub = parts[1]
	}
	base := s.prefix + "/index.php/s/" + url.PathEscape(token)
	sh := s.linkShare(token)
	if sh == nil {
		s.renderPublic(w, http.StatusNotFound, publicPage{Missing: true})
		return
	}
	if !s.publicAuthorized(r, sh) {
		page := publicPage{NeedPassword: true, Base: base}
		if r.Method == http.MethodPost && (sub == "" || strings.HasPrefix(sub, "authenticate")) {
			ok, err := s.checkSharePassword(r, sh, r.FormValue("password"))
			if ok {
				http.SetCookie(w, &http.Cookie{
					Name: s.shareCookieName(sh), Value: s.shareCookieValue(sh), Path: "/",
					HttpOnly: true, SameSite: http.SameSiteLaxMode,
					Secure: s.isHTTPS(r),
				})
				http.Redirect(w, r, base, http.StatusSeeOther)
				return
			}
			page.Error = "The password is wrong. Try again."
			if err == errThrottled {
				page.Error = "Too many wrong passwords. Please wait a while and try again."
			}
		}
		s.renderPublic(w, http.StatusUnauthorized, page)
		return
	}
	v, err := s.publicView(sh, "", "")
	if err != nil || v == nil {
		s.renderPublic(w, http.StatusNotFound, publicPage{Missing: true})
		return
	}
	vpath, _ := cleanRel(r.URL.Query().Get("path"))
	switch {
	case sub == "download" || strings.HasPrefix(sub, "download/"):
		s.publicDownload(w, r, v, vpath)
	case sub == "upload" && r.Method == http.MethodPost:
		s.publicUpload(w, r, v, vpath, base)
	case sub == "" || strings.HasPrefix(sub, "authenticate"):
		s.publicPageView(w, r, v, vpath, base)
	default:
		s.renderPublic(w, http.StatusNotFound, publicPage{Missing: true})
	}
}

func (s *Server) publicPageView(w http.ResponseWriter, r *http.Request, v *view, vpath, base string) {
	sh := v.pub
	n, err := v.stat(vpath)
	if err != nil || n == nil {
		s.renderPublic(w, http.StatusNotFound, publicPage{Missing: true})
		return
	}
	previewBase := s.prefix + "/index.php/apps/files_sharing/publicpreview/" + url.PathEscape(sh.Token)
	page := publicPage{
		Title: n.name(), Owner: v.pubOwner.DisplayName, Note: sh.Note, Base: base,
		PreviewBase: previewBase, Path: "/" + vpath,
		IsFile: !n.fi.IsDir, Size: n.fi.Size, Mtime: n.fi.Mtime,
		HasPreview:  s.canPreview(n.fi),
		CanDownload: sh.Perms&permRead != 0 && !sh.HideDownload,
		CanList:     sh.Perms&permRead != 0,
		CanUpload:   n.fi.IsDir && sh.Perms&permCreate != 0,
	}
	page.Uploaded, _ = strconv.Atoi(r.URL.Query().Get("uploaded"))
	if root, _ := v.stat(""); root != nil {
		page.Title = root.name()
	}
	if n.fi.IsDir && page.CanList {
		page.Crumbs = []crumb{{Name: page.Title, Href: base}}
		acc := ""
		for _, seg := range strings.Split(vpath, "/") {
			if seg == "" {
				continue
			}
			acc = joinRel(acc, seg)
			page.Crumbs = append(page.Crumbs, crumb{Name: seg, Href: base + "?path=" + url.QueryEscape("/"+acc)})
		}
		children, err := v.list(n)
		if err != nil {
			s.serverError(w, err)
			return
		}
		sort.SliceStable(children, func(i, j int) bool {
			if children[i].fi.IsDir != children[j].fi.IsDir {
				return children[i].fi.IsDir
			}
			return strings.ToLower(children[i].name()) < strings.ToLower(children[j].name())
		})
		for _, c := range children {
			e := publicEntry{Name: c.name(), IsDir: c.fi.IsDir, Size: c.fi.Size, Mtime: c.fi.Mtime}
			q := url.QueryEscape("/" + c.vpath)
			if c.fi.IsDir {
				e.Size = s.dirSize(c.owner.ID, c.fi.Path)
				e.Href = base + "?path=" + q
				e.Download = base + "/download?path=" + q
			} else {
				e.Download = base + "/download?path=" + url.QueryEscape("/"+vpath) + "&files=" + url.QueryEscape(c.name())
				e.Href = e.Download
				if s.canPreview(c.fi) {
					e.Thumb = previewBase + "?file=" + q + "&x=96&y=96&a=0"
					if !page.CanDownload {
						e.Href = previewBase + "?file=" + q + "&x=1600&y=1600&a=1"
					}
				}
			}
			page.Entries = append(page.Entries, e)
		}
	}
	s.renderPublic(w, http.StatusOK, page)
}

func (s *Server) publicDownload(w http.ResponseWriter, r *http.Request, v *view, vpath string) {
	sh := v.pub
	if sh.Perms&permRead == 0 || sh.HideDownload {
		http.Error(w, "Downloads are disabled for this share", http.StatusForbidden)
		return
	}
	var names []string
	if f := r.URL.Query().Get("files"); f != "" {
		if strings.HasPrefix(f, "[") {
			json.Unmarshal([]byte(f), &names)
		} else {
			names = []string{f}
		}
	}
	var nodes []*node
	if len(names) == 0 {
		n, err := v.stat(vpath)
		if err != nil || n == nil {
			http.NotFound(w, r)
			return
		}
		nodes = append(nodes, n)
	}
	for _, name := range names {
		if !validName(name) || strings.Contains(name, "/") {
			continue
		}
		if n, err := v.stat(joinRel(vpath, name)); err == nil && n != nil {
			nodes = append(nodes, n)
		}
	}
	if len(nodes) == 0 {
		http.NotFound(w, r)
		return
	}
	if len(nodes) == 1 && !nodes[0].fi.IsDir {
		s.serveFile(w, r, nodes[0].owner, nodes[0].fi, nodes[0].name(), true)
		return
	}
	zipName := nodes[0].name()
	if len(nodes) > 1 {
		if root, _ := v.stat(vpath); root != nil {
			zipName = root.name()
		}
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(zipName+".zip"))
	zw := zip.NewWriter(w)
	for _, n := range nodes {
		if err := s.zipNode(zw, n); err != nil {
			s.log.Printf("zip download: %v", err)
			break
		}
	}
	zw.Close()
}

func (s *Server) zipNode(zw *zip.Writer, n *node) error {
	root := s.absPath(n.owner, n.fi.Path)
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if strings.HasPrefix(d.Name(), tmpPrefix) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		name := path.Join(n.name(), filepath.ToSlash(rel))
		info, err := d.Info()
		if err != nil {
			return nil
		}
		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hdr.Name = name
		if d.IsDir() {
			hdr.Name += "/"
			_, err = zw.CreateHeader(hdr)
			return err
		}
		hdr.Method = zip.Deflate
		out, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		_, err = io.Copy(out, f)
		return err
	})
}

// publicUpload stores files sent from the web page (multipart form).
func (s *Server) publicUpload(w http.ResponseWriter, r *http.Request, v *view, vpath, base string) {
	dir, err := v.stat(vpath)
	if err != nil || dir == nil || !dir.fi.IsDir || dir.perms&permCreate == 0 {
		http.Error(w, "Uploading is not allowed here", http.StatusForbidden)
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "Invalid upload", http.StatusBadRequest)
		return
	}
	count := 0
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			http.Error(w, "Invalid upload", http.StatusBadRequest)
			return
		}
		name := path.Base(strings.ReplaceAll(part.FileName(), "\\", "/"))
		if part.FileName() == "" || !validName(name) {
			part.Close()
			continue
		}
		t := v.resolve(joinRel(vpath, freeName(s, v, vpath, name)))
		if _, _, err := s.storeFile(t.owner, t.rel, part, uploadOpts{expected: -1}); err != nil {
			if errors.Is(err, errQuota) {
				http.Error(w, "Insufficient storage", http.StatusInsufficientStorage)
				return
			}
			s.log.Printf("public upload: %v", err)
			http.Error(w, "Upload failed", http.StatusInternalServerError)
			return
		}
		part.Close()
		count++
	}
	http.Redirect(w, r, base+"?path="+url.QueryEscape("/"+vpath)+"&uploaded="+strconv.Itoa(count), http.StatusSeeOther)
}

// freeName returns name, or "name (2).ext" etc. if it already exists in dir.
func freeName(s *Server, v *view, dir, name string) string {
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		cand := name
		if i > 1 {
			cand = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		if n, _ := v.stat(joinRel(dir, cand)); n == nil {
			return cand
		}
	}
}
