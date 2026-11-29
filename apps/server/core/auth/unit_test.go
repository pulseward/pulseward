// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"testing"
	"time"
)

// RFC 6238 appendix B, SHA1 (seed "12345678901234567890", 8 digits).
func TestTOTPVectors(t *testing.T) {
	secret := []byte("12345678901234567890")
	for _, c := range []struct {
		unix int64
		want string
	}{
		{59, "94287082"}, {1111111109, "07081804"}, {1111111111, "14050471"},
		{1234567890, "89005924"}, {2000000000, "69279037"}, {20000000000, "65353130"},
	} {
		if got := hotp(secret, uint64(totpStep(time.Unix(c.unix, 0))), 8); got != c.want {
			t.Errorf("T=%d: %s, want %s", c.unix, got, c.want)
		}
	}
}

func TestMatchTOTPWindow(t *testing.T) {
	secret := newTOTPSecret()
	now := time.Unix(1_700_000_000, 0)
	cur := totpStep(now)
	for d, want := range map[int64]bool{-2: false, -1: true, 0: true, 1: true, 2: false} {
		code := hotp(secret, uint64(cur+d), 6)
		if got := matchTOTP(secret, code, now) == cur+d; got != want {
			t.Errorf("step offset %d: matched %v, want %v", d, got, want)
		}
	}
	if matchTOTP(secret, "12345", now) != 0 {
		t.Error("short code accepted")
	}
}

func TestSafeRedirect(t *testing.T) {
	for in, want := range map[string]string{
		"/acme/web": "/acme/web", "/account?x=1": "/account?x=1", "": "/", "https://evil.example": "/",
		"//evil.example": "/", `/\evil.example`: "/", "/\t/evil.example": "/", "evil": "/", "/a\nb": "/",
	} {
		if got := safeRedirect(in); got != want {
			t.Errorf("safeRedirect(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPasswordHash(t *testing.T) {
	h := hashPassword("correct horse battery")
	if !verifyPassword(h, "correct horse battery") || verifyPassword(h, "wrong horse battery") || verifyPassword("garbage", "x") {
		t.Fatal("argon2id round trip failed")
	}
}

func TestIPKey(t *testing.T) {
	if ipKey("2001:db8:1:2:aaaa::1") != ipKey("2001:db8:1:2:bbbb::9") {
		t.Error("same /64 in different buckets")
	}
	if ipKey("2001:db8:1:2::1") == ipKey("2001:db8:1:3::1") {
		t.Error("different /64 share a bucket")
	}
	if ipKey("203.0.113.7") != "203.0.113.7" || ipKey("::ffff:203.0.113.7") != "::ffff:203.0.113.7" {
		t.Error("IPv4 changed")
	}
}

func TestMicrosoftConfig(t *testing.T) {
	for tenant, multi := range map[string]bool{"common": true, "organizations": true, "consumers": true,
		"8eaef023-2b34-4da1-9baa-8bc8c9d6a490": false} {
		if got := microsoftConfig(tenant).IssuerTemplate != ""; got != multi {
			t.Errorf("tenant %s: templated issuer %v, want %v", tenant, got, multi)
		}
	}
}

func TestSealOpen(t *testing.T) {
	key := deriveKey(make([]byte, 32), "x")
	s := seal(key, []byte("secret"))
	if p, err := open(key, s); err != nil || string(p) != "secret" {
		t.Fatal("round trip failed")
	}
	s[len(s)-1] ^= 1
	if _, err := open(key, s); err == nil {
		t.Fatal("tampered ciphertext accepted")
	}
}
