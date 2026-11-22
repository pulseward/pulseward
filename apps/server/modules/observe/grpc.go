package observe

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

// OTLP/gRPC (https://opentelemetry.io/docs/specs/otlp/#otlpgrpc) without a gRPC library: a unary
// call is an HTTP/2 POST to /<service>/Export with Content-Type application/grpc whose body is one
// length-prefixed message (1 byte compressed flag, 4 bytes big-endian length); the reply is one
// such message and the trailers grpc-status and grpc-message. The messages are the same protobuf
// as OTLP/HTTP, so export() serves both; only framing and status codes differ.
//
// The services are mounted at /ingest/observe/<service>/Export. gRPC clients cannot add a path
// prefix, so serving them directly needs the kernel proposal in AGENTS.md (IngestAt for absolute
// paths and cleartext HTTP/2 on the server); until then a reverse proxy with HTTP/2 (TLS or h2c to
// the backend) rewrites /opentelemetry.proto.collector.* to /ingest/observe/opentelemetry.proto.collector.*.

var grpcServices = map[string]string{
	"/v1/logs":    "/opentelemetry.proto.collector.logs.v1.LogsService/Export",
	"/v1/traces":  "/opentelemetry.proto.collector.trace.v1.TraceService/Export",
	"/v1/metrics": "/opentelemetry.proto.collector.metrics.v1.MetricsService/Export",
}

var (
	errGRPCFrame    = kernel.Errorf(http.StatusBadRequest, "bad_body", "Request is not one gRPC message.")
	errGRPCEncoding = kernel.Errorf(http.StatusUnsupportedMediaType, "unsupported_encoding", "Unsupported grpc-encoding (use gzip or identity).")
)

// readGRPC reads the single message of a unary gRPC request within the OTLP/HTTP size limits.
func readGRPC(r *http.Request, mem *charge) ([]byte, error) {
	raw, err := readBody(r, maxCompressedBody+5, mem)
	if err != nil {
		return nil, err
	}
	if len(raw) < 5 || int(binary.BigEndian.Uint32(raw[1:5])) != len(raw)-5 {
		return nil, errGRPCFrame
	}
	msg := raw[5:]
	switch raw[0] {
	case 0:
		if len(msg) > maxBody {
			return nil, errTooLarge
		}
		return msg, nil
	case 1:
	default:
		return nil, errGRPCFrame
	}
	if enc := strings.ToLower(r.Header.Get("Grpc-Encoding")); enc != "gzip" {
		return nil, errGRPCEncoding
	}
	gz, err := gzip.NewReader(bytes.NewReader(msg))
	if err != nil {
		return nil, errBadGzip
	}
	var rd io.Reader = &capped{r: gz, limit: maxBody}
	if mem != nil {
		rd = &charged{r: rd, c: mem}
	}
	out, err := io.ReadAll(rd)
	switch {
	case err == nil:
		return out, nil
	case errors.Is(err, errBusy), errors.Is(err, errProjectMem), errors.Is(err, errTooLarge):
		return nil, err
	}
	return nil, errBadGzip
}

// grpcReply answers a unary call: msg (nil on error) and the status trailers. HTTP status is
// always 200; the outcome is grpc-status (0 OK, 3 INVALID_ARGUMENT, 8 RESOURCE_EXHAUSTED, 14
// UNAVAILABLE: OTLP exporters retry 8 and 14).
func grpcReply(w http.ResponseWriter, msg []byte, code int32, text string) {
	h := w.Header()
	h.Set("Content-Type", "application/grpc")
	h.Set(http.TrailerPrefix+"Grpc-Status", strconv.Itoa(int(code)))
	if text != "" {
		h.Set(http.TrailerPrefix+"Grpc-Message", url.PathEscape(text)) // gRPC percent-encodes the message
	}
	w.WriteHeader(http.StatusOK)
	if code == 0 {
		var frame [5]byte
		binary.BigEndian.PutUint32(frame[1:], uint32(len(msg)))
		_, _ = w.Write(frame[:])
		_, _ = w.Write(msg)
	}
}
