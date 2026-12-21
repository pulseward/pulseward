// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

func fixture(t *testing.T, name string) map[string]any {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func process(t *testing.T, raw map[string]any) normalized {
	t.Helper()
	n := normalize(raw, "", testNow)
	noRules.event(&n.Event)
	return n
}

func TestNormalizeBrowser(t *testing.T) {
	n := process(t, fixture(t, "js_browser.json"))
	ev := n.Event
	if ev.EventID != "5d1f3a7c9b2e4f60a1b2c3d4e5f60718" || ev.Level != "error" || ev.Platform != "javascript" ||
		ev.Environment != "staging" || ev.Release != "web@1.4.2" {
		t.Errorf("basics: %+v", ev)
	}
	if want := time.Unix(1763800000, 512e6).UTC(); ev.Timestamp.Sub(want).Abs() > time.Millisecond {
		t.Errorf("timestamp %v", ev.Timestamp)
	}
	if len(ev.Exceptions) != 1 || len(ev.Exceptions[0].Stacktrace.Frames) != 3 || ev.Exceptions[0].Mechanism.Handled == nil || *ev.Exceptions[0].Mechanism.Handled {
		t.Fatalf("exceptions: %+v", ev.Exceptions)
	}
	if f := ev.Exceptions[0].Stacktrace.Frames[2]; f.Function != "saveProfile" || f.Lineno != 12 || f.Colno != 1877 || !f.InApp {
		t.Errorf("frame %+v", f)
	}
	if len(ev.Breadcrumbs) != 3 || ev.Breadcrumbs[2].Level != "error" || ev.Breadcrumbs[2].Data["token"] != filtered || ev.Breadcrumbs[2].Data["status_code"] != 500.0 {
		t.Errorf("breadcrumbs %+v", ev.Breadcrumbs)
	}
	if !reflect.DeepEqual(ev.Tags, [][2]string{{"beta", "true"}, {"feature", "profile"}}) {
		t.Errorf("tags %v", ev.Tags)
	}
	if ev.Request.URL != "https://app.example.com/settings/profile?tab=general" || len(ev.Request.Headers) != 2 || ev.Request.Headers[0][0] != "Referer" {
		t.Errorf("request %+v", ev.Request)
	}
	if ev.SDK.Name != "sentry.javascript.react" || ev.User["id"] != "42" || ev.Contexts["browser"] == nil {
		t.Errorf("sdk/user/contexts: %+v %v %v", ev.SDK, ev.User, ev.Contexts)
	}
	if got := title(&n); got != "TypeError: Cannot read properties of undefined (reading 'id')" {
		t.Errorf("title %q", got)
	}
	if got := culprit(&n); got != "https://app.example.com/assets/index-DkQxAbCd.js?v=7 in saveProfile" {
		t.Errorf("culprit %q", got)
	}
}

func TestNormalizeNode(t *testing.T) {
	n := process(t, fixture(t, "node.json"))
	ev := n.Event
	if ev.EventID != "a3c1e2d4b5f647898abcdef012345678" || ev.ServerName != "api-7f9c" || ev.Transaction != "GET /users/:id" {
		t.Errorf("basics: %+v", ev)
	}
	if len(ev.Exceptions) != 2 || ev.Exceptions[0].Mechanism.Type != "chained" {
		t.Fatalf("exceptions %+v", ev.Exceptions)
	}
	f := ev.Exceptions[0].Stacktrace.Frames[1]
	if len(f.PreContext) != maxContextLines || f.PreContext[0] != "async function connect() {" || len(f.PostContext) != maxContextLines || f.PostContext[0] != "  }" {
		t.Errorf("context lines %q %q", f.PreContext, f.PostContext)
	}
	if v := ev.Exceptions[1].Stacktrace.Frames[1].Vars; v["apiKey"] != filtered || v["userId"] != "8f14e45f" {
		t.Errorf("vars %v", v)
	}
	if ev.Extra["credentials"] != filtered || ev.Extra["attempt"] != 3.0 || ev.Modules["pg"] != "8.13.1" {
		t.Errorf("extra/modules %v %v", ev.Extra, ev.Modules)
	}
	if ev.Breadcrumbs[0].Level != "warning" {
		t.Errorf("warn level %q", ev.Breadcrumbs[0].Level)
	}
	if got := title(&n); got != "Error: Failed to load user 8f14e45f-ceea-467a-9575-1c2f3b4d5e6f" {
		t.Errorf("title %q", got)
	}
	if got := culprit(&n); got != "GET /users/:id" {
		t.Errorf("culprit %q", got)
	}
}

func TestNormalizePython(t *testing.T) {
	n := process(t, fixture(t, "python.json"))
	ev := n.Event
	if !ev.Timestamp.Equal(time.Date(2025, 11, 22, 10, 0, 0, 123456000, time.UTC)) || ev.Environment != "prod" || ev.Platform != "python" {
		t.Errorf("basics %+v", ev)
	}
	r := ev.Request
	if r.Method != "POST" || r.QueryString != "step=2&coupon=X" {
		t.Errorf("request %+v", r)
	}
	headers := map[string]string{}
	for _, h := range r.Headers {
		headers[h[0]] = h[1]
	}
	if headers["Cookie"] != filtered || headers["Authorization"] != filtered || headers["Host"] != "shop.example.com" {
		t.Errorf("headers %v", headers)
	}
	data := r.Data.(map[string]any)
	if data["password"] != filtered || data["email"] != "a@b.example" || data["items"].([]any)[0].(map[string]any)["secret_note"] != filtered {
		t.Errorf("data %v", data)
	}
	vars := ev.Exceptions[0].Stacktrace.Frames[1].Vars
	if vars["password"] != filtered || vars["cart"].(map[string]any)["card_number"] != filtered || vars["cart"].(map[string]any)["count"] != 0.0 {
		t.Errorf("vars %v", vars)
	}
	if len(ev.Breadcrumbs) != 2 || ev.Breadcrumbs[0].Timestamp.Year() != 2025 {
		t.Errorf("breadcrumbs %+v", ev.Breadcrumbs)
	}
	if !reflect.DeepEqual(ev.Tags, [][2]string{{"browser", "Firefox"}, {"url", "/checkout/"}}) {
		t.Errorf("tags %v", ev.Tags)
	}
	if got := culprit(&n); got != "/checkout/" {
		t.Errorf("culprit %q", got)
	}
	n.Transaction = ""
	if got := culprit(&n); got != "shop.views in checkout" {
		t.Errorf("culprit from frame %q", got)
	}
}

func TestNormalizeEdgeCases(t *testing.T) {
	future := float64(testNow.Add(time.Hour).Unix())
	raw := map[string]any{
		"event_id": 12, "timestamp": future, "level": "critical", "environment": 5, "message": map[string]any{"message": "user %s failed", "params": []any{"x"}},
		"exception": []any{"junk", map[string]any{}}, "threads": map[string]any{"values": []any{
			map[string]any{"id": 1.0, "name": "main"},
			map[string]any{"id": 2.0, "crashed": true, "stacktrace": map[string]any{"frames": []any{map[string]any{"function": "run", "lineno": "x"}}}},
		}},
		"tags": "nope", "breadcrumbs": map[string]any{"values": "nope"}, "request": []any{1}, "user": "u", "contexts": 1, "extra": nil,
		"fingerprint": []any{"a", 1.0, map[string]any{}}, "sdk": "x", "modules": []any{}, "server_name": "a\x00b",
	}
	n := normalize(raw, "", testNow)
	ev := n.Event
	if len(ev.EventID) != 32 || !ev.Timestamp.Equal(testNow) || ev.Level != "fatal" || ev.Environment != "production" || ev.ServerName != "ab" {
		t.Errorf("basics %+v", ev)
	}
	if ev.Message != "user %s failed" || n.template != "user %s failed" {
		t.Errorf("message %q %q", ev.Message, n.template)
	}
	if ev.Exceptions != nil || len(ev.Threads) != 1 || ev.Threads[0].ID != "2" || ev.Threads[0].Stacktrace.Frames[0].Lineno != 0 {
		t.Errorf("exceptions/threads %+v %+v", ev.Exceptions, ev.Threads)
	}
	if ev.Tags != nil || ev.Breadcrumbs != nil || ev.Request != nil || ev.User != nil || ev.Contexts != nil || ev.SDK != nil {
		t.Errorf("bad types not skipped: %+v", ev)
	}
	if !reflect.DeepEqual(ev.Fingerprint, []string{"a", "1"}) {
		t.Errorf("fingerprint %v", ev.Fingerprint)
	}
	if level("warn") != "warning" || level("WARNING") != "warning" || level("bogus") != "error" || level(nil) != "error" {
		t.Error("levels")
	}
	if eventID("5D1F3A7C-9B2E-4F60-A1B2-C3D4E5F60718") != "5d1f3a7c9b2e4f60a1b2c3d4e5f60718" || eventID("xyz") != "" {
		t.Error("eventID")
	}
	if n := normalize(map[string]any{}, "0123456789abcdef0123456789abcdef", testNow); n.EventID != "0123456789abcdef0123456789abcdef" || !n.Timestamp.Equal(testNow) {
		t.Errorf("fallbacks %+v", n.Event)
	}
	// logentry with formatted wins; attach_stacktrace becomes a current thread.
	n = normalize(map[string]any{"logentry": map[string]any{"message": "x %s", "formatted": "x 1"},
		"stacktrace": map[string]any{"frames": []any{map[string]any{"function": "f"}}}}, "", testNow)
	if n.Message != "x 1" || n.template != "x %s" || len(n.Threads) != 1 || !n.Threads[0].Current {
		t.Errorf("logentry/stacktrace %+v", n.Event)
	}
	// Query string and headers as pairs.
	r := request(map[string]any{"query_string": []any{[]any{"a", "1"}, []any{"b", "2"}}, "headers": []any{[]any{"X-B", "1"}, []any{"X-A", "2"}, "junk"}})
	if r.QueryString != "a=1&b=2" || !reflect.DeepEqual(r.Headers, [][2]string{{"X-B", "1"}, {"X-A", "2"}}) {
		t.Errorf("pairs %+v", r)
	}
	if r := request(map[string]any{"query_string": map[string]any{"q": "a b"}}); r.QueryString != "q=a+b" {
		t.Errorf("query object %q", r.QueryString)
	}
}

func TestLimits(t *testing.T) {
	frames := make([]any, 400)
	for i := range frames {
		frames[i] = map[string]any{"function": "f", "lineno": float64(i + 1)}
	}
	crumbs := make([]any, 150)
	for i := range crumbs {
		crumbs[i] = map[string]any{"message": "c", "timestamp": float64(i + 1)}
	}
	n := normalize(map[string]any{
		"message": strings.Repeat("é", maxStringBytes), "breadcrumbs": crumbs,
		"exception": map[string]any{"values": []any{map[string]any{"type": "E", "stacktrace": map[string]any{"frames": frames}}}},
	}, "", testNow)
	if len(n.Message) > maxStringBytes || !strings.HasSuffix(n.Message, "é") {
		t.Errorf("message clipped to %d bytes", len(n.Message))
	}
	fs := n.Exceptions[0].Stacktrace.Frames
	if len(fs) != maxFrames || fs[0].Lineno != 1 || fs[keepFirstFrame-1].Lineno != keepFirstFrame || fs[keepFirstFrame].Lineno != 400-maxFrames+keepFirstFrame+1 || fs[maxFrames-1].Lineno != 400 {
		t.Errorf("frames %d, first %d, last %d", len(fs), fs[0].Lineno, fs[len(fs)-1].Lineno)
	}
	if len(n.Breadcrumbs) != maxBreadcrumbs || n.Breadcrumbs[0].Timestamp.Unix() != 51 {
		t.Errorf("breadcrumbs %d", len(n.Breadcrumbs))
	}

	// Oversized: vars go first, then extra; breadcrumbs stay once it fits.
	big := strings.Repeat("x", maxStringBytes)
	vars := map[string]any{}
	extra := map[string]any{}
	for i := range 70 { // 70 x 16 KiB of extra alone is over the limit
		extra[strings.Repeat("e", i+1)] = big
		if i < 40 {
			vars[strings.Repeat("v", i+1)] = big
		}
	}
	ev := &Event{Extra: extra, Breadcrumbs: []Breadcrumb{{Message: "keep"}},
		Exceptions: []Exception{{Type: "E", Stacktrace: &Stacktrace{Frames: []Frame{{Function: "f", Vars: vars}}}}}}
	b, err := fit(ev)
	if err != nil || len(b) > maxEventBytes || ev.Exceptions[0].Stacktrace.Frames[0].Vars != nil || ev.Extra != nil || len(ev.Breadcrumbs) != 1 {
		t.Errorf("fit: %v %d", err, len(b))
	}
}
