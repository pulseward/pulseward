// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6455 handshake
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/pulseward/pulseward/apps/server/internal/safehttp"
)

// ICMP ping, gRPC health, WebSocket upgrade and SMTP checks.

// ping sends Count ICMP echo requests over an unprivileged ICMP socket (Linux: allowed for the
// groups in net.ipv4.ping_group_range; no root, no CAP_NET_RAW). Down when no reply arrives,
// degraded on partial loss; the response time is the average round trip.
func (c *checker) ping(ctx context.Context, m monitor) result {
	cfg := m.Config
	// Resolve and guard the target like every other connection: a UDP "dial" sends nothing but
	// runs the address check on the resolved IP.
	probe, err := c.dialFor(cfg)(ctx, "udp", net.JoinHostPort(cfg.Host, "7"))
	if err != nil {
		return c.failed(ctx, m, err)
	}
	ip := probe.RemoteAddr().(*net.UDPAddr).IP
	_ = probe.Close()
	pc, err := listenICMP(ip.To4() == nil)
	if err != nil {
		return down("%v", err)
	}
	defer pc.Close()
	count := cmpInt(cfg.Count, 3)
	var rtts []time.Duration
	buf := make([]byte, 1500)
	for seq := 1; seq <= count && ctx.Err() == nil; seq++ {
		per := time.Now().Add(min(2*time.Second, time.Duration(m.Timeout)*time.Second/time.Duration(count)))
		if d, ok := ctx.Deadline(); ok && d.Before(per) {
			per = d
		}
		_ = pc.SetDeadline(per)
		sent := time.Now()
		if _, err := pc.WriteTo(echoRequest(ip.To4() == nil, seq), &net.UDPAddr{IP: ip}); err != nil {
			return down("Ping: %v", err)
		}
		for {
			n, _, err := pc.ReadFrom(buf)
			if err != nil {
				break // timed out: lost
			}
			if isEchoReply(buf[:n], ip.To4() == nil, seq) {
				rtts = append(rtts, time.Since(sent))
				break
			}
		}
	}
	if len(rtts) == 0 {
		return down("No reply from %s (%d packets lost)", ip, count)
	}
	var sum time.Duration
	for _, d := range rtts {
		sum += d
	}
	ms := int((sum / time.Duration(len(rtts))).Milliseconds())
	r := result{Status: resUp, Ms: &ms, Msg: fmt.Sprintf("%d of %d replies from %s", len(rtts), count, ip)}
	if len(rtts) < count {
		r.Status = resDegraded
		r.Msg = fmt.Sprintf("%d of %d packets lost (%s)", count-len(rtts), count, ip)
	}
	return r
}

// echoRequest builds an ICMP (v6: ICMPv6) echo request; the kernel sets the identifier of ping
// sockets (and the ICMPv6 checksum).
func echoRequest(v6 bool, seq int) []byte {
	b := make([]byte, 16)
	b[0] = 8
	if v6 {
		b[0] = 128
	}
	binary.BigEndian.PutUint16(b[6:], uint16(seq))
	copy(b[8:], "pulsewrd")
	if !v6 {
		binary.BigEndian.PutUint16(b[2:], icmpChecksum(b))
	}
	return b
}

func isEchoReply(b []byte, v6 bool, seq int) bool {
	want := byte(0)
	if v6 {
		want = 129
	}
	return len(b) >= 8 && b[0] == want && binary.BigEndian.Uint16(b[6:]) == uint16(seq)
}

func icmpChecksum(b []byte) uint16 {
	var s uint32
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		s += uint32(b[len(b)-1]) << 8
	}
	for s>>16 != 0 {
		s = s&0xffff + s>>16
	}
	return ^uint16(s)
}

// grpc calls grpc.health.v1.Health/Check over HTTP/2 (h2c without TLS) and expects SERVING.
// ponytail: hand-rolled unary call (one protobuf field each way) instead of google.golang.org/grpc.
func (c *checker) grpc(ctx context.Context, m monitor) result {
	cfg := m.Config
	scheme := "http"
	var p http.Protocols
	p.SetUnencryptedHTTP2(true)
	dial := c.dialFor(cfg)
	tr := &http.Transport{DisableKeepAlives: true, Proxy: nil, DialContext: func(_ context.Context, network, addr string) (net.Conn, error) {
		return dial(ctx, network, addr) // the check's own context: the transport's has no deadline
	}}
	if cfg.UseTLS {
		scheme = "https"
		tc, err := c.tlsConfig(cfg, cfg.Host)
		if err != nil {
			return down("%v", err)
		}
		tr.TLSClientConfig = tc
		p = http.Protocols{}
		p.SetHTTP2(true)
	}
	tr.Protocols = &p
	defer tr.CloseIdleConnections()
	var msg []byte
	if cfg.Service != "" {
		msg = protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), cfg.Service)
	}
	frame := append([]byte{0, 0, 0, 0, 0}, msg...)
	binary.BigEndian.PutUint32(frame[1:], uint32(len(msg)))
	u := fmt.Sprintf("%s://%s/grpc.health.v1.Health/Check", scheme, net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)))
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(frame))
	if err != nil {
		return down("Invalid request: %v", err)
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	req.Header.Set("User-Agent", "Pulseward-Uptime/1 grpc")
	start := time.Now()
	res, err := tr.RoundTrip(req)
	if err != nil {
		return c.failed(ctx, m, err)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 4096))
	_ = res.Body.Close()
	if err != nil {
		return c.failed(ctx, m, err)
	}
	ms := int(time.Since(start).Milliseconds())
	r := result{Status: resUp, Ms: &ms}
	if res.TLS != nil {
		r.TLS = c.connInfo(res.TLS, cfg.Host)
	}
	if res.StatusCode != http.StatusOK {
		r.Status, r.Msg = resDown, fmt.Sprintf("HTTP %d (not a gRPC server?)", res.StatusCode)
		return r
	}
	st := cmp(res.Trailer.Get("Grpc-Status"), res.Header.Get("Grpc-Status"))
	if st != "0" {
		gm := cmp(res.Trailer.Get("Grpc-Message"), res.Header.Get("Grpc-Message"))
		r.Status, r.Msg = resDown, cut(strings.TrimSpace(fmt.Sprintf("gRPC status %s %s", cmp(st, "missing"), gm)), 200)
		if st == "12" {
			r.Msg = "gRPC health service not implemented (status 12)"
		}
		return r
	}
	status := healthStatus(body)
	if status != 1 {
		r.Status, r.Msg = resDown, "Health: "+map[int]string{0: "UNKNOWN", 2: "NOT_SERVING", 3: "SERVICE_UNKNOWN", -1: "invalid response"}[status]
	}
	return r
}

// healthStatus reads HealthCheckResponse.status from one gRPC message frame; -1 = malformed.
func healthStatus(b []byte) int {
	if len(b) < 5 || b[0] != 0 || int(binary.BigEndian.Uint32(b[1:5])) > len(b)-5 {
		return -1
	}
	b = b[5 : 5+binary.BigEndian.Uint32(b[1:5])]
	status := 0 // proto3 default
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return -1
		}
		b = b[n:]
		if num == 1 && typ == protowire.VarintType {
			v, n := protowire.ConsumeVarint(b)
			if n < 0 {
				return -1
			}
			status, b = int(v), b[n:]
			continue
		}
		if n = protowire.ConsumeFieldValue(num, typ, b); n < 0 {
			return -1
		}
		b = b[n:]
	}
	return status
}

// websocket performs the RFC 6455 opening handshake and expects 101 Switching Protocols.
func (c *checker) websocket(ctx context.Context, m monitor) result {
	cfg := m.Config
	u := strings.Replace(strings.Replace(cfg.URL, "wss://", "https://", 1), "ws://", "http://", 1)
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return down("Invalid request: %v", err)
	}
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	k := base64.StdEncoding.EncodeToString(key)
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Sec-WebSocket-Key", k)
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("User-Agent", cmp(cfg.UserAgent, "Pulseward-Uptime/1"))
	for _, h := range cfg.Headers {
		v, err := c.sealer.Open(h.Value)
		if err != nil {
			return down("Cannot decrypt header %s (was PULSEWARD_SECRET_KEY changed?)", h.Name)
		}
		req.Header.Set(h.Name, v)
	}
	tc, err := c.tlsConfig(cfg, "")
	if err != nil {
		return down("%v", err)
	}
	client := safehttp.New(safehttp.Options{AllowPrivate: c.allowPrivate, Timeout: time.Duration(m.Timeout) * time.Second, TLS: tc, DisableKeepAlives: true, Lookup: lookupFor(cfg.IPFamily)})
	start := time.Now()
	res, err := client.Do(req)
	if err != nil {
		return c.failed(ctx, m, err)
	}
	_ = res.Body.Close()
	ms := int(time.Since(start).Milliseconds())
	r := result{Status: resUp, Ms: &ms}
	if res.TLS != nil {
		r.TLS = c.connInfo(res.TLS, req.URL.Hostname())
	}
	sum := sha1.Sum([]byte(k + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) //nolint:gosec // RFC 6455
	switch {
	case res.StatusCode != http.StatusSwitchingProtocols:
		r.Status, r.Msg = resDown, fmt.Sprintf("HTTP %d (expected 101 Switching Protocols)", res.StatusCode)
	case res.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]):
		r.Status, r.Msg = resDown, "Invalid Sec-WebSocket-Accept in the upgrade response"
	}
	return r
}

// smtp reads the greeting, says EHLO and (security starttls, the default) upgrades to TLS, or
// speaks TLS from the start (security tls, port 465).
func (c *checker) smtp(ctx context.Context, m monitor) result {
	cfg := m.Config
	conn, err := c.dialFor(cfg)(ctx, "tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)))
	if err != nil {
		return c.failed(ctx, m, err)
	}
	defer conn.Close()
	conn = &boundedConn{conn, lineMax}
	withDeadline(ctx, conn)
	security := cmp(cfg.Security, "starttls")
	tc, err := c.tlsConfig(cfg, cfg.Host)
	if err != nil {
		return down("%v", err)
	}
	r := result{Status: resUp}
	if security == "tls" {
		tconn := tls.Client(conn, tc)
		if err := tconn.HandshakeContext(ctx); err != nil {
			return c.failed(ctx, m, err)
		}
		st := tconn.ConnectionState()
		r.TLS = c.connInfo(&st, cfg.Host)
		conn = tconn
	}
	cl, err := smtp.NewClient(conn, cfg.Host) // reads the 220 greeting
	if err != nil {
		return c.smtpFailed(ctx, m, err)
	}
	defer cl.Close()
	if err := cl.Hello("pulseward-uptime.invalid"); err != nil {
		return c.smtpFailed(ctx, m, err)
	}
	if security == "starttls" {
		if ok, _ := cl.Extension("STARTTLS"); !ok {
			return down("The server does not offer STARTTLS")
		}
		if err := cl.StartTLS(tc); err != nil {
			return c.smtpFailed(ctx, m, err)
		}
		if st, ok := cl.TLSConnectionState(); ok {
			r.TLS = c.connInfo(&st, cfg.Host)
		}
	}
	_ = cl.Quit()
	return r
}

func (c *checker) smtpFailed(ctx context.Context, m monitor, err error) result {
	r := c.failed(ctx, m, err)
	if !strings.HasPrefix(r.Msg, "Certificate") && !strings.HasPrefix(r.Msg, "Timed out") {
		r.Msg = "SMTP: " + r.Msg
	}
	return r
}
