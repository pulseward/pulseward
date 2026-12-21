// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"reflect"
	"testing"

	"github.com/pulseward/pulseward/apps/server/internal/redact"
)

func TestScrub(t *testing.T) {
	const jwt = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl"
	ev := &Event{
		Request: &Request{
			URL:         "https://x.io/cb?code=1&access_token=abc&state=ok#frag",
			QueryString: "a=1&api_key=k&Session%5FToken=s&flag&next=" + jwt,
			Headers: [][2]string{{"Cookie", "s=1"}, {"X-Csrf-Token", "c"}, {"X-Session-Token", "t"}, {"Accept", "text/html"},
				{"X-Forwarded-Authorization", "x"}, {"X-Debug", "Bearer abc.def"}},
			Data: map[string]any{"user": map[string]any{"name": "a", "Password": "p"}, "list": []any{map[string]any{"cvv": "1"}}, "note": "key pwk_0123456789abcdefghijABCDEFGHIJ01 leaked"},
		},
		Tags:        [][2]string{{"auth_method", "sso"}, {"release", "1"}, {"debug", "Bearer xyz"}},
		Extra:       map[string]any{"ssn": "1", "nested": map[string]any{"deep": map[string]any{"secretValue": "x"}}, "ok": 1.0},
		Contexts:    map[string]any{"app": map[string]any{"github_token": "x", "name": "web"}},
		Breadcrumbs: []Breadcrumb{{Data: map[string]any{"authorization": "x", "url": "/a"}}},
		User:        map[string]any{"id": "1", "email": "a@b.io", "ip_address": "10.0.0.1", "username": "token-user"},
		Exceptions:  []Exception{{Type: "E", Stacktrace: &Stacktrace{Frames: []Frame{{Vars: map[string]any{"passwd": "x", "n": 1.0}}}}}},
	}
	noRules.event(ev)
	r := ev.Request
	if r.URL != "https://x.io/cb?code=1&access_token=[Filtered]&state=ok#frag" {
		t.Errorf("url %s", r.URL)
	}
	if r.QueryString != "a=1&api_key=[Filtered]&Session%5FToken=[Filtered]&flag&next=[Filtered]" {
		t.Errorf("query %s", r.QueryString)
	}
	want := [][2]string{{"Cookie", filtered}, {"X-Csrf-Token", filtered}, {"X-Session-Token", filtered}, {"Accept", "text/html"},
		{"X-Forwarded-Authorization", filtered}, {"X-Debug", filtered}}
	if !reflect.DeepEqual(r.Headers, want) {
		t.Errorf("headers %v", r.Headers)
	}
	d := r.Data.(map[string]any)
	if d["user"].(map[string]any)["Password"] != filtered || d["user"].(map[string]any)["name"] != "a" ||
		d["list"].([]any)[0].(map[string]any)["cvv"] != filtered || d["note"] != "key [Filtered] leaked" {
		t.Errorf("data %v", d)
	}
	if !reflect.DeepEqual(ev.Tags, [][2]string{{"auth_method", filtered}, {"release", "1"}, {"debug", filtered}}) {
		t.Errorf("tags %v", ev.Tags)
	}
	if ev.Extra["ssn"] != filtered || ev.Extra["nested"].(map[string]any)["deep"].(map[string]any)["secretValue"] != filtered || ev.Extra["ok"] != 1.0 {
		t.Errorf("extra %v", ev.Extra)
	}
	if app := ev.Contexts["app"].(map[string]any); app["github_token"] != filtered || app["name"] != "web" {
		t.Errorf("contexts %v", app)
	}
	if b := ev.Breadcrumbs[0].Data; b["authorization"] != filtered || b["url"] != "/a" {
		t.Errorf("breadcrumb %v", b)
	}
	if v := ev.Exceptions[0].Stacktrace.Frames[0].Vars; v["passwd"] != filtered || v["n"] != 1.0 {
		t.Errorf("vars %v", v)
	}
	if !reflect.DeepEqual(ev.User, map[string]any{"id": "1", "email": "a@b.io", "ip_address": "10.0.0.1", "username": "token-user"}) {
		t.Errorf("user context scrubbed: %v", ev.User)
	}
}

var noRules = scrubber{redact.New(nil, nil)}

func TestScrubURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:secret@example.com/a?x=1":           "https://[Filtered]@example.com/a?x=1",
		"https://example.com/cb#access_token=abc&state=1": "https://example.com/cb#access_token=[Filtered]&state=1",
		"https://example.com/a?h=Bearer%20abcdef":         "https://example.com/a?h=[Filtered]",
		"https://example.com/a?next=x@y#section":          "https://example.com/a?next=x@y#section",
		"https://example.com/plain":                       "https://example.com/plain",
		"/relative?password=hunter2":                      "/relative?password=[Filtered]",
	} {
		if got := noRules.url(in); got != want {
			t.Errorf("scrubURL(%q) = %q, want %q", in, got, want)
		}
	}
}
