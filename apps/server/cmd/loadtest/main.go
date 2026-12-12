// SPDX-License-Identifier: AGPL-3.0-only

// Command loadtest drives the ingest endpoints of a running Pulseward and prints throughput and
// latency per concurrency step, to find where it stops scaling.
//
//	loadtest -url http://localhost:8080 -mode logs -key <observe ingest key> -workers 1,4,16,64
//
// Modes: logs, spans (OTLP protobuf, key from an Observe ingest key), errors (Sentry envelopes,
// key from an Errors DSN), errors-storm (the same, but one stack and message: a bug firing in a loop).
// Closed loop: each worker sends the next request when the last one is answered, so the numbers
// are what the server sustains, not what a fixed arrival rate would see.
//
// Raise PULSEWARD_ERRORS_RATE_LIMIT and PULSEWARD_OBSERVE_RATE_LIMIT (per project) and the usage
// quotas on the target first, otherwise the test measures the limiter (429).
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

var releases int

func main() {
	base := flag.String("url", "http://localhost:8080", "Pulseward base URL")
	mode := flag.String("mode", "logs", "logs, spans, errors, errors-storm")
	key := flag.String("key", os.Getenv("LOADTEST_KEY"), "project ingest key (or LOADTEST_KEY)")
	steps := flag.String("workers", "1,4,16,64", "concurrency steps, comma separated")
	dur := flag.Duration("duration", 15*time.Second, "time per step")
	batch := flag.Int("batch", 100, "records per OTLP request (logs, spans); errors send one event per request")
	flag.IntVar(&releases, "releases", 0, "errors: number of distinct releases (0 = one fixed release, like a deployment of one version)")
	flag.Parse()
	if *key == "" {
		fatal("missing -key")
	}

	var send func(c *http.Client) (int, error)
	switch *mode {
	case "logs":
		send = otlp(*base+"/ingest/observe/v1/logs", *key, func() proto.Message { return logsReq(*batch) }, *batch)
	case "spans":
		send = otlp(*base+"/ingest/observe/v1/traces", *key, func() proto.Message { return spansReq(*batch) }, *batch)
	case "errors":
		send = sentry(*base, *key, false)
	case "errors-storm":
		send = sentry(*base, *key, true)
	default:
		fatal("unknown -mode " + *mode)
	}
	per := *batch
	if strings.HasPrefix(*mode, "errors") {
		per = 1
	}

	fmt.Printf("%-8s %10s %10s %8s %8s %8s %8s  %s\n", "workers", "req/s", "events/s", "p50", "p95", "p99", "max", "status")
	for _, s := range strings.Split(*steps, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || n < 1 {
			fatal("bad -workers " + s)
		}
		run(n, *dur, per, send)
	}
}

// run holds n workers busy for d and prints one result row.
func run(n int, d time.Duration, per int, send func(*http.Client) (int, error)) {
	var (
		mu        sync.Mutex
		lat       []time.Duration
		status    = map[string]int{}
		okReqs    atomic.Int64
		deadline  = time.Now().Add(d)
		wg        sync.WaitGroup
		transport = &http.Transport{MaxIdleConnsPerHost: n, MaxConnsPerHost: n}
	)
	for range n {
		wg.Go(func() {
			c := &http.Client{Transport: transport, Timeout: 30 * time.Second}
			var l []time.Duration
			st := map[string]int{}
			for time.Now().Before(deadline) {
				t := time.Now()
				code, err := send(c)
				el := time.Since(t)
				switch {
				case err != nil:
					st["err"]++
				case code == 200:
					okReqs.Add(1)
					l = append(l, el)
					st["200"]++
				default:
					st[strconv.Itoa(code)]++
				}
			}
			mu.Lock()
			lat = append(lat, l...)
			for k, v := range st {
				status[k] += v
			}
			mu.Unlock()
		})
	}
	wg.Wait()
	transport.CloseIdleConnections()

	slices.Sort(lat)
	q := func(p float64) time.Duration {
		if len(lat) == 0 {
			return 0
		}
		return lat[min(int(p*float64(len(lat))), len(lat)-1)]
	}
	rps := float64(okReqs.Load()) / d.Seconds()
	var codes []string
	for k, v := range status {
		codes = append(codes, fmt.Sprintf("%s:%d", k, v))
	}
	slices.Sort(codes)
	fmt.Printf("%-8d %10.0f %10.0f %8s %8s %8s %8s  %s\n", n, rps, rps*float64(per),
		round(q(.5)), round(q(.95)), round(q(.99)), round(q(1)), strings.Join(codes, " "))
}

func round(d time.Duration) string { return d.Round(100 * time.Microsecond).String() }

func otlp(url, key string, build func() proto.Message, _ int) func(*http.Client) (int, error) {
	return func(c *http.Client) (int, error) {
		body, err := proto.Marshal(build())
		if err != nil {
			return 0, err
		}
		return post(c, url, body, map[string]string{
			"Authorization": "Bearer " + key,
			"Content-Type":  "application/x-protobuf",
		})
	}
}

func post(c *http.Client, url string, body []byte, h map[string]string) (int, error) {
	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	for k, v := range h {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		if _, seen := firstBody.LoadOrStore(resp.StatusCode, true); !seen {
			fmt.Fprintf(os.Stderr, "first %d: %q\n", resp.StatusCode, b)
		}
	}
	return resp.StatusCode, nil
}

var firstBody sync.Map // status -> true, so each non-200 body is shown once

func rid(n int) []byte { b := make([]byte, n); _, _ = rand.Read(b); return b }

func str(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func res() *resourcepb.Resource {
	return &resourcepb.Resource{Attributes: []*commonpb.KeyValue{str("service.name", "loadtest"), str("deployment.environment", "loadtest")}}
}

func logsReq(n int) *logspb.LogsData {
	now := uint64(time.Now().UnixNano())
	recs := make([]*logspb.LogRecord, n)
	for i := range recs {
		recs[i] = &logspb.LogRecord{
			TimeUnixNano: now, SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_INFO, SeverityText: "INFO",
			Body:       &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "handled request " + hex.EncodeToString(rid(8))}},
			Attributes: []*commonpb.KeyValue{str("http.method", "GET"), str("http.route", "/api/items/{id}"), str("user.id", hex.EncodeToString(rid(4)))},
			TraceId:    rid(16), SpanId: rid(8),
		}
	}
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: res(), ScopeLogs: []*logspb.ScopeLogs{{LogRecords: recs}},
	}}}
}

func spansReq(n int) *tracepb.TracesData {
	now := uint64(time.Now().UnixNano())
	spans := make([]*tracepb.Span, n)
	for i := range spans {
		spans[i] = &tracepb.Span{
			TraceId: rid(16), SpanId: rid(8), Name: "GET /api/items/{id}", Kind: tracepb.Span_SPAN_KIND_SERVER,
			StartTimeUnixNano: now - 20e6, EndTimeUnixNano: now,
			Attributes: []*commonpb.KeyValue{str("http.method", "GET"), str("http.route", "/api/items/{id}")},
		}
	}
	return &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: res(), ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
	}}}
}

// sentry sends one event per envelope. storm: every event has the same message and stack, so it
// lands in one issue; otherwise message and stack vary in 1000 ways (1000 issues).
func sentry(base, key string, storm bool) func(*http.Client) (int, error) {
	url := base + "/ingest/errors/api/1/envelope/"
	var n atomic.Int64
	return func(c *http.Client) (int, error) {
		msg, fn := "Cannot read properties of undefined (reading 'id')", "saveProfile"
		if !storm { // issues are grouped by stack: vary the function too
			k := n.Add(1) % 1000
			msg, fn = fmt.Sprintf("Order %d failed validation", k), fmt.Sprintf("handler%d", k)
		}
		ev := fmt.Sprintf(`{"event_id":"%s","timestamp":%d,"platform":"javascript","level":"error","environment":"loadtest",`+
			`"release":%q,"exception":{"values":[{"type":"TypeError","value":%q,"stacktrace":{"frames":[`+
			`{"filename":"app.js","function":%q,"in_app":true,"lineno":12,"colno":1877}]}}]},`+
			`"user":{"id":"%d"},"tags":{"feature":"profile"}}`,
			hex.EncodeToString(rid(16)), time.Now().Unix(), release(n.Add(1)), msg, fn, n.Add(1)%5000)
		body := fmt.Sprintf("{\"event_id\":\"x\"}\n{\"type\":\"event\",\"length\":%d}\n%s\n", len(ev), ev)
		return post(c, url, []byte(body), map[string]string{
			"X-Sentry-Auth": "Sentry sentry_version=7, sentry_key=" + key,
			"Content-Type":  "application/x-sentry-envelope",
		})
	}
}

func release(i int64) string {
	if releases == 0 {
		return "loadtest@1"
	}
	return fmt.Sprintf("loadtest@%d", i%int64(releases))
}

func fatal(msg string) {
	fmt.Fprintln(os.Stderr, "loadtest:", msg)
	os.Exit(2)
}
