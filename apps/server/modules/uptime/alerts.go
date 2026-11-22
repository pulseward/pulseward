package uptime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/a31labs/pulseward/apps/server/internal/notify"
	"github.com/a31labs/pulseward/apps/server/internal/safehttp"
	"github.com/a31labs/pulseward/apps/server/kernel"
)

// Alert channels are per-project configuration (Project routes, uptime.settings.manage). Webhook
// URLs are write-only: responses carry the host.
//
//	GET    /alerts/channels               -> {channels: Channel[]}
//	POST   /alerts/channels  ChannelInput -> 201 {channel}       audit uptime.alert_channel.created
//	PUT    /alerts/channels/{id}          -> {channel}           audit uptime.alert_channel.updated
//	DELETE /alerts/channels/{id}          -> 204                 audit uptime.alert_channel.deleted
//	POST   /alerts/test {channelId?, type, url?} -> {ok, error?}
//	GET    /alerts/deliveries             -> {deliveries: Delivery[]} (the 50 most recent)
func (m *Module) registerAlertAPI(r *kernel.Router) {
	const perm = "uptime.settings.manage"
	r.Project("GET", "/alerts/channels", perm, m.listChannels)
	r.Project("POST", "/alerts/channels", perm, m.saveChannel)
	r.Project("PUT", "/alerts/channels/{id}", perm, m.saveChannel)
	r.Project("DELETE", "/alerts/channels/{id}", perm, m.deleteChannel)
	r.Project("POST", "/alerts/test", perm, m.testChannel)
	r.Project("GET", "/alerts/deliveries", perm, m.listDeliveries)
}

type channel struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Type          string    `json:"type"`
	Host          string    `json:"host"`
	URL           string    `json:"-"` // sealed
	Enabled       bool      `json:"enabled"`
	RemindMinutes int       `json:"remindMinutes"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

const channelCols = `id::text, name, type, host, url, enabled, remind_minutes, created_at, updated_at`

var (
	errChannelNotFound = kernel.Errorf(http.StatusNotFound, "not_found", "Alert channel not found.")
	errNoKey           = kernel.Errorf(http.StatusServiceUnavailable, "no_secret_key", "Set PULSEWARD_SECRET_KEY to store secrets.")
)

const maxChannels = 20

func (m *Module) loadChannel(ctx context.Context, id string) (channel, error) {
	if !uuidRe.MatchString(id) {
		return channel{}, errChannelNotFound
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+channelCols+` FROM uptime.alert_channels WHERE id = $1 AND project_id = $2`, id, kernel.ProjectFrom(ctx).ID)
	c, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[channel])
	if errors.Is(err, pgx.ErrNoRows) {
		return c, errChannelNotFound
	}
	return c, err
}

func (m *Module) listChannels(w http.ResponseWriter, r *http.Request) error {
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT `+channelCols+` FROM uptime.alert_channels WHERE project_id = $1 ORDER BY name, id`,
		kernel.ProjectFrom(r.Context()).ID)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[channel])
	if err != nil {
		return fmt.Errorf("list channels: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"channels": nonNil(list)})
	return nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

type channelInput struct {
	Name          string `json:"name"`
	Type          string `json:"type"`
	URL           string `json:"url"` // required for a new channel; "" keeps the stored one
	Enabled       bool   `json:"enabled"`
	RemindMinutes int    `json:"remindMinutes"`
}

// sealURL validates a webhook URL and returns it sealed with its host.
func (m *Module) sealURL(u string) (sealed, host, problem string, err error) {
	if len(u) > 2048 {
		return "", "", "is too long", nil
	}
	if e := safehttp.CheckURL(u); e != nil {
		return "", "", e.Error(), nil
	}
	if sealed, err = m.sealer.Seal(u); err != nil {
		return "", "", "", errNoKey
	}
	pu, _ := url.Parse(u)
	return sealed, pu.Hostname(), "", nil
}

func (m *Module) saveChannel(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	var cur *channel
	if id := r.PathValue("id"); id != "" {
		c, err := m.loadChannel(ctx, id)
		if err != nil {
			return err
		}
		cur = &c
	}
	var in channelInput
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	bad := map[string]string{}
	in.Name = strings.TrimSpace(in.Name)
	checkName(bad, "name", in.Name, 100)
	if !slices.Contains(notify.Types, in.Type) {
		bad["type"] = "must be slack, discord, teams, googlechat or generic"
	}
	if in.RemindMinutes < 0 || in.RemindMinutes > 1440 {
		bad["remindMinutes"] = "must be between 0 (off) and 1440"
	}
	in.URL = strings.TrimSpace(in.URL)
	var sealed, host string
	switch {
	case in.URL == "" && cur == nil:
		bad["url"] = "is required"
	case in.URL == "":
		sealed, host = cur.URL, cur.Host
	default:
		var problem string
		var err error
		if sealed, host, problem, err = m.sealURL(in.URL); err != nil {
			return err
		} else if problem != "" {
			bad["url"] = problem
		}
	}
	if len(bad) > 0 {
		return kernel.Invalid(bad)
	}
	var c channel
	var err error
	if cur == nil {
		var n int
		if err := m.deps.Pool.QueryRow(ctx, `SELECT count(*) FROM uptime.alert_channels WHERE project_id = $1`, p.ID).Scan(&n); err != nil {
			return fmt.Errorf("count channels: %w", err)
		}
		if n >= maxChannels {
			return kernel.Invalid(map[string]string{"name": fmt.Sprintf("a project can have at most %d channels", maxChannels)})
		}
		rows, _ := m.deps.Pool.Query(ctx, `INSERT INTO uptime.alert_channels (project_id, name, type, host, url, enabled, remind_minutes)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+channelCols, p.ID, in.Name, in.Type, host, sealed, in.Enabled, in.RemindMinutes)
		c, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[channel])
	} else {
		rows, _ := m.deps.Pool.Query(ctx, `UPDATE uptime.alert_channels SET name = $3, type = $4, host = $5, url = $6, enabled = $7,
			remind_minutes = $8, updated_at = now() WHERE id = $1 AND project_id = $2 RETURNING `+channelCols,
			cur.ID, p.ID, in.Name, in.Type, host, sealed, in.Enabled, in.RemindMinutes)
		c, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[channel])
	}
	if err != nil {
		return fmt.Errorf("save channel: %w", err)
	}
	action, status := "uptime.alert_channel.updated", http.StatusOK
	if cur == nil {
		action, status = "uptime.alert_channel.created", http.StatusCreated
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: action, OrgID: p.OrgID, ProjectID: p.ID, TargetType: "uptime_alert_channel", TargetID: c.ID,
		Meta: map[string]any{"name": c.Name, "type": c.Type, "host": c.Host, "enabled": c.Enabled}})
	kernel.WriteJSON(w, status, map[string]any{"channel": c})
	return nil
}

func (m *Module) deleteChannel(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	c, err := m.loadChannel(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	p := kernel.ProjectFrom(ctx)
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM uptime.alert_channels WHERE id = $1 AND project_id = $2`, c.ID, p.ID); err != nil {
		return fmt.Errorf("delete channel: %w", err)
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.alert_channel.deleted", OrgID: p.OrgID, ProjectID: p.ID,
		TargetType: "uptime_alert_channel", TargetID: c.ID, Meta: map[string]any{"name": c.Name, "type": c.Type, "host": c.Host}})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// testChannel sends a test alert right away, to a saved channel (channelId) or an unsaved URL.
func (m *Module) testChannel(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in struct {
		ChannelID string `json:"channelId"`
		Type      string `json:"type"`
		URL       string `json:"url"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if !slices.Contains(notify.Types, in.Type) {
		return kernel.Invalid(map[string]string{"type": "must be slack, discord, teams, googlechat or generic"})
	}
	u := strings.TrimSpace(in.URL)
	if u == "" && in.ChannelID != "" {
		c, err := m.loadChannel(ctx, in.ChannelID)
		if err != nil {
			return err
		}
		if u, err = m.sealer.Open(c.URL); err != nil {
			return errNoKey
		}
	} else if e := safehttp.CheckURL(u); e != nil {
		return kernel.Invalid(map[string]string{"url": e.Error()})
	}
	p, o := kernel.ProjectFrom(ctx), kernel.OrgFrom(ctx)
	mon := monitor{Name: "Example monitor", Type: "http", OrgSlug: o.Slug, ProjectSlug: p.Slug, Config: config{URL: "https://example.com/health"}}
	err := notify.Send(ctx, m.alerts, in.Type, u, m.alertMessage(mon, "test", incidentInfo{}))
	out := map[string]any{"ok": err == nil}
	if err != nil {
		out["error"] = notify.ErrText(err)
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

type delivery struct {
	ID          string     `json:"id"`
	ChannelID   string     `json:"channelId"`
	ChannelName string     `json:"channelName"`
	MonitorID   *string    `json:"monitorId"`
	MonitorName *string    `json:"monitorName"`
	IncidentID  *string    `json:"incidentId"`
	Event       string     `json:"event"`
	ChannelType string     `json:"channelType"`
	ChannelHost string     `json:"channelHost"`
	Status      string     `json:"status"`
	Attempts    int        `json:"attempts"`
	LastError   string     `json:"lastError"`
	CreatedAt   time.Time  `json:"createdAt"`
	SentAt      *time.Time `json:"sentAt"`
}

func (m *Module) listDeliveries(w http.ResponseWriter, r *http.Request) error {
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT d.id::text, d.channel_id::text, c.name, d.monitor_id::text, mo.name, d.incident_id::text,
			d.event, d.channel_type, d.channel_host, d.status, d.attempts, d.last_error, d.created_at, d.sent_at
		FROM uptime.alert_deliveries d JOIN uptime.alert_channels c ON c.id = d.channel_id
		LEFT JOIN uptime.monitors mo ON mo.id = d.monitor_id
		WHERE d.project_id = $1 ORDER BY d.created_at DESC LIMIT 50`, kernel.ProjectFrom(r.Context()).ID)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[delivery])
	if err != nil {
		return fmt.Errorf("list deliveries: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"deliveries": nonNil(list)})
	return nil
}

// Delivery worker: claims due deliveries with FOR UPDATE SKIP LOCKED (the claim pushes
// next_attempt_at out by the lease, so a crashed worker's rows come back), sends each batch
// concurrently and retries with backoff (30s, 2m, 8m, 32m; 5 attempts).

const (
	alertPoll        = 2 * time.Second
	alertBatch       = 20
	alertMaxAttempts = 5
	alertLease       = 2 * time.Minute
)

func alertBackoff(n int) time.Duration { return 30 * time.Second << (2 * (n - 1)) }

func (m *Module) runAlerts(ctx context.Context) {
	t := time.NewTicker(alertPoll)
	defer t.Stop()
	for {
		if err := m.deliverDue(ctx); err != nil && ctx.Err() == nil {
			m.deps.Log.Error("deliver uptime alerts", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (m *Module) deliverDue(ctx context.Context) error {
	for {
		rows, _ := m.deps.Pool.Query(ctx, `UPDATE uptime.alert_deliveries d SET attempts = d.attempts + 1, next_attempt_at = now() + $1::interval
			FROM (SELECT x.id, c.url FROM uptime.alert_deliveries x JOIN uptime.alert_channels c ON c.id = x.channel_id
				WHERE x.status = 'pending' AND x.next_attempt_at <= now() ORDER BY x.next_attempt_at LIMIT $2 FOR UPDATE OF x SKIP LOCKED) c
			WHERE d.id = c.id RETURNING d.id::text, d.channel_type, c.url, d.payload, d.attempts`, alertLease, alertBatch)
		type job struct {
			id, typ, url string
			msg          notify.Message
			attempts     int
		}
		var jobs []job
		for rows.Next() {
			var j job
			if err := rows.Scan(&j.id, &j.typ, &j.url, &j.msg, &j.attempts); err != nil {
				rows.Close()
				return fmt.Errorf("scan delivery: %w", err)
			}
			jobs = append(jobs, j)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("claim deliveries: %w", err)
		}
		done := make(chan struct{}, len(jobs))
		for _, j := range jobs {
			go func() {
				defer func() { done <- struct{}{} }()
				u, err := m.sealer.Open(j.url)
				if err != nil {
					err = fmt.Errorf("%w: cannot decrypt the webhook URL (was PULSEWARD_SECRET_KEY changed?)", notify.ErrPermanent)
				} else {
					err = notify.Send(ctx, m.alerts, j.typ, u, j.msg)
				}
				m.finish(ctx, j.id, j.attempts, err)
			}()
		}
		for range jobs {
			<-done
		}
		if len(jobs) < alertBatch || ctx.Err() != nil {
			return nil
		}
	}
}

func (m *Module) finish(ctx context.Context, id string, attempts int, err error) {
	ctx = context.WithoutCancel(ctx)
	var dbErr error
	switch {
	case err == nil:
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE uptime.alert_deliveries SET status = 'sent', sent_at = now(), last_error = '' WHERE id = $1`, id)
	case attempts >= alertMaxAttempts || errors.Is(err, notify.ErrPermanent):
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE uptime.alert_deliveries SET status = 'failed', last_error = $2 WHERE id = $1`, id, notify.ErrText(err))
	default:
		_, dbErr = m.deps.Pool.Exec(ctx, `UPDATE uptime.alert_deliveries SET next_attempt_at = now() + $2::interval, last_error = $3 WHERE id = $1`,
			id, alertBackoff(attempts), notify.ErrText(err))
	}
	if dbErr != nil {
		m.deps.Log.Error("record uptime delivery", "delivery", id, "err", dbErr)
	}
}

// checkName validates a required display name of at most n characters.
func checkName(bad map[string]string, field, v string, n int) {
	if v == "" {
		bad[field] = "is required"
	} else if utf8.RuneCountInString(v) > n {
		bad[field] = fmt.Sprintf("must be at most %d characters", n)
	}
}
