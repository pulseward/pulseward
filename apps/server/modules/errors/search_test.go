package errors

import (
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestParseSearch(t *testing.T) {
	for _, c := range []struct {
		q    string
		want search
		err  bool
	}{
		{q: "", want: search{}},
		{q: "  is:resolved  boom ", want: search{status: "resolved", text: "boom"}},
		{q: `browser:"Mobile Safari" !level:info env:prod`, want: search{terms: []term{
			{key: "browser", value: "Mobile Safari"}, {key: "level", value: "info", neg: true}, {key: "environment", value: "prod"}}}},
		{q: `user.email:a@b.c "TypeError: x" https://x.io/a`, want: search{terms: []term{{key: "user.email", value: "a@b.c"}},
			text: "TypeError: x https://x.io/a"}},
		{q: "Error: :x", want: search{text: "Error: :x"}},
		{q: "is:resolved is:resolved", want: search{status: "resolved"}},
		{q: "is:resolved is:ignored", err: true},
		{q: "is:open", err: true},
		{q: "level:critical", err: true},
		{q: "!is:resolved", err: true},
	} {
		got, err := parseSearch(c.q)
		if (err != "") != c.err {
			t.Errorf("%q: error %q", c.q, err)
			continue
		}
		if !c.err && !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %+v, want %+v", c.q, got, c.want)
		}
	}
}

func TestAPIIssueSearch(t *testing.T) {
	e := newAPIEnv(t)
	o := e.org("web", "api")
	p := o.projects["web"]
	now := time.Now()
	one := e.issue(p, 1, apiIssue{"TypeError: a", "main", "error", "unresolved"})
	e.event(one, now, "production", "1.0.0", func(ev *Event) {
		ev.Tags = [][2]string{{"browser", "Mobile Safari"}}
		ev.User = map[string]any{"email": "ann@example.com", "id": "42", "ip_address": "198.51.100.4"}
	})
	two := e.issue(p, 2, apiIssue{"ReferenceError: b", "other", "warning", "resolved"})
	e.event(two, now, "staging", "2.0.0", func(ev *Event) { ev.Tags = [][2]string{{"browser", "Chrome"}}; ev.User = nil })
	three := e.issue(p, 3, apiIssue{"Boom", "x", "error", "ignored"})
	e.event(three, now, "production", "2.0.0", nil)
	// Another project's issue matches every term but must never show up.
	other := e.issue(o.projects["api"], 1, apiIssue{"TypeError: a", "main", "error", "unresolved"})
	e.event(other, now, "production", "1.0.0", func(ev *Event) { ev.Tags = [][2]string{{"browser", "Mobile Safari"}} })

	b := o.base("web") + "/issues?q="
	for _, c := range []struct {
		q    string
		want []int64
	}{
		{"", []int64{1}},
		{"is:resolved", []int64{2}},
		{"is:ignored boom", []int64{3}},
		{`browser:"Mobile Safari"`, []int64{1}},
		{"is:resolved browser:Chrome", []int64{2}},
		{"browser:Chrome", []int64{}}, // unresolved by default
		{"release:1.0.0", []int64{1}},
		{"release:2.0.0 !level:warning", []int64{}},
		{"user.email:ann@example.com", []int64{1}},
		{"user.id:42", []int64{1}},
		{"user.email:bob@example.com", []int64{}},
		{"ip:198.51.100.4", []int64{1}},
		{"environment:production level:error", []int64{1}},
		{"env:staging", []int64{}},
		{"typeerror", []int64{1}},
	} {
		got := numbers(apiGet[issuePage](e, b+url.QueryEscape(c.q), o.owner).Issues)
		if !slices.Equal(got, c.want) {
			t.Errorf("q=%q: got %v, want %v", c.q, got, c.want)
		}
	}
	got := numbers(apiGet[issuePage](e, o.base("web")+"/issues?status=all&sort=firstSeen&q="+url.QueryEscape("release:2.0.0"), o.owner).Issues)
	if slices.Sort(got); !slices.Equal(got, []int64{2, 3}) {
		t.Errorf("status=all release:2.0.0: got %v", got)
	}
	got = numbers(apiGet[issuePage](e, o.base("web")+"/issues?env=staging&status=all&q="+url.QueryEscape("release:2.0.0"), o.owner).Issues)
	if !slices.Equal(got, []int64{2}) {
		t.Errorf("env=staging release:2.0.0: got %v", got)
	}
	e.want("GET", b+url.QueryEscape("is:open"), o.owner, nil, 422)
}
