// SPDX-License-Identifier: AGPL-3.0-only

package mail

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/internal/dbtest"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

func TestBuildPlain(t *testing.T) {
	from, _ := mail.ParseAddress(`"Pülseward Alerts" <alerts@example.com>`)
	raw := build(from, kernel.Mail{To: []string{"a@example.com", "b@example.com"}, Subject: "Größe\r\nBcc: x@evil.example", Text: "Hello\nworld ✓"},
		time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC))
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	h := msg.Header
	dec := new(mime.WordDecoder)
	subj, _ := dec.DecodeHeader(h.Get("Subject"))
	if subj != "Größe Bcc: x@evil.example" || h.Get("Bcc") != "" {
		t.Errorf("subject %q, bcc %q", subj, h.Get("Bcc"))
	}
	if f, _ := h.AddressList("From"); len(f) != 1 || f[0].Name != "Pülseward Alerts" || !strings.HasPrefix(h.Get("From"), "=?utf-8?") {
		t.Errorf("from %q", h.Get("From"))
	}
	if to, _ := h.AddressList("To"); len(to) != 2 {
		t.Errorf("to %q", h.Get("To"))
	}
	if d, err := h.Date(); err != nil || !d.Equal(time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("date %q", h.Get("Date"))
	}
	if id := h.Get("Message-ID"); !strings.HasPrefix(id, "<") || !strings.HasSuffix(id, "@example.com>") {
		t.Errorf("message-id %q", id)
	}
	if h.Get("Content-Type") != "text/plain; charset=utf-8" || h.Get("Content-Transfer-Encoding") != "quoted-printable" {
		t.Errorf("content headers %v", h)
	}
	body, _ := io.ReadAll(quotedprintable.NewReader(msg.Body))
	if string(body) != "Hello\r\nworld ✓" {
		t.Errorf("body %q", body)
	}
	if strings.Contains(string(raw), "\n") && strings.Count(string(raw), "\n") != strings.Count(string(raw), "\r\n") {
		t.Error("bare LF in message")
	}
}

func TestBuildAlternative(t *testing.T) {
	from, _ := mail.ParseAddress("alerts@example.com")
	raw := build(from, kernel.Mail{To: []string{"a@example.com"}, Subject: "Hi", Text: "plain", HTML: "<p>html</p>"}, time.Now())
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	typ, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if typ != "multipart/alternative" {
		t.Fatalf("type %q", typ)
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	var got []string
	for {
		p, err := mr.NextPart() // decodes quoted-printable
		if err != nil {
			break
		}
		b, _ := io.ReadAll(p)
		got = append(got, p.Header.Get("Content-Type")+"|"+string(b))
	}
	if len(got) != 2 || got[0] != "text/plain; charset=utf-8|plain" || got[1] != "text/html; charset=utf-8|<p>html</p>" {
		t.Errorf("parts %q", got)
	}
}

func TestValidate(t *testing.T) {
	ok := kernel.Mail{To: []string{"a@example.com"}, Subject: "s", Text: "t"}
	var c Config
	if err := c.validate(ok); err != nil {
		t.Error(err)
	}
	for _, to := range []string{"", "Name <a@example.com>", "a@example.com\r\nBcc: b@example.com", "nope"} {
		bad := ok
		bad.To = []string{to}
		if c.validate(bad) == nil {
			t.Errorf("%q accepted", to)
		}
	}
	for u, want := range map[string]bool{
		"https://pw.example.com/api/v1/uptime/unsubscribe/abc": true,
		"http://localhost:8080/u/abc":                          false, // http only with an http base URL
		"/u/abc":                                               false,
		"https://pw.example.com/u/a>b":                         false,
		"https://pw.example.com/u/a\r\nBcc: x@example.com":     false,
		"https://pw.example.com/u/a,b":                         false,
		"mailto:x@example.com":                                 false,
		"https://user:pw@pw.example.com/u":                     false,
	} {
		m := ok
		m.Unsubscribe = u
		if got := c.validate(m) == nil; got != want {
			t.Errorf("unsubscribe %q: valid %v, want %v", u, got, want)
		}
	}
	c.httpBase = true
	if err := c.validate(kernel.Mail{To: ok.To, Subject: "s", Text: "t", Unsubscribe: "http://localhost:8080/u/abc"}); err != nil {
		t.Errorf("http unsubscribe with http base: %v", err)
	}
}

func TestBuildUnsubscribe(t *testing.T) {
	from, _ := mail.ParseAddress("alerts@example.com")
	raw := build(from, kernel.Mail{To: []string{"a@example.com"}, Subject: "Hi", Text: "t", Unsubscribe: "https://pw.example.com/u/abc"}, time.Now())
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Header.Get("List-Unsubscribe") != "<https://pw.example.com/u/abc>" || msg.Header.Get("List-Unsubscribe-Post") != "List-Unsubscribe=One-Click" {
		t.Errorf("headers %v", msg.Header)
	}
	raw = build(from, kernel.Mail{To: []string{"a@example.com"}, Subject: "Hi", Text: "t"}, time.Now())
	if strings.Contains(string(raw), "List-Unsubscribe") {
		t.Error("List-Unsubscribe without a URL")
	}
}

func TestLoadConfig(t *testing.T) {
	t.Setenv("PULSEWARD_SECRET_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("PULSEWARD_BASE_URL", "https://pw.example.com")
	set := func(kv map[string]string) {
		for _, k := range []string{"HOST", "PORT", "USERNAME", "PASSWORD", "FROM", "TLS"} {
			t.Setenv("PULSEWARD_SMTP_"+k, kv[k])
		}
	}
	set(nil)
	if c, err := LoadConfig(); err != nil || c.Host != "" {
		t.Fatalf("disabled: %v %v", c, err)
	}
	set(map[string]string{"HOST": "smtp.resend.com", "PORT": "465", "USERNAME": "resend", "PASSWORD": "re_x", "FROM": "Pulseward <pw@example.com>"})
	c, err := LoadConfig()
	if err != nil || c.TLS != "tls" || c.helo != "pw.example.com" || c.From.Name != "Pulseward" {
		t.Fatalf("resend: %+v %v", c, err)
	}
	set(map[string]string{"HOST": "smtp-relay.brevo.com", "USERNAME": "u", "PASSWORD": "p", "FROM": "pw@example.com"})
	if c, err := LoadConfig(); err != nil || c.TLS != "starttls" || c.Port != 587 {
		t.Fatalf("brevo: %+v %v", c, err)
	}
	for name, kv := range map[string]map[string]string{
		"no from":       {"HOST": "smtp.example.com"},
		"bad port":      {"HOST": "smtp.example.com", "FROM": "a@example.com", "PORT": "x"},
		"bad tls":       {"HOST": "smtp.example.com", "FROM": "a@example.com", "TLS": "ssl"},
		"half auth":     {"HOST": "smtp.example.com", "FROM": "a@example.com", "USERNAME": "u"},
		"clear auth":    {"HOST": "smtp.example.com", "FROM": "a@example.com", "USERNAME": "u", "PASSWORD": "p", "TLS": "none"},
		"loopback none": {"HOST": "localhost", "FROM": "a@example.com", "USERNAME": "u", "PASSWORD": "p", "TLS": "none"},
	} {
		set(kv)
		_, err := LoadConfig()
		if (err == nil) != (name == "loopback none") {
			t.Errorf("%s: %v", name, err)
		}
	}
	set(map[string]string{"HOST": "smtp.example.com", "FROM": "a@example.com"})
	t.Setenv("PULSEWARD_BASE_URL", "")
	if _, err := LoadConfig(); err == nil {
		t.Error("missing base URL accepted")
	}
}

// fakeSMTP is a minimal SMTP server: EHLO, STARTTLS (when cert is set), AUTH PLAIN, MAIL, RCPT
// (addresses containing "reject" get 550), DATA, QUIT.
type fakeSMTP struct {
	ln       net.Listener
	cert     *tls.Certificate
	implicit bool // TLS from the first byte (port 465 style)
	user     string
	pass     string
	mu       sync.Mutex
	msgs     []string
	rcpts    []string
	authed   bool
	tlsSeen  bool
}

func newFakeSMTP(t *testing.T, f *fakeSMTP) (*fakeSMTP, Config) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	f.ln = ln
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	from, _ := mail.ParseAddress("Pulseward <pw@example.com>")
	port := ln.Addr().(*net.TCPAddr).Port
	cfg := Config{Host: "127.0.0.1", Port: port, From: from, TLS: "none", helo: "pw.example.com", key: make([]byte, 32)}
	if f.cert != nil {
		pool := x509.NewCertPool()
		leaf, _ := x509.ParseCertificate(f.cert.Certificate[0])
		pool.AddCert(leaf)
		cfg.tlsConfig = &tls.Config{ServerName: "127.0.0.1", RootCAs: pool, MinVersion: tls.VersionTLS12}
		cfg.TLS = "starttls"
		if f.implicit {
			cfg.TLS = "tls"
		}
	}
	cfg.Username, cfg.Password = f.user, f.pass
	return f, cfg
}

func (f *fakeSMTP) serve(c net.Conn) {
	defer c.Close()
	if f.implicit {
		tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{*f.cert}})
		if tc.Handshake() != nil {
			return
		}
		c = tc
		f.mu.Lock()
		f.tlsSeen = true
		f.mu.Unlock()
	}
	r, w := bufio.NewReader(c), c
	say := func(s string) { _, _ = io.WriteString(w, s+"\r\n") }
	say("220 fake ESMTP")
	isTLS := f.implicit
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		switch cmd {
		case "EHLO":
			say("250-fake")
			if f.cert != nil && !isTLS {
				say("250-STARTTLS")
			}
			if f.user != "" {
				say("250-AUTH PLAIN")
			}
			say("250 OK")
		case "STARTTLS":
			say("220 go ahead")
			tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{*f.cert}})
			if tc.Handshake() != nil {
				return
			}
			c, r, w, isTLS = tc, bufio.NewReader(tc), tc, true
			f.mu.Lock()
			f.tlsSeen = true
			f.mu.Unlock()
		case "AUTH":
			parts := strings.Fields(line)
			b, _ := base64.StdEncoding.DecodeString(parts[len(parts)-1])
			if string(b) == "\x00"+f.user+"\x00"+f.pass {
				f.mu.Lock()
				f.authed = true
				f.mu.Unlock()
				say("235 ok")
			} else {
				say("535 5.7.8 bad credentials for someone@example.com")
			}
		case "MAIL", "RSET":
			say("250 ok")
		case "RCPT":
			if strings.Contains(line, "reject") {
				say("550 5.1.1 <" + line + "> unknown")
				continue
			}
			f.mu.Lock()
			f.rcpts = append(f.rcpts, line)
			f.mu.Unlock()
			say("250 ok")
		case "DATA":
			say("354 go")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			f.mu.Lock()
			f.msgs = append(f.msgs, b.String())
			f.mu.Unlock()
			say("250 queued")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("502 unknown")
		}
	}
}

func selfSigned(t *testing.T) *tls.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

var testMail = kernel.Mail{To: []string{"ops@example.com"}, Subject: "Test", Text: "hello", Tag: "test"}

func TestDeliverStartTLS(t *testing.T) {
	f, cfg := newFakeSMTP(t, &fakeSMTP{cert: selfSigned(t), user: "resend", pass: "re_secret"})
	m := New(kernel.Deps{}, cfg)
	if err := m.SendNow(context.Background(), testMail); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.tlsSeen || !f.authed || len(f.msgs) != 1 || !strings.Contains(f.msgs[0], "Subject: Test") || len(f.rcpts) != 1 {
		t.Fatalf("tls %v auth %v msgs %q rcpts %q", f.tlsSeen, f.authed, f.msgs, f.rcpts)
	}
}

func TestDeliverImplicitTLS(t *testing.T) {
	f, cfg := newFakeSMTP(t, &fakeSMTP{cert: selfSigned(t), implicit: true, user: "u", pass: "p"})
	if err := New(kernel.Deps{}, cfg).SendNow(context.Background(), testMail); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.tlsSeen || !f.authed || len(f.msgs) != 1 {
		t.Fatalf("tls %v auth %v msgs %d", f.tlsSeen, f.authed, len(f.msgs))
	}
}

func TestDeliverNone(t *testing.T) {
	// No TLS: allowed with a password only on loopback (the fake listens on 127.0.0.1).
	f, cfg := newFakeSMTP(t, &fakeSMTP{user: "u", pass: "p"})
	if err := New(kernel.Deps{}, cfg).SendNow(context.Background(), testMail); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	n := len(f.msgs)
	f.mu.Unlock()
	if n != 1 {
		t.Fatalf("msgs %d", n)
	}
}

func TestDeliverErrors(t *testing.T) {
	ctx := context.Background()
	isPermanent := func(err error) bool {
		var p interface{ Permanent() bool }
		return err != nil && errors.As(err, &p) && p.Permanent()
	}
	// Wrong password: 535, permanent, and the reply text (with an address) is not in the error.
	_, cfg := newFakeSMTP(t, &fakeSMTP{cert: selfSigned(t), user: "u", pass: "p"})
	cfg.Password = "wrong"
	err := New(kernel.Deps{}, cfg).SendNow(ctx, testMail)
	if !isPermanent(err) || err.Error() != "SMTP authentication rejected (535)" {
		t.Errorf("auth: %v", err)
	}
	// Rejected recipient: 550 without the address.
	_, cfg = newFakeSMTP(t, &fakeSMTP{})
	err = New(kernel.Deps{}, cfg).SendNow(ctx, kernel.Mail{To: []string{"reject@example.com"}, Subject: "s", Text: "t"})
	if !isPermanent(err) || strings.Contains(err.Error(), "example.com") {
		t.Errorf("rcpt: %v", err)
	}
	// STARTTLS required but not offered.
	_, cfg = newFakeSMTP(t, &fakeSMTP{})
	cfg.TLS = "starttls"
	if err := New(kernel.Deps{}, cfg).SendNow(ctx, testMail); !isPermanent(err) {
		t.Errorf("no starttls: %v", err)
	}
	// Untrusted certificate.
	_, cfg = newFakeSMTP(t, &fakeSMTP{cert: selfSigned(t)})
	cfg.tlsConfig = &tls.Config{ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12}
	if err := New(kernel.Deps{}, cfg).SendNow(ctx, testMail); !isPermanent(err) {
		t.Errorf("untrusted cert: %v", err)
	}
	// Nobody listening: temporary, and the text names no host or IP (admins see it).
	_, cfg = newFakeSMTP(t, &fakeSMTP{})
	cfg.Port = 1
	if err := New(kernel.Deps{}, cfg).SendNow(ctx, testMail); err == nil || isPermanent(err) || err.Error() != "SMTP connection failed" {
		t.Errorf("refused: %v", err)
	}
	// TLS failure: coarse class, no certificate details.
	_, cfg = newFakeSMTP(t, &fakeSMTP{})
	cfg.TLS = "tls"
	if err := New(kernel.Deps{}, cfg).SendNow(ctx, testMail); err == nil || err.Error() != "SMTP TLS handshake failed" {
		t.Errorf("tls: %v", err)
	}
	// Disabled.
	if err := New(kernel.Deps{}, Config{}).SendNow(ctx, testMail); !isPermanent(err) {
		t.Errorf("disabled: %v", err)
	}
	if err := New(kernel.Deps{}, Config{}).Send(ctx, testMail); err != nil {
		t.Errorf("disabled send: %v", err)
	}
}

// freshPool returns a pool on the test database with a newly migrated mail schema.
func freshPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	pool, err := db.Open(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool, "mail_reset", fstest.MapFS{}); err != nil { // creates schema_migrations
		t.Fatal(err)
	}
	for _, q := range []string{`DROP SCHEMA IF EXISTS mail CASCADE`, `DELETE FROM public.schema_migrations WHERE scope = 'mail'`} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Migrate(ctx, pool, "mail", New(kernel.Deps{}, Config{}).Migrations()); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestOutbox(t *testing.T) {
	ctx := context.Background()
	pool := freshPool(t)
	f, cfg := newFakeSMTP(t, &fakeSMTP{})
	m := New(kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler)}, cfg)
	if err := m.Send(ctx, kernel.Mail{To: []string{"x"}, Subject: "s", Text: "t"}); err == nil {
		t.Error("invalid recipient enqueued")
	}
	if err := m.Send(ctx, kernel.Mail{To: []string{"ops@example.com"}, Subject: "Reset", Text: "https://pw.example.com/reset-password/SECRET", Tag: "auth.password_reset"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Send(ctx, kernel.Mail{To: []string{"reject@example.com"}, Subject: "s", Text: "t", Tag: "test"}); err != nil {
		t.Fatal(err)
	}
	var stored []byte
	if err := pool.QueryRow(ctx, `SELECT payload FROM mail.outbox WHERE tag = 'auth.password_reset'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stored), "SECRET") || strings.Contains(string(stored), "ops@") {
		t.Fatal("payload not sealed")
	}
	if err := m.deliverDue(ctx); err != nil {
		t.Fatal(err)
	}
	rows, _ := pool.Query(ctx, `SELECT tag, status, attempts, payload IS NULL, last_error FROM mail.outbox ORDER BY tag`)
	defer rows.Close()
	var got []string
	for rows.Next() {
		var tag, status, lastErr string
		var attempts int
		var wiped bool
		if err := rows.Scan(&tag, &status, &attempts, &wiped, &lastErr); err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.Join([]string{tag, status, map[bool]string{true: "wiped", false: "kept"}[wiped], lastErr}, "|"))
	}
	want := []string{"auth.password_reset|sent|wiped|", "test|failed|wiped|SMTP recipient rejected (550)"}
	if strings.Join(got, ";") != strings.Join(want, ";") {
		t.Errorf("outbox %q, want %q", got, want)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.msgs) != 1 || !strings.Contains(f.msgs[0], "SECRET") {
		t.Errorf("delivered %q", f.msgs)
	}
}

// TestSendEach: one message per recipient, each with only its own To; a rejected address fails
// alone.
func TestSendEach(t *testing.T) {
	f, cfg := newFakeSMTP(t, &fakeSMTP{})
	errs := New(kernel.Deps{}, cfg).SendEach(context.Background(),
		kernel.Mail{To: []string{"a@example.com", "reject@example.com", "b@example.com"}, Subject: "s", Text: "t"})
	if len(errs) != 3 || errs[0] != nil || errs[1] == nil || errs[1].Error() != "SMTP recipient rejected (550)" || errs[2] != nil {
		t.Fatalf("errs %v", errs)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.msgs) != 2 || !strings.Contains(f.msgs[0], "To: <a@example.com>\r\n") || strings.Contains(f.msgs[0], "<b@example.com>") ||
		!strings.Contains(f.msgs[1], "To: <b@example.com>\r\n") {
		t.Errorf("msgs %q", f.msgs)
	}
	// Connection failure: every recipient gets it.
	cfg.Port = 1
	errs = New(kernel.Deps{}, cfg).SendEach(context.Background(), kernel.Mail{To: []string{"a@example.com", "b@example.com"}, Subject: "s", Text: "t"})
	if errs[0] == nil || errs[1] == nil {
		t.Errorf("refused: %v", errs)
	}
}

func TestLeaseOutlastsOneSend(t *testing.T) {
	if lease <= dialTimeout+sessionTimeout {
		t.Errorf("lease %v must exceed one SMTP conversation (%v)", lease, dialTimeout+sessionTimeout)
	}
}

func TestBackoff(t *testing.T) {
	if backoff(1) != time.Minute || backoff(4) != 64*time.Minute {
		t.Error(backoff(1), backoff(4))
	}
}

// TestSettings: the admin page's SMTP settings are validated, stored with a sealed password that
// never follows a host change, picked up by other instances (Reload), and locked by the environment.
// The sender is stored as text and parsed again: every name must survive that.
func TestFromString(t *testing.T) {
	for _, a := range []mail.Address{{Address: "a@example.com"}, {Name: "Pulseward", Address: "a@example.com"}, {Name: "Acme, Inc.", Address: "a@example.com"},
		{Name: "Ops (prod)", Address: "a@example.com"}, {Name: `a "b" \ c`, Address: "a@example.com"}, {Name: "Jörg: Büro", Address: "a@example.com"}} {
		got, err := mail.ParseAddress(fromString(&a))
		if err != nil || *got != a {
			t.Errorf("%q -> %q: %v %v", a.Name, fromString(&a), got, err)
		}
	}
	if s := fromString(&mail.Address{Name: "Jörg Büro", Address: "a@example.com"}); s != "Jörg Büro <a@example.com>" {
		t.Errorf("plain name: %s", s)
	}
}

func TestSettings(t *testing.T) {
	ctx := context.Background()
	pool := freshPool(t)
	deps := kernel.Deps{Pool: pool, Log: slog.New(slog.DiscardHandler)}
	base := Config{helo: "pw.example.com", key: make([]byte, 32)}
	m := New(deps, base)
	if m.Enabled() {
		t.Fatal("enabled without settings")
	}
	var apiErr *kernel.APIError
	if _, err := m.Save(ctx, SettingsInput{Host: "smtp.example.com:587", From: "nope", Username: "u"}); !errors.As(err, &apiErr) ||
		apiErr.Fields["host"] == "" || apiErr.Fields["from"] == "" || apiErr.Fields["password"] == "" {
		t.Fatalf("invalid input: %v", err)
	}
	s, err := m.Save(ctx, SettingsInput{Host: "smtp.example.com", Port: 465, Username: "u", Password: "SECRET", From: "Pulseward <pw@example.com>"})
	if err != nil || !s.Enabled || s.TLS != "tls" || !s.HasPassword || s.From != "Pulseward <pw@example.com>" {
		t.Fatalf("save: %+v %v", s, err)
	}
	var stored []byte
	pool.QueryRow(ctx, `SELECT password FROM mail.settings`).Scan(&stored)
	if len(stored) == 0 || strings.Contains(string(stored), "SECRET") {
		t.Fatal("password not sealed")
	}
	other := New(deps, base) // another instance
	if err := other.Reload(ctx); err != nil || other.cfg().Password != "SECRET" || other.cfg().Port != 465 {
		t.Fatalf("reload: %+v %v", other.cfg(), err)
	}
	// Same server and login: the stored password stays. Another server: it must be entered again.
	if _, err := m.Save(ctx, SettingsInput{Host: "smtp.example.com", Port: 465, Username: "u", From: "pw@example.com"}); err != nil || m.cfg().Password != "SECRET" {
		t.Fatalf("keep password: %v", err)
	}
	if _, err := m.Save(ctx, SettingsInput{Host: "evil.example.com", Username: "u", From: "pw@example.com"}); !errors.As(err, &apiErr) || apiErr.Fields["password"] == "" {
		t.Fatalf("password followed the host: %v", err)
	}
	if _, err := m.Save(ctx, SettingsInput{Host: "smtp.example.com", Username: "u", Password: "p", From: "pw@example.com", TLS: "none"}); !errors.As(err, &apiErr) || apiErr.Fields["tls"] == "" {
		t.Fatalf("clear-text password accepted: %v", err)
	}
	if s, err := m.Save(ctx, SettingsInput{}); err != nil || s.Enabled || m.Enabled() {
		t.Fatalf("switch off: %+v %v", s, err)
	}
	if err := other.Reload(ctx); err != nil || other.Enabled() {
		t.Fatalf("reload after off: %v", err)
	}
	envCfg := base
	envCfg.Host, envCfg.Port, envCfg.From, envCfg.TLS = "smtp.env.example.com", 587, &mail.Address{Address: "pw@example.com"}, "starttls"
	locked := New(deps, envCfg)
	if _, err := locked.Save(ctx, SettingsInput{Host: "x.example.com", From: "pw@example.com"}); !errors.Is(err, errEnvManaged) {
		t.Fatalf("env not locked: %v", err)
	}
	if s := locked.Settings(); !s.Env || s.Host != "smtp.env.example.com" {
		t.Fatalf("env settings: %+v", s)
	}
}
