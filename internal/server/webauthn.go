package server

// WebAuthn (passkeys) with the standard library: a small CBOR reader for
// attestation objects and COSE keys, and signature checks for ES256,
// RS256/PS256 and EdDSA. Attestation statements are not checked (the
// server asks for "none"): a passkey is trusted because the logged-in user
// added it, not because of who made the authenticator.

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
)


// decodeB64URL accepts base64url with or without padding (and plain base64).
func decodeB64URL(s string) ([]byte, error) {
	for _, enc := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.StdEncoding, base64.RawStdEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("invalid base64")
}

// --- CBOR (RFC 8949), the subset authenticators use ---

var errCBOR = errors.New("invalid CBOR")

// cborDecode reads one item; integers become int64 (or uint64 when they do
// not fit), maps map[any]any.
func cborDecode(b []byte) (any, []byte, error) { return cborItem(b, 0) }

func cborItem(b []byte, depth int) (any, []byte, error) {
	if len(b) == 0 || depth > 16 {
		return nil, nil, errCBOR
	}
	major, info := b[0]>>5, b[0]&0x1f
	b = b[1:]
	var arg uint64
	switch {
	case info < 24:
		arg = uint64(info)
	case info == 24 && len(b) >= 1:
		arg, b = uint64(b[0]), b[1:]
	case info == 25 && len(b) >= 2:
		arg, b = uint64(binary.BigEndian.Uint16(b)), b[2:]
	case info == 26 && len(b) >= 4:
		arg, b = uint64(binary.BigEndian.Uint32(b)), b[4:]
	case info == 27 && len(b) >= 8:
		arg, b = binary.BigEndian.Uint64(b), b[8:]
	default:
		return nil, nil, errCBOR // also indefinite lengths
	}
	toInt := func(u uint64) any {
		if u <= math.MaxInt64 {
			return int64(u)
		}
		return u
	}
	switch major {
	case 0:
		return toInt(arg), b, nil
	case 1:
		if arg > math.MaxInt64 {
			return nil, nil, errCBOR
		}
		return -1 - int64(arg), b, nil
	case 2, 3:
		if arg > uint64(len(b)) {
			return nil, nil, errCBOR
		}
		v := b[:arg]
		if major == 3 {
			return string(v), b[arg:], nil
		}
		return append([]byte(nil), v...), b[arg:], nil
	case 4:
		if arg > uint64(len(b)) {
			return nil, nil, errCBOR
		}
		out := make([]any, 0, arg)
		for i := uint64(0); i < arg; i++ {
			var v any
			var err error
			if v, b, err = cborItem(b, depth+1); err != nil {
				return nil, nil, err
			}
			out = append(out, v)
		}
		return out, b, nil
	case 5:
		if arg > uint64(len(b)) {
			return nil, nil, errCBOR
		}
		out := make(map[any]any, arg)
		for i := uint64(0); i < arg; i++ {
			var k, v any
			var err error
			if k, b, err = cborItem(b, depth+1); err != nil {
				return nil, nil, err
			}
			if v, b, err = cborItem(b, depth+1); err != nil {
				return nil, nil, err
			}
			switch k.(type) {
			case int64, uint64, string:
			default:
				return nil, nil, errCBOR
			}
			out[k] = v
		}
		return out, b, nil
	case 6: // tag: the tagged item
		return cborItem(b, depth+1)
	case 7:
		switch info {
		case 20:
			return false, b, nil
		case 21:
			return true, b, nil
		case 22, 23:
			return nil, b, nil
		case 25, 26, 27:
			return float64(0), b, nil // floats do not occur in what we read
		}
		return nil, nil, errCBOR
	}
	return nil, nil, errCBOR
}

// --- authenticator data ---

const (
	flagUP = 0x01 // user present
	flagUV = 0x04 // user verified
	flagBE = 0x08 // backup eligible (synced passkey)
	flagAT = 0x40 // attested credential data included
)

type authData struct {
	rpIDHash  []byte
	flags     byte
	signCount uint32
	credID    []byte
	coseKey   []byte // the credential public key, as CBOR
}

func parseAuthData(b []byte) (*authData, error) {
	if len(b) < 37 {
		return nil, errors.New("authenticator data too short")
	}
	ad := &authData{rpIDHash: b[:32], flags: b[32], signCount: binary.BigEndian.Uint32(b[33:37])}
	if ad.flags&flagAT == 0 {
		return ad, nil
	}
	rest := b[37:]
	if len(rest) < 18 {
		return nil, errors.New("attested credential data too short")
	}
	n := int(binary.BigEndian.Uint16(rest[16:18]))
	rest = rest[18:]
	if n == 0 || n > 1023 || len(rest) < n {
		return nil, errors.New("invalid credential id")
	}
	ad.credID = append([]byte(nil), rest[:n]...)
	rest = rest[n:]
	_, after, err := cborDecode(rest)
	if err != nil {
		return nil, fmt.Errorf("credential public key: %w", err)
	}
	ad.coseKey = append([]byte(nil), rest[:len(rest)-len(after)]...)
	return ad, nil
}

// --- COSE keys ---

type coseKey struct {
	alg int64
	ec  *ecdsa.PublicKey
	rsa *rsa.PublicKey
	ed  ed25519.PublicKey
}

func cborInt(m map[any]any, k int64) (int64, bool) {
	v, ok := m[k].(int64)
	return v, ok
}

func cborBytes(m map[any]any, k int64) []byte {
	v, _ := m[k].([]byte)
	return v
}

func parseCOSEKey(b []byte) (*coseKey, error) {
	v, _, err := cborDecode(b)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[any]any)
	if !ok {
		return nil, errors.New("COSE key is not a map")
	}
	kty, _ := cborInt(m, 1)
	alg, _ := cborInt(m, 3)
	k := &coseKey{alg: alg}
	switch {
	case kty == 2 && alg == -7: // EC2, ES256
		if crv, _ := cborInt(m, -1); crv != 1 {
			return nil, errors.New("only P-256 is supported")
		}
		x, y := cborBytes(m, -2), cborBytes(m, -3)
		if len(x) != 32 || len(y) != 32 {
			return nil, errors.New("invalid EC key")
		}
		pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
		if !pub.Curve.IsOnCurve(pub.X, pub.Y) {
			return nil, errors.New("EC key not on the curve")
		}
		k.ec = pub
	case kty == 3 && (alg == -257 || alg == -37): // RSA, RS256 / PS256
		n, e := cborBytes(m, -1), cborBytes(m, -2)
		if len(n) < 256 || len(e) == 0 || len(e) > 4 {
			return nil, errors.New("invalid RSA key")
		}
		k.rsa = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	case kty == 1 && alg == -8: // OKP, EdDSA
		if crv, _ := cborInt(m, -1); crv != 6 {
			return nil, errors.New("only Ed25519 is supported")
		}
		x := cborBytes(m, -2)
		if len(x) != ed25519.PublicKeySize {
			return nil, errors.New("invalid Ed25519 key")
		}
		k.ed = ed25519.PublicKey(x)
	default:
		return nil, fmt.Errorf("unsupported key type %d / algorithm %d", kty, alg)
	}
	return k, nil
}

func (k *coseKey) verify(data, sig []byte) bool {
	h := sha256.Sum256(data)
	switch {
	case k.ec != nil:
		return ecdsa.VerifyASN1(k.ec, h[:], sig)
	case k.rsa != nil && k.alg == -37:
		return rsa.VerifyPSS(k.rsa, crypto.SHA256, h[:], sig, nil) == nil
	case k.rsa != nil:
		return rsa.VerifyPKCS1v15(k.rsa, crypto.SHA256, h[:], sig) == nil
	case k.ed != nil:
		return ed25519.Verify(k.ed, data, sig)
	}
	return false
}

// --- ceremonies ---

type clientData struct {
	Type        string `json:"type"`
	Challenge   string `json:"challenge"`
	Origin      string `json:"origin"`
	CrossOrigin bool   `json:"crossOrigin"`
}

// checkClientData verifies the browser's part: what was done, for which
// challenge, on which page.
func checkClientData(raw []byte, typ string, challenge []byte, origin string) error {
	var cd clientData
	if err := json.Unmarshal(raw, &cd); err != nil {
		return errors.New("invalid client data")
	}
	if cd.Type != typ {
		return errors.New("wrong ceremony")
	}
	got, err := decodeB64URL(cd.Challenge)
	if err != nil || subtle.ConstantTimeCompare(got, challenge) != 1 {
		return errors.New("wrong or expired challenge")
	}
	if cd.Origin != origin || cd.CrossOrigin {
		return fmt.Errorf("wrong origin %q", cd.Origin)
	}
	return nil
}

// registration is a verified new credential.
type registration struct {
	credID, coseKey []byte
	signCount       uint32
	synced          bool
}

// verifyRegistration checks navigator.credentials.create's response.
func verifyRegistration(clientDataJSON, attestationObject, challenge []byte, origin, rpID string) (*registration, error) {
	if err := checkClientData(clientDataJSON, "webauthn.create", challenge, origin); err != nil {
		return nil, err
	}
	v, _, err := cborDecode(attestationObject)
	if err != nil {
		return nil, fmt.Errorf("attestation object: %w", err)
	}
	m, ok := v.(map[any]any)
	if !ok {
		return nil, errors.New("attestation object is not a map")
	}
	raw, _ := m["authData"].([]byte)
	ad, err := parseAuthData(raw)
	if err != nil {
		return nil, err
	}
	want := sha256.Sum256([]byte(rpID))
	if !bytes.Equal(ad.rpIDHash, want[:]) {
		return nil, errors.New("the passkey is for another site")
	}
	if ad.flags&flagUP == 0 {
		return nil, errors.New("no user presence")
	}
	if ad.flags&flagAT == 0 || ad.credID == nil {
		return nil, errors.New("no credential in the response")
	}
	if _, err := parseCOSEKey(ad.coseKey); err != nil {
		return nil, err
	}
	return &registration{credID: ad.credID, coseKey: ad.coseKey, signCount: ad.signCount, synced: ad.flags&flagBE != 0}, nil
}

// assertion is a verified login.
type assertion struct {
	signCount uint32
	verified  bool // the authenticator checked the user (PIN, fingerprint, face)
}

// verifyAssertion checks navigator.credentials.get's response against a
// stored public key.
func verifyAssertion(clientDataJSON, authenticatorData, signature, challenge, coseKeyBytes []byte, origin, rpID string) (*assertion, error) {
	if err := checkClientData(clientDataJSON, "webauthn.get", challenge, origin); err != nil {
		return nil, err
	}
	ad, err := parseAuthData(authenticatorData)
	if err != nil {
		return nil, err
	}
	want := sha256.Sum256([]byte(rpID))
	if !bytes.Equal(ad.rpIDHash, want[:]) {
		return nil, errors.New("the passkey is for another site")
	}
	if ad.flags&flagUP == 0 {
		return nil, errors.New("no user presence")
	}
	key, err := parseCOSEKey(coseKeyBytes)
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256(clientDataJSON)
	signed := append(append([]byte(nil), authenticatorData...), h[:]...)
	if !key.verify(signed, signature) {
		return nil, errors.New("the signature is wrong")
	}
	return &assertion{signCount: ad.signCount, verified: ad.flags&flagUV != 0}, nil
}
