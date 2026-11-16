package campfire

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Web Push (RFC 8030) with VAPID (RFC 8292) and message encryption
// (RFC 8291, aes128gcm), using only the standard library.

type pusher struct {
	db     *sql.DB
	key    *ecdsa.PrivateKey
	public []byte // uncompressed P-256 point
	client *http.Client
	sem    chan struct{}
	logf   func(string, ...any)
}

var b64 = base64.RawURLEncoding

func newPusher(st *store, logf func(string, ...any)) (*pusher, error) {
	enc, err := st.setting("vapid_key", func() (string, error) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return "", err
		}
		der, err := x509.MarshalECPrivateKey(k)
		return b64.EncodeToString(der), err
	})
	if err != nil {
		return nil, err
	}
	der, err := b64.DecodeString(enc)
	if err != nil {
		return nil, err
	}
	key, err := x509.ParseECPrivateKey(der)
	if err != nil {
		return nil, err
	}
	pub, err := key.PublicKey.ECDH()
	if err != nil {
		return nil, err
	}
	return &pusher{db: st.db, key: key, public: pub.Bytes(), logf: logf,
		client: &http.Client{Timeout: 15 * time.Second}, sem: make(chan struct{}, 8)}, nil
}

// PublicKey is the applicationServerKey for PushManager.subscribe.
func (p *pusher) PublicKey() string { return b64.EncodeToString(p.public) }

type subscription struct {
	ID       int64
	Endpoint string
	P256dh   string
	Auth     string
	Subject  string
}

func validEndpoint(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Host != "" && len(s) < 2048
}

func (p *pusher) subscribe(uid int64, sub subscription) error {
	if !validEndpoint(sub.Endpoint) {
		return errors.New("invalid push endpoint")
	}
	if k, err := b64.DecodeString(strings.TrimRight(sub.P256dh, "=")); err != nil || len(k) != 65 {
		return errors.New("invalid push key")
	}
	if a, err := b64.DecodeString(strings.TrimRight(sub.Auth, "=")); err != nil || len(a) != 16 {
		return errors.New("invalid push secret")
	}
	_, err := p.db.Exec(`INSERT INTO campfire_push(user_id, endpoint, p256dh, auth, subject, created) VALUES(?,?,?,?,?,?)
		ON CONFLICT(endpoint) DO UPDATE SET user_id=excluded.user_id, p256dh=excluded.p256dh, auth=excluded.auth, subject=excluded.subject`,
		uid, sub.Endpoint, strings.TrimRight(sub.P256dh, "="), strings.TrimRight(sub.Auth, "="), sub.Subject, time.Now().Unix())
	return err
}

func (p *pusher) unsubscribe(uid int64, endpoint string) {
	p.db.Exec(`DELETE FROM campfire_push WHERE user_id=? AND endpoint=?`, uid, endpoint)
}

func (p *pusher) subscriptions(uid int64) []subscription {
	rows, err := p.db.Query(`SELECT id, endpoint, p256dh, auth, subject FROM campfire_push WHERE user_id=?`, uid)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []subscription
	for rows.Next() {
		var s subscription
		if rows.Scan(&s.ID, &s.Endpoint, &s.P256dh, &s.Auth, &s.Subject) == nil {
			out = append(out, s)
		}
	}
	return out
}

// notify sends a notification to all devices of a user, in the background.
func (p *pusher) notify(uid int64, payload any) {
	subs := p.subscriptions(uid)
	if len(subs) == 0 {
		return
	}
	data, _ := json.Marshal(payload)
	for _, s := range subs {
		go func(s subscription) {
			p.sem <- struct{}{}
			defer func() { <-p.sem }()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			gone, err := p.send(ctx, s, data)
			if gone {
				p.db.Exec(`DELETE FROM campfire_push WHERE id=?`, s.ID)
			} else if err != nil {
				p.logf("push to %s: %v", hostOf(s.Endpoint), err)
			}
		}(s)
	}
}

func hostOf(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil {
		return u.Host
	}
	return "?"
}

// send delivers one message; gone reports a subscription that no longer exists.
func (p *pusher) send(ctx context.Context, s subscription, payload []byte) (gone bool, err error) {
	body, err := encryptPayload(s.P256dh, s.Auth, payload)
	if err != nil {
		return true, err
	}
	u, err := url.Parse(s.Endpoint)
	if err != nil {
		return true, err
	}
	jwt, err := p.vapidJWT(u.Scheme+"://"+u.Host, s.Subject)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Endpoint, bytes.NewReader(body))
	if err != nil {
		return true, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", "86400")
	req.Header.Set("Urgency", "high")
	req.Header.Set("Authorization", "vapid t="+jwt+", k="+p.PublicKey())
	res, err := p.client.Do(req)
	if err != nil {
		return false, err
	}
	res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone:
		return true, nil
	case res.StatusCode >= 300:
		return false, fmt.Errorf("push service answered %s", res.Status)
	}
	return false, nil
}

func (p *pusher) vapidJWT(audience, subject string) (string, error) {
	if !strings.HasPrefix(subject, "https://") && !strings.HasPrefix(subject, "mailto:") {
		subject = "mailto:admin@example.invalid"
	}
	header := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, _ := json.Marshal(map[string]any{"aud": audience, "exp": time.Now().Add(12 * time.Hour).Unix(), "sub": subject})
	signing := header + "." + b64.EncodeToString(claims)
	hash := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, p.key, hash[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + b64.EncodeToString(sig), nil
}

// encryptPayload encrypts a message for a subscription (RFC 8291).
func encryptPayload(p256dh, authSecret string, plaintext []byte) ([]byte, error) {
	uaPubBytes, err := b64.DecodeString(p256dh)
	if err != nil {
		return nil, err
	}
	auth, err := b64.DecodeString(authSecret)
	if err != nil {
		return nil, err
	}
	uaPub, err := ecdh.P256().NewPublicKey(uaPubBytes)
	if err != nil {
		return nil, err
	}
	asKey, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return encryptWith(asKey, uaPub, auth, salt, plaintext)
}

func encryptWith(asKey *ecdh.PrivateKey, uaPub *ecdh.PublicKey, auth, salt, plaintext []byte) ([]byte, error) {
	secret, err := asKey.ECDH(uaPub)
	if err != nil {
		return nil, err
	}
	asPub := asKey.PublicKey().Bytes()
	cek, nonce, err := deriveKeys(secret, auth, salt, uaPub.Bytes(), asPub)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	const rs = 4096
	if len(plaintext)+1+gcm.Overhead() > rs {
		return nil, errors.New("push message too large")
	}
	record := append(append([]byte{}, plaintext...), 2) // last record delimiter
	header := make([]byte, 0, 16+4+1+len(asPub))
	header = append(header, salt...)
	header = binary.BigEndian.AppendUint32(header, rs)
	header = append(header, byte(len(asPub)))
	header = append(header, asPub...)
	return gcm.Seal(header, nonce, record, nil), nil
}

func deriveKeys(secret, auth, salt, uaPub, asPub []byte) (cek, nonce []byte, err error) {
	info := append(append([]byte("WebPush: info\x00"), uaPub...), asPub...)
	prkKey, err := hkdf.Extract(sha256.New, secret, auth)
	if err != nil {
		return nil, nil, err
	}
	ikm, err := hkdf.Expand(sha256.New, prkKey, string(info), 32)
	if err != nil {
		return nil, nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, nil, err
	}
	if cek, err = hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16); err != nil {
		return nil, nil, err
	}
	nonce, err = hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	return cek, nonce, err
}
