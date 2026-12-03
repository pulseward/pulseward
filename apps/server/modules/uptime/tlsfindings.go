// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"fmt"
	"time"
)

// tlsFinding is one way a monitor's TLS setup is not current: level "problem" (broken or about to
// break) or "notice" (works, but should be changed).
type tlsFinding struct {
	Level   string `json:"level"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// tlsFindings judges the stored tlsInfo of a monitor's last check. Guidance changes (key sizes,
// protocol versions, post-quantum), so these rules run at read time: a change here applies to
// every monitor at once, without new checks or a migration.
func tlsFindings(info *tlsInfo, warnDays int, now time.Time) []tlsFinding {
	if info == nil {
		return nil
	}
	var out []tlsFinding
	add := func(level, code, msg string) { out = append(out, tlsFinding{level, code, msg}) }
	if !info.Valid {
		add("problem", "invalid", "The certificate does not verify: "+info.Error+".")
	} else if days := int(info.NotAfter.Sub(now).Hours() / 24); warnDays > 0 && days < warnDays {
		add("problem", "expiring", fmt.Sprintf("The certificate expires in %d days. Renew it.", max(days, 0)))
	}
	var bits int
	if _, err := fmt.Sscanf(info.KeyAlgo, "RSA %d", &bits); err == nil && bits < 3072 {
		add("notice", "weak_key", fmt.Sprintf("RSA keys under 3072 bits (this one: %d) are deprecated by NIST after 2030 and disallowed after 2035, as quantum computers come within reach. Issue the certificate with ECDSA P-256 or RSA 3072 or more.", bits))
	}
	if info.Version != "" && info.Version != "TLS 1.3" {
		add("notice", "legacy_version", "The server negotiated "+info.Version+". Enable TLS 1.3 on the server or proxy.")
	}
	if info.KeyExchange != "" && !info.PostQuantum {
		add("notice", "not_post_quantum", "The key exchange relies on elliptic curves alone. Recorded traffic could be decrypted later if those break (quantum computers, new discrete-logarithm attacks). Enable the hybrid group X25519MLKEM768 on the server or proxy: current Go, OpenSSL 3.5, Caddy, nginx and Cloudflare support it.")
	}
	return out
}
