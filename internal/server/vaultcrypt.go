package server

// The vault format (version 1). The browser (webassets/vault.mjs) writes
// it with WebCrypto; this file reads and writes the same format in Go, for
// `talanor vault decrypt` and the tests.
//
// Key file /Vault/.vault.json:
//
//	{"v":1, "kdf":"PBKDF2-SHA256", "iter":600000, "salt":"<base64>",
//	 "key":"<base64 of 12-byte nonce || AES-256-GCM(passphrase key, data key)>"}
//
// The passphrase key is PBKDF2-SHA256(passphrase, salt, iter, 32 bytes);
// it only wraps the random 32-byte data key, so changing the passphrase
// rewrites the key file, not the files.
//
// Encrypted file <random>.gnv:
//
//	"GNV1" | 8-byte random nonce prefix | uint32 header length | header
//	then chunks: uint32 length | AES-256-GCM(data key, chunk)
//
// The header is GCM with nonce prefix||FFFFFFFF and additional data "GNV1h";
// it holds JSON {"name","mime","size","mtime"}. Chunk i (1 MiB of plain
// text, the last one shorter, at least one) uses nonce prefix||uint32(i)
// and additional data "GNV1c"||uint32(i)||final byte (1 for the last), so
// chunks cannot be reordered, dropped or the file cut short. Integers are
// big endian.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const (
	vaultMagic     = "GNV1"
	vaultChunk     = 1 << 20
	vaultIter      = 600000
	maxVaultHeader = 64 << 10
)

// VaultConfig is the key file.
type VaultConfig struct {
	V    int    `json:"v"`
	KDF  string `json:"kdf"`
	Iter int    `json:"iter"`
	Salt string `json:"salt"`
	Key  string `json:"key"`
}

// VaultHeader describes the file inside an encrypted file.
type VaultHeader struct {
	Name  string `json:"name"`
	Mime  string `json:"mime"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
}

var ErrVaultPassphrase = errors.New("wrong passphrase")

func vaultGCM(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// NewVaultConfig makes a key file for passphrase with a new data key.
func NewVaultConfig(passphrase string, iter int) ([]byte, []byte, error) {
	dk := make([]byte, 32)
	rand.Read(dk)
	cfg, err := WrapVaultKey(dk, passphrase, iter)
	return cfg, dk, err
}

// WrapVaultKey writes a key file holding dk under passphrase.
func WrapVaultKey(dk []byte, passphrase string, iter int) ([]byte, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	pk, err := pbkdf2.Key(sha256.New, passphrase, salt, iter, 32)
	if err != nil {
		return nil, err
	}
	g, err := vaultGCM(pk)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, 12)
	rand.Read(nonce)
	wrapped := g.Seal(append([]byte(nil), nonce...), nonce, dk, nil)
	return json.Marshal(VaultConfig{V: 1, KDF: "PBKDF2-SHA256", Iter: iter, Salt: base64.StdEncoding.EncodeToString(salt),
		Key: base64.StdEncoding.EncodeToString(wrapped)})
}

// UnlockVault returns the data key of a key file.
func UnlockVault(config []byte, passphrase string) ([]byte, error) {
	var c VaultConfig
	if err := json.Unmarshal(config, &c); err != nil {
		return nil, fmt.Errorf("key file: %w", err)
	}
	if c.V != 1 || c.KDF != "PBKDF2-SHA256" || c.Iter < 1000 || c.Iter > 10_000_000 {
		return nil, errors.New("unknown key file version")
	}
	salt, err1 := base64.StdEncoding.DecodeString(c.Salt)
	wrapped, err2 := base64.StdEncoding.DecodeString(c.Key)
	if err := errors.Join(err1, err2); err != nil || len(wrapped) < 12+16 {
		return nil, errors.New("damaged key file")
	}
	pk, err := pbkdf2.Key(sha256.New, passphrase, salt, c.Iter, 32)
	if err != nil {
		return nil, err
	}
	g, err := vaultGCM(pk)
	if err != nil {
		return nil, err
	}
	dk, err := g.Open(nil, wrapped[:12], wrapped[12:], nil)
	if err != nil {
		return nil, ErrVaultPassphrase
	}
	return dk, nil
}

func vaultNonce(prefix []byte, i uint32) []byte {
	return binary.BigEndian.AppendUint32(append([]byte(nil), prefix...), i)
}

func chunkAAD(i uint32, final bool) []byte {
	b := binary.BigEndian.AppendUint32([]byte("GNV1c"), i)
	if final {
		return append(b, 1)
	}
	return append(b, 0)
}

// EncryptVaultFile writes in, described by h, encrypted to out.
func EncryptVaultFile(dk []byte, h VaultHeader, in io.Reader, out io.Writer) error {
	g, err := vaultGCM(dk)
	if err != nil {
		return err
	}
	prefix := make([]byte, 8)
	rand.Read(prefix)
	hj, _ := json.Marshal(h)
	head := g.Seal(nil, vaultNonce(prefix, 0xFFFFFFFF), hj, []byte("GNV1h"))
	buf := append([]byte(vaultMagic), prefix...)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(head)))
	if _, err := out.Write(append(buf, head...)); err != nil {
		return err
	}
	cur := make([]byte, vaultChunk)
	n, err := io.ReadFull(in, cur)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return err
	}
	cur = cur[:n]
	for i := uint32(0); ; i++ {
		if i == 0xFFFFFFFF {
			return errors.New("file too large")
		}
		next := make([]byte, vaultChunk)
		m, err := io.ReadFull(in, next)
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			return err
		}
		final := m == 0
		ct := g.Seal(nil, vaultNonce(prefix, i), cur, chunkAAD(i, final))
		if _, err := out.Write(binary.BigEndian.AppendUint32(nil, uint32(len(ct)))); err != nil {
			return err
		}
		if _, err := out.Write(ct); err != nil {
			return err
		}
		if final {
			return nil
		}
		cur = next[:m]
	}
}

// DecryptVaultFile reads an encrypted file and writes the content to out
// (which may be nil to read only the header).
func DecryptVaultFile(dk []byte, in io.Reader, out io.Writer) (*VaultHeader, error) {
	g, err := vaultGCM(dk)
	if err != nil {
		return nil, err
	}
	fixed := make([]byte, 16)
	if _, err := io.ReadFull(in, fixed); err != nil || string(fixed[:4]) != vaultMagic {
		return nil, errors.New("not a vault file")
	}
	prefix := fixed[4:12]
	hl := binary.BigEndian.Uint32(fixed[12:16])
	if hl < 16 || hl > maxVaultHeader {
		return nil, errors.New("damaged vault file")
	}
	head := make([]byte, hl)
	if _, err := io.ReadFull(in, head); err != nil {
		return nil, errors.New("damaged vault file")
	}
	hj, err := g.Open(nil, vaultNonce(prefix, 0xFFFFFFFF), head, []byte("GNV1h"))
	if err != nil {
		return nil, errors.New("this file belongs to another vault, or is damaged")
	}
	var h VaultHeader
	if err := json.Unmarshal(hj, &h); err != nil {
		return nil, errors.New("damaged vault file")
	}
	if out == nil {
		return &h, nil
	}
	var total int64
	for i := uint32(0); ; i++ {
		var lb [4]byte
		if _, err := io.ReadFull(in, lb[:]); err != nil {
			return nil, errors.New("the file is cut short")
		}
		cl := binary.BigEndian.Uint32(lb[:])
		if cl < 16 || cl > vaultChunk+16 {
			return nil, errors.New("damaged vault file")
		}
		ct := make([]byte, cl)
		if _, err := io.ReadFull(in, ct); err != nil {
			return nil, errors.New("the file is cut short")
		}
		// The last chunk is the one marked final; try that first when the
		// stream ends here.
		var pt []byte
		var final bool
		if pt, err = g.Open(nil, vaultNonce(prefix, i), ct, chunkAAD(i, false)); err != nil {
			if pt, err = g.Open(nil, vaultNonce(prefix, i), ct, chunkAAD(i, true)); err != nil {
				return nil, fmt.Errorf("chunk %d is damaged", i)
			}
			final = true
		}
		if _, err := out.Write(pt); err != nil {
			return nil, err
		}
		total += int64(len(pt))
		if final {
			if n, _ := in.Read(make([]byte, 1)); n > 0 {
				return nil, errors.New("data after the end of the file")
			}
			break
		}
	}
	if total != h.Size {
		return nil, fmt.Errorf("size %d instead of %d", total, h.Size)
	}
	return &h, nil
}
