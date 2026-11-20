package mail

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-smtp"

	"gonext/internal/server"
)

// The SMTP listener for incoming mail (port 25 on the public side). It
// only accepts mail for the configured domain, so it never relays.

const (
	maxRcpts        = 50
	connsPerMinute  = 60  // per client address
	msgsPerHour     = 300 // per client address
	maxBadRcpts     = 10  // unknown recipients before the connection is dropped
	maxSessionCount = 200 // concurrent sessions
)

func (m *Module) runSMTP(ctx context.Context) {
	l, err := net.Listen("tcp", m.opts.Listen)
	if err != nil {
		m.h.Logf("smtp: %v", err)
		return
	}
	if m.opts.ProxyProtocol {
		l = newProxyListener(l, m.h.TrustedProxy, 10*time.Second, prefixLogf(m.h.Logf, "smtp: "))
	}
	srv := smtp.NewServer(&backend{m: m, sem: make(chan struct{}, maxSessionCount)})
	srv.Domain = m.opts.Hostname
	srv.MaxMessageBytes = m.opts.MaxSize
	srv.MaxRecipients = maxRcpts
	srv.ReadTimeout = 5 * time.Minute
	srv.WriteTimeout = 2 * time.Minute
	srv.EnableSMTPUTF8 = true
	srv.ErrorLog = logger{m.h.Logf}
	if m.opts.TLSCert != "" {
		cr := &certReloader{cert: m.opts.TLSCert, key: m.opts.TLSKey}
		if _, err := cr.get(nil); err != nil {
			m.h.Logf("smtp: STARTTLS disabled: %v", err)
		} else {
			srv.TLSConfig = &tls.Config{GetCertificate: cr.get, MinVersion: tls.VersionTLS12}
		}
	}
	m.listenMu.Lock()
	m.addr = l.Addr()
	m.listenMu.Unlock()
	close(m.ready)
	m.h.Logf("receiving mail for @%s on %s (proxy protocol: %v)", m.opts.Domain, l.Addr(), m.opts.ProxyProtocol)
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	if err := srv.Serve(l); err != nil && !errors.Is(err, smtp.ErrServerClosed) && ctx.Err() == nil {
		m.h.Logf("smtp: %v", err)
	}
}

type logger struct{ logf func(string, ...any) }

func (l logger) Printf(format string, v ...any) { l.logf("smtp: "+format, v...) }
func (l logger) Println(v ...any)               { l.logf("smtp: %s", strings.TrimSpace(fmt.Sprintln(v...))) }

func prefixLogf(logf func(string, ...any), prefix string) func(string, ...any) {
	return func(format string, v ...any) { logf(prefix+format, v...) }
}

type backend struct {
	m   *Module
	sem chan struct{}
}

func (b *backend) NewSession(c *smtp.Conn) (smtp.Session, error) {
	ip := clientIP(c.Conn().RemoteAddr())
	if !b.m.rate.allow("c:"+ip.String(), connsPerMinute, time.Minute) {
		return nil, &smtp.SMTPError{Code: 421, EnhancedCode: smtp.EnhancedCode{4, 7, 0}, Message: "Too many connections, try again later"}
	}
	select {
	case b.sem <- struct{}{}:
	default:
		return nil, &smtp.SMTPError{Code: 421, EnhancedCode: smtp.EnhancedCode{4, 3, 2}, Message: "Too busy, try again later"}
	}
	_, isTLS := c.TLSConnectionState()
	return &session{m: b.m, b: b, ip: ip, helo: c.Hostname(), tls: isTLS}, nil
}

func clientIP(a net.Addr) net.IP {
	if t, ok := a.(*net.TCPAddr); ok {
		return t.IP
	}
	host, _, _ := net.SplitHostPort(a.String())
	return net.ParseIP(host)
}

type session struct {
	m       *Module
	b       *backend
	ip      net.IP
	helo    string
	tls     bool
	from    string
	size    int64
	rcpts   []string
	users   []*server.User
	badRcpt int
	closed  sync.Once
}

func (s *session) Reset() {
	s.from, s.size, s.rcpts, s.users = "", 0, nil, nil
}

func (s *session) Logout() error {
	s.closed.Do(func() { <-s.b.sem })
	return nil
}

func (s *session) Mail(from string, opts *smtp.MailOptions) error {
	s.Reset()
	if opts != nil && opts.Size > s.m.opts.MaxSize {
		return smtp.ErrDataTooLarge
	}
	if opts != nil {
		s.size = opts.Size
	}
	s.from = from
	return nil
}

var (
	errNoMailbox = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 1, 1}, Message: "No such mailbox here"}
	errRelay     = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: "Relaying denied"}
	errFull      = &smtp.SMTPError{Code: 452, EnhancedCode: smtp.EnhancedCode{4, 2, 2}, Message: "Mailbox full, try again later"}
	errTemp      = &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 3, 0}, Message: "Temporary failure, try again later"}
)

func (s *session) Rcpt(to string, _ *smtp.RcptOptions) error {
	if s.badRcpt >= maxBadRcpts {
		return &smtp.SMTPError{Code: 421, EnhancedCode: smtp.EnhancedCode{4, 7, 0}, Message: "Too many unknown recipients"}
	}
	u, err := s.m.resolve(to)
	if err != nil {
		s.badRcpt++
		if errors.Is(err, errNotLocal) {
			return errRelay
		}
		return errNoMailbox
	}
	if free := s.m.h.QuotaAvailable(u); free >= 0 && free < max(s.size, 1) {
		return errFull
	}
	for _, x := range s.users {
		if x.ID == u.ID {
			s.rcpts = append(s.rcpts, to)
			return nil
		}
	}
	if s.m.greylisting() && !s.m.greylist(s.ip, s.from, to, u) {
		s.m.h.Logf("smtp: greylisted %s [%s] -> %s", orNone(s.from), s.ip, to)
		return errGreylisted
	}
	s.rcpts = append(s.rcpts, to)
	s.users = append(s.users, u)
	return nil
}

func (s *session) Data(r io.Reader) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if len(s.users) == 0 {
		return &smtp.SMTPError{Code: 554, EnhancedCode: smtp.EnhancedCode{5, 5, 1}, Message: "No valid recipients"}
	}
	if !s.m.rate.allow("m:"+s.ip.String(), msgsPerHour, time.Hour) {
		return &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 7, 0}, Message: "Too many messages, try again later"}
	}
	v := s.m.check(context.Background(), s.ip, s.helo, s.from, raw)
	if v.Reject {
		s.m.h.Logf("smtp: rejected message from %s (%s, %s): DMARC policy", s.from, s.ip, v.FromDomain)
		return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 7, 1},
			Message: "Message rejected: it fails the DMARC policy of " + v.FromDomain}
	}
	id := randID(6)
	with := "ESMTP"
	if s.tls {
		with = "ESMTPS"
	}
	received := fmt.Sprintf("Received: from %s ([%s])\r\n\tby %s with %s id %s", sanitizeHeader(s.helo), s.ip, s.m.opts.Hostname, with, id)
	if len(s.rcpts) == 1 {
		received += "\r\n\tfor <" + sanitizeHeader(s.rcpts[0]) + ">"
	}
	received += "; " + time.Now().Format(time.RFC1123Z) + "\r\n"
	full := make([]byte, 0, len(raw)+512)
	full = append(full, v.header(s.m.opts.Hostname, s.from)...)
	full = append(full, received...)
	full = append(full, raw...)
	var hdrFrom string
	if e, err := readMessage(raw); err == nil {
		if f := addrList(gomailHeader(e), "From"); len(f) > 0 {
			hdrFrom = f[0].Email
		}
	}
	toks := tokenize(raw)
	delivered, full_, junked := 0, 0, 0
	for _, u := range s.users {
		why := s.m.judge(u, v, hdrFrom, toks)
		box := boxInbox
		if why.Junk {
			box = boxJunk
			junked++
		}
		wj, _ := json.Marshal(why)
		_, err := s.m.deliver(u, box, full, deliverOpts{spam: why.Score, auth: v.summary(), why: string(wj)})
		switch {
		case err == nil:
			delivered++
		case errors.Is(err, errQuota):
			full_++
		default:
			s.m.h.Logf("smtp: delivery to %s failed: %v", u.Username, err)
		}
	}
	if delivered == 0 {
		if full_ > 0 {
			return errFull
		}
		return errTemp
	}
	s.m.h.Logf("smtp: %s from %s [%s] to %d mailbox(es) (%d to Junk), checks %.1f, %s", id, orNone(s.from), s.ip, delivered, junked, v.Score, v.summary())
	return nil
}

func sanitizeHeader(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == '<' || r == '>' || r == '(' || r == ')' || r == ';' {
			return -1
		}
		return r
	}, s)
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// --- recipients ---

var errNotLocal = errors.New("not a local domain")

// resolve finds the account an address of the mail domain delivers to:
// an alias, or username@domain (with an optional +tag).
func (m *Module) resolve(addr string) (*server.User, error) {
	addr = strings.ToLower(strings.TrimSpace(addr))
	local, domain, ok := strings.Cut(addr, "@")
	if !ok || local == "" || strings.Contains(domain, "@") {
		return nil, errNoMailbox
	}
	if domain != m.opts.Domain {
		return nil, errNotLocal
	}
	if uid, ok := m.st.aliasUser(local + "@" + domain); ok {
		return m.fullUser(m.h.UserByID(uid))
	}
	if i := strings.IndexByte(local, '+'); i > 0 {
		local = local[:i]
		if uid, ok := m.st.aliasUser(local + "@" + domain); ok {
			return m.fullUser(m.h.UserByID(uid))
		}
	}
	if u, err := m.h.UserByName(local); err == nil {
		return m.fullUser(u, nil)
	}
	users, err := m.h.Users()
	if err != nil {
		return nil, err
	}
	for _, u := range users {
		if strings.EqualFold(u.Username, local) {
			return m.fullUser(u, nil)
		}
	}
	return nil, errNoMailbox
}

func (m *Module) fullUser(u *server.User, err error) (*server.User, error) {
	if err != nil || u == nil || u.Limited {
		return nil, errNoMailbox
	}
	return u, nil
}

// primaryAddress is username@domain ("" for user names that are not
// usable as the local part).
func (m *Module) primaryAddress(u *server.User) string {
	name := strings.ToLower(u.Username)
	if m.opts.Domain == "" || strings.ContainsAny(name, "@ ") {
		return ""
	}
	return name + "@" + m.opts.Domain
}

// addresses are the addresses a user may send from.
func (m *Module) addresses(u *server.User) []string {
	var out []string
	if p := m.primaryAddress(u); p != "" {
		out = append(out, p)
	}
	return append(out, m.st.aliasesOf(u.ID)...)
}

// --- rate limits ---

type rateLimiter struct {
	mu sync.Mutex
	m  map[string]*window
}

type window struct {
	n     int
	reset time.Time
}

func (r *rateLimiter) allow(key string, limit int, per time.Duration) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if r.m == nil {
		r.m = map[string]*window{}
	}
	if len(r.m) > 10000 {
		for k, w := range r.m {
			if now.After(w.reset) {
				delete(r.m, k)
			}
		}
	}
	w := r.m[key]
	if w == nil || now.After(w.reset) {
		w = &window{reset: now.Add(per)}
		r.m[key] = w
	}
	w.n++
	return w.n <= limit
}
