// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"encoding/json"
	"testing"
)

// The policy carries a per-project test token; a fetch with X-Pulseward-Guarded marks guarding,
// and an access.blocked event with reason "test" proves blocking works. Each shows in coverage.
func TestSelfTestCoverage(t *testing.T) {
	e := newEnv(t)
	a, b := e.project("", ""), e.project("", "")
	token := func(p proj, guarded string) string {
		t.Helper()
		h := map[string]string{"Authorization": "Bearer " + p.key}
		if guarded != "" {
			h[guardedHeader] = guarded
		}
		code, _, body := e.do("GET", "/ingest/security/v1/policy", h, nil)
		var d policyDoc
		if err := json.Unmarshal(body, &d); code != 200 || err != nil {
			t.Fatalf("policy: %d %v", code, err)
		}
		return d.TestToken
	}
	ta := token(a, "")
	if len(ta) != 32 || ta == token(b, "") || ta != token(a, "") {
		t.Fatalf("tokens: %q", ta)
	}
	type cov struct {
		Projects []struct {
			Project   string
			TestToken string
			Checks    []coverageItem
		}
	}
	seen := func() (map[string]bool, string) {
		c := get[cov](e, a.api("/coverage"), a.owner)
		out := map[string]bool{}
		for _, it := range c.Projects[0].Checks {
			out[it.Key] = it.LastSeen != nil
		}
		return out, c.Projects[0].TestToken
	}
	got, tok := seen()
	if !got["policy"] || got["guarded"] || got["block_test"] || tok != ta {
		t.Fatalf("after a plain fetch: %v %q", got, tok)
	}
	token(a, "0") // within the minute: no write needed, and 0 guarded requests never count
	if got, _ = seen(); got["guarded"] {
		t.Fatalf("guarded with 0: %v", got)
	}
	token(a, "3")
	e.send(a, ev("access.blocked", map[string]any{"attributes": map[string]any{"reason": "test"}}), ev("access.blocked", map[string]any{"attributes": map[string]any{"reason": "country"}}))
	if got, _ = seen(); !got["guarded"] || !got["block_test"] {
		t.Fatalf("after guarding and a test block: %v", got)
	}
}
