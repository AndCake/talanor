// Package mail is the Mail module: it receives mail for one domain over
// SMTP (usually behind a relay such as HAProxy on a VPS that adds a PROXY
// protocol header), checks SPF, DKIM and DMARC, stores messages per user
// in mailboxes that follow the IMAP model (UIDs, UIDVALIDITY, modseq), and
// offers a web mail client. Outgoing mail goes through the server's SMTP
// smarthost (-smtp-host, e.g. smtp2go), which also signs it with DKIM.
//
// Every full account receives mail as username@domain; aliases point other
// addresses at an account (talanor mail alias add). Limited accounts have
// no mailbox.
package mail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"embed"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"talanor/internal/server"
)

//go:embed assets
var assets embed.FS

const appPath = "/apps/mail/"

// IconSVG is the app bar icon (an envelope).
const IconSVG = `<rect x="3" y="5.5" width="18" height="13" rx="2"/><path d="m3.8 7 8.2 6 8.2-6"/>`

// Resolver is the DNS lookups the module needs (net.Resolver has them).
type Resolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
	LookupAddr(ctx context.Context, addr string) ([]string, error)
}

// Options configure the Mail module.
type Options struct {
	// Domain is the mail domain (example.com). Without it the module only
	// keeps its tables (aliases can be prepared) and receives nothing.
	Domain string
	// Hostname is the name of the MX host (EHLO name, certificate);
	// defaults to mx.<Domain>.
	Hostname string
	// Listen is the address of the SMTP listener for incoming mail
	// (127.0.0.1:2525); empty means no listener.
	Listen string
	// ProxyProtocol makes the listener expect a PROXY protocol (v1 or v2)
	// header from a trusted proxy on every connection, carrying the real
	// client address. Connections without one are closed.
	ProxyProtocol bool
	// TLSCert and TLSKey enable STARTTLS (files are re-read when they
	// change); IMAP uses them too.
	TLSCert, TLSKey string
	// IMAPListen is the address of the IMAP listener for mail programs
	// (127.0.0.1:1143); empty means no IMAP. ProxyProtocol applies to it
	// as well.
	IMAPListen string
	// IMAPTLS makes the IMAP listener speak TLS right away (IMAPS, port
	// 993 style) with TLSCert/TLSKey. Without it the listener is plain
	// IMAP with STARTTLS (when there is a certificate).
	IMAPTLS bool
	// IMAPPublic is the address mail programs connect to (host or
	// host:port, through the relay), shown in the web client; empty means
	// <Hostname>:993.
	IMAPPublic string
	// SubmitListen is the address of the SMTP submission listener for mail
	// programs (127.0.0.1:1587); empty means none. SubmitTLS and
	// SubmitPublic work like their IMAP counterparts (default port 465).
	SubmitListen string
	SubmitTLS    bool
	SubmitPublic string
	// MaxSize is the largest message accepted (default 25 MiB).
	MaxSize int64
	// DNSBL are DNS block lists (zones) checked for every client address.
	DNSBL []string
	// JunkScore is the spam score from which mail goes to Junk (default 4).
	JunkScore float64
	// Greylist asks unknown senders to retry later (greylist.go).
	Greylist bool
	// SPFInclude is the include: the domain's SPF record should contain
	// for the smarthost (spf.smtp2go.com); only used by the DNS check.
	SPFInclude string
	// Resolver overrides DNS lookups (tests).
	Resolver Resolver
}

// Module is the Mail module.
type Module struct {
	h     *server.Host
	st    *store
	hub   *hub
	opts  Options
	fixed bool // options given to New (tests), not from the settings
	res   Resolver
	rate  rateLimiter
	bayes bayes // the learned junk filter

	sendMu      sync.Mutex    // one outbox run at a time
	kick        chan struct{} // starts an outbox run
	listenMu    sync.Mutex
	addr        net.Addr // the SMTP listener's address once it runs (tests)
	ready       chan struct{}
	imapAddr    net.Addr // the IMAP listener's address once it runs (tests)
	imapReady   chan struct{}
	imapConns   map[int64]int // open IMAP sessions per user
	submitAddr  net.Addr      // the submission listener's address once it runs (tests)
	submitReady chan struct{}
	tlsOnce     sync.Once
	tlsConf     *tls.Config // see tlsConfig
}

// New returns the Mail module. Without options it takes them from the
// administration's settings (section "mail") at startup.
func New(opts ...Options) server.Module {
	m := &Module{kick: make(chan struct{}, 1), ready: make(chan struct{}), imapReady: make(chan struct{}), submitReady: make(chan struct{}), imapConns: map[int64]int{}}
	if len(opts) > 0 {
		m.opts, m.fixed = opts[0], true
		m.normalize()
	}
	return m
}

func (m *Module) normalize() {
	o := &m.opts
	o.Domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(o.Domain), "."))
	if o.Hostname == "" && o.Domain != "" {
		o.Hostname = "mx." + o.Domain
	}
	o.Hostname = strings.ToLower(strings.TrimSuffix(o.Hostname, "."))
	if o.MaxSize <= 0 {
		o.MaxSize = 25 << 20
	}
	m.res = o.Resolver
	if m.res == nil {
		m.res = net.DefaultResolver
	}
}

// spfInclude is the include: the SPF record needs for the smarthost.
func (m *Module) spfInclude() string {
	if m.opts.SPFInclude != "" || m.fixed {
		return m.opts.SPFInclude
	}
	if strings.Contains(strings.ToLower(m.h.Setting("email.smtp_host")), "smtp2go") {
		return "spf.smtp2go.com"
	}
	return ""
}

func (m *Module) Info() server.ModuleInfo {
	return server.ModuleInfo{ID: "mail", Name: "Mail",
		Description: "Email for the server's domain: receiving over SMTP with SPF/DKIM/DMARC checks, web mail, sending through the SMTP smarthost"}
}

// Domain is the configured mail domain ("" when mail is off).
func (m *Module) Domain() string { return m.opts.Domain }

func (m *Module) Init(h *server.Host) error {
	if err := h.Migrate(schema...); err != nil {
		return err
	}
	m.h, m.hub = h, newHub()
	m.st = &store{db: h.DB(), h: h}
	m.addSettings()
	if !m.fixed {
		m.opts = Options{Domain: h.Setting("domain"), Hostname: h.Setting("hostname"), Listen: h.Setting("listen"),
			ProxyProtocol: h.SettingBool("proxy_protocol"), TLSCert: h.Setting("tls_cert"), TLSKey: h.Setting("tls_key"),
			MaxSize: h.SettingSize("max_size"), DNSBL: server.SplitList(h.Setting("dnsbl")),
			IMAPListen: h.Setting("imap_listen"), IMAPTLS: h.SettingBool("imap_tls"),
			SubmitListen: h.Setting("submit_listen"), SubmitTLS: h.SettingBool("submit_tls")}
		m.normalize()
	}
	if m.opts.Domain == "" {
		h.Logf("no mail domain set (Administration → Mail); mail is off")
		h.Inactive("No mail domain set. Set one in Administration → Mail and restart the server.")
		return nil
	}
	h.AddUsage(m.st.usage)
	m.initInvites()
	h.AddNav(server.NavItem{Title: "Mail", Icon: IconSVG, Path: appPath, Order: 15})
	h.AddSearch(server.SearchProvider{ID: "mail", Title: "Mail", Order: 20, Search: m.searchProvider})
	m.addDashboard(h)
	h.Handle("/apps/mail", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, h.URL(appPath), http.StatusMovedPermanently)
	})
	h.HandlePrefix(appPath+"api/", m.serveAPI)
	h.HandlePrefix(appPath, m.serveApp)
	h.Events().Subscribe(server.EventUserDeleted, func(ev server.Event) { m.hub.kick(ev.UserID) })
	if m.opts.Listen != "" {
		h.Background("smtp", m.runSMTP)
	}
	if m.opts.IMAPListen != "" {
		h.Background("imap", m.runIMAP)
	}
	if m.opts.SubmitListen != "" {
		h.Background("submission", m.runSubmission)
	}
	h.Background("outbox", func(ctx context.Context) {
		for {
			select {
			case <-ctx.Done():
				return
			case <-m.kick:
				m.processOutbox(ctx)
			}
		}
	})
	h.Every(time.Minute, func(context.Context) { m.kickOutbox() })
	h.Every(time.Hour, func(context.Context) { m.cleanup() })
	return nil
}

// ListenAddr waits until the SMTP listener runs and returns its address.
func (m *Module) ListenAddr(timeout time.Duration) net.Addr {
	select {
	case <-m.ready:
	case <-time.After(timeout):
		return nil
	}
	m.listenMu.Lock()
	defer m.listenMu.Unlock()
	return m.addr
}

func (m *Module) kickOutbox() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// cleanup empties Trash and Junk (30 days) and drops stale uploads.
func (m *Module) cleanup() {
	cutoff := time.Now().Add(-30 * 24 * time.Hour).Unix()
	if err := m.st.purgeOld(cutoff); err != nil {
		m.h.Logf("cleanup: %v", err)
	}
	m.cleanupGreylist()
	m.bayes.prune(m.st)
	m.st.db.Exec(`DELETE FROM mail_uploads WHERE created < ?`, time.Now().Add(-24*time.Hour).Unix())
}

// tlsConfig is the TLS configuration of the SMTP, IMAP and submission
// listeners (nil without a certificate): the certificate files from the
// settings while they load and are not expired, otherwise one from Let's
// Encrypt for the MX host name (Administration → Certificates), which the
// core gets and renews.
func (m *Module) tlsConfig() *tls.Config {
	m.tlsOnce.Do(func() {
		var files *certReloader
		if m.opts.TLSCert != "" {
			files = &certReloader{cert: m.opts.TLSCert, key: m.opts.TLSKey}
			if c, err := files.get(nil); err != nil {
				m.h.Logf("TLS certificate files: %v", err)
			} else if certExpired(c) {
				m.h.Logf("TLS certificate %s has expired", m.opts.TLSCert)
			}
		}
		var acmeOnce sync.Once
		var acmeGet func(*tls.ClientHelloInfo) (*tls.Certificate, error)
		useACME := func() func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			acmeOnce.Do(func() { acmeGet = m.h.Certificate(m.opts.Hostname) })
			return acmeGet
		}
		if !m.h.CertificatesEnabled() {
			if files == nil {
				return
			}
			useACME = func() func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return nil }
		} else if c, err := files.getOK(); err != nil || certExpired(c) {
			useACME() // missing or outdated: start getting one now
		}
		m.tlsConf = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			var ferr error
			if files != nil {
				c, err := files.get(hello)
				if err == nil && !certExpired(c) {
					return c, nil
				}
				ferr = err
				if err == nil {
					ferr = errors.New("the certificate has expired")
				}
			}
			if get := useACME(); get != nil {
				return get(hello)
			}
			return nil, ferr
		}}
	})
	return m.tlsConf
}

func certExpired(c *tls.Certificate) bool {
	leaf := c.Leaf
	if leaf == nil && len(c.Certificate) > 0 {
		leaf, _ = x509.ParseCertificate(c.Certificate[0])
	}
	return leaf != nil && time.Now().After(leaf.NotAfter)
}

// getOK is get for a reloader that may be nil.
func (c *certReloader) getOK() (*tls.Certificate, error) {
	if c == nil {
		return nil, errors.New("no certificate files")
	}
	return c.get(nil)
}

// certReloader serves the STARTTLS certificate and re-reads the files
// when they change (certificates renewed by an ACME client).
type certReloader struct {
	cert, key string
	mu        sync.Mutex
	loaded    *tls.Certificate
	mtime     time.Time
	checked   time.Time
}

func (c *certReloader) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded != nil && time.Since(c.checked) < time.Minute {
		return c.loaded, nil
	}
	c.checked = time.Now()
	st, err := os.Stat(c.cert)
	if err == nil && c.loaded != nil && st.ModTime().Equal(c.mtime) {
		return c.loaded, nil
	}
	cert, err := tls.LoadX509KeyPair(c.cert, c.key)
	if err != nil {
		if c.loaded != nil {
			return c.loaded, nil
		}
		return nil, err
	}
	c.loaded = &cert
	if st != nil {
		c.mtime = st.ModTime()
	}
	return c.loaded, nil
}

// --- administration (talanor mail alias) ---

// AddAlias delivers mail for address to the account username. A bare
// local part ("info") gets the mail domain appended.
func (m *Module) AddAlias(address, username string) error {
	address = strings.ToLower(strings.TrimSpace(address))
	if !strings.Contains(address, "@") {
		if m.opts.Domain == "" {
			return errors.New("give the full address, or set the mail domain")
		}
		address += "@" + m.opts.Domain
	}
	local, domain, _ := strings.Cut(address, "@")
	if local == "" || strings.ContainsAny(local, " <>\"+") || domain == "" || strings.Contains(domain, "@") {
		return fmt.Errorf("invalid address %q", address)
	}
	if m.opts.Domain != "" && domain != m.opts.Domain {
		return fmt.Errorf("%s is not in the mail domain %s", address, m.opts.Domain)
	}
	u, err := m.h.UserByName(username)
	if err != nil {
		return fmt.Errorf("no user %q", username)
	}
	if u.Limited {
		return fmt.Errorf("%s is a chat-only member without a mailbox", username)
	}
	return m.st.addAlias(address, u.ID)
}

// DeleteAlias removes an alias.
func (m *Module) DeleteAlias(address string) error {
	address = strings.ToLower(strings.TrimSpace(address))
	if !strings.Contains(address, "@") && m.opts.Domain != "" {
		address += "@" + m.opts.Domain
	}
	ok, err := m.st.deleteAlias(address)
	if err == nil && !ok {
		err = fmt.Errorf("no alias %s", address)
	}
	return err
}

// Aliases lists the aliases as (address, username) pairs.
func (m *Module) Aliases() ([][2]string, error) {
	list, err := m.st.aliases()
	if err != nil {
		return nil, err
	}
	var out [][2]string
	for _, a := range list {
		name := "?"
		if u, err := m.h.UserByID(a.UserID); err == nil {
			name = u.Username
		}
		out = append(out, [2]string{a.Address, name})
	}
	return out, nil
}

// searchProvider finds messages for the search page (all mailboxes but
// Junk and Trash, newest first).
func (m *Module) searchProvider(ctx context.Context, u *server.User, q string, limit int) ([]server.SearchResult, error) {
	msgs, _, err := m.st.search(u.ID, 0, q, cursor{}, limit)
	if err != nil {
		return nil, err
	}
	loc := m.h.UserTimezone(u)
	out := make([]server.SearchResult, 0, len(msgs))
	for _, s := range msgs {
		from := s.From.Name
		if from == "" {
			from = s.From.Email
		}
		subject := s.Subject
		if subject == "" {
			subject = "(no subject)"
		}
		out = append(out, server.SearchResult{
			Title:   subject,
			Subline: from + " · " + time.Unix(s.Date, 0).In(loc).Format("2 Jan 2006"),
			Snippet: server.SearchSnippet(s.Snippet, q, 160),
			Link:    appPath + "#box/" + strconv.FormatInt(s.Mailbox, 10) + "/" + strconv.FormatInt(s.ID, 10),
			Time:    s.Date,
		})
	}
	return out, nil
}
