package mail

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
	"testing"
	"time"

	"talanor/internal/server"
)

// certPEM makes a self-signed certificate for host: key PEM, cert PEM.
func certPEM(t *testing.T, host string, notAfter time.Time) (keyPEM, crtPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: host},
		DNSNames: []string{host}, NotBefore: notAfter.Add(-90 * 24 * time.Hour), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// TestTLSCertificateSources: certificate files win while valid; missing or
// expired files fall back to the core's Let's Encrypt certificate.
func TestTLSCertificateSources(t *testing.T) {
	ca := httptest.NewServer(http.NotFoundHandler()) // never issues anything
	t.Cleanup(ca.Close)
	for _, tc := range []struct {
		name     string
		file     time.Duration // file certificate valid for (0: no files)
		wantFile bool
	}{
		{"valid files", 30 * 24 * time.Hour, true},
		{"expired files", -time.Hour, false},
		{"no files", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			// The certificate Let's Encrypt "issued" earlier (autocert's cache).
			k, c := certPEM(t, "mx.example.test", time.Now().Add(80*24*time.Hour))
			os.MkdirAll(filepath.Join(dir, "certs"), 0o700)
			os.WriteFile(filepath.Join(dir, "certs", "mx.example.test"), append(k, c...), 0o600)
			opts := Options{Domain: "example.test", MaxSize: 1 << 20}
			if tc.file != 0 {
				k, c := certPEM(t, "files.example.test", time.Now().Add(tc.file))
				opts.TLSKey, opts.TLSCert = filepath.Join(dir, "key.pem"), filepath.Join(dir, "crt.pem")
				os.WriteFile(opts.TLSKey, k, 0o600)
				os.WriteFile(opts.TLSCert, c, 0o600)
			}
			m := New(opts).(*Module)
			s, err := server.New(server.Config{DataDir: dir, Logger: log.New(io.Discard, "", 0), Modules: []server.Module{m},
				Overrides: map[string]string{"certificates.acme": "1", "certificates.directory": ca.URL}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.Close() })
			conf := m.tlsConfig()
			if conf == nil {
				t.Fatal("no TLS")
			}
			cert, err := conf.GetCertificate(&tls.ClientHelloInfo{
				CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256}}) // no SNI, like most MTAs
			if err != nil {
				t.Fatal(err)
			}
			leaf, _ := x509.ParseCertificate(cert.Certificate[0])
			if got := leaf.Subject.CommonName == "files.example.test"; got != tc.wantFile {
				t.Fatalf("served %s", leaf.Subject.CommonName)
			}
		})
	}
}
