// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Push monitors (type heartbeat). A job calls its push URL; GET, HEAD and POST all work:
//
//	/api/v1/uptime/heartbeat/{token}[/{action}]          the token alone authorizes
//	/api/push/{token}                                    Uptime Kuma's push URL layout
//	/ingest/uptime/v1/heartbeat/{monitorId}[/{action}]   with an uptime ingest key (Bearer or ?key=)
//
// Actions (Healthchecks.io-compatible): none = success, start (the next success records the run
// time), fail, log (recorded, no status change), or an exit status 0-255 (0 = success, else
// failure). Uptime Kuma's query parameters work on every URL: status=up|down, msg (the message)
// and ping (the response time in ms). A POST body is kept with the ping (first 10 KB, shown in the
// ping log). The monitor is down when no success arrives by the deadline (next expected run +
// grace). More than 5 pings per second, and successes within a second of the last one, are
// acknowledged but not recorded (bounded writes).
func (m *Module) registerHeartbeat(r *kernel.Router) {
	for _, method := range []string{"GET", "POST"} {
		r.Public(method, "/heartbeat/{token}", m.pingToken)
		r.Public(method, "/heartbeat/{token}/{action}", m.pingToken)
		r.PublicAt(method, "/api/push/{token}", m.pingToken)
		r.IngestWith(method, "/v1/heartbeat/{id}", keyFromRequest, m.pingKey)
		r.IngestWith(method, "/v1/heartbeat/{id}/{action}", keyFromRequest, m.pingKey)
	}
}

// keyFromRequest reads an uptime ingest key from "Authorization: Bearer", Basic auth (the
// password, e.g. a Prometheus scrape config) or ?key=.
func keyFromRequest(r *http.Request) string {
	if k := kernel.BearerKey(r); k != "" {
		return k
	}
	if _, p, ok := r.BasicAuth(); ok && p != "" {
		return p
	}
	return r.URL.Query().Get("key")
}

func newToken() string { return strings.ToLower(rand.Text()) } // 26 base32 characters, 130 bits

// ownTokenRe matches newToken's format. Only an Uptime Kuma import keeps a foreign token, so any
// other token came from Kuma and gets the Kuma push URL shown.
// ponytail: format check instead of a column; a Kuma token of exactly this shape shows no Kuma URL
// (it still works). Change both together.
var ownTokenRe = regexp.MustCompile(`^[a-z2-7]{26}$`)

var errNoMonitor = kernel.Errorf(http.StatusNotFound, "not_found", "No push monitor with this URL.")

func (m *Module) pingToken(w http.ResponseWriter, r *http.Request) error {
	if t := r.PathValue("token"); len(t) > 64 || t == "" {
		return errNoMonitor
	}
	return m.ping(w, r, `m.heartbeat_token = $1`, r.PathValue("token"))
}

func (m *Module) pingKey(w http.ResponseWriter, r *http.Request) error {
	if !uuidRe.MatchString(r.PathValue("id")) {
		return errNoMonitor
	}
	return m.ping(w, r, `m.id = $1 AND m.project_id = $2`, r.PathValue("id"), kernel.ProjectFrom(r.Context()).ID)
}

const maxPingBody = 10 << 10

// pingKind maps the path action and Kuma's status parameter to a ping kind and exit status.
func pingKind(action, status string) (kind string, exit *int, ok bool) {
	switch action {
	case "":
		if status == "down" {
			return "fail", nil, true
		}
		return "success", nil, status == "" || status == "up"
	case "start", "fail", "log":
		return action, nil, true
	}
	n, err := strconv.Atoi(action)
	if err != nil || n < 0 || n > 255 || strconv.Itoa(n) != action {
		return "", nil, false
	}
	if n == 0 {
		return "success", &n, true
	}
	return "fail", &n, true
}

func (m *Module) ping(w http.ResponseWriter, r *http.Request, where string, args ...any) error {
	ctx := r.Context()
	q := r.URL.Query()
	kind, exit, ok := pingKind(r.PathValue("action"), q.Get("status"))
	if !ok {
		return errNoMonitor
	}
	var body string
	if r.Method == http.MethodPost {
		read := kernel.BodyTimeout(w, r)
		b, _ := io.ReadAll(io.LimitReader(r.Body, maxPingBody))
		read()
		body = cleanText(string(b))
	}
	hb, err := m.findHeartbeat(ctx, where, args...)
	if err != nil {
		return err
	}
	msg := strings.TrimSpace(cleanText(q.Get("msg")))
	if msg == "" && body != "" {
		msg, _, _ = strings.Cut(strings.TrimSpace(body), "\n")
	}
	var dur *int
	if v, err := strconv.Atoi(q.Get("ping")); err == nil && v >= 0 && v < 86_400_000 {
		dur = &v
	}
	recorded, err := m.applyPing(ctx, hb, kind, exit, dur, msg, body, r.Method)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "paused": hb.paused, "recorded": recorded})
	return nil
}

// heartbeatRow is a heartbeat monitor found for a ping, with what decides whether it is recorded.
type heartbeatRow struct {
	mon                   monitor
	paused, recent, flood bool
	lastStart             *time.Time
}

// findHeartbeat loads the heartbeat monitor matching where (on uptime.monitors m); errNoMonitor
// without one.
func (m *Module) findHeartbeat(ctx context.Context, where string, args ...any) (heartbeatRow, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+monitorCols+`, m.paused, coalesce(m.last_ping_at > now() - interval '1 second' AND m.status = 'up', false),
			(SELECT count(*) FROM (SELECT 1 FROM uptime.pings p WHERE p.monitor_id = m.id AND p.received_at > now() - interval '1 second' LIMIT 5) x) >= 5, m.last_start_at
		FROM uptime.monitors m WHERE m.type = 'heartbeat' AND `+where, args...)
	var hb heartbeatRow
	_, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (struct{}, error) {
		return struct{}{}, row.Scan(append(monitorPtrs(&hb.mon), &hb.paused, &hb.recent, &hb.flood, &hb.lastStart)...)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return hb, errNoMonitor
	}
	if err != nil {
		return hb, fmt.Errorf("find heartbeat: %w", err)
	}
	return hb, nil
}

// applyPing stores a ping and applies it: start records the run start, fail and success a result.
// dur nil takes the time since the last start (within a day) for success and fail. Pings of a
// paused monitor, beyond 5 per second, or a success within a second of the last one while up are
// not recorded (false).
func (m *Module) applyPing(ctx context.Context, hb heartbeatRow, kind string, exit, dur *int, msg, body, method string) (bool, error) {
	if hb.paused || hb.flood || hb.recent && kind == "success" {
		return false, nil
	}
	mon, lastStart := hb.mon, hb.lastStart
	msg = cut(msg, 500)
	if dur == nil && (kind == "success" || kind == "fail") && lastStart != nil && time.Since(*lastStart) < 24*time.Hour {
		d := int(time.Since(*lastStart).Milliseconds())
		dur = &d
	}
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO uptime.pings (monitor_id, kind, exit_code, duration_ms, message, body, method) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		mon.ID, kind, exit, dur, msg, body, method); err != nil {
		return false, fmt.Errorf("store ping: %w", err)
	}
	var err error
	switch kind {
	case "start":
		if _, err := m.deps.Pool.Exec(ctx, `UPDATE uptime.monitors SET last_start_at = now() WHERE id = $1`, mon.ID); err != nil {
			return false, fmt.Errorf("heartbeat start: %w", err)
		}
	case "fail":
		reason := cmp(msg, "The job reported a failure")
		if exit != nil {
			reason = fmt.Sprintf("Exit status %d", *exit)
			if msg != "" {
				reason += ": " + msg
			}
		}
		err = m.record(ctx, mon, result{Status: resDown, Msg: reason, Ms: dur}, srcFail)
	case "success":
		err = m.record(ctx, mon, result{Status: resUp, Msg: msg, Ms: dur}, srcPing)
	}
	return err == nil, err
}
