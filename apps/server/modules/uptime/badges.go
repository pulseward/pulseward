package uptime

import (
	"errors"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

// Badges and metrics.
//
//	GET /api/v1/uptime/badge/{token}/status.svg[?label=]          public; the monitor's badge token
//	GET /api/v1/uptime/badge/{token}/uptime.svg?duration=24h|7d|30d|90d|1y
//	GET /api/v1/uptime/badge/{token}/response.svg                 average response time, 24h
//	GET /api/v1/uptime/badge/{token}/cert-exp.svg                 days until the certificate expires
//	GET /ingest/uptime/v1/metrics                                 Prometheus text; uptime ingest key (Bearer, Basic password or ?key=)
//
// A badge token is created per monitor on request (POST /monitors/{id}/badge) and shows only the
// monitor's name and the figure, like a status page. Metrics cover the key's project, with Uptime
// Kuma's metric names (monitor_status: 0 down, 1 up, 2 pending, 3 maintenance, 4 degraded).
func (m *Module) registerBadges(r *kernel.Router) {
	r.Public("GET", "/badge/{token}/{kind}", m.badge)
	r.IngestWith("GET", "/v1/metrics", keyFromRequest, m.metrics)
}

const (
	badgeGreen  = "#3d9a4a"
	badgeRed    = "#d6453d"
	badgeYellow = "#c79a14"
	badgeGrey   = "#8a8f98"
	badgeBlue   = "#2f6fb5"
)

// badgeSVG renders a flat two-part badge. Widths are estimated (Verdana 11px averages ~7px).
func badgeSVG(label, value, color string) []byte {
	lw, vw := len([]rune(label))*7+12, len([]rune(value))*7+12
	l, v := html.EscapeString(label), html.EscapeString(value)
	return fmt.Appendf(nil, `<svg xmlns="http://www.w3.org/2000/svg" width="%[1]d" height="20" role="img" aria-label="%[4]s: %[5]s">`+
		`<title>%[4]s: %[5]s</title><clipPath id="r"><rect width="%[1]d" height="20" rx="3"/></clipPath><g clip-path="url(#r)">`+
		`<rect width="%[2]d" height="20" fill="#555"/><rect x="%[2]d" width="%[3]d" height="20" fill="%[6]s"/></g>`+
		`<g fill="#fff" text-anchor="middle" font-family="Verdana,DejaVu Sans,sans-serif" font-size="11">`+
		`<text x="%[7]d" y="14">%[4]s</text><text x="%[8]d" y="14">%[5]s</text></g></svg>`,
		lw+vw, lw, vw, l, v, color, lw/2, lw+vw/2)
}

func (m *Module) badge(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	token, kind := r.PathValue("token"), strings.TrimSuffix(r.PathValue("kind"), ".svg")
	if len(token) > 64 {
		return errBadge
	}
	var id, name, status string
	var paused, maint bool
	var expires *time.Time
	err := m.deps.Pool.QueryRow(ctx, `SELECT m.id::text, m.name, m.status, m.paused, `+inMaintenance+`, m.tls_expires_at
		FROM uptime.monitors m WHERE m.badge_token = $1`, token).Scan(&id, &name, &status, &paused, &maint, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return errBadge
	}
	if err != nil {
		return fmt.Errorf("badge: %w", err)
	}
	label := cut(cmp(strings.TrimSpace(r.URL.Query().Get("label")), name), 40)
	var value, color string
	switch kind {
	case "status":
		value, color = map[string]string{"up": "up", "down": "down", "degraded": "degraded", "pending": "pending"}[status], map[string]string{"up": badgeGreen, "down": badgeRed, "degraded": badgeYellow}[status]
		switch {
		case paused:
			value, color = "paused", badgeGrey
		case maint:
			value, color = "maintenance", badgeBlue
		case color == "":
			color = badgeGrey
		}
	case "uptime":
		days := map[string]int{"24h": 1, "7d": 7, "30d": 30, "90d": 90, "1y": 365}
		dur := cmp(r.URL.Query().Get("duration"), "24h")
		n, ok := days[dur]
		if !ok {
			return kernel.Invalid(map[string]string{"duration": "must be 24h, 7d, 30d, 90d or 1y"})
		}
		var good, all int
		q := `SELECT coalesce(sum(up + degraded), 0)::int, coalesce(sum(up + down + degraded), 0)::int FROM uptime.daily_stats WHERE monitor_id = $1 AND day > (now() - make_interval(days => $2))::date`
		if n == 1 {
			q = `SELECT count(*) FILTER (WHERE status <> 0)::int, count(*)::int FROM uptime.check_results WHERE monitor_id = $1 AND checked_at > now() - make_interval(days => $2)`
		}
		if err := m.deps.Pool.QueryRow(ctx, q, id, n).Scan(&good, &all); err != nil {
			return fmt.Errorf("badge uptime: %w", err)
		}
		label = cut(cmp(strings.TrimSpace(r.URL.Query().Get("label")), "uptime "+dur), 40)
		value, color = "no data", badgeGrey
		if p := pct(good, all); p != nil {
			value = strconv.FormatFloat(*p, 'f', 2, 64) + "%"
			switch {
			case *p >= 99:
				color = badgeGreen
			case *p >= 95:
				color = badgeYellow
			default:
				color = badgeRed
			}
		}
	case "response":
		var avg *int
		if err := m.deps.Pool.QueryRow(ctx, `SELECT avg(response_ms)::int FROM uptime.check_results WHERE monitor_id = $1 AND checked_at > now() - interval '24 hours'`, id).Scan(&avg); err != nil {
			return fmt.Errorf("badge response: %w", err)
		}
		label = cut(cmp(strings.TrimSpace(r.URL.Query().Get("label")), "response time"), 40)
		value, color = "no data", badgeGrey
		if avg != nil {
			value, color = fmt.Sprintf("%d ms", *avg), badgeBlue
		}
	case "cert-exp":
		label = cut(cmp(strings.TrimSpace(r.URL.Query().Get("label")), "certificate"), 40)
		value, color = "no data", badgeGrey
		if expires != nil {
			days := int(time.Until(*expires).Hours() / 24)
			value = fmt.Sprintf("%d days", days)
			switch {
			case days < 0:
				value, color = "expired", badgeRed
			case days < 14:
				color = badgeYellow
			default:
				color = badgeGreen
			}
		}
	default:
		return errBadge
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=60")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	_, _ = w.Write(badgeSVG(label, value, color))
	return nil
}

var errBadge = kernel.Errorf(http.StatusNotFound, "not_found", "No badge here.")

// promLabel escapes a Prometheus label value.
func promLabel(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}

func (m *Module) metrics(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := kernel.ProjectFrom(ctx)
	rows, _ := m.deps.Pool.Query(ctx, `SELECT `+monitorCols+`, m.status, m.last_response_ms, m.tls_expires_at, coalesce((m.tls_info->>'valid')::boolean, true),
			`+inMaintenance+`,
			(SELECT CASE WHEN count(*) > 0 THEN count(*) FILTER (WHERE status <> 0)::float8 / count(*) END FROM uptime.check_results
				WHERE monitor_id = m.id AND checked_at > now() - interval '24 hours')
		FROM uptime.monitors m WHERE m.project_id = $1 AND NOT m.paused ORDER BY m.name, m.id`, p.ID)
	var b strings.Builder
	b.WriteString("# HELP monitor_status Monitor status: 0 down, 1 up, 2 pending, 3 maintenance, 4 degraded.\n# TYPE monitor_status gauge\n")
	var rt, cert, valid, up strings.Builder
	for rows.Next() {
		var mon monitor
		var status string
		var ms *int
		var exp *time.Time
		var certValid, maint bool
		var ratio *float64
		if err := rows.Scan(append(monitorPtrs(&mon), &status, &ms, &exp, &certValid, &maint, &ratio)...); err != nil {
			rows.Close()
			return fmt.Errorf("scan metrics: %w", err)
		}
		url, host := "", mon.Config.Host
		if mon.Type == "http" || mon.Type == "websocket" {
			url = mon.Config.URL
		}
		labels := fmt.Sprintf(`monitor_id="%s",monitor_name="%s",monitor_type="%s",monitor_url="%s",monitor_hostname="%s",monitor_port="%d",project="%s"`,
			mon.ID, promLabel(mon.Name), mon.Type, promLabel(url), promLabel(host), mon.Config.Port, promLabel(p.Slug))
		v := map[string]int{"down": 0, "up": 1, "pending": 2, "degraded": 4}[status]
		if maint {
			v = 3
		}
		fmt.Fprintf(&b, "monitor_status{%s} %d\n", labels, v)
		if ms != nil {
			fmt.Fprintf(&rt, "monitor_response_time{%s} %d\n", labels, *ms)
		}
		if exp != nil {
			fmt.Fprintf(&cert, "monitor_cert_days_remaining{%s} %d\n", labels, int(time.Until(*exp).Hours()/24))
			fmt.Fprintf(&valid, "monitor_cert_is_valid{%s} %d\n", labels, b2i(certValid && time.Now().Before(*exp)))
		}
		if ratio != nil {
			fmt.Fprintf(&up, "monitor_uptime_ratio{%s,window=\"24h\"} %g\n", labels, *ratio)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("metrics: %w", err)
	}
	b.WriteString("# HELP monitor_response_time Response time of the last check in ms.\n# TYPE monitor_response_time gauge\n" + rt.String())
	b.WriteString("# HELP monitor_cert_days_remaining Days until the certificate expires.\n# TYPE monitor_cert_days_remaining gauge\n" + cert.String())
	b.WriteString("# HELP monitor_cert_is_valid 1 if the certificate is valid.\n# TYPE monitor_cert_is_valid gauge\n" + valid.String())
	b.WriteString("# HELP monitor_uptime_ratio Share of passing checks (up or degraded) in the window.\n# TYPE monitor_uptime_ratio gauge\n" + up.String())
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
	return nil
}
