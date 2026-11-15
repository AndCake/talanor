package server

import (
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// --- trusted reverse proxies ---

// DefaultTrustedProxies are the networks whose X-Forwarded-* headers are
// believed when no other list is configured: loopback and private
// networks, where a reverse proxy (or a container network) usually lives.
const DefaultTrustedProxies = "127.0.0.0/8,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,fc00::/7"

// ParseTrustedProxies parses a comma separated list of IP addresses or
// networks. "none" (or an empty string) trusts no proxy.
func ParseTrustedProxies(s string) ([]netip.Prefix, error) {
	out := []netip.Prefix{}
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "none") {
		return out, nil
	}
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if !strings.Contains(f, "/") {
			a, err := netip.ParseAddr(f)
			if err != nil {
				return nil, fmt.Errorf("invalid trusted proxy %q", f)
			}
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(f)
		if err != nil {
			return nil, fmt.Errorf("invalid trusted proxy %q", f)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

func (s *Server) trustedProxy(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range s.cfg.TrustedProxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func remoteAddr(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, _ := netip.ParseAddr(host)
	return a.Unmap()
}

// fromTrustedProxy reports whether the request came through a trusted
// reverse proxy, so its X-Forwarded-* headers can be believed.
func (s *Server) fromTrustedProxy(r *http.Request) bool {
	return s.trustedProxy(remoteAddr(r))
}

// clientIP returns the address of the client: the peer address, or the
// right-most untrusted entry of X-Forwarded-For when the peer is a trusted
// proxy.
func (s *Server) clientIP(r *http.Request) netip.Addr {
	a := remoteAddr(r)
	if !s.trustedProxy(a) {
		return a
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		h, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		a = h.Unmap()
		if !s.trustedProxy(a) {
			return a
		}
	}
	return a
}

// clientKey groups addresses for rate limiting: IPv6 clients usually own a
// whole /64.
func (s *Server) clientKey(r *http.Request) string {
	a := s.clientIP(r)
	if a.Is6() {
		p, _ := a.Prefix(64)
		return "ip:" + p.String()
	}
	return "ip:" + a.String()
}

// isHTTPS reports whether the client talks HTTPS to us (directly or via a
// trusted proxy).
func (s *Server) isHTTPS(r *http.Request) bool {
	return strings.HasPrefix(s.baseURL(r), "https://")
}

// --- brute force protection ---

// failLimiter keeps a decaying score of failed attempts per key (client
// address, account, share, ...). Scores halve every throttleHalfLife.
type failLimiter struct {
	mu sync.Mutex
	m  map[string]*failScore
}

type failScore struct {
	v float64
	t time.Time
}

const throttleHalfLife = 15 * time.Minute

func decayed(f *failScore, now time.Time) float64 {
	return f.v * math.Pow(0.5, float64(now.Sub(f.t))/float64(throttleHalfLife))
}

func (l *failLimiter) score(key string) float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if f := l.m[key]; f != nil {
		return decayed(f, time.Now())
	}
	return 0
}

func (l *failLimiter) add(key string, d float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[string]*failScore{}
	}
	now := time.Now()
	f := l.m[key]
	if f == nil {
		f = &failScore{}
		l.m[key] = f
	}
	f.v = math.Max(decayed(f, now)+d, 0)
	f.t = now
}

func (l *failLimiter) clear(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
}

// prune forgets keys whose score has (nearly) decayed away.
func (l *failLimiter) prune() {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	for k, f := range l.m {
		if decayed(f, now) < 0.5 {
			delete(l.m, k)
		}
	}
}

// Limits for failed logins. A client address gets a few free attempts,
// then a growing delay, and is refused (429) at ipBlockScore. Accounts are
// only slowed down, never locked, so nobody can lock a user out.
const (
	ipFreeAttempts   = 5
	ipMaxDelay       = 30 * time.Second
	ipBlockScore     = 40
	acctFreeAttempts = 10
	acctMaxDelay     = 10 * time.Second
)

func throttleDelay(score float64, free int, maxDelay time.Duration) time.Duration {
	over := score - float64(free)
	if over <= 0 {
		return 0
	}
	d := time.Duration(float64(250*time.Millisecond) * math.Pow(2, over))
	if d > maxDelay || d <= 0 {
		return maxDelay
	}
	return d
}

var errThrottled = errors.New("too many failed attempts, please try again later")

// attempt is one guarded credential check, created by beginAttempt.
type attempt struct {
	s    *Server
	keys []string
}

// beginAttempt is called before an expensive or guessable credential check
// (account password, share password, ...). It counts the attempt up front
// (so parallel guesses are throttled too), waits as long as earlier
// failures demand, and returns errThrottled when the client is blocked.
// ipKey is the client key; other keys are slowed down but never blocked.
func (s *Server) beginAttempt(r *http.Request, keys ...string) (*attempt, error) {
	ipKey := s.clientKey(r)
	ipScore := s.fails.score(ipKey)
	if ipScore >= ipBlockScore {
		return nil, errThrottled
	}
	d := throttleDelay(ipScore, ipFreeAttempts, ipMaxDelay)
	for _, k := range keys {
		if d2 := throttleDelay(s.fails.score(k), acctFreeAttempts, acctMaxDelay); d2 > d {
			d = d2
		}
	}
	all := append([]string{ipKey}, keys...)
	for _, k := range all {
		s.fails.add(k, 1)
	}
	if d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	return &attempt{s: s, keys: all}, nil
}

// done records the outcome. A success does not count for the client
// address (but its earlier failures stay, so a known password cannot be
// used to reset the counter between guesses) and forgets the failures of
// the account.
func (a *attempt) done(ok bool) {
	if a == nil || !ok {
		return
	}
	a.s.fails.add(a.keys[0], -1)
	for _, k := range a.keys[1:] {
		a.s.fails.clear(k)
	}
}

func acctKey(kind, name string) string { return kind + ":" + strings.ToLower(name) }

func tooManyAttempts(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "900")
	http.Error(w, "Too many failed login attempts. Please try again later.", http.StatusTooManyRequests)
}

// bcrypt checks are expensive; bound how many run at once so floods of
// guesses cannot exhaust the CPU.
var bcryptSem = make(chan struct{}, 4)

// dummyHash is compared against when an account does not exist, so the
// response time does not reveal which user names exist.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("gonext-dummy-password"), bcrypt.DefaultCost)

func bcryptMatch(hash, password string) bool {
	bcryptSem <- struct{}{}
	defer func() { <-bcryptSem }()
	if hash == "" {
		bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// --- storage limits ---

var errQuota = errors.New("not enough storage space")

// diskReserve is kept free on the data disk: uploads that would eat into
// it are refused (also protects the database from a full disk).
func (s *Server) diskReserve() int64 {
	if s.cfg.DiskReserve != 0 {
		return s.cfg.DiskReserve
	}
	return 256 << 20
}

// writeLimit returns how many bytes may be written for u, when the write
// replaces `replacing` bytes of an existing file. -1 means no limit.
func (s *Server) writeLimit(u *User, replacing int64) int64 {
	limit := int64(-1)
	if res := s.diskReserve(); res > 0 {
		if free := diskFree(s.cfg.DataDir); free > 0 { // 0 = unknown
			limit = max(free-res, 0)
		}
	}
	if u != nil && u.Quota >= 0 {
		q := s.quotaAvailable(u) + replacing
		if limit < 0 || q < limit {
			limit = q
		}
	}
	return limit
}

// capReader fails with errQuota once more than left bytes were read.
type capReader struct {
	r    io.Reader
	left int64
}

func limitWrite(r io.Reader, limit int64) io.Reader {
	if limit < 0 {
		return r
	}
	return &capReader{r: r, left: limit}
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, errQuota
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return n, errQuota
	}
	return n, err
}

// --- response headers ---

// setSecurityHeaders sets defaults for every response; handlers may
// override them (e.g. a stricter Content-Security-Policy).
func (s *Server) setSecurityHeaders(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Content-Security-Policy", "base-uri 'none'; object-src 'none'; frame-ancestors 'self'")
	if r.TLS != nil || (s.fromTrustedProxy(r) && s.isHTTPS(r)) || strings.HasPrefix(s.cfg.BaseURL, "https://") {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
}
