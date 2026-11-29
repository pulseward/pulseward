// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"google.golang.org/protobuf/proto"
)

// grpcCall sends one unary gRPC request over cleartext HTTP/2 (as gRPC clients do) and returns
// the reply message and grpc-status.
func grpcCall(t *testing.T, base, path, key string, msg proto.Message, gz bool) ([]byte, string, string) {
	t.Helper()
	b, _ := proto.Marshal(msg)
	flag := byte(0)
	if gz {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		_, _ = w.Write(b)
		_ = w.Close()
		b, flag = buf.Bytes(), 1
	}
	frame := append([]byte{flag, 0, 0, 0, 0}, b...)
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(b)))
	req, _ := http.NewRequestWithContext(context.Background(), "POST", base+path, bytes.NewReader(frame))
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	req.Header.Set("Authorization", "Bearer "+key)
	if gz {
		req.Header.Set("Grpc-Encoding", "gzip")
	}
	tr := &http.Transport{Protocols: new(http.Protocols)}
	tr.Protocols.SetUnencryptedHTTP2(true)
	res, err := (&http.Client{Transport: tr, Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.ProtoMajor != 2 {
		t.Fatalf("not HTTP/2: %s", res.Proto)
	}
	return body, res.Trailer.Get("Grpc-Status"), res.Trailer.Get("Grpc-Message")
}

func TestGRPC(t *testing.T) {
	e := newEnv(t)
	p := e.project()
	key := e.key(p, "observe")
	srv := httptest.NewUnstartedServer(e.h)
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	defer srv.Close()
	base := srv.URL // the absolute gRPC paths, as clients call them

	reply, st, _ := grpcCall(t, base, grpcServices["/v1/logs"], key, logsOf("grpc-svc", "prod", logRecord(time.Now(), 9, "via grpc", nil)), true)
	if st != "0" || !bytes.Equal(reply, []byte{0, 0, 0, 0, 0}) {
		t.Fatalf("logs: status %q reply %x", st, reply)
	}
	_, st, _ = grpcCall(t, base, grpcServices["/v1/traces"], key, spansOfRes("grpc-svc", "prod", span(randID(16), nil, "GET /g", 2, time.Now(), time.Millisecond, false)), false)
	if st != "0" {
		t.Fatalf("traces: status %q", st)
	}
	if l := get[logPage](e, p, "/logs?q=via+grpc").Logs; len(l) != 1 || l[0].Service != "grpc-svc" {
		t.Errorf("stored %+v", l)
	}
	if tr := get[tracePage](e, p, "/traces?q=GET+/g").Traces; len(tr) != 1 {
		t.Errorf("traces %+v", tr)
	}
	// Partial success: an ancient record is rejected in the reply message.
	old := logsOf("grpc-svc", "prod", logRecord(time.Unix(1, 0), 9, "ancient", nil))
	if reply, st, _ = grpcCall(t, base, grpcServices["/v1/logs"], key, old, false); st != "0" || len(reply) <= 5 {
		t.Errorf("partial success: %q %x", st, reply)
	}
	// Rate limit: RESOURCE_EXHAUSTED with a pushback, which exporters retry.
	e.mod.limits = ratelimit.New(1)
	big := logsOf("grpc-svc", "prod")
	for range 20 {
		big.ResourceLogs[0].ScopeLogs[0].LogRecords = append(big.ResourceLogs[0].ScopeLogs[0].LogRecords, logRecord(time.Now(), 9, "flood", nil))
	}
	grpcCall(t, base, grpcServices["/v1/logs"], key, big, false)
	if _, st, msg := grpcCall(t, base, grpcServices["/v1/logs"], key, big, false); st != "8" || !strings.Contains(msg, "Rate") {
		t.Errorf("rate limit: %q %q", st, msg)
	}
	e.mod.limits = ratelimit.New(defaultRate)
	// A malformed message is INVALID_ARGUMENT.
	req, _ := http.NewRequest("POST", grpcServices["/v1/logs"], strings.NewReader("\x00\x00\x00\x00\x03\xff\xff\xff"))
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if got := rec.Result().Trailer.Get("Grpc-Status"); got != "3" {
		t.Errorf("malformed: status %q", got)
	}
}
