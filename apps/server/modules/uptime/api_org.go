// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Organising monitors, org-wide:
//
//	GET  /tags                                  -> {tags: [{name, color, count}]}          uptime.monitors.view
//	POST /monitors/bulk {ids, action}           -> {affected}  pause|resume|delete|check   uptime.monitors.manage
//	     add_channels|remove_channels with channelIds -> {affected, skipped} (see channelChange)
//	     edit with settings {interval?, timeout?, retries?, retryInterval?, resendEvery?, addTags?, removeTags?}
//	     -> {affected, skipped} (see settingsChange, tagChange; only the fields sent change)
//	GET  /monitors/export                       -> pulseward-uptime JSON (no secrets)      uptime.monitors.view
//	POST /monitors/import[?dryRun=true] {project, data}
//	     -> {created, monitors, skipped, notes, channels, dryRun}                         uptime.monitors.manage
//	     data: a Pulseward export or an Uptime Kuma backup (monitorList, notificationList); at most
//	     5 MB, 500 monitors. monitors: [{id, name, type, paused, pushPath, pushUrl}] created,
//	     skipped: monitors not created (every failing field), notes: what was imported only in part
//	     (both [{name, reason}]), channels: notification channels created from Kuma notifications.
//	     A monitor lacking a required secret (none are exported) is created paused with a note;
//	     a group missing from the file is looked up by name in the project. dryRun validates the
//	     same way and stores nothing (no ids).
func (m *Module) registerOrgAPI(r *kernel.Router) {
	const view, manage = "uptime.monitors.view", "uptime.monitors.manage"
	r.OrgWide("GET", "/tags", view, m.listTags)
	r.OrgWide("POST", "/monitors/bulk", manage, m.bulk)
	r.OrgWide("GET", "/monitors/export", view, m.export)
	r.OrgWide("POST", "/monitors/import", manage, m.importMonitors)
}

// Tags: monitors store names; an org gives each a colour (set when a monitor is saved with one).

var tagPalette = []string{"#2563eb", "#059669", "#d97706", "#dc2626", "#7c3aed", "#0891b2", "#db2777", "#4b5563"}

func colorOf(colors map[string]string, name string) string {
	if c, ok := colors[name]; ok {
		return c
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(name)))
	return tagPalette[h.Sum32()%uint32(len(tagPalette))]
}

func (m *Module) tagColors(ctx context.Context) (map[string]string, error) {
	rows, _ := m.deps.Pool.Query(ctx, `SELECT name, color FROM uptime.tags WHERE org_id = $1`, kernel.OrgFrom(ctx).ID)
	out := map[string]string{}
	var name, color string
	_, err := pgx.ForEachRow(rows, []any{&name, &color}, func() error { out[name] = color; return nil })
	if err != nil {
		return nil, fmt.Errorf("tag colours: %w", err)
	}
	return out, nil
}

func (m *Module) saveTagColors(ctx context.Context, tags []tagJSON) error {
	for _, t := range tags {
		if t.Color == "" {
			continue
		}
		if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO uptime.tags (org_id, name, color) VALUES ($1, $2, $3)
			ON CONFLICT (org_id, name) DO UPDATE SET color = EXCLUDED.color`, kernel.OrgFrom(ctx).ID, t.Name, t.Color); err != nil {
			return fmt.Errorf("save tag: %w", err)
		}
	}
	return nil
}

func (m *Module) listTags(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	colors, err := m.tagColors(ctx)
	if err != nil {
		return err
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT t, count(*)::int FROM uptime.monitors m, unnest(m.tags) t WHERE m.project_id = ANY($1)
		GROUP BY t ORDER BY lower(t)`, kernel.ProjectIDs(ctx))
	type tagCount struct {
		Name  string `json:"name"`
		Color string `json:"color"`
		Count int    `json:"count"`
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (tagCount, error) {
		var t tagCount
		err := row.Scan(&t.Name, &t.Count)
		t.Color = colorOf(colors, t.Name)
		return t, err
	})
	if err != nil {
		return fmt.Errorf("list tags: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"tags": nonNil(list)})
	return nil
}

func (m *Module) bulk(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var in struct {
		IDs        []string     `json:"ids"`
		Action     string       `json:"action"`
		ChannelIDs []string     `json:"channelIds"`
		Settings   bulkSettings `json:"settings"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if !slices.Contains([]string{"pause", "resume", "delete", "check", "add_channels", "remove_channels", "edit"}, in.Action) {
		return kernel.Invalid(map[string]string{"action": "must be pause, resume, delete, check, add_channels, remove_channels or edit"})
	}
	if in.Action == "edit" {
		if bad := in.Settings.check(); len(bad) > 0 {
			return kernel.Invalid(bad)
		}
	}
	if len(in.IDs) == 0 || len(in.IDs) > 500 {
		return kernel.Invalid(map[string]string{"ids": "choose 1 to 500 monitors"})
	}
	channels := in.Action == "add_channels" || in.Action == "remove_channels"
	if channels {
		in.ChannelIDs = slices.Compact(slices.Sorted(slices.Values(in.ChannelIDs)))
		bad := map[string]string{}
		if len(in.ChannelIDs) == 0 {
			bad["channelIds"] = "choose at least one channel"
		} else if in.Action == "add_channels" {
			if err := m.checkChannels(ctx, in.ChannelIDs, bad); err != nil {
				return err
			}
		}
		if len(bad) > 0 {
			return kernel.Invalid(bad)
		}
	}
	affected, skipped := 0, 0
	for _, id := range slices.Compact(slices.Sorted(slices.Values(in.IDs))) {
		cur, err := m.storedMonitor(ctx, id) // only the projects where the user manages monitors
		if errors.Is(err, errMonitorMissing) {
			continue
		}
		if err != nil {
			return err
		}
		switch in.Action {
		case "pause", "resume":
			err = m.setPaused(ctx, cur, in.Action == "pause")
		case "delete":
			err = m.deleteOne(ctx, cur)
		case "check":
			if cur.Type == "heartbeat" || cur.Type == "group" {
				continue
			}
			_, err = m.deps.Pool.Exec(ctx, `UPDATE uptime.monitors SET next_check_at = now() WHERE id = $1 AND NOT paused`, cur.ID)
		case "add_channels", "remove_channels":
			mode, ids, ok := channelChange(cur.NotifyMode, cur.ChannelIDs, in.Action == "add_channels", in.ChannelIDs)
			if !ok {
				skipped++
				continue
			}
			if _, err = m.deps.Pool.Exec(ctx, `UPDATE uptime.monitors SET notify_mode = $2, channel_ids = $3, updated_at = now() WHERE id = $1`, cur.ID, mode, ids); err == nil {
				m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.monitor.updated", OrgID: kernel.OrgFrom(ctx).ID, ProjectID: cur.ProjectID,
					TargetType: "uptime_monitor", TargetID: cur.ID, Meta: map[string]any{"name": cur.Name, "type": cur.Type, "target": target(cur),
						"bulk": true, "changes": map[string]any{"notifyMode": mode, "channelIds": ids}}})
			}
		case "edit":
			var ok bool
			if ok, err = m.bulkEdit(ctx, cur, in.Settings); err == nil && !ok {
				skipped++
				continue
			}
		}
		if err != nil {
			return err
		}
		affected++
	}
	res := map[string]any{"affected": affected}
	if channels || in.Action == "edit" {
		res["skipped"] = skipped
	}
	kernel.WriteJSON(w, http.StatusOK, res)
	return nil
}

// channelChange adds or removes channels on a monitor's own list and returns the new notify mode
// and list, or false when the monitor is left alone: adding skips monitors with notifications off
// (none) and lists that would exceed 20 channels, removing skips monitors without own channels.
// default + add = add (defaults plus these); add/only keep their mode. A list emptied by removing
// falls back to default (add) or none (only: it alerted only those channels).
func channelChange(mode string, cur []string, add bool, ids []string) (string, []string, bool) {
	if add {
		if mode == "none" {
			return "", nil, false
		}
		next := slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(cur), ids...))))
		if mode == "default" {
			mode, next = "add", slices.Clone(ids)
		}
		if len(next) > 20 {
			return "", nil, false
		}
		return mode, next, true
	}
	if mode != "add" && mode != "only" {
		return "", nil, false
	}
	next := slices.DeleteFunc(slices.Clone(cur), func(id string) bool { return slices.Contains(ids, id) })
	if len(next) == len(cur) {
		return "", nil, false
	}
	if len(next) == 0 {
		next = []string{}
		mode = map[string]string{"add": "default", "only": "none"}[mode]
	}
	return mode, next, true
}

// bulkSettings are the fields a bulk edit sets; nil = unchanged. Tags are added and removed
// by name, ignoring case.
type bulkSettings struct {
	Interval      *int     `json:"interval"`
	Timeout       *int     `json:"timeout"`
	Retries       *int     `json:"retries"`
	RetryInterval *int     `json:"retryInterval"`
	ResendEvery   *int     `json:"resendEvery"`
	AddTags       []string `json:"addTags"`
	RemoveTags    []string `json:"removeTags"`
}

// check validates the ranges every monitor type shares (validate's messages) and normalises the
// tag names; type-specific limits are settingsChange's.
func (s *bulkSettings) check() map[string]string {
	bad := map[string]string{}
	if s.Interval == nil && s.Timeout == nil && s.Retries == nil && s.RetryInterval == nil && s.ResendEvery == nil &&
		len(s.AddTags) == 0 && len(s.RemoveTags) == 0 {
		bad["settings"] = "choose at least one setting"
	}
	for field, list := range map[string]*[]string{"addTags": &s.AddTags, "removeTags": &s.RemoveTags} {
		in, tbad := make([]tagJSON, len(*list)), map[string]string{}
		for i, n := range *list {
			in[i].Name = n
		}
		*list = tagNames(validTags(in, tbad))
		if msg := tbad["tags"]; msg != "" {
			bad["settings."+field] = msg
		}
	}
	if s.Interval != nil {
		checkRange(bad, "settings.interval", *s.Interval, 20, 30*86400, "must be between 20 seconds and 30 days")
	}
	if s.Timeout != nil {
		checkRange(bad, "settings.timeout", *s.Timeout, 1, int(maxTimeout.Seconds()), fmt.Sprintf("must be between 1 and %d seconds", int(maxTimeout.Seconds())))
	}
	if s.Retries != nil {
		checkRange(bad, "settings.retries", *s.Retries, 0, 10, "must be between 0 and 10")
	}
	if s.RetryInterval != nil && *s.RetryInterval != 0 {
		checkRange(bad, "settings.retryInterval", *s.RetryInterval, 20, 86400, "must be 0 (automatic) or between 20 and 86400 seconds")
	}
	if s.ResendEvery != nil {
		checkRange(bad, "settings.resendEvery", *s.ResendEvery, 0, 1000, "must be between 0 (off) and 1000 checks")
	}
	return bad
}

// settingsChange returns the schedule fields of s that apply to a monitor, or false when the
// result is one validate would refuse (a check interval over a day or under the timeout, a
// heartbeat interval under a minute). Groups take none (no checks); heartbeats take retries,
// reminders and, without a cron schedule, the interval.
func settingsChange(cur monitor, s bulkSettings) (applied bulkSettings, ok bool) {
	switch cur.Type {
	case "group":
		return applied, true
	case "heartbeat":
		if cur.Config.Cron == "" {
			applied.Interval = s.Interval
		}
		if applied.Interval != nil && *applied.Interval < 60 {
			return bulkSettings{}, false
		}
	default:
		applied.Interval, applied.Timeout, applied.RetryInterval = s.Interval, s.Timeout, s.RetryInterval
		iv, to := cur.Interval, cur.Timeout
		if applied.Interval != nil {
			iv = *applied.Interval
		}
		if applied.Timeout != nil {
			to = *applied.Timeout
		}
		if iv > 86400 || to > iv {
			return bulkSettings{}, false
		}
	}
	applied.Retries, applied.ResendEvery = s.Retries, s.ResendEvery
	return applied, true
}

// bulkEdit applies a bulk edit to one monitor and reports whether it changed. Only the applying
// fields are written, so a save of other fields in the meantime is kept; the WHERE re-checks what
// settingsChange checked on the read copy (timeout within the interval, no cron schedule), and
// the row lock keeps a concurrent tag change from being lost.
func (m *Module) bulkEdit(ctx context.Context, cur monitor, s bulkSettings) (bool, error) {
	applied, ok := settingsChange(cur, s)
	if !ok {
		return false, nil
	}
	changes := map[string]any{}
	for k, v := range map[string]*int{"interval": applied.Interval, "timeout": applied.Timeout, "retries": applied.Retries,
		"retryInterval": applied.RetryInterval, "resendEvery": applied.ResendEvery} {
		if v != nil {
			changes[k] = *v
		}
	}
	next := cur
	if applied.Interval != nil {
		next.Interval = *applied.Interval
	}
	due, err := m.heartbeatDue(ctx, cur, next) // a heartbeat's deadline follows a new interval
	if err != nil {
		return false, err
	}
	changed := false
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var tags []string // nil = unchanged
		if len(s.AddTags) > 0 || len(s.RemoveTags) > 0 {
			var curTags []string
			if err := tx.QueryRow(ctx, `SELECT tags FROM uptime.monitors WHERE id = $1 FOR UPDATE`, cur.ID).Scan(&curTags); err != nil {
				return fmt.Errorf("monitor tags: %w", err)
			}
			nextTags, tagsChanged, fits := tagChange(curTags, s.AddTags, s.RemoveTags)
			if !fits {
				return nil
			}
			if tagsChanged {
				tags, changes["tags"] = nextTags, nextTags
			}
		}
		if len(changes) == 0 {
			return nil
		}
		// A check's shorter interval applies at once, a longer one from the next check.
		tag, err := tx.Exec(ctx, `UPDATE uptime.monitors SET interval_s = coalesce($2::int, interval_s), timeout_s = coalesce($3::int, timeout_s),
				retries = coalesce($4::int, retries), retry_interval_s = coalesce($5::int, retry_interval_s),
				resend_every = coalesce($6::int, resend_every), tags = coalesce($8::text[], tags), updated_at = now(),
				next_check_at = CASE WHEN $2::int IS NULL OR $2::int = interval_s THEN next_check_at
					WHEN type = 'heartbeat' THEN coalesce($7, next_check_at)
					WHEN $2::int > interval_s THEN next_check_at
					ELSE LEAST(next_check_at, now() + make_interval(secs => $2::int)) END
			WHERE id = $1
				AND (type IN ('heartbeat', 'group') OR coalesce($3::int, timeout_s) <= coalesce($2::int, interval_s))
				AND (type <> 'heartbeat' OR $2::int IS NULL OR coalesce(config->>'cron', '') = '')`,
			cur.ID, applied.Interval, applied.Timeout, applied.Retries, applied.RetryInterval, applied.ResendEvery, due, tags)
		if err != nil {
			return fmt.Errorf("bulk edit monitor: %w", err)
		}
		changed = tag.RowsAffected() > 0
		return nil
	})
	if err != nil || !changed {
		return false, err
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.monitor.updated", OrgID: kernel.OrgFrom(ctx).ID, ProjectID: cur.ProjectID,
		TargetType: "uptime_monitor", TargetID: cur.ID, Meta: map[string]any{"name": cur.Name, "type": cur.Type, "target": target(cur),
			"bulk": true, "changes": changes}})
	return true, nil
}

// tagChange removes and adds tag names (ignoring case, kept in order, new ones at the end):
// changed = the list differs, ok = false when it would exceed 20 tags.
func tagChange(cur, add, remove []string) (next []string, changed, ok bool) {
	next = slices.DeleteFunc(slices.Clone(cur), func(t string) bool {
		return slices.ContainsFunc(remove, func(r string) bool { return strings.EqualFold(r, t) })
	})
	for _, a := range add {
		if !slices.ContainsFunc(next, func(t string) bool { return strings.EqualFold(a, t) }) {
			next = append(next, a)
		}
	}
	return next, !slices.Equal(next, cur), len(next) <= 20
}

// exportMonitor is one monitor in a Pulseward export: settings without secrets or header values.
type exportMonitor struct {
	Name          string   `json:"name"`
	Description   string   `json:"description,omitempty"`
	Type          string   `json:"type"`
	Group         string   `json:"group,omitempty"` // name of the parent group monitor
	Tags          []string `json:"tags,omitempty"`
	Config        config   `json:"config"`
	Interval      int      `json:"interval"`
	Timeout       int      `json:"timeout"`
	Retries       int      `json:"retries"`
	RetryInterval int      `json:"retryInterval,omitempty"`
	ResendEvery   int      `json:"resendEvery,omitempty"`
	UpsideDown    bool     `json:"upsideDown,omitempty"`
	Paused        bool     `json:"paused,omitempty"`
	Project       string   `json:"project,omitempty"`
	NotifyMode    string   `json:"notifyMode,omitempty"`
	ChannelIDs    []string `json:"channelIds,omitempty"`
}

const exportFormat = "pulseward-uptime"

var (
	exportKeys = jsonKeys(reflect.TypeFor[exportMonitor]())
	configKeys = jsonKeys(reflect.TypeFor[config]())
)

// jsonKeys lists the lower-cased JSON names of a struct's fields (encoding/json matches them
// ignoring case).
func jsonKeys(t reflect.Type) map[string]bool {
	keys := map[string]bool{}
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name != "" && name != "-" {
			keys[strings.ToLower(name)] = true
		}
	}
	return keys
}

// unknownFields names every key of an export entry, top level and config, that no field
// takes, sorted (the strict decoder stops at the first one). Deeper ones are not listed.
func unknownFields(raw json.RawMessage) []string {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return nil
	}
	var out []string
	for k := range top {
		if !exportKeys[strings.ToLower(k)] {
			out = append(out, strconv.Quote(k))
		}
	}
	var cfg map[string]json.RawMessage
	if c, ok := top["config"]; ok && json.Unmarshal(c, &cfg) == nil {
		for k := range cfg {
			if !configKeys[strings.ToLower(k)] {
				out = append(out, strconv.Quote("config."+k))
			}
		}
	}
	slices.Sort(out)
	return out
}

func (m *Module) export(w http.ResponseWriter, r *http.Request) error {
	list, err := m.loadMonitors(r.Context(), "")
	if err != nil {
		return err
	}
	names := map[string]string{}
	for _, mo := range list {
		names[mo.ID] = mo.Name
	}
	out := make([]exportMonitor, 0, len(list))
	for _, mo := range list {
		e := exportMonitor{Name: mo.Name, Description: mo.Description, Type: mo.Type, Tags: tagNames(mo.Tags), Config: mo.Config, Interval: mo.Interval,
			Timeout: mo.Timeout, Retries: mo.Retries, RetryInterval: mo.RetryInterval, ResendEvery: mo.ResendEvery, UpsideDown: mo.UpsideDown,
			Paused: mo.Paused, Project: mo.Project, NotifyMode: mo.NotifyMode, ChannelIDs: mo.ChannelIDs}
		for i := range e.Config.Headers {
			e.Config.Headers[i].Value = ""
		}
		for _, h := range mo.Headers {
			e.Config.Headers = append(e.Config.Headers, header{Name: h.Name})
		}
		if mo.ParentID != nil {
			e.Group = names[*mo.ParentID]
		}
		out = append(out, e)
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="uptime-monitors-%s.json"`, time.Now().UTC().Format("20060102")))
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"format": exportFormat, "version": 1, "exportedAt": time.Now().UTC(), "monitors": out})
	return nil
}

// kumaMonitor is the part of an Uptime Kuma backup's monitorList entry that maps to Pulseward.
type kumaMonitor struct {
	ID                 int             `json:"id"`
	Name               string          `json:"name"`
	Description        string          `json:"description"`
	Type               string          `json:"type"`
	URL                string          `json:"url"`
	Method             string          `json:"method"`
	Body               string          `json:"body"`
	Headers            string          `json:"headers"` // JSON object as text
	Hostname           string          `json:"hostname"`
	Port               int             `json:"port"`
	Interval           int             `json:"interval"`
	RetryInterval      int             `json:"retryInterval"`
	ResendInterval     int             `json:"resendInterval"`
	MaxRetries         int             `json:"maxretries"`
	Timeout            float64         `json:"timeout"`
	UpsideDown         bool            `json:"upsideDown"`
	IgnoreTLS          bool            `json:"ignoreTls"`
	MaxRedirects       int             `json:"maxredirects"`
	StatusCodes        []string        `json:"accepted_statuscodes"`
	Keyword            string          `json:"keyword"`
	InvertKeyword      bool            `json:"invertKeyword"`
	JSONPath           string          `json:"jsonPath"`
	ExpectedValue      string          `json:"expectedValue"`
	DNSType            string          `json:"dns_resolve_type"`
	DNSServer          string          `json:"dns_resolve_server"`
	PushToken          string          `json:"pushToken"`
	Parent             *int            `json:"parent"`
	Active             json.RawMessage `json:"active"` // true/false or 1/0
	ExpiryNotification bool            `json:"expiryNotification"`
	AuthMethod         string          `json:"authMethod"`
	BasicUser          string          `json:"basic_auth_user"`
	BasicPass          string          `json:"basic_auth_pass"`
	ConnString         string          `json:"databaseConnectionString"`
	GRPCURL            string          `json:"grpcUrl"`
	GRPCService        string          `json:"grpcServiceName"`
	GRPCMethod         string          `json:"grpcMethod"`
	GRPCTLS            bool            `json:"grpcEnableTls"`
	SMTPSecurity       string          `json:"smtpSecurity"`
	Notifications      map[string]any  `json:"notificationIDList"` // {"<notification id>": true}
	Tags               []struct {
		Name  string `json:"name"`
		Color string `json:"color"`
		Value string `json:"value"`
	} `json:"tags"`
}

type importItem struct {
	in        monitorInput
	paused    bool
	pushToken string
	key       string // Kuma ID or our name, for parents
	parentKey string
	skip      string
	notes     []string // parts of the source monitor that were not imported
	kumaNotes []string // Kuma notification IDs the monitor alerted
}

// kumaNotification is an entry of an Uptime Kuma backup's notificationList; config is the
// notification's settings as a JSON string (an object is accepted too).
type kumaNotification struct {
	ID     int             `json:"id"`
	Name   string          `json:"name"`
	Active json.RawMessage `json:"active"`
	Config json.RawMessage `json:"config"`
}

// kumaChannelTypes maps Kuma notification types to notify channel types and the config field
// holding the webhook URL. Kuma "smtp" has no counterpart here: email channels hold recipients,
// which core/notify does not import.
var kumaChannelTypes = map[string][2]string{
	"webhook":    {"webhook", "webhookURL"},
	"slack":      {"slack", "slackwebhookURL"},
	"discord":    {"discord", "discordWebhookUrl"},
	"teams":      {"teams", "webhookUrl"},
	"GoogleChat": {"googlechat", "googleChatWebhookURL"},
}

type importNote struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// importKumaChannels creates a notification channel for each Kuma notification that a monitor
// in items alerts and whose type maps, and returns Kuma ID -> channel ID. Needs
// notify.channels.manage org-wide (else nothing is created and a note says why). Channels are
// created again on every import (no matching against existing ones).
func (m *Module) importKumaChannels(ctx context.Context, list []kumaNotification, items []importItem, dryRun bool) (map[string]string, []importNote, error) {
	used := map[string]bool{}
	for _, it := range items {
		if it.skip == "" {
			for _, id := range it.kumaNotes {
				used[id] = true
			}
		}
	}
	out, notes := map[string]string{}, []importNote{}
	var todo []kumaNotification
	for _, n := range list {
		if used[strconv.Itoa(n.ID)] {
			todo = append(todo, n)
		}
	}
	if len(todo) == 0 {
		return out, notes, nil
	}
	imp, ok := m.deps.Notify.(kernel.ChannelImporter)
	allowed := false
	if pr, _ := kernel.PrincipalFrom(ctx); ok && m.tenancy != nil {
		var err error
		if allowed, err = m.tenancy.Can(ctx, pr, "notify.channels.manage", kernel.OrgFrom(ctx), nil); err != nil {
			return nil, nil, fmt.Errorf("check channel permission: %w", err)
		}
	}
	for _, n := range todo {
		name := "Notification " + strconv.Quote(n.Name)
		var cfg map[string]any
		raw := n.Config
		var str string
		if json.Unmarshal(raw, &str) == nil {
			raw = []byte(str)
		}
		_ = json.Unmarshal(raw, &cfg)
		typ, _ := cfg["type"].(string)
		active := strings.TrimSpace(string(n.Active))
		target, maps := kumaChannelTypes[typ]
		url, _ := cfg[target[1]].(string)
		switch {
		case !maps && typ == "smtp":
			notes = append(notes, importNote{name, "email notifications are not imported; add an Email channel in Organization settings > Notifications"})
		case !maps:
			notes = append(notes, importNote{name, fmt.Sprintf("type %q has no Pulseward notification channel", typ)})
		case active == "false" || active == "0":
			notes = append(notes, importNote{name, "disabled in Uptime Kuma, not imported"})
		case !allowed:
			notes = append(notes, importNote{name, "not imported: creating notification channels needs the permission to manage them"})
		case strings.TrimSpace(url) == "":
			notes = append(notes, importNote{name, "has no webhook URL"})
		case dryRun:
			out[strconv.Itoa(n.ID)] = "" // would be imported
		default:
			chName := cmp(strings.TrimSpace(n.Name), typ)
			id, err := imp.ImportWebhook(ctx, kernel.OrgFrom(ctx), chName, target[0], strings.TrimSpace(url))
			if err != nil {
				notes = append(notes, importNote{name, "not imported: " + cut(err.Error(), 200)})
				continue
			}
			out[strconv.Itoa(n.ID)] = id
			if typ == "webhook" {
				if ct, _ := cfg["webhookContentType"].(string); ct != "" && ct != "json" {
					notes = append(notes, importNote{name, "imported as a Generic webhook: Pulseward sends its own JSON body, not Kuma's " + ct + " body"})
				}
			}
			m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "uptime.notify_channel.imported", OrgID: kernel.OrgFrom(ctx).ID,
				TargetType: "notify_channel", TargetID: id, Meta: map[string]any{"name": chName, "type": target[0], "source": "uptime-kuma"}})
		}
	}
	return out, notes, nil
}

const maxImport = 500

func (m *Module) importMonitors(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	dryRun := r.URL.Query().Get("dryRun") == "true"
	var in struct {
		Project string          `json:"project"`
		Data    json.RawMessage `json:"data"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 5<<20))
	read := kernel.BodyTimeout(w, r)
	err := dec.Decode(&in)
	read()
	if err != nil {
		return kernel.Errorf(http.StatusBadRequest, "bad_json", "Request body is not valid JSON (at most 5 MB): %v", err)
	}
	var data struct {
		Format           string             `json:"format"`
		Monitors         []json.RawMessage  `json:"monitors"`
		MonitorList      []kumaMonitor      `json:"monitorList"`
		NotificationList []kumaNotification `json:"notificationList"`
	}
	if err := json.Unmarshal(in.Data, &data); err != nil {
		return kernel.Invalid(map[string]string{"data": "is not a Pulseward export or an Uptime Kuma backup"})
	}
	var items []importItem
	var fieldNotes []importNote // unknown fields of a Pulseward export entry
	switch {
	case data.Format == exportFormat:
		for i, raw := range data.Monitors {
			var e exportMonitor
			strict := json.NewDecoder(bytes.NewReader(raw))
			strict.DisallowUnknownFields()
			if err := strict.Decode(&e); err != nil {
				e = exportMonitor{}
				if err := json.Unmarshal(raw, &e); err != nil {
					return kernel.Invalid(map[string]string{"data": fmt.Sprintf("monitors[%d]: %v", i, err)})
				}
				reason := strings.TrimPrefix(err.Error(), "json: ") + " ignored"
				if fields := unknownFields(raw); len(fields) > 0 {
					reason = "unknown fields " + strings.Join(fields, ", ") + " ignored"
				}
				fieldNotes = append(fieldNotes, importNote{e.Name, reason})
			}
			tags := make([]tagJSON, len(e.Tags))
			for i, t := range e.Tags {
				tags[i] = tagJSON{Name: t}
			}
			items = append(items, importItem{key: e.Name, parentKey: e.Group, paused: e.Paused, in: monitorInput{Project: in.Project, Name: e.Name,
				Description: e.Description, Type: e.Type, Config: inputConfig{config: e.Config, FollowRedirects: &e.Config.FollowRedirects},
				Tags: tags, Interval: e.Interval, Timeout: e.Timeout, Retries: e.Retries, RetryInterval: e.RetryInterval, ResendEvery: e.ResendEvery,
				UpsideDown: e.UpsideDown, NotifyMode: e.NotifyMode, ChannelIDs: e.ChannelIDs}})
		}
	case data.MonitorList != nil:
		for _, k := range data.MonitorList {
			items = append(items, fromKuma(k, in.Project))
		}
	default:
		return kernel.Invalid(map[string]string{"data": "is not a Pulseward export or an Uptime Kuma backup (no monitors or monitorList)"})
	}
	if len(items) > maxImport {
		return kernel.Invalid(map[string]string{"data": fmt.Sprintf("at most %d monitors per import", maxImport)})
	}
	channels, notes, err := m.importKumaChannels(ctx, data.NotificationList, items, dryRun)
	if err != nil {
		return err
	}
	notes = append(fieldNotes, notes...)
	type skipped = importNote
	skips := []skipped{}
	created := []importedJSON{}
	ids := map[string]string{} // key -> new monitor ID ("" in a dry run)
	groupNames := map[string]string{}
	for _, it := range items {
		if it.in.Type == "group" {
			groupNames[it.key] = it.in.Name
		}
	}
	project := pickProject(ctx, in.Project, map[string]string{})
	var dry *dryRunCount
	if dryRun {
		dry = &dryRunCount{}
	}
	// Groups first, so children can name them.
	slices.SortStableFunc(items, func(a, b importItem) int { return boolInt(b.in.Type == "group") - boolInt(a.in.Type == "group") })
	for _, it := range items {
		if it.skip != "" {
			skips = append(skips, skipped{it.in.Name, it.skip})
			continue
		}
		if it.parentKey != "" {
			id, ok := ids[it.parentKey]
			if !ok && project.ID != "" {
				// Not created by this import (already there, failed or not in the file): a group of
				// that name in the project.
				name := cmp(groupNames[it.parentKey], it.parentKey)
				err := m.deps.Pool.QueryRow(ctx, `SELECT id::text FROM uptime.monitors WHERE project_id = $1 AND type = 'group' AND name = $2
					ORDER BY created_at LIMIT 1`, project.ID, name).Scan(&id)
				switch {
				case errors.Is(err, pgx.ErrNoRows):
					it.notes = append(it.notes, fmt.Sprintf("group %q not found; imported without a group", name))
				case err != nil:
					return fmt.Errorf("find group: %w", err)
				}
			}
			if id != "" {
				it.in.ParentID = &id
			}
		}
		// Kuma alerts exactly the monitor's notifications: the imported ones become its only channels.
		linked := 0
		for _, k := range it.kumaNotes {
			if id, ok := channels[k]; ok {
				linked++
				if id != "" {
					it.in.ChannelIDs = append(it.in.ChannelIDs, id)
				}
			}
		}
		switch {
		case linked > 0 && dryRun: // the channels do not exist yet
		case linked > 0:
			it.in.NotifyMode = "only"
		case len(it.kumaNotes) > 0:
			it.notes = append(it.notes, "its Uptime Kuma notifications were not imported; it uses the default alert channels")
		}
		if err := m.keepKnownChannels(ctx, &it.in); err != nil {
			return err
		}
		var missing []string
		it.in.missing = &missing
		var mo monitorJSON
		if dryRun {
			_, _, _, err = m.prepare(ctx, it.in, nil, dry)
			mo = monitorJSON{Name: strings.TrimSpace(it.in.Name), Type: it.in.Type}
		} else {
			mo, _, err = m.create(ctx, it.in, nil, m.freePushToken(ctx, it.pushToken), true)
		}
		var apiErr *kernel.APIError
		if errors.As(err, &apiErr) {
			reason := apiErr.Message
			if len(apiErr.Fields) > 0 {
				var parts []string
				for _, f := range slices.Sorted(maps.Keys(apiErr.Fields)) {
					parts = append(parts, f+": "+apiErr.Fields[f])
				}
				reason = strings.Join(parts, "; ")
			}
			skips = append(skips, skipped{it.in.Name, reason})
			continue
		}
		if err != nil {
			return err
		}
		ids[it.key] = mo.ID
		if len(missing) > 0 { // create stored it paused
			for i, f := range missing {
				missing[i] = strings.TrimPrefix(f, "config.")
			}
			it.notes = append(it.notes, "created paused: enter "+strings.Join(missing, ", ")+" on the monitor page, then resume it")
		}
		for _, n := range it.notes {
			notes = append(notes, importNote{it.in.Name, n})
		}
		row := importedJSON{ID: mo.ID, Name: mo.Name, Type: mo.Type, Paused: it.paused || len(missing) > 0, PushPath: mo.PushPath}
		if mo.PushPath != "" && m.baseURL != "" {
			row.PushURL = m.baseURL + mo.PushPath
		}
		created = append(created, row)
		if it.paused && len(missing) == 0 && !dryRun {
			cur, err := m.storedMonitor(ctx, mo.ID)
			if err != nil {
				return err
			}
			if err := m.setPaused(ctx, cur, true); err != nil {
				return err
			}
		}
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"created": len(created), "monitors": created, "skipped": skips, "notes": notes,
		"channels": len(channels), "dryRun": dryRun})
	return nil
}

// importedJSON is a monitor an import created (or, in a dry run, would create).
type importedJSON struct {
	ID       string `json:"id,omitempty"` // empty in a dry run
	Name     string `json:"name"`
	Type     string `json:"type"`
	Paused   bool   `json:"paused"`
	PushPath string `json:"pushPath,omitempty"` // heartbeat
	PushURL  string `json:"pushUrl,omitempty"`  // heartbeat, with PULSEWARD_BASE_URL
}

// freePushToken returns an imported push token when it is valid and unused, else "" (a new one).
func (m *Module) freePushToken(ctx context.Context, token string) string {
	if len(token) < 8 || len(token) > 64 {
		return ""
	}
	var taken bool
	if err := m.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM uptime.monitors WHERE heartbeat_token = $1)`, token).Scan(&taken); err != nil || taken {
		return ""
	}
	return token
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// fromKuma maps an Uptime Kuma monitor to a MonitorInput; unsupported types are skipped.
func fromKuma(k kumaMonitor, project string) importItem {
	it := importItem{key: strconv.Itoa(k.ID), pushToken: k.PushToken}
	if k.Parent != nil {
		it.parentKey = strconv.Itoa(*k.Parent)
	}
	active := strings.TrimSpace(string(k.Active))
	it.paused = active == "false" || active == "0"
	for id, on := range k.Notifications {
		if on == true || on == 1.0 || on == "1" || on == "true" {
			it.kumaNotes = append(it.kumaNotes, id)
		}
	}
	slices.Sort(it.kumaNotes)
	in := monitorInput{Project: project, Name: k.Name, Description: k.Description, Interval: max(k.Interval, 20), Retries: min(k.MaxRetries, 10),
		ResendEvery: k.ResendInterval, UpsideDown: k.UpsideDown}
	if k.RetryInterval >= 20 && k.RetryInterval != k.Interval {
		in.RetryInterval = k.RetryInterval
	}
	in.Timeout = min(30, max(1, int(k.Timeout)), in.Interval)
	if k.Timeout == 0 {
		in.Timeout = min(10, in.Interval)
	}
	for _, t := range k.Tags {
		name := t.Name
		if t.Value != "" {
			name += ":" + t.Value
		}
		in.Tags = append(in.Tags, tagJSON{Name: name, Color: strings.ToLower(t.Color)})
	}
	c := &in.Config
	if k.ExpiryNotification {
		c.WarnDays = 14
	}
	switch k.Type {
	case "http", "keyword", "json-query":
		in.Type = "http"
		c.URL, c.Method, c.Body, c.StatusCodes, c.IgnoreTLS = k.URL, k.Method, k.Body, k.StatusCodes, k.IgnoreTLS
		follow := k.MaxRedirects > 0
		in.Config.FollowRedirects, c.MaxRedirects = &follow, min(k.MaxRedirects, 20)
		if k.Type == "keyword" {
			c.Keyword, c.KeywordAbsent = k.Keyword, k.InvertKeyword
		}
		if k.Type == "json-query" {
			c.JSONPath, c.JSONExpected = k.JSONPath, k.ExpectedValue
		}
		if k.Headers != "" {
			var hs map[string]any
			if json.Unmarshal([]byte(k.Headers), &hs) == nil {
				for name, v := range hs {
					c.Headers = append(c.Headers, header{Name: name, Value: fmt.Sprint(v)})
				}
				slices.SortFunc(c.Headers, func(a, b header) int { return strings.Compare(a.Name, b.Name) })
			}
		}
		if k.AuthMethod == "basic" || k.BasicUser != "" && k.AuthMethod == "" {
			c.AuthMethod, c.BasicUser, c.BasicPass = "basic", k.BasicUser, k.BasicPass
		}
	case "port":
		in.Type, c.Host, c.Port = "tcp", k.Hostname, k.Port
	case "ping":
		in.Type, c.Host = "ping", k.Hostname
	case "dns":
		in.Type, c.Host, c.RecordType, c.Resolver = "dns", k.Hostname, k.DNSType, k.DNSServer
		if k.Port != 0 && k.Port != 53 && k.DNSServer != "" {
			c.Resolver = fmt.Sprintf("%s:%d", k.DNSServer, k.Port)
		}
	case "push":
		in.Type, in.Interval, in.Timeout = "heartbeat", max(k.Interval, 60), 0
		c.GraceS = 0
	case "group":
		in.Type = "group"
	case "smtp":
		in.Type, c.Host, c.Port = "smtp", k.Hostname, k.Port
		switch strings.ToLower(k.SMTPSecurity) {
		case "secure", "smtps", "tls", "ssl":
			c.Security = "tls"
		case "nostarttls", "none", "plain":
			c.Security = "none"
		}
	case "grpc-keyword":
		in.Type, c.UseTLS = "grpc", k.GRPCTLS
		host, port, err := net.SplitHostPort(strings.TrimPrefix(strings.TrimPrefix(k.GRPCURL, "https://"), "http://"))
		if err != nil {
			it.skip = fmt.Sprintf("gRPC URL %q is not host:port", k.GRPCURL)
			break
		}
		c.Host = host
		c.Port, _ = strconv.Atoi(port) // invalid: 0, refused by validation
		note := fmt.Sprintf("imported as a gRPC health check of the server (grpc.health.v1.Health/Check); Uptime Kuma's call %s/%s is not made",
			cmp(k.GRPCService, "?"), cmp(k.GRPCMethod, "?"))
		if k.Keyword != "" {
			note += fmt.Sprintf(" and its keyword %q is not checked", k.Keyword)
		}
		it.notes = append(it.notes, note)
	case "postgres", "mysql", "redis":
		in.Type, c.ConnectionString = k.Type, k.ConnString
		if strings.HasPrefix(k.ConnString, "postgresql://") || strings.HasPrefix(k.ConnString, "postgres://") {
			in.Type = "postgres"
		}
	default:
		it.skip = fmt.Sprintf("type %q is not supported by Pulseward", k.Type)
	}
	it.in = in
	return it
}

func (m *Module) setBadge(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	cur, err := m.storedMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var token *string
	action := "uptime.monitor.badge_disabled"
	if in.Enabled {
		t := newToken()
		token, action = &t, "uptime.monitor.badge_enabled"
	}
	if _, err := m.deps.Pool.Exec(ctx, `UPDATE uptime.monitors SET badge_token = CASE WHEN $2::text IS NULL THEN NULL ELSE coalesce(badge_token, $2) END
		WHERE id = $1`, cur.ID, token); err != nil {
		return fmt.Errorf("badge: %w", err)
	}
	m.audit(ctx, action, cur.ProjectID, cur.ID, cur)
	out, err := m.loadMonitor(ctx, cur.ID)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"monitor": out})
	return nil
}

type pingJSON struct {
	ReceivedAt time.Time `json:"receivedAt"`
	Kind       string    `json:"kind"` // success | start | fail | log
	ExitCode   *int      `json:"exitCode"`
	DurationMs *int      `json:"durationMs"`
	Message    string    `json:"message"`
	Body       string    `json:"body"`
	Method     string    `json:"method"`
}

func (m *Module) listPings(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	mo, err := m.loadMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	before := time.Now().Add(time.Minute)
	if c := r.URL.Query().Get("before"); c != "" {
		if before, err = time.Parse(time.RFC3339Nano, c); err != nil {
			return kernel.Invalid(map[string]string{"before": "must be a cursor from nextCursor"})
		}
	}
	const limit = 50
	rows, _ := m.deps.Pool.Query(ctx, `SELECT received_at, kind, exit_code, duration_ms, message, body, method FROM uptime.pings
		WHERE monitor_id = $1 AND received_at < $2 ORDER BY received_at DESC LIMIT `+strconv.Itoa(limit), mo.ID, before)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pingJSON])
	if err != nil {
		return fmt.Errorf("list pings: %w", err)
	}
	var next *string
	if len(list) == limit {
		c := list[limit-1].ReceivedAt.Format(time.RFC3339Nano)
		next = &c
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"pings": nonNil(list), "nextCursor": next})
	return nil
}

// keepKnownChannels drops channel IDs that are not channels of this org (an export from another
// org); a monitor left without its own channels falls back to the defaults (only) or keeps them (add).
func (m *Module) keepKnownChannels(ctx context.Context, in *monitorInput) error {
	if len(in.ChannelIDs) == 0 {
		return nil
	}
	unknown, err := m.deps.Notify.ValidChannels(ctx, kernel.OrgFrom(ctx), in.ChannelIDs)
	if err != nil {
		return fmt.Errorf("validate channels: %w", err)
	}
	in.ChannelIDs = slices.DeleteFunc(in.ChannelIDs, func(id string) bool { return slices.Contains(unknown, id) })
	if len(in.ChannelIDs) == 0 && (in.NotifyMode == "add" || in.NotifyMode == "only") {
		in.NotifyMode = "default"
	}
	return nil
}
