// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"os"
	"strings"
	"unicode/utf8"
)

// sealer encrypts monitor header values (often credentials) with AES-GCM under a key derived from
// PULSEWARD_SECRET_KEY. Without a valid key seal and open fail with errNoSecret.
type sealer struct{ key []byte }

var errNoSecret = errors.New("PULSEWARD_SECRET_KEY is not set")

func newSealer() sealer {
	// ponytail: read here because kernel.Deps carries no secret; auth validates the same variable at startup.
	master, err := base64.StdEncoding.DecodeString(os.Getenv("PULSEWARD_SECRET_KEY"))
	if err != nil || len(master) != 32 {
		return sealer{}
	}
	h := hmac.New(sha256.New, master)
	h.Write([]byte("pulseward/uptime/secrets"))
	return sealer{key: h.Sum(nil)}
}

func (s sealer) gcm() (cipher.AEAD, error) {
	if s.key == nil {
		return nil, errNoSecret
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (s sealer) Seal(plain string) (string, error) {
	g, err := s.gcm()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.NonceSize())
	_, _ = rand.Read(nonce)
	return base64.StdEncoding.EncodeToString(g.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func (s sealer) Open(sealed string) (string, error) {
	g, err := s.gcm()
	if err != nil {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(b) < g.NonceSize() {
		return "", errors.New("invalid sealed value")
	}
	plain, err := g.Open(nil, b[:g.NonceSize()], b[g.NonceSize():], nil)
	return string(plain), err
}

// cut shortens s to at most n runes, ending with an ellipsis.
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// cleanText drops what Postgres rejects in text and jsonb: NUL and invalid UTF-8.
func cleanText(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "")
}
