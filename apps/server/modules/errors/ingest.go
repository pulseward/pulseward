// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/andybalholm/brotli"

	"github.com/pulseward/pulseward/apps/server/internal/ratelimit"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Sentry protocol ingestion (https://develop.sentry.dev/sdk/data-model/envelopes/).
// The SDK builds the endpoint from the DSN https://<key>@host/ingest/errors/<projectId> as
// https://host/ingest/errors/api/<projectId>/envelope/. The key identifies the project; the
// projectId in the URL is ignored.

const (
	maxCompressedBody = 20 << 20
	maxBody           = 50 << 20 // decompressed
	maxDSNScan        = 64 << 10 // decompressed bytes read before auth, looking for the envelope header's dsn
	maxEventItem      = 2 << 20  // one event as sent, before it is cut to maxEventBytes (Sentry itself takes 1 MB)
	maxItems          = 2000     // per envelope; the SDKs send at most 1000 spans plus a few others
	maxItemHeader     = 16 << 10
)

var (
	errTooLarge    = kernel.Errorf(http.StatusRequestEntityTooLarge, "too_large", "Request body too large.")
	errBadEncoding = kernel.Errorf(http.StatusUnsupportedMediaType, "unsupported_encoding", "Unsupported Content-Encoding.")
	errBadBody     = kernel.Errorf(http.StatusBadRequest, "bad_body", "Request body could not be decompressed.")
	errBadEnvelope = kernel.Errorf(http.StatusBadRequest, "bad_envelope", "Malformed envelope.")
	errBadEvent    = kernel.Errorf(http.StatusBadRequest, "bad_event", "Event is not a JSON object.")
	errNoProject   = kernel.Errorf(http.StatusNotFound, "not_found", "Not found.")
	errRateLimited = kernel.Errorf(http.StatusTooManyRequests, "rate_limited", "Too many events, retry later.")

	limits = ratelimit.NewFunc(func() float64 { return float64(rate.Get()) })
)

// registerIngest mounts the Sentry protocol endpoints under /ingest/errors.
func (m *Module) registerIngest(r *kernel.Router) {
	for _, p := range []string{"/api/{projectId}/envelope", "/api/{projectId}/envelope/"} {
		r.IngestWith("POST", p, sentryKey, m.envelope)
	}
	for _, p := range []string{"/api/{projectId}/store", "/api/{projectId}/store/"} {
		r.IngestWith("POST", p, sentryKey, m.store)
	}
}

// sentryKey finds the DSN public key: X-Sentry-Auth (or Authorization: Sentry ...) header,
// sentry_key query parameter, or the envelope header's dsn (tunnel setups). For the last one it
// decompresses only the first line, at most maxDSNScan bytes, before the key is checked; the
// handler gets the decoded stream (that line, then the rest) and reads the remainder after auth.
func sentryKey(r *http.Request) string {
	for _, h := range []string{r.Header.Get("X-Sentry-Auth"), r.Header.Get("Authorization")} {
		if rest, ok := strings.CutPrefix(h, "Sentry "); ok {
			for part := range strings.SplitSeq(rest, ",") {
				if k, v, _ := strings.Cut(strings.TrimSpace(part), "="); k == "sentry_key" && v != "" {
					return v
				}
			}
		}
	}
	if k := r.URL.Query().Get("sentry_key"); k != "" {
		return k
	}
	if !strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/envelope") {
		return ""
	}
	dec, _, err := decoder(r)
	if err != nil {
		return ""
	}
	br := bufio.NewReaderSize(dec, maxDSNScan)
	line, err := br.ReadSlice('\n')
	if err != nil && err != io.EOF { // no newline within maxDSNScan (bufio.ErrBufferFull), or a broken stream
		return ""
	}
	line = bytes.Clone(line)
	r.Body = decodedBody{io.MultiReader(bytes.NewReader(line), br), r.Body}
	var hdr map[string]any
	if json.Unmarshal(line, &hdr) != nil {
		return ""
	}
	u, err := url.Parse(str(hdr["dsn"]))
	if err != nil || u.User == nil {
		return ""
	}
	return u.User.Username()
}

// decodedBody is a request body sentryKey already wrapped in its decoder.
type decodedBody struct {
	io.Reader
	io.Closer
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

// decoder returns the decompressing reader for the request body (compressed input capped at
// maxCompressedBody) and whether the body is compressed.
func decoder(r *http.Request) (io.Reader, bool, error) {
	if d, ok := r.Body.(decodedBody); ok {
		return d.Reader, true, nil
	}
	raw := &capped{r: r.Body, limit: maxCompressedBody}
	var dec io.Reader
	var err error
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))) {
	case "", "identity":
		return r.Body, false, nil
	case "gzip", "x-gzip":
		dec, err = gzip.NewReader(raw)
	case "br":
		dec = brotli.NewReader(raw)
	case "deflate":
		// HTTP deflate is zlib-wrapped, but some clients send raw deflate: tell them apart by the zlib header.
		// ponytail: a raw stream starting with a valid zlib header (about 1 in 500) is misread and gets 400.
		b := bufio.NewReader(raw)
		if h, _ := b.Peek(2); len(h) == 2 && h[0]&0x0f == 8 && (uint16(h[0])<<8|uint16(h[1]))%31 == 0 {
			dec, err = zlib.NewReader(b)
		} else {
			dec = flate.NewReader(b)
		}
	default:
		return nil, false, errBadEncoding
	}
	if errors.Is(err, errTooLarge) {
		return nil, true, errTooLarge
	}
	if err != nil {
		return nil, true, errBadBody
	}
	return dec, true, nil
}

// readBody reads and decompresses the request body within the size limits, charging mem (nil: no
// charge) for every byte.
func readBody(r *http.Request, limit int64, mem *charge) ([]byte, error) {
	dec, compressed, err := decoder(r)
	if err != nil {
		return nil, err
	}
	if mem != nil {
		dec = &charged{r: dec, c: mem}
	}
	b, err := readMax(dec, limit)
	switch {
	case err == nil:
		return b, nil
	case errors.Is(err, errBusy):
		return nil, errBusy
	case errors.Is(err, errProjectBusy):
		return nil, errProjectBusy
	case errors.Is(err, os.ErrDeadlineExceeded):
		return nil, errReadTimeout
	case errors.Is(err, errTooLarge):
		return nil, errTooLarge
	case compressed:
		return nil, errBadBody
	}
	return nil, err
}

// readMax reads all of rd, or fails with errTooLarge past limit bytes.
func readMax(rd io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(rd, limit+1))
	if int64(len(b)) > limit {
		return nil, errTooLarge
	}
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}
	return b, nil
}

type item struct {
	typ     string
	payload []byte
}

// parseEnvelope splits an envelope into its header and items. An item's payload is exactly
// `length` bytes if its header has one, else everything up to the next newline. More than maxItems
// items are refused before the rest is parsed.
func parseEnvelope(b []byte) (map[string]any, []item, error) {
	line, rest, _ := bytes.Cut(b, []byte("\n"))
	if len(line) > maxDSNScan {
		return nil, nil, errBadEnvelope
	}
	var hdr map[string]any
	if err := json.Unmarshal(line, &hdr); err != nil || hdr == nil {
		return nil, nil, errBadEnvelope
	}
	var items []item
	for {
		rest = bytes.TrimLeft(rest, "\r\n") // empty lines between and after items
		if len(rest) == 0 {
			return hdr, items, nil
		}
		if len(items) == maxItems {
			return nil, nil, errTooLarge
		}
		line, rest, _ = bytes.Cut(rest, []byte("\n"))
		if len(line) > maxItemHeader {
			return nil, nil, errBadEnvelope
		}
		var ih map[string]any
		if err := json.Unmarshal(line, &ih); err != nil || ih == nil {
			return nil, nil, errBadEnvelope
		}
		it := item{typ: str(ih["type"])}
		if it.typ == "" {
			return nil, nil, errBadEnvelope
		}
		if l, ok := ih["length"]; ok && l != nil {
			n, ok := l.(float64)
			if !ok || n < 0 || n != math.Trunc(n) || n > float64(len(rest)) {
				return nil, nil, errBadEnvelope
			}
			it.payload, rest = rest[:int(n)], rest[int(n):]
			if len(rest) > 0 && rest[0] != '\n' && rest[0] != '\r' {
				return nil, nil, errBadEnvelope
			}
		} else {
			it.payload, rest, _ = bytes.Cut(rest, []byte("\n"))
		}
		items = append(items, it)
	}
}

// droppedCategory maps envelope item types Errors drops (tracing, profiling, replays, logs: their
// data belongs to Observe; Crons check-ins go to Uptime, checkin.go) to Sentry's rate-limit data categories, which the
// envelope answer limits for droppedRetryAfter seconds. Sessions (counted, sessions.go),
// attachments and client reports stay unlimited: sessions show the key in use before the first error (kernel.KeyActivity).
var droppedCategory = map[string]string{
	"transaction": "transaction", "span": "span", "profile": "profile", "profile_chunk": "profile_chunk",
	"replay_event": "replay", "replay_recording": "replay", "replay_video": "replay", "log": "log_item",
}

const droppedRetryAfter = "3600"

func (m *Module) envelope(w http.ResponseWriter, r *http.Request) error {
	if !validProjectID(r) {
		return errNoProject
	}
	mem := m.charge(r.Context(), w, kernel.ProjectFrom(r.Context()).ID)
	defer mem.release()
	body, err := mem.readBody(r, maxBody)
	if err != nil {
		return err
	}
	hdr, items, err := parseEnvelope(body)
	if err != nil {
		return err
	}
	id := eventID(hdr["event_id"])
	shot, _ := screenshot(items)
	// Only a broken event item fails the envelope, and only while no event is stored; every other
	// item failure (feedback, also before the event) is logged and the item dropped.
	stored := false
	var dropped []string // rate-limit categories of dropped items
	for _, it := range items {
		if c := droppedCategory[it.typ]; c != "" && !slices.Contains(dropped, c) {
			dropped = append(dropped, c)
		}
		switch it.typ {
		case "user_report", "feedback", "check_in", "event", "session", "sessions":
		default:
			continue // transactions, attachments, client reports, ...: accepted and dropped
		}
		done, err := mem.decode(it.payload)
		if err == nil {
			switch it.typ {
			case "session", "sessions":
				countSessions(kernel.ProjectFrom(r.Context()).ID, it.payload, time.Now())
			case "check_in":
				err = m.checkIn(w, r, it.payload)
			case "event":
				var got string
				if got, err = m.ingestEvent(w, r, it.payload, str(hdr["event_id"])); err == nil {
					id, stored = got, true
				}
			default:
				err = m.envelopeFeedback(w, r, it, shot)
			}
			done()
		}
		if err != nil {
			if it.typ == "event" && !stored {
				return err
			}
			m.deps.Log.Warn("envelope item dropped", "project", kernel.ProjectFrom(r.Context()).ID, "item", it.typ, "err", err)
		}
	}
	if len(dropped) > 0 {
		// The SDK stops sending these for an hour instead of uploading replays and transactions we drop.
		limit := droppedRetryAfter + ":" + strings.Join(dropped, ";") + ":project"
		if prev := w.Header().Get("X-Sentry-Rate-Limits"); prev != "" {
			limit = prev + ", " + limit
		}
		w.Header().Set("X-Sentry-Rate-Limits", limit)
	}
	if id == "" {
		kernel.WriteJSON(w, http.StatusOK, map[string]any{})
		return nil
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]string{"id": id})
	return nil
}

// envelopeFeedback stores a user_report or feedback item, the latter with the envelope's screenshot.
func (m *Module) envelopeFeedback(w http.ResponseWriter, r *http.Request, it item, shot []byte) error {
	in, ok := userReport(it.payload)
	if it.typ == "feedback" {
		in, ok = feedbackEvent(it.payload)
		in.screenshot = shot // the widget's, only on feedback items
	}
	if !ok {
		return errBadEvent
	}
	return m.acceptFeedback(r, in)
}

// store is the legacy endpoint: the body is one event.
func (m *Module) store(w http.ResponseWriter, r *http.Request) error {
	if !validProjectID(r) {
		return errNoProject
	}
	mem := m.charge(r.Context(), w, kernel.ProjectFrom(r.Context()).ID)
	defer mem.release()
	body, err := mem.readBody(r, maxEventItem)
	if err != nil {
		return err
	}
	if _, err := mem.decode(body); err != nil { // held until the request is done
		return err
	}
	id, err := m.ingestEvent(w, r, body, "")
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]string{"id": id})
	return nil
}

func validProjectID(r *http.Request) bool {
	_, err := strconv.ParseUint(r.PathValue("projectId"), 10, 64)
	return err == nil
}

// ingestEvent rate-limits, normalizes, filters (filters.go), scrubs, groups and stores one event payload.
func (m *Module) ingestEvent(w http.ResponseWriter, r *http.Request, payload []byte, fallbackID string) (string, error) {
	proj := kernel.ProjectFrom(r.Context())
	now := time.Now().UTC()
	if ok, wait := limits.Allow(proj.ID, 1, now); !ok {
		secs := ratelimit.RetryAfter(wait)
		w.Header().Set("Retry-After", secs)
		w.Header().Set("X-Sentry-Rate-Limits", secs+"::organization")
		return "", errRateLimited
	}
	if ok, wait := m.deps.Usage.Admit(proj.OrgID, "errors"); !ok {
		// Sentry's own reason for a spent quota; the SDKs pause sending for Retry-After.
		secs := ratelimit.RetryAfter(wait)
		w.Header().Set("Retry-After", secs)
		w.Header().Set("X-Sentry-Rate-Limits", secs+"::organization:usage_exceeded")
		return "", kernel.QuotaExceeded("error event")
	}
	var raw map[string]any
	if err := json.Unmarshal(payload, &raw); err != nil || raw == nil {
		return "", errBadEvent
	}
	keepUserID(raw, payload)
	n := normalize(raw, fallbackID, now)
	meta := kernel.MetaFrom(r.Context())
	f, err := m.projectFilters(r.Context(), proj.ID)
	if err != nil {
		return "", err
	}
	if name := filterEvent(f, &n, raw, meta.IP, meta.UserAgent); name != "" {
		countFiltered(proj.ID, name, now)
		return n.EventID, nil // accepted like Sentry does, not stored
	}
	m.symbolicate(r.Context(), proj.ID, raw, &n)
	if note := unmappedNote(&n); note != "" {
		n.ProcessingNotes = append(n.ProcessingNotes, note)
	}
	g, err := m.projectGrouping(r.Context(), proj.ID)
	if err != nil {
		return "", err
	}
	// Before the project's privacy rules, so changing those never splits issues.
	if comps := g.components(&n); comps != nil {
		n.hash = hashComponents(comps)
	} else {
		n.hash = fingerprint(&n)
	}
	s, err := m.projectScrubber(r.Context(), proj.ID)
	if err != nil {
		return "", err
	}
	s.event(&n.Event)
	enrich(&n.Event, raw, meta.IP, meta.UserAgent, !s.hideIP)
	data, err := fit(&n.Event)
	if err != nil {
		return "", err
	}
	counted, err := m.save(r.Context(), proj.ID, &n, data)
	if err != nil {
		return "", err
	}
	if counted { // stored or sampled (issue hourly cap), not a duplicate
		m.deps.Usage.Record(proj.OrgID, proj.ID, "errors", kernel.UnitEvents, 1)
	}
	return n.EventID, nil
}
