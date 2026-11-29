// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
)

// render prints a parsed search compactly, for parser tests.
func render(n *node) string {
	switch n.kind {
	case "text":
		return "'" + n.text + "'"
	case "attr":
		return "[" + n.key + n.op + n.val + "]"
	case "not":
		return "-" + render(n.kids[0])
	}
	var parts []string
	for _, k := range n.kids {
		parts = append(parts, render(k))
	}
	return "(" + strings.Join(parts, " "+n.kind+" ") + ")"
}

func TestParseSearch(t *testing.T) {
	for q, want := range map[string]string{
		`timeout`:                  `'timeout'`,
		`connection   reset`:       `('connection' and 'reset')`,
		`"connection reset"`:       `'connection reset'`,
		`a OR b c`:                 `('a' or ('b' and 'c'))`,
		`a AND b`:                  `('a' and 'b')`,
		`(a OR b) c`:               `(('a' or 'b') and 'c')`,
		`-a NOT b`:                 `(-'a' and -'b')`,
		`-"x y" -(a OR b)`:         `(-'x y' and -('a' or 'b'))`,
		`status=500`:               `[status=500]`,
		`http.route!=/health`:      `[http.route!=/health]`,
		`dur>=1.5 n<3 m>2 k<=0`:    `([dur>=1.5] and [n<3] and [m>2] and [k<=0])`,
		`user.id:*`:                `[user.id:*]`,
		`msg="a b c"`:              `[msg=a b c]`,
		`"id=1"`:                   `'id=1'`,
		`http://example.com/a?b=1`: `'http://example.com/a?b=1'`, // "http:" is no key: no operator before the =
		`"say \"hi\""`:             `'say "hi"'`,
		`error: timeout`:           `('error:' and 'timeout')`,
		`100%_`:                    `'100%_'`,
		`=x`:                       `'=x'`,
		`a - b`:                    `('a' and '-' and 'b')`,
	} {
		n, err := parseSearch(q)
		if err != nil {
			t.Errorf("%s: %v", q, err)
			continue
		}
		if got := render(n); got != want {
			t.Errorf("%s: %s, want %s", q, got, want)
		}
	}
	for _, q := range []string{`"open`, `(a`, `a)`, `a OR`, `OR a`, `()`, `NOT`, `((((((a))))))`, strings.Repeat("a ", 21), strings.Repeat("x", 1001)} {
		if _, err := parseSearch(q); err == nil {
			t.Errorf("%q parsed", q)
		}
	}
	for s, want := range map[string]string{"a=b=c": "a = b=c", "a!=b": "a != b", "a>=1": "a >= 1", "a:*": "a :* ", "a:b": "", "=b": ""} {
		k, op, v, ok := splitCond(s, len(s))
		if got := k + " " + op + " " + v; ok && got != want || !ok && want != "" {
			t.Errorf("splitCond %s: %q %v", s, got, ok)
		}
	}
}

func TestLogSearch(t *testing.T) {
	e := newEnv(t)
	p, other := e.project(), e.project()
	key := e.key(p, "observe")
	now := time.Now().Add(-time.Minute)
	num := func(k string, v int64) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
	}
	boolean := func(k string, v bool) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: v}}}
	}
	e.export("/v1/logs", key, logsOf("api", "prod",
		logRecord(now, 17, "payment failed: card declined", nil, num("http.status_code", 502), str("http.route", "/pay"), str("user.id", "u1"), boolean("retry", true)),
		logRecord(now.Add(time.Second), 9, "payment ok", nil, num("http.status_code", 200), str("http.route", "/pay")),
		logRecord(now.Add(2*time.Second), 13, "connection reset by peer", nil, str("http.status_code", "499"), str("http.route", "/health")),
		logRecord(now.Add(3*time.Second), 9, "id=1 cache warm", nil),
	))
	e.export("/v1/logs", e.key(other, "observe"), logsOf("api", "prod", logRecord(now, 17, "payment failed elsewhere", nil, num("http.status_code", 502))))
	cases := map[string][]string{
		"payment":                             {"payment ok", "payment failed: card declined"},
		"payment -ok":                         {"payment failed: card declined"},
		"payment NOT ok":                      {"payment failed: card declined"},
		`"connection reset"`:                  {"connection reset by peer"},
		"reset OR declined":                   {"connection reset by peer", "payment failed: card declined"},
		"(reset OR declined) -card":           {"connection reset by peer"},
		"http.status_code=502":                {"payment failed: card declined"},
		"http.status_code=499":                {"connection reset by peer"}, // a string attribute
		"http.status_code!=200":               {"id=1 cache warm", "connection reset by peer", "payment failed: card declined"},
		"http.status_code>=499":               {"connection reset by peer", "payment failed: card declined"}, // numeric strings compare too
		"http.status_code<300":                {"payment ok"},
		"user.id:*":                           {"payment failed: card declined"},
		"retry=true":                          {"payment failed: card declined"},
		"service.name=api http.route=/health": {"connection reset by peer"}, // resource attribute
		`"id=1"`:                              {"id=1 cache warm"},
		"http.route=/pay OR user.id:*":        {"payment ok", "payment failed: card declined"},
	}
	for q, want := range cases {
		got := get[logPage](e, p, "/logs?q="+url.QueryEscape(q)).Logs
		var bodies []string
		for _, l := range got {
			bodies = append(bodies, l.Body)
		}
		if !slices.Equal(bodies, want) {
			t.Errorf("%s: %q, want %q", q, bodies, want)
		}
	}
	// attr takes the same conditions (spans too, see TestQueries for =).
	for attr, n := range map[string]int{"http.status_code>500": 1, "http.route!=/pay": 2, "user.id:*": 1} {
		if got := get[logPage](e, p, "/logs?attr="+url.QueryEscape(attr)).Logs; len(got) != n {
			t.Errorf("attr %s: %d", attr, len(got))
		}
	}
	for _, bad := range []string{"q=" + url.QueryEscape("x>abc"), "q=" + url.QueryEscape(`"open`), "attr=" + url.QueryEscape("x<y")} {
		if code, _, b := e.do("GET", p.api("/logs?"+bad), map[string]string{"X-Test-User": p.owner}, nil); code != 422 {
			t.Errorf("%s: %d %s", bad, code, b)
		}
	}
	// The GIN indexes reach every partition (declared on the parent).
	var n int
	if err := e.pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_indexes WHERE schemaname = 'observe' AND tablename LIKE 'logs_p%' AND indexdef LIKE '%jsonb_path_ops%'`).Scan(&n); err != nil || n < 2 {
		t.Errorf("partition GIN indexes: %d %v", n, err)
	}
}
