// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTLSFindings(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	clean := func() *tlsInfo {
		return &tlsInfo{Valid: true, NotAfter: now.AddDate(0, 0, 60), KeyAlgo: "ECDSA P-256",
			Version: "TLS 1.3", KeyExchange: "X25519MLKEM768", PostQuantum: true}
	}
	with := func(f func(*tlsInfo)) *tlsInfo { i := clean(); f(i); return i }
	cases := []struct {
		name     string
		info     *tlsInfo
		warnDays int
		want     []string
	}{
		{"no info", nil, 14, nil},
		{"clean", clean(), 14, nil},
		{"invalid", with(func(i *tlsInfo) { i.Valid, i.Error = false, "x509: unknown authority" }), 14, []string{"invalid"}},
		{"expiring", with(func(i *tlsInfo) { i.NotAfter = now.AddDate(0, 0, 5) }), 14, []string{"expiring"}},
		{"expiring off", with(func(i *tlsInfo) { i.NotAfter = now.AddDate(0, 0, 5) }), 0, nil},
		{"not yet expiring", with(func(i *tlsInfo) { i.NotAfter = now.AddDate(0, 0, 20) }), 14, nil},
		{"expired", with(func(i *tlsInfo) { i.Valid, i.Error, i.NotAfter = false, "expired", now.AddDate(0, 0, -1) }), 14, []string{"invalid"}},
		{"rsa 2048", with(func(i *tlsInfo) { i.KeyAlgo = "RSA 2048" }), 14, []string{"weak_key"}},
		{"rsa 3072", with(func(i *tlsInfo) { i.KeyAlgo = "RSA 3072" }), 14, nil},
		{"rsa 4096", with(func(i *tlsInfo) { i.KeyAlgo = "RSA 4096" }), 14, nil},
		{"ed25519", with(func(i *tlsInfo) { i.KeyAlgo = "Ed25519" }), 14, nil},
		{"tls 1.2", with(func(i *tlsInfo) { i.Version = "TLS 1.2" }), 14, []string{"legacy_version"}},
		{"no handshake", with(func(i *tlsInfo) { i.Version, i.KeyExchange, i.PostQuantum = "", "", false }), 14, nil},
		{"not post-quantum", with(func(i *tlsInfo) { i.KeyExchange, i.PostQuantum = "X25519", false }), 14, []string{"not_post_quantum"}},
		{"all", with(func(i *tlsInfo) {
			i.Valid, i.Error, i.KeyAlgo, i.Version, i.KeyExchange, i.PostQuantum = false, "bad", "RSA 2048", "TLS 1.2", "X25519", false
		}), 14, []string{"invalid", "weak_key", "legacy_version", "not_post_quantum"}},
	}
	for _, c := range cases {
		got := tlsFindings(c.info, c.warnDays, now)
		var codes []string
		for _, f := range got {
			codes = append(codes, f.Code)
			if f.Message == "" {
				t.Errorf("%s: %s has no message", c.name, f.Code)
			}
			if want := map[bool]string{true: "problem", false: "notice"}[f.Code == "invalid" || f.Code == "expiring"]; f.Level != want {
				t.Errorf("%s: %s level %q, want %q", c.name, f.Code, f.Level, want)
			}
		}
		if !slices.Equal(codes, c.want) {
			t.Errorf("%s: codes %v, want %v", c.name, codes, c.want)
		}
	}
	if f := tlsFindings(with(func(i *tlsInfo) { i.Valid, i.Error = false, "x509: unknown authority" }), 14, now); !strings.Contains(f[0].Message, "x509: unknown authority") {
		t.Errorf("invalid message %q lacks the error", f[0].Message)
	}
}

// A monitor pointed at another target drops the old certificate, so its findings never outlive it.
func TestTLSInfoClearedOnNewTarget(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	mon := func(host string) map[string]any {
		return map[string]any{"name": "Site", "type": "http", "config": map[string]any{"url": "https://" + host + "/", "warnDays": 14}}
	}
	id := e.must(201, "POST", p.api("/monitors"), p.owner, mon("a.example"))["monitor"].(map[string]any)["id"].(string)
	if _, err := e.pool.Exec(t.Context(), `UPDATE uptime.monitors SET tls_info = '{"valid": true, "keyAlgorithm": "RSA 2048"}', tls_expires_at = now() WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	got := e.must(200, "PUT", p.api("/monitors/"+id), p.owner, mon("a.example"))["monitor"].(map[string]any)
	if got["tlsInfo"] == nil || got["tlsFindings"] == nil {
		t.Fatalf("same target lost its certificate: %v", got["tlsInfo"])
	}
	got = e.must(200, "PUT", p.api("/monitors/"+id), p.owner, mon("b.example"))["monitor"].(map[string]any)
	if got["tlsInfo"] != nil || got["tlsFindings"] != nil || got["tlsExpiresAt"] != nil {
		t.Fatalf("new target kept the old certificate: %v %v %v", got["tlsInfo"], got["tlsFindings"], got["tlsExpiresAt"])
	}
}
