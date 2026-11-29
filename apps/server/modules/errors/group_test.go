// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"bytes"
	"testing"
)

func exc(typ, value string, frames ...Frame) normalized {
	e := Exception{Type: typ, Value: value}
	if len(frames) > 0 {
		e.Stacktrace = &Stacktrace{Frames: frames}
	}
	return normalized{Event: Event{Exceptions: []Exception{e}}}
}

func TestGrouping(t *testing.T) {
	same := func(a, b normalized) bool { return bytes.Equal(fingerprint(&a), fingerprint(&b)) }
	lib := Frame{Filename: "node_modules/lib/index.js", Function: "call", Lineno: 5}
	app := func(line int, file string) Frame {
		return Frame{Filename: file, Function: "save", Lineno: line, Colno: line * 3, InApp: true}
	}

	// Same error on other lines, other library frames, another deploy hash, another host.
	a := exc("TypeError", "x is undefined", lib, app(10, "https://a.example.com/assets/main.3f2a9c1b.js"))
	b := exc("TypeError", "y is undefined", Frame{Function: "other"}, app(99, "https://b.example.com/assets/main.77aa00ff.js?v=1#x"))
	if !same(a, b) {
		t.Error("same error on different lines/builds split")
	}
	if same(a, exc("RangeError", "x is undefined", lib, app(10, "https://a.example.com/assets/main.3f2a9c1b.js"))) {
		t.Error("different types grouped")
	}
	if same(a, exc("TypeError", "x", lib, Frame{Filename: "/assets/main.3f2a9c1b.js", Function: "load", InApp: true})) {
		t.Error("different in-app functions grouped")
	}
	// Without in-app frames all frames count; module wins over filename.
	c := exc("E", "", Frame{Module: "pkg.mod", Filename: "a.py", Function: "f"})
	d := exc("E", "", Frame{Module: "pkg.mod", Filename: "b.py", Function: "f", Lineno: 7})
	if !same(c, d) {
		t.Error("module not used")
	}
	// No frames: the normalized value counts.
	if !same(exc("KeyError", "user 8f14e45f-ceea-467a-9575-1c2f3b4d5e6f at 10.0.0.1 (a@b.io) id 42 hash deadbeef01"),
		exc("KeyError", "user 00000000-0000-4000-8000-000000000000 at 192.168.1.20 (x@y.org) id 7 hash 0123abcd99")) {
		t.Error("variable parts of values not normalized")
	}
	if same(exc("KeyError", "missing name"), exc("KeyError", "missing email")) {
		t.Error("different values grouped")
	}
	// Exception chains: the cause counts too.
	chain := func(cause string) normalized {
		n := exc("Error", "outer", app(1, "a.js"))
		n.Exceptions = append([]Exception{{Type: cause}}, n.Exceptions...)
		return n
	}
	if same(chain("ECONNREFUSED"), chain("ETIMEDOUT")) {
		t.Error("different causes grouped")
	}

	// captureMessage with a synthetic stack (exception without a type): one call site, different
	// messages are different issues; the same message still groups.
	if same(exc("", "Nightly report generated", app(3, "jobs.js")), exc("", "Cache miss for tenant settings", app(3, "jobs.js"))) {
		t.Error("different messages from one call site grouped")
	}
	if !same(exc("", "Cache miss for tenant 7", app(3, "jobs.js")), exc("", "Cache miss for tenant 9", app(3, "jobs.js"))) {
		t.Error("same message split")
	}
	// A message with an attached stack (threads): the message counts too.
	withStack := func(msg string) normalized {
		st := &Stacktrace{Frames: []Frame{app(3, "jobs.js")}}
		return normalized{Event: Event{Message: msg, Threads: []Thread{{Current: true, Stacktrace: st}}}}
	}
	if same(withStack("report generated"), withStack("cache miss")) {
		t.Error("different messages with the same attached stack grouped")
	}

	// Messages: the template, else the normalized message.
	m1 := normalized{Event: Event{Message: "user 1 failed"}, template: "user %s failed"}
	m2 := normalized{Event: Event{Message: "user 2 failed"}, template: "user %s failed"}
	if !same(m1, m2) || !same(normalized{Event: Event{Message: "took 12ms"}}, normalized{Event: Event{Message: "took 30ms"}}) {
		t.Error("message grouping")
	}
	// Thread stacks count next to the message: same message elsewhere is another issue.
	th := normalized{Event: Event{Message: "a", Threads: []Thread{{Current: true, Stacktrace: &Stacktrace{Frames: []Frame{{Function: "f"}}}}}}}
	th2 := normalized{Event: Event{Message: "a", Threads: []Thread{{Current: true, Stacktrace: &Stacktrace{Frames: []Frame{{Function: "g"}}}}}}}
	if same(th, th2) {
		t.Error("thread stack not used")
	}

	// Fingerprint override, with {{ default }}.
	f1, f2 := a, b
	f1.Fingerprint, f2.Fingerprint = []string{"db-down"}, []string{"db-down"}
	f3 := exc("Other", "")
	f3.Fingerprint = []string{"db-down"}
	if !same(f1, f3) || same(f1, a) {
		t.Error("fingerprint override")
	}
	f1.Fingerprint, f2.Fingerprint = []string{"{{ default }}", "tenant-1"}, []string{"{{ default }}", "tenant-2"}
	if same(f1, f2) {
		t.Error("{{ default }} + extra value grouped")
	}
	f2.Fingerprint = []string{"{{ default }}", "tenant-1"}
	if !same(f1, f2) {
		t.Error("{{ default }} not expanded")
	}
	f3.Fingerprint = []string{"{{ default }}", "tenant-1"}
	if same(f1, f3) {
		t.Error("{{ default }} ignored")
	}
}

func TestNormalizeFilename(t *testing.T) {
	cases := map[string]string{
		"https://app.example.com/assets/main.3f2a9c1b.js?v=2#L1": "/assets/main.<hash>.js",
		"/static/js/chunk-ABCD1234.js":                           "/static/js/chunk-<hash>.js",
		"https://x.io/assets/index-DkQxAbCd.js":                  "/assets/index-<hash>.js",
		"/_next/static/chunks/app/page-8a3c0e3b7d2f1e45.js":      "/_next/static/chunks/app/page-<hash>.js",
		"app:///src/users.ts":                                    "/src/users.ts",
		"https://x.io/assets/index-BoN-eFhJ.js":                  "/assets/index-<hash>.js",
		"https://x.io/assets/index-98GpAC35.js":                  "/assets/index-<hash>.js",
		"/src/user-settings.js":                                  "/src/user-settings.js",
		"/assets/vendor_react-Ab_c-D1e.js":                       "/assets/vendor_react-<hash>.js",
		"/srv/app/src/users.js":                                  "/srv/app/src/users.js",
		"shop/views.py":                                          "shop/views.py",
		"node_modules/react-dom/cjs/react-dom.production.min.js": "node_modules/react-dom/cjs/react-dom.production.min.js",
	}
	for in, want := range cases {
		if got := normalizeFilename(in); got != want {
			t.Errorf("%s -> %s, want %s", in, got, want)
		}
	}
}

func TestTitleCulprit(t *testing.T) {
	if got := title(&normalized{}); got != "<unlabeled event>" {
		t.Errorf("empty title %q", got)
	}
	if got := title(&normalized{Event: Event{Message: "\nfirst\nsecond"}}); got != "first" {
		t.Errorf("message title %q", got)
	}
	long := exc("E", string(bytes.Repeat([]byte("ü"), 300)))
	if got := title(&long); len([]rune(got)) != 203 {
		t.Errorf("long title %d runes", len([]rune(got)))
	}
	n := exc("E", "v", Frame{Filename: "lib.js", Function: "a"}, Frame{Filename: "app.js", Function: "b", InApp: true}, Frame{Filename: "lib.js", Function: "c"})
	if got := culprit(&n); got != "app.js in b" {
		t.Errorf("culprit %q", got)
	}
	if issueType(&n) != "E" || issueType(&normalized{}) != "" {
		t.Error("issueType")
	}
}
