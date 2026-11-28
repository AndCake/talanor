package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

// Certificates from Let's Encrypt (or another ACME CA without external
// account binding), turned on in Administration → Certificates. talanor
// gets and renews them itself (golang.org/x/crypto/acme/autocert) for:
//
//   - the host of the server address, when the main listener serves HTTPS
//     itself (`talanor serve -acme`, Config.ACME);
//   - names modules ask for with Host.Certificate (the mail module's MX
//     host name for STARTTLS, IMAPS and submission).
//
// The CA checks the names with HTTP-01 (http://<name>/.well-known/acme-
// challenge/…, answered by the main handler on any listener and by the
// plain HTTP listener `-http :80`) or TLS-ALPN-01 (port 443, when talanor
// serves HTTPS there). Keys, certificates and the account live in
// data/certs. Certificates are renewed 30 days before they expire.
//
// autocert itself retries a failed order on every handshake; a failing
// name (e.g. port 80 not reachable) would hit the CA's rate limits (5
// failed validations per name and hour). certManager waits between
// attempts instead (certBackoff) and gets the certificates in the
// background, so handshakes rarely wait for the CA.

const certsDir = "certs"

// certRefresh is how often the background loop looks at certificates it
// has (to show their expiry and notice failed renewals).
const certRefresh = 12 * time.Hour

// setupHostLimit caps the names accepted while no server address is set
// (first start with -acme): anyone can point a name at the server.
const setupHostLimit = 3

type certManager struct {
	s    *Server
	m    *autocert.Manager
	http http.Handler // HTTP-01 challenges, then fallback
	web  bool         // the main listener serves HTTPS itself
	wake chan struct{}

	mu     sync.Mutex
	hosts  map[string]bool // names asked for by modules
	setup  map[string]bool // names accepted while no server address is set
	status map[string]*certStatus
}

// certStatus is what the administration shows per name.
type certStatus struct {
	Host    string
	Expires time.Time // zero: no certificate yet
	Issuer  string
	Err     string // last attempt failed
	Tried   time.Time
	fails   int
	next    time.Time // no new attempt before (after failures)
}

func certBackoff(fails int) time.Duration {
	d := 5 * time.Minute
	for i := 1; i < fails && d < 6*time.Hour; i++ {
		d *= 2
	}
	return min(d, 6*time.Hour)
}

func validACMEDirectory(v string) error {
	if v == "" {
		return nil
	}
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("enter the https:// address of the ACME directory")
	}
	return nil
}

func (s *Server) certSettings() {
	s.addSettingsSection(SettingsSection{ID: "certificates", Title: "Certificates", Order: 15,
		Description: "TLS certificates from Let's Encrypt, got and renewed by the server itself.",
		Fields: []SettingField{
			{Key: "acme", Label: "Get certificates from Let's Encrypt", Type: SettingBool, Restart: true,
				Help: "For the server address when talanor serves HTTPS itself (talanor serve -listen :443 -acme), and for the mail host name when no certificate files are set in Mail or they are missing or expired. " +
					"Let's Encrypt checks each name by fetching http://<name>/.well-known/acme-challenge/… (port 80 must reach this server: talanor serve -http :80, or a reverse proxy / relay that forwards that path) or, for the server address, over HTTPS on port 443. " +
					"Turning this on accepts the Let's Encrypt Subscriber Agreement (letsencrypt.org/repository)."},
			{Key: "email", Label: "Contact address", Placeholder: "admin@example.com", Restart: true,
				Help: "Given to Let's Encrypt for the account (optional; problems with the account).",
				Validate: func(v string) error {
					if v != "" && (!strings.Contains(v, "@") || strings.ContainsAny(v, " <>")) {
						return errors.New("enter an email address")
					}
					return nil
				}},
			{Key: "directory", Label: "ACME server", Placeholder: acme.LetsEncryptURL, Restart: true, Validate: validACMEDirectory,
				Help: "Empty: Let's Encrypt. For trying things out without its rate limits, the staging server https://acme-staging-v02.api.letsencrypt.org/directory (browsers don't trust its certificates)."},
		},
		Extra:  s.certAdminExtra,
		Action: s.certAdminAction,
	})
}

// initCerts sets up the certificate manager when certificates are on.
func (s *Server) initCerts() error {
	if s.Setting("certificates.acme") != "1" {
		if s.cfg.ACME {
			return errors.New("-acme needs Let's Encrypt certificates on (Administration → Certificates)")
		}
		return nil
	}
	c := &certManager{s: s, web: s.cfg.ACME, wake: make(chan struct{}, 1),
		hosts: map[string]bool{}, setup: map[string]bool{}, status: map[string]*certStatus{}}
	c.m = &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		Cache:      autocert.DirCache(filepath.Join(s.cfg.DataDir, certsDir)),
		HostPolicy: c.policy,
		Email:      s.Setting("certificates.email"),
	}
	if dir := s.Setting("certificates.directory"); dir != "" {
		c.m.Client = &acme.Client{DirectoryURL: dir}
	}
	// HTTPHandler also turns HTTP-01 on (otherwise only TLS-ALPN-01).
	c.http = c.m.HTTPHandler(http.HandlerFunc(s.redirectHTTPS))
	s.certs = c
	if c.web && !strings.HasPrefix(s.configuredBaseURL(), "https://") && s.configuredBaseURL() != "" {
		s.log.Printf("certificates: the server address %s is not https://; set it in Administration → General", s.configuredBaseURL())
	}
	return nil
}

// webHost is the host of the server address ("" when none is set).
func (s *Server) webHost() string {
	u, err := url.Parse(s.configuredBaseURL())
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func normHost(h string) string { return strings.TrimSuffix(strings.ToLower(h), ".") }

// policy decides which names certificates may be requested for.
func (c *certManager) policy(_ context.Context, host string) error {
	host = normHost(host)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hosts[host] {
		return nil
	}
	if c.web {
		if wh := c.s.webHost(); wh != "" {
			if wh == host {
				return nil
			}
		} else if c.setup[host] || len(c.setup) < setupHostLimit {
			// First start: the server address is set on the setup page,
			// reached over HTTPS under the name the browser asks for.
			c.setup[host] = true
			return nil
		}
	}
	return fmt.Errorf("%q is not a host name of this server (Administration → General → Server address)", host)
}

// wanted are the names the background loop keeps certificates for.
func (c *certManager) wanted() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for h := range c.hosts {
		out = append(out, h)
	}
	if c.web {
		if wh := c.s.webHost(); wh != "" && !c.hosts[wh] {
			out = append(out, wh)
		}
	}
	sort.Strings(out)
	return out
}

func (c *certManager) kick() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// getCertificate serves handshakes. TLS-ALPN-01 challenges go straight to
// autocert; names without a certificate wait for the CA only when the
// last attempt is long enough ago.
func (c *certManager) getCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if slices.Contains(hello.SupportedProtos, acme.ALPNProto) {
		return c.m.GetCertificate(hello)
	}
	if hello.ServerName == "" {
		// Clients connecting by IP address (or without SNI) get the
		// server address's certificate.
		wh := c.s.webHost()
		if wh == "" || !c.web {
			return nil, errors.New("no server name in the TLS handshake")
		}
		h := *hello
		h.ServerName = wh
		hello = &h
	}
	host := normHost(hello.ServerName)
	if err := c.policy(context.Background(), host); err != nil {
		return nil, err
	}
	c.mu.Lock()
	st := c.statusLocked(host)
	if st.Expires.IsZero() && time.Now().Before(st.next) {
		msg := st.Err
		c.mu.Unlock()
		return nil, fmt.Errorf("no certificate for %s yet: %s", host, msg)
	}
	c.mu.Unlock()
	cert, err := c.m.GetCertificate(hello)
	c.record(host, cert, err)
	return cert, err
}

func (c *certManager) statusLocked(host string) *certStatus {
	st := c.status[host]
	if st == nil {
		st = &certStatus{Host: host}
		c.status[host] = st
	}
	return st
}

func (c *certManager) record(host string, cert *tls.Certificate, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.statusLocked(host)
	now := time.Now()
	st.Tried = now
	if err != nil {
		st.fails++
		st.Err = err.Error()
		st.next = now.Add(certBackoff(st.fails))
		c.s.log.Printf("certificates: %s: %v (next attempt %s)", host, err, st.next.Format("15:04"))
		return
	}
	leaf := cert.Leaf
	if leaf == nil && len(cert.Certificate) > 0 {
		leaf, _ = x509.ParseCertificate(cert.Certificate[0])
	}
	if leaf != nil {
		if st.Expires.IsZero() || !leaf.NotAfter.Equal(st.Expires) {
			c.s.log.Printf("certificates: %s valid until %s", host, leaf.NotAfter.Format("2006-01-02"))
		}
		st.Expires = leaf.NotAfter
		st.Issuer = leaf.Issuer.CommonName
		if len(leaf.Issuer.Organization) > 0 {
			st.Issuer = leaf.Issuer.Organization[0] + " " + leaf.Issuer.CommonName
		}
		if now.After(leaf.NotAfter) {
			st.Err = "expired; renewing failed so far"
			return
		}
	}
	st.Err, st.fails, st.next = "", 0, time.Time{}
}

// obtain gets (or loads) the certificate for host outside a handshake.
func (c *certManager) obtain(host string) {
	// An ECDSA capable hello, so the same (ECDSA) certificate as for
	// browsers is fetched.
	hello := &tls.ClientHelloInfo{
		ServerName:       host,
		CipherSuites:     []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
		SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256},
		SupportedCurves:  []tls.CurveID{tls.CurveP256},
	}
	c.getCertificate(hello)
}

// run keeps the wanted certificates: missing ones are fetched (with
// backoff after failures), existing ones looked at twice a day.
func (c *certManager) run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	first := time.NewTimer(2 * time.Second) // let the listeners start (HTTP-01, TLS-ALPN-01)
	defer first.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-first.C:
		case <-t.C:
		case <-c.wake:
		}
		now := time.Now()
		for _, h := range c.wanted() {
			c.mu.Lock()
			st := c.statusLocked(h)
			due := (st.Expires.IsZero() && !now.Before(st.next)) ||
				(!st.Expires.IsZero() && now.Sub(st.Tried) >= certRefresh) ||
				(!st.Expires.IsZero() && st.Err != "" && !now.Before(st.next))
			c.mu.Unlock()
			if due && ctx.Err() == nil {
				c.obtain(h)
			}
		}
	}
}

// problem is a short warning for the overview ("" when all is well).
func (c *certManager) problem() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, st := range c.status {
		switch {
		case st.Expires.IsZero() && st.Err != "":
			return "No certificate for " + st.Host + " yet"
		case !st.Expires.IsZero() && time.Until(st.Expires) < 14*24*time.Hour:
			return "The certificate for " + st.Host + " expires on " + st.Expires.Format("2006-01-02")
		}
	}
	return ""
}

func (c *certManager) snapshot() []certStatus {
	names := c.wanted()
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := map[string]bool{}
	var out []certStatus
	for _, h := range names {
		seen[h] = true
		out = append(out, *c.statusLocked(h))
	}
	for h, st := range c.status {
		if !seen[h] && (!st.Expires.IsZero() || c.setup[h]) {
			out = append(out, *st)
		}
	}
	return out
}

// --- HTTP ---

// isACMEChallenge reports whether r asks for an HTTP-01 token; those are
// answered before the normal routing (always at the root of the host,
// whatever the server address's path).
func (s *Server) isACMEChallenge(r *http.Request) bool {
	return s.certs != nil && strings.HasPrefix(r.URL.Path, "/.well-known/acme-challenge/")
}

// redirectHTTPS sends plain HTTP requests to the HTTPS address.
func (s *Server) redirectHTTPS(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if base := s.configuredBaseURL(); strings.HasPrefix(base, "https://") {
		if u, err := url.Parse(base); err == nil {
			host = u.Host
		}
	}
	if host == "" {
		http.Error(w, "use HTTPS", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusPermanentRedirect)
}

// HTTPHandler is the handler for a plain HTTP listener next to the HTTPS
// one (`talanor serve -http :80`): it answers Let's Encrypt's HTTP-01
// challenges and redirects everything else to HTTPS.
func (s *Server) HTTPHandler() http.Handler {
	if s.certs != nil {
		return s.certs.http
	}
	return http.HandlerFunc(s.redirectHTTPS)
}

// TLSConfig is the TLS configuration for serving HTTPS with certificates
// from Let's Encrypt (Config.ACME).
func (s *Server) TLSConfig() (*tls.Config, error) {
	if s.certs == nil || !s.certs.web {
		return nil, errors.New("Let's Encrypt certificates are off")
	}
	return &tls.Config{
		GetCertificate: s.certs.getCertificate,
		NextProtos:     []string{"h2", "http/1.1", acme.ALPNProto},
		MinVersion:     tls.VersionTLS12,
	}, nil
}

// --- administration ---

func (s *Server) certAdminExtra(r *http.Request, sess *Session) template.HTML {
	var b strings.Builder
	b.WriteString(`<div class="card"><h2>Certificates</h2>`)
	if s.certs == nil {
		b.WriteString(`<p class="muted">Off. Turn on "Get certificates from Let's Encrypt" above and restart the server.</p></div>`)
		return template.HTML(b.String())
	}
	list := s.certs.snapshot()
	if len(list) == 0 {
		b.WriteString(`<p class="muted">No certificates needed yet. They are fetched for the server address when talanor serves HTTPS itself (-acme), and for the mail host name when Mail has no certificate files.</p></div>`)
		return template.HTML(b.String())
	}
	esc := template.HTMLEscapeString
	b.WriteString(`<table class="list"><tr><th>Name</th><th>Valid until</th><th>Status</th></tr>`)
	for _, st := range list {
		until, state := "—", "waiting"
		if !st.Expires.IsZero() {
			until = st.Expires.Format("2006-01-02") + ` <span class="muted">(` + esc(st.Issuer) + `)</span>`
			state = `<span class="ok">✓</span> renewed 30 days before it expires`
		}
		if st.Err != "" {
			state = `<span class="todo">!</span> ` + esc(st.Err)
			if !st.next.IsZero() {
				state += ` <span class="muted">(next attempt ` + st.next.Format("15:04") + `)</span>`
			}
		}
		b.WriteString(`<tr><td>` + esc(st.Host) + `</td><td>` + until + `</td><td>` + state + `</td></tr>`)
	}
	b.WriteString(`</table><form method="post" class="row" style="margin-top:12px">` +
		`<input type="hidden" name="csrf" value="` + esc(sess.CSRF) + `"><input type="hidden" name="action" value="retry">` +
		`<button class="btn light" type="submit">Try again now</button></form></div>`)
	return template.HTML(b.String())
}

func (s *Server) certAdminAction(r *http.Request, sess *Session, action string) (string, error) {
	if action != "retry" {
		return "", errors.New("unknown action")
	}
	if s.certs == nil {
		return "", errors.New("Let's Encrypt certificates are off")
	}
	c := s.certs
	c.mu.Lock()
	for _, st := range c.status {
		st.next = time.Time{}
		st.Tried = time.Time{}
	}
	c.mu.Unlock()
	c.kick()
	return "Getting the certificates in the background; reload this page in a minute.", nil
}
