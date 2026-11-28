package server

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"path"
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
	user    *User
	csrf    string
	blocked bool // limited account outside its pages
}

func (s *Server) anyWebSession(r *http.Request) *webSession {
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
	ws := &webSession{user: u, csrf: csrf}
	if u.Limited && limitedBlocked(r) {
		ws.blocked = true
	}
	return ws
}

// webSessionFromRequest returns the web session of r, unless the account
// may not make this request (limited accounts outside their pages).
func (s *Server) webSessionFromRequest(r *http.Request) *webSession {
	if ws := s.anyWebSession(r); ws != nil && !ws.blocked {
		return ws
	}
	return nil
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
		SameSite: http.SameSiteLaxMode, Secure: s.isHTTPS(r),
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
	ws := s.anyWebSession(r)
	if ws != nil && !ws.blocked {
		return ws
	}
	if ws != nil {
		http.Redirect(w, r, s.memberHome(), http.StatusSeeOther)
		return nil
	}
	http.Redirect(w, r, s.prefix+"/index.php/login?redirect_url="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
	return nil
}

// --- templates ---

var webFuncs = template.FuncMap{
	"navlinks": navLinks,
	"size":     humanSize,
	"date":     func(t int64) string { return time.Unix(t, 0).Format("2006-01-02 15:04") },
	"initial": func(name string) string {
		for _, r := range strings.TrimSpace(name) {
			return strings.ToUpper(string(r))
		}
		return "?"
	},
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
header a.me{display:flex;align-items:center;gap:8px;opacity:.9;padding:4px 8px 4px 4px;border-radius:18px;font-weight:400}
header a.me:hover,header a.me.on{opacity:1;background:rgba(255,255,255,.15);font-weight:400}
header .me-av{width:28px;height:28px;border-radius:50%;background:rgba(255,255,255,.25);display:flex;align-items:center;justify-content:center;font-weight:600;font-size:13px}
header nav{display:flex;gap:2px;align-items:stretch;align-self:stretch}
header nav a{position:relative;display:flex;align-items:center;justify-content:center;min-width:58px;padding:0 6px;opacity:.82;font-weight:400}
header nav a.on,header nav a:hover,header nav a:focus-visible{opacity:1;font-weight:400}
header nav a.on::after{content:"";position:absolute;left:14px;right:14px;bottom:0;height:3px;border-radius:3px 3px 0 0;background:#fff}
header nav svg{width:23px;height:23px;fill:none;stroke:currentColor;stroke-width:1.8;stroke-linecap:round;stroke-linejoin:round;transition:transform .15s ease}
header nav .lbl{position:absolute;left:0;right:0;bottom:7px;text-align:center;font-size:10.5px;line-height:1;letter-spacing:.02em;opacity:0;transform:translateY(3px);transition:opacity .15s ease,transform .15s ease;pointer-events:none}
header nav a:hover svg,header nav a:focus-visible svg{transform:translateY(-6px)}
header nav a:hover .lbl,header nav a:focus-visible .lbl{opacity:1;transform:none}
@media (prefers-reduced-motion:reduce){header nav svg,header nav .lbl{transition:none}}
header form{margin:0}
header button{background:transparent;border:1px solid rgba(255,255,255,.6);color:#fff;border-radius:6px;padding:5px 10px;cursor:pointer}
main{max-width:1000px;margin:22px auto;padding:0 16px}
main.wide{max-width:1240px}
main.full{max-width:none;margin:0;padding:0}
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
.ev.inv{background:transparent;border:1px dashed var(--ec);border-left:3px dashed var(--ec)}.ev.inv::before{content:"? ";font-weight:700}
.ev.cxl,.ag-ev.cxl{text-decoration:line-through;opacity:.6}.ag-ev.inv b::before{content:"? "}
.invites h2{margin-top:0}.inv-row{display:flex;flex-wrap:wrap;gap:8px 12px;align-items:center;padding:8px 0;border-top:1px solid var(--line)}.inv-row a{color:inherit;text-decoration:none;min-width:200px}.inv-row .grow{flex:1}
.rsvp{display:flex;gap:6px;align-items:center;flex-wrap:wrap;margin:0}
.invite-box{border:1px solid var(--line);border-radius:10px;padding:10px 14px;margin:0 0 14px;background:var(--bg)}.invite-box p{margin:0 0 8px}
.notice-cxl{color:#c62828;font-weight:600}
.guests{margin:4px 0 14px}.guests ul{list-style:none;margin:6px 0 0;padding:0}.guests li{padding:3px 0}.guests .gi{display:inline-block;width:1.4em;text-align:center;font-weight:700}
.g-ACCEPTED .gi{color:#2f7d32}.g-DECLINED .gi{color:#c62828}.g-TENTATIVE .gi{color:#b26a00}.g-NEEDS-ACTION .gi{color:var(--muted)}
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
header b{white-space:nowrap;overflow:hidden;text-overflow:ellipsis;max-width:24vw;flex:none}
header nav{min-width:0;overflow-x:auto;scrollbar-width:none}header nav::-webkit-scrollbar{display:none}
header nav a{flex:none}
@media (max-width:900px){header{gap:10px}header nav a{min-width:50px}header .me-name{display:none}}
@media (max-width:640px){td.hide{display:none}header{gap:6px;padding:0 10px}header b{font-size:15px;margin-right:0}header nav a{min-width:42px;padding:0 3px}header nav .lbl{display:none}header nav svg,header nav a:hover svg{transform:none!important}header a.me{padding:3px}header button{padding:4px 8px;font-size:12px}.hide-sm{display:none}.kv{grid-template-columns:84px minmax(0,1fr)}}
@media (max-width:400px){header b{display:none}}
@media (display-mode:standalone){header nav[aria-label=Apps]{display:none}}
header nav .cnt{position:absolute;top:7px;left:calc(50% + 4px);min-width:17px;height:17px;padding:0 4px;box-sizing:border-box;border-radius:9px;background:#e53935;color:#fff;font-size:10.5px;font-weight:700;line-height:17px;text-align:center;pointer-events:none}
.vh{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0);white-space:nowrap}
</style>{{block "head" .}}{{end}}{{.Head}}</head><body>
{{if .User}}<header><b>{{.Server}}</b>
<nav aria-label="Apps">{{navlinks .Prefix .Nav .NavItems}}</nav>
<span class="sp"></span><a class="me{{if eq .Nav "account"}} on{{end}}" href="{{.Prefix}}/index.php/settings/user" title="Your account and settings"><span class="me-av" aria-hidden="true">{{initial .User.DisplayName}}</span><span class="me-name">{{.User.DisplayName}}</span></a>
<form method="post" action="{{.Prefix}}/index.php/logout"><input type="hidden" name="csrf" value="{{.CSRF}}"><button>Log out</button></form>
</header>{{end}}
<main{{if .Full}} class="full"{{else if .Wide}} class="wide"{{end}}>
{{if .Msg}}<div class="msg">{{.Msg}}</div>{{end}}
{{if .Err}}<div class="err">{{.Err}}</div>{{end}}
{{end}}
{{define "bottom"}}</main>
<script>
// Import forms (.vcf / .ics): read the file in the browser first, so a file the
// browser cannot read is reported here, then upload it with fetch.
document.querySelectorAll('form[data-import]').forEach(function (f) {
  f.addEventListener('submit', async function (e) {
    e.preventDefault();
    var input = f.querySelector('input[type=file]'), btn = f.querySelector('button'), file = input.files[0];
    var box = f.nextElementSibling && f.nextElementSibling.classList.contains('import-err') ? f.nextElementSibling : null;
    function fail(text) {
      if (!box) { box = document.createElement('div'); box.className = 'err import-err'; box.style.margin = '8px 0 0'; f.after(box); }
      box.textContent = text;
    }
    if (box) box.remove(), box = null;
    if (!file) return fail('Please choose a file.');
    var data;
    try { data = await file.arrayBuffer(); } catch (err) { return fail('The browser could not read the file (' + err.message + '). Try saving it to the device first.'); }
    if (!data.byteLength) return fail('The selected file is empty, or the browser could not read it.');
    var form = new FormData(f);
    form.set('file', new Blob([data], {type: file.type || 'application/octet-stream'}), file.name);
    var label = btn.textContent;
    btn.disabled = true; btn.textContent = 'Importing…';
    try {
      var res = await fetch(f.action, {method: 'POST', body: form, credentials: 'same-origin',
        headers: {'X-Requested-With': 'fetch', 'X-Import-Size': String(data.byteLength)}});
      var out = await res.json().catch(function () { return null; });
      if (out && out.location && !out.error) { location.href = out.location; return; }
      fail(out && out.error ? out.error : 'The import failed (HTTP ' + res.status + ').');
    } catch (err) {
      fail('The upload failed: ' + err.message);
    } finally {
      btn.disabled = false; btn.textContent = label;
    }
  });
});
</script>
</body></html>{{end}}`

var webTmpl = template.Must(template.New("web").Funcs(webFuncs).Parse(webLayout + `
{{define "page"}}{{template "top" .}}{{.Body}}{{template "bottom" .}}{{end}}
{{define "login"}}{{template "top" .}}
<div class="card" style="max-width:380px;margin:40px auto">
<h1>{{.Server}}</h1>
<p class="muted">Log in to manage your files, calendars, contacts and passwords.</p>
<form method="post" class="stack" action="{{.Prefix}}/index.php/login">
<input type="hidden" name="redirect_url" value="{{.Redirect}}">
<label>Username<input type="text" name="user" autocomplete="username webauthn" autocapitalize="none" required autofocus></label>
<label>Password<input type="password" name="password" autocomplete="current-password" required></label>
<button class="btn" type="submit">Log in</button>
</form>
<div id="passkey-login" data-endpoint="{{.Prefix}}/index.php/login/passkey" data-redirect="{{.Redirect}}" hidden>
<div class="row" style="margin:14px 0 4px;color:var(--muted);font-size:13px"><span style="flex:1;border-top:1px solid var(--line)"></span>or<span style="flex:1;border-top:1px solid var(--line)"></span></div>
<button class="btn light" type="button" style="width:100%">Log in with a passkey</button>
<p class="err" hidden style="margin-top:10px"></p></div>
<p class="muted"><a href="{{.Prefix}}/index.php/login/forgot">Forgot password?</a></p></div>
<script type="module" src="{{.Prefix}}/index.php/core/passkey.mjs"></script>
{{template "bottom" .}}{{end}}

{{define "login2fa"}}{{template "top" .}}
<div class="card" style="max-width:380px;margin:40px auto">
<h1>Two-factor authentication</h1>
<p class="muted">Enter the 6-digit code from your authenticator app, or one of your backup codes.</p>
<form method="post" class="stack" action="{{.Prefix}}/index.php/login">
<input type="hidden" name="challenge" value="{{.Challenge}}">
<label>Code<input type="text" name="code" inputmode="numeric" autocomplete="one-time-code" autocapitalize="none" required autofocus></label>
<button class="btn" type="submit">Verify</button>
</form>
<p class="muted"><a href="{{.Prefix}}/index.php/login">Cancel</a></p></div>
{{template "bottom" .}}{{end}}

{{define "pwswitch"}}{{if .BW}}<select class="pw-switch" aria-label="Switch between Passwords and Bitwarden"><option value="passwords">Passwords</option><option value="bitwarden"{{if eq .View "bitwarden"}} selected{{end}}>Bitwarden</option></select>{{else}}Passwords{{end}}{{end}}
{{define "passwords"}}{{template "top" .}}
<div id="pw-app" data-view="{{.View}}" data-csrf="{{.CSRF}}" data-api="{{.Prefix}}/index.php/apps/passwords/api/1.0/" data-setup="{{.Prefix}}/index.php/apps/passwords/setup" data-enabled="{{if .Enabled}}1{{else}}0{{end}}">
<noscript><div class="err">The Passwords page needs JavaScript: your passwords are decrypted in the browser, never on the server.</div></noscript>
<div id="pw-loading" class="card muted">Loading…</div>

<div id="pw-setup" class="pw-gate" hidden>
<div class="pw-gate-card">
<div class="pw-lockicon" aria-hidden="true"><svg viewBox="0 0 24 24"><rect x="4.5" y="10.5" width="15" height="10" rx="2.5"/><path d="M8 10.5V8a4 4 0 0 1 8 0v2.5"/></svg></div>
<h1>{{template "pwswitch" .}}</h1>
<h2 class="pw-gatetitle">Set up Passwords</h2>
<p>Your passwords are end-to-end encrypted: this page and your devices encrypt them with a <b>master password</b> before they are stored. The server never sees it. The Passwords app and the Murena backup app need this to be set up.</p>
<p class="pw-warn"><b>If you forget the master password, your passwords and device backups cannot be recovered.</b></p>
<form id="setup-form" class="stack">
<div id="pw-msg-setup" class="msg" hidden></div>
<label>Master password (8–128 characters)<input type="password" id="setup-new" autocomplete="new-password" minlength="8" maxlength="128" required></label>
<div class="pw-meter" id="setup-meter" aria-hidden="true"><i></i><i></i><i></i><i></i></div>
<label>Repeat master password<input type="password" id="setup-repeat" autocomplete="new-password" minlength="8" maxlength="128" required></label>
<button class="btn" id="setup-btn" type="submit">Enable encryption</button>
</form></div></div>

<div id="pw-unlock" class="pw-gate" hidden>
<div class="pw-gate-card">
<div class="pw-lockicon" aria-hidden="true"><svg viewBox="0 0 24 24"><rect x="4.5" y="10.5" width="15" height="10" rx="2.5"/><path d="M8 10.5V8a4 4 0 0 1 8 0v2.5"/></svg></div>
<h1>{{template "pwswitch" .}}</h1>
<h2 class="pw-gatetitle">Passwords are locked</h2>
<p class="muted" id="unlock-hint">Enter your master password to unlock.</p>
<div id="pw-msg" class="msg" hidden></div>
<form id="unlock-form" class="stack">
<label class="vh" for="unlock-pw">Master password</label>
<div class="pw-pwfield"><input type="password" id="unlock-pw" placeholder="Master password" autocomplete="current-password" required autofocus>
<button type="button" class="pw-eye" id="unlock-eye" title="Show password" aria-label="Show password"></button></div>
<button class="btn" id="unlock-btn" type="submit">Unlock</button>
</form></div></div>

<div id="pw-vault" hidden>
<div class="pw-shell" id="pw-shell">
<aside class="pw-side">
<div class="pw-brand"><span class="pw-brand-ic" aria-hidden="true"><svg viewBox="0 0 24 24"><rect x="4.5" y="10.5" width="15" height="10" rx="2.5"/><path d="M8 10.5V8a4 4 0 0 1 8 0v2.5"/></svg></span>{{template "pwswitch" .}}</div>
<nav id="pw-nav" aria-label="Categories"></nav>
<div class="pw-side-foot">
<button class="pw-navbtn" id="pw-import-open" type="button"><span class="ic" data-ic="import"></span>Import…</button>
<button class="pw-navbtn" id="pw-export-open" type="button" title="Download all passwords as an unencrypted CSV file"><span class="ic" data-ic="export"></span>Export…</button>
<button class="pw-navbtn" id="pw-settings-open" type="button"><span class="ic" data-ic="gear"></span>Settings</button>
<button class="pw-navbtn" id="pw-lock" type="button"><span class="ic" data-ic="lock"></span>Lock</button>
</div>
</aside>
<section class="pw-listcol" id="pw-listcol">
<div class="pw-listhead">
<div class="pw-search"><span class="ic" data-ic="search"></span><input type="search" id="pw-search" placeholder="Search  ( / )" autocomplete="off" aria-label="Search"></div>
<button class="pw-add" id="pw-add" type="button" title="New password (n)" aria-label="New password"></button>
</div>
<div id="pw-msg-vault" class="msg" hidden></div>
<div class="pw-listtitle"><b id="pw-title">All items</b><span id="pw-count"></span></div>
<div id="pw-list" class="pw-items" role="listbox" aria-label="Passwords"></div>
</section>
<section class="pw-detail" id="pw-detail">
<div id="pw-view"></div>
<div id="pw-editor" hidden>
<form id="ed-form" class="pw-form" autocomplete="off">
<input type="hidden" id="ed-id">
<div class="pw-formhead"><button type="button" class="pw-back" id="ed-back" aria-label="Back"></button><h2 id="ed-title">New password</h2>
<span class="sp"></span><button class="btn light" id="ed-cancel" type="button">Cancel</button><button class="btn" id="ed-save" type="submit">Save</button></div>
<label class="pw-f">Name<input type="text" id="ed-label" required placeholder="e.g. GitHub"></label>
<label class="pw-f">Username<input type="text" id="ed-username" autocomplete="off" autocapitalize="none" spellcheck="false"></label>
<div class="pw-f"><label for="ed-password">Password</label>
<div class="pw-pwfield"><input type="password" id="ed-password" autocomplete="new-password" spellcheck="false">
<button type="button" class="pw-eye" id="ed-showpw" title="Show password" aria-label="Show password"></button>
<button type="button" class="pw-gen" id="ed-generate" title="Generate a password">Generate</button></div>
<div class="pw-meter" id="ed-meter" aria-hidden="true"><i></i><i></i><i></i><i></i></div>
<div class="pw-genbox" id="ed-genbox" hidden>
<div class="pw-genrow"><span id="gen-preview" class="pw-genpw"></span><button type="button" class="btn small light" id="gen-refresh" aria-label="Another one">↻</button></div>
<label class="pw-genopt">Length <b id="gen-len-v">20</b><input type="range" id="gen-len" min="8" max="64" value="20"></label>
<div class="pw-genopts"><label><input type="checkbox" id="gen-upper" checked> A–Z</label><label><input type="checkbox" id="gen-digits" checked> 0–9</label><label><input type="checkbox" id="gen-symbols" checked> !@#</label></div>
<div class="row"><button type="button" class="btn small" id="gen-use">Use this password</button><button type="button" class="btn small light" id="gen-close">Close</button></div>
</div></div>
<label class="pw-f">Website<input type="text" id="ed-url" placeholder="https://" autocapitalize="none" spellcheck="false"></label>
<label class="pw-f">Notes<textarea id="ed-notes" rows="4"></textarea></label>
<label class="pw-f">Folder<select id="ed-folder"></select></label>
<label class="pw-check"><input type="checkbox" id="ed-favorite"> Add to favorites</label>
</form></div>
<div id="pw-empty" class="pw-emptydetail" hidden><div><span class="ic big" data-ic="lock"></span><p>Select an item to see its details.</p></div></div>
</section>
</div>

<dialog id="pw-import" class="pw-dialog" aria-labelledby="im-title">
<form method="dialog" class="pw-dhead"><h2 id="im-title">Import passwords</h2><button class="pw-x" aria-label="Close"></button></form>
<div id="im-step1">
<p>Choose the CSV file you exported from your old password manager. It is read in this browser and encrypted here before anything is sent to the server.</p>
<label class="pw-drop" id="im-drop" for="im-file"><span class="ic big" data-ic="import"></span><b>Choose a CSV file</b><span class="muted">or drop it here</span>
<input type="file" id="im-file" accept=".csv,text/csv,text/plain" hidden></label>
<p class="muted">Works with exports from 1Password, Bitwarden, LastPass, Dashlane, KeePass(XC), Proton Pass, Apple Passwords, Chrome, Edge, Brave and Firefox, and with most other CSV files that have columns like name, url, username and password.</p>
</div>
<div id="im-step2" hidden>
<div class="pw-sumline"><span class="ic" data-ic="file"></span><div><b id="im-file-name"></b><div class="muted" id="im-format"></div></div><button type="button" class="btn small light" id="im-other">Other file</button></div>
<div class="pw-stats" id="im-stats"></div>
<div class="pw-opts">
<label class="pw-check"><input type="checkbox" id="im-folders" checked> Create folders from the file</label>
<label class="pw-check"><input type="checkbox" id="im-dupes" checked> Skip passwords that are already here</label>
<label class="pw-f inline">Put everything without a folder into <select id="im-folder"></select></label>
</div>
<div class="pw-preview"><table><thead><tr><th>Name</th><th>User name</th><th class="hide">Website</th><th class="hide">Folder</th></tr></thead><tbody id="im-preview"></tbody></table></div>
<div class="pw-progress" id="im-progress" hidden><div><i id="im-bar"></i></div><span id="im-progress-text"></span></div>
<div class="pw-dfoot"><span class="muted" id="im-warn">The CSV file contains your passwords unencrypted. Delete it when you are done.</span><span class="sp"></span>
<button type="button" class="btn light" id="im-cancel">Cancel</button><button type="button" class="btn" id="im-go">Import</button></div>
</div>
<div id="im-step3" hidden>
<div class="pw-done"><span class="ic big ok" data-ic="check"></span><h3 id="im-done-title"></h3><p id="im-done-text" class="muted"></p>
<p class="pw-warn">Now delete the CSV file (and empty the trash), and remove the export from the old password manager’s downloads.</p>
<button type="button" class="btn" id="im-close">Done</button></div>
</div>
</dialog>

<dialog id="pw-export" class="pw-dialog" aria-labelledby="ex-title">
<form method="dialog" class="pw-dhead"><h2 id="ex-title">Export passwords</h2><button class="pw-x" aria-label="Close"></button></form>
<p>Creates a CSV file with all your passwords <b>unencrypted</b>. Anyone who gets the file can read them. Delete it as soon as you no longer need it.</p>
<div class="pw-dfoot"><span class="sp"></span><button type="button" class="btn light" id="ex-cancel">Cancel</button><button type="button" class="btn danger" id="ex-go">Download CSV</button></div>
</dialog>

<div class="pw-toast" id="pw-toast" role="status" aria-live="polite" hidden></div>

<dialog id="pw-settings" class="pw-dialog" aria-labelledby="st-title">
<form method="dialog" class="pw-dhead"><h2 id="st-title">Settings</h2><button class="pw-x" aria-label="Close"></button></form>
<p class="muted">This vault is used by the Nextcloud Passwords app and for Murena device backups.</p>
<details id="cm-details"><summary>Change master password</summary>
<form id="cm-form" class="stack" style="margin-top:12px;max-width:420px">
<label>Current master password<input type="password" id="cm-old" autocomplete="current-password" required></label>
<label>New master password<input type="password" id="cm-new" autocomplete="new-password" minlength="8" maxlength="128" required></label>
<label>Repeat new master password<input type="password" id="cm-repeat" autocomplete="new-password" minlength="8" maxlength="128" required></label>
<button class="btn" id="cm-btn" type="submit">Change</button>
</form></details>
{{if .Enabled}}<details style="margin-top:14px"><summary>Reset Passwords</summary>
<p class="muted">Deletes all stored passwords, folders and the encryption setup, including the Murena backup key. Existing device backups can no longer be restored afterwards. Use this if you forgot the master password.</p>
<form id="reset-form" method="post" class="stack" action="{{.Prefix}}/index.php/apps/passwords/">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="reset">
<label>Type RESET to confirm<input type="text" name="confirm" required></label>
<button class="btn danger" type="submit">Delete everything</button></form></details>{{end}}
</dialog>
</div>
{{with .BW}}<div id="pw-bitwarden" class="card" style="max-width:620px" hidden>
<h1 class="pw-bwhead">{{template "pwswitch" $}}</h1>
<p>Use the official Bitwarden apps (Android, iOS, browser extensions, desktop) with this server. They encrypt your passwords on the device with a <b>master password</b>; the server never sees it.</p>
{{if .Vault}}
<p>Your vault is set up for <b>{{.Email}}</b> ({{.Items}} items).</p>
<p class="muted">To add a device: in the Bitwarden app choose <b>Self-hosted</b> (on the login screen, where it says “Logging in on”), enter the server URL <code>{{.URL}}</code>, then log in with <b>{{.Email}}</b> and your master password.</p>
<h2 style="margin-top:16px">Devices</h2>
{{if .Devices}}<table><tbody>{{range .Devices}}<tr><td class="n">{{.Name}}</td><td class="r">last used {{date .LastSeen}}</td>
<td class="r"><form method="post" style="margin:0"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="bw-revoke"><input type="hidden" name="device" value="{{.Identifier}}"><button class="btn small light" type="submit">Log out</button></form></td></tr>{{end}}</tbody></table>
{{else}}<p class="muted">No device is logged in.</p>{{end}}
<details style="margin-top:14px"><summary>Reset Bitwarden vault</summary>
<p class="muted">Deletes all items and folders in the Bitwarden vault and logs out every device. Use this if you forgot the master password. The Passwords vault is not affected.</p>
<form method="post" class="stack"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="bw-reset">
<label>Type RESET to confirm<input type="text" name="confirm" required></label>
<button class="btn danger" type="submit">Delete Bitwarden vault</button></form></details>
{{else if not .Email}}
<p>Bitwarden uses your email address as login name. <a href="{{$.Prefix}}/index.php/settings/user">Set an email address</a> in your account first.</p>
{{else if .Open}}
<div class="msg">Registration is open for <b>{{.Email}}</b> until {{.Until}}.</div>
<ol style="line-height:1.6">
<li>Install Bitwarden and open it. On the first screen, choose <b>Self-hosted</b> (“Logging in on” / region selector).</li>
<li>Enter the server URL <code>{{.URL}}</code> and save.</li>
<li>Choose <b>Create account</b> and use the email address <b>{{.Email}}</b>.</li>
<li>Pick a strong master password. <b>If you forget it, your Bitwarden vault cannot be recovered.</b></li>
</ol>
{{else}}
<p>Your login will be <b>{{.Email}}</b>. Click the button, then create the account in a Bitwarden app within 15 minutes.</p>
<form method="post"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="bw-enable">
<button class="btn" type="submit">Enable Bitwarden</button></form>
{{end}}
</div>{{end}}
</div>
<script type="module" src="{{.Prefix}}/index.php/apps/passwords/js/passwords.mjs"></script>
{{template "bottom" .}}{{end}}
`))

type webPage struct {
	Title, Server, Prefix, Nav, Msg, Err, CSRF, Redirect string
	Challenge                                            string
	User                                                 *User
	Wide, Full                                           bool
	NavItems                                             []NavItem
	Head, Body                                           template.HTML // module pages
	noReferrer                                           bool
	// passwords
	Enabled bool
	Count   int
	BW      *bwPage
	View    string // "bitwarden" opens that panel
}

type bwPage struct {
	Vault, Open       bool
	Email, URL, Until string
	Items             int
	Devices           []bwDevice
}

func (s *Server) renderWeb(w http.ResponseWriter, status int, name string, p webPage) {
	p.Server = s.name()
	p.Prefix = s.prefix
	p.NavItems = s.navFor(p.User)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "same-origin")
	if p.noReferrer {
		w.Header().Set("Referrer-Policy", "no-referrer")
	}
	w.WriteHeader(status)
	if err := webTmpl.ExecuteTemplate(w, name, p); err != nil {
		s.log.Printf("template %s: %v", name, err)
	}
}

func (s *Server) newWebPage(ws *webSession, title, nav string) webPage {
	return webPage{Title: title, Nav: nav, User: ws.user, CSRF: ws.csrf, NavItems: s.navFor(ws.user)}
}

// --- handlers ---

func safeRedirect(prefix, target string) string {
	if target == "" || !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") || strings.Contains(target, "\\") {
		return prefix + "/index.php/apps/files/"
	}
	return target
}

func (s *Server) handleWebRoot(w http.ResponseWriter, r *http.Request) {
	if !s.hasUsers() {
		http.Redirect(w, r, s.prefix+"/index.php/setup", http.StatusSeeOther)
		return
	}
	if ws := s.webSessionFromRequest(r); ws != nil {
		home := s.prefix + "/index.php/apps/files/"
		if ws.user.Limited {
			home = s.memberHome()
		}
		http.Redirect(w, r, home, http.StatusSeeOther)
		return
	}
	s.handleWebLogin(w, r)
}

func (s *Server) handleWebLogin(w http.ResponseWriter, r *http.Request) {
	redirect := r.FormValue("redirect_url")
	if r.Method != http.MethodPost {
		if !s.hasUsers() {
			http.Redirect(w, r, s.prefix+"/index.php/setup", http.StatusSeeOther)
			return
		}
		if s.webSessionFromRequest(r) != nil {
			http.Redirect(w, r, safeRedirect(s.prefix, redirect), http.StatusSeeOther)
			return
		}
		// After a passkey that did not verify the user: the code is asked.
		if ch := r.URL.Query().Get("challenge"); ch != "" {
			if p := s.logins.get(ch, "web"); p != nil && p.needCode {
				s.renderWeb(w, http.StatusOK, "login2fa", webPage{Title: "Log in", Challenge: ch})
				return
			}
		}
		s.renderWeb(w, http.StatusOK, "login", webPage{Title: "Log in", Redirect: redirect, Msg: r.URL.Query().Get("msg")})
		return
	}
	var u *User
	if ch := r.FormValue("challenge"); ch != "" {
		p, user, err := s.verifyPendingCode(r, ch, "web", r.FormValue("code"))
		if err != nil {
			status, msg := loginError(err)
			if p == nil {
				s.renderWeb(w, status, "login", webPage{Title: "Log in", Err: msg})
			} else {
				s.renderWeb(w, status, "login2fa", webPage{Title: "Log in", Challenge: ch, Err: msg})
			}
			return
		}
		s.logins.remove(ch)
		u, redirect = user, p.redirect
	} else {
		ai, err := s.checkCredentials(r, strings.TrimSpace(r.FormValue("user")), r.FormValue("password"), false)
		if err != nil {
			status, msg := loginError(err)
			s.renderWeb(w, status, "login", webPage{Title: "Log in", Redirect: redirect, Err: msg})
			return
		}
		if s.totpEnabled(ai.user.ID) {
			ch := s.logins.add(&pendingLogin{userID: ai.user.ID, kind: "web", redirect: redirect, needCode: true})
			s.renderWeb(w, http.StatusOK, "login2fa", webPage{Title: "Log in", Challenge: ch})
			return
		}
		u = ai.user
	}
	if err := s.startWebSession(w, r, u); err != nil {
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

//go:embed webassets/*.mjs webassets/*.css webassets/*.txt
var webAssets embed.FS

// handleWebAsset serves the JavaScript of the Passwords and Files pages.
func (s *Server) handleWebAsset(w http.ResponseWriter, r *http.Request, name string) {
	data, err := webAssets.ReadFile("webassets/" + path.Base(name))
	if err != nil || strings.Contains(name, "/") {
		http.NotFound(w, r)
		return
	}
	ct := "text/javascript; charset=utf-8"
	if strings.HasSuffix(name, ".txt") {
		ct = "text/plain; charset=utf-8"
	} else if strings.HasSuffix(name, ".css") {
		ct = "text/css; charset=utf-8"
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
	if existing != nil {
		att, err := s.beginAttempt(r, acctKey("pwmaster", ws.user.Username))
		if err != nil {
			pwError(w, http.StatusTooManyRequests, "Too many failed attempts. Please try again later.")
			return
		}
		if subtle.ConstantTimeCompare([]byte(sha256Hex(strings.ToLower(in.CurrentSecret))), []byte(existing.Verifier)) != 1 {
			pwError(w, http.StatusForbidden, "The current master password is wrong.")
			return
		}
		att.done(true)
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
		case "bw-enable":
			page.View = "bitwarden"
			if _, err = s.EnableBitwardenSignup(ws.user); err == nil {
				page.Msg = "Bitwarden registration is open for 15 minutes."
			}
		case "bw-revoke":
			page.View = "bitwarden"
			if err = s.RevokeBitwardenDevice(uid, r.FormValue("device")); err == nil {
				page.Msg = "The device was logged out."
			}
		case "bw-reset":
			page.View = "bitwarden"
			if r.FormValue("confirm") != "RESET" {
				err = errors.New("type RESET to confirm")
			} else if err = s.ResetBitwarden(uid); err == nil {
				page.Msg = "The Bitwarden vault was deleted."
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
	page.Wide = true
	page.Head = template.HTML(`<link rel="stylesheet" href="` + s.prefix + `/index.php/apps/passwords/js/passwords.css">`)
	s.db.QueryRow(`SELECT COUNT(*) FROM pw_objects WHERE user_id=? AND type='password' AND trashed=0`, uid).Scan(&page.Count)
	page.BW = s.bwPageData(r, ws.user)
	s.renderWeb(w, http.StatusOK, "passwords", page)
}
