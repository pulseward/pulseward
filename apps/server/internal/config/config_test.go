package config

import "testing"

func TestInt(t *testing.T) {
	const key = "PULSEWARD_CONFIG_TEST_INT"
	for v, want := range map[string]int{"": 7, "x": 7, "0": 1, "-3": 1, "12": 12} {
		t.Setenv(key, v)
		if got := Int(key, 7, 1); got != want {
			t.Errorf("%q: %d, want %d", v, got, want)
		}
	}
	t.Setenv(key, "0")
	if got := Int(key, 7, 0); got != 0 {
		t.Errorf("min 0: %d", got)
	}
}

func TestSecurityContact(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	for _, c := range []struct {
		contact, policy string
		ok              bool
	}{
		{"", "", true},
		{"mailto:security@example.com", "", true},
		{"https://example.com/report", "https://example.com/policy", true},
		{"security@example.com", "", false},
		{"http://example.com", "", false},
		{"mailto:nobody", "", false},
		{"https://example.com", "mailto:a@b.c", false},
		{"", "https://example.com/policy", false},
	} {
		t.Setenv("PULSEWARD_SECURITY_CONTACT", c.contact)
		t.Setenv("PULSEWARD_SECURITY_POLICY", c.policy)
		if _, err := Load(); (err == nil) != c.ok {
			t.Errorf("%q %q: err %v", c.contact, c.policy, err)
		}
	}
}
