// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// testChecker may reach loopback test servers (the private opt-in), like PULSEWARD_UPTIME_ALLOW_PRIVATE.
func testChecker(t *testing.T) *checker {
	t.Setenv("PULSEWARD_SECRET_KEY", "BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc=")
	return newChecker(true, newSealer())
}

func httpMon(url string, cfg config) monitor {
	cfg.URL = url
	return monitor{ID: "m", Name: "t", Type: "http", Config: cfg, Interval: 60, Timeout: 2}
}

func TestHTTPChecks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json":
			_, _ = w.Write([]byte(`{"status":"ok","data":{"items":[{"n":3}]}}`))
		case "/fail":
			w.WriteHeader(503)
		case "/slow":
			time.Sleep(60 * time.Millisecond)
		case "/redirect":
			http.Redirect(w, r, "/json", http.StatusFound)
		case "/hdr":
			if r.Header.Get("Authorization") != "Bearer s3cret" || r.Method != "POST" {
				w.WriteHeader(401)
			}
		case "/hang":
			time.Sleep(3 * time.Second)
		case "/big":
			_, _ = w.Write([]byte(strings.Repeat("x", 1<<20) + "needle"))
		default:
			_, _ = w.Write([]byte("hello world"))
		}
	}))
	defer srv.Close()
	c := testChecker(t)
	sealed, _ := c.sealer.Seal("Bearer s3cret")
	cases := []struct {
		name   string
		mon    monitor
		status int
		msg    string
	}{
		{"ok", httpMon(srv.URL, config{}), resUp, ""},
		{"status mismatch", httpMon(srv.URL+"/fail", config{}), resDown, "HTTP 503 (expected 200-299)"},
		{"status accepted", httpMon(srv.URL+"/fail", config{StatusCodes: []string{"500-599"}}), resUp, ""},
		{"keyword present", httpMon(srv.URL, config{Keyword: "world"}), resUp, ""},
		{"keyword missing", httpMon(srv.URL, config{Keyword: "nope"}), resDown, `Keyword "nope" not found`},
		{"keyword must be absent", httpMon(srv.URL, config{Keyword: "hello", KeywordAbsent: true}), resDown, `Keyword "hello" found`},
		{"keyword past 1 MB", httpMon(srv.URL+"/big", config{Keyword: "needle"}), resUp, ""},
		{"json path", httpMon(srv.URL+"/json", config{JSONPath: "$.data.items[0].n", JSONExpected: "3"}), resUp, ""},
		{"json mismatch", httpMon(srv.URL+"/json", config{JSONPath: "status", JSONExpected: "down"}), resDown, `JSON status is "ok", expected "down"`},
		{"json missing", httpMon(srv.URL+"/json", config{JSONPath: "nope"}), resDown, `"nope" not found`},
		{"slow = degraded", httpMon(srv.URL+"/slow", config{MaxResponseMs: 20}), resDegraded, "is over 20 ms"},
		{"redirect not followed", httpMon(srv.URL+"/redirect", config{}), resDown, "HTTP 302"},
		{"redirect followed", httpMon(srv.URL+"/redirect", config{FollowRedirects: true, Keyword: "ok"}), resUp, ""},
		{"headers and method", httpMon(srv.URL+"/hdr", config{Method: "POST", Headers: []header{{"Authorization", sealed}}}), resUp, ""},
		{"timeout", httpMon(srv.URL+"/hang", config{}), resDown, "Timed out after 2 s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := c.run(t.Context(), tc.mon)
			if r.Status != tc.status || !strings.Contains(r.Msg, tc.msg) {
				t.Fatalf("got %d %q, want %d containing %q", r.Status, r.Msg, tc.status, tc.msg)
			}
			if r.Status != resDown && r.Ms == nil {
				t.Fatal("no response time")
			}
		})
	}
}

func TestPrivateTargetsBlockedByDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("reached") }))
	defer srv.Close()
	c := newChecker(false, sealer{})
	r := c.run(t.Context(), httpMon(srv.URL, config{}))
	if r.Status != resDown || !strings.Contains(r.Msg, "PULSEWARD_UPTIME_ALLOW_PRIVATE") {
		t.Fatalf("got %d %q", r.Status, r.Msg)
	}
	host, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	r = c.run(t.Context(), monitor{Type: "tcp", Timeout: 2, Config: config{Host: host, Port: atoi(port)}})
	if r.Status != resDown || !strings.Contains(r.Msg, "not allowed") {
		t.Fatalf("tcp: got %d %q", r.Status, r.Msg)
	}
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

func TestTCPAndTLSChecks(t *testing.T) {
	c := testChecker(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	host, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	if r := c.run(t.Context(), monitor{Type: "tcp", Timeout: 2, Config: config{Host: host, Port: atoi(port)}}); r.Status != resUp {
		t.Fatalf("tcp open: %+v", r)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	if r := c.run(t.Context(), monitor{Type: "tcp", Timeout: 2, Config: config{Host: "127.0.0.1", Port: closed}}); r.Status != resDown {
		t.Fatalf("tcp closed: %+v", r)
	}
	// Untrusted certificate: down.
	tlsMon := monitor{Type: "tls", Timeout: 2, Config: config{Host: "example.com", Port: atoi(port)}}
	c.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	if r := c.run(t.Context(), tlsMon); r.Status != resDown || !strings.Contains(r.Msg, "unknown authority") || r.TLS == nil || r.TLS.Valid {
		t.Fatalf("untrusted: %+v", r)
	}
	c.roots = x509.NewCertPool()
	c.roots.AddCert(srv.Certificate())
	r := c.run(t.Context(), tlsMon) // the httptest certificate is valid for example.com until 2084
	if r.Status != resUp || r.TLS == nil || !r.TLS.Valid {
		t.Fatalf("trusted: %+v", r)
	}
	// Go's default groups include the hybrid X25519MLKEM768, so both ends negotiate it.
	if !r.TLS.PostQuantum || r.TLS.KeyExchange != "X25519MLKEM768" || r.TLS.Version != "TLS 1.3" || r.TLS.KeyAlgo == "" {
		t.Fatalf("handshake info: %+v", r.TLS)
	}
	classic := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	classic.TLS = &tls.Config{CurvePreferences: []tls.CurveID{tls.X25519}}
	classic.StartTLS()
	defer classic.Close()
	c.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, classic.Listener.Addr().String())
	}
	if r := c.run(t.Context(), tlsMon); r.TLS == nil || r.TLS.PostQuantum || r.TLS.KeyExchange != "X25519" {
		t.Fatalf("classic key exchange: %+v", r.TLS)
	}
	c.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	tlsMon.Config.WarnDays = 365 * 100
	if r := c.run(t.Context(), tlsMon); r.Status != resDegraded || !strings.Contains(r.Msg, "Certificate expires in") {
		t.Fatalf("expiring: %+v", r)
	}
}

func TestDNSCheck(t *testing.T) {
	c := testChecker(t)
	c.lookup = func(_ context.Context, _ *net.Resolver, rt, host string) ([]string, error) {
		if host == "missing.example" {
			return nil, &net.DNSError{Name: host, Err: "no such host", IsNotFound: true}
		}
		return map[string][]string{"A": {"93.184.215.14"}, "MX": {"10 mail.example.com."}}[rt], nil
	}
	for _, tc := range []struct {
		cfg    config
		status int
	}{
		{config{Host: "example.com", RecordType: "A"}, resUp},
		{config{Host: "example.com", RecordType: "A", Expected: "93.184.215.14"}, resUp},
		{config{Host: "example.com", RecordType: "A", Expected: "1.1.1.1"}, resDown},
		{config{Host: "example.com", RecordType: "MX", Expected: "MAIL.example.com"}, resUp},
		{config{Host: "example.com", RecordType: "TXT"}, resDown},
		{config{Host: "missing.example", RecordType: "A"}, resDown},
	} {
		if r := c.run(t.Context(), monitor{Type: "dns", Timeout: 2, Config: tc.cfg}); r.Status != tc.status {
			t.Errorf("%+v: got %+v", tc.cfg, r)
		}
	}
}

func TestCron(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	for _, tc := range []struct{ expr, from, want string }{
		{"*/15 * * * *", "2026-11-22T10:07:00Z", "2026-11-22T10:15:00Z"},
		{"0 3 * * *", "2026-11-22T03:00:00Z", "2026-11-23T03:00:00Z"},
		{"@hourly", "2026-11-22T10:59:30Z", "2026-11-22T11:00:00Z"},
		{"30 9 * * mon-fri", "2026-11-21T12:00:00Z", "2026-11-23T09:30:00Z"}, // Saturday -> Monday
		{"0 0 1 jan *", "2026-11-22T00:00:00Z", "2027-01-01T00:00:00Z"},
		{"0 12 13 * 5", "2026-11-22T00:00:00Z", "2026-11-27T12:00:00Z"}, // day 13 OR Friday
		{"0 0 * * 7", "2026-11-22T00:00:00Z", "2026-11-29T00:00:00Z"},   // 7 = Sunday
	} {
		c, err := parseCron(tc.expr)
		if err != nil {
			t.Fatalf("%s: %v", tc.expr, err)
		}
		if got := c.next(at(tc.from)); !got.Equal(at(tc.want)) {
			t.Errorf("%s from %s: %s, want %s", tc.expr, tc.from, got, tc.want)
		}
	}
	vienna, _ := time.LoadLocation("Europe/Vienna")
	c, _ := parseCron("0 3 * * *")
	if got := c.next(at("2026-11-22T12:00:00Z").In(vienna)); !got.Equal(at("2026-11-23T02:00:00Z")) {
		t.Errorf("time zone: %s", got)
	}
	for _, bad := range []string{"", "* * * *", "60 * * * *", "* * * * 8", "5-1 * * * *", "*/0 * * * *", "x * * * *"} {
		if _, err := parseCron(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestTransitionAndBackoff(t *testing.T) {
	steps := []struct {
		res          int
		status       string
		streak, want int
	}{
		{resDown, "pending", 1, 0}, // tolerated (retries 1)
		{resDown, "down", 2, 0},
		{resDown, "down", 3, 0},
		{resDegraded, "degraded", 0, 0},
		{resUp, "up", 0, 0},
	}
	status, streak := "pending", 0
	for i, s := range steps {
		status, streak = transition(status, streak, 1, s.res)
		if status != s.status || streak != s.streak {
			t.Fatalf("step %d: %s/%d, want %s/%d", i, status, streak, s.status, s.streak)
		}
	}
	mon := monitor{Interval: 60, Retries: 1}
	near := func(d, want time.Duration) bool { return d >= want-want/20 && d <= want+want/20 }
	for _, tc := range []struct {
		status string
		streak int
		want   time.Duration
	}{
		{"up", 0, time.Minute}, {"up", 1, 20 * time.Second}, {"down", 2, time.Minute}, {"down", 3, 2 * time.Minute},
		{"down", 4, 4 * time.Minute}, {"down", 9, 5 * time.Minute},
	} {
		if d := nextDelay(mon, tc.status, tc.streak); !near(d, tc.want) {
			t.Errorf("%s/%d: %s, want ~%s", tc.status, tc.streak, d, tc.want)
		}
	}
}

func TestNotification(t *testing.T) {
	m := &Module{baseURL: "https://pw.example"}
	mon := monitor{ID: "abc", Name: "API", Type: "http", OrgSlug: "acme", ProjectSlug: "web", Config: config{URL: "https://api.example/health"}}
	now := time.Now()
	for _, tc := range []struct {
		mon       monitor
		event     string
		inc       incidentInfo
		want      string
		severity  kernel.Severity
		titlePart string
	}{
		{mon, "down", incidentInfo{Cause: "HTTP 503"}, "monitor.down", kernel.SeverityError, "Down: API"},
		{mon, "reminder", incidentInfo{Cause: "HTTP 503"}, "monitor.down", kernel.SeverityError, "Still down"},
		{mon, "degraded", incidentInfo{Cause: "Response time 900 ms is over 500 ms"}, "monitor.degraded", kernel.SeverityWarning, "Degraded"},
		{monitor{ID: "t", Name: "Cert", Type: "tls"}, "degraded", incidentInfo{Cause: "Certificate expires in 3 days (2026-11-25)"}, "certificate.expiring", kernel.SeverityWarning, "Certificate expiring"},
		{monitor{ID: "h", Name: "Job", Type: "heartbeat"}, "down", incidentInfo{Cause: missedMsg}, "heartbeat.missed", kernel.SeverityError, "Down"},
		{mon, "up", incidentInfo{Kind: "down", StartedAt: now.Add(-time.Minute), ResolvedAt: &now}, "monitor.up", kernel.SeverityResolved, "Recovered"},
		{mon, "test", incidentInfo{}, "test", kernel.SeverityInfo, "Test"},
	} {
		n := m.notification(tc.mon, tc.event, tc.inc)
		if n.Event != tc.want || n.Severity != tc.severity || !strings.Contains(n.Title, tc.titlePart) || n.Source != "uptime" {
			t.Errorf("%s/%s: %+v", tc.mon.Type, tc.event, n)
		}
	}
	if n := m.notification(mon, "down", incidentInfo{}); n.URL != "https://pw.example/acme/uptime/monitors/abc?project=web" || n.Project.Slug != "web" {
		t.Errorf("url/project: %s %+v", n.URL, n.Project)
	}
}
