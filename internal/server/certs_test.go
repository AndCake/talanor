package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// writeCachedCert puts a certificate for host into autocert's cache, as if
// Let's Encrypt had issued it.
func writeCachedCert(t *testing.T, dataDir, host string, notAfter time.Time) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host},
		Issuer: pkix.Name{CommonName: "Test CA"}, DNSNames: []string{host},
		NotBefore: notAfter.Add(-90 * 24 * time.Hour), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	data := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
	data = append(data, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	dir := filepath.Join(dataDir, certsDir)
	os.MkdirAll(dir, 0o700)
	if err := os.WriteFile(filepath.Join(dir, host), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// newACMEServer starts a server with certificates on whose ACME directory
// always fails (nothing reaches Let's Encrypt); hits counts the requests.
func newACMEServer(t *testing.T, web bool, baseURL string) (*Server, string, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	ca := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "no such CA", http.StatusNotFound) // 5xx would be retried for minutes
	}))
	t.Cleanup(ca.Close)
	dir := t.TempDir()
	s, err := New(Config{DataDir: dir, Logger: log.New(io.Discard, "", 0), ACME: web, BaseURL: baseURL,
		Overrides: map[string]string{"certificates.acme": "1", "certificates.directory": ca.URL + "/directory"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, dir, &hits
}

func TestCertificatesOff(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.certs != nil {
		t.Fatal("certificates on by default")
	}
	h := &Host{s: s}
	if h.Certificate("mx.example.com") != nil || h.CertificatesEnabled() {
		t.Fatal("Host.Certificate without certificates")
	}
	if _, err := s.TLSConfig(); err == nil {
		t.Fatal("TLSConfig without certificates")
	}
	if _, err := New(Config{DataDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), ACME: true}); err != nil {
		t.Fatalf("-acme should turn the setting on: %v", err)
	}
}

func TestCertificatesServeCachedAndPolicy(t *testing.T) {
	s, dir, hits := newACMEServer(t, true, "https://cloud.example.com/cloud")
	writeCachedCert(t, dir, "cloud.example.com", time.Now().Add(80*24*time.Hour))

	conf, err := s.TLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	cert, err := conf.GetCertificate(&tls.ClientHelloInfo{ServerName: "Cloud.Example.com",
		CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256}})
	if err != nil || cert.Leaf.Subject.CommonName != "cloud.example.com" {
		t.Fatalf("cached certificate: %v", err)
	}
	// Without SNI (clients using the IP address): the server address's.
	if _, err := conf.GetCertificate(&tls.ClientHelloInfo{CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256}}); err != nil {
		t.Fatalf("no SNI: %v", err)
	}
	// Other names are never requested from the CA.
	if _, err := conf.GetCertificate(&tls.ClientHelloInfo{ServerName: "evil.example.org"}); err == nil || !strings.Contains(err.Error(), "not a host name") {
		t.Fatalf("foreign name: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("CA contacted %d times", hits.Load())
	}
	if st := s.certs.snapshot(); len(st) != 1 || st[0].Expires.IsZero() || st[0].Err != "" {
		t.Fatalf("status: %+v", st)
	}
	if p := s.certs.problem(); p != "" {
		t.Fatalf("problem: %q", p)
	}
}

func TestCertificatesBackoff(t *testing.T) {
	s, _, hits := newACMEServer(t, false, "")
	get := (&Host{s: s}).Certificate("MX.example.com.")
	if get == nil {
		t.Fatal("no getter")
	}
	// Mail servers often send no server name: the MX name is used.
	if _, err := get(&tls.ClientHelloInfo{}); err == nil {
		t.Fatal("certificate from a failing CA")
	}
	n := hits.Load()
	if n == 0 {
		t.Fatal("CA not asked")
	}
	start := time.Now()
	_, err := get(&tls.ClientHelloInfo{ServerName: "other.example.com"})
	if err == nil || !strings.Contains(err.Error(), "no certificate for mx.example.com yet") || hits.Load() != n || time.Since(start) > time.Second {
		t.Fatalf("second handshake should wait for the backoff: %v (hits %d → %d)", err, n, hits.Load())
	}
	if p := s.certs.problem(); !strings.Contains(p, "mx.example.com") {
		t.Fatalf("problem: %q", p)
	}
	// The administrator's "Try again now" clears the wait.
	if _, err := s.certAdminAction(nil, nil, "retry"); err != nil {
		t.Fatal(err)
	}
	// (autocert itself keeps a failed order for a minute, so the CA is
	// not necessarily asked again right away.)
	if _, err := get(&tls.ClientHelloInfo{}); err == nil || strings.Contains(err.Error(), "yet") {
		t.Fatalf("retry still waiting: %v", err)
	}
	if certBackoff(1) != 5*time.Minute || certBackoff(3) != 20*time.Minute || certBackoff(20) != 6*time.Hour {
		t.Fatal("backoff")
	}
}

func TestCertificatesExpiredCacheRenewed(t *testing.T) {
	s, dir, hits := newACMEServer(t, false, "")
	writeCachedCert(t, dir, "mx.example.com", time.Now().Add(-time.Hour))
	get := (&Host{s: s}).Certificate("mx.example.com")
	if _, err := get(&tls.ClientHelloInfo{CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256}}); err == nil {
		t.Fatal("expired certificate served")
	}
	if hits.Load() == 0 {
		t.Fatal("expired certificate not renewed")
	}
}

func TestCertificatesHTTP(t *testing.T) {
	s, _, _ := newACMEServer(t, true, "https://cloud.example.com")
	// The plain HTTP listener redirects to the server address.
	rec := httptest.NewRecorder()
	s.HTTPHandler().ServeHTTP(rec, httptest.NewRequest("GET", "http://10.0.0.1/index.php/login?x=1", nil))
	if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != "https://cloud.example.com/index.php/login?x=1" {
		t.Fatalf("redirect: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// Challenges are answered by autocert on every listener (unknown
	// token: 404 from autocert, not the normal routing).
	for _, h := range []http.Handler{s, s.HTTPHandler()} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "http://cloud.example.com/.well-known/acme-challenge/abc", nil))
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "<html") {
			t.Fatalf("challenge: %d %s", rec.Code, rec.Body.String())
		}
	}
}

func TestCertificatesSetupHosts(t *testing.T) {
	s, _, _ := newACMEServer(t, true, "")
	for _, h := range []string{"a.example.com", "b.example.com", "c.example.com"} {
		if err := s.certs.policy(nil, h); err != nil {
			t.Fatalf("%s: %v", h, err)
		}
	}
	if s.certs.policy(nil, "a.example.com") != nil || s.certs.policy(nil, "d.example.com") == nil {
		t.Fatal("setup names not capped")
	}
	s.SetSetting("general.base_url", "https://b.example.com")
	if s.certs.policy(nil, "a.example.com") == nil || s.certs.policy(nil, "b.example.com") != nil {
		t.Fatal("server address set: only its host")
	}
}
