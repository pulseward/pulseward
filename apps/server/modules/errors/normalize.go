// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Normalization turns a decoded Sentry event payload (https://develop.sentry.dev/sdk/data-model/event-payloads/)
// into an Event. SDKs and versions disagree on shapes (objects vs. pair lists, float vs. string
// timestamps), so every field is read defensively: a field of the wrong type is skipped, never fatal.

const (
	maxDepth       = 10 // nesting kept in free-form data (extra, contexts, vars, ...)
	keepFirstFrame = 10 // frames kept from the start (outermost calls) when a stack is cut
	maxFutureSkew  = time.Minute
	filtered       = "[Filtered]"
)

// normalized is an Event plus what grouping needs but the Event does not store.
type normalized struct {
	Event
	template string // logentry.message before formatting, for grouping
	hash     []byte // fingerprint, set before scrubbing
}

func normalize(raw map[string]any, fallbackID string, now time.Time) normalized {
	ev := Event{ReceivedAt: now}
	ev.EventID = eventID(raw["event_id"])
	if ev.EventID == "" {
		ev.EventID = eventID(fallbackID)
	}
	if ev.EventID == "" {
		ev.EventID = newEventID()
	}
	ev.Timestamp = timestamp(raw["timestamp"], now)
	if ev.Timestamp.IsZero() {
		ev.Timestamp = now
	}
	ev.Level = level(raw["level"])
	ev.Platform = str(raw["platform"])
	ev.Logger = str(raw["logger"])
	ev.Transaction = str(raw["transaction"])
	ev.ServerName = str(raw["server_name"])
	ev.Release = cutRunes(str(raw["release"]), maxNameRunes)
	ev.Dist = str(raw["dist"])
	ev.Environment = cutRunes(str(raw["environment"]), maxNameRunes)
	if ev.Environment == "" {
		ev.Environment = "production"
	}

	var n normalized
	ev.Message, n.template = message(raw)
	ev.Exceptions = exceptions(raw["exception"])
	ev.Threads = threads(raw["threads"])
	if st := stacktrace(raw["stacktrace"]); st != nil {
		ev.Threads = append(ev.Threads, Thread{Current: true, Stacktrace: st})
	}
	ev.Breadcrumbs = breadcrumbs(raw["breadcrumbs"], ev.Timestamp)
	ev.Request = request(raw["request"])
	ev.User = obj(raw["user"])
	ev.Tags = pairs(raw["tags"], true)
	ev.Contexts = obj(raw["contexts"])
	if tr, ok := ev.Contexts["trace"].(map[string]any); ok && eventID(tr["trace_id"]) == "" {
		delete(tr, "trace_id") // indexed (events_trace_idx): a long one fails the insert
	}
	ev.Extra = obj(raw["extra"])
	if sdk, ok := raw["sdk"].(map[string]any); ok {
		ev.SDK = &SDK{Name: str(sdk["name"]), Version: str(sdk["version"])}
	}
	if fp, ok := raw["fingerprint"].([]any); ok {
		for _, v := range fp {
			if s := prim(v); s != "" {
				ev.Fingerprint = append(ev.Fingerprint, s)
			}
		}
	}
	if mods, ok := raw["modules"].(map[string]any); ok && len(mods) > 0 {
		ev.Modules = map[string]string{}
		for k, v := range mods {
			ev.Modules[clip(k)] = prim(v)
		}
	}
	n.Event = ev
	return n
}

func newEventID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

// eventID returns v as 32 lowercase hex characters (dashes of a UUID removed), or "".
func eventID(v any) string {
	s := strings.ToLower(strings.ReplaceAll(str(v), "-", ""))
	if len(s) != 32 {
		return ""
	}
	if _, err := hex.DecodeString(s); err != nil {
		return ""
	}
	return s
}

// timestamp reads an RFC 3339 string (a missing zone means UTC) or float Unix seconds. Zero if
// absent or unreadable; clamped to now if more than a minute in the future.
func timestamp(v any, now time.Time) time.Time {
	var t time.Time
	switch x := v.(type) {
	case float64:
		if x > 0 && x < 1e11 {
			sec, frac := math.Modf(x)
			t = time.Unix(int64(sec), int64(frac*1e9))
		}
	case string:
		var err error
		if t, err = time.Parse(time.RFC3339Nano, x); err != nil {
			t, _ = time.Parse("2006-01-02T15:04:05.999999999", x)
		}
	}
	if t.IsZero() {
		return t
	}
	if t.After(now.Add(maxFutureSkew)) {
		return now
	}
	return t.UTC()
}

func level(v any) string {
	switch l := strings.ToLower(str(v)); l {
	case "fatal", "error", "warning", "info", "debug":
		return l
	case "warn":
		return "warning"
	case "critical":
		return "fatal"
	default:
		return "error"
	}
}

// message returns the display message and the unformatted template.
// `logentry` (or `message` as an object) is {formatted, message, params}; `message` may also be a plain string.
func message(raw map[string]any) (msg, template string) {
	for _, k := range []string{"logentry", "message"} {
		switch m := raw[k].(type) {
		case map[string]any:
			msg, template = str(m["formatted"]), str(m["message"])
			if msg == "" {
				msg = template
			}
		case string:
			msg = clip(m)
		}
		if msg != "" {
			return msg, template
		}
	}
	return "", ""
}

func exceptions(v any) []Exception {
	arr := values(v)
	if len(arr) > maxExceptions {
		arr = arr[len(arr)-maxExceptions:] // the last one is the raised one
	}
	var out []Exception
	for _, x := range arr {
		e, ok := x.(map[string]any)
		if !ok {
			continue
		}
		ex := Exception{Type: str(e["type"]), Value: prim(e["value"]), Module: str(e["module"]), Stacktrace: stacktrace(e["stacktrace"])}
		if ex.Type == "" && ex.Value == "" && ex.Stacktrace == nil {
			continue
		}
		if m, ok := e["mechanism"].(map[string]any); ok {
			ex.Mechanism = &Mechanism{Type: str(m["type"])}
			if h, ok := m["handled"].(bool); ok {
				ex.Mechanism.Handled = &h
			}
		}
		out = append(out, ex)
	}
	return out
}

func threads(v any) []Thread {
	var out []Thread
	main := false // out has the crashed or current thread
	for _, x := range values(v) {
		t, ok := x.(map[string]any)
		if !ok {
			continue
		}
		st := stacktrace(t["stacktrace"])
		if st == nil {
			continue
		}
		crashed, _ := t["crashed"].(bool)
		current, _ := t["current"].(bool)
		if len(out) == maxThreads {
			if main || !crashed && !current {
				continue
			}
			out = out[:maxThreads-1] // its place goes to the crashed or current thread
		}
		main = main || crashed || current
		out = append(out, Thread{ID: prim(t["id"]), Name: str(t["name"]), Crashed: crashed, Current: current, Stacktrace: st})
	}
	return out
}

// stacktrace returns nil unless v holds at least one frame.
func stacktrace(v any) *Stacktrace {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	raw, _ := m["frames"].([]any)
	if len(raw) > maxFrames { // keep the outermost few and the newest (closest to the raise)
		raw = append(raw[:keepFirstFrame:keepFirstFrame], raw[len(raw)-(maxFrames-keepFirstFrame):]...)
	}
	var frames []Frame
	for _, x := range raw {
		f, ok := x.(map[string]any)
		if !ok {
			continue
		}
		inApp, _ := f["in_app"].(bool)
		fr := Frame{
			Filename: str(f["filename"]), AbsPath: str(f["abs_path"]), Module: str(f["module"]), Function: str(f["function"]),
			Lineno: integer(f["lineno"]), Colno: integer(f["colno"]), InApp: inApp, ContextLine: str(f["context_line"]),
			PreContext: lines(f["pre_context"], true), PostContext: lines(f["post_context"], false), Vars: obj(f["vars"]),
		}
		frames = append(frames, fr)
	}
	if len(frames) == 0 {
		return nil
	}
	return &Stacktrace{Frames: frames}
}

// lines keeps at most maxContextLines strings, the last ones (closest to the context line) if last.
func lines(v any, last bool) []string {
	arr, _ := v.([]any)
	if len(arr) > maxContextLines {
		if last {
			arr = arr[len(arr)-maxContextLines:]
		} else {
			arr = arr[:maxContextLines]
		}
	}
	var out []string
	for _, x := range arr {
		s, _ := x.(string)
		out = append(out, clip(s))
	}
	return out
}

func breadcrumbs(v any, fallback time.Time) []Breadcrumb {
	arr := values(v)
	if len(arr) > maxBreadcrumbs {
		arr = arr[len(arr)-maxBreadcrumbs:]
	}
	var out []Breadcrumb
	for _, x := range arr {
		b, ok := x.(map[string]any)
		if !ok {
			continue
		}
		ts := timestamp(b["timestamp"], fallback.Add(maxFutureSkew))
		if ts.IsZero() {
			ts = fallback
		}
		bc := Breadcrumb{Timestamp: ts, Type: str(b["type"]), Category: str(b["category"]), Message: str(b["message"]), Data: obj(b["data"])}
		if l := str(b["level"]); l != "" {
			bc.Level = level(l)
		}
		out = append(out, bc)
	}
	return out
}

func request(v any) *Request {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	req := &Request{Method: strings.ToUpper(str(m["method"])), URL: str(m["url"]), Headers: pairs(m["headers"], false), Data: clean(m["data"], 0)}
	switch q := m["query_string"].(type) {
	case string:
		req.QueryString = clip(strings.TrimPrefix(q, "?"))
	case map[string]any, []any:
		vals := url.Values{}
		for _, p := range pairs(q, false) {
			vals.Add(p[0], p[1])
		}
		req.QueryString = clip(vals.Encode())
	}
	if req.Method == "" && req.URL == "" && req.QueryString == "" && req.Headers == nil && req.Data == nil {
		return nil
	}
	return req
}

// pairs reads an object or a list of [key, value] pairs. Objects come out sorted by key (Go map
// order is random); pair lists keep their order unless sorted is set.
func pairs(v any, sorted bool) [][2]string {
	var out [][2]string
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			out = append(out, [2]string{clip(k), prim(val)})
		}
		sorted = true
	case []any:
		for _, p := range x {
			if kv, ok := p.([]any); ok && len(kv) == 2 {
				if k := prim(kv[0]); k != "" {
					out = append(out, [2]string{k, prim(kv[1])})
				}
			}
		}
	}
	if sorted {
		slices.SortStableFunc(out, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	}
	return out
}

// values reads the {"values": [...]} wrapper or a bare list.
func values(v any) []any {
	if m, ok := v.(map[string]any); ok {
		v = m["values"]
	}
	arr, _ := v.([]any)
	return arr
}

func obj(v any) map[string]any {
	m, _ := clean(v, 0).(map[string]any)
	if len(m) == 0 {
		return nil
	}
	return m
}

// clean copies free-form JSON data with strings clipped and nesting cut at maxDepth.
func clean(v any, depth int) any {
	switch x := v.(type) {
	case string:
		return clip(x)
	case map[string]any:
		if depth >= maxDepth {
			return nil
		}
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[clip(k)] = clean(val, depth+1)
		}
		return out
	case []any:
		if depth >= maxDepth {
			return nil
		}
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = clean(val, depth+1)
		}
		return out
	default: // float64, bool, nil
		return x
	}
}

func str(v any) string { s, _ := v.(string); return clip(s) }

// prim formats a string, number or bool; "" for anything else.
func prim(v any) string {
	switch x := v.(type) {
	case string:
		return clip(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	return ""
}

func integer(v any) int {
	f, _ := v.(float64)
	if f < 0 || f > math.MaxInt32 {
		return 0
	}
	return int(f)
}

// clip cuts s to maxStringBytes on a rune boundary and drops NUL bytes (Postgres text and jsonb reject them).
func clip(s string) string {
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	if len(s) <= maxStringBytes {
		return s
	}
	i := maxStringBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// fit drops the bulkiest optional parts until the encoded event is at most maxEventBytes.
func fit(ev *Event) ([]byte, error) {
	steps := []func(){
		func() { eachFrame(ev, func(f *Frame) { f.Vars = nil }) },
		func() { ev.Extra = nil },
		func() { ev.Breadcrumbs = nil },
		func() {
			if ev.Request != nil {
				ev.Request.Data = nil
			}
		},
		// Beyond the documented order: only reached by pathological events.
		func() { ev.Contexts, ev.User, ev.Modules = nil, nil, nil },
		func() { eachFrame(ev, func(f *Frame) { f.PreContext, f.PostContext, f.ContextLine = nil, nil, "" }) },
	}
	for i := 0; ; i++ {
		b, err := json.Marshal(ev)
		if err != nil {
			return nil, fmt.Errorf("encode event: %w", err)
		}
		if len(b) <= maxEventBytes {
			return b, nil
		}
		if i == len(steps) {
			return nil, errTooLarge
		}
		steps[i]()
	}
}

func eachFrame(ev *Event, fn func(*Frame)) {
	visit := func(st *Stacktrace) {
		if st != nil {
			for i := range st.Frames {
				fn(&st.Frames[i])
			}
		}
	}
	for i := range ev.Exceptions {
		visit(ev.Exceptions[i].Stacktrace)
	}
	for i := range ev.Threads {
		visit(ev.Threads[i].Stacktrace)
	}
}

// keepUserID restores a numeric user.id beyond 2^53 (snowflake IDs) from the payload: as a float64 it
// is rounded, which merges neighbouring users.
func keepUserID(raw map[string]any, payload []byte) {
	user, _ := raw["user"].(map[string]any)
	if f, ok := user["id"].(float64); !ok || math.Abs(f) < 1<<53 {
		return
	}
	var exact struct {
		User struct {
			ID json.Number `json:"id"`
		} `json:"user"`
	}
	if json.Unmarshal(payload, &exact) == nil && !strings.ContainsAny(exact.User.ID.String(), ".eE") {
		user["id"] = exact.User.ID.String()
	}
}
