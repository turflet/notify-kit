// Package vault encrypts provider credentials with AES-256-GCM.
//
// Keys live outside PostgreSQL (environment / secret manager), each with a
// version. New ciphertexts use the active version; old versions stay
// readable until `notifykit reencrypt` moves every row to the active key.
// The additional authenticated data binds a ciphertext to its project and
// channel, so a row copied into another project fails to decrypt.
package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

var (
	ErrNoKeys          = errors.New("vault: no encryption keys configured")
	ErrUnknownVersion  = errors.New("vault: unknown encryption key version")
	ErrDecryptFailed   = errors.New("vault: decryption failed")
	errShortCiphertext = errors.New("vault: ciphertext too short")
)

// Keyring holds versioned 256-bit keys.
type Keyring struct {
	active int
	aeads  map[int]cipher.AEAD
}

// ParseKeyring parses "1:<base64 32 bytes>,2:<base64 32 bytes>" and the
// active version. An empty spec yields a keyring that refuses to encrypt
// (provider management then answers 503).
func ParseKeyring(spec string, active int) (*Keyring, error) {
	k := &Keyring{active: active, aeads: map[int]cipher.AEAD{}}
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return k, nil
	}

	for _, part := range strings.Split(spec, ",") {
		vs, b64, ok := strings.Cut(strings.TrimSpace(part), ":")
		if !ok {
			return nil, fmt.Errorf("vault: key entry must be <version>:<base64>")
		}
		v, err := strconv.Atoi(vs)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("vault: invalid key version %q", vs)
		}
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(raw) != 32 {
			return nil, fmt.Errorf("vault: key %d must be 32 bytes, base64-encoded", v)
		}
		if _, dup := k.aeads[v]; dup {
			return nil, fmt.Errorf("vault: duplicate key version %d", v)
		}
		block, err := aes.NewCipher(raw)
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		k.aeads[v] = aead
	}

	if _, ok := k.aeads[active]; !ok {
		return nil, fmt.Errorf("vault: active key version %d is not in the keyring", active)
	}
	return k, nil
}

// Enabled reports whether encryption is possible.
func (k *Keyring) Enabled() bool { return k != nil && len(k.aeads) > 0 }

// ActiveVersion returns the version used for new ciphertexts.
func (k *Keyring) ActiveVersion() int { return k.active }

// AAD returns the associated data for a project/channel credential.
func AAD(projectID, channel string) []byte {
	return []byte("notifykit/provider-credentials/v1|" + projectID + "|" + channel)
}

// Encrypt seals plaintext with the active key: nonce || ciphertext+tag.
func (k *Keyring) Encrypt(plaintext, aad []byte) ([]byte, int, error) {
	if !k.Enabled() {
		return nil, 0, ErrNoKeys
	}
	aead := k.aeads[k.active]
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, 0, err
	}
	return aead.Seal(nonce, nonce, plaintext, aad), k.active, nil
}

// Decrypt opens a ciphertext produced by Encrypt with key version.
func (k *Keyring) Decrypt(ciphertext []byte, version int, aad []byte) ([]byte, error) {
	if !k.Enabled() {
		return nil, ErrNoKeys
	}
	aead, ok := k.aeads[version]
	if !ok {
		return nil, ErrUnknownVersion
	}
	n := aead.NonceSize()
	if len(ciphertext) < n+aead.Overhead() {
		return nil, errShortCiphertext
	}
	out, err := aead.Open(nil, ciphertext[:n], ciphertext[n:], aad)
	if err != nil {
		return nil, ErrDecryptFailed
	}
	return out, nil
}

// GenerateKey returns a new random key, base64-encoded (for operators).
func GenerateKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}
