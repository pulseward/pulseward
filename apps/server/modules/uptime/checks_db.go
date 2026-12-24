// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // MySQL's native password scramble
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Database checks: connect with the monitor's connection string (sealed), authenticate and run
// one read-only probe: Postgres "SELECT 1" in a read-only transaction, MySQL COM_PING, Redis PING.
// Nothing else is ever sent. Every connection goes through the guarded dialer.

var dbSchemes = map[string]struct {
	schemes []string
	port    int
}{
	"postgres": {[]string{"postgres", "postgresql"}, 5432},
	"mysql":    {[]string{"mysql", "mariadb"}, 3306},
	"redis":    {[]string{"redis", "rediss"}, 6379},
}

// parseConn validates a connection string of monitor type typ and returns its host and port.
func parseConn(typ, raw string) (*url.URL, string, int, error) {
	spec := dbSchemes[typ]
	u, err := url.Parse(raw)
	if err != nil || !slices.Contains(spec.schemes, u.Scheme) {
		return nil, "", 0, fmt.Errorf("must be a URL such as %s://user:password@host:%d/name", spec.schemes[0], spec.port)
	}
	host := u.Hostname()
	if host == "" || strings.Contains(u.Host, ",") {
		return nil, "", 0, errors.New("needs exactly one host (no Unix sockets or host lists)")
	}
	port := spec.port
	if p := u.Port(); p != "" {
		if port, err = strconv.Atoi(p); err != nil || port < 1 || port > 65535 {
			return nil, "", 0, errors.New("has an invalid port")
		}
	}
	for k := range u.Query() {
		if !(typ == "postgres" && k == "sslmode" || typ == "mysql" && k == "tls") {
			return nil, "", 0, fmt.Errorf("parameter %q is not supported", k)
		}
	}
	if t := u.Query().Get("tls"); t != "" && !slices.Contains([]string{"true", "skip-verify", "false"}, t) {
		return nil, "", 0, errors.New("tls must be true, skip-verify or false")
	}
	if m := u.Query().Get("sslmode"); m != "" && !slices.Contains([]string{"disable", "prefer", "require", "verify-ca", "verify-full"}, m) {
		return nil, "", 0, errors.New("sslmode must be disable, prefer, require, verify-ca or verify-full")
	}
	return u, host, port, nil
}

func (c *checker) openConn(m monitor) (*url.URL, string, error) {
	raw, err := c.sealer.Open(m.Config.ConnectionString)
	if err != nil {
		return nil, "", errors.New("cannot decrypt the connection string (was PULSEWARD_SECRET_KEY changed?)")
	}
	u, host, port, err := parseConn(m.Type, raw)
	if err != nil {
		return nil, "", fmt.Errorf("connection string %w", err)
	}
	return u, net.JoinHostPort(host, strconv.Itoa(port)), nil
}

func (c *checker) postgres(ctx context.Context, m monitor) result {
	u, addr, err := c.openConn(m)
	if err != nil {
		return down("%v", err)
	}
	pass, _ := u.User.Password()
	clean := url.URL{Scheme: "postgres", User: url.User(u.User.Username()), Host: addr, Path: u.Path,
		RawQuery: url.Values{"sslmode": {cmp(u.Query().Get("sslmode"), "prefer")}}.Encode()}
	cfg, err := pgx.ParseConfig(clean.String())
	if err != nil {
		return down("Connection string: %v", err)
	}
	cfg.MaxProtocolMessageBodyLen = 64 << 10 // pgx allocates what the server announces, by default up to 1 GiB
	cfg.Password = pass                      // never a password from ~/.pgpass of the server
	cfg.DialFunc = c.dialFor(m.Config)
	cfg.LookupFunc = func(_ context.Context, host string) ([]string, error) { return []string{host}, nil } // the guarded dialer resolves
	cfg.RuntimeParams = map[string]string{"application_name": "pulseward-uptime", "default_transaction_read_only": "on"}
	if c.roots != nil && cfg.TLSConfig != nil {
		cfg.TLSConfig.RootCAs = c.roots
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return c.dbFailed(ctx, m, "Postgres", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var one int
	if err := conn.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil {
		return c.dbFailed(ctx, m, "Postgres", err)
	}
	return result{Status: resUp, Msg: "Postgres " + conn.PgConn().ParameterStatus("server_version")}
}

func (c *checker) dbFailed(ctx context.Context, m monitor, what string, err error) result {
	r := c.failed(ctx, m, err)
	if !strings.HasPrefix(r.Msg, "Destination") && !strings.HasPrefix(r.Msg, "Timed out") && !strings.HasPrefix(r.Msg, "DNS") {
		r.Msg = what + ": " + strings.TrimPrefix(r.Msg, "failed to connect to ")
	}
	return r
}

func (c *checker) redis(ctx context.Context, m monitor) result {
	u, addr, err := c.openConn(m)
	if err != nil {
		return down("%v", err)
	}
	conn, err := c.dialFor(m.Config)(ctx, "tcp", addr)
	if err != nil {
		return c.failed(ctx, m, err)
	}
	defer conn.Close()
	conn = &boundedConn{conn, lineMax}
	withDeadline(ctx, conn)
	if u.Scheme == "rediss" {
		tc, err := c.tlsConfig(m.Config, u.Hostname())
		if err != nil {
			return down("%v", err)
		}
		t := tls.Client(conn, tc)
		if err := t.HandshakeContext(ctx); err != nil {
			return c.failed(ctx, m, err)
		}
		conn = t
	}
	rd := bufio.NewReader(conn)
	cmd := func(args ...string) (string, error) {
		var b strings.Builder
		fmt.Fprintf(&b, "*%d\r\n", len(args))
		for _, a := range args {
			fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
		}
		if _, err := io.WriteString(conn, b.String()); err != nil {
			return "", err
		}
		line, err := rd.ReadString('\n')
		if err != nil {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	if pass, ok := u.User.Password(); ok {
		args := []string{"AUTH", pass}
		if user := u.User.Username(); user != "" && user != "default" {
			args = []string{"AUTH", user, pass}
		}
		reply, err := cmd(args...)
		if err != nil {
			return c.dbFailed(ctx, m, "Redis", err)
		}
		if reply != "+OK" {
			return down("Redis: %s", cut(strings.TrimPrefix(reply, "-"), 200))
		}
	}
	reply, err := cmd("PING")
	if err != nil {
		return c.dbFailed(ctx, m, "Redis", err)
	}
	if reply != "+PONG" {
		return down("Redis: %s", cut(strings.TrimPrefix(reply, "-"), 200))
	}
	return result{Status: resUp}
}

// mysql speaks just enough of the MySQL client protocol: the server greeting, TLS (?tls=true or
// skip-verify), authentication (mysql_native_password, caching_sha2_password) and COM_PING.
// caching_sha2 full authentication sends the password only over TLS, or RSA-encrypted when the
// monitor allows insecure authentication. Without a user name the greeting alone counts.
func (c *checker) mysql(ctx context.Context, m monitor) result {
	u, addr, err := c.openConn(m)
	if err != nil {
		return down("%v", err)
	}
	conn, err := c.dialFor(m.Config)(ctx, "tcp", addr)
	if err != nil {
		return c.failed(ctx, m, err)
	}
	defer conn.Close()
	withDeadline(ctx, conn)
	mc := &mysqlConn{rw: bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn)), conn: conn, insecureAuth: m.Config.AllowInsecureAuth}
	if t := u.Query().Get("tls"); t == "true" || t == "skip-verify" {
		cfg := m.Config
		cfg.IgnoreTLS = t == "skip-verify"
		if mc.tls, err = c.tlsConfig(cfg, u.Hostname()); err != nil {
			return down("%v", err)
		}
	}
	version, err := mc.login(u.User.Username(), passwordOf(u), strings.TrimPrefix(u.Path, "/"))
	if err != nil {
		return c.dbFailed(ctx, m, "MySQL", err)
	}
	return result{Status: resUp, Msg: "MySQL " + version}
}

func passwordOf(u *url.URL) string {
	p, _ := u.User.Password()
	return p
}

type mysqlConn struct {
	rw           *bufio.ReadWriter
	seq          byte
	conn         net.Conn
	tls          *tls.Config // nil = plaintext
	secure       bool        // the connection is TLS
	insecureAuth bool
}

func (c *mysqlConn) read() ([]byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(c.rw, h[:]); err != nil {
		return nil, err
	}
	n := int(h[0]) | int(h[1])<<8 | int(h[2])<<16
	if n > 1<<16 {
		return nil, errors.New("packet too large")
	}
	c.seq = h[3] + 1
	b := make([]byte, n)
	_, err := io.ReadFull(c.rw, b)
	return b, err
}

func (c *mysqlConn) write(b []byte) error {
	h := []byte{byte(len(b)), byte(len(b) >> 8), byte(len(b) >> 16), c.seq}
	c.seq++
	if _, err := c.rw.Write(append(h, b...)); err != nil {
		return err
	}
	return c.rw.Flush()
}

func mysqlErr(b []byte) error {
	if len(b) > 9 && b[3] == '#' {
		return errors.New(string(b[9:])) // 0xff, code(2), '#', state(5), message
	}
	if len(b) > 3 {
		return errors.New(string(b[3:]))
	}
	return errors.New("server error")
}

func (c *mysqlConn) login(user, pass, db string) (string, error) {
	g, err := c.read()
	if err != nil {
		return "", err
	}
	if len(g) > 0 && g[0] == 0xff {
		return "", mysqlErr(g)
	}
	if len(g) < 1 || g[0] != 10 {
		return "", errors.New("not a MySQL server (unexpected greeting)")
	}
	i := bytes.IndexByte(g[1:], 0)
	if i < 0 || len(g) < 1+i+1+4+8+1+2+1+2+2+1+10 {
		return "", errors.New("malformed greeting")
	}
	version := string(g[1 : 1+i])
	p := 1 + i + 1 + 4
	nonce := append([]byte{}, g[p:p+8]...)
	p += 8 + 1 + 2 + 1 + 2 + 2 + 1 + 10
	if j := bytes.IndexByte(g[p:], 0); j >= 0 {
		nonce = append(nonce, g[p:p+j]...)
		p += j + 1
	}
	plugin := "mysql_native_password"
	if j := bytes.IndexByte(g[p:], 0); j > 0 {
		plugin = string(g[p : p+j])
	}
	const (
		longPassword  = 1
		connectWithDB = 8
		protocol41    = 0x200
		clientSSL     = 0x800
		secureConn    = 0x8000
		pluginAuth    = 0x80000
	)
	serverCaps := uint32(binary.LittleEndian.Uint16(g[1+i+1+4+8+1:]))
	caps := uint32(longPassword | protocol41 | secureConn | pluginAuth)
	if db != "" {
		caps |= connectWithDB
	}
	if c.tls != nil {
		if serverCaps&clientSSL == 0 {
			return "", errors.New("the server does not support TLS")
		}
		req := binary.LittleEndian.AppendUint32(nil, caps|clientSSL)
		req = binary.LittleEndian.AppendUint32(req, 1<<24)
		req = append(append(req, 45), make([]byte, 23)...)
		if err := c.write(req); err != nil {
			return "", err
		}
		t := tls.Client(c.conn, c.tls)
		if err := t.Handshake(); err != nil {
			return "", fmt.Errorf("TLS: %w", err)
		}
		c.rw, c.secure, caps = bufio.NewReadWriter(bufio.NewReader(t), bufio.NewWriter(t)), true, caps|clientSSL
	}
	if user == "" {
		return version, nil // reachable and speaking MySQL
	}
	auth := mysqlScramble(plugin, pass, nonce)
	resp := binary.LittleEndian.AppendUint32(nil, caps)
	resp = binary.LittleEndian.AppendUint32(resp, 1<<24)
	resp = append(resp, 45) // utf8mb4
	resp = append(resp, make([]byte, 23)...)
	resp = append(append(resp, user...), 0)
	resp = append(append(resp, byte(len(auth))), auth...)
	if db != "" {
		resp = append(append(resp, db...), 0)
	}
	resp = append(append(resp, plugin...), 0)
	if err := c.write(resp); err != nil {
		return "", err
	}
	for range 4 {
		b, err := c.read()
		if err != nil {
			return "", err
		}
		switch {
		case len(b) == 0:
			return "", errors.New("empty response")
		case b[0] == 0x00:
			return version, c.ping()
		case b[0] == 0xff:
			return "", mysqlErr(b)
		case b[0] == 0xfe: // auth switch: plugin name, new nonce
			j := bytes.IndexByte(b[1:], 0)
			if j < 0 {
				return "", errors.New("malformed auth switch")
			}
			plugin, nonce = string(b[1:1+j]), bytes.TrimRight(b[2+j:], "\x00")
			if err := c.write(mysqlScramble(plugin, pass, nonce)); err != nil {
				return "", err
			}
		case b[0] == 0x01 && len(b) > 1 && b[1] == 3: // caching_sha2 fast auth succeeded; OK follows
		case b[0] == 0x01 && len(b) > 1 && b[1] == 4 && c.secure: // full authentication over TLS: the password itself
			if err := c.write(append([]byte(pass), 0)); err != nil {
				return "", err
			}
		case b[0] == 0x01 && len(b) > 1 && b[1] == 4 && !c.insecureAuth:
			return "", errors.New("the server wants full authentication (caching_sha2_password): use TLS (?tls=true) or allow insecure authentication")
		case b[0] == 0x01 && len(b) > 1 && b[1] == 4: // full authentication, opted in: ask for the RSA key
			if err := c.write([]byte{2}); err != nil {
				return "", err
			}
			k, err := c.read()
			if err != nil {
				return "", err
			}
			enc, err := rsaPassword(bytes.TrimPrefix(k, []byte{1}), pass, nonce)
			if err != nil {
				return "", err
			}
			if err := c.write(enc); err != nil {
				return "", err
			}
		default:
			return "", fmt.Errorf("unexpected authentication packet 0x%02x", b[0])
		}
	}
	return "", errors.New("authentication did not finish")
}

func (c *mysqlConn) ping() error {
	c.seq = 0
	if err := c.write([]byte{0x0e}); err != nil {
		return err
	}
	b, err := c.read()
	if err != nil {
		return err
	}
	if len(b) == 0 || b[0] != 0x00 {
		return mysqlErr(b)
	}
	return nil
}

func mysqlScramble(plugin, pass string, nonce []byte) []byte {
	if pass == "" {
		return nil
	}
	if len(nonce) > 20 {
		nonce = nonce[:20]
	}
	if plugin == "caching_sha2_password" {
		h1 := sha256.Sum256([]byte(pass))
		h2 := sha256.Sum256(h1[:])
		h3 := sha256.Sum256(append(h2[:], nonce...))
		for i := range h1 {
			h1[i] ^= h3[i]
		}
		return h1[:]
	}
	h1 := sha1.Sum([]byte(pass)) //nolint:gosec // protocol
	h2 := sha1.Sum(h1[:])        //nolint:gosec // protocol
	h3 := sha1.Sum(append(append([]byte{}, nonce...), h2[:]...))
	for i := range h1 {
		h1[i] ^= h3[i]
	}
	return h1[:]
}

func rsaPassword(pemKey []byte, pass string, nonce []byte) ([]byte, error) {
	block, _ := pem.Decode(pemKey)
	if block == nil {
		return nil, errors.New("server sent no RSA public key")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("server RSA key: %w", err)
	}
	key, ok := pub.(*rsa.PublicKey)
	if !ok || len(nonce) == 0 {
		return nil, errors.New("server RSA key is not usable")
	}
	plain := append([]byte(pass), 0)
	for i := range plain {
		plain[i] ^= nonce[i%len(nonce)]
	}
	return rsa.EncryptOAEP(sha1.New(), rand.Reader, key, plain, nil) //nolint:gosec // MySQL uses OAEP with SHA-1
}
