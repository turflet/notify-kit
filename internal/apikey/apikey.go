// Package apikey generates and hashes project API keys.
//
// Format: nk_<env>_<43 chars base64url> (256 bits of entropy). The prefix
// is not secret. Only HMAC-SHA256(pepper, key) is stored; the pepper lives
// outside the database, so a leaked table cannot be brute-forced offline.
package apikey

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
)

const (
	EnvLive = "live"
	EnvTest = "test"

	secretLen = 43 // base64url of 32 bytes, no padding
)

var ErrMalformed = errors.New("malformed api key")

// Generated is a freshly created key. Raw is shown once and never stored.
type Generated struct {
	Raw    string
	Prefix string
	Last4  string
}

// Generate creates a new key for env (live|test).
func Generate(env string) (Generated, error) {
	if env != EnvLive && env != EnvTest {
		return Generated{}, errors.New("environment must be live or test")
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return Generated{}, err
	}
	prefix := "nk_" + env + "_"
	raw := prefix + base64.RawURLEncoding.EncodeToString(b)
	return Generated{Raw: raw, Prefix: prefix, Last4: raw[len(raw)-4:]}, nil
}

// Validate checks the format before any database lookup.
func Validate(raw string) error {
	for _, p := range []string{"nk_live_", "nk_test_"} {
		if rest, ok := strings.CutPrefix(raw, p); ok {
			if len(rest) != secretLen {
				return ErrMalformed
			}
			if _, err := base64.RawURLEncoding.DecodeString(rest); err != nil {
				return ErrMalformed
			}
			return nil
		}
	}
	return ErrMalformed
}

// Hash returns HMAC-SHA256(pepper, raw).
func Hash(pepper []byte, raw string) []byte {
	m := hmac.New(sha256.New, pepper)
	m.Write([]byte(raw))
	return m.Sum(nil)
}
