package uptime

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a31labs/pulseward/apps/server/internal/notify"
	"github.com/a31labs/pulseward/apps/server/internal/safehttp"
)

// Result statuses, as stored in check_results.status.
const (
	resDown     = 0
	resUp       = 1
	resDegraded = 2
)

// config holds the type-specific settings of a monitor (monitors.config). The API speaks the same
// shape, except that header values are write-only (sealed at rest).
type config struct {
	// http
	URL             string   `json:"url,omitempty"`
	Method          string   `json:"method,omitempty"`
	Headers         []header `json:"headers,omitempty"`
	Body            string   `json:"body,omitempty"`
	StatusCodes     []string `json:"statusCodes,omitempty"` // "200-299", "301"; empty = 200-299
	Keyword         string   `json:"keyword,omitempty"`
	KeywordAbsent   bool     `json:"keywordAbsent,omitempty"` // the keyword must not appear
	JSONPath        string   `json:"jsonPath,omitempty"`      // e.g. "status" or "$.data.items[0].state"
	JSONExpected    string   `json:"jsonExpected,omitempty"`  // "" = the path only has to exist
	MaxResponseMs   int      `json:"maxResponseMs,omitempty"` // slower = degraded; 0 = off
	FollowRedirects bool     `json:"followRedirects,omitempty"`
	// tcp, dns, tls
	Host string `json:"host,omitempty"`
	Port int    `json:"port,omitempty"`
	// dns
	RecordType string `json:"recordType,omitempty"` // A, AAAA, CNAME, MX, TXT, NS
	Expected   string `json:"expected,omitempty"`   // a record must contain it; "" = any answer
	// tls
	WarnDays int `json:"warnDays,omitempty"` // fewer days left = degraded
	// heartbeat
	Cron     string `json:"cron,omitempty"` // instead of an interval
	Timezone string `json:"timezone,omitempty"`
	GraceS   int    `json:"graceSeconds,omitempty"`
}

type header struct {
	Name  string `json:"name"`
	Value string `json:"value"` // sealed in the database; "" in API responses
}

type monitor struct {
	ID, ProjectID, OrgSlug, ProjectSlug, Name, Type string
	Config                                          config
	Interval, Timeout, Retries                      int
}

// monitorCols selects a monitor; queries alias uptime.monitors as m.
const monitorCols = `m.id::text, m.project_id::text, m.org_slug, m.project_slug, m.name, m.type, m.config, m.interval_s, m.timeout_s, m.retries`

type result struct {
	Status     int
	Ms         *int
	Msg        string
	TLSExpires *time.Time
}

func down(format string, a ...any) result {
	return result{Status: resDown, Msg: fmt.Sprintf(format, a...)}
}

// checker runs checks. Its clients and dialer come from safehttp; allowPrivate is the instance
// opt-in PULSEWARD_UPTIME_ALLOW_PRIVATE (tests set it to reach local test servers).
type checker struct {
	allowPrivate bool
	direct       *http.Client // never follows redirects
	follow       *http.Client
	dial         func(ctx context.Context, network, addr string) (net.Conn, error)
	lookup       func(ctx context.Context, recordType, host string) ([]string, error)
	sealer       notify.Sealer
	roots        *x509.CertPool // nil = system roots; tests trust their own CA
}

const maxTimeout = 30 * time.Second

func newChecker(allowPrivate bool, sealer notify.Sealer) *checker {
	return &checker{
		allowPrivate: allowPrivate,
		direct:       safehttp.New(safehttp.Options{AllowPrivate: allowPrivate, Timeout: maxTimeout}),
		follow:       safehttp.New(safehttp.Options{AllowPrivate: allowPrivate, Timeout: maxTimeout, MaxRedirects: 10}),
		dial:         safehttp.Dialer(nil, allowPrivate),
		lookup:       dnsLookup,
		sealer:       sealer,
	}
}

func (c *checker) run(ctx context.Context, m monitor) result {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(m.Timeout)*time.Second)
	defer cancel()
	start := time.Now()
	var r result
	switch m.Type {
	case "http":
		r = c.http(ctx, m)
	case "tcp":
		conn, err := c.dial(ctx, "tcp", net.JoinHostPort(m.Config.Host, strconv.Itoa(m.Config.Port)))
		if err != nil {
			return c.failed(ctx, m, err)
		}
		_ = conn.Close()
		r = result{Status: resUp}
	case "tls":
		r = c.tls(ctx, m)
	case "dns":
		r = c.dns(ctx, m)
	default:
		return down("unknown monitor type %q", m.Type)
	}
	if r.Ms == nil && r.Status != resDown {
		ms := int(time.Since(start).Milliseconds())
		r.Ms = &ms
	}
	if r.Status == resUp && m.Config.MaxResponseMs > 0 && r.Ms != nil && *r.Ms > m.Config.MaxResponseMs {
		r.Status = resDegraded
		r.Msg = fmt.Sprintf("Response time %d ms is over %d ms", *r.Ms, m.Config.MaxResponseMs)
	}
	return r
}

// failed describes a connection error without internals.
func (c *checker) failed(ctx context.Context, m monitor, err error) result {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var dnsErr *net.DNSError
	switch {
	case errors.Is(err, safehttp.ErrBlocked):
		if c.allowPrivate {
			return down("Destination not allowed (link-local, multicast or reserved address)")
		}
		return down("Destination not allowed: private or local address (an admin can set PULSEWARD_UPTIME_ALLOW_PRIVATE=true)")
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || (ue != nil && ue.Timeout()):
		return down("Timed out after %d s", m.Timeout)
	case errors.As(err, &dnsErr):
		if dnsErr.IsNotFound {
			return down("DNS: %s not found", dnsErr.Name)
		}
		return down("DNS: %s", dnsErr.Err)
	}
	var certErr *tls.CertificateVerificationError
	if errors.As(err, &certErr) {
		return down("TLS: %s", certErr.Err)
	}
	return down("%s", notify.Cut(err.Error(), 300))
}

func (c *checker) http(ctx context.Context, m monitor) result {
	cfg := m.Config
	method := cmp(cfg.Method, "GET")
	var body io.Reader
	if cfg.Body != "" {
		body = strings.NewReader(cfg.Body)
	}
	req, err := http.NewRequestWithContext(ctx, method, cfg.URL, body)
	if err != nil {
		return down("Invalid request: %v", err)
	}
	req.Header.Set("User-Agent", "Pulseward-Uptime/1")
	for _, h := range cfg.Headers {
		v, err := c.sealer.Open(h.Value)
		if err != nil {
			return down("Cannot decrypt header %s (was PULSEWARD_SECRET_KEY changed?)", h.Name)
		}
		if strings.EqualFold(h.Name, "Host") {
			req.Host = v
		} else {
			req.Header.Set(h.Name, v)
		}
	}
	client := c.direct
	if cfg.FollowRedirects {
		client = c.follow
	}
	start := time.Now()
	res, err := client.Do(req)
	if err != nil {
		return c.failed(ctx, m, err)
	}
	b, err := io.ReadAll(res.Body) // capped by safehttp (64 KiB)
	_ = res.Body.Close()
	if err != nil {
		return c.failed(ctx, m, err)
	}
	ms := int(time.Since(start).Milliseconds())
	r := result{Status: resUp, Ms: &ms}
	if res.TLS != nil && len(res.TLS.PeerCertificates) > 0 {
		exp := res.TLS.PeerCertificates[0].NotAfter
		r.TLSExpires = &exp
	}
	fail := func(format string, a ...any) result {
		r.Status, r.Msg = resDown, fmt.Sprintf(format, a...)
		return r
	}
	codes := cfg.StatusCodes
	if len(codes) == 0 {
		codes = []string{"200-299"}
	}
	if !statusOK(res.StatusCode, codes) {
		return fail("HTTP %d (expected %s)", res.StatusCode, strings.Join(codes, ", "))
	}
	if k := cfg.Keyword; k != "" {
		found := strings.Contains(string(b), k)
		if found && cfg.KeywordAbsent {
			return fail("Keyword %q found in the response", k)
		}
		if !found && !cfg.KeywordAbsent {
			return fail("Keyword %q not found in the response", k)
		}
	}
	if cfg.JSONPath != "" {
		got, err := jsonPath(b, cfg.JSONPath)
		switch {
		case err != nil:
			return fail("JSON %s: %v", cfg.JSONPath, err)
		case cfg.JSONExpected != "" && got != cfg.JSONExpected:
			return fail("JSON %s is %q, expected %q", cfg.JSONPath, notify.Cut(got, 100), cfg.JSONExpected)
		}
	}
	return r
}

func cmp(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// statusOK reports whether code is in one of the ranges ("200-299", "301"); ranges are validated on save.
func statusOK(code int, ranges []string) bool {
	for _, r := range ranges {
		a, b, isRange := strings.Cut(r, "-")
		lo, _ := strconv.Atoi(a)
		hi := lo
		if isRange {
			hi, _ = strconv.Atoi(b)
		}
		if code >= lo && code <= hi {
			return true
		}
	}
	return false
}

// jsonPath reads a dotted path ("data.items[0].state", optional "$." prefix) from a JSON body and
// returns the value as text: strings as they are, numbers, booleans and null as JSON, objects and
// arrays as compact JSON.
func jsonPath(body []byte, path string) (string, error) {
	var v any
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return "", errors.New("the response is not JSON")
	}
	for _, key := range pathKeys(path) {
		switch x := v.(type) {
		case map[string]any:
			next, ok := x[key]
			if !ok {
				return "", fmt.Errorf("%q not found", key)
			}
			v = next
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(x) {
				return "", fmt.Errorf("index %q out of range", key)
			}
			v = x[i]
		default:
			return "", fmt.Errorf("%q not found", key)
		}
	}
	if s, ok := v.(string); ok {
		return s, nil
	}
	out, _ := json.Marshal(v)
	return string(out), nil
}

func pathKeys(path string) []string {
	path = strings.TrimPrefix(strings.TrimPrefix(path, "$"), ".")
	path = strings.NewReplacer("[", ".", "]", "").Replace(path)
	return slices.DeleteFunc(strings.Split(path, "."), func(s string) bool { return s == "" })
}

func (c *checker) tls(ctx context.Context, m monitor) result {
	cfg := m.Config
	port := cfg.Port
	if port == 0 {
		port = 443
	}
	raw, err := c.dial(ctx, "tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(port)))
	if err != nil {
		return c.failed(ctx, m, err)
	}
	defer raw.Close()
	conn := tls.Client(raw, &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12, RootCAs: c.roots})
	if err := conn.HandshakeContext(ctx); err != nil {
		return c.failed(ctx, m, err)
	}
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return down("TLS: no certificate")
	}
	exp := certs[0].NotAfter
	r := result{Status: resUp, TLSExpires: &exp}
	days := int(time.Until(exp).Hours() / 24)
	switch warn := cmpInt(cfg.WarnDays, 14); {
	case days < warn:
		r.Status = resDegraded
		r.Msg = fmt.Sprintf("Certificate expires in %d days (%s)", days, exp.UTC().Format("2006-01-02"))
	}
	return r
}

func cmpInt(n, def int) int {
	if n == 0 {
		return def
	}
	return n
}

func (c *checker) dns(ctx context.Context, m monitor) result {
	cfg := m.Config
	got, err := c.lookup(ctx, cfg.RecordType, cfg.Host)
	if err != nil {
		return c.failed(ctx, m, err)
	}
	if len(got) == 0 {
		return down("No %s records for %s", cfg.RecordType, cfg.Host)
	}
	if cfg.Expected != "" {
		want := strings.ToLower(strings.TrimSuffix(cfg.Expected, "."))
		if !slices.ContainsFunc(got, func(s string) bool { return strings.Contains(strings.ToLower(strings.TrimSuffix(s, ".")), want) }) {
			return down("%s records %s do not contain %q", cfg.RecordType, notify.Cut(strings.Join(got, ", "), 200), cfg.Expected)
		}
	}
	return result{Status: resUp}
}

// dnsLookup asks the system resolver. ponytail: no custom DNS server (that would be an outbound
// request to a user-chosen address); add one through safehttp.Dialer if people need it.
func dnsLookup(ctx context.Context, recordType, host string) ([]string, error) {
	r := net.DefaultResolver
	switch recordType {
	case "A", "AAAA":
		ips, err := r.LookupIP(ctx, map[string]string{"A": "ip4", "AAAA": "ip6"}[recordType], host)
		out := make([]string, len(ips))
		for i, ip := range ips {
			out[i] = ip.String()
		}
		return out, err
	case "CNAME":
		c, err := r.LookupCNAME(ctx, host)
		return []string{c}, err
	case "MX":
		mx, err := r.LookupMX(ctx, host)
		out := make([]string, len(mx))
		for i, x := range mx {
			out[i] = x.Host
		}
		return out, err
	case "TXT":
		return r.LookupTXT(ctx, host)
	case "NS":
		ns, err := r.LookupNS(ctx, host)
		out := make([]string, len(ns))
		for i, x := range ns {
			out[i] = x.Host
		}
		return out, err
	}
	return nil, fmt.Errorf("unsupported record type %q", recordType)
}
