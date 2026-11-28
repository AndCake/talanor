// Package server implements a subset of the Nextcloud server HTTP API
// (status, OCS, login flows, WebDAV files, chunked uploads, previews,
// Notes API, CalDAV and CardDAV) backed by the local file system and SQLite.
package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Version reported to clients. The mobile apps enable features based on it,
// so it should be a reasonably recent Nextcloud release.
const (
	ncVersionMajor  = 30
	ncVersionMinor  = 0
	ncVersionMicro  = 5
	ncVersionString = "30.0.5"
	ncVersionFull   = "30.0.5.1"
)

type Config struct {
	DataDir string
	// BaseURL is the externally visible URL (e.g. https://cloud.example.com).
	// When empty it is derived from each request (honouring X-Forwarded-*).
	BaseURL string
	// Name shown by the clients (theming).
	Name string
	// RescanInterval re-scans all user folders for changes made outside the
	// API. Zero disables periodic rescans (a scan still runs at startup).
	RescanInterval time.Duration
	// SMTP is used for password reset emails (optional).
	SMTP SMTPConfig
	// TrustedProxies are the reverse proxies whose X-Forwarded-For/-Host/
	// -Proto headers are believed. nil means DefaultTrustedProxies.
	TrustedProxies []netip.Prefix
	// DiskReserve is the free disk space uploads must leave on the data
	// disk. 0 means 256 MiB, negative disables the check.
	DiskReserve int64
	Logger      *log.Logger
	// Modules are added to the built-in ones (Files, Calendar, …).
	Modules []Module
	// Overrides fix settings ("email.smtp_host" -> value) from outside,
	// e.g. from the old command line flags; they are stored as well when
	// no value is stored yet. The fields above (Name, BaseURL, SMTP, …)
	// also override the settings when set, without being stored.
	Overrides map[string]string
	// CanRestart tells that the program restarts the server when
	// RestartRequested fires (the admin pages then offer a restart).
	CanRestart bool
	// Version of the program, shown in the administration.
	Version string
	// ACME tells that the main listener serves HTTPS with certificates
	// from Let's Encrypt (TLSConfig, `talanor serve -acme`); it turns the
	// setting certificates.acme on.
	ACME bool
}

type Server struct {
	cfg        Config
	db         *sql.DB
	instanceID string
	secret     string // signs public share cookies
	pwSessions pwSessionStore
	prefix     string // path prefix taken from BaseURL, e.g. "/nextcloud"

	fsMu         sync.Mutex // serializes file system + file metadata changes
	authCache    sync.Map
	basicPWNoted sync.Map    // user id -> last time basic auth with the account password was recorded
	fails        failLimiter // failed login attempts (brute force protection)
	logins       loginStore  // logins waiting for a second factor / grant
	flowStarts   failLimiter // login flow v2 starts per client
	bookings     bookingState
	previewSem   chan struct{}
	ffmpeg       string
	log          *log.Logger
	sysmon       sysMonitor // admin overview: CPU, memory, network

	events       *EventBus
	modules      []ModuleState
	exact        map[string]exactRoute
	prefixes     []prefixRoute
	nav          []NavItem
	fileActions  []FileAction
	newFileTypes []NewFileType
	jobs         []moduleJob
	usage        []func(userID int64) int64 // module storage counted towards quotas
	addrSources  []func(u *User) []string   // users' email addresses (scheduling)
	// memberModules are the modules limited accounts may use.
	memberModules map[string]bool

	settings        settingsStore
	certs           *certManager // nil without Let's Encrypt certificates
	setupMu         sync.Mutex   // first account
	restartOnce     sync.Once
	restart         chan struct{}
	photoKick       chan struct{} // new or changed pictures to index
	notifyOn        bool          // the notifications module is on
	reminders       reminderState
	navBadges       []navBadge // counts shown on app bar icons
	backup          backupState
	textKick        chan struct{} // new or changed files for the search index
	searchProviders []SearchProvider
	dashCards       []DashboardCard // cards modules add to the dashboard
	dashOn          bool            // the dashboard module is on (the start page)
	passkeys        passkeyChallenges
	scanned         chan struct{} // closed after Run's first scan of the files
	scannedOnce     sync.Once
	tiles           *tileFetcher
	vaultOn         bool // Files → Vault is the encrypted vault
}

func New(cfg Config) (*Server, error) {
	if cfg.DataDir == "" {
		cfg.DataDir = "data"
	}
	if cfg.Logger == nil {
		cfg.Logger = log.New(os.Stderr, "", log.LstdFlags)
	}
	if err := os.MkdirAll(filepath.Join(cfg.DataDir, "users"), 0o750); err != nil {
		return nil, err
	}
	db, err := openDB(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, db: db, log: cfg.Logger, previewSem: make(chan struct{}, 4), restart: make(chan struct{}), photoKick: make(chan struct{}, 1), textKick: make(chan struct{}, 1), scanned: make(chan struct{}), tiles: newTileFetcher()}
	s.events = newEventBus(s.log.Printf)
	fail := func(err error) (*Server, error) {
		db.Close()
		return nil, err
	}
	if err := s.loadSettings(); err != nil {
		return fail(err)
	}
	if err := s.applyOverrides(cfg); err != nil {
		return fail(err)
	}
	s.coreSettings()
	s.certSettings()
	s.backupSettings()
	s.refreshLive()
	if base := s.configuredBaseURL(); base != "" {
		if err := validBaseURL(base); err != nil {
			return fail(fmt.Errorf("invalid server address %q", base))
		}
		s.prefix = pathPrefix(base)
	}
	if err := s.initCerts(); err != nil {
		return fail(err)
	}
	s.cfg.RescanInterval, _ = time.ParseDuration(s.Setting("general.rescan"))
	s.instanceID, err = s.configValue("instanceid", func() string {
		return "oc" + randString(10, "abcdefghijklmnopqrstuvwxyz0123456789")
	})
	if err != nil {
		return fail(err)
	}
	if s.secret, err = s.configValue("secret", func() string { return randHex(32) }); err != nil {
		return fail(err)
	}
	if err := s.ensureAdminGroup(); err != nil {
		return fail(err)
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		s.ffmpeg = p
	}
	if err := s.initModules(append(builtinModules(), cfg.Modules...)); err != nil {
		return fail(err)
	}
	return s, nil
}

// RestartRequested fires when an administrator asked for a restart.
func (s *Server) RestartRequested() <-chan struct{} { return s.restart }

func (s *Server) requestRestart() {
	s.restartOnce.Do(func() {
		s.log.Printf("restart requested in the administration")
		close(s.restart)
	})
}

func (s *Server) Close() error { return s.db.Close() }

// Run starts background maintenance (initial scan, periodic rescans and
// cleanup of stale uploads / login flows) until ctx is cancelled.
func (s *Server) Run(ctx context.Context) {
	if s.certs != nil {
		go s.certs.run(ctx)
	}
	go s.backupLoop(ctx)
	s.runJobs(ctx)
	s.rescanAll()
	s.fixDirMtimesOnce()
	s.scannedOnce.Do(func() { close(s.scanned) })
	cleanup := time.NewTicker(time.Hour)
	defer cleanup.Stop()
	var rescan <-chan time.Time
	if s.cfg.RescanInterval > 0 {
		t := time.NewTicker(s.cfg.RescanInterval)
		defer t.Stop()
		rescan = t.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-cleanup.C:
			s.cleanup()
		case <-rescan:
			s.rescanAll()
		}
	}
}

func (s *Server) rescanAll() {
	users, err := s.ListUsers()
	if err != nil {
		s.log.Printf("rescan: %v", err)
		return
	}
	for _, u := range users {
		if err := s.ensureUserDirs(u); err != nil {
			s.log.Printf("rescan %s: %v", u.Username, err)
			continue
		}
		if err := s.scanTree(u, ""); err != nil {
			s.log.Printf("rescan %s: %v", u.Username, err)
		}
	}
}

// fixDirMtimesOnce recomputes all folder mtimes once. Folders used to get
// the current time on every change below them, instead of the newest mtime
// of their contents.
func (s *Server) fixDirMtimesOnce() {
	const key = "dir_mtimes_v1"
	var done string
	if s.db.QueryRow(`SELECT value FROM config WHERE key=?`, key).Scan(&done) == nil {
		return
	}
	users, err := s.ListUsers()
	if err != nil {
		s.log.Printf("folder dates: %v", err)
		return
	}
	for _, u := range users {
		n, err := s.recomputeDirMtimes(u)
		if err != nil {
			s.log.Printf("folder dates %s: %v", u.Username, err)
			return
		}
		s.log.Printf("folder dates %s: updated %d folders", u.Username, n)
	}
	s.db.Exec(`INSERT OR REPLACE INTO config(key, value) VALUES(?, '1')`, key)
}

func (s *Server) cleanup() {
	s.db.Exec(`DELETE FROM login_flows WHERE created < ?`, time.Now().Add(-loginFlowTTL).Unix())
	s.db.Exec(`DELETE FROM direct_links WHERE expires < ?`, time.Now().Unix())
	s.db.Exec(`DELETE FROM password_resets WHERE expires < ?`, time.Now().Unix())
	// Expired shares are removed (they already stopped working at expiry).
	expired, _ := s.loadShares(`expiration > 0 AND expiration + 86400 <= ?`, time.Now().Unix())
	for _, sh := range expired {
		s.deleteShare(sh)
	}
	users, _ := s.ListUsers()
	for _, u := range users {
		s.cleanupUploads(u)
		s.expireHistory(u)
	}
	s.fails.prune()
	s.flowStarts.prune()
	s.logins.prune()
}

// --- HTTP entry point ---

type statusWriter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.n += int64(n)
	return n, err
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	sw := &statusWriter{ResponseWriter: w, status: 200}
	defer func() {
		if rec := recover(); rec != nil {
			s.log.Printf("panic serving %s %s: %v", r.Method, r.URL.Path, rec)
			http.Error(sw, "internal server error", 500)
		}
		s.log.Printf("%s %s %d %dB %s", r.Method, r.URL.RequestURI(), sw.status, sw.n, time.Since(start).Round(time.Millisecond))
	}()
	s.setSecurityHeaders(sw, r)
	if s.isACMEChallenge(r) {
		s.certs.http.ServeHTTP(sw, r)
		return
	}
	s.route(sw, r)
}

func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if s.prefix != "" && (p == s.prefix || strings.HasPrefix(p, s.prefix+"/")) {
		p = p[len(s.prefix):]
	}
	if p == "/index.php" {
		p = "/"
	} else if strings.HasPrefix(p, "/index.php/") {
		p = p[len("/index.php"):]
	}
	r = s.markLimited(r, p)

	switch {
	case p == "/204":
		// Connectivity check of the Android app ("is the internet walled?").
		w.WriteHeader(http.StatusNoContent)
	case p == "/status.php":
		s.handleStatus(w, r)
	case p == "/.well-known/caldav" || p == "/.well-known/carddav":
		http.Redirect(w, r, s.prefix+"/remote.php/dav/", http.StatusMovedPermanently)
	case strings.HasPrefix(p, "/ocs/v1.php/"):
		s.handleOCS(w, r, 1, p[len("/ocs/v1.php"):])
	case strings.HasPrefix(p, "/ocs/v2.php/"):
		s.handleOCS(w, r, 2, p[len("/ocs/v2.php"):])
	case p == "/remote.php/webdav" || strings.HasPrefix(p, "/remote.php/webdav/"):
		s.handleLegacyWebDAV(w, r, p[len("/remote.php/webdav"):])
	case strings.HasPrefix(p, "/remote.php/direct/"):
		s.handleDirect(w, r, p[len("/remote.php/direct/"):])
	case p == "/remote.php/dav" || strings.HasPrefix(p, "/remote.php/dav/"):
		s.handleDAV(w, r, p[len("/remote.php/dav"):])
	case p == "/login/v2":
		s.handleLoginV2Start(w, r)
	case p == "/login/v2/poll":
		s.handleLoginV2Poll(w, r)
	case strings.HasPrefix(p, "/login/v2/flow/"):
		s.handleLoginV2Flow(w, r, p[len("/login/v2/flow/"):])
	case p == "/login/flow":
		s.handleLoginV1(w, r)
	case p == "/core/preview" || p == "/core/preview.png":
		s.handlePreview(w, r)
	case strings.HasPrefix(p, "/apps/files/api/v1/thumbnail/"):
		s.handleLegacyThumbnail(w, r, p[len("/apps/files/api/v1/thumbnail/"):])
	case strings.HasPrefix(p, "/avatar/"):
		s.handleAvatar(w, r, p[len("/avatar/"):])
	case strings.HasPrefix(p, "/s/"):
		s.handlePublicShare(w, r, p[len("/s/"):])
	case strings.HasPrefix(p, "/apps/files_sharing/publicpreview/"):
		s.handlePublicPreview(w, r, p[len("/apps/files_sharing/publicpreview/"):])
	case p == "/public.php/webdav" || strings.HasPrefix(p, "/public.php/webdav/") || strings.HasPrefix(p, "/public.php/dav/files/"):
		s.handlePublicDAV(w, r, p)
	case p == "/login":
		s.handleWebLogin(w, r)
	case p == "/login/passkey":
		s.handlePasskeyLogin(w, r)
	case p == "/settings/passkeys":
		s.handlePasskeyRegister(w, r)
	case p == "/core/passkey.mjs":
		s.handleWebAsset(w, r, "passkey.mjs")
	case p == "/core/theme.css" || p == "/core/theme.js":
		s.handleWebAsset(w, r, p[len("/core/"):])
	case p == "/login/forgot":
		s.handleForgot(w, r)
	case strings.HasPrefix(p, "/login/reset/"):
		s.handleReset(w, r, p[len("/login/reset/"):])
	case p == "/settings/user" || p == "/settings/personal" || p == "/settings":
		s.handleAccount(w, r)
	case p == "/settings/admin" || strings.HasPrefix(p, "/settings/admin/"):
		s.handleAdmin(w, r, strings.Trim(p[len("/settings/admin"):], "/"))
	case p == "/setup":
		s.handleSetup(w, r)
	case p == "/favicon.ico":
		s.handleLogo(w, r)
	case p == "/logout":
		s.handleWebLogout(w, r)
	case p == "/core/img/logo/logo.svg" || strings.HasPrefix(p, "/apps/theming/"):
		s.handleLogo(w, r)
	case p == "/":
		s.handleWebRoot(w, r)
	default:
		if !s.routeModule(w, r, p) {
			http.NotFound(w, r)
		}
	}
}

// baseURL returns the externally visible URL of the server, without trailing slash.
func (s *Server) baseURL(r *http.Request) string {
	if base := s.configuredBaseURL(); base != "" {
		return base
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	// Only a trusted reverse proxy may tell us the public address; anyone
	// else could use it to point generated links at another site.
	if s.trustedProxy(remoteAddr(r)) {
		if p := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])); p == "http" || p == "https" {
			scheme = p
		}
		if h := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0]); h != "" {
			host = h
		}
	}
	return scheme + "://" + host
}

func (s *Server) davRoot() string { return s.prefix + "/remote.php/dav" }

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"installed":       true,
		"maintenance":     false,
		"needsDbUpgrade":  false,
		"version":         ncVersionFull,
		"versionstring":   ncVersionString,
		"edition":         "",
		"productname":     "Nextcloud",
		"extendedSupport": false,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
}
