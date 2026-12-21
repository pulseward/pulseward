// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"crypto/sha256"
	"regexp"
	"strings"
)

// Grouping decides which issue an event belongs to. The hash is prefixed with the algorithm
// version, so a future v2 never collides with v1 issues.

const groupingVersion = "v1"

// fingerprint is the SHA-256 of the grouping components.
func fingerprint(n *normalized) []byte {
	comps := defaultComponents(n)
	if len(n.Fingerprint) > 0 {
		comps = nil
		for _, f := range n.Fingerprint {
			if f == "{{ default }}" || f == "{{default}}" {
				comps = append(comps, defaultComponents(n)...)
			} else {
				comps = append(comps, "fp:"+f)
			}
		}
	}
	return hashComponents(comps)
}

func hashComponents(comps []string) []byte {
	h := sha256.New()
	h.Write([]byte(groupingVersion))
	for _, c := range comps {
		h.Write([]byte{0})
		h.Write([]byte(c))
	}
	return h.Sum(nil)
}

func defaultComponents(n *normalized) []string {
	var comps []string
	if len(n.Exceptions) > 0 {
		for _, e := range n.Exceptions {
			comps = append(comps, "type:"+e.Type)
			fs := frameComponents(e.Stacktrace)
			comps = append(comps, fs...)
			// Without frames the value is all there is; an exception without a type is a message
			// the SDK wrapped with a synthetic stack (captureMessage), and different messages from
			// one call site are different problems.
			if len(fs) == 0 || e.Type == "" {
				comps = append(comps, "value:"+normalizeValue(e.Value))
			}
		}
		return comps
	}
	if t := mainThread(n.Threads); t != nil {
		// A message with an attached stack trace: the message tells problems apart, the stack
		// keeps identical messages from different places apart.
		return append(frameComponents(t.Stacktrace), messageComponent(n)...)
	}
	if n.template != "" {
		return []string{"message:" + n.template}
	}
	if n.Message != "" {
		return []string{"message:" + normalizeValue(n.Message)}
	}
	return nil
}

func messageComponent(n *normalized) []string {
	if n.template != "" {
		return []string{"message:" + n.template}
	}
	if n.Message != "" {
		return []string{"message:" + normalizeValue(n.Message)}
	}
	return nil
}

// mainThread is the crashed or current thread, else the first one.
func mainThread(ts []Thread) *Thread {
	for i := range ts {
		if ts[i].Crashed || ts[i].Current {
			return &ts[i]
		}
	}
	if len(ts) > 0 {
		return &ts[0]
	}
	return nil
}

// groupFrames returns the in-app frames if there are any, else all.
func groupFrames(st *Stacktrace) []Frame {
	if st == nil {
		return nil
	}
	var inApp []Frame
	for _, f := range st.Frames {
		if f.InApp {
			inApp = append(inApp, f)
		}
	}
	if len(inApp) > 0 {
		return inApp
	}
	return st.Frames
}

// frameComponents: module (or normalized filename) and function, never line or column.
func frameComponents(st *Stacktrace) []string {
	var out []string
	for _, f := range groupFrames(st) {
		loc := f.Module
		if loc == "" {
			loc = normalizeFilename(f.Filename)
		}
		if loc == "" {
			loc = normalizeFilename(f.AbsPath)
		}
		out = append(out, "frame:"+loc+"|"+f.Function)
	}
	return out
}

var (
	tokenSep  = regexp.MustCompile(`[.\-_~]`)
	alnumRe   = regexp.MustCompile(`^[A-Za-z0-9]+$`)
	digitRe   = regexp.MustCompile(`[0-9]`)
	upperRe   = regexp.MustCompile(`[A-Z]`)
	lowerRe   = regexp.MustCompile(`[a-z]`)
	uuidRe    = regexp.MustCompile(`(?i)[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}`)
	emailRe   = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	ipv4Re    = regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}\b`)
	ipv6Re    = regexp.MustCompile(`(?i)\b([0-9a-f]{1,4}:){2,7}[0-9a-f]{1,4}\b`)
	hexRunRe  = regexp.MustCompile(`(?i)\b(0x)?[0-9a-f]{8,}\b`)
	numberRe  = regexp.MustCompile(`\d+(\.\d+)?`)
	schemeRe  = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.\-]*://[^/]*`)
	stripTail = regexp.MustCompile(`[?#].*$`)
)

// normalizeFilename drops scheme, host, query and fragment and replaces build hashes, so a
// redeploy does not split issues: https://x.io/assets/main.3f2a9c1b.js?v=2 -> /assets/main.<hash>.js
func normalizeFilename(name string) string {
	name = stripTail.ReplaceAllString(schemeRe.ReplaceAllString(name, ""), "")
	segs := strings.Split(name, "/")
	for i, seg := range segs {
		seps := tokenSep.FindAllString(seg, -1)
		toks := tokenSep.Split(seg, -1)
		var b strings.Builder
		for j, t := range toks {
			if hashLike(t, j > 0 && j < len(toks)-1) {
				t = "<hash>"
			}
			b.WriteString(t)
			if j < len(seps) {
				b.WriteString(seps[j])
			}
		}
		segs[i] = b.String()
	}
	if last := len(segs) - 1; last >= 0 {
		segs[last] = viteHash(segs[last])
	}
	return strings.Join(segs, "/")
}

// viteHashRe: Vite/Rollup's default 8-character base64url hash before the extension, which may
// itself contain "-" or "_" ("index-BoN-eFhJ.js") and so escapes the per-token check above.
var viteHashRe = regexp.MustCompile(`([.-])([A-Za-z0-9_-]{8})(\.[A-Za-z0-9]+)$`)

func viteHash(name string) string {
	m := viteHashRe.FindStringSubmatchIndex(name)
	if m == nil {
		return name
	}
	h := name[m[4]:m[5]]
	// A hash has a digit or mixed case; plain words like "-settings.js" stay.
	if !digitRe.MatchString(h) && !(upperRe.MatchString(h) && lowerRe.MatchString(h)) {
		return name
	}
	return name[:m[4]] + "<hash>" + name[m[6]:]
}

// hashLike: 8+ alphanumerics with a digit (hex or base62 content hash). Inside a file name (not its
// first part or the extension) mixed case also counts: Vite's base64 hashes often lack digits.
// ponytail: heuristic; a word like "useEffectHook" in the middle of a file name is treated as a hash.
func hashLike(t string, middle bool) bool {
	if len(t) < 8 || !alnumRe.MatchString(t) {
		return false
	}
	return digitRe.MatchString(t) || (middle && upperRe.MatchString(t[1:]) && lowerRe.MatchString(t))
}

// normalizeValue replaces the variable parts of a message (IDs, numbers, addresses).
func normalizeValue(s string) string {
	s = uuidRe.ReplaceAllString(s, "<uuid>")
	s = emailRe.ReplaceAllString(s, "<email>")
	s = ipv4Re.ReplaceAllString(s, "<ip>")
	s = ipv6Re.ReplaceAllString(s, "<ip>")
	s = hexRunRe.ReplaceAllString(s, "<hex>")
	return numberRe.ReplaceAllString(s, "<num>")
}

// title is what the issue list shows.
func title(n *normalized) string {
	if len(n.Exceptions) > 0 {
		e := n.Exceptions[len(n.Exceptions)-1]
		v := cut(e.Value, 200)
		switch {
		case e.Type == "":
			return firstLine(v)
		case v == "":
			return e.Type
		default:
			return e.Type + ": " + firstLine(v)
		}
	}
	if l := firstLine(n.Message); l != "" {
		return cut(l, 200)
	}
	return "<unlabeled event>"
}

// culprit: the transaction, else where it was raised ("module in function").
func culprit(n *normalized) string {
	if n.Transaction != "" {
		return cut(n.Transaction, 200)
	}
	var st *Stacktrace
	if len(n.Exceptions) > 0 {
		st = n.Exceptions[len(n.Exceptions)-1].Stacktrace
	} else if t := mainThread(n.Threads); t != nil {
		st = t.Stacktrace
	}
	fs := groupFrames(st)
	if len(fs) == 0 {
		return ""
	}
	f := fs[len(fs)-1]
	loc := f.Module
	if loc == "" {
		loc = f.Filename
	}
	if loc == "" {
		loc = f.AbsPath
	}
	switch {
	case f.Function == "":
		return cut(loc, 200)
	case loc == "":
		return cut(f.Function, 200)
	}
	return cut(loc+" in "+f.Function, 200)
}

// issueType is the raised exception's type, "" for message events.
func issueType(n *normalized) string {
	if len(n.Exceptions) == 0 {
		return ""
	}
	return n.Exceptions[len(n.Exceptions)-1].Type
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(l)
}

// cut shortens s to at most n runes.
func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
