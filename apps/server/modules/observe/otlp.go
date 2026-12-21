// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/golang/snappy"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// OTLP/HTTP ingestion (https://opentelemetry.io/docs/specs/otlp/#otlphttp). With the exporter
// endpoint https://<host>/ingest/observe the SDKs post to /v1/logs, /v1/traces and /v1/metrics.
// Bodies are binary protobuf (application/x-protobuf) or OTLP JSON (application/json: hex ids,
// int64 as strings, enums as ints), optionally gzip-compressed. gRPC is not served.
//
// The request messages are decoded as LogsData/TracesData/MetricsData: they are wire-identical to
// Export*ServiceRequest (field 1, repeated Resource*), and their packages do not pull in gRPC.
//
// A request is answered 200 only after its rows are committed. Overload answers 429 (project rate
// limit) or 503 (all writers busy, or the database failed) with Retry-After, which the SDKs honour with backoff.

const (
	maxCompressedBody = 8 << 20
	maxBody           = 8 << 20 // decompressed protobuf (SDK batches are ~0.1-1 MB)
	maxJSONBody       = 4 << 20 // decompressed JSON (it decodes to many times its size)
)

var (
	errTooLarge    = kernel.Errorf(http.StatusRequestEntityTooLarge, "too_large", "Request body too large.")
	errBadEncoding = kernel.Errorf(http.StatusUnsupportedMediaType, "unsupported_encoding", "Unsupported Content-Encoding (use gzip or none).")
	errBadType     = kernel.Errorf(http.StatusUnsupportedMediaType, "unsupported_media_type", "Use application/x-protobuf or application/json.")
)

type signal struct {
	path   string
	decode func(body []byte, isJSON bool, w window) (*batch, error)
	store  func(m *Module, r *http.Request, projectID string, b *batch) error
	// field number of partial_success.rejected_<items> is always 1; the name differs per signal.
	rejectedName string
	// other is set for the non-OTLP protocols (ingest_other.go): they decode and answer themselves.
	other *protocol
	kind  sigKind                        // row layout, for redaction (redact.go)
	msg   protoreflect.MessageDescriptor // OTLP: the request message, for decodeCost
}

// protocol is a non-OTLP ingestion format sharing export()'s admission, limits and storage.
type protocol struct {
	// isJSON picks the JSON body limit and memory factor for the request.
	isJSON func(r *http.Request) bool
	// decode turns the body into rows; take charges extra memory (decompressed bytes).
	decode func(r *http.Request, body []byte, w window, take func(int) error) (*batch, error)
	ok     func(w http.ResponseWriter, b *batch) error
}

func (m *Module) registerIngest(r *kernel.Router) {
	signals := []signal{
		{"/v1/logs", decodeAs(func() *logspb.LogsData { return &logspb.LogsData{} }, logRows), (*Module).storeLogs, "rejectedLogRecords", nil, sigLogs, (&logspb.LogsData{}).ProtoReflect().Descriptor()},
		{"/v1/traces", decodeAs(func() *tracepb.TracesData { return &tracepb.TracesData{} }, spanRows), (*Module).storeSpans, "rejectedSpans", nil, sigSpans, (&tracepb.TracesData{}).ProtoReflect().Descriptor()},
		{"/v1/metrics", decodeAs(func() *metricspb.MetricsData { return &metricspb.MetricsData{} }, metricRows), (*Module).storeMetrics, "rejectedDataPoints", nil, sigMetrics, (&metricspb.MetricsData{}).ProtoReflect().Descriptor()},
	}
	for _, s := range signals {
		h := func(w http.ResponseWriter, req *http.Request) error { return m.export(w, req, s) }
		r.Ingest("POST", s.path, h)
		r.IngestAt("POST", grpcServices[s.path], kernel.BearerKey, h) // gRPC metadata "authorization: Bearer <key>"
	}
}

func decodeAs[T proto.Message](newMsg func() T, rows func(T, window) *batch) func([]byte, bool, window) (*batch, error) {
	return func(body []byte, isJSON bool, w window) (*batch, error) {
		msg := newMsg()
		var err error
		if isJSON {
			err = unmarshalJSON(body, msg)
		} else {
			err = proto.Unmarshal(body, msg)
		}
		if err != nil {
			return nil, err
		}
		return rows(msg, w), nil
	}
}

// export handles one OTLP export request of signal s.
func (m *Module) export(w http.ResponseWriter, r *http.Request, s signal) error {
	var enc wire
	var err error
	if s.other != nil {
		enc = wireJSON // errors answer as JSON
	} else if enc, err = contentType(r); err != nil {
		return err
	}
	isJSON := enc == wireJSON
	if s.other != nil {
		isJSON = s.other.isJSON(r)
	}
	// Admission before the body is read: at most maxProjectInflight requests per project and
	// maxInflight overall, so neither memory nor slow senders of one tenant can starve others.
	proj := kernel.ProjectFrom(r.Context())
	if ok, wait := m.deps.Usage.Admit(proj.OrgID, "observe"); !ok {
		return status(w, enc, http.StatusTooManyRequests, "quota_exceeded: "+kernel.QuotaExceeded("logs, traces and metrics").Message, wait)
	}
	done, code := m.admit(proj.ID)
	if code != 0 {
		return status(w, enc, code, "Too many concurrent requests, retry later.", time.Second)
	}
	defer done()
	// A slow sender holds only its own project's slot, and only until the read deadline.
	if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(readTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return fmt.Errorf("set read deadline: %w", err)
	}
	// Memory: every byte read is charged (times the decode amplification) against the global
	// memBudget until the request is done; when the budget stays exhausted for memWait, 503.
	limit, factor := int64(maxBody), int64(protoFactor)
	if isJSON {
		limit, factor = maxJSONBody, jsonFactor
	}
	mem := m.charge(r.Context(), proj.ID, factor)
	defer mem.release()
	var body []byte
	if enc == wireGRPC {
		body, err = readGRPC(r, mem)
	} else {
		body, err = readBody(r, limit, mem)
	}
	if err == nil && s.other == nil {
		cost := jsonCost(body)
		if !isJSON {
			cost = decodeCost(s.msg, body, maxMessageDepth)
		}
		err = mem.cover(cost)
	}
	if errors.Is(err, errBusy) {
		return status(w, enc, http.StatusServiceUnavailable, "Server busy, retry later.", 2*time.Second)
	}
	if errors.Is(err, errProjectMem) {
		return status(w, enc, http.StatusTooManyRequests, "Too much data in flight for this project, retry later.", time.Second)
	}
	if err != nil {
		var ae *kernel.APIError
		if errors.As(err, &ae) {
			return status(w, enc, ae.Status, ae.Message, 0)
		}
		return err
	}
	var b *batch
	if s.other != nil {
		b, err = s.other.decode(r, body, m.window(time.Now()), mem.take)
		if errors.Is(err, errBusy) || errors.Is(err, errProjectMem) {
			return status(w, enc, http.StatusServiceUnavailable, "Server busy, retry later.", 2*time.Second)
		}
		var ae *kernel.APIError
		if errors.As(err, &ae) {
			return status(w, enc, ae.Status, ae.Message, 0)
		}
	} else {
		b, err = s.decode(body, isJSON, m.window(time.Now()))
	}
	if err != nil {
		return status(w, enc, http.StatusBadRequest, "Malformed OTLP payload: "+clean(err.Error(), 200), 0)
	}
	if len(b.rows) > 0 {
		red, err := m.redactorFor(r.Context(), proj.ID)
		if err != nil {
			return m.storeFailed(w, r, enc, proj.ID, err)
		}
		red.batch(s.kind, b)
		if ok, wait := m.limits.Allow(proj.ID, len(b.rows), time.Now()); !ok {
			return status(w, enc, http.StatusTooManyRequests, "Rate limit exceeded, retry later.", wait)
		}
		// Only fully read and decoded requests wait for one of the maxWriters database slots.
		release, ok := m.acquire(r.Context())
		if !ok {
			return status(w, enc, http.StatusServiceUnavailable, "Server busy, retry later.", 2*time.Second)
		}
		err = s.store(m, r, proj.ID, b)
		release()
		if err != nil {
			return m.storeFailed(w, r, enc, proj.ID, err)
		}
		// Usage: the uncompressed request body (Loki protobuf and remote write bodies are snappy blocks).
		size := len(body)
		if s.other != nil && !isJSON {
			if n, err := snappy.DecodedLen(body); err == nil {
				size = n
			}
		}
		m.deps.Usage.Record(proj.OrgID, proj.ID, "observe", [...]string{kernel.UnitLogs, kernel.UnitTraces, kernel.UnitMetrics}[s.kind], int64(size))
	}
	if s.other != nil {
		return s.other.ok(w, b)
	}
	return exportResponse(w, enc, s.rejectedName, b.rejected, b.reason)
}

// storeFailed answers a request whose rows were not stored: 503, which exporters retry (they drop
// the data on a 500), unless the database rejected the data or the statement itself (SQLSTATE
// classes 22, 23, 42 and 54), which a retry cannot fix.
func (m *Module) storeFailed(w http.ResponseWriter, r *http.Request, enc wire, project string, err error) error {
	if pe, ok := errors.AsType[*pgconn.PgError](err); (ok && slices.Contains([]string{"22", "23", "42", "54"}, pe.Code[:min(2, len(pe.Code))])) || r.Context().Err() != nil {
		return err
	}
	m.deps.Log.Error("observe store", "project", project, "err", err)
	return status(w, enc, http.StatusServiceUnavailable, "Could not store the data, retry later.", 2*time.Second)
}

// wire is the request's (and response's) encoding.
type wire int

const (
	wireProto wire = iota // OTLP/HTTP binary protobuf
	wireJSON              // OTLP/HTTP JSON
	wireGRPC              // OTLP/gRPC (grpc.go)
)

func contentType(r *http.Request) (wire, error) {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch mt {
	case "application/x-protobuf", "application/protobuf":
		return wireProto, nil
	case "application/json":
		return wireJSON, nil
	case "application/grpc", "application/grpc+proto":
		return wireGRPC, nil
	}
	return wireProto, errBadType
}

// capped fails with errTooLarge once more than limit bytes were read.
type capped struct {
	r           io.Reader
	read, limit int64
}

func (c *capped) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if c.read += int64(n); c.read > c.limit {
		return n, errTooLarge
	}
	return n, err
}

var errReadTimeout = kernel.Errorf(http.StatusRequestTimeout, "timeout", "Request body not received in time.")

var errBadGzip = kernel.Errorf(http.StatusBadRequest, "bad_body", "Request body is not valid gzip.")

// readBody reads the (optionally gzip-compressed) body within the size limits.
func readBody(r *http.Request, limit int64, mem *charge) ([]byte, error) {
	var rd io.Reader = &capped{r: r.Body, limit: maxCompressedBody}
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))) {
	case "", "identity":
		rd = &capped{r: r.Body, limit: limit}
	case "snappy": // Prometheus remote write; decoded by the protocol (ingest_other.go)
		rd = &capped{r: r.Body, limit: limit}
	case "gzip", "x-gzip":
		gz, err := gzip.NewReader(rd)
		if errors.Is(err, errTooLarge) {
			return nil, errTooLarge
		}
		if err != nil {
			return nil, errBadGzip
		}
		rd = &capped{r: gz, limit: limit}
	default:
		return nil, errBadEncoding
	}
	if mem != nil {
		rd = &charged{r: rd, c: mem}
	}
	b, err := io.ReadAll(rd)
	switch {
	case err == nil:
		return b, nil
	case errors.Is(err, errBusy), errors.Is(err, errProjectMem):
		return nil, err
	case errors.Is(err, errTooLarge):
		return nil, errTooLarge
	case errors.Is(err, os.ErrDeadlineExceeded):
		return nil, errReadTimeout
	case errors.Is(err, gzip.ErrHeader), errors.Is(err, gzip.ErrChecksum), errors.Is(err, io.ErrUnexpectedEOF):
		return nil, errBadGzip
	}
	return nil, fmt.Errorf("read body: %w", err)
}

// unmarshalJSON decodes OTLP JSON. It differs from protojson only in the ids: traceId, spanId
// and parentSpanId are hex, not base64, so they are rewritten before protojson sees them. Every
// JSON object key in OTLP is a field name (attribute keys are values), so the rewrite cannot hit data.
func unmarshalJSON(body []byte, msg proto.Message) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber() // keep int64 precision through the round trip
	var v any
	if err := dec.Decode(&v); err != nil {
		return err
	}
	if err := hexIDs(v); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(b, msg)
}

var idKeys = map[string]bool{"traceId": true, "spanId": true, "parentSpanId": true, "trace_id": true, "span_id": true, "parent_span_id": true}

func hexIDs(v any) error {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if s, ok := e.(string); ok && idKeys[k] {
				b, err := hex.DecodeString(s)
				if err != nil {
					return fmt.Errorf("%s is not hex", k)
				}
				x[k] = base64.StdEncoding.EncodeToString(b)
				continue
			}
			if err := hexIDs(e); err != nil {
				return err
			}
		}
	case []any:
		for _, e := range x {
			if err := hexIDs(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// exportResponse writes Export<Signal>ServiceResponse. Its only field is partial_success (1),
// whose fields are rejected_<items> (1, int64) and error_message (2): the same for every signal.
func exportResponse(w http.ResponseWriter, enc wire, rejectedName string, rejected int64, reason string) error {
	if enc == wireJSON {
		resp := map[string]any{}
		if rejected > 0 {
			resp["partialSuccess"] = map[string]any{rejectedName: strconv.FormatInt(rejected, 10), "errorMessage": reason}
		}
		kernel.WriteJSON(w, http.StatusOK, resp)
		return nil
	}
	var b []byte
	if rejected > 0 {
		var ps []byte
		ps = protowire.AppendTag(ps, 1, protowire.VarintType)
		ps = protowire.AppendVarint(ps, uint64(rejected))
		ps = protowire.AppendTag(ps, 2, protowire.BytesType)
		ps = protowire.AppendString(ps, reason)
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendBytes(b, ps)
	}
	if enc == wireGRPC {
		grpcReply(w, b, 0, "")
		return nil
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
	return nil
}

// status writes an OTLP error response: a google.rpc.Status (code 1, message 2) in the request's
// encoding, with Retry-After when retry > 0.
func status(w http.ResponseWriter, enc wire, httpStatus int, msg string, retry time.Duration) error {
	code := map[int]int32{400: 3, 408: 4, 413: 3, 415: 3, 429: 8, 503: 14}[httpStatus] // gRPC codes
	if enc == wireGRPC {
		if code == 0 {
			code = 13 // INTERNAL
		}
		if retry > 0 {
			// OTLP exporters honour RetryInfo; the pushback trailer is the plain-header equivalent.
			w.Header().Set("Trailer:Grpc-Retry-Pushback-Ms", strconv.FormatInt(retry.Milliseconds(), 10))
		}
		grpcReply(w, nil, code, msg)
		return nil
	}
	if retry > 0 {
		w.Header().Set("Retry-After", ratelimit.RetryAfter(retry))
	}
	if enc == wireJSON {
		kernel.WriteJSON(w, httpStatus, map[string]any{"code": code, "message": msg})
		return nil
	}
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(code))
	b = protowire.AppendTag(b, 2, protowire.BytesType)
	b = protowire.AppendString(b, msg)
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(httpStatus)
	_, _ = w.Write(b)
	return nil
}

func jsonText(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// Global memory budget of export requests being read, decoded and written. Each request charges
// the bytes it reads times an amplification factor (decoded messages, rows and JSON values),
// measured with TestAmplification as all bytes allocated while reading and decoding (garbage
// included, so an upper bound of what is live): protobuf about 15x, JSON about 29x. The largest
// single request (8 MB x 16 or 4 MB x 32) fits a project's quarter of the budget exactly.
const (
	memBudget        = 512 << 20
	projectMemBudget = memBudget / 4 // one project never holds more
	protoFactor      = 16
	jsonFactor       = 32
	memWait          = 2 * time.Second
)

var (
	errBusy       = errors.New("memory budget exhausted")
	errProjectMem = errors.New("project memory budget exhausted")
)

// Empty or tiny messages decode to hundreds of times their size (2 bytes become a struct and a
// row), far beyond the factors, so an OTLP body's messages are counted before it is decoded and
// charged at these rates where that exceeds what its bytes were charged (measured with
// TestDecodeCost). Ordinary bodies stay below: a log record of 150 bytes with four attributes
// costs about 13x its size in protobuf.
const (
	messageCost     = 640   // a record, span, data point, event, ... with its row
	attrCost        = 128   // a message of the common package: attributes and their values
	jsonObjectCost  = 512   // any JSON object
	maxMessageDepth = 10000 // protobuf's own limit: deeper bodies fail to decode
)

// decodeCost is the memory the messages of the protobuf body b of type md take once decoded.
func decodeCost(md protoreflect.MessageDescriptor, b []byte, depth int) int64 {
	var cost int64
	if depth == 0 {
		return 0
	}
	// A malformed body is reported by proto.Unmarshal.
	_ = fields(b, func(num protowire.Number, v []byte) {
		fd := md.Fields().ByNumber(num)
		if fd == nil || fd.Message() == nil {
			return
		}
		if fd.Message().ParentFile().Package() == "opentelemetry.proto.common.v1" {
			cost += attrCost
		} else {
			cost += messageCost
		}
		cost += decodeCost(fd.Message(), v, depth-1)
	})
	return cost
}

// jsonCost is decodeCost of a JSON body: its objects, counted outside strings.
func jsonCost(b []byte) int64 {
	var n int64
	quoted := false
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '"':
			quoted = !quoted
		case '{':
			if !quoted {
				n++
			}
		}
	}
	return n * jsonObjectCost
}

// charge is one request's share of the memory budget.
type charge struct {
	m       *Module
	project string
	ctx     context.Context
	cancel  context.CancelFunc
	factor  int64
	held    int64
}

func (m *Module) charge(ctx context.Context, project string, factor int64) *charge {
	ctx, cancel := context.WithCancel(ctx)
	return &charge{m: m, project: project, ctx: ctx, cancel: cancel, factor: factor}
}

// take charges n bytes read: errProjectMem when the project would hold more than
// projectMemBudget, errBusy when the global budget stays exhausted for memWait.
// The charge grows with the bytes that arrived, so a stalled sender holds only what it sent so
// far (at most projectMemBudget, for at most readTimeout).
// ponytail: a project with stalled senders keeps up to its quarter of the budget for readTimeout;
// add a minimum transfer rate if that ever starves anyone.
func (c *charge) take(n int) error {
	w := int64(n) * c.factor
	m := c.m
	m.mu.Lock()
	if m.projectMem[c.project]+w > projectMemBudget {
		m.mu.Unlock()
		return errProjectMem
	}
	m.projectMem[c.project] += w
	m.mu.Unlock()
	if !m.mem.TryAcquire(w) {
		ctx, cancel := context.WithTimeout(c.ctx, memWait)
		err := m.mem.Acquire(ctx, w)
		cancel()
		if err != nil {
			m.unchargeProject(c.project, w)
			return errBusy
		}
	}
	c.held += w
	return nil
}

// cover raises the charge to cost bytes in all. A cost above projectMemBudget can never fit:
// errTooLarge, which senders drop instead of retrying.
func (c *charge) cover(cost int64) error {
	if cost > projectMemBudget {
		return errTooLarge
	}
	if n := (cost - c.held) / c.factor; n > 0 {
		return c.take(int(n))
	}
	return nil
}

func (c *charge) release() {
	c.cancel()
	if c.held > 0 {
		c.m.mem.Release(c.held)
		c.m.unchargeProject(c.project, c.held)
		c.held = 0
	}
}

func (m *Module) unchargeProject(project string, w int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.projectMem[project] -= w; m.projectMem[project] <= 0 {
		delete(m.projectMem, project)
	}
}

// charged charges every byte read from r.
type charged struct {
	r io.Reader
	c *charge
}

func (c *charged) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	// The read crossing the size limit is not charged: an oversized body answers 413, which
	// senders drop, not 429 (it would hold the whole project budget and be retried forever).
	if n > 0 && !errors.Is(err, errTooLarge) {
		if cerr := c.c.take(n); cerr != nil {
			return n, cerr
		}
	}
	return n, err
}
