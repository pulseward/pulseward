// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// docs/operations/configuration.md (published on the website) names every variable of .env.example,
// set or commented out; per-provider OIDC examples are covered by its PULSEWARD_OIDC_<ID>_* row.
func TestConfigurationDocs(t *testing.T) {
	env, err := os.ReadFile("../../../../.env.example")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile("../../../../docs/operations/configuration.md")
	if err != nil {
		t.Fatal(err)
	}
	example := regexp.MustCompile(`^PULSEWARD_OIDC_[A-Z0-9]+_(ISSUER|CLIENT_ID|CLIENT_SECRET|LABEL)$`)
	for _, m := range regexp.MustCompile(`(?m)^#? ?([A-Z][A-Z0-9_]+)=`).FindAllSubmatch(env, -1) {
		v := string(m[1])
		if !example.MatchString(v) && !strings.Contains(string(doc), "`"+v+"`") {
			t.Errorf("%s is in .env.example but not in docs/operations/configuration.md", v)
		}
	}
}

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

func TestTrustProxy(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	for v, want := range map[string]int{"": 0, "false": 0, "true": 1, "0": 0, "2": 2, "5": 5, "6": -1, "yes": -1, "-1": -1} {
		t.Setenv("PULSEWARD_TRUST_PROXY", v)
		c, err := Load()
		if want < 0 {
			if err == nil {
				t.Errorf("%q: no error", v)
			}
		} else if err != nil || c.TrustProxy != want {
			t.Errorf("%q: %d, %v; want %d", v, c.TrustProxy, err, want)
		}
	}
}
