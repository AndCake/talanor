package mail

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// proxyListener reads a PROXY protocol header (v1 text or v2 binary,
// https://www.haproxy.org/download/2.9/doc/proxy-protocol.txt) at the
// start of every connection and reports the client address it carries as
// RemoteAddr. Only connections from trusted proxies are accepted, and the
// header is required: anything else is closed. Headers are read in their
// own goroutines, so a slow client cannot hold up Accept.
type proxyListener struct {
	net.Listener
	trusted func(netip.Addr) bool
	timeout time.Duration
	conns   chan net.Conn
	errc    chan error
	once    sync.Once
	done    chan struct{}
	logf    func(string, ...any)
}

func newProxyListener(l net.Listener, trusted func(netip.Addr) bool, timeout time.Duration, logf func(string, ...any)) *proxyListener {
	p := &proxyListener{Listener: l, trusted: trusted, timeout: timeout,
		conns: make(chan net.Conn), errc: make(chan error, 1), done: make(chan struct{}), logf: logf}
	go p.loop()
	return p
}

func (p *proxyListener) loop() {
	for {
		c, err := p.Listener.Accept()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			select {
			case p.errc <- err:
			case <-p.done:
			}
			return
		}
		go p.handshake(c)
	}
}

func (p *proxyListener) handshake(c net.Conn) {
	src, ok := c.RemoteAddr().(*net.TCPAddr)
	if !ok || !p.trusted(src.AddrPort().Addr().Unmap()) {
		p.logf("smtp: connection from %s refused: not a trusted proxy", c.RemoteAddr())
		c.Close()
		return
	}
	c.SetReadDeadline(time.Now().Add(p.timeout))
	remote, err := readProxyHeader(c)
	c.SetReadDeadline(time.Time{})
	if err != nil {
		p.logf("smtp: connection from %s refused: %v", c.RemoteAddr(), err)
		c.Close()
		return
	}
	if remote == nil { // LOCAL (health check) or UNKNOWN: keep the proxy's address
		remote = c.RemoteAddr()
	}
	select {
	case p.conns <- &proxiedConn{Conn: c, remote: remote}:
	case <-p.done:
		c.Close()
	}
}

func (p *proxyListener) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case err := <-p.errc:
		return nil, err
	case <-p.done:
		return nil, net.ErrClosed
	}
}

func (p *proxyListener) Close() error {
	p.once.Do(func() { close(p.done) })
	return p.Listener.Close()
}

type proxiedConn struct {
	net.Conn
	remote net.Addr
}

func (c *proxiedConn) RemoteAddr() net.Addr { return c.remote }

var v2sig = []byte("\r\n\r\n\x00\r\nQUIT\n")

var errProxyHeader = errors.New("missing or invalid PROXY protocol header")

// readProxyHeader reads the header without consuming anything after it.
// It returns nil for LOCAL / UNKNOWN headers.
func readProxyHeader(r io.Reader) (net.Addr, error) {
	first := make([]byte, 1)
	if _, err := io.ReadFull(r, first); err != nil {
		return nil, errProxyHeader
	}
	switch first[0] {
	case 'P':
		return readProxyV1(r)
	case '\r':
		return readProxyV2(r)
	}
	return nil, errProxyHeader
}

func readProxyV1(r io.Reader) (net.Addr, error) {
	// "PROXY TCP4 1.2.3.4 5.6.7.8 1234 25\r\n", at most 107 bytes.
	line := []byte{'P'}
	b := make([]byte, 1)
	for len(line) < 107 {
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, errProxyHeader
		}
		line = append(line, b[0])
		if b[0] == '\n' {
			break
		}
	}
	s := string(line)
	if !strings.HasSuffix(s, "\r\n") || !strings.HasPrefix(s, "PROXY ") {
		return nil, errProxyHeader
	}
	f := strings.Fields(strings.TrimSpace(s))
	if len(f) >= 2 && f[1] == "UNKNOWN" {
		return nil, nil
	}
	if len(f) != 6 || (f[1] != "TCP4" && f[1] != "TCP6") {
		return nil, errProxyHeader
	}
	ip, err := netip.ParseAddr(f[2])
	if err != nil || (f[1] == "TCP4") != ip.Is4() {
		return nil, errProxyHeader
	}
	port, err := strconv.ParseUint(f[4], 10, 16)
	if err != nil {
		return nil, errProxyHeader
	}
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip, uint16(port))), nil
}

func readProxyV2(r io.Reader) (net.Addr, error) {
	hdr := make([]byte, 16)
	hdr[0] = '\r'
	if _, err := io.ReadFull(r, hdr[1:]); err != nil {
		return nil, errProxyHeader
	}
	if !bytes.Equal(hdr[:12], v2sig) || hdr[12]>>4 != 2 {
		return nil, errProxyHeader
	}
	n := int(binary.BigEndian.Uint16(hdr[14:16]))
	if n > 4096 {
		return nil, errProxyHeader
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, errProxyHeader
	}
	switch hdr[12] & 0xf {
	case 0: // LOCAL
		return nil, nil
	case 1: // PROXY
	default:
		return nil, errProxyHeader
	}
	switch hdr[13] {
	case 0x11, 0x12: // TCP or UDP over IPv4
		if n < 12 {
			return nil, errProxyHeader
		}
		ip := netip.AddrFrom4([4]byte(body[0:4]))
		return net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip, binary.BigEndian.Uint16(body[8:10]))), nil
	case 0x21, 0x22: // IPv6
		if n < 36 {
			return nil, errProxyHeader
		}
		ip := netip.AddrFrom16([16]byte(body[0:16])).Unmap()
		return net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip, binary.BigEndian.Uint16(body[32:34]))), nil
	case 0x00: // UNSPEC
		return nil, nil
	}
	return nil, errProxyHeader
}
