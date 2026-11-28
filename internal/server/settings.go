package server

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

// Instance settings are changed by administrators in the web interface
// (Administration) and kept in the config table ("setting:<section>.<key>").
// The core and the modules declare their settings as sections of fields;
// the admin pages render and validate them generically.
//
// A value can be fixed from outside (Config.Overrides, the old command line
// flags and environment variables): it then wins over the stored one and
// the field is shown read only. Fields marked Restart are read once at
// startup; the others apply at once.

// Setting field types.
const (
	SettingText     = "text"
	SettingPassword = "password" // never shown again; an empty input keeps the value
	SettingBool     = "bool"     // "1" or "0"
	SettingNumber   = "number"   // integer
	SettingSize     = "size"     // bytes, with optional unit ("25 MB"); "-1" or "off" = no limit
	SettingDuration = "duration" // "15m", "1h"; "0" = off
	SettingList     = "list"     // comma or newline separated, stored as "a, b"
)

// SettingField is one administrator setting.
type SettingField struct {
	Key         string // within the section ("smtp_host")
	Label       string
	Help        string
	Type        string // Setting* constant; empty is SettingText
	Default     string
	Placeholder string
	// Restart means the value is read at startup only.
	Restart bool
	// Validate checks a value after the type's own normalization.
	Validate func(v string) error
}

// SettingsSection is a page of settings in the administration.
type SettingsSection struct {
	ID          string // also the URL: /settings/admin/<id>; defaults to the module id
	Title       string
	Description string
	Order       int // core: general 10, email 20; modules use 100+
	Fields      []SettingField
	// Extra renders more administration below the settings form (e.g.
	// the mail aliases). Forms in it post to the same page with an
	// "action" field other than "save", and need the CSRF token
	// (Session.CSRF) as field "csrf".
	Extra func(r *http.Request, sess *Session) template.HTML
	// Action handles those posts; msg is shown when err is nil.
	Action func(r *http.Request, sess *Session, action string) (msg string, err error)

	module string
}

// liveSettings are the parsed settings the core uses on every request.
type liveSettings struct {
	name        string
	baseURL     string
	smtp        SMTPConfig
	trusted     []netip.Prefix
	diskReserve int64
}

type settingsStore struct {
	mu        sync.RWMutex
	stored    map[string]string        // "section.key" -> value in the database
	overrides map[string]string        // fixed from outside
	fields    map[string]*SettingField // "section.key" -> field
	sections  []*SettingsSection
	boot      map[string]string // values of restart fields at startup
	live      atomic.Pointer[liveSettings]
}

const settingPrefix = "setting:"

func (s *Server) loadSettings() error {
	st := &s.settings
	st.mu.Lock()
	defer st.mu.Unlock()
	st.stored = map[string]string{}
	rows, err := s.db.Query(`SELECT key, value FROM config WHERE key LIKE 'setting:%'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		rows.Scan(&k, &v)
		st.stored[strings.TrimPrefix(k, settingPrefix)] = v
	}
	return rows.Err()
}

// addSettingsSection registers a section (core or module).
func (s *Server) addSettingsSection(sec SettingsSection) {
	st := &s.settings
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.fields == nil {
		st.fields = map[string]*SettingField{}
	}
	if st.boot == nil {
		st.boot = map[string]string{}
	}
	p := &sec
	for i := range p.Fields {
		f := &p.Fields[i]
		if f.Type == "" {
			f.Type = SettingText
		}
		full := p.ID + "." + f.Key
		st.fields[full] = f
		if f.Restart {
			st.boot[full] = st.valueLocked(full)
		}
	}
	st.sections = append(st.sections, p)
	sort.SliceStable(st.sections, func(i, j int) bool { return st.sections[i].Order < st.sections[j].Order })
}

func (st *settingsStore) valueLocked(full string) string {
	if v, ok := st.overrides[full]; ok {
		return v
	}
	if v, ok := st.stored[full]; ok {
		return v
	}
	if f := st.fields[full]; f != nil {
		return f.Default
	}
	return ""
}

// Setting returns the value of a setting ("email.smtp_host"): the
// override, the stored value or the field's default.
func (s *Server) Setting(full string) string {
	s.settings.mu.RLock()
	defer s.settings.mu.RUnlock()
	return s.settings.valueLocked(full)
}

func (s *Server) settingOverridden(full string) bool {
	s.settings.mu.RLock()
	defer s.settings.mu.RUnlock()
	_, ok := s.settings.overrides[full]
	return ok
}

// SetSetting validates and stores a setting.
func (s *Server) SetSetting(full, value string) error {
	s.settings.mu.RLock()
	f := s.settings.fields[full]
	s.settings.mu.RUnlock()
	if f == nil {
		return fmt.Errorf("unknown setting %q", full)
	}
	v, err := normalizeSetting(f, value)
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(`INSERT INTO config(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		settingPrefix+full, v); err != nil {
		return err
	}
	s.settings.mu.Lock()
	s.settings.stored[full] = v
	s.settings.mu.Unlock()
	s.refreshLive()
	return nil
}

// normalizeSetting checks a value against its field's type and validator.
func normalizeSetting(f *SettingField, v string) (string, error) {
	v = strings.TrimSpace(v)
	label := f.Label
	switch f.Type {
	case SettingBool:
		if v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on") {
			v = "1"
		} else {
			v = "0"
		}
	case SettingNumber:
		if v == "" {
			v = f.Default
		}
		if _, err := strconv.Atoi(v); err != nil {
			return "", fmt.Errorf("%s: %q is not a number", label, v)
		}
	case SettingSize:
		if v == "" {
			v = f.Default
		}
		if _, err := ParseSize(v); err != nil {
			return "", fmt.Errorf("%s: %v", label, err)
		}
	case SettingDuration:
		if v == "" {
			v = f.Default
		}
		if v != "0" {
			d, err := time.ParseDuration(v)
			if err != nil || d < 0 {
				return "", fmt.Errorf("%s: %q is not a duration (like 15m or 1h)", label, v)
			}
		}
	case SettingList:
		v = strings.Join(SplitList(v), ", ")
	}
	if f.Validate != nil {
		if err := f.Validate(v); err != nil {
			return "", fmt.Errorf("%s: %v", label, err)
		}
	}
	return v, nil
}

// SplitList splits a comma, semicolon or newline separated list.
func SplitList(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == '\r' }) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ParseSize parses "256 MB", "1G", "1048576" (bytes); "-1", "off" and
// "none" give -1 (no limit).
func ParseSize(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	switch s {
	case "-1", "off", "none", "unlimited":
		return -1, nil
	}
	i := strings.IndexFunc(s, func(r rune) bool { return !unicode.IsDigit(r) && r != '.' })
	num, unit := s, ""
	if i >= 0 {
		num, unit = strings.TrimSpace(s[:i]), strings.TrimSpace(s[i:])
	}
	n, err := strconv.ParseFloat(num, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%q is not a size (like 256 MB)", s)
	}
	mult := map[string]float64{"": 1, "b": 1, "k": 1 << 10, "kb": 1 << 10, "kib": 1 << 10, "m": 1 << 20, "mb": 1 << 20, "mib": 1 << 20,
		"g": 1 << 30, "gb": 1 << 30, "gib": 1 << 30, "t": 1 << 40, "tb": 1 << 40, "tib": 1 << 40}[unit]
	if mult == 0 {
		return 0, fmt.Errorf("unknown unit %q", unit)
	}
	return int64(n * mult), nil
}

func (s *Server) settingSize(full string) int64 {
	n, err := ParseSize(s.Setting(full))
	if err != nil {
		s.settings.mu.RLock()
		f := s.settings.fields[full]
		s.settings.mu.RUnlock()
		if f != nil {
			n, _ = ParseSize(f.Default)
		}
	}
	return n
}

// refreshLive re-parses the settings used on every request.
func (s *Server) refreshLive() {
	l := &liveSettings{
		name:    s.Setting("general.name"),
		baseURL: strings.TrimRight(s.Setting("general.base_url"), "/"),
		smtp: SMTPConfig{Host: s.Setting("email.smtp_host"), User: s.Setting("email.smtp_user"),
			Password: s.Setting("email.smtp_password"), From: s.Setting("email.smtp_from")},
		diskReserve: s.settingSize("general.disk_reserve"),
	}
	if l.name == "" {
		l.name = "Talanor"
	}
	l.smtp.Port, _ = strconv.Atoi(s.Setting("email.smtp_port"))
	var err error
	if l.trusted, err = ParseTrustedProxies(s.Setting("general.trusted_proxies")); err != nil {
		l.trusted, _ = ParseTrustedProxies(DefaultTrustedProxies)
	}
	s.settings.live.Store(l)
}

func (s *Server) live() *liveSettings { return s.settings.live.Load() }

// name is the workspace name.
func (s *Server) name() string { return s.live().name }

// smtp is the smarthost configuration.
func (s *Server) smtp() SMTPConfig { return s.live().smtp }

// configuredBaseURL is the administrator's server address ("" = derived
// from each request).
func (s *Server) configuredBaseURL() string { return s.live().baseURL }

// restartPending lists the settings changed since the start that only
// apply after a restart.
func (s *Server) restartPending() []string {
	st := &s.settings
	st.mu.RLock()
	defer st.mu.RUnlock()
	var out []string
	for _, sec := range st.sections {
		for _, f := range sec.Fields {
			full := sec.ID + "." + f.Key
			if f.Restart && st.valueLocked(full) != st.boot[full] {
				out = append(out, sec.Title+": "+f.Label)
			}
		}
	}
	if pathPrefix(st.valueLocked("general.base_url")) != s.prefix {
		out = append(out, "General: path of the server address")
	}
	disabled := s.disabledModules()
	for _, m := range s.modules {
		if want := m.Required || !disabled[m.ID]; want != m.Enabled {
			out = append(out, "Apps: "+m.Name+map[bool]string{true: " on", false: " off"}[want])
		}
	}
	return out
}

func pathPrefix(base string) string {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil {
		return ""
	}
	return strings.TrimRight(u.Path, "/")
}

func (s *Server) sectionByID(id string) *SettingsSection {
	s.settings.mu.RLock()
	defer s.settings.mu.RUnlock()
	for _, sec := range s.settings.sections {
		if sec.ID == id {
			return sec
		}
	}
	return nil
}

func (s *Server) settingsSections() []*SettingsSection {
	s.settings.mu.RLock()
	defer s.settings.mu.RUnlock()
	return append([]*SettingsSection(nil), s.settings.sections...)
}

// --- the core's settings ---

func validBaseURL(v string) error {
	if v == "" {
		return nil
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("enter the full address, like https://cloud.example.com")
	}
	return nil
}

func (s *Server) coreSettings() {
	s.addSettingsSection(SettingsSection{ID: "general", Title: "General", Order: 10,
		Description: "The workspace and how the server is reached.",
		Fields: []SettingField{
			{Key: "name", Label: "Workspace name", Default: "Talanor",
				Help: "Shown in the app bar, the apps, emails and authenticator apps.",
				Validate: func(v string) error {
					if v == "" {
						return errors.New("must not be empty")
					}
					return nil
				}},
			{Key: "base_url", Label: "Server address", Placeholder: "https://cloud.example.com", Validate: validBaseURL,
				Help: "The public address, used in emailed links (password resets, invitations). Empty: taken from each request, and emails with links are off. A changed path (like /cloud) takes effect after a restart."},
			{Key: "trusted_proxies", Label: "Trusted reverse proxies", Type: SettingList, Default: DefaultTrustedProxies,
				Help:     "Addresses or networks whose X-Forwarded-For/-Host/-Proto headers are believed (also for PROXY headers of incoming mail). \"none\" trusts no one.",
				Validate: func(v string) error { _, err := ParseTrustedProxies(v); return err }},
			{Key: "disk_reserve", Label: "Free disk space to keep", Type: SettingSize, Default: "256 MB",
				Help: "Uploads that would leave less free space on the data disk are refused (\"off\" disables the check)."},
			{Key: "rescan", Label: "Rescan interval", Type: SettingDuration, Default: "15m", Restart: true,
				Help: "How often the data folders are scanned for changes made outside the server (0 = only at startup)."},
		}})
	s.addSettingsSection(SettingsSection{ID: "files", Title: "Files", Order: 15,
		Description: "Deleted files and earlier versions of changed files. Both only use free space of a user's quota: when space is needed, the oldest go first. They do not count as used space.",
		Fields: []SettingField{
			{Key: "trash_days", Label: "Keep deleted files for (days)", Type: SettingNumber, Default: "30", Validate: notNegative,
				Help: "Deleted files and folders go to the trash, where their owner can restore them. 0 deletes them right away."},
			{Key: "version_days", Label: "Keep earlier versions for (days)", Type: SettingNumber, Default: "365", Validate: notNegative,
				Help: "When a file is changed, its previous content is kept as a version (many for the last hours, one per day for a month, then one per week). 0 keeps no versions."},
		}})
	s.addSettingsSection(SettingsSection{ID: "email", Title: "Outgoing email", Order: 20,
		Description: "The SMTP server (smarthost) that sends password resets, device notifications, invitations and the Mail app's messages to other domains.",
		Fields: []SettingField{
			{Key: "smtp_host", Label: "SMTP server", Placeholder: "mail.smtp2go.com"},
			{Key: "smtp_port", Label: "Port", Type: SettingNumber, Default: "587", Help: "465 uses TLS from the start, other ports STARTTLS."},
			{Key: "smtp_user", Label: "User name"},
			{Key: "smtp_password", Label: "Password", Type: SettingPassword},
			{Key: "smtp_from", Label: "Sender", Placeholder: "Cloud <cloud@example.com>",
				Help: "The From address of the server's own emails.",
				Validate: func(v string) error {
					if v == "" {
						return nil
					}
					_, err := parseAddress(v)
					return err
				}},
		},
		Action: func(r *http.Request, sess *Session, action string) (string, error) {
			if action != "test" {
				return "", errors.New("unknown action")
			}
			to := strings.TrimSpace(r.FormValue("to"))
			if to == "" {
				return "", errors.New("enter an address for the test email")
			}
			if !s.smtp().enabled() {
				return "", errors.New("set the SMTP server and the sender first")
			}
			if err := s.sendMail(to, s.name()+": test email", "This is a test email from "+s.name()+". Sending works.\n"); err != nil {
				return "", fmt.Errorf("sending failed: %v", err)
			}
			return "The test email was sent to " + to + ".", nil
		},
		Extra: func(r *http.Request, sess *Session) template.HTML {
			to := sess.User.Email
			return template.HTML(`<div class="card"><h2>Send a test email</h2><form method="post" class="row">` +
				`<input type="hidden" name="csrf" value="` + template.HTMLEscapeString(sess.CSRF) + `"><input type="hidden" name="action" value="test">` +
				`<input type="email" name="to" value="` + template.HTMLEscapeString(to) + `" placeholder="you@example.com" required style="flex:1">` +
				`<button class="btn light" type="submit">Send</button></form></div>`)
		}})
}

// applyOverrides takes the values fixed from outside: cfg.Overrides (from
// the old flags and environment variables) are also stored when nothing is
// stored yet, so removing the flag later keeps the value. The old Config
// fields (tests, embedding) only override.
func (s *Server) applyOverrides(cfg Config) error {
	ov := map[string]string{}
	set := func(k, v string) {
		if v != "" {
			ov[k] = v
		}
	}
	set("general.name", cfg.Name)
	set("general.base_url", strings.TrimRight(cfg.BaseURL, "/"))
	if cfg.TrustedProxies != nil {
		var parts []string
		for _, p := range cfg.TrustedProxies {
			parts = append(parts, p.String())
		}
		if len(parts) == 0 {
			parts = []string{"none"}
		}
		ov["general.trusted_proxies"] = strings.Join(parts, ", ")
	}
	if cfg.DiskReserve != 0 {
		ov["general.disk_reserve"] = strconv.FormatInt(cfg.DiskReserve, 10)
	}
	if cfg.RescanInterval != 0 {
		ov["general.rescan"] = cfg.RescanInterval.String()
	}
	set("email.smtp_host", cfg.SMTP.Host)
	if cfg.SMTP.Port != 0 {
		ov["email.smtp_port"] = strconv.Itoa(cfg.SMTP.Port)
	}
	set("email.smtp_user", cfg.SMTP.User)
	set("email.smtp_password", cfg.SMTP.Password)
	set("email.smtp_from", cfg.SMTP.From)
	if cfg.ACME {
		ov["certificates.acme"] = "1"
	}
	for k, v := range cfg.Overrides {
		ov[k] = v
		if _, ok := s.settings.stored[k]; !ok {
			if _, err := s.db.Exec(`INSERT OR IGNORE INTO config(key, value) VALUES(?, ?)`, settingPrefix+k, v); err != nil {
				return err
			}
			s.settings.stored[k] = v
		}
	}
	s.settings.overrides = ov
	return nil
}

func notNegative(v string) error {
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n < 0 {
		return errors.New("must not be negative")
	}
	return nil
}
