// SPDX-License-Identifier: AGPL-3.0-only

package observe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/internal/redact"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Privacy at ingest: rows are redacted in export() after decoding and before the rate limit and
// storage, so redacted values never reach the tables (every ingest format goes through it).
//
//   - PULSEWARD_OBSERVE_STORE_IP=false (instance, default true) drops the client IP attributes of
//     the semantic conventions (ipKeys) from record, resource and metric attributes.
//   - Per project (observe.redaction, observe.settings.manage):
//     dropKeys: attribute keys to drop (exact, or globs with *), at any depth of attribute maps
//     and structured log bodies; mask: built-in patterns replaced in log bodies, span status
//     messages and every string attribute value (email, card (Luhn), iban (mod 97), token
//     (Bearer/Basic credentials, JWTs, key=value secrets), ip (IPv4/IPv6)).
//
// Rules are cached per project for redactTTL, so a change reaches other instances within that.
// Without any rule nothing is walked.
//
//	GET /projects/{project}/observe/redaction           -> Redaction
//	PUT /projects/{project}/observe/redaction {dropKeys, mask} -> Redaction  audit observe.redaction.updated

var storeIP = config.On("PULSEWARD_OBSERVE_STORE_IP")

// ipKeys are attributes that carry the client's (or a forwarding proxy's) address.
var ipKeys = []string{"client.address", "client.socket.address", "source.address", "net.peer.ip", "net.sock.peer.addr", "network.peer.address",
	"http.client_ip", "http.request.header.x-forwarded-for", "http.request.header.x-real-ip", "http.request.header.forwarded",
	"http.request.header.cf-connecting-ip", "http.request.header.true-client-ip"}

const (
	redactTTL      = 30 * time.Second
	maxRedactCache = 10000
)

// Redaction is a project's rules as the API returns them.
type Redaction struct {
	DropKeys []string `json:"dropKeys"`
	Mask     []string `json:"mask"`
	StoreIP  bool     `json:"storeIp"` // the instance setting (PULSEWARD_OBSERVE_STORE_IP)
	IPKeys   []string `json:"ipKeys"`  // dropped when StoreIP is false
}

type sigKind int

const (
	sigLogs sigKind = iota
	sigSpans
	sigMetrics
)

func (m *Module) registerRedaction(r *kernel.Router) {
	const perm = "observe.settings.manage"
	r.Project("GET", "/redaction", perm, m.read(m.getRedaction))
	r.Project("PUT", "/redaction", perm, m.putRedaction)
}

func loadRedaction(ctx context.Context, q querier, projectID string) (Redaction, error) {
	x := Redaction{DropKeys: []string{}, Mask: []string{}, StoreIP: storeIP, IPKeys: ipKeys}
	err := q.QueryRow(ctx, `SELECT drop_keys, mask FROM observe.redaction WHERE project_id = $1`, projectID).Scan(&x.DropKeys, &x.Mask)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return x, fmt.Errorf("load redaction: %w", err)
	}
	return x, nil
}

func (m *Module) getRedaction(w http.ResponseWriter, r *http.Request) error {
	x, err := loadRedaction(r.Context(), m.db(r.Context()), kernel.ProjectFrom(r.Context()).ID)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, x)
	return nil
}

func (m *Module) putRedaction(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	proj := kernel.ProjectFrom(ctx)
	var in struct {
		DropKeys []string `json:"dropKeys"`
		Mask     []string `json:"mask"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	keys, mask, bad := redact.Validate(in.DropKeys, in.Mask)
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO observe.redaction (project_id, drop_keys, mask) VALUES ($1, $2, $3)
		ON CONFLICT (project_id) DO UPDATE SET drop_keys = EXCLUDED.drop_keys, mask = EXCLUDED.mask, updated_at = now()`, proj.ID, keys, mask); err != nil {
		return fmt.Errorf("save redaction: %w", err)
	}
	m.redactMu.Lock()
	delete(m.redactors, proj.ID)
	m.redactMu.Unlock()
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "observe.redaction.updated", OrgID: proj.OrgID, ProjectID: proj.ID, TargetType: "project", TargetID: proj.ID,
		Meta: map[string]any{"dropKeys": keys, "mask": mask}})
	kernel.WriteJSON(w, http.StatusOK, Redaction{DropKeys: keys, Mask: mask, StoreIP: storeIP, IPKeys: ipKeys})
	return nil
}

type cachedRedactor struct {
	r  *redactor
	at time.Time
}

// redactorFor returns the project's redactor (nil: nothing to redact), cached for redactTTL. A
// failed load fails the request (the exporter retries) rather than storing unredacted data.
func (m *Module) redactorFor(ctx context.Context, projectID string) (*redactor, error) {
	now := time.Now()
	m.redactMu.Lock()
	c, ok := m.redactors[projectID]
	m.redactMu.Unlock()
	if ok && now.Sub(c.at) < redactTTL {
		return c.r, nil
	}
	x, err := loadRedaction(ctx, m.deps.Pool, projectID)
	if err != nil {
		return nil, err
	}
	red := newRedactor(!storeIP, x.DropKeys, x.Mask)
	m.redactMu.Lock()
	if m.redactors == nil || len(m.redactors) >= maxRedactCache {
		m.redactors = map[string]cachedRedactor{} // ponytail: full reset when full; an LRU if many active projects ever thrash it
	}
	m.redactors[projectID] = cachedRedactor{red, now}
	m.redactMu.Unlock()
	return red, nil
}

// redactor is the compiled form of a project's rules; read-only, shared by requests.
type redactor struct{ *redact.Rules }

func newRedactor(dropIP bool, dropKeys, mask []string) *redactor {
	if !dropIP && len(dropKeys) == 0 && len(mask) == 0 {
		return nil
	}
	if dropIP {
		dropKeys = append(slices.Clone(dropKeys), ipKeys...)
	}
	return &redactor{redact.New(dropKeys, mask)}
}

// batch redacts the rows of one export request in place (column order as in store.go).
func (r *redactor) batch(kind sigKind, b *batch) {
	if r == nil {
		return
	}
	w := &walker{r: r, seen: map[uintptr]bool{}}
	for _, row := range b.rows {
		switch kind {
		case sigLogs:
			w.attrs(row[11])
			w.attrs(row[12])
			if row[5] != nil {
				w.changed = false
				row[5] = w.value(row[5])
				if w.changed {
					row[4] = clean(jsonText(row[5]), maxBodyLen)
				}
			} else if s, _ := row[4].(string); s != "" {
				// JSON log lines without a body field keep the whole object as body text: redact its keys too.
				row[4] = clean(r.Mask(r.jsonLine(s)), maxBodyLen)
			}
		case sigSpans:
			row[9] = r.Mask(row[9].(string))
			w.attrs(row[13])
			w.attrs(row[14])
			for i := range row[15].([]spanEvent) {
				w.attrs(row[15].([]spanEvent)[i].Attributes)
			}
			for i := range row[16].([]spanLink) {
				w.attrs(row[16].([]spanLink)[i].Attributes)
			}
		case sigMetrics:
			w.attrs(row[5])
			if ex, ok := row[14].([]exemplar); ok {
				for i := range ex {
					w.attrs(ex[i].Attributes)
				}
			}
		}
	}
	for _, info := range b.metrics {
		for k := range info.keys {
			if r.Drops(k) {
				delete(info.keys, k)
			}
		}
	}
}

// jsonLine drops keys from a log body that is a JSON object as text. A line cut at maxBodyLen no
// longer parses: it is read field by field up to the cut. Text that is no JSON object, or without a key to drop, comes back as it is.
func (r *redactor) jsonLine(s string) string {
	if !r.HasKeys() || !strings.HasPrefix(strings.TrimSpace(s), "{") {
		return s
	}
	o := map[string]any{}
	cut := false
	if err := json.Unmarshal([]byte(s), &o); err != nil {
		if len(s) <= maxBodyLen-utf8.UTFMax {
			return s
		}
		o = map[string]any{}
		dec := json.NewDecoder(strings.NewReader(s))
		_, _ = dec.Token() // {
		for dec.More() {
			k, err := dec.Token()
			key, ok := k.(string)
			if err != nil || !ok {
				break
			}
			rest := strings.TrimLeft(s[dec.InputOffset():], ": \t")
			var v any
			if dec.Decode(&v) != nil { // the cut field: a string stays as far as it came, a map or array could hide a dropped key
				if str, ok := strings.CutPrefix(rest, `"`); ok && !r.Drops(key) {
					o[key] = str
				} else {
					cut = true
				}
				break
			}
			o[key] = v
		}
		if !cut && len(o) == 0 {
			return s // no JSON
		}
	}
	// Its own walker: seen holds addresses, and o does not outlive this call.
	w := &walker{r: r, seen: map[uintptr]bool{}}
	w.value(o)
	if !w.dropped && !cut {
		return s
	}
	return jsonText(o)
}

// walker redacts nested values; seen skips maps shared by many rows (a resource's attributes).
type walker struct {
	r                *redactor
	seen             map[uintptr]bool
	changed, dropped bool
}

func (w *walker) attrs(v any) {
	if m, ok := v.(map[string]any); ok {
		w.value(m)
	}
}

func (w *walker) value(v any) any {
	switch x := v.(type) {
	case string:
		if !w.r.HasMasks() {
			return x
		}
		y := w.r.Mask(x)
		if y != x {
			w.changed = true
		}
		return y
	case []any:
		for i, e := range x {
			x[i] = w.value(e)
		}
	case map[string]any:
		p := reflect.ValueOf(x).Pointer()
		if w.seen[p] {
			return x
		}
		w.seen[p] = true
		for k, e := range x {
			if w.r.Drops(k) {
				delete(x, k)
				w.changed, w.dropped = true, true
				continue
			}
			x[k] = w.value(e)
		}
	}
	return v
}

// redactCache is Module's per-project redactor cache (embedded, keeps the privacy code in one file).
type redactCache struct {
	redactMu  sync.Mutex
	redactors map[string]cachedRedactor
}
