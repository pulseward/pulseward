package auth

import (
	"fmt"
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

func TestLimiter(t *testing.T) {
	l := newLimiter()
	now := time.Unix(0, 0)
	l.now = func() time.Time { return now }
	for i := range 3 {
		if !l.allow("k", 3, time.Minute) {
			t.Fatalf("hit %d rejected", i)
		}
	}
	if l.allow("k", 3, time.Minute) {
		t.Fatal("4th hit allowed")
	}
	now = now.Add(61 * time.Second)
	if !l.allow("k", 3, time.Minute) {
		t.Fatal("window did not slide")
	}
}

func TestLimiterFloodKeepsBlockedKeys(t *testing.T) {
	l := newLimiter()
	l.maxKeys = 10
	now := time.Unix(0, 0)
	l.now = func() time.Time { return now }
	l.allow("attacker", 1, time.Hour)
	if l.allow("attacker", 1, time.Hour) {
		t.Fatal("not blocked")
	}
	for i := range 100 { // spray unique keys
		now = now.Add(time.Millisecond)
		if !l.allow(fmt.Sprintf("spray-%d", i), 5, time.Hour) {
			t.Fatalf("newcomer %d refused", i)
		}
	}
	if len(l.keys) > 10 {
		t.Fatalf("limiter grew past its cap: %d keys", len(l.keys))
	}
	if l.allow("attacker", 1, time.Hour) {
		t.Fatal("flooding unblocked a blocked key")
	}
}

func TestLimiterFullOfBlockedKeysAdmitsNewcomer(t *testing.T) {
	l := newLimiter()
	l.maxKeys = 2
	now := time.Unix(0, 0)
	l.now = func() time.Time { return now }
	l.allow("a", 1, time.Hour)
	now = now.Add(time.Second)
	l.allow("b", 1, time.Hour)
	if !l.allow("c", 1, time.Hour) {
		t.Fatal("newcomer refused because the table is full")
	}
	if _, ok := l.keys["b"]; !ok {
		t.Fatal("evicted the later block instead of the one ending soonest")
	}
}

func TestLimiterReclaimsExpiredKeys(t *testing.T) {
	l := newLimiter()
	now := time.Unix(0, 0)
	l.now = func() time.Time { return now }
	for i := range 50 {
		l.allow(fmt.Sprintf("k%d", i), 3, time.Minute)
	}
	now = now.Add(2 * time.Minute) // past sweepEvery and every window
	l.allow("fresh", 3, time.Minute)
	if len(l.keys) != 1 {
		t.Fatalf("expired keys not reclaimed: %d keys", len(l.keys))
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
