package server

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The administration (/index.php/settings/admin): users, groups, settings
// sections (core and modules), modules and restarts. Only members of the
// admin group get in. The first account is created on /index.php/setup.

type adminLink struct {
	ID, Title string
}

type settingView struct {
	Name, Label, Help, Type, Value, Placeholder string
	Locked, Restart, HasValue                   bool
}

type adminUserRow struct {
	*User
	Groups      []string
	Used        int64
	Admin, TOTP bool
}

type adminPage struct {
	webPage
	Tab        string
	Links      []adminLink
	Pending    []string
	CanRestart bool

	// overview
	Version, DataDir    string
	DiskFree, DiskTotal int64
	UserCount, Admins   int
	Restarting          bool
	MailOK, BaseURLSet  bool
	CertProblem         string
	BackupProblem       string
	SetupName, SetupURL string // setup page

	// settings section
	Section *SettingsSection
	Fields  []settingView
	Extra   template.HTML

	// users and groups
	Users       []adminUserRow
	Edit        *adminUserRow
	Groups      []Group
	Group       *Group
	Members     []*User
	NonMembers  []*User
	Link        string // a new password link
	Devices     int
	Self        bool
	QuotaText   string
	CanEmail    bool
	Modules     []ModuleState
	ModuleState map[string]bool   // stored (next start)
	ModuleLinks map[string]string // module id → its settings page
}

// requireAdmin returns the session of an administrator, or answers.
func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) *webSession {
	ws := s.requireWebSession(w, r)
	if ws == nil {
		return nil
	}
	if !s.IsAdmin(ws.user) {
		p := s.newWebPage(ws, "Administration", "admin")
		p.Err = "Only administrators can open this page."
		s.renderWeb(w, http.StatusForbidden, "page", p)
		return nil
	}
	return ws
}

func (s *Server) adminURL(p string) string {
	if p == "" {
		return s.prefix + "/index.php/settings/admin"
	}
	return s.prefix + "/index.php/settings/admin/" + p
}

func (s *Server) newAdminPage(ws *webSession, tab, title string) adminPage {
	p := adminPage{webPage: s.newWebPage(ws, title, "admin"), Tab: tab, CanRestart: s.cfg.CanRestart}
	p.Wide = true
	p.Links = []adminLink{{"", "Overview"}, {"users", "Users"}, {"groups", "Groups"}}
	for _, sec := range s.settingsSections() {
		p.Links = append(p.Links, adminLink{sec.ID, sec.Title})
	}
	p.Links = append(p.Links, adminLink{"modules", "Apps"})
	p.Pending = s.restartPending()
	return p
}

func (s *Server) renderAdmin(w http.ResponseWriter, status int, name string, p adminPage) {
	p.Server = s.name()
	p.Prefix = s.prefix
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	if err := adminTmpl.ExecuteTemplate(w, name, p); err != nil {
		s.log.Printf("template %s: %v", name, err)
	}
}

func errText(err error) string {
	if errors.Is(err, errThrottled) {
		return "Too many attempts; please wait a while."
	}
	t := err.Error()
	return strings.ToUpper(t[:1]) + t[1:] + map[bool]string{true: "", false: "."}[strings.HasSuffix(t, ".")]
}

// redirectMsg sends the browser back to an admin page with a message
// (post/redirect/get, so reloading does not repeat the action).
func (s *Server) redirectMsg(w http.ResponseWriter, r *http.Request, p, msg string) {
	target := s.adminURL(p)
	if msg != "" {
		target += "?msg=" + url.QueryEscape(msg)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handleAdmin(w http.ResponseWriter, r *http.Request, sub string) {
	ws := s.requireAdmin(w, r)
	if ws == nil {
		return
	}
	if r.Method == http.MethodPost && !ws.csrfOK(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	first, rest, _ := strings.Cut(sub, "/")
	switch {
	case sub == "":
		s.adminOverview(w, r, ws)
	case sub == "stats":
		s.adminStats(w, r)
	case sub == "restart":
		s.adminRestart(w, r, ws)
	case first == "users" && rest == "":
		s.adminUsers(w, r, ws)
	case first == "users":
		s.adminUser(w, r, ws, rest)
	case first == "groups":
		s.adminGroups(w, r, ws, rest)
	case sub == "modules":
		s.adminModules(w, r, ws)
	default:
		if sec := s.sectionByID(sub); sec != nil {
			s.adminSection(w, r, ws, sec)
			return
		}
		http.NotFound(w, r)
	}
}

// --- overview and restart ---

func (s *Server) adminOverview(w http.ResponseWriter, r *http.Request, ws *webSession) {
	p := s.newAdminPage(ws, "", "Administration")
	p.Msg = r.URL.Query().Get("msg")
	p.Version, p.DataDir = s.cfg.Version, s.cfg.DataDir
	if p.Version == "" {
		p.Version = "dev"
	}
	p.DiskFree, p.DiskTotal = diskSpace(s.cfg.DataDir)
	s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&p.UserCount)
	p.Admins = s.adminCount()
	p.MailOK = s.smtp().enabled()
	p.BaseURLSet = s.configuredBaseURL() != ""
	if s.certs != nil {
		p.CertProblem = s.certs.problem()
	}
	p.BackupProblem = s.backupProblem(time.Now())
	s.renderAdmin(w, http.StatusOK, "adm-overview", p)
}

func (s *Server) adminRestart(w http.ResponseWriter, r *http.Request, ws *webSession) {
	if r.Method != http.MethodPost || !s.cfg.CanRestart {
		http.Redirect(w, r, s.adminURL(""), http.StatusSeeOther)
		return
	}
	p := s.newAdminPage(ws, "", "Restarting")
	p.Restarting = true
	s.renderAdmin(w, http.StatusOK, "adm-restarting", p)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func() {
		time.Sleep(300 * time.Millisecond) // let the page reach the browser
		s.requestRestart()
	}()
}

// --- settings sections ---

func (s *Server) settingViews(sec *SettingsSection) []settingView {
	var out []settingView
	for _, f := range sec.Fields {
		full := sec.ID + "." + f.Key
		v := settingView{Name: f.Key, Label: f.Label, Help: f.Help, Type: f.Type, Placeholder: f.Placeholder,
			Locked: s.settingOverridden(full), Restart: f.Restart}
		val := s.Setting(full)
		if f.Type == SettingPassword {
			v.HasValue = val != ""
		} else {
			v.Value = val
		}
		if f.Type == SettingList {
			v.Value = strings.Join(SplitList(val), "\n")
		}
		out = append(out, v)
	}
	return out
}

func (s *Server) adminSection(w http.ResponseWriter, r *http.Request, ws *webSession, sec *SettingsSection) {
	p := s.newAdminPage(ws, sec.ID, sec.Title)
	p.Section = sec
	p.Msg = r.URL.Query().Get("msg")
	sess := &Session{User: ws.user, CSRF: ws.csrf, ws: ws}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		action := r.FormValue("action")
		var msg string
		var err error
		if action == "save" {
			msg, err = s.saveSection(r, sec)
		} else if sec.Action != nil {
			msg, err = sec.Action(r, sess, action)
		} else {
			err = errors.New("unknown action")
		}
		if err == nil {
			s.redirectMsg(w, r, sec.ID, msg)
			return
		}
		p.Err, status = errText(err), http.StatusBadRequest
	}
	p.Pending = s.restartPending()
	p.Fields = s.settingViews(sec)
	if sec.Extra != nil {
		p.Extra = sec.Extra(r, sess)
	}
	s.renderAdmin(w, status, "adm-section", p)
}

// saveSection validates all fields first and stores them only when all
// are valid.
func (s *Server) saveSection(r *http.Request, sec *SettingsSection) (string, error) {
	type change struct{ full, value string }
	var changes []change
	var errs []string
	for i := range sec.Fields {
		f := &sec.Fields[i]
		full := sec.ID + "." + f.Key
		if s.settingOverridden(full) {
			continue
		}
		in := r.FormValue("f_" + f.Key)
		switch f.Type {
		case SettingPassword:
			if r.FormValue("clear_"+f.Key) != "" {
				in = ""
			} else if in == "" {
				continue // keep
			}
		case SettingBool:
			if in != "1" {
				in = "0"
			}
		}
		v, err := normalizeSetting(f, in)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if v != s.Setting(full) {
			changes = append(changes, change{full, v})
		}
	}
	if len(errs) > 0 {
		return "", errors.New(strings.Join(errs, "; "))
	}
	for _, c := range changes {
		if err := s.SetSetting(c.full, c.value); err != nil {
			return "", err
		}
	}
	if len(changes) == 0 {
		return "Nothing changed.", nil
	}
	return "Saved.", nil
}

// --- users ---

func (s *Server) userRow(u *User) adminUserRow {
	return adminUserRow{User: u, Groups: s.UserGroups(u), Used: s.usedBytes(u.ID), Admin: s.IsAdmin(u), TOTP: s.totpEnabled(u.ID)}
}

// linkBase is the address put in front of links shown or emailed.
func (s *Server) linkBase(r *http.Request) string {
	if b := s.configuredBaseURL(); b != "" {
		return b
	}
	return s.baseURL(r) + s.prefix
}

// passwordLink creates a link to set the password (valid 7 days) and
// emails it when wanted; it returns the link.
func (s *Server) passwordLink(r *http.Request, u *User, email, welcome bool) (string, bool, error) {
	token, err := s.createResetToken(u, resetLinkTTLAdmin)
	if err != nil {
		return "", false, err
	}
	link := s.linkBase(r) + "/index.php/login/reset/" + token
	if !email || u.Email == "" || !s.smtp().enabled() || s.configuredBaseURL() == "" {
		return link, false, nil
	}
	subject, body := s.name()+": set your password", fmt.Sprintf("Hello %s,\n\nan administrator created a link for you to set the password of your account %q on %s.\n\nOpen this link to choose a password (valid for 7 days):\n%s\n",
		u.DisplayName, u.Username, s.name(), link)
	if welcome {
		subject = "Welcome to " + s.name()
		body = fmt.Sprintf("Hello %s,\n\nan account was created for you on %s. Your user name is %s.\n\nOpen this link to choose your password (valid for 7 days):\n%s\n\nAfterwards you can log in at %s/\n",
			u.DisplayName, s.name(), u.Username, link, s.configuredBaseURL())
	}
	if err := s.sendMail(u.Email, subject, body); err != nil {
		return link, false, fmt.Errorf("the email could not be sent (%v); give the user this link instead: %s", err, link)
	}
	return link, true, nil
}

func validEmail(email string) error {
	if email != "" && (!strings.Contains(email, "@") || strings.ContainsAny(email, " \r\n<>,")) {
		return errors.New("this is not a valid email address")
	}
	return nil
}

func (s *Server) adminUsers(w http.ResponseWriter, r *http.Request, ws *webSession) {
	p := s.newAdminPage(ws, "users", "Users")
	p.Msg = r.URL.Query().Get("msg")
	p.CanEmail = s.smtp().enabled() && s.configuredBaseURL() != ""
	status := http.StatusOK
	if r.Method == http.MethodPost && r.FormValue("action") == "create" {
		name := strings.TrimSpace(r.FormValue("username"))
		display := strings.TrimSpace(r.FormValue("display"))
		email := strings.TrimSpace(r.FormValue("email"))
		pw := r.FormValue("password")
		err := validEmail(email)
		if err == nil && pw != "" {
			err = validLoginPassword(pw)
		}
		var u *User
		if err == nil {
			setPW := pw
			if setPW == "" {
				setPW = randHex(24) // unusable until set with the link
			}
			u, err = s.CreateUser(name, setPW, display, email)
		}
		if err == nil {
			for _, g := range r.Form["group"] {
				if err = s.AddToGroup(g, u.Username); err != nil {
					break
				}
			}
		}
		if err == nil {
			if q := strings.TrimSpace(r.FormValue("quota")); q != "" {
				if n, qerr := ParseSize(q); qerr == nil {
					if n < 0 {
						n = -3
					}
					s.UpdateUser(u.Username, "", "", &n)
				}
			}
		}
		if err == nil {
			msg := "The account " + u.Username + " was created."
			if pw == "" {
				link, sent, lerr := s.passwordLink(r, u, r.FormValue("send") != "", true)
				switch {
				case lerr != nil:
					err = lerr
				case sent:
					msg += " A welcome email with a link to set the password went to " + u.Email + "."
				default:
					p.Link = link
				}
			}
			if err == nil && p.Link == "" {
				s.redirectMsg(w, r, "users", msg)
				return
			}
			p.Msg = msg
		}
		if err != nil {
			p.Err, status = errText(err), http.StatusBadRequest
		}
	}
	users, _ := s.ListUsers()
	for _, u := range users {
		p.Users = append(p.Users, s.userRow(u))
	}
	p.Groups, _ = s.Groups()
	s.renderAdmin(w, status, "adm-users", p)
}

func (s *Server) adminUser(w http.ResponseWriter, r *http.Request, ws *webSession, name string) {
	u, err := s.UserByName(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	p := s.newAdminPage(ws, "users", u.DisplayName)
	p.Msg = r.URL.Query().Get("msg")
	p.Self = u.ID == ws.user.ID
	p.CanEmail = s.smtp().enabled() && s.configuredBaseURL() != "" && u.Email != ""
	here := "users/" + url.PathEscape(u.Username)
	status := http.StatusOK
	if r.Method == http.MethodPost {
		var msg string
		var err error
		switch r.FormValue("action") {
		case "profile":
			display := strings.TrimSpace(r.FormValue("display"))
			email := strings.TrimSpace(r.FormValue("email"))
			quota := int64(-3)
			if display == "" {
				err = errors.New("the display name must not be empty")
			} else if err = validEmail(email); err == nil && !u.Limited {
				q := strings.TrimSpace(r.FormValue("quota"))
				if q != "" {
					if quota, err = ParseSize(q); err == nil && quota < 0 {
						quota = -3
					}
				}
			}
			if err == nil {
				if u.Limited {
					quota = u.Quota
				}
				if _, err = s.db.Exec(`UPDATE users SET display_name=?, email=?, quota=? WHERE id=?`, display, email, quota, u.ID); err == nil {
					s.clearAuthCache()
					msg = "Saved."
				}
			}
		case "groups":
			want := map[string]bool{}
			for _, g := range r.Form["group"] {
				want[strings.ToLower(g)] = true
			}
			have := map[string]bool{}
			for _, g := range s.UserGroups(u) {
				have[strings.ToLower(g)] = true
			}
			groups, _ := s.Groups()
			for _, g := range groups {
				k := strings.ToLower(g.Name)
				if want[k] && !have[k] {
					err = s.AddToGroup(g.Name, u.Username)
				} else if !want[k] && have[k] {
					if p.Self && k == AdminGroup {
						err = errors.New("you cannot remove your own administrator rights; ask another administrator")
					} else {
						err = s.RemoveFromGroup(g.Name, u.Username)
					}
				}
				if err != nil {
					break
				}
			}
			if err == nil {
				msg = "Groups saved."
			}
		case "password":
			pw := r.FormValue("password")
			if err = validLoginPassword(pw); err == nil {
				if err = s.SetPassword(u.Username, pw); err == nil {
					s.db.Exec(`DELETE FROM web_sessions WHERE user_id=? AND user_id != ?`, u.ID, ws.user.ID)
					msg = "The password was set."
				}
			}
		case "link":
			var sent bool
			p.Link, sent, err = s.passwordLink(r, u, r.FormValue("send") != "", false)
			if err == nil && sent {
				msg, p.Link = "A link to set the password went to "+u.Email+".", ""
			}
		case "2fa-off":
			if err = s.DisableTOTP(u.Username); err == nil {
				msg = "Two-factor authentication is off for " + u.Username + "."
			}
		case "logout":
			keep := ""
			if p.Self {
				if c := sessionCookie(r); c != nil {
					keep = c.Value
				}
			}
			s.logoutEverywhere(u.ID, keep)
			msg = "All devices and browsers of " + u.Username + " were logged out."
		case "promote":
			if err = s.PromoteUser(u.Username); err == nil {
				msg = u.Username + " now has a full account with files, calendar and contacts."
			}
		case "delete":
			if p.Self {
				err = errors.New("you cannot delete your own account here")
			} else if r.FormValue("confirm") != u.Username {
				err = errors.New("type the user name to confirm")
			} else if err = s.DeleteUser(u.Username, r.FormValue("purge") != ""); err == nil {
				s.redirectMsg(w, r, "users", "The account "+u.Username+" was deleted.")
				return
			}
		default:
			err = errors.New("unknown action")
		}
		if err == nil && p.Link == "" {
			s.redirectMsg(w, r, here, msg)
			return
		}
		if err != nil {
			p.Err, status = errText(err), http.StatusBadRequest
		}
		u, _ = s.UserByName(u.Username)
	}
	row := s.userRow(u)
	p.Edit = &row
	p.Groups, _ = s.Groups()
	p.QuotaText = ""
	if u.Quota >= 0 {
		p.QuotaText = humanSize(u.Quota)
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM app_passwords WHERE user_id=?`, u.ID).Scan(&p.Devices)
	s.renderAdmin(w, status, "adm-user", p)
}

// --- groups ---

func (s *Server) adminGroups(w http.ResponseWriter, r *http.Request, ws *webSession, name string) {
	p := s.newAdminPage(ws, "groups", "Groups")
	p.Msg = r.URL.Query().Get("msg")
	status := http.StatusOK
	groups, _ := s.Groups()
	if name != "" {
		for i := range groups {
			if strings.EqualFold(groups[i].Name, name) {
				p.Group = &groups[i]
			}
		}
		if p.Group == nil {
			http.NotFound(w, r)
			return
		}
		p.Title = p.Group.DisplayName
	}
	if r.Method == http.MethodPost {
		var msg string
		var err error
		back := "groups"
		if p.Group != nil {
			back = "groups/" + url.PathEscape(p.Group.Name)
		}
		switch r.FormValue("action") {
		case "create":
			gname := strings.TrimSpace(r.FormValue("name"))
			if err = s.CreateGroup(gname, r.FormValue("display")); err == nil {
				msg, back = "The group was created.", "groups/"+url.PathEscape(gname)
			}
		case "rename":
			if p.Group != nil {
				err = s.RenameGroup(p.Group.Name, r.FormValue("display"))
				msg = "Saved."
			}
		case "add":
			if p.Group != nil {
				err = s.AddToGroup(p.Group.Name, r.FormValue("user"))
				msg = "Added."
			}
		case "remove":
			if p.Group != nil {
				if strings.EqualFold(p.Group.Name, AdminGroup) && r.FormValue("user") == ws.user.Username {
					err = errors.New("you cannot remove your own administrator rights; ask another administrator")
				} else {
					err = s.RemoveFromGroup(p.Group.Name, r.FormValue("user"))
					msg = "Removed."
				}
			}
		case "delete":
			if p.Group != nil {
				if err = s.DeleteGroup(p.Group.Name); err == nil {
					msg, back = "The group was deleted.", "groups"
				}
			}
		default:
			err = errors.New("unknown action")
		}
		if err == nil {
			s.redirectMsg(w, r, back, msg)
			return
		}
		p.Err, status = errText(err), http.StatusBadRequest
	}
	p.Groups = groups
	if p.Group != nil {
		p.Members, _ = s.GroupMembers(p.Group.Name)
		in := map[int64]bool{}
		for _, m := range p.Members {
			in[m.ID] = true
		}
		users, _ := s.ListUsers()
		for _, u := range users {
			if !in[u.ID] && !(u.Limited && strings.EqualFold(p.Group.Name, AdminGroup)) {
				p.NonMembers = append(p.NonMembers, u)
			}
		}
	}
	s.renderAdmin(w, status, "adm-groups", p)
}

// --- modules ---

func (s *Server) adminModules(w http.ResponseWriter, r *http.Request, ws *webSession) {
	p := s.newAdminPage(ws, "modules", "Apps")
	p.Msg = r.URL.Query().Get("msg")
	status := http.StatusOK
	if r.Method == http.MethodPost {
		id := r.FormValue("module")
		on := r.FormValue("action") == "enable"
		if err := s.SetModuleEnabled(id, on); err != nil {
			p.Err, status = errText(err), http.StatusBadRequest
		} else {
			s.redirectMsg(w, r, "modules", "")
			return
		}
	}
	p.Pending = s.restartPending()
	p.Modules = s.Modules()
	disabled := s.disabledModules()
	p.ModuleState = map[string]bool{}
	for _, m := range p.Modules {
		p.ModuleState[m.ID] = m.Required || !disabled[m.ID]
	}
	p.ModuleLinks = map[string]string{}
	for _, sec := range s.settingsSections() {
		if sec.module != "" && p.ModuleLinks[sec.module] == "" {
			p.ModuleLinks[sec.module] = s.adminURL(sec.ID)
		}
	}
	s.renderAdmin(w, status, "adm-modules", p)
}

// --- first start ---

func (s *Server) hasUsers() bool {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	return n > 0
}

// handleSetup creates the first account (an administrator) on a new server.
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	if s.hasUsers() {
		http.Redirect(w, r, s.prefix+"/index.php/login", http.StatusSeeOther)
		return
	}
	p := adminPage{webPage: webPage{Title: "Welcome"}, SetupName: s.name()}
	p.SetupURL = s.baseURL(r) + s.prefix
	if base := s.configuredBaseURL(); base != "" {
		p.SetupURL = base
	}
	if r.Method != http.MethodPost {
		s.renderAdmin(w, http.StatusOK, "setup", p)
		return
	}
	p.SetupName = strings.TrimSpace(r.FormValue("name"))
	p.SetupURL = strings.TrimRight(strings.TrimSpace(r.FormValue("base_url")), "/")
	pw := r.FormValue("password")
	err := validLoginPassword(pw)
	if err == nil && pw != r.FormValue("repeat") {
		err = errors.New("the passwords do not match")
	}
	if err == nil {
		err = validEmail(strings.TrimSpace(r.FormValue("email")))
	}
	if err == nil && p.SetupName == "" {
		err = errors.New("enter a name for the workspace")
	}
	if err == nil {
		err = validBaseURL(p.SetupURL)
	}
	var u *User
	if err == nil {
		s.setupMu.Lock()
		if s.hasUsers() {
			s.setupMu.Unlock()
			http.Redirect(w, r, s.prefix+"/index.php/login", http.StatusSeeOther)
			return
		}
		u, err = s.CreateUser(strings.TrimSpace(r.FormValue("username")), pw, strings.TrimSpace(r.FormValue("display")), strings.TrimSpace(r.FormValue("email")))
		if err == nil {
			err = s.AddToGroup(AdminGroup, u.Username)
		}
		s.setupMu.Unlock()
	}
	if err == nil && !s.settingOverridden("general.name") {
		err = s.SetSetting("general.name", p.SetupName)
	}
	if err == nil && !s.settingOverridden("general.base_url") {
		err = s.SetSetting("general.base_url", p.SetupURL)
	}
	if err != nil {
		p.Err = errText(err)
		s.renderAdmin(w, http.StatusBadRequest, "setup", p)
		return
	}
	s.log.Printf("setup: created the administrator %s", u.Username)
	if err := s.startWebSession(w, r, u); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, s.adminURL("")+"?msg="+url.QueryEscape("Welcome! Your account is ready. Set up outgoing email and the other settings here."), http.StatusSeeOther)
}

// --- templates ---

var adminTmpl = template.Must(template.Must(webTmpl.Clone()).Funcs(template.FuncMap{
	"pathesc": url.PathEscape,
	"has": func(list []string, v string) bool {
		for _, x := range list {
			if strings.EqualFold(x, v) {
				return true
			}
		}
		return false
	},
	"itoa": strconv.Itoa,
	"sub":  func(a, b int64) int64 { return a - b },
	"pct": func(a, b int64) string {
		if b <= 0 {
			return "0"
		}
		return strconv.FormatFloat(100*float64(a)/float64(b), 'f', 1, 64)
	},
}).Parse(adminTemplates))

const adminTemplates = `
{{define "head"}}<style>
.adm{display:grid;grid-template-columns:210px minmax(0,1fr);gap:18px;align-items:start}
.adm-side{position:sticky;top:12px;padding:10px}
.adm-side a{display:block;padding:8px 12px;border-radius:8px;color:inherit;text-decoration:none;font-size:15px}
.adm-side a{transition:background .15s,color .15s}.adm-side a:hover{background:var(--hover)}.adm-side a.on{background:var(--t-accent-soft);color:var(--link);font-weight:600;box-shadow:inset 2px 0 0 var(--t-accent)}
.adm-side hr{border:0;border-top:1px solid var(--line);margin:6px 4px}
.adm-main{min-width:0}.adm-main>.card{max-width:820px}
.pending{display:flex;gap:12px;align-items:center;flex-wrap:wrap;padding:12px 14px;border-radius:10px;margin-bottom:16px;background:var(--t-accent-soft);color:var(--t-link);border:1px solid var(--t-accent-line)}
.pending ul{margin:4px 0 0;padding-left:18px;font-size:14px}.pending .grow{flex:1}
.field{margin:0 0 16px}.field>label{display:block;font-weight:600;font-size:14px}
.field .help{color:var(--muted);font-size:13px;margin:2px 0 0;line-height:1.4}
.field input[type=text],.field input[type=password],.field textarea{display:block;width:100%;margin:6px 0 0}
.field textarea{min-height:90px}
.field .tag{font-size:11px;font-weight:400;border-radius:10px;padding:1px 7px;margin-left:6px;background:var(--line);color:var(--muted)}
.field input:disabled,.field textarea:disabled{opacity:.7}
.chk{display:flex;gap:8px;align-items:center;font-weight:400!important}
.ulist td{word-break:normal}.ulist .who b{display:block}.ulist .who span{color:var(--muted);font-size:13px}
.ulist a.rowlink{color:inherit;text-decoration:none}
.flag{display:inline-block;font-size:11px;border-radius:10px;padding:1px 7px;margin:1px 2px;background:var(--line);color:var(--fg)}
.flag.admin{background:var(--c);color:var(--on-c)}
.stats{display:grid;grid-template-columns:repeat(auto-fill,minmax(170px,1fr));gap:12px}
.stat{position:relative;background:var(--t-surface-2);border:1px solid var(--t-line-soft);border-radius:10px;padding:12px 14px;overflow:hidden}.stat::after{content:"";position:absolute;left:0;top:0;width:28px;height:2px;background:linear-gradient(90deg,var(--t-accent),transparent)}.stat b{display:block;font-size:20px;margin-top:2px;font-variant-numeric:tabular-nums;letter-spacing:-.01em}.stat span{color:var(--muted);font-size:10.5px;font-weight:600;letter-spacing:.12em;text-transform:uppercase}
.sys .stats{grid-template-columns:repeat(auto-fit,minmax(135px,1fr))}
.stat small{display:block;color:var(--muted);font-size:12px;margin-top:2px;min-height:1em}
.stat .bar{height:6px;border-radius:3px;background:var(--line);margin-top:6px;overflow:hidden}.stat .bar i{display:block;height:100%;background:linear-gradient(90deg,var(--t-accent-lo),var(--t-accent-hi));box-shadow:0 0 8px rgba(245,166,35,.6)}
.sys h3{font-size:14px;margin:0 0 6px;color:var(--muted);font-weight:600}
.charts{display:grid;gap:18px;margin-top:18px}
.chart{display:grid;grid-template-columns:minmax(0,1fr) 190px;grid-template-rows:auto 1fr;column-gap:14px}
.chart h3{grid-column:1/-1}.plot{height:150px;min-width:0}.plot svg{display:block;width:100%;height:100%}
.plot .grid{stroke:var(--t-line-soft);stroke-width:1;stroke-dasharray:2 4}.plot text{fill:var(--t-faint);font-size:10px;font-family:var(--t-mono)}
.legend{list-style:none;margin:0;padding:0;font-size:12px;font-variant-numeric:tabular-nums;max-height:150px;overflow:auto}
.legend li{display:flex;gap:6px;align-items:center;padding:1px 0;white-space:nowrap}.legend li i{width:10px;height:3px;border-radius:2px;flex:none}
.legend li span{flex:1;color:var(--muted);overflow:hidden;text-overflow:ellipsis}.legend.cols{display:grid;grid-template-columns:1fr 1fr;column-gap:10px}
@media (max-width:760px){.chart{grid-template-columns:minmax(0,1fr)}.legend{max-height:none;margin-top:6px}.legend.cols{grid-template-columns:repeat(auto-fill,minmax(90px,1fr))}}
.checklist li{margin:4px 0}.ok{color:var(--ok)}.todo{color:var(--warn)}
.linkbox{padding:10px 12px;border-radius:8px;margin-bottom:14px;background:var(--bg);border:1px solid var(--line)}
.linkbox code{font-size:14px;user-select:all}
.gchecks{display:flex;flex-wrap:wrap;gap:6px 16px;margin:6px 0 12px}
@media (max-width:760px){.adm{grid-template-columns:minmax(0,1fr)}.adm-side{position:static;display:flex;flex-wrap:wrap;gap:4px}.adm-side a{padding:6px 10px;font-size:14px}.adm-side hr{display:none}}
</style>{{end}}

{{define "adm-top"}}{{template "top" .}}
<div class="adm"><nav class="card adm-side" aria-label="Administration">
{{range .Links}}<a href="{{$.Prefix}}/index.php/settings/admin{{if .ID}}/{{.ID}}{{end}}"{{if eq .ID $.Tab}} class="on" aria-current="page"{{end}}>{{.Title}}</a>{{if eq .ID "groups"}}<hr>{{end}}{{end}}
</nav><div class="adm-main">
{{if .Pending}}<div class="pending"><div class="grow"><b>Some changes take effect after a restart.</b><ul>{{range .Pending}}<li>{{.}}</li>{{end}}</ul></div>
{{if .CanRestart}}<form method="post" action="{{.Prefix}}/index.php/settings/admin/restart"><input type="hidden" name="csrf" value="{{.CSRF}}"><button class="btn">Restart now</button></form>
{{else}}<span>Restart the server to apply them.</span>{{end}}</div>{{end}}
{{end}}
{{define "adm-bottom"}}</div></div>{{template "bottom" .}}{{end}}

{{define "adm-overview"}}{{template "adm-top" .}}
<div class="card"><h1>Administration</h1>
<div class="stats">
<div class="stat"><span>Version</span><b>{{.Version}}</b></div>
<div class="stat"><span>Accounts</span><b>{{.UserCount}}</b></div>
<div class="stat"><span>Administrators</span><b>{{.Admins}}</b></div>
</div>
<p class="muted">Data directory: <code>{{.DataDir}}</code></p>
</div>
<div class="card sys" id="sys" data-url="{{.Prefix}}/index.php/settings/admin/stats"><h2>System</h2>
<div class="stats">
<div class="stat"><span>CPU</span><b id="s-cpu">…</b><small id="s-load"></small></div>
<div class="stat"><span>Memory</span><b id="s-mem">…</b><small id="s-mem2"></small></div>
<div class="stat"><span>Disk (data directory)</span><b id="s-disk">{{if .DiskTotal}}{{size (sub .DiskTotal .DiskFree)}}{{else}}?{{end}}</b><small id="s-disk2">{{if .DiskTotal}}of {{size .DiskTotal}} · {{size .DiskFree}} free{{end}}</small><div class="bar"><i id="s-diskbar" style="width:{{pct (sub .DiskTotal .DiskFree) .DiskTotal}}%"></i></div></div>
<div class="stat"><span>Network</span><b id="s-net">…</b><small id="s-net2"></small></div>
<div class="stat"><span>Uptime</span><b id="s-up">…</b><small id="s-proc"></small></div>
</div>
<div class="charts">
<section class="chart"><h3>CPU</h3><div class="plot" id="c-cpu"></div><ul class="legend" id="l-cpu"></ul></section>
<section class="chart"><h3>Memory</h3><div class="plot" id="c-mem"></div><ul class="legend" id="l-mem"></ul></section>
<section class="chart"><h3>Network</h3><div class="plot" id="c-net"></div><ul class="legend" id="l-net"></ul></section>
</div>
<p class="muted" id="s-na" hidden>CPU, memory and network figures are only available on Linux.</p>
<noscript><p class="muted">The live figures need JavaScript.</p></noscript>
</div>
<script>{{template "adm-sysjs"}}</script>
<div class="card"><h2>Setup checklist</h2><ul class="checklist">
<li>{{if .BaseURLSet}}<span class="ok">✓</span> The server address is set{{else}}<span class="todo">!</span> <a href="{{.Prefix}}/index.php/settings/admin/general">Set the server address</a> — needed for links in emails{{end}}</li>
{{with .CertProblem}}<li><span class="todo">!</span> <a href="{{$.Prefix}}/index.php/settings/admin/certificates">{{.}}</a></li>{{end}}
<li>{{with .BackupProblem}}<span class="todo">!</span> <a href="{{$.Prefix}}/index.php/settings/admin/backup">{{.}}</a>{{else}}<span class="ok">✓</span> Backups are made{{end}}</li>
<li>{{if .MailOK}}<span class="ok">✓</span> Outgoing email is set up{{else}}<span class="todo">!</span> <a href="{{.Prefix}}/index.php/settings/admin/email">Set up outgoing email</a> — for password resets, invitations and new-device notices{{end}}</li>
<li>{{if gt .UserCount 1}}<span class="ok">✓</span> {{.UserCount}} accounts{{else}}<span class="todo">!</span> <a href="{{.Prefix}}/index.php/settings/admin/users">Create accounts</a> for the people in your workspace{{end}}</li>
</ul></div>
{{if .CanRestart}}<div class="card"><h2>Restart</h2><p class="muted">Restarts the server process, e.g. after changing settings that are read at startup. Connected apps reconnect by themselves.</p>
<form method="post" action="{{.Prefix}}/index.php/settings/admin/restart"><input type="hidden" name="csrf" value="{{.CSRF}}"><button class="btn light">Restart the server</button></form></div>{{end}}
{{template "adm-bottom" .}}{{end}}

{{define "adm-sysjs"}}(function(){
var root=document.getElementById("sys");if(!root)return;
var url=root.getAttribute("data-url"),since=0,data=[],keep=150,interval=2000,timer=0,info={};
var NS="http://www.w3.org/2000/svg";
var CORE=["#e5534b","#d4a72c","#57ab5a","#39c5cf","#539bf5","#b083f0","#e275ad","#f69d50","#8ddb8c","#96d0ff","#dcbdfb","#ff938a"];
function $(id){return document.getElementById(id)}
function size(n){var u=["B","KB","MB","GB","TB"],i=0;while(n>=1024&&i<u.length-1){n/=1024;i++}return (i&&n<10?n.toFixed(1):Math.round(n))+" "+u[i]}
function rate(n){return size(n)+"/s"}
function dur(s){var d=Math.floor(s/86400),h=Math.floor(s%86400/3600),m=Math.floor(s%3600/60);return d?d+"d "+h+"h":h?h+"h "+m+"m":m+"m"}
function el(n,a){var e=document.createElementNS(NS,n);for(var k in a)e.setAttribute(k,a[k]);return e}
// nice upper bound for the network axis
function niceMax(v){var m=1024;while(m<v)m*=2;return m}
function chart(id,series,ymax,fmt){
  var box=$(id),w=box.clientWidth||600,h=box.clientHeight||150,L=44,R=4,T=6,B=16,pw=w-L-R,ph=h-T-B;
  var svg=el("svg",{viewBox:"0 0 "+w+" "+h,role:"img"});
  for(var g=0;g<=4;g++){var y=T+ph*g/4;svg.appendChild(el("line",{x1:L,x2:w-R,y1:y,y2:y,"class":"grid"}));
    var t=el("text",{x:L-6,y:y+3,"text-anchor":"end"});t.textContent=fmt(ymax*(4-g)/4);svg.appendChild(t)}
  var span=keep*interval,now=data.length?data[data.length-1].t:Date.now();
  [["5m",0],["4m",.2],["3m",.4],["2m",.6],["1m",.8],["now",1]].forEach(function(x){var t=el("text",{x:L+pw*x[1],y:h-3,"text-anchor":x[1]==0?"start":x[1]==1?"end":"middle"});t.textContent=x[0];svg.appendChild(t)});
  series.forEach(function(s){var d="";data.forEach(function(p){var v=s.get(p);if(v==null)return;var x=L+pw*(1-(now-p.t)/span),y=T+ph*(1-Math.min(v,ymax)/ymax);if(x<L)return;d+=(d?"L":"M")+x.toFixed(1)+" "+y.toFixed(1)});
    if(d)svg.appendChild(el("path",{d:d,fill:"none",stroke:s.color,"stroke-width":s.width||1.5,"stroke-linejoin":"round","stroke-opacity":s.opacity||1}))});
  box.replaceChildren(svg)}
function legend(id,rows,cols){var ul=$(id);ul.className="legend"+(cols?" cols":"");ul.replaceChildren.apply(ul,rows.map(function(r){var li=document.createElement("li"),i=document.createElement("i"),s=document.createElement("span"),b=document.createElement("b");i.style.background=r[0];s.textContent=r[1];b.textContent=r[2];li.append(i,s,b);return li}))}
function pct(v){return v==null?"–":Math.round(v)+"%"}
function draw(){
  var last=data.length?data[data.length-1]:null;
  var cpuOK=last&&last.cpu!=null,memOK=last&&last.mem,netOK=last&&last.rx!=null;
  $("s-na").hidden=!(info.loaded&&!cpuOK&&!memOK&&!netOK);
  // CPU
  if(cpuOK){var n=last.cores?last.cores.length:0,series=[];
    for(var c=0;c<n;c++)(function(c){series.push({color:CORE[c%CORE.length],width:1,opacity:.75,get:function(p){return p.cores?p.cores[c]:null}})})(c);
    series.push({color:"var(--fg)",width:2,get:function(p){return p.cpu}});
    chart("c-cpu",series,100,function(v){return v+"%"});
    var rows=[["var(--fg)","AVG",pct(last.cpu)]];for(c=0;c<n;c++)rows.push([CORE[c%CORE.length],"CPU"+c,pct(last.cores[c])]);
    legend("l-cpu",rows,n>6);$("s-cpu").textContent=pct(last.cpu);
  }else{$("s-cpu").textContent=info.loaded?"–":"…"}
  if(info.load)$("s-load").textContent="load "+info.load.map(function(x){return x.toFixed(2)}).join(" · ")+(info.cores?" ("+info.cores+" cores)":"");
  // memory
  if(memOK){var m=last.mem,sw=m.swapTotal>0;
    var ms=[{color:"var(--t-accent)",width:2,get:function(p){return p.mem?100*p.mem.used/p.mem.total:null}}];
    if(sw)ms.push({color:"var(--t-violet)",width:2,get:function(p){return p.mem&&p.mem.swapTotal?100*p.mem.swapUsed/p.mem.swapTotal:null}});
    chart("c-mem",ms,100,function(v){return v+"%"});
    var mr=[["var(--t-accent)","RAM",pct(100*m.used/m.total)+"  "+size(m.used)+"/"+size(m.total)]];
    mr.push(["var(--t-violet)","SWP",sw?pct(100*m.swapUsed/m.swapTotal)+"  "+size(m.swapUsed)+"/"+size(m.swapTotal):"none"]);
    legend("l-mem",mr);$("s-mem").textContent=size(m.used)+" / "+size(m.total);$("s-mem2").textContent=pct(100*m.used/m.total)+" used"+(sw?" · swap "+size(m.swapUsed):"");
  }else{$("s-mem").textContent=info.loaded?"–":"…"}
  // network
  if(netOK){var mx=0;data.forEach(function(p){if(p.rx!=null)mx=Math.max(mx,p.rx,p.tx)});mx=niceMax(mx);
    chart("c-net",[{color:"var(--t-blue)",width:2,get:function(p){return p.rx}},{color:"var(--t-accent)",width:2,get:function(p){return p.tx}}],mx,function(v){return v?size(v):"0"});
    legend("l-net",[["var(--t-blue)","RX",rate(last.rx)],["var(--t-accent)","TX",rate(last.tx)],["transparent","Total RX",size(info.rxTotal||0)],["transparent","Total TX",size(info.txTotal||0)]]);
    $("s-net").textContent="↓ "+rate(last.rx);$("s-net2").textContent="↑ "+rate(last.tx);
  }else{$("s-net").textContent=info.loaded?"–":"…"}
  if(info.uptime!=null)$("s-up").textContent=dur(info.uptime);else if(info.loaded)$("s-up").textContent="–";
  if(info.procMem)$("s-proc").textContent="talanor uses "+size(info.procMem);
  if(info.diskTotal){var used=info.diskTotal-info.diskFree;$("s-disk").textContent=size(used);$("s-disk2").textContent="of "+size(info.diskTotal)+" · "+size(info.diskFree)+" free";$("s-diskbar").style.width=(100*used/info.diskTotal).toFixed(1)+"%"}
}
function poll(){clearTimeout(timer);if(document.hidden)return;
  fetch(url+"?since="+since,{cache:"no-store",credentials:"same-origin"}).then(function(r){if(!r.ok)throw r;return r.json()}).then(function(j){
    info=j;info.loaded=true;keep=j.keep||keep;interval=j.interval||interval;
    (j.samples||[]).forEach(function(p){data.push(p);since=p.t});
    var cut=since-keep*interval;while(data.length&&data[0].t<=cut)data.shift();
    draw();timer=setTimeout(poll,interval)}).catch(function(){timer=setTimeout(poll,10000)})}
document.addEventListener("visibilitychange",function(){if(!document.hidden)poll()});
var rt;window.addEventListener("resize",function(){clearTimeout(rt);rt=setTimeout(draw,150)});
poll()})();{{end}}

{{define "adm-restarting"}}{{template "top" .}}
<div class="card" style="max-width:460px;margin:40px auto;text-align:center"><h1>Restarting…</h1><p class="muted" id="st">The page reloads when the server is back.</p></div>
<script>
(function(){var t0=Date.now();function poll(){fetch("{{.Prefix}}/status.php",{cache:"no-store"}).then(function(r){if(r.ok&&Date.now()-t0>1500){location.href="{{.Prefix}}/index.php/settings/admin"}else{setTimeout(poll,700)}}).catch(function(){setTimeout(poll,700)});if(Date.now()-t0>60000){document.getElementById("st").textContent="The server is taking long. Check its log, then reload this page."}}setTimeout(poll,1200)})();
</script>
{{template "bottom" .}}{{end}}

{{define "adm-section"}}{{template "adm-top" .}}
<div class="card"><h1>{{.Section.Title}}</h1>
{{if .Section.Description}}<p class="muted">{{.Section.Description}}</p>{{end}}
{{if .Fields}}<form method="post" autocomplete="off">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="save">
{{range .Fields}}<div class="field">
{{if eq .Type "bool"}}<label class="chk"><input type="checkbox" name="f_{{.Name}}" value="1"{{if eq .Value "1"}} checked{{end}}{{if .Locked}} disabled{{end}}> <b>{{.Label}}</b>{{if .Restart}}<span class="tag">restart</span>{{end}}</label>
{{else}}<label for="f_{{.Name}}">{{.Label}}{{if .Restart}}<span class="tag" title="Takes effect after a restart">restart</span>{{end}}</label>
{{if eq .Type "list"}}<textarea id="f_{{.Name}}" name="f_{{.Name}}" rows="3" placeholder="{{.Placeholder}}"{{if .Locked}} disabled{{end}}>{{.Value}}</textarea>
{{else if eq .Type "password"}}<input type="password" id="f_{{.Name}}" name="f_{{.Name}}" autocomplete="new-password" placeholder="{{if .HasValue}}stored — leave empty to keep it{{else}}not set{{end}}"{{if .Locked}} disabled{{end}}>
{{if and .HasValue (not .Locked)}}<label class="chk" style="margin-top:4px;font-size:13px"><input type="checkbox" name="clear_{{.Name}}" value="1"> remove the stored password</label>{{end}}
{{else}}<input type="text" id="f_{{.Name}}" name="f_{{.Name}}" value="{{.Value}}" placeholder="{{.Placeholder}}"{{if .Locked}} disabled{{end}}>{{end}}
{{end}}
{{if .Help}}<p class="help">{{.Help}}</p>{{end}}
{{if .Locked}}<p class="help">Fixed by a command line flag or environment variable of the server; remove it to change the value here.</p>{{end}}
</div>{{end}}
<button class="btn" type="submit">Save</button>
</form>{{end}}
</div>
{{.Extra}}
{{template "adm-bottom" .}}{{end}}

{{define "adm-users"}}{{template "adm-top" .}}
{{if .Link}}<div class="linkbox">Send this link to the person so they can choose a password (valid for 7 days, works once):<br><code>{{.Link}}</code></div>{{end}}
<div class="card" style="max-width:none"><h1>Users</h1>
<table class="ulist">
{{range .Users}}<tr><td class="who"><a class="rowlink" href="{{$.Prefix}}/index.php/settings/admin/users/{{pathesc .Username}}"><b>{{.DisplayName}}</b><span>{{.Username}}{{if .Email}} · {{.Email}}{{end}}</span></a></td>
<td>{{if .Admin}}<span class="flag admin">admin</span>{{end}}{{if .Limited}}<span class="flag">chat only</span>{{end}}{{if .TOTP}}<span class="flag">2FA</span>{{end}}{{range .Groups}}{{if ne . "admin"}}<span class="flag">{{.}}</span>{{end}}{{end}}</td>
<td class="r hide">{{if not .Limited}}{{size .Used}}{{if ge .Quota 0}} of {{size .Quota}}{{end}}{{end}}</td>
<td class="r"><a class="btn small light" href="{{$.Prefix}}/index.php/settings/admin/users/{{pathesc .Username}}">Edit</a></td></tr>{{end}}
</table></div>
<div class="card"><h2>New account</h2>
<form method="post" class="stack" autocomplete="off">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="create">
<div class="frow"><label>User name<input type="text" name="username" autocapitalize="none" required pattern="[a-zA-Z0-9_.@\-]{1,64}"></label>
<label class="grow">Display name<input type="text" name="display"></label></div>
<label>Email<input type="email" name="email"></label>
<label>Password <span class="muted">(leave empty to give the person a link to choose one)</span><input type="password" name="password" autocomplete="new-password" minlength="8"></label>
{{if .CanEmail}}<label class="chk" style="margin-bottom:12px"><input type="checkbox" name="send" value="1" checked> Email the link to the new user (when the password is empty)</label>{{end}}
<label>Storage quota <span class="muted">(like 10 GB; empty = unlimited)</span><input type="text" name="quota"></label>
{{if .Groups}}<div>Groups<div class="gchecks">{{range .Groups}}<label class="chk"><input type="checkbox" name="group" value="{{.Name}}"> {{.DisplayName}}</label>{{end}}</div></div>{{end}}
<button class="btn" type="submit">Create account</button>
</form></div>
{{template "adm-bottom" .}}{{end}}

{{define "adm-user"}}{{template "adm-top" .}}
{{if .Link}}<div class="linkbox">Send this link to {{.Edit.DisplayName}} to choose a password (valid for 7 days, works once):<br><code>{{.Link}}</code></div>{{end}}
{{with .Edit}}<p><a href="{{$.Prefix}}/index.php/settings/admin/users" style="color:var(--link);text-decoration:none">← Users</a></p>
<div class="card"><h1>{{.DisplayName}} <span class="muted" style="font-weight:400">{{.Username}}</span></h1>
<p>{{if .Admin}}<span class="flag admin">admin</span>{{end}}{{if .Limited}}<span class="flag">chat-only member</span>{{end}}{{if .TOTP}}<span class="flag">2FA on</span>{{end}}
{{if not .Limited}}<span class="muted">Uses {{size .Used}}{{if ge .Quota 0}} of {{size .Quota}}{{end}} · {{$.Devices}} connected devices</span>{{end}}</p>
<form method="post" class="stack">
<input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="profile">
<label>Display name<input type="text" name="display" value="{{.DisplayName}}" required></label>
<label>Email<input type="email" name="email" value="{{.Email}}"></label>
{{if not .Limited}}<label>Storage quota <span class="muted">(like 10 GB; empty = unlimited)</span><input type="text" name="quota" value="{{$.QuotaText}}"></label>{{end}}
<button class="btn" type="submit">Save</button>
</form></div>
{{if .Limited}}<div class="card"><h2>Chat-only member</h2><p class="muted">Joined with a chat invitation: can only use the chat. A full account gets files, calendar, contacts and the other apps.</p>
<form method="post"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="promote"><button class="btn">Make a full account</button></form></div>{{end}}
<div class="card"><h2>Groups</h2>
<form method="post"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="groups">
<div class="gchecks">{{range $.Groups}}<label class="chk"><input type="checkbox" name="group" value="{{.Name}}"{{if has $.Edit.Groups .Name}} checked{{end}}{{if and $.Edit.Limited (eq .Name "admin")}} disabled{{end}}> {{.DisplayName}}{{if eq .Name "admin"}} <span class="muted">(can open the administration)</span>{{end}}</label>{{end}}</div>
<button class="btn light" type="submit">Save groups</button></form></div>
<div class="card"><h2>Password</h2>
<form method="post" class="row" style="margin-bottom:12px"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="link">
{{if $.CanEmail}}<label class="chk"><input type="checkbox" name="send" value="1" checked> email it to {{.Email}}</label>{{end}}
<button class="btn light" type="submit">Create a link to set a new password</button></form>
<details><summary>Set a password directly</summary>
<form method="post" class="stack" style="margin-top:10px" autocomplete="off"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="password">
<label>New password<input type="password" name="password" autocomplete="new-password" minlength="8" required></label>
<button class="btn" type="submit">Set password</button></form></details></div>
<div class="card"><h2>Security</h2>
{{if .TOTP}}<p class="muted">Two-factor authentication is on. Turn it off when {{.DisplayName}} lost the phone and the backup codes.</p>
<form method="post" style="margin-bottom:12px"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="2fa-off"><button class="btn light">Turn off two-factor authentication</button></form>
{{else}}<p class="muted">Two-factor authentication is off.</p>{{end}}
<form method="post"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="logout"><button class="btn light">Log out all devices and browsers</button></form></div>
{{if not $.Self}}<div class="card"><h2>Delete account</h2>
<form method="post" class="stack"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="delete">
<label class="chk" style="margin-bottom:10px"><input type="checkbox" name="purge" value="1"> Also delete the files, notes and mail on disk</label>
<label>Type <b>{{.Username}}</b> to confirm<input type="text" name="confirm" autocomplete="off" required></label>
<button class="btn danger" type="submit">Delete account</button></form></div>{{end}}
{{end}}
{{template "adm-bottom" .}}{{end}}

{{define "adm-groups"}}{{template "adm-top" .}}
{{if .Group}}{{with .Group}}<p><a href="{{$.Prefix}}/index.php/settings/admin/groups" style="color:var(--link);text-decoration:none">← Groups</a></p>
<div class="card"><h1>{{.DisplayName}} <span class="muted" style="font-weight:400">{{.Name}}</span></h1>
{{if eq .Name "admin"}}<p class="muted">Members of this group are administrators.</p>{{end}}
<table>{{range $.Members}}<tr><td class="n"><b>{{.DisplayName}}</b> <span class="muted">{{.Username}}</span></td>
<td class="r"><form method="post"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="remove"><input type="hidden" name="user" value="{{.Username}}"><button class="btn small light">Remove</button></form></td></tr>
{{else}}<tr><td class="muted">No members yet.</td></tr>{{end}}</table>
{{if $.NonMembers}}<form method="post" class="row" style="margin-top:12px"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="add">
<select name="user">{{range $.NonMembers}}<option value="{{.Username}}">{{.DisplayName}} ({{.Username}})</option>{{end}}</select><button class="btn">Add</button></form>{{end}}
</div>
<div class="card"><h2>Name</h2><form method="post" class="row"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="rename">
<input type="text" name="display" value="{{.DisplayName}}" style="flex:1"><button class="btn light">Save</button></form></div>
{{if ne .Name "admin"}}<div class="card"><h2>Delete group</h2><p class="muted">The members keep their accounts.</p>
<form method="post"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="delete"><button class="btn danger">Delete group</button></form></div>{{end}}
{{end}}{{else}}
<div class="card"><h1>Groups</h1><p class="muted">Groups bundle accounts. Members of <b>admin</b> are administrators.</p>
<table>{{range .Groups}}<tr><td class="n"><a href="{{$.Prefix}}/index.php/settings/admin/groups/{{pathesc .Name}}"><b>{{.DisplayName}}</b> <span class="muted">{{.Name}}</span></a></td><td class="r">{{.Members}} members</td></tr>{{end}}</table></div>
<div class="card"><h2>New group</h2><form method="post" class="stack"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="create">
<div class="frow"><label>Short name<input type="text" name="name" required pattern="[a-zA-Z0-9_.@\-]{1,64}" autocapitalize="none"></label><label class="grow">Display name<input type="text" name="display"></label></div>
<button class="btn" type="submit">Create group</button></form></div>
{{end}}
{{template "adm-bottom" .}}{{end}}

{{define "adm-modules"}}{{template "adm-top" .}}
<div class="card"><h1>Apps</h1><p class="muted">Switching an app on or off takes effect after a restart. Data of a switched-off app stays.</p>
<table>{{range .Modules}}<tr><td class="n"><b>{{.Name}}</b>{{if .Required}} <span class="badge">required</span>{{else if ne .Enabled (index $.ModuleState .ID)}} <span class="badge">{{if index $.ModuleState .ID}}on{{else}}off{{end}} after restart</span>{{end}}{{if and .Enabled .Inactive (index $.ModuleState .ID)}} <span class="badge">not active</span>{{end}}<div class="muted">{{.Description}}</div>
{{if and .Enabled .Inactive (index $.ModuleState .ID)}}<div class="todo">{{.Inactive}}{{with index $.ModuleLinks .ID}} — <a href="{{.}}">settings</a>{{end}}</div>{{end}}</td>
<td class="r">{{if not .Required}}<form method="post"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="module" value="{{.ID}}">
{{if index $.ModuleState .ID}}<button class="btn small light" name="action" value="disable">Switch off</button>{{else}}<button class="btn small" name="action" value="enable">Switch on</button>{{end}}</form>{{end}}</td></tr>{{end}}</table></div>
{{template "adm-bottom" .}}{{end}}

{{define "setup"}}{{template "solo-top" .}}
<h1>Welcome</h1>
<p class="muted">This server has no accounts yet. Create the first one: it becomes the administrator.</p>
<form method="post" class="stack" autocomplete="off">
<label>Workspace name<input type="text" name="name" value="{{.SetupName}}" required></label>
<label>Server address <span class="muted">(how people reach this server; used in emailed links)</span><input type="text" name="base_url" value="{{.SetupURL}}" placeholder="https://cloud.example.com"></label>
<div class="frow"><label>User name<input type="text" name="username" autocapitalize="none" required pattern="[a-zA-Z0-9_.@\-]{1,64}"></label>
<label class="grow">Your name<input type="text" name="display"></label></div>
<label>Email<input type="email" name="email"></label>
<label>Password<input type="password" name="password" autocomplete="new-password" minlength="8" required></label>
<label>Repeat password<input type="password" name="repeat" autocomplete="new-password" minlength="8" required></label>
<button class="btn" type="submit">Create administrator</button>
</form>
{{template "solo-bottom" .}}{{end}}
`
