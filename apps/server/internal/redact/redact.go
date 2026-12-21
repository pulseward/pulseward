// SPDX-License-Identifier: AGPL-3.0-only

// Package redact holds the privacy rules a project applies at ingest (Observe and Errors): keys to
// drop and built-in masks for text.
package redact

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

// Kinds are the built-in masks: email, card (Luhn), iban (mod 97), token (Bearer/Basic
// credentials, JWTs, key=value secrets), ip (IPv4/IPv6).
var Kinds = []string{"email", "card", "iban", "token", "ip"}

const maxKeys = 50

var keyRe = regexp.MustCompile(`^[^\s*]*(\*[^\s*]*)*$`)

// Validate returns the rules trimmed, sorted and without duplicates, and the field messages
// (dropKeys, mask) of what is wrong with them.
func Validate(dropKeys, mask []string) (keys, masks []string, bad map[string]string) {
	keys, masks, bad = []string{}, []string{}, map[string]string{}
	for _, k := range dropKeys {
		if k = strings.TrimSpace(k); k == "" {
			continue
		}
		if len(k) > 256 || !keyRe.MatchString(k) || strings.Trim(k, "*") == "" {
			bad["dropKeys"] = fmt.Sprintf("%.60q is not a key: no spaces, * matches any characters, not only *", k)
		}
		keys = append(keys, k)
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	if len(keys) > maxKeys {
		bad["dropKeys"] = fmt.Sprintf("at most %d keys", maxKeys)
	}
	for _, k := range mask {
		if !slices.Contains(Kinds, k) {
			bad["mask"] = "must be among " + strings.Join(Kinds, ", ")
		}
		masks = append(masks, k)
	}
	slices.Sort(masks)
	return keys, slices.Compact(masks), bad
}

// Rules is the compiled form; read-only, safe for concurrent use.
type Rules struct {
	exact map[string]bool
	glob  *regexp.Regexp // nil without globs
	masks []func(string) string
	ip    []func(string) string
}

// New compiles valid rules: dropKeys exact or globs with *, mask of Kinds.
func New(dropKeys, mask []string) *Rules {
	r := &Rules{exact: map[string]bool{}}
	var globs []string
	for _, k := range dropKeys {
		if strings.Contains(k, "*") {
			globs = append(globs, strings.ReplaceAll(regexp.QuoteMeta(k), `\*`, `.*`))
		} else {
			r.exact[k] = true
		}
	}
	if len(globs) > 0 {
		r.glob = regexp.MustCompile(`^(?:` + strings.Join(globs, "|") + `)$`)
	}
	// Tokens first: a JWT or URL secret must not be half-masked as an email or IP.
	for _, k := range []string{"token", "email", "iban", "card"} {
		if slices.Contains(mask, k) {
			r.masks = append(r.masks, maskFuncs[k]...)
		}
	}
	if slices.Contains(mask, "ip") {
		r.ip = maskFuncs["ip"]
	}
	return r
}

func (r *Rules) HasKeys() bool  { return len(r.exact) > 0 || r.glob != nil }
func (r *Rules) HasMasks() bool { return len(r.masks)+len(r.ip) > 0 }

// WithoutIP is r without its ip mask, for text whose version numbers look like addresses.
func (r *Rules) WithoutIP() *Rules { return &Rules{exact: r.exact, glob: r.glob, masks: r.masks} }

// Drops: k is one of the keys to drop (case-sensitive).
func (r *Rules) Drops(k string) bool {
	return r.exact[k] || (r.glob != nil && r.glob.MatchString(k))
}

// Mask replaces what the masks find in s.
func (r *Rules) Mask(s string) string {
	for _, f := range r.masks {
		s = f(s)
	}
	for _, f := range r.ip {
		s = f(s)
	}
	return s
}

// Built-in masks. Each pattern is linear (RE2); validators keep false positives down.
var (
	emailRe   = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9\-]+(?:\.[A-Za-z0-9\-]+)*\.[A-Za-z]{2,}`)
	cardRe    = regexp.MustCompile(`\b[2-6]\d(?:[ -]?\d){13,17}\b`) // 15-19 digits of the card networks' ranges (not timestamps)
	ibanRe    = regexp.MustCompile(`\b[A-Z]{2}\d{2}(?: ?[A-Z0-9]){11,30}\b`)
	authRe    = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9\-._~+/]{16,}=*`)
	jwtRe     = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]+`)
	secretRe  = regexp.MustCompile(`(?i)\b([a-z0-9_.-]*(?:api[_-]?key|apikey|token|secret|password|passwd|pwd))=[^\s&"',;]+`)
	ipv4Re    = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	ipv6Re    = regexp.MustCompile(`(?:[0-9A-Fa-f]{0,4}:){2,7}(?:\d{1,3}(?:\.\d{1,3}){3}|[0-9A-Fa-f]{1,4})?`)
	maskFuncs = map[string][]func(string) string{
		"token": {
			func(s string) string { return authRe.ReplaceAllString(s, "$1 [token]") },
			func(s string) string { return replaceIf(s, "eyJ", jwtRe, "[token]") },
			func(s string) string { return replaceIf(s, "=", secretRe, "$1=[token]") },
		},
		"email": {func(s string) string { return replaceIf(s, "@", emailRe, "[email]") }},
		"iban":  {func(s string) string { return replaceValid(s, ibanRe, validIBAN, "[iban]") }},
		"card":  {func(s string) string { return replaceValid(s, cardRe, luhn, "[card]") }},
		"ip": {
			func(s string) string {
				if !strings.Contains(s, ":") {
					return s
				}
				return replaceValid(s, ipv6Re, func(c string) bool { a, err := netip.ParseAddr(c); return err == nil && a.Is6() }, "[ip]")
			},
			func(s string) string {
				if !strings.Contains(s, ".") {
					return s
				}
				return replaceValid(s, ipv4Re, func(c string) bool { _, err := netip.ParseAddr(c); return err == nil }, "[ip]")
			},
		},
	}
)

func replaceIf(s, hint string, re *regexp.Regexp, repl string) string {
	if !strings.Contains(s, hint) {
		return s
	}
	return re.ReplaceAllString(s, repl)
}

// replaceValid replaces the matches of re that valid accepts and that stand alone (no letter,
// digit or colon right before or after: "std::vector" is no IPv6 address).
func replaceValid(s string, re *regexp.Regexp, valid func(string) bool, repl string) string {
	idx := re.FindAllStringIndex(s, -1)
	if idx == nil {
		return s
	}
	var sb strings.Builder
	last := 0
	for _, ix := range idx {
		if (ix[0] > 0 && wordish(s[ix[0]-1])) || (ix[1] < len(s) && wordish(s[ix[1]])) || !valid(s[ix[0]:ix[1]]) {
			continue
		}
		sb.WriteString(s[last:ix[0]])
		sb.WriteString(repl)
		last = ix[1]
	}
	if last == 0 {
		return s
	}
	sb.WriteString(s[last:])
	return sb.String()
}

func wordish(c byte) bool {
	return c == ':' || c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func luhn(s string) bool {
	sum, n := 0, 0
	for i := len(s) - 1; i >= 0; i-- {
		c := s[i]
		if c < '0' || c > '9' {
			continue
		}
		d := int(c - '0')
		if n%2 == 1 {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
		n++
	}
	return n >= 15 && sum%10 == 0
}

// validIBAN checks the ISO 13616 mod-97 checksum.
func validIBAN(s string) bool {
	s = strings.ReplaceAll(s, " ", "")
	if len(s) < 15 || len(s) > 34 {
		return false
	}
	n := 0
	for _, c := range s[4:] + s[:4] {
		switch {
		case c >= '0' && c <= '9':
			n = (n*10 + int(c-'0')) % 97
		case c >= 'A' && c <= 'Z':
			n = (n*100 + int(c-'A'+10)) % 97
		default:
			return false
		}
	}
	return n == 1
}
