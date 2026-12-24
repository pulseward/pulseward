// SPDX-License-Identifier: AGPL-3.0-only

// Package webpush sends Web Push messages (RFC 8030) with the standard library: the payload is
// encrypted for the browser (RFC 8291, aes128gcm) and the request signed with the server's key
// (VAPID, RFC 8292). The push service in between sees when a device gets a message, not what it says.
package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/safehttp"
)

const (
	recordSize = 4096
	// MaxPayload is what fits into one record: push services accept 4096 bytes including the header
	// (86), the padding delimiter (1) and the tag (16).
	MaxPayload = recordSize - 86 - 1 - 16
	ttl        = 24 * time.Hour // how long the push service keeps a message for a device that is offline
	tokenTTL   = 12 * time.Hour // at most 24 h (RFC 8292)
)

var (
	// ErrGone: the subscription no longer exists; delete it.
	ErrGone = errors.New("the push subscription has ended")
	// ErrRejected: a retry will not help.
	ErrRejected = errors.New("rejected")
)

var b64 = base64.RawURLEncoding

// Key is the server's VAPID key pair.
type Key struct {
	priv *ecdsa.PrivateKey
	pub  []byte // uncompressed point
}

// NewKey derives the key pair from the instance's master key, so nothing has to be stored. Another
// master key means another key pair: browsers must then subscribe again.
func NewKey(master []byte) (*Key, error) {
	// A hash above the curve's order is no valid key (chance 2^-32): then take the next one.
	for i := range byte(8) {
		h := hmac.New(sha256.New, master)
		h.Write(append([]byte("pulseward/webpush/vapid"), i))
		if priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), h.Sum(nil)); err == nil {
			pub, err := priv.PublicKey.Bytes()
			return &Key{priv: priv, pub: pub}, err
		}
	}
	return nil, errors.New("webpush: cannot derive a key")
}

// Public is the applicationServerKey for the browser's PushManager.subscribe.
func (k *Key) Public() string { return b64.EncodeToString(k.pub) }

// authorization is the VAPID header for a push service (its origin): a JWT signed with ES256.
func (k *Key) authorization(origin, subject string, now time.Time) (string, error) {
	claims, _ := json.Marshal(map[string]any{"aud": origin, "exp": now.Add(tokenTTL).Unix(), "sub": subject})
	tok := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64.EncodeToString(claims)
	sum := sha256.Sum256([]byte(tok))
	r, s, err := ecdsa.Sign(rand.Reader, k.priv, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return "vapid t=" + tok + "." + b64.EncodeToString(sig) + ", k=" + k.Public(), nil
}

// Subscription is the browser's PushSubscription.toJSON().
type Subscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// Check validates a subscription sent by a client; the message is for people.
func (s *Subscription) Check() error {
	if len(s.Endpoint) > 2048 {
		return errors.New("the push endpoint is too long")
	}
	if err := safehttp.CheckURL(s.Endpoint); err != nil {
		return fmt.Errorf("the push endpoint %w", err)
	}
	if u, _ := url.Parse(s.Endpoint); u.Scheme != "https" {
		return errors.New("the push endpoint must start with https://")
	}
	if _, _, err := s.keys(); err != nil {
		return errors.New("the subscription keys are not valid")
	}
	return nil
}

func (s *Subscription) keys() (*ecdh.PublicKey, []byte, error) {
	p, err := b64.DecodeString(s.Keys.P256dh)
	if err != nil {
		return nil, nil, err
	}
	pub, err := ecdh.P256().NewPublicKey(p)
	if err != nil {
		return nil, nil, err
	}
	auth, err := b64.DecodeString(s.Keys.Auth)
	if err == nil && len(auth) != 16 {
		err = errors.New("auth secret must be 16 bytes")
	}
	return pub, auth, err
}

// encrypt builds the aes128gcm body (RFC 8291 section 3.4, RFC 8188) as one record. as and salt are
// fresh per message.
func (s *Subscription) encrypt(payload []byte, as *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(payload) > MaxPayload {
		return nil, fmt.Errorf("%w: the payload is too large", ErrRejected)
	}
	ua, auth, err := s.keys()
	if err != nil {
		return nil, err
	}
	shared, err := as.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPub := as.PublicKey().Bytes()
	ikm, err := hkdf.Key(sha256.New, shared, auth, "WebPush: info\x00"+string(ua.Bytes())+string(asPub), 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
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
	out := binary.BigEndian.AppendUint32(bytes.Clone(salt), recordSize)
	out = append(append(out, byte(len(asPub))), asPub...)
	return gcm.Seal(out, nonce, append(bytes.Clone(payload), 2), nil), nil // 2 ends the last record
}

// Send delivers payload to the push service. subject is the contact in the VAPID token (the
// instance's URL). Errors never contain the endpoint, which is a secret: whoever knows it is one key
// short of messaging the device.
func Send(ctx context.Context, client *http.Client, k *Key, subject string, s *Subscription, payload []byte, urgent bool) error {
	as, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	body, err := s.encrypt(payload, as, salt)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: invalid endpoint", ErrRejected)
	}
	auth, err := k.authorization(req.URL.Scheme+"://"+req.URL.Host, subject, time.Now())
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", fmt.Sprint(int(ttl.Seconds())))
	req.Header.Set("Urgency", map[bool]string{true: "high", false: "normal"}[urgent])
	res, err := client.Do(req)
	if err != nil {
		if errors.Is(err, safehttp.ErrBlocked) {
			return fmt.Errorf("%w: the endpoint resolves to a private or local address", ErrRejected)
		}
		return errors.New("the push service cannot be reached from this server") // err names the endpoint and the resolver
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	switch c := res.StatusCode; {
	case c/100 == 2:
		return nil
	case c == http.StatusNotFound || c == http.StatusGone:
		return ErrGone
	case c == http.StatusTooManyRequests || c/100 == 5:
		return fmt.Errorf("the push service answered HTTP %d", c)
	default:
		return fmt.Errorf("%w: the push service answered HTTP %d", ErrRejected, c)
	}
}
