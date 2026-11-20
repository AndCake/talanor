package mail

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func v2Header(cmd byte, fam byte, addr []byte) []byte {
	b := append([]byte{}, v2sig...)
	b = append(b, 0x20|cmd, fam, 0, 0)
	binary.BigEndian.PutUint16(b[14:], uint16(len(addr)))
	return append(b, addr...)
}

func TestReadProxyHeader(t *testing.T) {
	v4 := []byte{203, 0, 113, 7, 127, 0, 0, 1, 0x30, 0x39, 0, 25}
	v6 := make([]byte, 36)
	copy(v6, net.ParseIP("2001:db8::1"))
	copy(v6[16:], net.ParseIP("::1"))
	binary.BigEndian.PutUint16(v6[32:], 4444)
	cases := []struct {
		name, in, want string
		err            bool
	}{
		{"v1 tcp4", "PROXY TCP4 203.0.113.7 127.0.0.1 12345 25\r\nEHLO x\r\n", "203.0.113.7:12345", false},
		{"v1 tcp6", "PROXY TCP6 2001:db8::1 ::1 4444 25\r\n", "[2001:db8::1]:4444", false},
		{"v1 unknown", "PROXY UNKNOWN\r\n", "", false},
		{"v1 family mismatch", "PROXY TCP4 2001:db8::1 ::1 4444 25\r\n", "", true},
		{"v1 no crlf", "PROXY TCP4 1.2.3.4 5.6.7.8 1 2\n", "", true},
		{"v1 garbage", "PROXY TCP4 x y z w\r\n", "", true},
		{"not proxy", "EHLO example.com\r\n", "", true},
		{"empty", "", "", true},
		{"v2 tcp4", string(v2Header(1, 0x11, v4)) + "EHLO", "203.0.113.7:12345", false},
		{"v2 tcp6", string(v2Header(1, 0x21, v6)), "[2001:db8::1]:4444", false},
		{"v2 local", string(v2Header(0, 0x00, nil)), "", false},
		{"v2 short", string(v2Header(1, 0x11, v4[:6])), "", true},
		{"v2 bad sig", "\r\n\r\n\x00\r\nQUIX\n\x21\x11\x00\x00", "", true},
	}
	for _, c := range cases {
		r := strings.NewReader(c.in)
		a, err := readProxyHeader(r)
		if (err != nil) != c.err {
			t.Errorf("%s: err = %v", c.name, err)
			continue
		}
		got := ""
		if a != nil {
			got = a.String()
		}
		if got != c.want {
			t.Errorf("%s: addr %q, want %q", c.name, got, c.want)
		}
		if c.name == "v1 tcp4" || c.name == "v2 tcp4" {
			rest, _ := io.ReadAll(r)
			if !bytes.HasPrefix(rest, []byte("EHLO")) {
				t.Errorf("%s: header reader consumed data after the header: %q", c.name, rest)
			}
		}
	}
}

func TestProxyListener(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var trusted atomic.Bool
	trusted.Store(true)
	l := newProxyListener(inner, func(netip.Addr) bool { return trusted.Load() }, 300*time.Millisecond, t.Logf)
	defer l.Close()

	dial := func(header string) net.Conn {
		c, err := net.Dial("tcp", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if header != "" {
			c.Write([]byte(header))
		}
		return c
	}
	// A slow client (no header) must not block the next one.
	slow := dial("")
	defer slow.Close()
	ok := dial("PROXY TCP4 198.51.100.9 127.0.0.1 999 25\r\nHELLO")
	defer ok.Close()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if got := c.RemoteAddr().String(); got != "198.51.100.9:999" {
		t.Fatalf("remote %s", got)
	}
	buf := make([]byte, 5)
	io.ReadFull(c, buf)
	buf2 := make([]byte, 5)
	if string(buf) != "HELLO" {
		t.Fatalf("data after header: %q", buf)
	}
	c.Close()
	// The slow one is dropped after the timeout.
	slow.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := slow.Read(buf2); err == nil {
		t.Fatal("connection without header was not closed")
	}
	// Untrusted sources are closed right away, even with a header.
	trusted.Store(false)
	bad := dial("PROXY TCP4 198.51.100.9 127.0.0.1 999 25\r\n")
	defer bad.Close()
	bad.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := bad.Read(buf2); err == nil {
		t.Fatal("untrusted connection was not closed")
	}
}
