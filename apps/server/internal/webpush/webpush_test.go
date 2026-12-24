// SPDX-License-Identifier: AGPL-3.0-only

package webpush

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func dec(t *testing.T, s string) []byte {
	t.Helper()
	b, err := b64.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// rfcSubscription is the receiver of RFC 8291, appendix A.
func rfcSubscription() *Subscription {
	s := &Subscription{Endpoint: "https://push.example.net/push/JzLQ3raZJfFBR0aqvOMsLrt54w4rJUsV"}
	s.Keys.P256dh = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	s.Keys.Auth = "BTBZMqHH6r4Tts7J_aSIgg"
	return s
}

func TestEncryptRFC8291(t *testing.T) {
	as, err := ecdh.P256().NewPrivateKey(dec(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := rfcSubscription().encrypt([]byte("When I grow up, I want to be a watermelon"), as, dec(t, "DGv6ra1nlYgDCS1FRnbzlw"))
	if err != nil {
		t.Fatal(err)
	}
	const want = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_" +
		"yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if b64.EncodeToString(got) != want {
		t.Errorf("got  %s\nwant %s", b64.EncodeToString(got), want)
	}
	if b, err := rfcSubscription().encrypt(make([]byte, MaxPayload), as, make([]byte, 16)); err != nil || len(b) != 4096 {
		t.Errorf("largest payload: %d bytes, %v", len(b), err)
	}
	if _, err := rfcSubscription().encrypt(make([]byte, MaxPayload+1), as, make([]byte, 16)); err == nil {
		t.Error("too large payload accepted")
	}
}

func TestKey(t *testing.T) {
	a, err := NewKey([]byte("master"))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := NewKey([]byte("master")); a.Public() != b.Public() {
		t.Error("the key is not stable")
	}
	if b, _ := NewKey([]byte("other")); a.Public() == b.Public() {
		t.Error("the key does not depend on the master key")
	}
	h, err := a.authorization("https://push.example.net", "https://pw.example", time.Unix(1000, 0))
	if err != nil {
		t.Fatal(err)
	}
	tok, k, _ := strings.Cut(strings.TrimPrefix(h, "vapid t="), ", k=")
	parts := strings.Split(tok, ".")
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), dec(t, k))
	if err != nil || len(parts) != 3 {
		t.Fatalf("%s: %v", h, err)
	}
	sum, sig := sha256.Sum256([]byte(parts[0]+"."+parts[1])), dec(t, parts[2])
	if len(sig) != 64 || !ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Error("bad signature")
	}
	var c struct {
		Aud, Sub string
		Exp      int64
	}
	if _ = json.Unmarshal(dec(t, parts[1]), &c); c.Aud != "https://push.example.net" || c.Sub != "https://pw.example" || c.Exp != 1000+12*3600 {
		t.Errorf("claims %+v", c)
	}
}

func TestCheck(t *testing.T) {
	if err := rfcSubscription().Check(); err != nil {
		t.Error(err)
	}
	for name, change := range map[string]func(*Subscription){
		"http":    func(s *Subscription) { s.Endpoint = "http://push.example.net/x" },
		"private": func(s *Subscription) { s.Endpoint = "https://10.0.0.1/x" },
		"empty":   func(s *Subscription) { s.Endpoint = "" },
		"point":   func(s *Subscription) { s.Keys.P256dh = b64.EncodeToString(make([]byte, 65)) },
		"auth":    func(s *Subscription) { s.Keys.Auth = "AAAA" },
	} {
		s := rfcSubscription()
		change(s)
		if s.Check() == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestSend(t *testing.T) {
	code := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("TTL") != "86400" || r.Header.Get("Urgency") != "high" ||
			!strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") {
			t.Errorf("headers %v", r.Header)
		}
		w.WriteHeader(code)
	}))
	defer srv.Close()
	k, _ := NewKey([]byte("master"))
	s := rfcSubscription()
	s.Endpoint = srv.URL + "/secret-endpoint"
	send := func(c int) error {
		code = c
		return Send(context.Background(), srv.Client(), k, "https://pw.example", s, []byte("{}"), true)
	}
	if err := send(201); err != nil {
		t.Error(err)
	}
	if err := send(410); !errors.Is(err, ErrGone) {
		t.Error(err)
	}
	if err := send(403); !errors.Is(err, ErrRejected) {
		t.Error(err)
	}
	if err := send(503); err == nil || errors.Is(err, ErrRejected) || errors.Is(err, ErrGone) {
		t.Error(err)
	}
	srv.Close()
	if err := send(201); err == nil || strings.Contains(err.Error(), "secret-endpoint") {
		t.Errorf("endpoint in error: %v", err)
	}
}
