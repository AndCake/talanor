package server

import (
	"archive/zip"
	"crypto/subtle"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The file browser of the web interface. It works without JavaScript;
// files.mjs adds drag and drop uploads, the context menu, selection and the
// live filter on top.

type filesPage struct {
	webPage
	Dir, Q, Type, Self, ClearHref, UploadURL, Summary string
	VaultHref                                         string
	Crumbs                                            []crumb
	Entries                                           []webEntry
	Cols                                              []filesCol
	Types                                             []filesChip
	TrashHref                                         string
	CanCreate, Searching, Truncated                   bool
	NewTypes                                          []newTypeLink
}

type newTypeLink struct {
	Label, Name string
	Index       int
}

type filesCol struct {
	Label, Href, Class, Arrow string
}

type filesChip struct {
	Label, Href string
	On          bool
}

type webEntry struct {
	Name, Path, Dir, Href, Download, Thumb, Owner, ShareHref, Kind, Where, WhereHref string
	Mime, View, Big, Edit, EditLabel, Icon, VersionsHref                             string
	IsDir, Shared, SharedOut, CanRename, CanDelete, Vault                            bool
	Size, Mtime                                                                      int64
}

const (
	filesSortCookie = "talanor_files_sort"
	maxSearchHits   = 500
)

// fileKind groups files for icons and the type filter.
func fileKind(fi *fileInfo) string {
	m := fi.Mime
	switch {
	case fi.IsDir:
		return "folder"
	case strings.HasPrefix(m, "image/"):
		return "image"
	case strings.HasPrefix(m, "video/"):
		return "video"
	case strings.HasPrefix(m, "audio/"):
		return "audio"
	case m == "application/pdf":
		return "pdf"
	case strings.Contains(m, "zip") || strings.Contains(m, "tar") || strings.Contains(m, "compress") ||
		strings.Contains(m, "rar") || strings.Contains(m, "7z") || m == "application/gzip":
		return "archive"
	case strings.Contains(m, "opendocument") || strings.Contains(m, "officedocument") || strings.Contains(m, "msword") ||
		strings.Contains(m, "ms-excel") || strings.Contains(m, "ms-powerpoint") || m == "application/rtf":
		return "document"
	case strings.HasPrefix(m, "text/") || strings.HasSuffix(m, "json") || strings.HasSuffix(m, "xml") || strings.Contains(m, "javascript"):
		return "text"
	}
	return "file"
}

var fileTypeFilters = []struct{ key, label string }{
	{"", "All"}, {"folder", "Folders"}, {"image", "Images"}, {"video", "Videos"}, {"audio", "Audio"}, {"document", "Documents"},
}

func kindMatches(filter, kind string) bool {
	switch filter {
	case "":
		return true
	case "document":
		return kind == "document" || kind == "pdf" || kind == "text"
	}
	return filter == kind
}

var kindIcons = map[string]string{
	"folder": `<path class="fill" d="M3 6.5A1.5 1.5 0 0 1 4.5 5h4.6l2 2h8.4A1.5 1.5 0 0 1 21 8.5v9a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 17.5z"/>`,
	// Shared with others or by others: the folder with two people on it.
	"folder-shared": `<path class="fill" d="M3 6.5A1.5 1.5 0 0 1 4.5 5h4.6l2 2h8.4A1.5 1.5 0 0 1 21 8.5v9a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 17.5z"/>` + sharedGlyph,
	// The vault: the folder with a padlock.
	"folder-vault": `<path class="fill" d="M3 6.5A1.5 1.5 0 0 1 4.5 5h4.6l2 2h8.4A1.5 1.5 0 0 1 21 8.5v9a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 17.5z"/>` +
		`<rect x="9.5" y="12" width="5" height="4" rx=".8" fill="#fff" stroke="none"/><path d="M10.6 12v-1.2a1.4 1.4 0 0 1 2.8 0V12" stroke="#fff" stroke-width="1.2" fill="none"/>`,
	"image":    `<rect x="4" y="4" width="16" height="16" rx="2"/><circle cx="9" cy="9.5" r="1.5"/><path d="M20 15l-4.5-4.5L6 20"/>`,
	"video":    `<rect x="3" y="6" width="13" height="12" rx="2"/><path d="M16 10.5l5-3v9l-5-3"/>`,
	"audio":    `<path d="M9 18V6l11-2v12"/><circle cx="6.5" cy="18" r="2.5"/><circle cx="17.5" cy="16" r="2.5"/>`,
	"pdf":      `<path d="M6 3h8l5 5v12a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1z"/><path d="M14 3v5h5M8.5 13h7M8.5 16.5h5"/>`,
	"archive":  `<rect x="4" y="4" width="16" height="16" rx="2"/><path d="M11 4v2h2v2h-2v2h2v2h-2M11 15h2v2h-2z"/>`,
	"document": `<path d="M6 3h8l5 5v12a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1z"/><path d="M14 3v5h5M8.5 12.5h7M8.5 15.5h7M8.5 18.5h4"/>`,
	"text":     `<path d="M6 3h8l5 5v12a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1z"/><path d="M14 3v5h5M10 12l-2 2.5 2 2.5M14 12l2 2.5-2 2.5"/>`,
	"file":     `<path d="M6 3h8l5 5v12a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1z"/><path d="M14 3v5h5"/>`,
}

// sharedGlyph is drawn on a filled folder (class "glyph": the card colour).
const sharedGlyph = `<g class="glyph"><circle cx="10" cy="11.4" r="1.9"/><path d="M6.6 17a3.4 3.4 0 0 1 6.8 0"/><circle cx="15.3" cy="11.9" r="1.6"/><path d="M14.9 14.5a2.9 2.9 0 0 1 3.3 2.5"/></g>`

func kindIcon(kind string) template.HTML {
	d, ok := kindIcons[kind]
	if !ok {
		d = kindIcons["file"]
	}
	return template.HTML(`<svg viewBox="0 0 24 24" aria-hidden="true">` + d + `</svg>`)
}

var filesTmpl = template.Must(template.Must(webTmpl.Clone()).Funcs(template.FuncMap{"kicon": kindIcon}).Parse(`
{{define "head"}}<style>
[hidden]{display:none!important}
.fx-top{display:flex;flex-wrap:wrap;gap:10px;align-items:center;margin-bottom:10px}
.fx-top .crumbs{flex:1 1 100%;margin:0;font-size:17px;font-weight:600;display:flex;flex-wrap:wrap;align-items:center;gap:2px}
.crumbs a{padding:2px 6px;border-radius:6px}.crumbs a:hover{background:var(--hover)}.crumbs .sep{color:var(--muted);font-weight:400}
.crumbs a:last-child{color:var(--fg)}
.fx-row.fx-hl td{background:color-mix(in srgb,var(--c) 14%,transparent)}
.fx-search{flex:1;min-width:180px;display:flex;position:relative;margin:0}
.fx-search input{width:100%;padding-left:34px}
.fx-search svg{position:absolute;left:10px;top:50%;transform:translateY(-50%);width:17px;height:17px;color:var(--muted)}
.fx-top form{margin:0}
.fx-tools{display:flex;gap:8px;align-items:center;flex-wrap:wrap}
.fx-tools .btn{display:inline-flex;align-items:center;gap:6px;padding:9px 14px}
svg{width:18px;height:18px;fill:none;stroke:currentColor;stroke-width:1.8;stroke-linecap:round;stroke-linejoin:round;flex:none}
.vh{position:absolute;width:1px;height:1px;opacity:0;overflow:hidden;pointer-events:none}
.chips{margin-bottom:6px}.chip:hover{filter:brightness(.95)}
.hint{font-size:13px;color:var(--muted);margin:2px 0 8px}
.hint a{color:var(--link)}
/* dropdowns: <details> so they also work without JavaScript */
.dd{position:relative;display:inline-block}
.dd>summary{list-style:none;cursor:pointer}.dd>summary::-webkit-details-marker{display:none}
.pop{position:absolute;right:0;top:calc(100% + 4px);z-index:30;background:var(--card);border:1px solid var(--line);border-radius:10px;box-shadow:0 8px 28px rgba(0,0,0,.18);padding:5px;min-width:190px;text-align:left}
.pop.at{position:fixed;right:auto;top:auto}
.pop form{margin:0}
.mi{display:flex;align-items:center;gap:10px;width:100%;padding:8px 10px;border:0;border-radius:7px;background:none;color:var(--fg);font:inherit;font-size:14px;text-decoration:none;cursor:pointer;text-align:left;white-space:nowrap}
.mi:hover,.mi:focus-visible{background:var(--hover);outline:0}.mi.danger{color:var(--danger)}
.mi svg{color:var(--muted)}.mi.danger svg{color:var(--danger)}
.pop hr{border:0;border-top:1px solid var(--line);margin:4px 2px}
.pop.newdir{padding:12px;min-width:260px}.pop.newdir form{display:flex;gap:8px}.pop.newdir input{flex:1}
/* table */
.fx-table th{font-size:12px;font-weight:600;color:var(--muted);text-align:left;padding:6px;white-space:nowrap;text-transform:uppercase;letter-spacing:.03em}
.fx-table th a{color:inherit;text-decoration:none}.fx-table th a:hover{color:var(--fg)}.fx-table th.on a{color:var(--link)}
.fx-table th.r{text-align:right}
.fx-table td{padding:6px}
.fx-table tr.sel td{background:color-mix(in srgb,var(--c) 12%,transparent)}
.fx-table td.ck,.fx-table th.ck{width:30px;padding-right:0}
.ck input{width:17px;height:17px;margin:0;vertical-align:middle;accent-color:var(--c);cursor:pointer}
.fx-table td.ic{width:46px}
.fx-row{cursor:default}
.fx-name{font-weight:500}.fx-name:hover{text-decoration:underline!important}
.where{font-size:12px;color:var(--muted);margin-top:1px}.where a{color:inherit!important}.where a:hover{text-decoration:underline!important}
.icon{background:transparent;color:var(--muted)}
.icon svg{width:30px;height:30px;stroke-width:1.5}
.icon.k-folder,.icon.k-folder-shared,.icon.k-folder-vault{color:var(--link)}.icon svg .fill{fill:currentColor;fill-opacity:.85;stroke:none}
.icon svg .glyph,.fx-folders svg .glyph{stroke:var(--card);stroke-width:1.4}
.icon.k-image{color:#2e9d6a}.icon.k-video{color:#b03ab8}.icon.k-audio{color:#e07a00}.icon.k-pdf{color:#d93a2b}
.icon.k-archive{color:#8a6d3b}.icon.k-document{color:#2f6fd6}.icon.k-text{color:#5c6b7a}
td.m{width:40px;text-align:right}
.kebab{display:inline-flex;align-items:center;justify-content:center;width:32px;height:32px;border-radius:8px;color:var(--muted)}
.kebab:hover,.dd[open]>.kebab{background:var(--line);color:var(--fg)}
.fx-foot{display:flex;justify-content:space-between;gap:10px;flex-wrap:wrap;margin-top:10px}
.fx-trash{display:inline-flex;align-items:center;gap:6px;color:inherit;text-decoration:none;padding:4px 8px;border-radius:8px}.fx-trash:hover{background:var(--hover);color:var(--fg)}
.fx-empty{text-align:center;padding:38px 10px!important;color:var(--muted)}
.fx-empty svg{width:44px;height:44px;display:block;margin:0 auto 10px;stroke-width:1.4}
/* selection bar */
.fx-bulk{position:sticky;top:8px;z-index:20;display:flex;align-items:center;gap:8px;flex-wrap:wrap;background:var(--c);color:var(--on-c);border-radius:10px;padding:8px 10px 8px 14px;margin-bottom:10px;box-shadow:0 4px 14px rgba(0,0,0,.15)}
.fx-bulk span{flex:1;font-weight:600;font-size:14px}
.fx-bulk .btn{background:rgba(27,42,74,.12);color:var(--on-c);box-shadow:none;display:inline-flex;align-items:center;gap:6px;font:inherit;font-size:13px;padding:5px 10px}
.fx-bulk .btn:hover{background:rgba(255,255,255,.3)}
.fx-bulk form{margin:0}
/* drag and drop, uploads */
.fx-drop{position:fixed;inset:0;z-index:80;background:color-mix(in srgb,var(--c) 18%,transparent);backdrop-filter:blur(2px);display:flex;align-items:center;justify-content:center;pointer-events:none}
.fx-drop div{background:var(--card);border:2px dashed var(--c);border-radius:16px;padding:30px 40px;text-align:center;font-size:17px;font-weight:600;box-shadow:0 10px 40px rgba(0,0,0,.2)}
.fx-drop svg{width:42px;height:42px;color:var(--link);display:block;margin:0 auto 10px}
.fx-drop small{display:block;font-weight:400;color:var(--muted);margin-top:4px;font-size:13px}
.fx-up{position:fixed;right:16px;bottom:16px;z-index:70;width:min(360px,calc(100vw - 32px));background:var(--card);border:1px solid var(--line);border-radius:12px;box-shadow:0 10px 36px rgba(0,0,0,.22);overflow:hidden}
.fx-up-head{display:flex;align-items:center;gap:8px;padding:10px 12px;font-weight:600;font-size:14px;border-bottom:1px solid var(--line)}
.fx-up-head span{flex:1}
.fx-up-bar{height:3px;background:var(--line)}.fx-up-bar i{display:block;height:100%;width:0;background:var(--c);transition:width .2s}
.fx-up ul{list-style:none;margin:0;padding:4px 0;max-height:240px;overflow-y:auto}
.fx-up li{padding:6px 12px;font-size:13px;display:grid;grid-template-columns:minmax(0,1fr) auto;gap:2px 10px}
.fx-up li .nm{overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.fx-up li .st{color:var(--muted);font-size:12px}
.fx-up li .pb{grid-column:1/-1;height:3px;border-radius:2px;background:var(--line);overflow:hidden}.fx-up li .pb i{display:block;height:100%;width:0;background:var(--c)}
.fx-up li.ok .pb i{background:var(--ok)}.fx-up li.bad .st{color:var(--danger)}.fx-up li.bad .pb i{background:var(--danger)}
.fx-up li.ok .pb,.fx-up li.bad .pb{display:none}
dialog.fx-dlg{border:0;border-radius:14px;padding:20px;background:var(--card);color:var(--fg);box-shadow:0 14px 44px rgba(0,0,0,.3);width:min(420px,calc(100vw - 32px))}
dialog.fx-dlg::backdrop{background:rgba(0,0,0,.35)}
dialog.fx-dlg h2{margin:0 0 12px}dialog.fx-dlg input[type=text]{width:100%}
dialog.fx-dlg .row{justify-content:flex-end;margin-top:14px}
.js-only{display:none!important}
html.js .js-only{display:revert!important}
html.js .mi.js-only{display:flex!important}
html.js .no-js{display:none!important}
dialog.fx-move{width:min(520px,calc(100vw - 32px))}
.fx-move .crumbs{font-size:15px;font-weight:600;margin:0 0 6px;display:flex;flex-wrap:wrap;gap:2px;align-items:center}
.fx-move .crumbs button{border:0;background:none;color:var(--link);font:inherit;padding:2px 6px;border-radius:6px;cursor:pointer}
.fx-move .crumbs button:hover{background:var(--hover)}.fx-move .crumbs button:last-child{color:var(--fg)}
.fx-folders{list-style:none;margin:0;padding:4px;border:1px solid var(--line);border-radius:10px;height:min(320px,45vh);overflow-y:auto}
.fx-folders button{display:flex;align-items:center;gap:10px;width:100%;padding:8px 10px;border:0;border-radius:7px;background:none;color:var(--fg);font:inherit;font-size:15px;text-align:left;cursor:pointer}
.fx-folders button:hover:not(:disabled){background:var(--hover)}.fx-folders button:disabled{opacity:.45;cursor:default}
.fx-folders svg{color:var(--link);width:20px;height:20px}.fx-folders svg .fill{fill:currentColor;fill-opacity:.85;stroke:none}
.fx-folders .chev{margin-left:auto;color:var(--muted)}
.fx-folders li.none{padding:20px;text-align:center;color:var(--muted);font-size:14px}
.fx-move .row .grow{flex:1;min-width:0}
.fx-move button:disabled{opacity:.5;cursor:not-allowed}
@media (max-width:640px){.fx-table th.hide{display:none}.fx-tools .lbl{display:none}.fx-tools .btn{padding:9px 11px}}
</style>{{end}}

{{define "files"}}{{template "top" .}}
<div class="card" id="fx" data-dir="{{.Dir}}" data-csrf="{{.CSRF}}" data-searching="{{if .Searching}}1{{end}}">
<div class="fx-top">
<nav class="crumbs" aria-label="Folder">{{range $i, $c := .Crumbs}}{{if $i}}<span class="sep">›</span>{{end}}<a href="{{$c.Href}}">{{$c.Name}}</a>{{end}}</nav>
<form class="fx-search" role="search" method="get" action="{{.Prefix}}/index.php/apps/files/">
<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="6.5"/><path d="M16 16l4.5 4.5"/></svg>
<input type="hidden" name="dir" value="{{.Dir}}">{{if .Type}}<input type="hidden" name="type" value="{{.Type}}">{{end}}
<input type="search" name="q" id="fx-q" value="{{.Q}}" placeholder="Search" title="Search this folder and its subfolders (shortcut: /)" aria-label="Search files" autocomplete="off">
</form>
{{if .CanCreate}}<div class="fx-tools">
<details class="dd"><summary class="btn light" title="New folder"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 6.5A1.5 1.5 0 0 1 4.5 5h4.6l2 2h8.4A1.5 1.5 0 0 1 21 8.5v9a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 17.5zM12 10.5v5M9.5 13h5"/></svg><span class="lbl">New folder</span></summary>
<div class="pop newdir"><form method="post" action="{{.Prefix}}/index.php/apps/files/">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="dir" value="{{.Dir}}"><input type="hidden" name="action" value="mkdir"><input type="hidden" name="back" value="{{.Self}}">
<input type="text" name="name" placeholder="Folder name" aria-label="Folder name" required><button class="btn" type="submit">Create</button></form></div></details>
{{if .NewTypes}}<details class="dd"><summary class="btn light" title="New file"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 3h8l5 5v12a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1z"/><path d="M14 3v5h5M12 11v6M9 14h6"/></svg><span class="lbl">New</span></summary>
<div class="pop newdir">{{range .NewTypes}}<form method="post" action="{{$.Prefix}}/index.php/apps/files/new" style="margin:4px 0">
<input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="dir" value="{{$.Dir}}"><input type="hidden" name="type" value="{{.Index}}">
<input type="text" name="name" placeholder="{{.Name}}" aria-label="{{.Label}} name"><button class="btn" type="submit">New {{.Label}}</button></form>{{end}}</div></details>{{end}}
<form id="fx-upload" class="dd" method="post" enctype="multipart/form-data" action="{{.UploadURL}}">
<details class="dd"><summary class="btn"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 16V4M7 9l5-5 5 5M4 15v3a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-3"/></svg><span class="lbl">Upload</span></summary>
<div class="pop">
<label class="mi"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 3h8l5 5v12a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1z"/><path d="M14 3v5h5"/></svg>Files…<input class="vh" type="file" name="files" id="fx-files" multiple></label>
<label class="mi js-only"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 6.5A1.5 1.5 0 0 1 4.5 5h4.6l2 2h8.4A1.5 1.5 0 0 1 21 8.5v9a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 17.5z"/></svg>Folder…<input class="vh" type="file" id="fx-folder" webkitdirectory multiple></label>
<p class="muted js-only" style="margin:4px 10px 6px;font-size:12px">Tip: drop files or folders anywhere on this page.</p>
<button class="btn no-js" type="submit" style="margin:6px">Upload selected</button>
</div></details></form>
</div>{{end}}
</div>

<div class="chips" aria-label="Show">{{range .Types}}<a class="chip{{if .On}} on{{end}}" href="{{.Href}}">{{.Label}}</a>{{end}}</div>
{{if .Searching}}<p class="hint">Results for “{{.Q}}” in this folder and its subfolders{{if .Truncated}} (first {{len .Entries}} shown){{end}}. <a href="{{.ClearHref}}">Clear search</a></p>
{{else}}<p class="hint" id="fx-hint" hidden>Press Enter to also search subfolders.</p>{{end}}

<div class="fx-bulk" id="fx-bulk" hidden>
<span id="fx-selcount"></span>
<a class="btn small" id="fx-bulk-dl" href="#"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 4v12M7 11l5 5 5-5M4 20h16"/></svg>Download</a>
<button class="btn small" type="button" id="fx-bulk-move"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 6.5A1.5 1.5 0 0 1 4.5 5h4.6l2 2h8.4A1.5 1.5 0 0 1 21 8.5v9a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 17.5zM10 13h6M13.5 10.5L16 13l-2.5 2.5"/></svg>Move or copy</button>
<form id="fx-bulk-del" method="post" action="{{.Prefix}}/index.php/apps/files/" data-confirm="selected">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="delete"><input type="hidden" name="back" value="{{.Self}}">
<button class="btn small" type="submit"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/></svg>Delete</button></form>
<button class="btn small" type="button" id="fx-bulk-clear">Clear</button>
</div>

<table class="fx-table">
<thead><tr><th class="ck js-only"><input type="checkbox" id="fx-all" aria-label="Select all"></th>
{{range $i, $c := .Cols}}<th class="{{$c.Class}}"{{if not $i}} colspan="2"{{end}}><a href="{{$c.Href}}">{{$c.Label}}{{$c.Arrow}}</a></th>{{end}}<th class="m"></th></tr></thead>
<tbody id="fx-rows">
{{range .Entries}}
<tr class="fx-row" data-name="{{.Name}}" data-path="{{.Path}}" data-href="{{.Href}}"{{if not .IsDir}} data-mime="{{.Mime}}" data-view="{{.View}}" data-dl="{{.Download}}" data-big="{{.Big}}" data-size="{{.Size}}"{{end}}>
<td class="ck js-only"><input type="checkbox" name="path" value="{{.Path}}" form="fx-bulk-del" aria-label="Select {{.Name}}"></td>
<td class="ic">{{if .Thumb}}<img class="thumb" loading="lazy" src="{{.Thumb}}" alt="">{{else}}<div class="icon k-{{.Icon}}"{{if eq .Icon "folder-shared"}} title="Shared folder"{{end}}>{{kicon .Icon}}</div>{{end}}</td>
<td class="n"><a class="fx-name" href="{{if .Edit}}{{.Edit}}{{else}}{{.Href}}{{end}}">{{.Name}}</a>{{if .Shared}}<span class="badge">shared by {{.Owner}}</span>{{end}}{{if .SharedOut}}<span class="badge">shared</span>{{end}}{{if .Vault}}<span class="badge">encrypted</span>{{end}}
{{if .Where}}<div class="where"><a href="{{.WhereHref}}">in {{.Where}}</a></div>{{end}}</td>
<td class="r hide"><time data-t="{{.Mtime}}">{{date .Mtime}}</time></td>
<td class="r">{{size .Size}}</td>
<td class="m"><details class="dd rowmenu"><summary class="kebab" aria-label="Actions for {{.Name}}"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 6h.01M12 12h.01M12 18h.01" stroke-width="3"/></svg></summary>
<div class="pop" role="menu">
<a class="mi fx-open" href="{{.Href}}"><svg viewBox="0 0 24 24" aria-hidden="true">{{if .IsDir}}<path d="M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5"/>{{else}}<path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12z"/><circle cx="12" cy="12" r="3"/>{{end}}</svg>{{if .IsDir}}Open{{else}}Preview{{end}}</a>
{{if .Edit}}<a class="mi" href="{{.Edit}}"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 20h4L19 9l-4-4L4 16zM13.5 6.5l4 4"/></svg>{{.EditLabel}}</a>{{end}}
<a class="mi" href="{{.Download}}"{{if not .IsDir}} download{{end}}><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 4v12M7 11l5 5 5-5M4 20h16"/></svg>Download{{if .IsDir}} as ZIP{{end}}</a>
{{if .VersionsHref}}<a class="mi" href="{{.VersionsHref}}"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 12a9 9 0 1 0 3-6.7L3 8M3 3v5h5M12 7v5l3 3"/></svg>Versions…</a>{{end}}
{{if .ShareHref}}<a class="mi" href="{{.ShareHref}}"><svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="18" cy="5" r="2.5"/><circle cx="6" cy="12" r="2.5"/><circle cx="18" cy="19" r="2.5"/><path d="M8.2 10.8l7.6-4.5M8.2 13.2l7.6 4.5"/></svg>Share…</a>{{end}}
<button type="button" class="mi js-only" data-act="move" data-path="{{.Path}}" data-name="{{.Name}}"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 6.5A1.5 1.5 0 0 1 4.5 5h4.6l2 2h8.4A1.5 1.5 0 0 1 21 8.5v9a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 17.5zM10 13h6M13.5 10.5L16 13l-2.5 2.5"/></svg>Move or copy…</button>
{{if .CanRename}}<button type="button" class="mi js-only" data-act="rename" data-dir="{{.Dir}}" data-name="{{.Name}}"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 20h4L19 9l-4-4L4 16zM13.5 6.5l4 4"/></svg>Rename…</button>{{end}}
{{if .CanDelete}}<hr><form method="post" action="{{$.Prefix}}/index.php/apps/files/" data-confirm="{{.Name}}"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="dir" value="{{.Dir}}"><input type="hidden" name="action" value="delete"><input type="hidden" name="name" value="{{.Name}}"><input type="hidden" name="back" value="{{$.Self}}">
<button class="mi danger"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/></svg>{{if .Shared}}Leave share{{else}}Delete{{end}}</button></form>{{end}}
</div></details></td>
</tr>
{{else}}
<tr><td colspan="6" class="fx-empty">{{if .Searching}}<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="6.5"/><path d="M16 16l4.5 4.5"/></svg>Nothing found.{{else if .Type}}Nothing of this type here.{{else}}<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 16V4M7 9l5-5 5 5M4 15v3a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-3"/></svg>This folder is empty.{{if $.CanCreate}}<br>Drop files here or use <b>Upload</b>.{{end}}{{end}}</td></tr>
{{end}}
<tr id="fx-nomatch" hidden><td colspan="6" class="fx-empty">No matches in this folder.</td></tr>
</tbody></table>
<div class="fx-foot muted"><span>{{.Summary}}</span><span class="row">{{if .VaultHref}}<a class="fx-trash" href="{{.VaultHref}}" title="Your end-to-end encrypted folder"><svg viewBox="0 0 24 24" aria-hidden="true"><rect x="5" y="10.5" width="14" height="10" rx="2"/><path d="M8 10.5V7.5a4 4 0 0 1 8 0v3"/></svg>Vault</a>{{end}}{{if .TrashHref}}<a class="fx-trash" href="{{.TrashHref}}"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/></svg>Trash</a>{{end}}</span></div>
</div>

<dialog class="fx-dlg" id="fx-rename"><form method="post" action="{{.Prefix}}/index.php/apps/files/">
<h2>Rename</h2>
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="rename"><input type="hidden" name="back" value="{{.Self}}">
<input type="hidden" name="dir"><input type="hidden" name="name">
<input type="text" name="newname" aria-label="New name" required>
<div class="row"><button class="btn light" type="button" value="cancel" data-close>Cancel</button><button class="btn" type="submit">Rename</button></div>
</form></dialog>
<dialog class="fx-dlg fx-move" id="fx-move"><form method="post" action="{{.Prefix}}/index.php/apps/files/">
<h2 id="fx-move-title">Move or copy</h2>
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="back" value="{{.Self}}"><input type="hidden" name="dest">
<div id="fx-move-paths"></div>
<nav class="crumbs" id="fx-move-crumbs" aria-label="Destination folder"></nav>
<ul class="fx-folders" id="fx-move-list"></ul>
<p class="muted" id="fx-move-note"></p>
<div class="row"><button class="btn light" type="button" data-close>Cancel</button><span class="grow"></span>
<button class="btn light" type="submit" name="action" value="copy" id="fx-copy-btn">Copy here</button>
<button class="btn" type="submit" name="action" value="move" id="fx-move-btn">Move here</button></div>
</form></dialog>
<script type="module" src="{{.Prefix}}/index.php/apps/files/js/files.mjs"></script>
{{template "bottom" .}}{{end}}
`))

// filesURL links to a folder of the file browser.
func (s *Server) filesURL(dir, q, typ string, extra ...string) string {
	v := url.Values{}
	v.Set("dir", "/"+dir)
	if q != "" {
		v.Set("q", q)
	}
	if typ != "" {
		v.Set("type", typ)
	}
	for i := 0; i+1 < len(extra); i += 2 {
		v.Set(extra[i], extra[i+1])
	}
	return s.prefix + "/index.php/apps/files/?" + v.Encode()
}

// filesSort returns the sort order from the URL, remembering it in a
// cookie, or the remembered one.
func (s *Server) filesSort(w http.ResponseWriter, r *http.Request) (string, bool) {
	key, order := r.URL.Query().Get("sort"), r.URL.Query().Get("order")
	if key == "" {
		if c, err := r.Cookie(filesSortCookie); err == nil {
			key, order, _ = strings.Cut(c.Value, ":")
		}
	} else {
		http.SetCookie(w, &http.Cookie{Name: filesSortCookie, Value: key + ":" + order, Path: s.prefix + "/", MaxAge: 365 * 24 * 3600,
			HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
	switch key {
	case "name", "mtime", "size":
	default:
		key, order = "name", "asc"
	}
	return key, order == "desc"
}

// handleWebFiles serves /index.php/apps/files/[upload|zip].
func (s *Server) handleWebFiles(w http.ResponseWriter, r *http.Request, sub string) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	v := s.userView(ws.user)
	// Uploads stream the multipart body, so their parameters are in the URL:
	// r.FormValue would read (and swallow) the whole upload.
	if sub == "upload" && r.Method == http.MethodPost {
		q := r.URL.Query()
		dir, _ := cleanRel(q.Get("dir"))
		if subtle.ConstantTimeCompare([]byte(q.Get("csrf")), []byte(ws.csrf)) != 1 {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		subdir, _ := cleanRel(q.Get("sub"))
		n, err := s.webUpload(r, v, dir, subdir)
		if q.Get("ajax") == "1" {
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"uploaded": n, "error": err.Error()})
			} else {
				writeJSON(w, http.StatusOK, map[string]any{"uploaded": n})
			}
			return
		}
		s.redirectFiles(w, r, s.filesURL(dir, "", ""), fmt.Sprintf("%d file(s) uploaded.", n), err)
		return
	}
	switch sub {
	case "zip":
		s.webZip(w, r, v)
		return
	case "view":
		s.webView(w, r, v)
		return
	case "folders":
		s.webFolders(w, r, v)
		return
	case "new":
		dir, _ := cleanRel(r.FormValue("dir"))
		if r.Method != http.MethodPost || !ws.csrfOK(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		typ, _ := strconv.Atoi(r.FormValue("type"))
		target, err := s.createNewFile(v, dir, typ, r.FormValue("name"))
		if err != nil {
			s.redirectFiles(w, r, s.filesURL(dir, "", ""), "", err)
			return
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	dir, _ := cleanRel(r.FormValue("dir"))
	if r.Method == http.MethodPost {
		if !ws.csrfOK(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		back := r.FormValue("back")
		if !strings.HasPrefix(back, s.prefix+"/index.php/apps/files/?") {
			back = s.filesURL(dir, "", "")
		}
		var msg string
		var err error
		action := r.FormValue("action")
		paths := r.Form["path"]
		if len(paths) == 0 && r.FormValue("name") != "" && (action == "move" || action == "copy") {
			paths = []string{"/" + joinRel(dir, r.FormValue("name"))}
		}
		switch {
		case action == "move" || action == "copy":
			msg, err = s.webMoveMany(v, paths, r.FormValue("dest"), action == "copy")
		case len(paths) > 0 && action == "delete":
			msg, err = s.webDeleteMany(v, paths)
		default:
			msg, err = s.webFileAction(v, dir, r.FormValue("action"), r.FormValue("name"), r.FormValue("newname"))
		}
		s.redirectFiles(w, r, back, msg, err)
		return
	}

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	raw := r.URL.Query().Get("raw") == "1"
	if q == "" && !raw && s.isVaultDir(v, dir) {
		s.handleVaultView(w, r, ws) // also before the folder exists: setting up
		return
	}
	n, err := v.stat(dir)
	if err != nil || n == nil || !n.fi.IsDir {
		http.Redirect(w, r, s.prefix+"/index.php/apps/files/", http.StatusSeeOther)
		return
	}
	typ := r.URL.Query().Get("type")
	var children []*node
	page := filesPage{webPage: s.newWebPage(ws, "Files", "files"), Q: q, Type: typ, Searching: q != ""}
	if q != "" {
		all, err := v.walk(n)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		lq := strings.ToLower(q)
		for _, c := range all {
			if strings.Contains(strings.ToLower(c.name()), lq) {
				if len(children) == maxSearchHits {
					page.Truncated = true
					break
				}
				children = append(children, c)
			}
		}
	} else if children, err = v.list(n); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	page.Server, page.Prefix = s.name(), s.prefix
	page.Dir = "/" + dir
	page.Self = s.filesURL(dir, q, typ)
	page.ClearHref = s.filesURL(dir, "", typ)
	page.UploadURL = s.prefix + "/index.php/apps/files/upload?dir=" + url.QueryEscape("/"+dir) + "&csrf=" + ws.csrf
	page.CanCreate = n.perms&permCreate != 0
	if s.trashDays() > 0 {
		page.TrashHref = s.prefix + "/index.php/apps/files/trash"
	}
	if s.vaultOn {
		page.VaultHref = s.filesURL(vaultDir, "", "")
	}
	versions := s.versionDays() > 0
	for i, nt := range s.newFileTypes {
		page.NewTypes = append(page.NewTypes, newTypeLink{Label: nt.Label, Name: nt.Name, Index: i})
	}
	page.Msg = r.URL.Query().Get("msg")
	page.Err = r.URL.Query().Get("err")
	if raw && s.isVaultDir(v, dir) && page.Msg == "" {
		page.Msg = "These are the encrypted files of your vault, as the server and your sync apps see them."
	}
	page.Crumbs = []crumb{{Name: "Files", Href: s.filesURL("", "", "")}}
	acc := ""
	for _, seg := range strings.Split(dir, "/") {
		if seg == "" {
			continue
		}
		acc = joinRel(acc, seg)
		page.Crumbs = append(page.Crumbs, crumb{Name: seg, Href: s.filesURL(acc, "", "")})
	}
	for _, t := range fileTypeFilters {
		page.Types = append(page.Types, filesChip{Label: t.label, Href: s.filesURL(dir, q, t.key), On: t.key == typ})
	}

	var nDirs, nFiles int
	var total int64
	for _, c := range children {
		kind := fileKind(c.fi)
		if !kindMatches(typ, kind) {
			continue
		}
		e := webEntry{Name: c.name(), Path: "/" + c.vpath, Dir: "/" + parentDir(c.vpath), Kind: kind, IsDir: c.fi.IsDir,
			Size: c.fi.Size, Mtime: c.fi.Mtime, Shared: c.mountRoot, Owner: c.owner.DisplayName,
			SharedOut: len(v.outgoingShares(c.fi.ID)) > 0,
			CanRename: c.mountRoot || c.perms&permUpdate != 0, CanDelete: c.mountRoot || c.perms&permDelete != 0}
		e.Icon = kind
		if c.fi.IsDir && (e.Shared || e.SharedOut) {
			e.Icon = "folder-shared"
		}
		if c.fi.IsDir && c.mount == nil && s.isVaultDir(v, c.vpath) {
			e.Icon, e.Vault = "folder-vault", true
		}
		if c.mount == nil {
			e.ShareHref = s.prefix + "/index.php/apps/files/share?path=" + url.QueryEscape("/"+c.vpath)
		}
		if q != "" && parentDir(c.vpath) != dir {
			e.Where = "/" + parentDir(c.vpath)
			e.WhereHref = s.filesURL(parentDir(c.vpath), "", "")
		}
		dav := s.prefix + "/remote.php/webdav/" + encodePath(c.vpath)
		if c.fi.IsDir {
			e.Size = s.dirSize(c.owner.ID, c.fi.Path)
			e.Href = s.filesURL(c.vpath, "", "")
			e.Download = s.prefix + "/index.php/apps/files/zip?path=" + url.QueryEscape("/"+c.vpath)
			nDirs++
		} else {
			e.Href, e.Download = dav, dav
			if versions {
				e.VersionsHref = s.prefix + "/index.php/apps/files/versions?path=" + url.QueryEscape("/"+c.vpath)
			}
			e.Mime = c.fi.Mime
			e.View = s.prefix + "/index.php/apps/files/view?path=" + url.QueryEscape("/"+c.vpath)
			if a := s.fileActionFor(c.fi.Name, false); a != nil {
				e.Edit, e.EditLabel = s.prefix+"/index.php"+a.URL("/"+c.vpath), a.Label
				if a.Default {
					e.View = "" // clicking the name opens the editor instead of the preview
				}
			}
			if kind == "image" && s.canPreview(c.fi) {
				e.Big = s.prefix + "/index.php/core/preview?fileId=" + strconv.FormatInt(c.fi.ID, 10) + "&x=2048&y=2048&a=1"
			}
			nFiles++
		}
		total += e.Size
		if s.canPreview(c.fi) {
			e.Thumb = s.prefix + "/index.php/core/preview?fileId=" + strconv.FormatInt(c.fi.ID, 10) + "&x=72&y=72&a=0"
		}
		page.Entries = append(page.Entries, e)
	}

	key, desc := s.filesSort(w, r)
	sort.SliceStable(page.Entries, func(i, j int) bool {
		a, b := page.Entries[i], page.Entries[j]
		if a.IsDir != b.IsDir {
			return a.IsDir
		}
		less, more := false, false
		switch key {
		case "mtime":
			less, more = a.Mtime < b.Mtime, a.Mtime > b.Mtime
		case "size":
			less, more = a.Size < b.Size, a.Size > b.Size
		}
		if !less && !more {
			an, bn := strings.ToLower(a.Name), strings.ToLower(b.Name)
			less, more = an < bn, an > bn
		}
		if desc {
			return more
		}
		return less
	})
	for _, c := range []struct{ key, label, class string }{{"name", "Name", ""}, {"mtime", "Modified", "r hide"}, {"size", "Size", "r"}} {
		col := filesCol{Label: c.label, Class: c.class}
		order := "asc"
		if c.key != "name" {
			order = "desc" // newest and largest first
		}
		if c.key == key {
			col.Class += " on"
			col.Arrow = " ↑"
			if desc {
				col.Arrow = " ↓"
			}
			order = map[bool]string{true: "asc", false: "desc"}[desc]
		}
		col.Href = s.filesURL(dir, q, typ, "sort", c.key, "order", order)
		page.Cols = append(page.Cols, col)
	}

	var parts []string
	if nDirs > 0 {
		parts = append(parts, plural(nDirs, "folder"))
	}
	if nFiles > 0 {
		parts = append(parts, plural(nFiles, "file"))
	}
	if len(parts) > 0 {
		page.Summary = strings.Join(parts, ", ") + " · " + humanSize(total)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "same-origin")
	if err := filesTmpl.ExecuteTemplate(w, "files", page); err != nil {
		s.log.Printf("template files: %v", err)
	}
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

// parentDir is parentOf without the root marker.
func parentDir(vpath string) string {
	if p := parentOf(vpath); p != rootParent {
		return p
	}
	return ""
}

// webZip downloads one or more files and folders (?path=…&path=…) as ZIP.
func (s *Server) webZip(w http.ResponseWriter, r *http.Request, v *view) {
	var nodes []*node
	for _, p := range r.URL.Query()["path"] {
		p, _ = cleanRel(p)
		n, err := v.stat(p)
		if err != nil || n == nil || n.perms&permRead == 0 {
			continue
		}
		nodes = append(nodes, n)
	}
	if len(nodes) == 0 {
		http.NotFound(w, r)
		return
	}
	name := nodes[0].name()
	if len(nodes) > 1 {
		name = "Files"
		if d := parentDir(nodes[0].vpath); d != "" {
			name = path.Base(d)
		}
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name+".zip"))
	zw := zip.NewWriter(w)
	for _, n := range nodes {
		if err := s.zipNode(zw, n); err != nil {
			s.log.Printf("zip download: %v", err)
			break
		}
	}
	zw.Close()
}

func (s *Server) redirectFiles(w http.ResponseWriter, r *http.Request, back, msg string, err error) {
	if err != nil {
		back += "&err=" + url.QueryEscape(err.Error())
	} else if msg != "" {
		back += "&msg=" + url.QueryEscape(msg)
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// webUpload stores the files of a multipart upload in dir/sub; missing
// folders of sub are created (folder uploads).
func (s *Server) webUpload(r *http.Request, v *view, dir, sub string) (int, error) {
	parent, err := v.stat(dir)
	if err != nil || parent == nil || !parent.fi.IsDir || parent.perms&permCreate == 0 {
		return 0, errors.New("uploading is not allowed here")
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return 0, errors.New("invalid upload")
	}
	count := 0
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return count, errors.New("upload interrupted")
		}
		name := path.Base(strings.ReplaceAll(part.FileName(), "\\", "/"))
		if part.FileName() == "" || !validName(name) {
			part.Close()
			continue
		}
		vp := joinRel(joinRel(dir, sub), name)
		t, _, code, msg := s.prepareWrite(v, vp, sub != "")
		if code != 0 {
			part.Close()
			return count, fmt.Errorf("%s: %s", name, msg)
		}
		if _, _, err := s.storeFile(t.owner, t.rel, part, uploadOpts{expected: -1}); err != nil {
			if errors.Is(err, errQuota) {
				return count, fmt.Errorf("%s: not enough storage space", name)
			}
			return count, fmt.Errorf("%s: upload failed", name)
		}
		part.Close()
		count++
	}
	return count, nil
}

// webDeleteMany deletes (or leaves) the selected files and folders.
func (s *Server) webDeleteMany(v *view, paths []string) (string, error) {
	done := 0
	var errs []string
	for _, p := range paths {
		p, _ = cleanRel(p)
		if p == "" {
			continue
		}
		if _, err := s.webFileAction(v, parentDir(p), "delete", baseName(p), ""); err != nil {
			errs = append(errs, baseName(p)+": "+err.Error())
			continue
		}
		done++
	}
	if len(errs) > 0 {
		return "", fmt.Errorf("deleted %d, failed: %s", done, strings.Join(errs, "; "))
	}
	return fmt.Sprintf("Moved %s to the trash.", plural(done, "item")), nil
}

func (s *Server) webFileAction(v *view, dir, action, name, newName string) (string, error) {
	if action == "mkdir" {
		name = strings.TrimSpace(name)
		if !validName(name) || strings.Contains(name, "/") {
			return "", errors.New("invalid folder name")
		}
		parent, err := v.stat(dir)
		if err != nil || parent == nil || parent.perms&permCreate == 0 {
			return "", errors.New("not allowed to create folders here")
		}
		if n, _ := v.stat(joinRel(dir, name)); n != nil {
			return "", errors.New("a file or folder with this name exists")
		}
		t := v.resolve(joinRel(dir, name))
		if _, err := s.makeDir(t.owner, t.rel); err != nil {
			return "", errors.New("could not create the folder")
		}
		return "Folder created.", nil
	}
	if !validName(name) || strings.Contains(name, "/") {
		return "", errors.New("invalid name")
	}
	vp := joinRel(dir, name)
	n, err := v.stat(vp)
	if err != nil || n == nil {
		return "", errors.New("file not found")
	}
	switch action {
	case "delete":
		if n.mountRoot {
			return "Share left.", s.deleteShare(n.mount.share)
		}
		if n.perms&permDelete == 0 {
			return "", errors.New("not allowed to delete this")
		}
		return "Moved to the trash.", s.trashPath(n.owner, n.fi.Path, v.viewerID())
	case "rename":
		newName = strings.TrimSpace(newName)
		if !validName(newName) || strings.Contains(newName, "/") {
			return "", errors.New("invalid name")
		}
		if newName == name {
			return "", nil
		}
		dst := joinRel(dir, newName)
		if x, _ := v.stat(dst); x != nil {
			return "", errors.New("a file or folder with this name exists")
		}
		if n.mountRoot {
			s.db.Exec(`UPDATE shares SET file_target=? WHERE id=?`, dst, n.mount.share.ID)
			s.bumpEtags(v.user.ID, dir)
			return "Renamed.", nil
		}
		if n.perms&permUpdate == 0 {
			return "", errors.New("not allowed to rename this")
		}
		dt := v.resolve(dst)
		if err := s.movePath(n.owner, n.fi.Path, dt.rel); err != nil {
			return "", errors.New("rename failed")
		}
		if n.mount == nil {
			s.moveMountTargets(v.user.ID, vp, dst)
		}
		return "Renamed.", nil
	}
	return "", errors.New("unknown action")
}

// viewableMime tells how a file may be shown in the browser: "" = only as
// a download. Everything else is shown in a sandbox, except PDFs (the
// browsers' PDF viewers do not run sandboxed); PDF scripts run inside the
// viewer, not on this site.
func viewableMime(mime string) string {
	switch {
	case mime == "image/svg+xml":
		return "" // may contain scripts
	case strings.HasPrefix(mime, "image/"), strings.HasPrefix(mime, "video/"), strings.HasPrefix(mime, "audio/"), mime == "application/pdf":
		return mime
	case strings.HasPrefix(mime, "text/"), strings.HasSuffix(mime, "json"), strings.HasSuffix(mime, "xml"), strings.Contains(mime, "javascript"),
		mime == "application/x-sh", mime == "application/x-yaml", mime == "application/toml":
		return "text/plain; charset=utf-8"
	}
	return ""
}

// serveViewable serves a file for viewing in the browser (inline when that
// is safe), or as a download.
func (s *Server) serveViewable(w http.ResponseWriter, r *http.Request, owner *User, fi *fileInfo, name string, download bool) {
	ct := viewableMime(fi.Mime)
	if download || ct == "" {
		s.serveFile(w, r, owner, fi, name, true)
		return
	}
	if ct != "application/pdf" {
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'unsafe-inline'")
	} else {
		// The browsers' PDF viewers do not work with object-src 'none'.
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Cache-Control", "private, no-cache")
	f, err := os.Open(s.absPath(owner, fi.Path))
	if err != nil {
		s.serverError(w, err)
		return
	}
	defer f.Close()
	s.setFileHeaders(w, fi)
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", "inline; filename*=UTF-8''"+url.PathEscape(name))
	http.ServeContent(w, r, name, time.Unix(fi.Mtime, 0), f)
}

// webView serves ?path= for the preview in the file browser.
func (s *Server) webView(w http.ResponseWriter, r *http.Request, v *view) {
	p, _ := cleanRel(r.URL.Query().Get("path"))
	n, err := v.stat(p)
	if err != nil || n == nil || n.fi.IsDir || n.perms&permRead == 0 {
		http.NotFound(w, r)
		return
	}
	s.serveViewable(w, r, n.owner, n.fi, n.name(), r.URL.Query().Get("download") == "1")
}

// webFolders lists the sub folders of ?dir= for the "Move or copy" dialog.
func (s *Server) webFolders(w http.ResponseWriter, r *http.Request, v *view) {
	dir, _ := cleanRel(r.URL.Query().Get("dir"))
	n, err := v.stat(dir)
	if err != nil || n == nil || !n.fi.IsDir {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "folder not found"})
		return
	}
	children, err := v.list(n)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	type folder struct {
		Name     string `json:"name"`
		Path     string `json:"path"`
		Writable bool   `json:"writable"`
		Shared   bool   `json:"shared,omitempty"`
	}
	folders := []folder{}
	for _, c := range children {
		if c.fi.IsDir {
			folders = append(folders, folder{Name: c.name(), Path: "/" + c.vpath, Writable: c.perms&permCreate != 0, Shared: c.mountRoot || len(v.outgoingShares(c.fi.ID)) > 0})
		}
	}
	sort.Slice(folders, func(i, j int) bool { return strings.ToLower(folders[i].Name) < strings.ToLower(folders[j].Name) })
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"path": "/" + dir, "writable": n.perms&permCreate != 0, "folders": folders})
}

// webMoveMany moves or copies the selected files and folders into dest.
func (s *Server) webMoveMany(v *view, paths []string, dest string, copy bool) (string, error) {
	dest, _ = cleanRel(dest)
	d, err := v.stat(dest)
	if err != nil || d == nil || !d.fi.IsDir {
		return "", errors.New("the destination folder does not exist")
	}
	done := 0
	var errs []string
	for _, p := range paths {
		p, _ = cleanRel(p)
		if p == "" {
			continue
		}
		name := baseName(p)
		if parentDir(p) == dest && !copy {
			continue // already there
		}
		dst := joinRel(dest, name)
		if copy && parentDir(p) == dest {
			dst = joinRel(dest, freeCopyName(v, dest, name))
		}
		res, err := s.moveCopy(v, p, dst, !copy, false)
		switch {
		case err != nil:
			errs = append(errs, name+": failed")
		case res.code == http.StatusPreconditionFailed:
			errs = append(errs, name+": exists in the destination")
		case res.code != 0:
			errs = append(errs, name+": "+strings.ToLower(res.msg[:1])+res.msg[1:])
		default:
			done++
		}
	}
	verb := map[bool]string{true: "Copied", false: "Moved"}[copy]
	if len(errs) > 0 {
		return "", fmt.Errorf("%s %d, failed: %s", strings.ToLower(verb), done, strings.Join(errs, "; "))
	}
	return fmt.Sprintf("%s %s.", verb, plural(done, "item")), nil
}

// freeCopyName returns "name (copy).ext", "name (copy 2).ext", … that does
// not exist in dir yet.
func freeCopyName(v *view, dir, name string) string {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if ext == name {
		ext, base = "", name
	}
	for i := 1; ; i++ {
		cand := base + " (copy)" + ext
		if i > 1 {
			cand = fmt.Sprintf("%s (copy %d)%s", base, i, ext)
		}
		if n, _ := v.stat(joinRel(dir, cand)); n == nil {
			return cand
		}
	}
}
