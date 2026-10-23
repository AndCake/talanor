package server

import (
	"archive/zip"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

// A small web interface: login, a file browser and the Passwords app setup
// (end-to-end encryption master password).

const (
	webCookieName = "gonext_session"
	webSessionTTL = 14 * 24 * time.Hour
)

type webSession struct {
	user *User
	csrf string
}

func (s *Server) webSessionFromRequest(r *http.Request) *webSession {
	c, err := r.Cookie(webCookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	var uid int64
	var csrf string
	if err := s.db.QueryRow(`SELECT user_id, csrf FROM web_sessions WHERE token_hash=? AND expires>?`,
		sha256Hex(c.Value), time.Now().Unix()).Scan(&uid, &csrf); err != nil {
		return nil
	}
	u, err := s.userByID(uid)
	if err != nil {
		return nil
	}
	return &webSession{user: u, csrf: csrf}
}

func (s *Server) startWebSession(w http.ResponseWriter, r *http.Request, u *User) error {
	token := randString(48, alnum)
	if _, err := s.db.Exec(`INSERT INTO web_sessions(token_hash, user_id, csrf, expires) VALUES(?,?,?,?)`,
		sha256Hex(token), u.ID, randString(32, alnum), time.Now().Add(webSessionTTL).Unix()); err != nil {
		return err
	}
	s.db.Exec(`DELETE FROM web_sessions WHERE expires < ?`, time.Now().Unix())
	http.SetCookie(w, &http.Cookie{
		Name: webCookieName, Value: token, Path: s.prefix + "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(s.baseURL(r), "https://"),
		MaxAge: int(webSessionTTL.Seconds()),
	})
	return nil
}

func (s *Server) endWebSession(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(webCookieName); err == nil {
		s.db.Exec(`DELETE FROM web_sessions WHERE token_hash=?`, sha256Hex(c.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: webCookieName, Value: "", Path: s.prefix + "/", MaxAge: -1, HttpOnly: true})
}

func (ws *webSession) csrfOK(r *http.Request) bool {
	v := r.FormValue("csrf")
	if v == "" {
		v = r.URL.Query().Get("csrf")
	}
	return v != "" && subtle.ConstantTimeCompare([]byte(v), []byte(ws.csrf)) == 1
}

// requireWebSession redirects to the login page when not logged in.
func (s *Server) requireWebSession(w http.ResponseWriter, r *http.Request) *webSession {
	if ws := s.webSessionFromRequest(r); ws != nil {
		return ws
	}
	http.Redirect(w, r, s.prefix+"/index.php/login?redirect_url="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
	return nil
}

// --- templates ---

var webFuncs = template.FuncMap{
	"size": humanSize,
	"date": func(t int64) string { return time.Unix(t, 0).Format("2006-01-02 15:04") },
}

const webLayout = `{{define "top"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} – {{.Server}}</title>
<style>
:root{--c:#0082c9;--bg:#f5f6f8;--fg:#1f2328;--muted:#656d76;--card:#fff;--line:#e4e6ea;--hover:#f0f3f6;--danger:#c62828}
@media (prefers-color-scheme: dark){:root{--bg:#16181c;--fg:#e8e8e8;--muted:#9da3ab;--card:#202329;--line:#30343b;--hover:#2a2e35}}
*{box-sizing:border-box}
body{margin:0;font-family:system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;background:var(--bg);color:var(--fg)}
header{background:var(--c);color:#fff;padding:0 16px;display:flex;align-items:center;gap:18px;height:52px;overflow-x:auto;white-space:nowrap}
header b{font-size:17px;margin-right:8px}
header a{color:#fff;text-decoration:none;opacity:.85;font-size:15px}
header a.on,header a:hover{opacity:1;font-weight:600}
header .sp{flex:1}
header nav{display:flex;gap:18px;align-items:center}
header form{margin:0}
header button{background:transparent;border:1px solid rgba(255,255,255,.6);color:#fff;border-radius:6px;padding:5px 10px;cursor:pointer}
main{max-width:1000px;margin:22px auto;padding:0 16px}
main.wide{max-width:1240px}
.card{background:var(--card);border-radius:12px;padding:18px 20px;box-shadow:0 1px 3px rgba(0,0,0,.08);margin-bottom:16px}
h1{font-size:21px;margin:0 0 10px}
h2{font-size:17px;margin:0 0 10px}
p{line-height:1.5}
.muted{color:var(--muted);font-size:14px}
.crumbs{font-size:15px;margin-bottom:10px;word-break:break-all}.crumbs a{color:var(--c);text-decoration:none}
table{width:100%;border-collapse:collapse}
td{padding:7px 6px;border-top:1px solid var(--line);vertical-align:middle;font-size:15px}
tr:hover td{background:var(--hover)}
td.n{width:100%;word-break:break-all}td.n a{color:inherit;text-decoration:none}
td.r{text-align:right;white-space:nowrap;color:var(--muted);font-size:13px}
.thumb{width:36px;height:36px;border-radius:6px;object-fit:cover;display:block;background:var(--line)}
.icon{width:36px;height:36px;border-radius:6px;display:flex;align-items:center;justify-content:center;background:var(--line);font-size:18px}
.badge{display:inline-block;font-size:11px;background:var(--line);border-radius:10px;padding:1px 7px;margin-left:6px;color:var(--muted)}
.btn{display:inline-block;background:var(--c);color:#fff;border:0;border-radius:8px;padding:8px 14px;font-size:14px;text-decoration:none;cursor:pointer}
.btn.light{background:var(--line);color:var(--fg)}
.btn.danger{background:var(--danger)}
.btn.small{padding:4px 9px;font-size:12px}
.row{display:flex;gap:10px;flex-wrap:wrap;align-items:center}
input[type=text],input[type=password],input[type=email],input[type=tel],input[type=url],input[type=date],input[type=time],input[type=search],select,textarea{padding:9px 11px;border:1px solid var(--line);border-radius:8px;font-size:15px;background:var(--bg);color:var(--fg);min-width:0;font-family:inherit}
input[type=color]{width:42px;height:38px;padding:2px;border:1px solid var(--line);border-radius:8px;background:var(--bg);vertical-align:middle}
.stack input:not([type=checkbox]):not([type=color]),.stack select,.stack textarea{display:block;width:100%;margin:6px 0 12px}
.stack .frow input,.stack .frow select{margin:0}
.frow{display:flex;gap:8px;flex-wrap:wrap;align-items:flex-end;margin:0 0 12px}
.frow label{flex:1;min-width:130px}
.frow .grow{flex:2}
.frow input[type=date],.frow input[type=time]{display:block;width:100%;margin-top:6px}
code{font-size:12px;word-break:break-all}
/* calendar */
.cal-nav{display:flex;align-items:center;gap:8px;flex-wrap:wrap;margin-bottom:12px}
.cal-nav h1{margin:0 8px 0 0;flex:1;min-width:160px}
.cal-grid{display:grid;grid-template-columns:repeat(7,minmax(0,1fr));border-top:1px solid var(--line);border-left:1px solid var(--line)}
.cal-grid .wd{font-size:12px;color:var(--muted);padding:6px;border-right:1px solid var(--line);border-bottom:1px solid var(--line);text-align:center}
.cal-day{min-height:104px;padding:4px;border-right:1px solid var(--line);border-bottom:1px solid var(--line);min-width:0}
.cal-day.out{background:var(--bg)}.cal-day.out .num b{color:var(--muted);font-weight:400}
.cal-day .num{display:flex;justify-content:space-between;align-items:center;font-size:13px;margin-bottom:3px}
.cal-day .num b{padding:0 6px;border-radius:10px}
.cal-day.today .num b{background:var(--c);color:#fff}
.cal-day .add{color:var(--muted);text-decoration:none;padding:0 6px;border-radius:6px;opacity:0}
.cal-day:hover .add,.cal-day .add:focus{opacity:1}.cal-day .add:hover{background:var(--hover)}
.ev{display:block;font-size:12px;line-height:1.4;padding:1px 5px;margin:2px 0;border-radius:4px;color:var(--fg);text-decoration:none;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;border-left:3px solid var(--ec)}
.ev .t{color:var(--muted)}
.ev.all{background:var(--ec);color:var(--et);border-left:0}
.ev:hover{background:var(--hover)}.ev.all:hover{filter:brightness(.92);background:var(--ec)}
.agenda{display:none}
.ag-day{margin-bottom:12px}.ag-date{font-weight:600;font-size:14px;padding:6px 0;border-bottom:1px solid var(--line)}
.ag-day.today .ag-date{color:var(--c)}
.ag-ev{display:block;padding:8px 2px;border-bottom:1px solid var(--line);color:inherit;text-decoration:none;font-size:15px}
.ag-t{color:var(--muted);font-size:13px;display:inline-block;min-width:92px}
.swatch{display:inline-block;width:11px;height:11px;border-radius:50%;background:var(--ec);margin-right:8px;vertical-align:middle}
button.vis{width:20px;height:20px;border-radius:50%;border:3px solid var(--ec);background:var(--ec);cursor:pointer;padding:0;display:block}
button.vis.off{background:transparent}
fieldset.plain{border:0;padding:0;margin:0;min-width:0}
.share-box{margin-top:10px;padding:10px 12px;border:1px solid var(--line);border-radius:10px}.share-row{margin-top:6px}.share-row form{margin:0}.grow{flex:1;min-width:140px}
@media (max-width:720px){.cal-grid{display:none}.agenda{display:block}}
/* contacts */
.ct-layout{display:grid;grid-template-columns:330px minmax(0,1fr);gap:16px;align-items:start}
.ct-layout>.card{margin-bottom:0}
.ct-side{display:flex;flex-direction:column;gap:16px}
.ct-list{max-height:70vh;overflow-y:auto;margin:0 -8px}
.ct-list a{display:flex;gap:10px;align-items:center;padding:7px 8px;color:inherit;text-decoration:none;border-radius:8px}
.ct-list a:hover{background:var(--hover)}.ct-list a.on{background:var(--hover);font-weight:600}
.ct-list .who{min-width:0}.ct-list .sub{font-size:12px;color:var(--muted);white-space:nowrap;overflow:hidden;text-overflow:ellipsis;font-weight:400}
.ct-letter{font-size:12px;color:var(--muted);padding:8px 8px 2px;font-weight:600}
.avatar{width:36px;height:36px;border-radius:50%;display:flex;align-items:center;justify-content:center;color:#fff;font-weight:600;font-size:14px;object-fit:cover;flex:none;background:var(--ac,#888)}
.avatar.big{width:76px;height:76px;font-size:28px}
.ct-head{display:flex;gap:16px;align-items:center;margin-bottom:14px}.ct-head h1{margin:0}
.kv{display:grid;grid-template-columns:120px minmax(0,1fr);gap:8px 14px;margin:0}
.kv dt{color:var(--muted);font-size:13px;padding-top:2px}.kv dd{margin:0;word-break:break-word}
.kv a{color:var(--c);text-decoration:none}
.chips{display:flex;gap:6px;flex-wrap:wrap;margin-bottom:10px}
.chip{font-size:13px;padding:4px 10px;border-radius:14px;background:var(--line);color:var(--fg);text-decoration:none}
.chip.on{background:var(--c);color:#fff}
fieldset{border:1px solid var(--line);border-radius:10px;padding:10px 12px 2px;margin:0 0 14px}
legend{font-size:14px;color:var(--muted);padding:0 4px}
.rows .frow{align-items:center;margin-bottom:8px}
.rows .frow select{flex:0 0 120px}.rows .frow input{flex:1;min-width:150px}
@media (max-width:820px){.ct-layout{grid-template-columns:minmax(0,1fr)}.ct-layout .ct-main{order:-1}.ct-list{max-height:none}}
.msg{padding:10px 12px;border-radius:8px;margin-bottom:14px;font-size:14px;background:#e6f4ea;color:#1e5b2f}
.err{padding:10px 12px;border-radius:8px;margin-bottom:14px;font-size:14px;background:#fde8e8;color:#9b1c1c}
details summary{cursor:pointer;color:var(--muted);font-size:13px}
.acts form{display:inline}
@media (max-width:640px){td.hide{display:none}header a{font-size:14px}header{gap:6px 14px;height:auto;min-height:52px;padding:8px 12px;flex-wrap:wrap;overflow:visible}header b{flex:1}header .sp{display:none}header nav{order:2;width:100%;gap:4px 16px;flex-wrap:wrap}.hide-sm{display:none}.kv{grid-template-columns:84px minmax(0,1fr)}}
</style></head><body>
{{if .User}}<header><b>{{.Server}}</b>
<nav aria-label="Apps"><a href="{{.Prefix}}/index.php/apps/files/" {{if eq .Nav "files"}}class="on"{{end}}>Files</a>
<a href="{{.Prefix}}/index.php/apps/calendar/" {{if eq .Nav "calendar"}}class="on"{{end}}>Calendar</a>
<a href="{{.Prefix}}/index.php/apps/contacts/" {{if eq .Nav "contacts"}}class="on"{{end}}>Contacts</a>
<a href="{{.Prefix}}/index.php/apps/tasks/">Tasks</a>
<a href="{{.Prefix}}/index.php/apps/passwords/" {{if eq .Nav "passwords"}}class="on"{{end}}>Passwords</a>
<a href="{{.Prefix}}/index.php/settings/user" {{if eq .Nav "account"}}class="on"{{end}}>Account</a></nav>
<span class="sp"></span><span class="muted hide-sm" style="color:#fff;opacity:.8">{{.User.DisplayName}}</span>
<form method="post" action="{{.Prefix}}/index.php/logout"><input type="hidden" name="csrf" value="{{.CSRF}}"><button>Log out</button></form>
</header>{{end}}
<main{{if .Wide}} class="wide"{{end}}>
{{if .Msg}}<div class="msg">{{.Msg}}</div>{{end}}
{{if .Err}}<div class="err">{{.Err}}</div>{{end}}
{{end}}
{{define "bottom"}}</main></body></html>{{end}}`

var webTmpl = template.Must(template.New("web").Funcs(webFuncs).Parse(webLayout + `
{{define "login"}}{{template "top" .}}
<div class="card" style="max-width:380px;margin:40px auto">
<h1>{{.Server}}</h1>
<p class="muted">Log in to manage your files, calendars, contacts and passwords.</p>
<form method="post" class="stack" action="{{.Prefix}}/index.php/login">
<input type="hidden" name="redirect_url" value="{{.Redirect}}">
<label>Username<input type="text" name="user" autocomplete="username" autocapitalize="none" required autofocus></label>
<label>Password<input type="password" name="password" autocomplete="current-password" required></label>
<button class="btn" type="submit">Log in</button>
</form>
<p class="muted"><a href="{{.Prefix}}/index.php/login/forgot">Forgot password?</a></p></div>
{{template "bottom" .}}{{end}}

{{define "files"}}{{template "top" .}}
<div class="card">
<div class="crumbs">{{range $i, $c := .Crumbs}}{{if $i}} / {{end}}<a href="{{$c.Href}}">{{$c.Name}}</a>{{end}}</div>
{{if .CanCreate}}
<div class="row" style="margin-bottom:12px">
<form class="row" method="post" enctype="multipart/form-data" action="{{.Prefix}}/index.php/apps/files/upload?dir={{.Dir}}&amp;csrf={{.CSRF}}">
<input type="file" name="files" multiple required><button class="btn" type="submit">Upload</button></form>
<form class="row" method="post" action="{{.Prefix}}/index.php/apps/files/">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="dir" value="{{.Dir}}"><input type="hidden" name="action" value="mkdir">
<input type="text" name="name" placeholder="New folder" required><button class="btn light" type="submit">Create</button></form>
</div>{{end}}
<table>
{{range .Entries}}
<tr>
<td>{{if .Thumb}}<img class="thumb" loading="lazy" src="{{.Thumb}}" alt="">{{else}}<div class="icon">{{if .IsDir}}📁{{else}}📄{{end}}</div>{{end}}</td>
<td class="n"><a href="{{.Href}}">{{.Name}}</a>{{if .Shared}}<span class="badge">shared by {{.Owner}}</span>{{end}}{{if .SharedOut}}<span class="badge">shared</span>{{end}}
<details><summary>Actions</summary><div class="acts row" style="margin-top:6px">
<a class="btn small light" href="{{.Download}}">Download</a>
{{if .ShareHref}}<a class="btn small light" href="{{.ShareHref}}">Share</a>{{end}}
{{if .CanRename}}<form class="row" method="post" action="{{$.Prefix}}/index.php/apps/files/"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="dir" value="{{$.Dir}}"><input type="hidden" name="action" value="rename"><input type="hidden" name="name" value="{{.Name}}"><input type="text" name="newname" value="{{.Name}}" required><button class="btn small light">Rename</button></form>{{end}}
{{if .CanDelete}}<form method="post" action="{{$.Prefix}}/index.php/apps/files/" onsubmit="return confirm('Delete {{.Name}}?')"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="dir" value="{{$.Dir}}"><input type="hidden" name="action" value="delete"><input type="hidden" name="name" value="{{.Name}}"><button class="btn small danger">{{if .Shared}}Leave share{{else}}Delete{{end}}</button></form>{{end}}
</div></details></td>
<td class="r hide">{{date .Mtime}}</td>
<td class="r">{{size .Size}}</td>
</tr>
{{else}}<tr><td colspan="4" class="muted">This folder is empty.</td></tr>{{end}}
</table></div>
{{template "bottom" .}}{{end}}

{{define "passwords"}}{{template "top" .}}
<div id="pw-app" data-csrf="{{.CSRF}}" data-api="{{.Prefix}}/index.php/apps/passwords/api/1.0/" data-setup="{{.Prefix}}/index.php/apps/passwords/setup" data-enabled="{{if .Enabled}}1{{else}}0{{end}}">
<div id="pw-msg" class="msg" hidden></div>
<noscript><div class="err">The Passwords page needs JavaScript: your passwords are decrypted in the browser, never on the server.</div></noscript>
<div id="pw-loading" class="card muted">Loading…</div>

<div id="pw-setup" class="card" hidden style="max-width:520px">
<h1>Set up Passwords</h1>
<p>Your passwords are end-to-end encrypted: this page and your devices encrypt them with a <b>master password</b> before they are stored. The server never sees it. The Passwords app and the Murena backup app need this to be set up.</p>
<p class="muted"><b>If you forget the master password, your passwords and device backups cannot be recovered.</b></p>
<form id="setup-form" class="stack">
<label>Master password (8–128 characters)<input type="password" id="setup-new" autocomplete="new-password" minlength="8" maxlength="128" required></label>
<label>Repeat master password<input type="password" id="setup-repeat" autocomplete="new-password" minlength="8" maxlength="128" required></label>
<button class="btn" id="setup-btn" type="submit">Enable encryption</button>
</form></div>

<div id="pw-unlock" class="card" hidden style="max-width:420px">
<h1>Passwords are locked</h1>
<form id="unlock-form" class="stack">
<label>Master password<input type="password" id="unlock-pw" autocomplete="current-password" required autofocus></label>
<button class="btn" id="unlock-btn" type="submit">Unlock</button>
</form></div>

<div id="pw-vault" hidden>
<div id="pw-editor" class="card" hidden style="max-width:620px">
<h2 id="ed-title">New password</h2>
<form id="ed-form" class="stack">
<input type="hidden" id="ed-id">
<label>Name<input type="text" id="ed-label" required></label>
<label>Username<input type="text" id="ed-username" autocomplete="off"></label>
<label>Password<div class="row"><input type="password" id="ed-password" autocomplete="new-password" style="flex:1;margin:6px 0">
<button type="button" class="btn small light" id="ed-showpw">Show</button><button type="button" class="btn small light" id="ed-generate">Generate</button></div></label>
<label>Website<input type="text" id="ed-url" placeholder="https://"></label>
<label>Notes<textarea id="ed-notes" rows="3"></textarea></label>
<label>Folder<select id="ed-folder"></select></label>
<label class="row" style="margin:4px 0 14px"><input type="checkbox" id="ed-favorite"> Favorite</label>
<div class="row"><button class="btn" id="ed-save" type="submit">Save</button><button class="btn light" id="ed-cancel" type="button">Cancel</button></div>
</form></div>
<div class="card">
<div class="row" style="margin-bottom:10px">
<input type="text" id="pw-search" placeholder="Search" style="flex:1">
<span class="muted" id="pw-count"></span>
<button class="btn" id="pw-add" type="button">New password</button>
<button class="btn light" id="pw-lock" type="button">Lock</button>
</div>
<table><tbody id="pw-list"></tbody></table>
</div>
<div class="card" style="max-width:520px"><details id="cm-details"><summary>Change master password</summary>
<form id="cm-form" class="stack" style="margin-top:12px">
<label>Current master password<input type="password" id="cm-old" autocomplete="current-password" required></label>
<label>New master password<input type="password" id="cm-new" autocomplete="new-password" minlength="8" maxlength="128" required></label>
<label>Repeat new master password<input type="password" id="cm-repeat" autocomplete="new-password" minlength="8" maxlength="128" required></label>
<button class="btn" id="cm-btn" type="submit">Change</button>
</form></details></div>
</div>

{{if .Enabled}}
<div class="card" style="max-width:520px"><details><summary>Reset Passwords</summary>
<p class="muted">Deletes all stored passwords, folders and the encryption setup, including the Murena backup key. Existing device backups can no longer be restored afterwards. Use this if you forgot the master password.</p>
<form id="reset-form" method="post" class="stack" action="{{.Prefix}}/index.php/apps/passwords/">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="reset">
<label>Type RESET to confirm<input type="text" name="confirm" required></label>
<button class="btn danger" type="submit">Delete everything</button></form></details></div>
{{end}}
</div>
<script type="module" src="{{.Prefix}}/index.php/apps/passwords/js/passwords.mjs"></script>
{{template "bottom" .}}{{end}}
`))

type webPage struct {
	Title, Server, Prefix, Nav, Msg, Err, CSRF, Redirect string
	User                                                 *User
	Wide                                                 bool
	// files
	Dir, DirQ string
	Crumbs    []crumb
	Entries   []webEntry
	CanCreate bool
	// passwords
	Enabled bool
	Count   int
}

type webEntry struct {
	Name, Href, Download, Thumb, Owner, ShareHref string
	IsDir, Shared, SharedOut                      bool
	CanRename, CanDelete                          bool
	Size, Mtime                                   int64
}

func (s *Server) renderWeb(w http.ResponseWriter, status int, name string, p webPage) {
	p.Server = s.cfg.Name
	p.Prefix = s.prefix
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.WriteHeader(status)
	if err := webTmpl.ExecuteTemplate(w, name, p); err != nil {
		s.log.Printf("template %s: %v", name, err)
	}
}

func (s *Server) newWebPage(ws *webSession, title, nav string) webPage {
	return webPage{Title: title, Nav: nav, User: ws.user, CSRF: ws.csrf}
}

// --- handlers ---

func safeRedirect(prefix, target string) string {
	if target == "" || !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") || strings.Contains(target, "\\") {
		return prefix + "/index.php/apps/files/"
	}
	return target
}

func (s *Server) handleWebRoot(w http.ResponseWriter, r *http.Request) {
	if s.webSessionFromRequest(r) != nil {
		http.Redirect(w, r, s.prefix+"/index.php/apps/files/", http.StatusSeeOther)
		return
	}
	s.handleWebLogin(w, r)
}

func (s *Server) handleWebLogin(w http.ResponseWriter, r *http.Request) {
	redirect := r.FormValue("redirect_url")
	if r.Method != http.MethodPost {
		if s.webSessionFromRequest(r) != nil {
			http.Redirect(w, r, safeRedirect(s.prefix, redirect), http.StatusSeeOther)
			return
		}
		s.renderWeb(w, http.StatusOK, "login", webPage{Title: "Log in", Redirect: redirect, Msg: r.URL.Query().Get("msg")})
		return
	}
	ai, ok := s.checkCredentials(strings.TrimSpace(r.FormValue("user")), r.FormValue("password"), false)
	if !ok {
		time.Sleep(time.Second)
		s.renderWeb(w, http.StatusUnauthorized, "login", webPage{Title: "Log in", Redirect: redirect, Err: "Wrong username or password."})
		return
	}
	if err := s.startWebSession(w, r, ai.user); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, safeRedirect(s.prefix, redirect), http.StatusSeeOther)
}

func (s *Server) handleWebLogout(w http.ResponseWriter, r *http.Request) {
	ws := s.webSessionFromRequest(r)
	if r.Method != http.MethodPost || ws == nil || !ws.csrfOK(r) {
		http.Redirect(w, r, s.prefix+"/index.php/login", http.StatusSeeOther)
		return
	}
	s.endWebSession(w, r)
	http.Redirect(w, r, s.prefix+"/index.php/login", http.StatusSeeOther)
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
		dir, _ := cleanRel(r.URL.Query().Get("dir"))
		if subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("csrf")), []byte(ws.csrf)) != 1 {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		n, err := s.webUpload(r, v, dir)
		s.redirectFiles(w, r, dir, fmt.Sprintf("%d file(s) uploaded.", n), err)
		return
	}
	dir, _ := cleanRel(r.FormValue("dir"))
	switch {
	case sub == "zip":
		p, _ := cleanRel(r.URL.Query().Get("path"))
		n, err := v.stat(p)
		if err != nil || n == nil || n.perms&permRead == 0 {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(n.name()+".zip"))
		zw := zip.NewWriter(w)
		s.zipNode(zw, n)
		zw.Close()
		return
	case r.Method == http.MethodPost:
		if !ws.csrfOK(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		msg, err := s.webFileAction(v, dir, r.FormValue("action"), r.FormValue("name"), r.FormValue("newname"))
		s.redirectFiles(w, r, dir, msg, err)
		return
	}

	n, err := v.stat(dir)
	if err != nil || n == nil || !n.fi.IsDir {
		http.Redirect(w, r, s.prefix+"/index.php/apps/files/", http.StatusSeeOther)
		return
	}
	children, err := v.list(n)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	sort.SliceStable(children, func(i, j int) bool {
		if children[i].fi.IsDir != children[j].fi.IsDir {
			return children[i].fi.IsDir
		}
		return strings.ToLower(children[i].name()) < strings.ToLower(children[j].name())
	})
	page := s.newWebPage(ws, "Files", "files")
	page.Dir = "/" + dir
	page.DirQ = url.QueryEscape("/" + dir)
	page.CanCreate = n.perms&permCreate != 0
	page.Msg = r.URL.Query().Get("msg")
	page.Err = r.URL.Query().Get("err")
	filesURL := s.prefix + "/index.php/apps/files/?dir="
	page.Crumbs = []crumb{{Name: "Files", Href: filesURL + "%2F"}}
	acc := ""
	for _, seg := range strings.Split(dir, "/") {
		if seg == "" {
			continue
		}
		acc = joinRel(acc, seg)
		page.Crumbs = append(page.Crumbs, crumb{Name: seg, Href: filesURL + url.QueryEscape("/"+acc)})
	}
	for _, c := range children {
		e := webEntry{Name: c.name(), IsDir: c.fi.IsDir, Size: c.fi.Size, Mtime: c.fi.Mtime,
			Shared: c.mountRoot, Owner: c.owner.DisplayName, SharedOut: len(v.outgoingShares(c.fi.ID)) > 0,
			CanRename: c.mountRoot || c.perms&permUpdate != 0, CanDelete: c.mountRoot || c.perms&permDelete != 0}
		if c.mount == nil {
			e.ShareHref = s.prefix + "/index.php/apps/files/share?path=" + url.QueryEscape("/"+c.vpath)
		}
		dav := s.prefix + "/remote.php/webdav/" + encodePath(c.vpath)
		if c.fi.IsDir {
			e.Size = s.dirSize(c.owner.ID, c.fi.Path)
			e.Href = filesURL + url.QueryEscape("/"+c.vpath)
			e.Download = s.prefix + "/index.php/apps/files/zip?path=" + url.QueryEscape("/"+c.vpath)
		} else {
			e.Href, e.Download = dav, dav
		}
		if s.canPreview(c.fi) {
			e.Thumb = s.prefix + "/index.php/core/preview?fileId=" + strconv.FormatInt(c.fi.ID, 10) + "&x=72&y=72&a=0"
		}
		page.Entries = append(page.Entries, e)
	}
	s.renderWeb(w, http.StatusOK, "files", page)
}

func (s *Server) redirectFiles(w http.ResponseWriter, r *http.Request, dir, msg string, err error) {
	q := "?dir=" + url.QueryEscape("/"+dir)
	if err != nil {
		q += "&err=" + url.QueryEscape(err.Error())
	} else if msg != "" {
		q += "&msg=" + url.QueryEscape(msg)
	}
	http.Redirect(w, r, s.prefix+"/index.php/apps/files/"+q, http.StatusSeeOther)
}

func (s *Server) webUpload(r *http.Request, v *view, dir string) (int, error) {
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
		vp := joinRel(dir, name)
		t, _, code, msg := s.prepareWrite(v, vp, false)
		if code != 0 {
			part.Close()
			return count, fmt.Errorf("%s: %s", name, msg)
		}
		if _, _, err := s.storeFile(t.owner, t.rel, part, uploadOpts{expected: -1}); err != nil {
			return count, fmt.Errorf("%s: upload failed", name)
		}
		part.Close()
		count++
	}
	return count, nil
}

func (s *Server) webFileAction(v *view, dir, action, name, newName string) (string, error) {
	if action == "mkdir" {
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
		return "Deleted.", s.deletePath(n.owner, n.fi.Path)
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

//go:embed webassets/*.mjs webassets/*.txt
var webAssets embed.FS

// handlePasswordsAsset serves the JavaScript of the Passwords page.
func (s *Server) handlePasswordsAsset(w http.ResponseWriter, r *http.Request, name string) {
	data, err := webAssets.ReadFile("webassets/" + path.Base(name))
	if err != nil || strings.Contains(name, "/") {
		http.NotFound(w, r)
		return
	}
	ct := "text/javascript; charset=utf-8"
	if strings.HasSuffix(name, ".txt") {
		ct = "text/plain; charset=utf-8"
	}
	etag := `"` + md5Hex(data)[:16] + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if etagMatches(r.Header.Get("If-None-Match"), strings.Trim(etag, `"`)) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Write(data)
}

const passwordsCSP = "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'self'; base-uri 'none'; object-src 'none'"

// handlePasswordsSetup stores a challenge and keychain created in the
// browser (initial setup and master password changes).
func (s *Server) handlePasswordsSetup(w http.ResponseWriter, r *http.Request) {
	ws := s.webSessionFromRequest(r)
	if ws == nil {
		pwError(w, http.StatusUnauthorized, "Please log in again.")
		return
	}
	if r.Method != http.MethodPost || subtle.ConstantTimeCompare([]byte(r.Header.Get("requesttoken")), []byte(ws.csrf)) != 1 {
		pwError(w, http.StatusForbidden, "Invalid request.")
		return
	}
	var in struct {
		Salts         []string `json:"salts"`
		Secret        string   `json:"secret"`
		Keychain      string   `json:"keychain"`
		CurrentSecret string   `json:"currentSecret"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		pwError(w, http.StatusBadRequest, "Invalid request.")
		return
	}
	if err := validateChallengeData(in.Salts, in.Secret, in.Keychain); err != nil {
		pwError(w, http.StatusBadRequest, err.Error())
		return
	}
	existing, err := s.getPWChallenge(ws.user.ID)
	if err != nil {
		pwError(w, http.StatusInternalServerError, "Internal error.")
		return
	}
	if existing != nil && subtle.ConstantTimeCompare([]byte(sha256Hex(strings.ToLower(in.CurrentSecret))), []byte(existing.Verifier)) != 1 {
		time.Sleep(time.Second)
		pwError(w, http.StatusForbidden, "The current master password is wrong.")
		return
	}
	if err := s.storeChallengeData(ws.user.ID, in.Salts, in.Secret, in.Keychain); err != nil {
		pwError(w, http.StatusInternalServerError, "Could not save.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

// handleWebPasswords serves /index.php/apps/passwords/ (the web UI, not the API).
func (s *Server) handleWebPasswords(w http.ResponseWriter, r *http.Request) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	uid := ws.user.ID
	page := s.newWebPage(ws, "Passwords", "passwords")
	w.Header().Set("Content-Security-Policy", passwordsCSP)
	if r.Method == http.MethodPost {
		if !ws.csrfOK(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		var err error
		switch r.FormValue("action") {
		case "reset":
			if r.FormValue("confirm") != "RESET" {
				err = errors.New("type RESET to confirm")
			} else if err = s.ResetPasswords(uid); err == nil {
				page.Msg = "All passwords and the encryption setup were deleted."
			}
		default:
			err = errors.New("unknown action")
		}
		if err != nil {
			page.Err = err.Error()
		}
	}
	c, _ := s.getPWChallenge(uid)
	page.Enabled = c != nil
	s.db.QueryRow(`SELECT COUNT(*) FROM pw_objects WHERE user_id=? AND type='password' AND trashed=0`, uid).Scan(&page.Count)
	s.renderWeb(w, http.StatusOK, "passwords", page)
}
