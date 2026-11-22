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
	l.maxKeys = 2
	l.allow("a", 1, time.Minute)
	l.allow("b", 1, time.Minute)
	if len(l.hits) > 2 {
		t.Fatalf("limiter grew past its cap: %d keys", len(l.hits))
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
