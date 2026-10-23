package server

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Share management in the web UI (/index.php/apps/files/share?path=…).
// Uses the same createShare / updateShare logic as the OCS API.

var shareTmpl = template.Must(template.Must(webTmpl.Clone()).Parse(`
{{define "share"}}{{template "top" .}}
<div class="card">
<div class="crumbs"><a href="{{.Back}}">← Back to the folder</a></div>
<h1>Share “{{.Name}}”</h1>
<div class="muted">{{if .IsDir}}Folder{{else}}File{{end}} · /{{.Path}}</div>
</div>
{{if .Received}}
<div class="card"><p>This was shared with you by <b>{{.Owner}}</b>. Resharing is not supported on this server.</p></div>
{{else}}
<div class="card"><h2>Shares</h2>
<table>
{{range .Shares}}
<tr><td class="n">
{{if .IsLink}}
<b>Public link</b>{{if .Label}} – {{.Label}}{{end}}
<div class="row" style="margin:6px 0"><input type="text" readonly value="{{.URL}}" style="flex:1"><a class="btn small light" href="{{.URL}}" target="_blank" rel="noopener">Open</a></div>
{{else}}
<b>{{.WithName}}</b> <span class="muted">({{.With}})</span>
{{end}}
<form class="row" method="post" action="{{$.Action}}" style="margin-top:6px">
<input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="path" value="/{{$.Path}}">
<input type="hidden" name="action" value="update"><input type="hidden" name="id" value="{{.ID}}">
<select name="perm">{{range .Options}}<option value="{{.Value}}" {{if .Selected}}selected{{end}}>{{.Label}}</option>{{end}}</select>
{{if .IsLink}}
<input type="password" name="password" placeholder="{{if .HasPassword}}Password set – type to change{{else}}No password{{end}}" autocomplete="new-password" style="width:200px">
{{if .HasPassword}}<label class="muted"><input type="checkbox" name="nopassword" value="1"> remove password</label>{{end}}
{{end}}
<label class="muted">Expires <input type="date" name="expire" value="{{.Expire}}"></label>
<input type="text" name="note" value="{{.Note}}" placeholder="Note" style="width:180px">
<button class="btn small light">Save</button>
</form></td>
<td class="r"><form method="post" action="{{$.Action}}"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="path" value="/{{$.Path}}"><input type="hidden" name="action" value="delete"><input type="hidden" name="id" value="{{.ID}}"><button class="btn small danger">{{if .IsLink}}Delete link{{else}}Unshare{{end}}</button></form></td></tr>
{{else}}<tr><td class="muted">Not shared yet.</td></tr>{{end}}
</table></div>

<div class="card" style="max-width:620px"><h2>Share with a user</h2>
<form method="post" class="row" action="{{.Action}}">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="path" value="/{{.Path}}"><input type="hidden" name="action" value="create-user">
<input type="text" name="user" list="gonext-users" placeholder="Username" required autocapitalize="none" style="flex:1">
<datalist id="gonext-users">{{range .Users}}<option value="{{.Username}}">{{.DisplayName}}</option>{{end}}</datalist>
<select name="perm">{{range .UserOptions}}<option value="{{.Value}}">{{.Label}}</option>{{end}}</select>
<button class="btn" type="submit">Share</button>
</form></div>

<div class="card" style="max-width:620px"><h2>Create a public link</h2>
<p class="muted">Anyone with the link can open it. Add a password or an expiry date if you like.</p>
<form method="post" class="stack" action="{{.Action}}">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="path" value="/{{.Path}}"><input type="hidden" name="action" value="create-link">
<label>Access<select name="perm" style="display:block;margin:6px 0 12px">{{range .LinkOptions}}<option value="{{.Value}}">{{.Label}}</option>{{end}}</select></label>
<label>Password (optional)<input type="password" name="password" autocomplete="new-password"></label>
<label>Expires (optional)<input type="date" name="expire" style="display:block;margin:6px 0 12px"></label>
<label>Note for recipients (optional)<input type="text" name="note"></label>
<button class="btn" type="submit">Create link</button>
</form></div>
{{end}}
{{template "bottom" .}}{{end}}
`))

type permOption struct {
	Value    int
	Label    string
	Selected bool
}

type webShareRow struct {
	ID                         int64
	IsLink, HasPassword        bool
	URL, Label, With, WithName string
	Expire, Note               string
	Options                    []permOption
}

type sharePage struct {
	webPage
	Name, Path, Back, Action, Owner string
	IsDir, Received                 bool
	Shares                          []webShareRow
	Users                           []*User
	UserOptions, LinkOptions        []permOption
}

func linkPermOptions(isDir bool) []permOption {
	if isDir {
		return []permOption{
			{Value: permRead, Label: "Read only"},
			{Value: permRead | permUpdate | permCreate | permDelete, Label: "Allow upload and editing"},
			{Value: permCreate, Label: "File drop (upload only)"},
		}
	}
	return []permOption{{Value: permRead, Label: "Read only"}, {Value: permRead | permUpdate, Label: "Can edit"}}
}

func userPermOptions(isDir bool) []permOption {
	if isDir {
		return []permOption{{Value: permRead, Label: "Can view"}, {Value: permRead | permUpdate | permCreate | permDelete, Label: "Can edit"}}
	}
	return []permOption{{Value: permRead, Label: "Can view"}, {Value: permRead | permUpdate, Label: "Can edit"}}
}

func selectPerm(opts []permOption, perms int) []permOption {
	out := append([]permOption(nil), opts...)
	best := 0
	for i, o := range out {
		if o.Value == perms {
			best = i
			break
		}
		if o.Value&perms == o.Value && o.Value > out[best].Value {
			best = i
		}
	}
	out[best].Selected = true
	return out
}

func (s *Server) handleWebShare(w http.ResponseWriter, r *http.Request) {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return
	}
	u := ws.user
	v := s.userView(u)
	vpath, _ := cleanRel(r.FormValue("path"))
	n, err := v.stat(vpath)
	if err != nil || n == nil || vpath == "" {
		http.Redirect(w, r, s.prefix+"/index.php/apps/files/", http.StatusSeeOther)
		return
	}
	page := sharePage{webPage: s.newWebPage(ws, "Share", "files"), Name: n.name(), Path: vpath, IsDir: n.fi.IsDir,
		Back:   s.prefix + "/index.php/apps/files/?dir=" + url.QueryEscape("/"+parentOf(vpath)),
		Action: s.prefix + "/index.php/apps/files/share", Received: n.mount != nil, Owner: n.owner.DisplayName}
	if parentOf(vpath) == "" {
		page.Back = s.prefix + "/index.php/apps/files/?dir=%2F"
	}
	status := http.StatusOK

	if r.Method == http.MethodPost && !page.Received {
		if !ws.csrfOK(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		msg, err := s.webShareAction(r, u, n)
		if err != nil {
			page.Err = err.Error()
			status = http.StatusBadRequest
		} else {
			page.Msg = msg
		}
	}

	if !page.Received {
		shares, _ := s.loadShares(`owner_id=? AND file_id=?`, u.ID, n.fi.ID)
		base := s.baseURL(r)
		for _, sh := range shares {
			row := webShareRow{ID: sh.ID, IsLink: sh.Type == shareTypeLink, HasPassword: sh.PasswordHash != "",
				Label: sh.Label, Note: sh.Note}
			if sh.Expiration > 0 {
				row.Expire = time.Unix(sh.Expiration, 0).UTC().Format("2006-01-02")
			}
			if row.IsLink {
				row.URL = base + s.prefix + "/index.php/s/" + sh.Token
				row.Options = selectPerm(linkPermOptions(n.fi.IsDir), sh.Perms)
			} else {
				if ru, err := s.userByID(sh.ShareWith); err == nil {
					row.With, row.WithName = ru.Username, ru.DisplayName
				}
				row.Options = selectPerm(userPermOptions(n.fi.IsDir), sh.Perms)
			}
			page.Shares = append(page.Shares, row)
		}
		users, _ := s.ListUsers()
		for _, other := range users {
			if other.ID != u.ID {
				page.Users = append(page.Users, other)
			}
		}
		page.UserOptions = userPermOptions(n.fi.IsDir)
		page.LinkOptions = linkPermOptions(n.fi.IsDir)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "same-origin")
	page.Server, page.Prefix = s.cfg.Name, s.prefix
	w.WriteHeader(status)
	if err := shareTmpl.ExecuteTemplate(w, "share", page); err != nil {
		s.log.Printf("template share: %v", err)
	}
}

func (s *Server) webShareAction(r *http.Request, u *User, n *node) (string, error) {
	perm := r.FormValue("perm")
	if _, err := strconv.Atoi(perm); err != nil {
		perm = strconv.Itoa(permRead)
	}
	shareErr := func(err error) error {
		var se *shareError
		if errors.As(err, &se) {
			return errors.New(se.msg)
		}
		return err
	}
	switch r.FormValue("action") {
	case "create-user":
		_, err := s.createShare(u, map[string]string{
			"path": "/" + n.vpath, "shareType": "0", "shareWith": strings.TrimSpace(r.FormValue("user")), "permissions": perm,
		})
		if err != nil {
			return "", shareErr(err)
		}
		return "Shared with " + strings.TrimSpace(r.FormValue("user")) + ".", nil
	case "create-link":
		_, err := s.createShare(u, map[string]string{
			"path": "/" + n.vpath, "shareType": "3", "permissions": perm, "password": r.FormValue("password"),
			"expireDate": r.FormValue("expire"), "note": r.FormValue("note"),
		})
		if err != nil {
			return "", shareErr(err)
		}
		return "Public link created.", nil
	case "update", "delete":
		id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
		sh, err := s.shareByID(id)
		if err != nil || sh == nil || sh.OwnerID != u.ID || sh.FileID != n.fi.ID {
			return "", errors.New("share not found")
		}
		if r.FormValue("action") == "delete" {
			if err := s.deleteShare(sh); err != nil {
				return "", err
			}
			return "Share removed.", nil
		}
		p := map[string]string{"permissions": perm, "expireDate": r.FormValue("expire"), "note": r.FormValue("note")}
		if sh.Type == shareTypeLink {
			if r.FormValue("nopassword") == "1" {
				p["password"] = ""
			} else if pw := r.FormValue("password"); pw != "" {
				p["password"] = pw
			}
		}
		if err := s.updateShare(u, sh, p); err != nil {
			return "", shareErr(err)
		}
		return "Share updated.", nil
	}
	return "", errors.New("unknown action")
}
