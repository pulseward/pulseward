// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/safehttp"
)

// Result statuses, as stored in check_results.status. resPending is only stored, never returned by a
// check: a down result the monitor's retries still tolerate (it does not count as down in uptime).
const (
	resDown     = 0
	resUp       = 1
	resDegraded = 2
	resPending  = 3
)

// config holds the type-specific settings of a monitor (monitors.config). The API speaks the same
// shape, except that header values and the secret fields (secretFields) are write-only: sealed at
// rest, "" in responses, and an empty value on update keeps the stored one.
type config struct {
	// http, websocket
	URL               string   `json:"url,omitempty"`
	Method            string   `json:"method,omitempty"`
	Headers           []header `json:"headers,omitempty"`
	Body              string   `json:"body,omitempty"`
	StatusCodes       []string `json:"statusCodes,omitempty"` // "200-299", "301"; empty = 200-299
	Keyword           string   `json:"keyword,omitempty"`
	KeywordAbsent     bool     `json:"keywordAbsent,omitempty"`     // the keyword must not appear
	KeywordIgnoreCase bool     `json:"keywordIgnoreCase,omitempty"` // default: case-sensitive (like Uptime Kuma)
	JSONPath          string   `json:"jsonPath,omitempty"`          // e.g. "status" or "$.data.items[0].state"; change: compare only this value
	JSONOp            string   `json:"jsonOp,omitempty"`            // == (default), !=, <, <=, >, >=, contains
	JSONExpected      string   `json:"jsonExpected,omitempty"`      // "" = the path only has to exist
	MaxResponseMs     int      `json:"maxResponseMs,omitempty"`     // slower = degraded; 0 = off
	FollowRedirects   bool     `json:"followRedirects,omitempty"`   // with MaxRedirects (default 10)
	MaxRedirects      int      `json:"maxRedirects,omitempty"`
	IgnoreTLS         bool     `json:"ignoreTls,omitempty"` // accept invalid certificates (still reported)
	UserAgent         string   `json:"userAgent,omitempty"`
	IPFamily          string   `json:"ipFamily,omitempty"`   // "" (any), "4" or "6"
	AuthMethod        string   `json:"authMethod,omitempty"` // "", basic, bearer
	BasicUser         string   `json:"basicUser,omitempty"`
	BasicPass         string   `json:"basicPass,omitempty"`   // secret
	BearerToken       string   `json:"bearerToken,omitempty"` // secret
	ClientCert        string   `json:"clientCert,omitempty"`  // PEM, mTLS (also grpc)
	ClientKey         string   `json:"clientKey,omitempty"`   // secret, PEM
	// change (also takes the http fields): regular expressions whose matches are removed before
	// comparing (timestamps, nonces)
	Ignore []string `json:"ignore,omitempty"`
	// tcp, dns, tls, ping, grpc, smtp; postgres, mysql, redis: parsed from the connection string
	Host string `json:"host,omitempty"`
	Port int    `json:"port,omitempty"`
	// dns
	RecordType string `json:"recordType,omitempty"` // A, AAAA, CNAME, MX, TXT, NS, SRV
	Expected   string `json:"expected,omitempty"`   // a record must contain it; "" = any answer
	Resolver   string `json:"resolver,omitempty"`   // "1.1.1.1" or "1.1.1.1:53"; "" = system resolver
	// tls (and every check that sees a certificate): fewer days left = degraded; 0 = off
	WarnDays int `json:"warnDays,omitempty"`
	// ping
	Count int `json:"count,omitempty"` // echo requests per check (default 3)
	// grpc
	Service string `json:"service,omitempty"` // health service name; "" = the server as a whole
	UseTLS  bool   `json:"tls,omitempty"`
	// postgres, mysql, redis
	ConnectionString string `json:"connectionString,omitempty"` // secret, e.g. postgres://user:pass@host:5432/db
	// mysql: allow caching_sha2 full authentication over plaintext (the password is encrypted with
	// an RSA key the server sends unauthenticated, so an active attacker could read it). Off by
	// default; use ?tls=true instead.
	AllowInsecureAuth bool `json:"allowInsecureAuth,omitempty"`
	// smtp
	Security string `json:"security,omitempty"` // starttls (default), tls (implicit, port 465), none
	// heartbeat
	Cron     string `json:"cron,omitempty"` // instead of an interval
	Timezone string `json:"timezone,omitempty"`
	GraceS   int    `json:"graceSeconds,omitempty"`
}

// secretFields are the write-only config fields, sealed at rest.
func secretFields(c *config) map[string]*string {
	return map[string]*string{"basicPass": &c.BasicPass, "bearerToken": &c.BearerToken, "clientKey": &c.ClientKey, "connectionString": &c.ConnectionString}
}

type header struct {
	Name  string `json:"name"`
	Value string `json:"value"` // sealed in the database; "" in API responses
}

type monitor struct {
	ID, ProjectID, OrgID, OrgSlug, ProjectSlug, Name, Type string
	Config                                                 config
	Interval, Timeout, Retries                             int
	RetryInterval, ResendEvery                             int
	UpsideDown                                             bool
	ParentID                                               *string
	ChannelIDs                                             []string // the monitor's own channels (notify mode add/only)
	NotifyMode                                             string   // default | add | only | none

	// When the scheduler claimed it: next_check_at and updated_at, so record notices a "Check now" or
	// an edit made during the check. Zero for pings.
	claimedDue, claimedSaved time.Time
}

// monitorCols selects a monitor; queries alias uptime.monitors as m.
const monitorCols = `m.id::text, m.project_id::text, m.org_id::text, m.org_slug, m.project_slug, m.name, m.type, m.config, m.interval_s, m.timeout_s, m.retries,
	m.retry_interval_s, m.resend_every, m.upside_down, m.parent_id::text, coalesce(m.channel_ids, '{}'), m.notify_mode`

// monitorPtrs are scan targets in monitorCols order.
func monitorPtrs(mo *monitor) []any {
	return []any{&mo.ID, &mo.ProjectID, &mo.OrgID, &mo.OrgSlug, &mo.ProjectSlug, &mo.Name, &mo.Type, &mo.Config, &mo.Interval, &mo.Timeout,
		&mo.Retries, &mo.RetryInterval, &mo.ResendEvery, &mo.UpsideDown, &mo.ParentID, &mo.ChannelIDs, &mo.NotifyMode}
}

// tlsInfo describes the certificate a check saw (monitors.tls_info).
type tlsInfo struct {
	Subject     string    `json:"subject"`
	Issuer      string    `json:"issuer"`
	DNSNames    []string  `json:"dnsNames"`
	NotBefore   time.Time `json:"notBefore"`
	NotAfter    time.Time `json:"notAfter"`
	Fingerprint string    `json:"fingerprint"` // SHA-256 of the leaf certificate, hex
	Valid       bool      `json:"valid"`       // chain, host name and dates verified
	Error       string    `json:"error,omitempty"`
	KeyAlgo     string    `json:"keyAlgorithm,omitempty"` // leaf public key, e.g. "ECDSA P-256", "RSA 2048"
	// From the handshake (empty when the handshake failed): the TLS version and the negotiated key
	// exchange; PostQuantum = a hybrid ML-KEM group, so recorded traffic stays safe if the
	// discrete logarithm (X25519, ECDHE) falls.
	Version     string `json:"version,omitempty"`
	KeyExchange string `json:"keyExchange,omitempty"`
	PostQuantum bool   `json:"postQuantum,omitempty"`
}

type result struct {
	Status  int
	Ms      *int
	Msg     string
	TLS     *tlsInfo
	Content *content // change monitors: what was compared
	body    []byte   // http: the response body (read up to bodyCap)
}

func down(format string, a ...any) result {
	return result{Status: resDown, Msg: fmt.Sprintf(format, a...)}
}

// checker runs checks. Every connection goes through safehttp (its HTTP client or guarded dialer);
// allowPrivate is the instance opt-in PULSEWARD_UPTIME_ALLOW_PRIVATE (tests set it to reach local
// test servers).
type checker struct {
	allowPrivate bool
	dial         func(ctx context.Context, network, addr string) (net.Conn, error)
	lookup       func(ctx context.Context, r *net.Resolver, recordType, host string) ([]string, error)
	sealer       sealer
	roots        *x509.CertPool // nil = system roots; tests trust their own CA
}

const maxTimeout = 30 * time.Second

func newChecker(allowPrivate bool, s sealer) *checker {
	return &checker{
		allowPrivate: allowPrivate,
		dial:         safehttp.Dialer(nil, allowPrivate),
		lookup:       dnsLookup,
		sealer:       s,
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
	case "change":
		r = c.change(ctx, m)
	case "tcp":
		r = c.tcp(ctx, m)
	case "tls":
		r = c.tls(ctx, m)
	case "dns":
		r = c.dns(ctx, m)
	case "ping":
		r = c.ping(ctx, m)
	case "grpc":
		r = c.grpc(ctx, m)
	case "websocket":
		r = c.websocket(ctx, m)
	case "postgres":
		r = c.postgres(ctx, m)
	case "mysql":
		r = c.mysql(ctx, m)
	case "redis":
		r = c.redis(ctx, m)
	case "smtp":
		r = c.smtp(ctx, m)
	default:
		r = down("unknown monitor type %q", m.Type)
	}
	if r.Ms == nil && r.Status != resDown {
		ms := int(time.Since(start).Milliseconds())
		r.Ms = &ms
	}
	if r.Status == resUp && r.TLS != nil && m.Config.WarnDays > 0 {
		exp := r.TLS.NotAfter
		switch days := int(time.Until(exp).Hours() / 24); {
		case time.Now().After(exp):
			r.Status, r.Msg = resDegraded, fmt.Sprintf("Certificate expired on %s", exp.UTC().Format(time.DateOnly))
		case days < m.Config.WarnDays:
			r.Status, r.Msg = resDegraded, fmt.Sprintf("Certificate expires in %d days (%s)", days, exp.UTC().Format(time.DateOnly))
		}
	}
	if r.Status == resUp && m.Config.MaxResponseMs > 0 && r.Ms != nil && *r.Ms > m.Config.MaxResponseMs {
		r.Status = resDegraded
		r.Msg = fmt.Sprintf("Response time %d ms is over %d ms", *r.Ms, m.Config.MaxResponseMs)
	}
	if m.UpsideDown { // the target must NOT be reachable (Uptime Kuma's upside down mode)
		if r.Status == resDown {
			r.Status, r.Msg = resUp, "Upside down: "+r.Msg
		} else {
			r.Status, r.Msg = resDown, "Upside down: the check succeeded"
		}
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
	var certErr *tls.CertificateVerificationError
	switch {
	case errors.Is(err, safehttp.ErrBlocked):
		if c.allowPrivate {
			return down("Destination not allowed (link-local, cloud metadata, multicast or reserved address)")
		}
		return down("Destination not allowed: private or local address (an admin can set PULSEWARD_UPTIME_ALLOW_PRIVATE=true)")
	case errors.As(err, &certErr):
		r := down("Certificate: %s", certMessage(certErr.Err))
		r.TLS = c.certInfo(certErr.UnverifiedCertificates, tlsHost(m))
		return r
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || (ue != nil && ue.Timeout()):
		return down("Timed out after %d s", m.Timeout)
	case errors.As(err, &dnsErr):
		if dnsErr.IsNotFound {
			return down("DNS: %s not found", dnsErr.Name)
		}
		return down("DNS: %s", dnsErr.Err)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return down("Timed out after %d s", m.Timeout)
	}
	return down("%s", cut(err.Error(), 300))
}

// certMessage explains a certificate verification error in plain words.
func certMessage(err error) string {
	var host x509.HostnameError
	var authority x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	switch {
	case errors.As(err, &host):
		names := host.Certificate.DNSNames
		if len(names) == 0 {
			names = []string{host.Certificate.Subject.CommonName}
		}
		return fmt.Sprintf("not valid for %s (it covers %s)", host.Host, cut(strings.Join(names, ", "), 150))
	case errors.As(err, &authority):
		return "signed by an unknown authority (self-signed or missing intermediate)"
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		if time.Now().After(invalid.Cert.NotAfter) {
			return "expired on " + invalid.Cert.NotAfter.UTC().Format(time.DateOnly)
		}
		return "not valid before " + invalid.Cert.NotBefore.UTC().Format(time.DateOnly)
	}
	return cut(err.Error(), 200)
}

// tlsHost is the name a monitor's certificate must be valid for.
func tlsHost(m monitor) string {
	if m.Type == "http" || m.Type == "websocket" || m.Type == "change" {
		if u, err := url.Parse(m.Config.URL); err == nil {
			return u.Hostname()
		}
	}
	return m.Config.Host
}

// certInfo summarises the leaf of certs and verifies the chain for host (independent of whether
// the check ignored TLS errors).
func (c *checker) certInfo(certs []*x509.Certificate, host string) *tlsInfo {
	if len(certs) == 0 {
		return nil
	}
	leaf := certs[0]
	sum := sha256.Sum256(leaf.Raw)
	info := &tlsInfo{Subject: leaf.Subject.CommonName, Issuer: leaf.Issuer.CommonName, DNSNames: nonNil(leaf.DNSNames),
		NotBefore: leaf.NotBefore, NotAfter: leaf.NotAfter, Fingerprint: hex.EncodeToString(sum[:]), Valid: true, KeyAlgo: keyAlgo(leaf)}
	if len(info.DNSNames) > 20 {
		info.DNSNames = info.DNSNames[:20]
	}
	inter := x509.NewCertPool()
	for _, x := range certs[1:] {
		inter.AddCert(x)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Intermediates: inter, Roots: c.roots}); err != nil {
		info.Valid, info.Error = false, certMessage(err)
	}
	return info
}

// connInfo is certInfo plus what the handshake negotiated.
func (c *checker) connInfo(st *tls.ConnectionState, host string) *tlsInfo {
	info := c.certInfo(st.PeerCertificates, host)
	if info == nil {
		return nil
	}
	info.Version = tls.VersionName(st.Version)
	if st.CurveID != 0 { // 0: TLS 1.2 RSA key exchange, no group
		info.KeyExchange = st.CurveID.String()
		info.PostQuantum = strings.Contains(info.KeyExchange, "MLKEM")
	}
	return info
}

func keyAlgo(c *x509.Certificate) string {
	switch k := c.PublicKey.(type) {
	case *rsa.PublicKey:
		return fmt.Sprintf("RSA %d", k.N.BitLen())
	case *ecdsa.PublicKey:
		return "ECDSA " + k.Curve.Params().Name
	case ed25519.PublicKey:
		return "Ed25519"
	}
	return c.PublicKeyAlgorithm.String()
}

// tlsConfig is the client TLS config of a check: our roots, the optional client certificate,
// and verification skipped only when the monitor ignores TLS errors.
func (c *checker) tlsConfig(cfg config, serverName string) (*tls.Config, error) {
	t := &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12, RootCAs: c.roots, InsecureSkipVerify: cfg.IgnoreTLS} //nolint:gosec // opt-in per monitor
	if cfg.ClientCert != "" {
		key, err := c.sealer.Open(cfg.ClientKey)
		if err != nil {
			return nil, errors.New("cannot decrypt the client key (was PULSEWARD_SECRET_KEY changed?)")
		}
		pair, err := tls.X509KeyPair([]byte(cfg.ClientCert), []byte(key))
		if err != nil {
			return nil, fmt.Errorf("client certificate: %w", err)
		}
		t.Certificates = []tls.Certificate{pair}
	}
	return t, nil
}

// lookupFor resolves only addresses of the monitor's IP family; nil = any.
func lookupFor(family string) safehttp.Lookup {
	if family == "" {
		return nil
	}
	return func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip"+family, host)
	}
}

// dialFor is the guarded dialer honouring the monitor's IP family.
func (c *checker) dialFor(cfg config) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if cfg.IPFamily == "" {
		return c.dial
	}
	return safehttp.Dialer(lookupFor(cfg.IPFamily), c.allowPrivate)
}

// withDeadline applies ctx's deadline to a raw connection (protocols without their own timeouts).
func withDeadline(ctx context.Context, conn net.Conn) {
	if d, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(d)
	}
}

// lineMax is all a text protocol check (SMTP, Redis) reads from a server, TLS handshakes included.
const lineMax = 256 << 10

// boundedConn refuses to read more than left bytes: line readers buffer a line that never ends.
type boundedConn struct {
	net.Conn
	left int
}

func (c *boundedConn) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, fmt.Errorf("the server sent more than %d KiB", lineMax>>10)
	}
	n, err := c.Conn.Read(p[:min(len(p), c.left)])
	c.left -= n
	return n, err
}

func (c *checker) tcp(ctx context.Context, m monitor) result {
	conn, err := c.dialFor(m.Config)(ctx, "tcp", net.JoinHostPort(m.Config.Host, strconv.Itoa(m.Config.Port)))
	if err != nil {
		return c.failed(ctx, m, err)
	}
	_ = conn.Close()
	return result{Status: resUp}
}

func (c *checker) httpClient(m monitor) (*http.Client, error) {
	cfg := m.Config
	tc, err := c.tlsConfig(cfg, "") // server name per request (redirects may change the host)
	if err != nil {
		return nil, err
	}
	redirects := 0
	if cfg.FollowRedirects {
		redirects = cmpInt(cfg.MaxRedirects, 10)
	}
	names := []string{"Authorization"} // write-only values: not for the hosts a redirect leads to (Go keeps it for another port or scheme)
	for _, h := range cfg.Headers {
		names = append(names, h.Name)
	}
	return safehttp.New(safehttp.Options{AllowPrivate: c.allowPrivate, Timeout: time.Duration(m.Timeout) * time.Second, MaxRedirects: redirects,
		OriginHeaders: names, TLS: tc, DisableKeepAlives: true, Lookup: lookupFor(cfg.IPFamily), MaxBody: httpMaxBody}), nil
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
	req.Header.Set("User-Agent", cmp(cfg.UserAgent, "Pulseward-Uptime/1"))
	if b := strings.TrimSpace(cfg.Body); strings.HasPrefix(b, "{") || strings.HasPrefix(b, "[") {
		req.Header.Set("Content-Type", "application/json")
	}
	switch cfg.AuthMethod {
	case "basic":
		pass, err := c.sealer.Open(cfg.BasicPass)
		if err != nil && cfg.BasicPass != "" {
			return down("Cannot decrypt the password (was PULSEWARD_SECRET_KEY changed?)")
		}
		req.SetBasicAuth(cfg.BasicUser, pass)
	case "bearer":
		tok, err := c.sealer.Open(cfg.BearerToken)
		if err != nil {
			return down("Cannot decrypt the bearer token (was PULSEWARD_SECRET_KEY changed?)")
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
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
	client, err := c.httpClient(m)
	if err != nil {
		return down("%v", err)
	}
	start := time.Now()
	res, err := client.Do(req)
	if err != nil {
		return c.failed(ctx, m, err)
	}
	b, err := io.ReadAll(res.Body) // capped by safehttp at httpMaxBody
	_ = res.Body.Close()
	if err != nil {
		return c.failed(ctx, m, err)
	}
	ms := int(time.Since(start).Milliseconds())
	r := result{Status: resUp, Ms: &ms, body: b}
	if res.TLS != nil {
		r.TLS = c.connInfo(res.TLS, res.Request.URL.Hostname())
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
		text := string(b)
		if cfg.KeywordIgnoreCase {
			text, k = strings.ToLower(text), strings.ToLower(k)
		}
		found := strings.Contains(text, k)
		if found && cfg.KeywordAbsent {
			return fail("Keyword %q found in the response", cfg.Keyword)
		}
		if !found && !cfg.KeywordAbsent {
			return fail("Keyword %q not found in the response: %s", cfg.Keyword, cut(strings.Join(strings.Fields(string(b)), " "), 80))
		}
	}
	if cfg.JSONPath != "" {
		got, err := jsonPath(b, cfg.JSONPath)
		if err != nil {
			return fail("JSON %s: %v", cfg.JSONPath, err)
		}
		if cfg.JSONExpected != "" {
			if ok, why := jsonCompare(got, cfg.JSONOp, cfg.JSONExpected); !ok {
				op := ""
				if cfg.JSONOp != "" && cfg.JSONOp != "==" {
					op = cfg.JSONOp + " "
				}
				return fail("JSON %s is %q, expected %s%q%s", cfg.JSONPath, cut(got, 100), op, cfg.JSONExpected, why)
			}
		}
	}
	return r
}

// jsonCompare applies a JSON query operator; numeric operators need numbers on both sides.
func jsonCompare(got, op, want string) (bool, string) {
	switch op {
	case "", "==":
		return got == want, ""
	case "!=":
		return got != want, ""
	case "contains":
		return strings.Contains(got, want), ""
	}
	a, errA := strconv.ParseFloat(got, 64)
	b, errB := strconv.ParseFloat(want, 64)
	if errA != nil || errB != nil {
		return false, " (not a number)"
	}
	switch op {
	case "<":
		return a < b, ""
	case "<=":
		return a <= b, ""
	case ">":
		return a > b, ""
	case ">=":
		return a >= b, ""
	}
	return false, " (unknown operator)"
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
// arrays as compact JSON. Only the value itself is ever decoded, and only up to maxDecoded: decoding
// a hostile body into maps takes 60 times its size.
func jsonPath(body []byte, path string) (string, error) {
	errNotJSON := errors.New("the response is not JSON")
	var v json.RawMessage
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&v); err != nil {
		return "", errNotJSON
	}
	for _, key := range pathKeys(path) {
		next, err := jsonChild(v, key)
		if err != nil {
			return "", err
		}
		v = next
	}
	const maxDecoded = 1 << 20
	if len(v) > maxDecoded {
		var out bytes.Buffer
		if err := json.Compact(&out, v); err != nil {
			return "", errNotJSON
		}
		return out.String(), nil
	}
	var x any
	dec := json.NewDecoder(bytes.NewReader(v))
	dec.UseNumber()
	if err := dec.Decode(&x); err != nil {
		return "", errNotJSON
	}
	if s, ok := x.(string); ok {
		return s, nil
	}
	out, _ := json.Marshal(x)
	return string(out), nil
}

// jsonChild returns the member key of the object v (the last of duplicates) or the element key of the array v.
func jsonChild(v json.RawMessage, key string) (json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(v))
	open, err := dec.Token()
	if err != nil {
		return nil, errors.New("the response is not JSON")
	}
	object := open == json.Delim('{')
	if !object && open != json.Delim('[') {
		return nil, fmt.Errorf("%q not found", key)
	}
	want := -1
	if !object {
		if i, err := strconv.Atoi(key); err == nil {
			want = i
		}
	}
	var found, skipped json.RawMessage
	for i := 0; dec.More(); i++ {
		match := i == want
		if object {
			name, err := dec.Token()
			if err != nil {
				return nil, errors.New("the response is not JSON")
			}
			match = name == key
		}
		dst := &skipped
		if match {
			found, dst = nil, &found
		}
		if err := dec.Decode(dst); err != nil {
			return nil, errors.New("the response is not JSON")
		}
		if match && !object {
			break
		}
	}
	switch {
	case found != nil:
		return found, nil
	case object:
		return nil, fmt.Errorf("%q not found", key)
	}
	return nil, fmt.Errorf("index %q out of range", key)
}

func pathKeys(path string) []string {
	path = strings.TrimPrefix(strings.TrimPrefix(path, "$"), ".")
	path = strings.NewReplacer("[", ".", "]", "").Replace(path)
	return slices.DeleteFunc(strings.Split(path, "."), func(s string) bool { return s == "" })
}

func (c *checker) tls(ctx context.Context, m monitor) result {
	cfg := m.Config
	raw, err := c.dialFor(cfg)(ctx, "tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(cmpInt(cfg.Port, 443))))
	if err != nil {
		return c.failed(ctx, m, err)
	}
	defer raw.Close()
	tc, err := c.tlsConfig(cfg, cfg.Host)
	if err != nil {
		return down("%v", err)
	}
	conn := tls.Client(raw, tc)
	if err := conn.HandshakeContext(ctx); err != nil {
		return c.failed(ctx, m, err)
	}
	st := conn.ConnectionState()
	info := c.connInfo(&st, cfg.Host)
	if info == nil {
		return down("TLS: no certificate")
	}
	return result{Status: resUp, TLS: info}
}

func cmpInt(n, def int) int {
	if n == 0 {
		return def
	}
	return n
}

func (c *checker) dns(ctx context.Context, m monitor) result {
	cfg := m.Config
	r := net.DefaultResolver
	if cfg.Resolver != "" {
		addr := cfg.Resolver
		if _, _, err := net.SplitHostPort(addr); err != nil {
			addr = net.JoinHostPort(addr, "53")
		}
		// The custom resolver is a user-chosen address: dialed through the guard like any target.
		r = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) { return c.dial(ctx, network, addr) }}
	}
	got, err := c.lookup(ctx, r, cfg.RecordType, cfg.Host)
	if err != nil {
		return c.failed(ctx, m, err)
	}
	if len(got) == 0 {
		return down("No %s records for %s", cfg.RecordType, cfg.Host)
	}
	if cfg.Expected != "" {
		want := strings.ToLower(strings.TrimSuffix(cfg.Expected, "."))
		if !slices.ContainsFunc(got, func(s string) bool { return strings.Contains(strings.ToLower(strings.TrimSuffix(s, ".")), want) }) {
			return down("%s records %s do not contain %q", cfg.RecordType, cut(strings.Join(got, ", "), 200), cfg.Expected)
		}
	}
	return result{Status: resUp, Msg: cut(strings.Join(got, ", "), 200)}
}

// dnsLookup asks resolver r for the records of host.
func dnsLookup(ctx context.Context, r *net.Resolver, recordType, host string) ([]string, error) {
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
			out[i] = fmt.Sprintf("%d %s", x.Pref, x.Host)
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
	case "SRV":
		_, srv, err := r.LookupSRV(ctx, "", "", host)
		out := make([]string, len(srv))
		for i, x := range srv {
			out[i] = fmt.Sprintf("%d %d %d %s", x.Priority, x.Weight, x.Port, x.Target)
		}
		return out, err
	}
	return nil, fmt.Errorf("unsupported record type %q", recordType)
}
