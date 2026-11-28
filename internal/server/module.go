package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
)

// Modules are the optional parts of the server (Calendar, Contacts,
// Documents, …). Each one registers its routes, navigation entry, database
// tables, background jobs and event subscriptions through a Host during
// Init. Modules only talk to the core through the Host and to each other
// through the event bus, so any of them can be switched off:
//
//	talanor module disable notes
//
// The core (login, accounts, WebDAV, CalDAV/CardDAV, OCS, shares) is always on.

// Module is a pluggable part of the server.
type Module interface {
	Info() ModuleInfo
	// Init registers everything the module provides. It runs once at
	// startup, only when the module is enabled.
	Init(h *Host) error
}

// ModuleInfo describes a module.
type ModuleInfo struct {
	ID          string // stable identifier used in the configuration ("docs")
	Name        string // shown to users ("Documents")
	Description string
	Required    bool // cannot be disabled
}

// ModuleState is a module and whether it is enabled.
type ModuleState struct {
	ModuleInfo
	Enabled  bool
	Inactive string // why an enabled module switched itself off (Host.Inactive), e.g. missing settings
}

// NavItem is an entry in the web interface's app bar.
type NavItem struct {
	Title string
	Path  string // below /index.php, e.g. "/apps/docs/"
	Order int    // smaller comes first; built-in apps use 10, 20, …
	ID    string // highlighted when a page's Nav equals it (defaults to the module id)
	// Icon is the inner markup of a 24×24 stroke SVG (paths, rects, …) shown
	// in the app bar; the title appears below it on hover. Empty means a
	// generic app icon.
	Icon string
	// Count is shown as a badge on the icon (set per user, e.g. unread
	// notifications).
	Count int
	// End puts the entry at the right end of the app bar, next to the
	// account (the notification bell).
	End bool

	module string
}

// FileAction lets a module open files from the Files app ("Open in Documents").
type FileAction struct {
	Label string
	Exts  []string // file name endings, lower case: ".md", ".slides.md" (the longest match wins)
	// Default makes clicking the file name open it with this action
	// instead of the preview.
	Default bool
	// URL returns the address that opens the file, given its path as seen
	// by the user ("/Documents/Plan.md"), relative to /index.php.
	URL func(vpath string) string
}

// NewFileType adds an entry to the Files app's "New" menu. The file is
// created with Content and then opened with the first matching FileAction.
type NewFileType struct {
	Label   string // "Document"
	Name    string // default file name without extension ("Untitled document")
	Ext     string // ".md"
	Content []byte
}

// RouteFunc handles a request below a registered prefix; rest is the part
// of the path after the prefix.
type RouteFunc func(w http.ResponseWriter, r *http.Request, rest string)

type prefixRoute struct {
	prefix string
	h      RouteFunc
	module string
}

type exactRoute struct {
	h      http.HandlerFunc
	module string
}

type moduleJob struct {
	name     string
	interval time.Duration
	run      func(ctx context.Context)
}

const modulesDisabledKey = "modules.disabled"

// initModules runs Init of every enabled module.
func (s *Server) initModules(mods []Module) error {
	s.exact = map[string]exactRoute{}
	s.memberModules = map[string]bool{}
	disabled := s.disabledModules()
	seen := map[string]bool{}
	for _, m := range mods {
		info := m.Info()
		if info.ID == "" || seen[info.ID] {
			return fmt.Errorf("module %q: missing or duplicate id", info.ID)
		}
		seen[info.ID] = true
		on := info.Required || !disabled[info.ID]
		s.modules = append(s.modules, ModuleState{ModuleInfo: info, Enabled: on})
		if !on {
			continue
		}
		if err := m.Init(&Host{s: s, info: info}); err != nil {
			return fmt.Errorf("module %s: %w", info.ID, err)
		}
	}
	// Longest prefix first, so /apps/files/js/ wins over /apps/files/.
	sort.SliceStable(s.prefixes, func(i, j int) bool { return len(s.prefixes[i].prefix) > len(s.prefixes[j].prefix) })
	sort.SliceStable(s.nav, func(i, j int) bool { return s.nav[i].Order < s.nav[j].Order })
	return nil
}

func (s *Server) disabledModules() map[string]bool {
	var v string
	s.db.QueryRow(`SELECT value FROM config WHERE key=?`, modulesDisabledKey).Scan(&v)
	out := map[string]bool{}
	for _, id := range strings.Split(v, ",") {
		if id = strings.TrimSpace(id); id != "" {
			out[id] = true
		}
	}
	return out
}

// Modules lists all known modules and whether they are enabled.
func (s *Server) Modules() []ModuleState { return append([]ModuleState(nil), s.modules...) }

// SetModuleEnabled enables or disables a module. It takes effect at the next start.
func (s *Server) SetModuleEnabled(id string, on bool) error {
	var found *ModuleState
	for i := range s.modules {
		if s.modules[i].ID == id {
			found = &s.modules[i]
		}
	}
	if found == nil {
		return fmt.Errorf("unknown module %q", id)
	}
	if found.Required && !on {
		return fmt.Errorf("module %q cannot be disabled", id)
	}
	disabled := s.disabledModules()
	if on {
		delete(disabled, id)
	} else {
		disabled[id] = true
	}
	ids := make([]string, 0, len(disabled))
	for k := range disabled {
		ids = append(ids, k)
	}
	sort.Strings(ids)
	_, err := s.db.Exec(`INSERT INTO config(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		modulesDisabledKey, strings.Join(ids, ","))
	return err
}

// ModuleEnabled tells whether a module is running.
func (s *Server) ModuleEnabled(id string) bool {
	for _, m := range s.modules {
		if m.ID == id {
			return m.Enabled
		}
	}
	return false
}

// routeModule dispatches a request to the module routes.
func (s *Server) routeModule(w http.ResponseWriter, r *http.Request, p string) bool {
	if e, ok := s.exact[p]; ok {
		e.h(w, r)
		return true
	}
	for _, pr := range s.prefixes {
		if strings.HasPrefix(p, pr.prefix) {
			pr.h(w, r, p[len(pr.prefix):])
			return true
		}
	}
	return false
}

// moduleRoute finds the module route for p: the matched prefix ("" for an
// exact route) and the module ("" when there is none).
func (s *Server) moduleRoute(p string) (string, string) {
	if e, ok := s.exact[p]; ok {
		return "", e.module
	}
	for _, pr := range s.prefixes {
		if strings.HasPrefix(p, pr.prefix) {
			return pr.prefix, pr.module
		}
	}
	return "", ""
}

func (s *Server) runJobs(ctx context.Context) {
	for _, j := range s.jobs {
		if j.interval == 0 { // Host.Background: runs once, for as long as it likes
			go func(j moduleJob) {
				defer func() {
					if rec := recover(); rec != nil {
						s.log.Printf("background task %s panicked: %v", j.name, rec)
					}
				}()
				j.run(ctx)
			}(j)
			continue
		}
		go func(j moduleJob) {
			t := time.NewTicker(j.interval)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					func() {
						defer func() {
							if rec := recover(); rec != nil {
								s.log.Printf("job %s panicked: %v", j.name, rec)
							}
						}()
						j.run(ctx)
					}()
				}
			}
		}(j)
	}
}

// fileActionFor returns the action for a file name; the longest matching
// ending wins (".slides.md" before ".md").
func (s *Server) fileActionFor(name string, defaultOnly bool) *FileAction {
	lower := strings.ToLower(name)
	var best *FileAction
	bestLen := 0
	for i := range s.fileActions {
		a := &s.fileActions[i]
		if defaultOnly && !a.Default {
			continue
		}
		for _, e := range a.Exts {
			if strings.HasSuffix(lower, e) && len(e) > bestLen {
				best, bestLen = a, len(e)
			}
		}
	}
	return best
}

// createNewFile handles the Files app's "New …" entries.
func (s *Server) createNewFile(v *view, dir string, typ int, name string) (string, error) {
	if typ < 0 || typ >= len(s.newFileTypes) {
		return "", errors.New("unknown file type")
	}
	nt := s.newFileTypes[typ]
	name = strings.TrimSpace(name)
	if name == "" {
		name = nt.Name
	}
	if !strings.HasSuffix(strings.ToLower(name), strings.ToLower(nt.Ext)) {
		name += nt.Ext
	}
	ref, err := (&Files{s: s, v: v}).Create("/"+dir, name, nt.Content, false)
	if err != nil {
		return "", err
	}
	if a := s.fileActionFor(ref.Name, false); a != nil {
		return s.prefix + "/index.php" + a.URL(ref.Path), nil
	}
	return s.filesURL(dir, "", ""), nil
}

// --- Host: what a module may use ---

// Host is a module's handle on the server.
type Host struct {
	s    *Server
	info ModuleInfo
}

// Handle registers a handler for an exact path below /index.php (or the
// server root), e.g. "/apps/docs/".
func (h *Host) Handle(p string, fn http.HandlerFunc) {
	if _, dup := h.s.exact[p]; dup {
		panic("route registered twice: " + p)
	}
	h.s.exact[p] = exactRoute{fn, h.info.ID}
}

// HandlePrefix registers a handler for all paths starting with prefix.
func (h *Host) HandlePrefix(prefix string, fn RouteFunc) {
	h.s.prefixes = append(h.s.prefixes, prefixRoute{prefix, fn, h.info.ID})
}

// Inactive tells the administration that the module is enabled but
// switched itself off in Init, e.g. because a required setting is missing.
// The reason is shown on the Apps page ("No mail domain set").
func (h *Host) Inactive(reason string) {
	for i := range h.s.modules {
		if h.s.modules[i].ID == h.info.ID {
			h.s.modules[i].Inactive = reason
		}
	}
}

// OpenToMembers lets limited accounts (User.Limited, e.g. people who
// joined through a chat invite) use this module's pages and API.
func (h *Host) OpenToMembers() { h.s.memberModules[h.info.ID] = true }

// CreateMember creates a limited account (see User.Limited).
func (h *Host) CreateMember(username, password, displayName string) (*User, error) {
	return h.s.CreateLimitedUser(username, password, displayName)
}

// StartSession logs u in on this browser.
func (h *Host) StartSession(w http.ResponseWriter, r *http.Request, u *User) error {
	return h.s.startWebSession(w, r, u)
}

// Users lists all accounts.
func (h *Host) Users() ([]*User, error) { return h.s.ListUsers() }

// UserByName looks up a user by login name.
func (h *Host) UserByName(name string) (*User, error) { return h.s.UserByName(name) }

// ServerName is the name of this workspace (-name).
func (h *Host) ServerName() string { return h.s.name() }

// QRCode renders text as a QR code PNG data: URI ("" on failure).
func (h *Host) QRCode(text string) string { return qrDataURI(text) }

// NavLinks renders the app bar links u sees (icons with titles).
func (h *Host) NavLinks(u *User, active string) template.HTML {
	return navLinks(h.s.prefix, active, h.s.navFor(u))
}

// HTTPS tells whether r reached the server over HTTPS (directly or through
// a trusted proxy).
func (h *Host) HTTPS(r *http.Request) bool { return h.s.isHTTPS(r) }

// CertificatesEnabled tells whether the server gets certificates from
// Let's Encrypt (Administration → Certificates).
func (h *Host) CertificatesEnabled() bool { return h.s.certs != nil }

// Certificate returns a tls.Config.GetCertificate function serving a
// Let's Encrypt certificate for hostname, which the server gets and renews
// in the background from now on; nil when certificates are off. Every
// handshake gets the certificate of hostname, whatever name the client
// asks for (mail servers often send none).
func (h *Host) Certificate(hostname string) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c := h.s.certs
	hostname = normHost(hostname)
	if c == nil || hostname == "" {
		return nil
	}
	c.mu.Lock()
	c.hosts[hostname] = true
	c.mu.Unlock()
	c.kick()
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if !slices.Contains(hello.SupportedProtos, acme.ALPNProto) {
			hh := *hello
			hh.ServerName = hostname
			hello = &hh
		}
		return c.getCertificate(hello)
	}
}

// AddNav adds an entry to the app bar.
func (h *Host) AddNav(n NavItem) {
	if n.ID == "" {
		n.ID = h.info.ID
	}
	if n.Icon == "" {
		n.Icon = iconApp
	}
	n.module = h.info.ID
	h.s.nav = append(h.s.nav, n)
}

// AddFileAction lets the Files app open files with this module.
func (h *Host) AddFileAction(a FileAction) { h.s.fileActions = append(h.s.fileActions, a) }

// AddNewFileType adds an entry to the Files app's "New" menu.
func (h *Host) AddNewFileType(t NewFileType) { h.s.newFileTypes = append(h.s.newFileTypes, t) }

// Every runs fn periodically while the server runs.
func (h *Host) Every(interval time.Duration, fn func(ctx context.Context)) {
	h.s.jobs = append(h.s.jobs, moduleJob{name: h.info.ID, interval: interval, run: fn})
}

// Background runs fn once in its own goroutine when the server starts
// (Server.Run); fn should return when ctx is cancelled. For long running
// tasks such as network listeners.
func (h *Host) Background(name string, fn func(ctx context.Context)) {
	h.s.jobs = append(h.s.jobs, moduleJob{name: h.info.ID + "/" + name, run: fn})
}

// AddUsage counts storage a module keeps for a user (outside the Files
// tree) towards the user's quota. fn gets the user id and returns bytes.
func (h *Host) AddUsage(fn func(userID int64) int64) { h.s.usage = append(h.s.usage, fn) }

// QuotaAvailable returns the bytes u may still store, or -1 without limit.
// The free space of the data disk (minus the reserve) is taken into
// account too.
func (h *Host) QuotaAvailable(u *User) int64 { return h.s.writeLimit(u, 0) }

// UserDataDir is a directory for a module's own per-user data
// (data/users/<name>/<sub>), outside the user's Files. It is removed
// together with the user's files (user del -purge).
func (h *Host) UserDataDir(u *User, sub string) string {
	return filepath.Join(h.s.userDir(u), filepath.Clean("/" + sub)[1:])
}

// ErrNeeds2FA is returned by CheckLogin when the account password was
// right but the account has two-factor authentication on: such clients
// need an app password.
var ErrNeeds2FA = errNeeds2FA

// CheckLogin checks the credentials a mail program (or another non-HTTP
// client) sent from remote (the real client address). It works like HTTP
// basic auth: the brute force limiter applies, app passwords are accepted,
// the account password only without 2FA (ErrNeeds2FA), and limited
// accounts are always refused.
func (h *Host) CheckLogin(ctx context.Context, remote netip.Addr, login, password string) (*User, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	if err != nil {
		return nil, err
	}
	r.RemoteAddr = netip.AddrPortFrom(remote, 0).String()
	ai, err := h.s.checkCredentials(r, login, password, true)
	if err != nil {
		return nil, err
	}
	return ai.user, nil
}

// TwoFactorEnabled tells whether u has two-factor authentication on (then
// non-browser clients need an app password).
func (h *Host) TwoFactorEnabled(u *User) bool { return h.s.totpEnabled(u.ID) }

// CreateAppPassword creates an app password for u named name, after
// checking u's current password (rate limited like every login). The
// token is returned once and never stored.
func (h *Host) CreateAppPassword(r *http.Request, u *User, name, password string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("please enter a name for the app password")
	}
	ai, err := h.s.checkCredentials(r, u.Username, password, false)
	if err != nil || ai.user.ID != u.ID {
		return "", errors.New("the current password is not right")
	}
	return h.s.createAppPassword(u, name)
}

// ClientIP is the address of the client that sent r (from a trusted
// proxy's X-Forwarded-For when there is one).
func (h *Host) ClientIP(r *http.Request) netip.Addr { return h.s.clientIP(r) }

// TrustedProxy tells whether a is one of the trusted reverse proxies
// (-trusted-proxies).
func (h *Host) TrustedProxy(a netip.Addr) bool { return h.s.trustedProxy(a) }

// SendRaw sends a complete message (CRLF line endings) through the
// configured SMTP server (-smtp-host). See RcptError for partly refused
// recipients.
func (h *Host) SendRaw(envFrom string, rcpts []string, msg []byte) error {
	return h.s.sendRaw(envFrom, rcpts, msg)
}

// MailConfigured tells whether an SMTP server for outgoing mail is set.
func (h *Host) MailConfigured() bool { return h.s.smtp().enabled() }

// SendMail sends a plain text email through the configured SMTP server.
func (h *Host) SendMail(to, subject, body string) error { return h.s.sendMail(to, subject, body) }

// AbsURL is the full address of a path below /index.php for emails, built
// from the configured server address ("" when none is set: addresses taken
// from a request could point to another site).
func (h *Host) AbsURL(p string) string {
	b := strings.TrimRight(h.s.configuredBaseURL(), "/")
	if b == "" {
		return ""
	}
	return b + h.URL(p)
}

// NotifyAddress is where u gets notices by email: the account's address,
// else the first mail address (Mail module); "" when there is none.
func (h *Host) NotifyAddress(u *User) string { return h.s.notifyAddress(u) }

// UserTimezone is the time zone u chose in the calendar (UTC when unset).
func (h *Host) UserTimezone(u *User) *time.Location {
	loc, _ := h.s.webTZ(u)
	return loc
}

// ContactEmail is an email address from a user's address books.
type ContactEmail struct {
	Name  string
	Email string
}

// ContactEmails returns the email addresses of all contacts in the address
// books u can see (own and shared), with the contact's display name.
func (h *Host) ContactEmails(u *User) ([]ContactEmail, error) {
	books, err := h.s.listCollections(u, kindCard)
	if err != nil {
		return nil, err
	}
	var out []ContactEmail
	seen := map[string]bool{}
	for _, b := range books {
		objs, err := h.s.listObjects(b)
		if err != nil {
			continue
		}
		for _, o := range objs {
			card, err := parseVObject(o.Data, "VCARD")
			if err != nil || card == nil {
				continue
			}
			name := strings.TrimSpace(card.text("FN"))
			if strings.Contains(name, "@") {
				name = "" // collected without a name: FN is the address
			}
			if name == "" {
				name = derivedName(nParts(card), firstComponent(card.prop("ORG")))
			}
			for _, l := range card.props("EMAIL") {
				e := strings.TrimSpace(l.text())
				k := strings.ToLower(e)
				if !strings.Contains(e, "@") || seen[k+"\x00"+name] {
					continue
				}
				seen[k+"\x00"+name] = true
				out = append(out, ContactEmail{Name: name, Email: e})
			}
		}
	}
	return out, nil
}

// collectedBook is the address book people a user writes to are added to.
const (
	collectedBookURI  = "collected"
	collectedBookName = "Collected contacts"
)

// CollectContact adds a contact for email to the user's "Collected
// contacts" address book (created on first use), unless the address is in
// one of the address books the user can see already. name is the display
// name from the mail header (may be empty). It reports whether a contact
// was added.
func (h *Host) CollectContact(u *User, name, email string) (bool, error) {
	email = strings.TrimSpace(email)
	low := strings.ToLower(email)
	if !strings.Contains(email, "@") || strings.ContainsAny(email, " \r\n<>") {
		return false, nil
	}
	known, err := h.ContactEmails(u)
	if err != nil {
		return false, err
	}
	for _, c := range known {
		if strings.EqualFold(c.Email, low) {
			return false, nil
		}
	}
	book, err := h.s.ownCollection(u, kindCard, collectedBookURI)
	if err != nil {
		return false, err
	}
	if book == nil {
		if book, err = h.s.createCollection(u, kindCard, collectedBookURI, collectedBookName, ""); err != nil {
			return false, err
		}
	}
	name = strings.TrimSpace(strings.Trim(strings.TrimSpace(name), `"'`))
	if strings.EqualFold(name, email) || strings.Contains(name, "@") {
		name = ""
	}
	fn := name
	if fn == "" {
		fn = email
	}
	// N: family;given — "Jane Doe" → Doe;Jane, "Doe, Jane" → Doe;Jane.
	family, given := "", ""
	if name != "" {
		if f, g, ok := strings.Cut(name, ","); ok {
			family, given = strings.TrimSpace(f), strings.TrimSpace(g)
		} else if i := strings.LastIndexByte(name, ' '); i > 0 {
			given, family = strings.TrimSpace(name[:i]), strings.TrimSpace(name[i+1:])
		} else {
			given = name
		}
	}
	uid := newUID()
	card := &vnode{Name: "VCARD", Props: []*vline{
		newVLine("VERSION", "3.0"),
		newVLine("UID", uid),
		newVLine("FN", escapeText(fn)),
		newVLine("N", escapeText(family)+";"+escapeText(given)+";;;"),
		newVLine("EMAIL", email, vparam{"TYPE", []string{"INTERNET"}}),
		newVLine("NOTE", escapeText("Added automatically when you wrote to "+email+".")),
		newVLine("REV", time.Now().UTC().Format("20060102T150405Z")),
	}}
	if err := h.s.storeObject(book, h.s.freeObjectURI(book, uid, ".vcf"), card.String(), true); err != nil {
		return false, err
	}
	return true, nil
}

// AddSettings adds a page of settings to the administration. The
// section's id defaults to the module id; values are read with Setting.
// Settings of a module are only shown while it is enabled.
func (h *Host) AddSettings(sec SettingsSection) {
	if sec.ID == "" {
		sec.ID = h.info.ID
	}
	if sec.Title == "" {
		sec.Title = h.info.Name
	}
	if sec.Order == 0 {
		sec.Order = 100
	}
	sec.module = h.info.ID
	h.s.addSettingsSection(sec)
}

// Setting returns a setting of the module ("domain"), or of another
// section when the key contains a dot ("email.smtp_host").
func (h *Host) Setting(key string) string {
	if !strings.Contains(key, ".") {
		key = h.info.ID + "." + key
	}
	return h.s.Setting(key)
}

// SettingBool returns a SettingBool setting.
func (h *Host) SettingBool(key string) bool { return h.Setting(key) == "1" }

// SettingSize returns a SettingSize setting in bytes (-1 = no limit).
func (h *Host) SettingSize(key string) int64 {
	n, err := ParseSize(h.Setting(key))
	if err != nil {
		return 0
	}
	return n
}

// IsAdmin tells whether u is an administrator.
func (h *Host) IsAdmin(u *User) bool { return h.s.IsAdmin(u) }

// DataDir is the server's data directory.
func (h *Host) DataDir() string { return h.s.cfg.DataDir }

// Events is the server's event bus.
func (h *Host) Events() *EventBus { return h.s.events }

// DB is the shared SQLite database. Modules keep their own tables, created
// with Migrate; tables referencing users(id) ON DELETE CASCADE are cleaned
// up with the user.
func (h *Host) DB() *sql.DB { return h.s.db }

// Migrate applies the not yet applied steps, in order. Steps are only ever
// appended to; the number applied is stored per module.
func (h *Host) Migrate(steps ...string) error {
	key := "schema." + h.info.ID
	var cur int
	var v string
	if h.s.db.QueryRow(`SELECT value FROM config WHERE key=?`, key).Scan(&v) == nil {
		cur, _ = strconv.Atoi(v)
	}
	for i := cur; i < len(steps); i++ {
		tx, err := h.s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(steps[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(`INSERT INTO config(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
			key, strconv.Itoa(i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Logf writes to the server log, prefixed with the module id.
func (h *Host) Logf(format string, args ...any) {
	h.s.log.Printf(h.info.ID+": "+format, args...)
}

// URL returns the absolute path (including any base path) of p below /index.php.
func (h *Host) URL(p string) string { return h.s.prefix + "/index.php" + p }

// BaseURL is the externally visible server address for r.
func (h *Host) BaseURL(r *http.Request) string { return h.s.baseURL(r) }

// UserByID looks up a user.
func (h *Host) UserByID(id int64) (*User, error) { return h.s.userByID(id) }

// --- web sessions and pages ---

// Session is a logged in web user.
type Session struct {
	User *User
	CSRF string
	ws   *webSession
}

// CheckCSRF validates the request token of a state changing request, sent
// as form field "csrf" or header "requesttoken".
func (sess *Session) CheckCSRF(r *http.Request) bool {
	if t := r.Header.Get("requesttoken"); t != "" {
		return subtle.ConstantTimeCompare([]byte(t), []byte(sess.CSRF)) == 1
	}
	return sess.ws.csrfOK(r)
}

// Session returns the web session of r, or nil.
func (h *Host) Session(r *http.Request) *Session {
	ws := h.s.webSessionFromRequest(r)
	if ws == nil {
		return nil
	}
	return &Session{User: ws.user, CSRF: ws.csrf, ws: ws}
}

// RequireSession returns the web session or redirects to the login page.
func (h *Host) RequireSession(w http.ResponseWriter, r *http.Request) *Session {
	ws := h.s.requireWebSession(w, r)
	if ws == nil {
		return nil
	}
	return &Session{User: ws.user, CSRF: ws.csrf, ws: ws}
}

// Page is a page rendered inside the common layout (app bar, styles).
type Page struct {
	Title string
	Nav   string        // highlighted app bar entry (defaults to the module id)
	Head  template.HTML // extra tags for <head> (stylesheets, scripts)
	Body  template.HTML
	Wide  bool // wider content area
	Full  bool // content uses the whole window width
	Msg   string
	Err   string
	// CSP, when set, is sent as Content-Security-Policy.
	CSP string
	// NoReferrer keeps the page address (e.g. a secret token in it) from
	// being sent to other sites.
	NoReferrer bool
}

// RenderPage writes p inside the layout.
func (h *Host) RenderPage(w http.ResponseWriter, sess *Session, status int, p Page) {
	if p.Nav == "" {
		p.Nav = h.info.ID
	}
	wp := webPage{Title: p.Title, Nav: p.Nav, Msg: p.Msg, Err: p.Err, Wide: p.Wide, Full: p.Full, Head: p.Head, Body: p.Body, noReferrer: p.NoReferrer}
	if sess != nil {
		wp.User, wp.CSRF = sess.User, sess.CSRF
	}
	if p.CSP != "" {
		w.Header().Set("Content-Security-Policy", p.CSP)
	}
	h.s.renderWeb(w, status, "page", wp)
}

// ServeAsset serves embedded static data (JavaScript, CSS) with an ETag.
func (h *Host) ServeAsset(w http.ResponseWriter, r *http.Request, name string, data []byte) {
	serveStatic(w, r, name, data)
}

func serveStatic(w http.ResponseWriter, r *http.Request, name string, data []byte) {
	ct := "application/octet-stream"
	switch path.Ext(name) {
	case ".js", ".mjs":
		ct = "text/javascript; charset=utf-8"
	case ".css":
		ct = "text/css; charset=utf-8"
	case ".txt":
		ct = "text/plain; charset=utf-8"
	case ".svg":
		ct = "image/svg+xml"
	case ".json":
		ct = "application/json"
	}
	etag := md5Hex(data)[:16]
	w.Header().Set("ETag", `"`+etag+`"`)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Vary", "Accept-Encoding")
	if len(data) > 1024 && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		gz, ok := gzipCache.Load(etag)
		if !ok {
			var buf bytes.Buffer
			zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
			zw.Write(data)
			zw.Close()
			gz, _ = gzipCache.LoadOrStore(etag, buf.Bytes())
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(len(gz.([]byte))))
		if r.Method != http.MethodHead {
			w.Write(gz.([]byte))
		}
		return
	}
	w.Write(data)
}

// gzipCache keeps compressed static assets by ETag.
var gzipCache sync.Map

// --- files ---

// FileRef is a file as seen by a user (possibly inside a share).
type FileRef struct {
	ID       int64  // file id in the owner's storage; identifies the file for everyone it is shared with
	OwnerID  int64  // owner of the storage
	Path     string // path as seen by the user, with leading slash
	Name     string
	Size     int64
	Mtime    int64
	Etag     string
	Mime     string
	CanWrite bool
	IsDir    bool
}

// Files gives a module access to the files a user can see.
type Files struct {
	s *Server
	v *view
}

// Files returns the file access of u.
func (h *Host) Files(u *User) *Files { return &Files{s: h.s, v: h.s.userView(u)} }

var (
	ErrFileNotFound = errors.New("file not found")
	ErrForbidden    = errors.New("not allowed")
)

func (f *Files) ref(n *node) *FileRef {
	return &FileRef{ID: n.fi.ID, OwnerID: n.owner.ID, Path: "/" + n.vpath, Name: n.name(), Size: n.fi.Size,
		Mtime: n.fi.Mtime, Etag: n.fi.Etag, Mime: n.fi.Mime, CanWrite: n.perms&permUpdate != 0, IsDir: n.fi.IsDir}
}

// Stat looks up a file by its path ("/Documents/Plan.md").
func (f *Files) Stat(vpath string) (*FileRef, error) {
	rel, ok := cleanRel(vpath)
	if !ok || rel == "" {
		return nil, ErrFileNotFound
	}
	n, err := f.v.stat(rel)
	if err != nil {
		return nil, err
	}
	if n == nil || n.fi.IsDir {
		return nil, ErrFileNotFound
	}
	return f.ref(n), nil
}

// ByID looks up a file by its id, if the user can see it.
func (f *Files) ByID(id int64) (*FileRef, error) {
	n, err := f.v.nodeByID(id)
	if err != nil || n == nil || n.fi.IsDir {
		return nil, ErrFileNotFound
	}
	return f.ref(n), nil
}

// Read returns the content of a file.
func (f *Files) Read(ref *FileRef, limit int64) ([]byte, error) {
	n, err := f.v.nodeByID(ref.ID)
	if err != nil || n == nil {
		return nil, ErrFileNotFound
	}
	fh, err := os.Open(f.s.absPath(n.owner, n.fi.Path))
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	b, err := io.ReadAll(io.LimitReader(fh, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("file is larger than %d bytes", limit)
	}
	return b, nil
}

// List returns the contents of a folder ("/" for the top), including
// folders shared with the user.
func (f *Files) List(dir string) ([]*FileRef, error) {
	rel, ok := cleanRel(dir)
	if !ok {
		return nil, ErrFileNotFound
	}
	n, err := f.v.stat(rel)
	if err != nil {
		return nil, err
	}
	if n == nil || !n.fi.IsDir {
		return nil, ErrFileNotFound
	}
	children, err := f.v.list(n)
	if err != nil {
		return nil, err
	}
	out := make([]*FileRef, 0, len(children))
	for _, c := range children {
		out = append(out, f.ref(c))
	}
	return out, nil
}

// ReadPath reads a file by its path, if the user can see it.
func (f *Files) ReadPath(vpath string, limit int64) (*FileRef, []byte, error) {
	ref, err := f.Stat(vpath)
	if err != nil {
		return nil, nil, err
	}
	b, err := f.Read(ref, limit)
	return ref, b, err
}

// Write replaces the content of an existing file. source is reported in the
// file.written event (use the module id to recognise your own writes).
func (f *Files) Write(ref *FileRef, data []byte, source string) (*FileRef, error) {
	n, err := f.v.nodeByID(ref.ID)
	if err != nil || n == nil {
		return nil, ErrFileNotFound
	}
	if n.perms&permUpdate == 0 {
		return nil, ErrForbidden
	}
	if _, _, err := f.s.storeFile(n.owner, n.fi.Path, strings.NewReader(string(data)),
		uploadOpts{expected: int64(len(data)), source: source}); err != nil {
		return nil, err
	}
	n, err = f.v.nodeByID(ref.ID)
	if err != nil || n == nil {
		return nil, ErrFileNotFound
	}
	return f.ref(n), nil
}

// Create stores a new file in dir ("/Documents"). If the name is taken, a
// number is added ("Notes 2.md"). With mkdir, missing folders are created.
func (f *Files) Create(dir, name string, data []byte, mkdir bool) (*FileRef, error) {
	rel, ok := cleanRel(dir)
	if !ok {
		return nil, errors.New("invalid folder")
	}
	name = strings.TrimSpace(name)
	if !validName(name) || strings.Contains(name, "/") {
		return nil, errors.New("invalid name")
	}
	var parent *node
	var err error
	if mkdir {
		parent, err = f.s.mkdirAll(f.v, rel)
	} else {
		parent, err = f.v.stat(rel)
	}
	if err != nil || parent == nil || !parent.fi.IsDir || parent.perms&permCreate == 0 {
		return nil, errors.New("not allowed to create files here")
	}
	if n, _ := f.v.stat(joinRel(rel, name)); n != nil {
		ext := path.Ext(name)
		base := strings.TrimSuffix(name, ext)
		for i := 2; ; i++ {
			cand := fmt.Sprintf("%s %d%s", base, i, ext)
			if n, _ := f.v.stat(joinRel(rel, cand)); n == nil {
				name = cand
				break
			}
		}
	}
	vp := joinRel(rel, name)
	t := f.v.resolve(vp)
	if _, _, err := f.s.storeFile(t.owner, t.rel, strings.NewReader(string(data)), uploadOpts{expected: int64(len(data))}); err != nil {
		if errors.Is(err, errQuota) {
			return nil, errors.New("not enough storage space")
		}
		return nil, errors.New("could not create the file")
	}
	return f.Stat("/" + vp)
}

// Recent lists the user's own files with one of the extensions, newest first.
func (f *Files) Recent(exts []string, limit int) ([]*FileRef, error) {
	if len(exts) == 0 || f.v.user == nil {
		return nil, nil
	}
	conds := make([]string, len(exts))
	args := []any{f.v.user.ID}
	for i, e := range exts {
		conds[i] = "lower(name) LIKE ?"
		args = append(args, "%"+strings.ToLower(e))
	}
	args = append(args, limit)
	rows, err := f.s.db.Query(`SELECT `+fileCols+` FROM files WHERE user_id=? AND is_dir=0 AND (`+strings.Join(conds, " OR ")+`)
		ORDER BY mtime DESC LIMIT ?`, args...)
	files, err := collectFiles(rows, err)
	if err != nil {
		return nil, err
	}
	out := make([]*FileRef, 0, len(files))
	for _, fi := range files {
		out = append(out, f.ref(f.v.nodeFor(fi, fi.Path)))
	}
	return out, nil
}

// DownloadURL is the address that downloads a file (vpath as seen by the user).
func (h *Host) DownloadURL(vpath string) string {
	rel, _ := cleanRel(vpath)
	return h.s.prefix + "/remote.php/webdav/" + encodePath(rel)
}

// FilesURL links to a folder in the Files app.
func (h *Host) FilesURL(dir string) string {
	return h.s.prefix + "/index.php/apps/files/?" + url.Values{"dir": {dir}}.Encode()
}
