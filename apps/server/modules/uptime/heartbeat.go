package uptime

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

// Heartbeat pings. A job calls its monitor's push URL when it succeeds (GET, HEAD or POST), the
// /start URL when it begins (the next success then records the run time) and /fail when it fails:
//
//	/api/v1/uptime/heartbeat/{token}[/start|/fail]           the token alone authorizes
//	/ingest/uptime/v1/heartbeat/{monitorId}[/start|/fail]    with an uptime ingest key (Bearer or ?key=)
//
// The monitor is down when no success arrives by the deadline (next expected run + grace).
// Pings within a second of the previous one are acknowledged but not recorded (bounded writes).
func (m *Module) registerHeartbeat(r *kernel.Router) {
	for _, method := range []string{"GET", "POST"} {
		r.Public(method, "/heartbeat/{token}", m.pingToken)
		r.Public(method, "/heartbeat/{token}/{action}", m.pingToken)
		r.IngestWith(method, "/v1/heartbeat/{id}", keyFromRequest, m.pingKey)
		r.IngestWith(method, "/v1/heartbeat/{id}/{action}", keyFromRequest, m.pingKey)
	}
}

func keyFromRequest(r *http.Request) string {
	if k := kernel.BearerKey(r); k != "" {
		return k
	}
	return r.URL.Query().Get("key")
}

func newToken() string { return strings.ToLower(rand.Text()) } // 26 base32 characters, 130 bits

var errNoMonitor = kernel.Errorf(http.StatusNotFound, "not_found", "No heartbeat monitor with this URL.")

func (m *Module) pingToken(w http.ResponseWriter, r *http.Request) error {
	if len(r.PathValue("token")) > 64 {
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

func (m *Module) ping(w http.ResponseWriter, r *http.Request, where string, args ...any) error {
	ctx := r.Context()
	action := r.PathValue("action")
	if action != "" && action != "start" && action != "fail" {
		return errNoMonitor
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+monitorCols+`, m.paused, coalesce(m.last_ping_at > now() - interval '1 second', false)
		FROM uptime.monitors m WHERE m.type = 'heartbeat' AND `+where, args...)
	var mon monitor
	var paused, recent bool
	_, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (struct{}, error) {
		return struct{}{}, row.Scan(&mon.ID, &mon.ProjectID, &mon.OrgID, &mon.OrgSlug, &mon.ProjectSlug, &mon.Name, &mon.Type, &mon.Config,
			&mon.Interval, &mon.Timeout, &mon.Retries, &paused, &recent)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return errNoMonitor
	}
	if err != nil {
		return fmt.Errorf("find heartbeat: %w", err)
	}
	switch {
	case paused || recent && action == "": // only successes are debounced
	case action == "start":
		if _, err := m.deps.Pool.Exec(ctx, `UPDATE uptime.monitors SET last_start_at = $2 WHERE id = $1`, mon.ID, time.Now()); err != nil {
			return fmt.Errorf("heartbeat start: %w", err)
		}
	case action == "fail":
		err = m.record(ctx, mon, down("The job reported a failure"), srcFail)
	default:
		err = m.record(ctx, mon, result{Status: resUp}, srcPing)
	}
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "paused": paused})
	return nil
}
