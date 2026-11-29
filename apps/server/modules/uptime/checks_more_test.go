// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // test of the RFC 6455 handshake
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
)

// testCA issues certificates for TLS edge cases.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

func newCA(t *testing.T) *testCA {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(24 * time.Hour * 365), IsCA: true, KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &testCA{cert, key, pool}
}

// issue returns a leaf for hosts valid from nb to na; ca nil = self-signed.
func (ca *testCA) issue(t *testing.T, hosts []string, nb, na time.Time, client bool) tls.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: hosts[0]}, DNSNames: hosts, NotBefore: nb, NotAfter: na,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if client {
		tpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	parent, signer := tpl, any(key)
	if ca != nil {
		parent, signer = ca.cert, ca.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

func pemOf(c tls.Certificate) (certPEM, keyPEM string) {
	k, _ := x509.MarshalECPrivateKey(c.PrivateKey.(*ecdsa.PrivateKey))
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Certificate[0]})), string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: k}))
}

// tlsServer serves cert on a loopback listener and returns its port.
func tlsServer(t *testing.T, cert tls.Certificate) int {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _ = c.(*tls.Conn).Handshake(); time.Sleep(50 * time.Millisecond); _ = c.Close() }()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestCertificateEdgeCases(t *testing.T) {
	c := testChecker(t)
	ca := newCA(t)
	c.roots = ca.pool
	now := time.Now()
	// Connect to the loopback listener whatever the host name says.
	port := 0
	c.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, "127.0.0.1:"+strconv.Itoa(port))
	}
	mon := func(cfg config) monitor {
		cfg.Host, cfg.Port = "shop.example", 443
		return monitor{Type: "tls", Timeout: 2, Config: cfg}
	}
	for _, tc := range []struct {
		name   string
		cert   tls.Certificate
		cfg    config
		status int
		msg    string
		valid  bool
	}{
		{"valid", ca.issue(t, []string{"shop.example"}, now.Add(-time.Hour), now.Add(90*24*time.Hour), false), config{WarnDays: 14}, resUp, "", true},
		{"expiring soon", ca.issue(t, []string{"shop.example"}, now.Add(-time.Hour), now.Add(5*24*time.Hour+time.Hour), false), config{WarnDays: 14}, resDegraded, "Certificate expires in 5 days", true},
		{"expired", ca.issue(t, []string{"shop.example"}, now.Add(-48*time.Hour), now.Add(-24*time.Hour), false), config{WarnDays: 14}, resDown, "Certificate: expired on", false},
		{"wrong host", ca.issue(t, []string{"other.example"}, now.Add(-time.Hour), now.Add(90*24*time.Hour), false), config{}, resDown, "not valid for shop.example (it covers other.example)", false},
		{"self-signed", (*testCA)(nil).issue(t, []string{"shop.example"}, now.Add(-time.Hour), now.Add(90*24*time.Hour), false), config{}, resDown, "unknown authority", false},
		{"expired, errors ignored", ca.issue(t, []string{"shop.example"}, now.Add(-48*time.Hour), now.Add(-24*time.Hour), false), config{WarnDays: 14, IgnoreTLS: true}, resDegraded, "Certificate expired on", false},
		{"self-signed, errors ignored", (*testCA)(nil).issue(t, []string{"shop.example"}, now.Add(-time.Hour), now.Add(90*24*time.Hour), false), config{IgnoreTLS: true}, resUp, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port = tlsServer(t, tc.cert)
			r := c.run(t.Context(), mon(tc.cfg))
			if r.Status != tc.status || !strings.Contains(r.Msg, tc.msg) {
				t.Fatalf("got %d %q, want %d containing %q", r.Status, r.Msg, tc.status, tc.msg)
			}
			if r.TLS == nil || r.TLS.Valid != tc.valid || r.TLS.Subject == "" || len(r.TLS.Fingerprint) != 64 {
				t.Fatalf("tls info %+v", r.TLS)
			}
		})
	}
}

func TestHTTPOptions(t *testing.T) {
	ca := newCA(t)
	clientCert := ca.issue(t, []string{"client"}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), true)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/basic":
			if u, p, ok := r.BasicAuth(); !ok || u != "ann" || p != "pw" {
				w.WriteHeader(401)
			}
		case "/bearer":
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.WriteHeader(401)
			}
		case "/ua":
			_, _ = w.Write([]byte(r.UserAgent()))
		case "/mtls":
			if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
				w.WriteHeader(403)
			}
		case "/hop1":
			http.Redirect(w, r, "/hop2", http.StatusFound)
		case "/hop2":
			http.Redirect(w, r, "/json", http.StatusFound)
		default:
			_, _ = w.Write([]byte(`{"count": 7, "state": "Running OK"}`))
		}
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: ca.pool}
	srv.StartTLS()
	defer srv.Close()
	c := testChecker(t)
	seal := func(s string) string { v, _ := c.sealer.Seal(s); return v }
	certPEM, keyPEM := pemOf(clientCert)
	base := config{IgnoreTLS: true} // httptest's certificate is self-signed
	with := func(f func(*config)) config { x := base; f(&x); return x }
	for _, tc := range []struct {
		name   string
		mon    monitor
		status int
		msg    string
	}{
		{"untrusted certificate", httpMon(srv.URL, config{}), resDown, "Certificate: signed by an unknown authority"},
		{"ignore TLS errors", httpMon(srv.URL, base), resUp, ""},
		{"keyword case-sensitive", httpMon(srv.URL, with(func(c *config) { c.Keyword = "running ok" })), resDown, "not found"},
		{"keyword ignoring case", httpMon(srv.URL, with(func(c *config) { c.Keyword, c.KeywordIgnoreCase = "running ok", true })), resUp, ""},
		{"json >", httpMon(srv.URL, with(func(c *config) { c.JSONPath, c.JSONOp, c.JSONExpected = "count", ">", "5" })), resUp, ""},
		{"json < fails", httpMon(srv.URL, with(func(c *config) { c.JSONPath, c.JSONOp, c.JSONExpected = "count", "<", "5" })), resDown, `expected < "5"`},
		{"json contains", httpMon(srv.URL, with(func(c *config) { c.JSONPath, c.JSONOp, c.JSONExpected = "state", "contains", "OK" })), resUp, ""},
		{"json !=", httpMon(srv.URL, with(func(c *config) { c.JSONPath, c.JSONOp, c.JSONExpected = "state", "!=", "Running OK" })), resDown, ""},
		{"basic auth", httpMon(srv.URL+"/basic", with(func(c *config) { c.AuthMethod, c.BasicUser, c.BasicPass = "basic", "ann", seal("pw") })), resUp, ""},
		{"basic auth wrong", httpMon(srv.URL+"/basic", with(func(c *config) { c.AuthMethod, c.BasicUser, c.BasicPass = "basic", "ann", seal("no") })), resDown, "HTTP 401"},
		{"bearer", httpMon(srv.URL+"/bearer", with(func(c *config) { c.AuthMethod, c.BearerToken = "bearer", seal("tok") })), resUp, ""},
		{"user agent", httpMon(srv.URL+"/ua", with(func(c *config) { c.UserAgent, c.Keyword = "Kuma-Compat/2", "Kuma-Compat/2" })), resUp, ""},
		{"mTLS without certificate", httpMon(srv.URL+"/mtls", base), resDown, "HTTP 403"},
		{"mTLS", httpMon(srv.URL+"/mtls", with(func(c *config) { c.ClientCert, c.ClientKey = certPEM, seal(keyPEM) })), resUp, ""},
		{"max redirects", httpMon(srv.URL+"/hop1", with(func(c *config) { c.FollowRedirects, c.MaxRedirects = true, 1 })), resDown, "stopped after 1 redirects"},
		{"redirects followed", httpMon(srv.URL+"/hop1", with(func(c *config) { c.FollowRedirects, c.MaxRedirects = true, 2 })), resUp, ""},
		{"upside down: up becomes down", func() monitor { m := httpMon(srv.URL, base); m.UpsideDown = true; return m }(), resDown, "Upside down"},
		{"upside down: down becomes up", func() monitor { m := httpMon(srv.URL+"/basic", base); m.UpsideDown = true; return m }(), resUp, "Upside down: HTTP 401"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := c.run(t.Context(), tc.mon)
			if r.Status != tc.status || !strings.Contains(r.Msg, tc.msg) {
				t.Fatalf("got %d %q, want %d containing %q", r.Status, r.Msg, tc.status, tc.msg)
			}
		})
	}
}

func TestPingCheck(t *testing.T) {
	if _, err := listenICMP(false); err != nil {
		t.Skipf("no unprivileged ICMP here: %v", err)
	}
	c := testChecker(t)
	if r := c.run(t.Context(), monitor{Type: "ping", Timeout: 5, Config: config{Host: "127.0.0.1", Count: 2}}); r.Status != resUp || r.Ms == nil {
		t.Fatalf("ping loopback: %+v", r)
	}
	if r := newChecker(false, sealer{}).run(t.Context(), monitor{Type: "ping", Timeout: 2, Config: config{Host: "127.0.0.1"}}); r.Status != resDown || !strings.Contains(r.Msg, "not allowed") {
		t.Fatalf("private ping without opt-in: %+v", r)
	}
	if b := echoRequest(false, 1); icmpChecksum(b) != 0 {
		t.Fatal("checksum of a checksummed packet must be 0")
	}
}

// grpcServer answers grpc.health.v1.Health/Check with status for service "" and "api", or a gRPC error.
func grpcServer(t *testing.T, status int, grpcStatus string) int {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/grpc.health.v1.Health/Check" || r.Header.Get("Content-Type") != "application/grpc" || len(b) < 5 {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		if grpcStatus == "0" {
			msg := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), uint64(status))
			if strings.Contains(string(b), "unknown-svc") {
				msg = protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 3)
			}
			frame := binary.BigEndian.AppendUint32([]byte{0}, uint32(len(msg)))
			_, _ = w.Write(append(frame, msg...))
		}
		w.Header().Set("Grpc-Status", grpcStatus)
	}))
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().(*net.TCPAddr).Port
}

func TestGRPCHealthCheck(t *testing.T) {
	c := testChecker(t)
	mon := func(port int, svc string) monitor {
		return monitor{Type: "grpc", Timeout: 3, Config: config{Host: "127.0.0.1", Port: port, Service: svc}}
	}
	for _, tc := range []struct {
		name       string
		status     int
		grpcStatus string
		svc        string
		want       int
		msg        string
	}{
		{"serving", 1, "0", "", resUp, ""},
		{"not serving", 2, "0", "api", resDown, "NOT_SERVING"},
		{"unknown service", 1, "0", "unknown-svc", resDown, "SERVICE_UNKNOWN"},
		{"unimplemented", 0, "12", "", resDown, "not implemented"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := c.run(t.Context(), mon(grpcServer(t, tc.status, tc.grpcStatus), tc.svc))
			if r.Status != tc.want || !strings.Contains(r.Msg, tc.msg) {
				t.Fatalf("got %d %q", r.Status, r.Msg)
			}
		})
	}
}

func TestWebSocketCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws" || r.Header.Get("Upgrade") != "websocket" {
			w.WriteHeader(400)
			return
		}
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) //nolint:gosec // RFC 6455
		conn, rw, _ := w.(http.Hijacker).Hijack()
		_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
			base64.StdEncoding.EncodeToString(sum[:]))
		_ = rw.Flush()
		_ = conn.Close()
	}))
	defer srv.Close()
	c := testChecker(t)
	ws := "ws://" + srv.Listener.Addr().String()
	if r := c.run(t.Context(), monitor{Type: "websocket", Timeout: 2, Config: config{URL: ws + "/ws"}}); r.Status != resUp {
		t.Fatalf("upgrade: %+v", r)
	}
	if r := c.run(t.Context(), monitor{Type: "websocket", Timeout: 2, Config: config{URL: ws + "/plain"}}); r.Status != resDown || !strings.Contains(r.Msg, "HTTP 400") {
		t.Fatalf("no upgrade: %+v", r)
	}
}

// lineServer runs handle for each connection on a loopback listener.
func lineServer(t *testing.T, handle func(net.Conn)) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _ = c.SetDeadline(time.Now().Add(3 * time.Second)); handle(c) }()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestRedisCheck(t *testing.T) {
	port := lineServer(t, func(c net.Conn) {
		rd := bufio.NewReader(c)
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			n, _ := strconv.Atoi(strings.TrimSpace(line[1:]))
			var args []string
			for range n {
				_, _ = rd.ReadString('\n')
				a, _ := rd.ReadString('\n')
				args = append(args, strings.TrimSpace(a))
			}
			switch {
			case args[0] == "AUTH" && args[len(args)-1] == "secret":
				_, _ = io.WriteString(c, "+OK\r\n")
			case args[0] == "AUTH":
				_, _ = io.WriteString(c, "-WRONGPASS invalid username-password pair\r\n")
			case args[0] == "PING":
				_, _ = io.WriteString(c, "+PONG\r\n")
			}
		}
	})
	c := testChecker(t)
	mon := func(conn string) monitor {
		s, _ := c.sealer.Seal(conn)
		return monitor{Type: "redis", Timeout: 2, Config: config{ConnectionString: s}}
	}
	if r := c.run(t.Context(), mon(fmt.Sprintf("redis://:secret@127.0.0.1:%d", port))); r.Status != resUp {
		t.Fatalf("redis: %+v", r)
	}
	if r := c.run(t.Context(), mon(fmt.Sprintf("redis://:nope@127.0.0.1:%d", port))); r.Status != resDown || !strings.Contains(r.Msg, "WRONGPASS") {
		t.Fatalf("redis wrong password: %+v", r)
	}
}

func TestMySQLCheck(t *testing.T) {
	// A fake server: greeting with mysql_native_password, checks the scramble, answers COM_PING.
	nonce := []byte("abcdefghijklmnopqrst")
	port := lineServer(t, func(c net.Conn) {
		mc := &mysqlConn{rw: bufio.NewReadWriter(bufio.NewReader(c), bufio.NewWriter(c))}
		g := append([]byte{10}, "8.0.36-fake\x00"...)
		g = append(g, 1, 0, 0, 0)
		g = append(g, nonce[:8]...)
		g = append(g, 0, 0xff, 0xff, 45, 2, 0, 0xff, 0xff, 21)
		g = append(g, make([]byte, 10)...)
		g = append(append(g, nonce[8:]...), 0)
		g = append(g, "mysql_native_password\x00"...)
		_ = mc.write(g)
		resp, err := mc.read()
		if err != nil {
			return
		}
		user, rest, _ := strings.Cut(string(resp[32:]), "\x00")
		auth := []byte(rest[1 : 1+int(rest[0])])
		if user != "monitor" || string(auth) != string(mysqlScramble("mysql_native_password", "pw", nonce)) {
			_ = mc.write(append([]byte{0xff, 0x15, 0x04}, "#28000Access denied for user"...))
			return
		}
		_ = mc.write([]byte{0, 0, 0, 2, 0, 0, 0})
		if p, err := mc.read(); err == nil && len(p) == 1 && p[0] == 0x0e {
			_ = mc.write([]byte{0, 0, 0, 2, 0, 0, 0})
		}
	})
	c := testChecker(t)
	mon := func(conn string) monitor {
		s, _ := c.sealer.Seal(conn)
		return monitor{Type: "mysql", Timeout: 2, Config: config{ConnectionString: s}}
	}
	for _, tc := range []struct {
		conn string
		want int
		msg  string
	}{
		{fmt.Sprintf("mysql://monitor:pw@127.0.0.1:%d/app", port), resUp, "MySQL 8.0.36-fake"},
		{fmt.Sprintf("mysql://127.0.0.1:%d", port), resUp, "MySQL 8.0.36-fake"}, // greeting only
		{fmt.Sprintf("mysql://monitor:wrong@127.0.0.1:%d", port), resDown, "Access denied"},
	} {
		if r := c.run(t.Context(), mon(tc.conn)); r.Status != tc.want || !strings.Contains(r.Msg, tc.msg) {
			t.Errorf("%s: %+v", tc.conn, r)
		}
	}
}

func TestPostgresCheck(t *testing.T) {
	dsn := dbtest.URL(t)
	c := testChecker(t)
	mon := func(conn string) monitor {
		s, _ := c.sealer.Seal(conn)
		return monitor{Type: "postgres", Timeout: 5, Config: config{ConnectionString: s}}
	}
	if r := c.run(t.Context(), mon(dsn+"?sslmode=disable")); r.Status != resUp || !strings.HasPrefix(r.Msg, "Postgres ") {
		t.Fatalf("postgres: %+v", r)
	}
	bad := strings.Replace(dsn, "://", "://nobody-"+uniq()+":", 1)
	if i := strings.Index(bad, "@"); i > 0 {
		bad = bad[:strings.Index(bad, "://")+3] + "nobody:wrong" + bad[i:]
	}
	if r := c.run(t.Context(), mon(bad+"?sslmode=disable")); r.Status != resDown || !strings.Contains(r.Msg, "Postgres") {
		t.Fatalf("postgres wrong login: %+v", r)
	}
	if r := newChecker(false, c.sealer).run(t.Context(), mon(dsn+"?sslmode=disable")); r.Status != resDown || !strings.Contains(r.Msg, "not allowed") {
		t.Fatalf("private database without opt-in: %+v", r)
	}
}

func TestSMTPCheck(t *testing.T) {
	smtpd := func(starttls bool) func(net.Conn) {
		return func(c net.Conn) {
			rd := bufio.NewReader(c)
			_, _ = io.WriteString(c, "220 mail.test ESMTP\r\n")
			for {
				line, err := rd.ReadString('\n')
				if err != nil {
					return
				}
				switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
				case strings.HasPrefix(cmd, "EHLO"):
					if starttls {
						_, _ = io.WriteString(c, "250-mail.test\r\n250 STARTTLS\r\n")
					} else {
						_, _ = io.WriteString(c, "250 mail.test\r\n")
					}
				case cmd == "QUIT":
					_, _ = io.WriteString(c, "221 bye\r\n")
					return
				default:
					_, _ = io.WriteString(c, "502 no\r\n")
				}
			}
		}
	}
	c := testChecker(t)
	plain := lineServer(t, smtpd(false))
	if r := c.run(t.Context(), monitor{Type: "smtp", Timeout: 2, Config: config{Host: "127.0.0.1", Port: plain, Security: "none"}}); r.Status != resUp {
		t.Fatalf("smtp none: %+v", r)
	}
	if r := c.run(t.Context(), monitor{Type: "smtp", Timeout: 2, Config: config{Host: "127.0.0.1", Port: plain, Security: "starttls"}}); r.Status != resDown || !strings.Contains(r.Msg, "STARTTLS") {
		t.Fatalf("smtp without STARTTLS: %+v", r)
	}
}

// dnsServer answers every A question with 192.0.2.7.
func dnsServer(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 512)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			q := buf[12:n]
			end := 0
			for end < len(q) && q[end] != 0 {
				end += int(q[end]) + 1
			}
			question := q[:end+5]
			resp := append([]byte{buf[0], buf[1], 0x81, 0x80, 0, 1, 0, 1, 0, 0, 0, 0}, question...)
			resp = append(resp, 0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 192, 0, 2, 7)
			_, _ = pc.WriteTo(resp, addr)
		}
	}()
	return pc.LocalAddr().String()
}

func TestDNSCustomResolver(t *testing.T) {
	addr := dnsServer(t)
	c := testChecker(t)
	r := c.run(t.Context(), monitor{Type: "dns", Timeout: 3, Config: config{Host: "anything.test", RecordType: "A", Resolver: addr, Expected: "192.0.2.7"}})
	if r.Status != resUp || r.Msg != "192.0.2.7" {
		t.Fatalf("custom resolver: %+v", r)
	}
	r = newChecker(false, sealer{}).run(t.Context(), monitor{Type: "dns", Timeout: 3, Config: config{Host: "anything.test", RecordType: "A", Resolver: addr}})
	if r.Status != resDown {
		t.Fatalf("private resolver without opt-in: %+v", r)
	}
}

func TestPingKind(t *testing.T) {
	for _, tc := range []struct {
		action, status, kind string
		exit                 int // -1 = none
		ok                   bool
	}{
		{"", "", "success", -1, true}, {"", "up", "success", -1, true}, {"", "down", "fail", -1, true}, {"", "weird", "", -1, false},
		{"start", "", "start", -1, true}, {"fail", "", "fail", -1, true}, {"log", "", "log", -1, true},
		{"0", "", "success", 0, true}, {"1", "", "fail", 1, true}, {"255", "", "fail", 255, true}, {"256", "", "", -1, false}, {"01", "", "", -1, false}, {"x", "", "", -1, false},
	} {
		kind, exit, ok := pingKind(tc.action, tc.status)
		gotExit := -1
		if exit != nil {
			gotExit = *exit
		}
		if ok != tc.ok || ok && (kind != tc.kind || gotExit != tc.exit) {
			t.Errorf("%q/%q: %s %d %v", tc.action, tc.status, kind, gotExit, ok)
		}
	}
}

func TestMaintenanceOccurrence(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	far := at("2100-01-01T00:00:00Z")
	for _, tc := range []struct {
		name, cron, tz string
		dur            time.Duration
		now            string
		start, end     string
	}{
		{"active now", "0 2 * * *", "UTC", 2 * time.Hour, "2026-11-22T03:00:00Z", "2026-11-22T02:00:00Z", "2026-11-22T04:00:00Z"},
		{"next one", "0 2 * * *", "UTC", time.Hour, "2026-11-22T03:00:00Z", "2026-11-23T02:00:00Z", "2026-11-23T03:00:00Z"},
		{"weekly on Sunday in Vienna", "30 1 * * sun", "Europe/Vienna", time.Hour, "2026-11-23T12:00:00Z", "2026-11-29T00:30:00Z", "2026-11-29T01:30:00Z"},
		// DST: Vienna springs forward on 2026-03-29 (02:00 -> 03:00): 01:00 local is 00:00 UTC that day.
		{"before spring forward", "0 1 * * *", "Europe/Vienna", time.Hour, "2026-03-28T23:30:00Z", "2026-03-29T00:00:00Z", "2026-03-29T01:00:00Z"},
		{"after spring forward", "0 1 * * *", "Europe/Vienna", time.Hour, "2026-03-29T12:00:00Z", "2026-03-29T23:00:00Z", "2026-03-30T00:00:00Z"},
		// 02:30 does not exist on 2026-03-29 in Vienna: that occurrence is skipped.
		{"skipped local time", "30 2 * * *", "Europe/Vienna", time.Hour, "2026-03-28T12:00:00Z", "2026-03-30T00:30:00Z", "2026-03-30T01:30:00Z"},
		// Fall back on 2026-10-25 (03:00 -> 02:00): monthly windows keep their wall clock.
		{"monthly across fall back", "0 3 1 * *", "Europe/Vienna", 90 * time.Minute, "2026-10-20T00:00:00Z", "2026-11-01T02:00:00Z", "2026-11-01T03:30:00Z"},
	} {
		s, e := occurrence(tc.cron, tc.tz, tc.dur, at("2026-01-01T00:00:00Z"), far, at(tc.now))
		if !s.Equal(at(tc.start)) || !e.Equal(at(tc.end)) {
			t.Errorf("%s: %s - %s, want %s - %s", tc.name, s.UTC(), e.UTC(), tc.start, tc.end)
		}
	}
	if s, _ := occurrence("0 2 * * *", "UTC", time.Hour, at("2026-01-01T00:00:00Z"), at("2026-11-22T00:00:00Z"), at("2026-11-23T00:00:00Z")); !s.IsZero() {
		t.Errorf("after the window's end: %s", s)
	}
}

func TestBadgeSVG(t *testing.T) {
	svg := string(badgeSVG(`API <prod>`, "99.95%", badgeGreen))
	if !strings.Contains(svg, "API &lt;prod&gt;") || !strings.Contains(svg, "99.95%") || strings.Contains(svg, "<prod>") {
		t.Fatalf("svg %s", svg)
	}
}

// TestMySQLFullAuthentication: caching_sha2 full authentication sends the password only over TLS
// (or RSA-encrypted when the monitor opts in), never in response to a plaintext key request.
// bufferedConn reads through r, which wraps the conn and may hold bytes already received.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (b bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

func TestMySQLFullAuthentication(t *testing.T) {
	srvCert := (*testCA)(nil).issue(t, []string{"db.test"}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), false)
	var gotPassword atomic.Value
	nonce := []byte("abcdefghijklmnopqrst")
	port := lineServer(t, func(c net.Conn) {
		mc := &mysqlConn{rw: bufio.NewReadWriter(bufio.NewReader(c), bufio.NewWriter(c))}
		g := append([]byte{10}, "8.4.0-fake\x00"...)
		g = append(g, 1, 0, 0, 0)
		g = append(g, nonce[:8]...)
		g = append(g, 0, 0xff, 0xff, 45, 2, 0, 0xff, 0xff, 21) // caps include CLIENT_SSL (0x800)
		g = append(g, make([]byte, 10)...)
		g = append(append(g, nonce[8:]...), 0)
		g = append(g, "caching_sha2_password\x00"...)
		_ = mc.write(g)
		resp, err := mc.read()
		if err != nil {
			return
		}
		if binary.LittleEndian.Uint32(resp)&0x800 != 0 && len(resp) == 32 { // SSLRequest
			// The client may send its ClientHello right after the SSLRequest; it can already sit in
			// mc.rw's buffer, so the TLS server reads through it, not from c directly.
			tc := tls.Server(bufferedConn{c, mc.rw.Reader}, &tls.Config{Certificates: []tls.Certificate{srvCert}})
			if tc.Handshake() != nil {
				return
			}
			mc.rw = bufio.NewReadWriter(bufio.NewReader(tc), bufio.NewWriter(tc))
			if resp, err = mc.read(); err != nil {
				return
			}
		}
		_ = resp
		_ = mc.write([]byte{1, 4}) // perform full authentication
		p, err := mc.read()
		if err != nil {
			return
		}
		if len(p) == 1 && p[0] == 2 { // public key request over plaintext
			gotPassword.Store("key requested")
			return
		}
		gotPassword.Store(strings.TrimRight(string(p), "\x00"))
		_ = mc.write([]byte{0, 0, 0, 2, 0, 0, 0})
		if p, err := mc.read(); err == nil && len(p) == 1 && p[0] == 0x0e {
			_ = mc.write([]byte{0, 0, 0, 2, 0, 0, 0})
		}
	})
	c := testChecker(t)
	mon := func(conn string) monitor {
		s, _ := c.sealer.Seal(conn)
		return monitor{Type: "mysql", Timeout: 2, Config: config{ConnectionString: s}}
	}
	r := c.run(t.Context(), mon(fmt.Sprintf("mysql://monitor:pw@127.0.0.1:%d", port)))
	if r.Status != resDown || !strings.Contains(r.Msg, "use TLS") || gotPassword.Load() != nil {
		t.Fatalf("plaintext full auth: %+v (server got %v)", r, gotPassword.Load())
	}
	r = c.run(t.Context(), mon(fmt.Sprintf("mysql://monitor:pw@127.0.0.1:%d?tls=skip-verify", port)))
	if r.Status != resUp || gotPassword.Load() != "pw" {
		t.Fatalf("full auth over TLS: %+v (server got %v)", r, gotPassword.Load())
	}
}
