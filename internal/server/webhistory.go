package server

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

// Trash and versions in the web file browser:
//   /index.php/apps/files/trash              deleted items of the user
//   /index.php/apps/files/versions?path=/x   earlier versions of a file

var historyTmpl = template.Must(template.Must(webTmpl.Clone()).Funcs(template.FuncMap{"kicon": kindIcon}).Parse(`
{{define "head"}}<style>
.hx td{padding:7px 6px;vertical-align:middle}
.hx td.ic{width:40px}.hx .icon svg{width:26px;height:26px;stroke-width:1.5;color:var(--muted)}
.hx .icon svg .fill{fill:currentColor;fill-opacity:.85;stroke:none}
.hx .icon.k-folder svg{color:var(--link)}
.hx td.r{text-align:right;white-space:nowrap}
.hx .acts{display:flex;gap:6px;justify-content:flex-end;align-items:center;flex-wrap:wrap}
.hx .acts form{margin:0}
.hx .sub{font-size:12px;color:var(--muted);margin-top:1px}
.hx tr.cur td{background:color-mix(in srgb,var(--c) 8%,transparent)}
details.sure{display:inline-block;position:relative}
details.sure>summary{list-style:none;cursor:pointer}details.sure>summary::-webkit-details-marker{display:none}
details.sure .pop{position:absolute;right:0;top:calc(100% + 4px);z-index:30;background:var(--card);border:1px solid var(--line);border-radius:10px;box-shadow:0 8px 28px rgba(0,0,0,.18);padding:10px;min-width:220px;text-align:left;font-size:14px}
details.sure .pop p{margin:0 0 8px}
.hx-head{display:flex;gap:10px;align-items:flex-start;flex-wrap:wrap}.hx-head>div{flex:1;min-width:200px}
</style>{{end}}

{{define "trash"}}{{template "top" .}}
<div class="card">
<div class="crumbs"><a href="{{.Back}}">← Files</a></div>
<div class="hx-head"><div><h1>Trash</h1>
<p class="muted">{{if .Days}}Deleted files and folders are kept for {{.Days}} days{{if .Quota}}, or until their space is needed{{end}}. Restoring puts an item back where it was.{{else}}The trash is turned off: deleted files are removed right away.{{end}}</p></div>
{{if .Items}}<details class="sure"><summary class="btn small danger">Empty trash</summary><div class="pop">
<p>Delete {{len .Items}} item{{if ne (len .Items) 1}}s{{end}} ({{size .Total}}) for good?</p>
<form method="post" action="{{.Action}}"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="empty">
<button class="btn small danger">Delete for good</button></form></div></details>{{end}}
</div>
<table class="hx">
{{range .Items}}<tr>
<td class="ic"><div class="icon k-{{.Icon}}">{{kicon .Icon}}</div></td>
<td class="n"><b>{{.Name}}</b><div class="sub">from <a href="{{.FromHref}}">/{{.From}}</a> · deleted <time data-t="{{.Deleted}}">{{date .Deleted}}</time>{{if .By}} by {{.By}}{{end}}</div></td>
<td class="r muted">{{size .Size}}</td>
<td class="r"><div class="acts">
{{if .Download}}<a class="btn small light" href="{{.Download}}">Download</a>{{end}}
<form method="post" action="{{$.Action}}"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="restore"><input type="hidden" name="id" value="{{.ID}}"><button class="btn small">Restore</button></form>
<details class="sure"><summary class="btn small light" title="Delete for good">Delete…</summary><div class="pop">
<p>Delete “{{.Name}}” for good?</p>
<form method="post" action="{{$.Action}}"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="delete"><input type="hidden" name="id" value="{{.ID}}"><button class="btn small danger">Delete for good</button></form></div></details>
</div></td></tr>
{{else}}<tr><td class="muted" style="padding:30px;text-align:center">The trash is empty.</td></tr>{{end}}
</table>
</div>
{{template "bottom" .}}{{end}}

{{define "versions"}}{{template "top" .}}
<div class="card">
<div class="crumbs"><a href="{{.Back}}">← Back to the folder</a></div>
<h1>Versions of “{{.Name}}”</h1>
<p class="muted">/{{.Path}}{{if .Days}} · Earlier versions are kept for {{.Days}} days: many from the last hours, one per day for a month, then one per week{{if .Quota}}, as long as there is space{{end}}.{{else}} · Versions are turned off.{{end}}</p>
<table class="hx">
<tr class="cur"><td class="n"><b>Current version</b><div class="sub"><time data-t="{{.Mtime}}">{{date .Mtime}}</time></div></td>
<td class="r muted">{{size .Size}}</td>
<td class="r"><div class="acts"><a class="btn small light" href="{{.Download}}">Download</a></div></td></tr>
{{range .Versions}}<tr>
<td class="n">{{date .Mtime}}<div class="sub">{{.Ago}}</div></td>
<td class="r muted">{{size .Size}}</td>
<td class="r"><div class="acts">
<a class="btn small light" href="{{.Download}}">Download</a>
{{if $.CanUpdate}}<form method="post" action="{{$.Action}}"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="restore"><input type="hidden" name="id" value="{{.ID}}"><button class="btn small">Restore</button></form>
<details class="sure"><summary class="btn small light">Delete…</summary><div class="pop">
<p>Delete this version for good?</p>
<form method="post" action="{{$.Action}}"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="delete"><input type="hidden" name="id" value="{{.ID}}"><button class="btn small danger">Delete version</button></form></div></details>{{end}}
</div></td></tr>
{{else}}<tr><td colspan="3" class="muted" style="padding:24px;text-align:center">No earlier versions yet. When the file is changed, the previous content shows up here.</td></tr>{{end}}
</table>
</div>
{{template "bottom" .}}{{end}}
`))

type trashPage struct {
	webPage
	Back, Action string
	Days         int
	Quota        bool
	Total        int64
	Items        []trashRow
}

type trashRow struct {
	ID                             int64
	Name, Icon, From, FromHref, By string
	Download                       string
	Deleted, Size                  int64
}

type versionsPage struct {
	webPage
	Back, Action, Name, Path, Download string
	Days                               int
	Quota, CanUpdate                   bool
	Mtime, Size                        int64
	Versions                           []versionRow
}

type versionRow struct {
	ID, Mtime, Size int64
	Ago, Download   string
}

func (s *Server) writeHistoryPage(w http.ResponseWriter, name string, page any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "same-origin")
	if err := historyTmpl.ExecuteTemplate(w, name, page); err != nil {
		s.log.Printf("template %s: %v", name, err)
	}
}

func (s *Server) handleWebTrash(w http.ResponseWriter, r *http.Request) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	u := ws.user
	self := s.prefix + "/index.php/apps/files/trash"
	if dl := r.URL.Query().Get("download"); dl != "" && r.Method == http.MethodGet {
		id, _ := strconv.ParseInt(dl, 10, 64)
		item, err := s.trashGet(u, id)
		if err != nil || item.IsDir {
			http.NotFound(w, r)
			return
		}
		p, st, err := s.trashChild(u, item, "")
		if err != nil || st.IsDir() {
			http.NotFound(w, r)
			return
		}
		s.serveHistoryFile(w, r, p, st, item.Name, item.Mime)
		return
	}
	if r.Method == http.MethodPost {
		if !ws.csrfOK(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
		var msg string
		var err error
		switch r.FormValue("action") {
		case "restore":
			var dest string
			if dest, err = s.restoreTrash(u, id); err == nil {
				msg = "Restored to /" + dest + "."
			}
		case "delete":
			if err = s.purgeTrash(u, id); err == nil {
				msg = "Deleted for good."
			}
		case "empty":
			if err = s.emptyTrash(u); err == nil {
				msg = "The trash is empty."
			}
		default:
			err = errors.New("unknown action")
		}
		if errors.Is(err, errTrashNotFound) {
			err = errors.New("this is no longer in the trash")
		} else if err != nil && err.Error() != "unknown action" {
			s.log.Printf("trash of %s: %v", u.Username, err)
			err = errors.New("that did not work: " + err.Error())
		}
		s.redirectFiles(w, r, self+"?", msg, err)
		return
	}
	items, err := s.trashList(u)
	if err != nil {
		s.serverError(w, err)
		return
	}
	page := trashPage{webPage: s.newWebPage(ws, "Trash", "files"), Back: s.filesURL("", "", ""), Action: self,
		Days: s.trashDays(), Quota: u.Quota >= 0}
	page.Server, page.Prefix = s.name(), s.prefix
	page.Msg, page.Err = r.URL.Query().Get("msg"), r.URL.Query().Get("err")
	names := map[int64]string{}
	for _, t := range items {
		row := trashRow{ID: t.ID, Name: t.Name, From: t.Location, FromHref: s.filesURL(t.Location, "", ""),
			Deleted: t.Deleted, Size: t.Size}
		row.Icon = fileKind(&fileInfo{Name: t.Name, IsDir: t.IsDir, Mime: t.Mime})
		if !t.IsDir {
			row.Download = self + "?download=" + strconv.FormatInt(t.ID, 10)
		}
		if t.DeletedBy > 0 && t.DeletedBy != u.ID {
			if _, ok := names[t.DeletedBy]; !ok {
				if du, err := s.userByID(t.DeletedBy); err == nil && du != nil {
					names[t.DeletedBy] = du.DisplayName
				}
			}
			row.By = names[t.DeletedBy]
		}
		page.Total += t.Size
		page.Items = append(page.Items, row)
	}
	s.writeHistoryPage(w, "trash", page)
}

func (s *Server) handleWebVersions(w http.ResponseWriter, r *http.Request) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	v := s.userView(ws.user)
	vpath, _ := cleanRel(r.FormValue("path"))
	n, err := v.stat(vpath)
	if err != nil || n == nil || n.fi.IsDir || n.perms&permRead == 0 {
		s.redirectFiles(w, r, s.filesURL(parentDir(vpath), "", ""), "", errors.New("file not found"))
		return
	}
	self := s.prefix + "/index.php/apps/files/versions?path=" + url.QueryEscape("/"+vpath)
	canUpdate := n.perms&permUpdate != 0
	if dl := r.URL.Query().Get("download"); dl != "" && r.Method == http.MethodGet {
		id, _ := strconv.ParseInt(dl, 10, 64)
		ver, err := s.versionByID(n.fi.ID, id)
		if err != nil || ver == nil {
			http.NotFound(w, r)
			return
		}
		p := s.versionPath(n.owner, n.fi.ID, ver.ID)
		st, err := os.Stat(p)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		ext := path.Ext(n.name())
		if ext == n.name() {
			ext = "" // ".bashrc"
		}
		name := strings.TrimSuffix(n.name(), ext) + " (" + time.Unix(ver.Mtime, 0).Format("2006-01-02 15.04") + ")" + ext
		s.serveHistoryFile(w, r, p, st, name, n.fi.Mime)
		return
	}
	if r.Method == http.MethodPost {
		if !ws.csrfOK(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
		ver, _ := s.versionByID(n.fi.ID, id)
		var msg string
		switch {
		case !canUpdate:
			err = errors.New("not allowed to change this file")
		case ver == nil:
			err = errors.New("this version no longer exists")
		case r.FormValue("action") == "restore":
			if _, err = s.restoreVersion(n.owner, n.fi, ver); err == nil {
				msg = fmt.Sprintf("Restored the version of %s.", time.Unix(ver.Mtime, 0).Format("2006-01-02 15:04"))
			} else if errors.Is(err, errQuota) {
				err = errors.New("not enough space to restore this version")
			}
		case r.FormValue("action") == "delete":
			s.dropVersion(n.owner, n.fi.ID, ver.ID)
			msg = "Version deleted."
		default:
			err = errors.New("unknown action")
		}
		s.redirectFiles(w, r, self, msg, err)
		return
	}
	vs, err := s.listVersions(n.fi.ID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	dav := s.prefix + "/remote.php/webdav/" + encodePath(vpath)
	page := versionsPage{webPage: s.newWebPage(ws, "Versions", "files"), Back: s.filesURL(parentDir(vpath), "", ""),
		Action: self, Name: n.name(), Path: vpath, Download: dav, Days: s.versionDays(), Quota: n.owner.Quota >= 0,
		CanUpdate: canUpdate, Mtime: n.fi.Mtime, Size: n.fi.Size}
	page.Server, page.Prefix = s.name(), s.prefix
	page.Msg, page.Err = r.URL.Query().Get("msg"), r.URL.Query().Get("err")
	for _, ver := range vs {
		page.Versions = append(page.Versions, versionRow{ID: ver.ID, Mtime: ver.Mtime, Size: ver.Size,
			Ago: ago(time.Since(time.Unix(ver.Mtime, 0))), Download: self + "&download=" + strconv.FormatInt(ver.ID, 10)})
	}
	s.writeHistoryPage(w, "versions", page)
}

// serveHistoryFile downloads a deleted file or a version.
func (s *Server) serveHistoryFile(w http.ResponseWriter, r *http.Request, p string, st os.FileInfo, name, mime string) {
	f, err := os.Open(p)
	if err != nil {
		s.serverError(w, err)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
	http.ServeContent(w, r, "", st.ModTime(), f)
}

// ago describes a duration in words ("5 minutes ago").
func ago(d time.Duration) string {
	unit := func(n int, word string) string { return plural(n, word) + " ago" }
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return unit(int(d/time.Minute), "minute")
	case d < 24*time.Hour:
		return unit(int(d/time.Hour), "hour")
	case d < 60*24*time.Hour:
		return unit(int(d/(24*time.Hour)), "day")
	case d < 730*24*time.Hour:
		return unit(int(d/(30*24*time.Hour)), "month")
	}
	return unit(int(d/(365*24*time.Hour)), "year")
}
