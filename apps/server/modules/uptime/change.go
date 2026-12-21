// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Content change monitors (type change) watch a web page or a file at a URL. The fetch is the
// http check (status codes, auth, headers, redirects, certificate), reading up to httpMaxBody.
// The compared content is the body, or only the value at jsonPath, with every match of the
// ignore patterns removed (timestamps, nonces). Its SHA-256 differing from the stored one is a
// change: the monitor stays up, record stores the change with a line diff in content_changes
// (keepChanges per monitor) and alerts content.changed. The first successful check only stores
// the baseline; test runs store nothing.

const (
	httpMaxBody = 10 << 20 // bytes read per http/change check (keyword, JSON path, hash)
	snapshotMax = 64 << 10 // text kept for the next diff
	diffMax     = 16 << 10 // characters of a stored diff
	keepChanges = 100
	maxIgnore   = 10
)

// content is what a change check compared.
type content struct {
	Hash string
	Size int64
	Text *string // the first snapshotMax bytes; nil for binary content
}

func (c *checker) change(ctx context.Context, m monitor) result {
	r := c.http(ctx, m)
	if r.Status == resDown {
		return r
	}
	b := r.body
	if m.Config.JSONPath != "" {
		v, _ := jsonPath(b, m.Config.JSONPath) // the http check failed if the path is missing
		b = []byte(v)
	}
	r.Content = compareContent(b, m.Config.Ignore)
	return r
}

// contentKey identifies what a change monitor compares: its config without the settings that only
// judge the response.
func contentKey(c config) string {
	c.StatusCodes, c.Keyword, c.KeywordAbsent, c.KeywordIgnoreCase, c.JSONOp, c.JSONExpected = nil, "", false, false, "", ""
	c.MaxResponseMs, c.WarnDays, c.IgnoreTLS = 0, 0, false
	b, _ := json.Marshal(c)
	return string(b)
}

// compareContent removes the ignored matches and hashes the rest.
func compareContent(b []byte, ignore []string) *content {
	for _, p := range ignore {
		if re, err := regexp.Compile(p); err == nil { // validated on save
			b = re.ReplaceAll(b, nil)
		}
	}
	sum := sha256.Sum256(b)
	ct := &content{Hash: hex.EncodeToString(sum[:]), Size: int64(len(b))}
	if utf8.Valid(b) && !bytes.ContainsRune(b, 0) {
		t := strings.ToValidUTF8(string(b[:min(len(b), snapshotMax)]), "") // drops a rune cut in half
		ct.Text = &t
	}
	return ct
}

// validIgnore checks the ignore patterns (Go RE2 syntax: linear time, no backtracking).
func validIgnore(bad map[string]string, patterns []string) {
	if len(patterns) > maxIgnore {
		bad["config.ignore"] = fmt.Sprintf("at most %d patterns", maxIgnore)
		return
	}
	for _, p := range patterns {
		if len(p) > 500 {
			bad["config.ignore"] = "a pattern must be at most 500 characters"
			return
		}
		if _, err := regexp.Compile(p); err != nil {
			bad["config.ignore"] = fmt.Sprintf("%q is not a valid regular expression", cut(p, 60))
			return
		}
	}
}

// lineDiff lists the changed lines between a and b ("- " removed, "+ " added, "  " context) and
// counts them.
// ponytail: one block from the first to the last differing line (common prefix and suffix
// trimmed), not a minimal diff: separate edits far apart show as one block with the lines
// between. Ignore patterns keep that small; use a Myers diff if it gets noisy.
func lineDiff(a, b string) (diff string, added, removed int) {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	p := 0
	for p < len(x) && p < len(y) && x[p] == y[p] {
		p++
	}
	s := 0
	for s < len(x)-p && s < len(y)-p && x[len(x)-1-s] == y[len(y)-1-s] {
		s++
	}
	var sb strings.Builder
	write := func(prefix string, lines []string) {
		for _, l := range lines {
			sb.WriteString(prefix + l + "\n")
		}
	}
	write("  ", x[max(0, p-2):p])
	write("- ", x[p:len(x)-s])
	write("+ ", y[p:len(y)-s])
	write("  ", x[len(x)-s:min(len(x), len(x)-s+2)])
	return cut(strings.TrimSuffix(sb.String(), "\n"), diffMax), len(y) - s - p, len(x) - s - p
}

// noteChange runs inside record: it stores new content and, if there was content before, the
// change. It returns the alert to send, or nil for the baseline and unchanged content.
func noteChange(ctx context.Context, tx pgx.Tx, mon monitor, oldHash, oldText *string, ct *content, now time.Time) (*pendingAlert, error) {
	if oldHash != nil && *oldHash == ct.Hash {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE uptime.monitors SET content_hash = $2, content = $3 WHERE id = $1`, mon.ID, ct.Hash, ct.Text); err != nil {
		return nil, fmt.Errorf("store content: %w", err)
	}
	if oldHash == nil {
		return nil, nil
	}
	var diff string
	var added, removed int
	if ct.Text != nil && oldText != nil {
		diff, added, removed = lineDiff(*oldText, *ct.Text)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO uptime.content_changes (monitor_id, detected_at, added, removed, diff, size_bytes) VALUES ($1, $2, $3, $4, $5, $6)`,
		mon.ID, now, added, removed, diff, ct.Size); err != nil {
		return nil, fmt.Errorf("insert change: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM uptime.content_changes WHERE monitor_id = $1 AND id NOT IN
		(SELECT id FROM uptime.content_changes WHERE monitor_id = $1 ORDER BY detected_at DESC LIMIT `+fmt.Sprint(keepChanges)+`)`, mon.ID); err != nil {
		return nil, fmt.Errorf("trim changes: %w", err)
	}
	cause := fmt.Sprintf("Content changed (%d bytes)", ct.Size)
	if diff != "" {
		cause = fmt.Sprintf("%d lines added, %d removed:\n%s", added, removed, cut(diff, 600))
	}
	return &pendingAlert{"content_changed", incidentInfo{Cause: cause, StartedAt: now}}, nil
}

type changeJSON struct {
	ID         string    `json:"id"`
	DetectedAt time.Time `json:"detectedAt"`
	Added      int       `json:"added"`
	Removed    int       `json:"removed"`
	Diff       string    `json:"diff"`
	SizeBytes  int64     `json:"sizeBytes"`
}

// listChanges: GET /monitors/{id}/changes -> {changes} (newest first, at most keepChanges).
func (m *Module) listChanges(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	mo, err := m.loadMonitor(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, detected_at, added, removed, diff, size_bytes FROM uptime.content_changes
		WHERE monitor_id = $1 ORDER BY detected_at DESC`, mo.ID)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[changeJSON])
	if err != nil {
		return fmt.Errorf("list changes: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"changes": nonNil(list)})
	return nil
}
