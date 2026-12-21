// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"

	"github.com/pulseward/pulseward/apps/server/internal/password"
)

func hashPassword(pw string) string          { return password.Hash(pw) }
func verifyPassword(encoded, pw string) bool { return password.Verify(encoded, pw) }

// dummyHash is verified against when the email is unknown, so timing does not reveal accounts.
var dummyHash = hashPassword("pulseward-dummy-password")

// newToken returns a random URL-safe token and its SHA-256 hash for storage.
func newToken() (string, []byte) {
	b := make([]byte, 32)
	rand.Read(b)
	tok := base64.RawURLEncoding.EncodeToString(b)
	return tok, hashToken(tok)
}

func hashToken(tok string) []byte {
	h := sha256.Sum256([]byte(tok))
	return h[:]
}

// hashCode is the stored form of a recovery code: an HMAC under a key derived from
// PULSEWARD_SECRET_KEY, so a database dump alone allows no offline search over the 50-bit codes.
func hashCode(key []byte, code string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(code))
	return m.Sum(nil)
}

// deriveKey derives a purpose-bound subkey from the master key.
func deriveKey(master []byte, purpose string) []byte {
	m := hmac.New(sha256.New, master)
	m.Write([]byte("pulseward/auth/" + purpose))
	return m.Sum(nil)
}

func seal(key, plain []byte) []byte {
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, gcm.NonceSize())
	rand.Read(nonce)
	return gcm.Seal(nonce, nonce, plain, nil)
}

func open(key, sealed []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(sealed) < gcm.NonceSize() {
		return nil, errors.New("ciphertext too short")
	}
	return gcm.Open(nil, sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():], nil)
}
