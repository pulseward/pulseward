// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/safehttp"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Custom domains for status pages. A page's domain (CNAME to this instance) serves the page at its
// root through kernel.HostClaimer and internal/webui. A reverse proxy with on-demand TLS asks
// GET /api/v1/uptime/public/domains/check?domain= before getting a certificate (200 = a page has
// it), so one proxy config covers every page's domain. "Check domain" in the dashboard fetches
// the instance marker through the domain to tell whether DNS and the proxy already work.
//
//	GET  /api/v1/uptime/public/domains/check?domain=  -> 200 | 404          public (proxy "ask")
//	GET  /api/v1/uptime/public/domains/marker         -> text               public
//	POST /status-pages/{id}/domain-check               -> {ok, message}      uptime.statuspages.manage

const (
	hostTTL      = 30 * time.Second // other instances see a changed domain within this
	hostCacheMax = 10000            // cached hosts (unknown ones too); cleared when full
)

// hostCache maps a host to its page slug ("" = no page) for hostTTL.
type hostCache struct {
	mu sync.Mutex
	m  map[string]hostEntry
}

type hostEntry struct {
	slug string
	at   time.Time
}

func (c *hostCache) get(host string, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[host]
	if !ok || now.Sub(e.at) > hostTTL {
		return "", false
	}
	return e.slug, true
}

func (c *hostCache) put(host, slug string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= hostCacheMax {
		c.m = map[string]hostEntry{} // ponytail: everyone misses once; LRU if random Host headers ever matter
	}
	c.m[host] = hostEntry{slug, now}
}

func (c *hostCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m = nil
}

// pageForHost returns the slug of the page whose domain is host, or "".
func (m *Module) pageForHost(ctx context.Context, host string) (string, error) {
	// Any Host header on any path lands here: only a name a page could have reaches the cache and DB.
	if h := host; host == "" || m.checkDomain(&h) != "" || h != host {
		return "", nil
	}
	now := time.Now()
	if slug, ok := m.hosts.get(host, now); ok {
		return slug, nil
	}
	var slug string
	err := m.deps.Pool.QueryRow(ctx, `SELECT slug FROM uptime.status_pages WHERE domain = $1`, host).Scan(&slug)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("page for host: %w", err)
	}
	m.hosts.put(host, slug, now)
	return slug, nil
}

// ClaimHost implements kernel.HostClaimer: a page's domain shows that page (published or not; an
// unpublished one shows "not found") and nothing else of the instance.
func (m *Module) ClaimHost(ctx context.Context, host string) (kernel.CustomHost, bool, error) {
	slug, err := m.pageForHost(ctx, host)
	if err != nil || slug == "" {
		return kernel.CustomHost{}, false, err
	}
	return kernel.CustomHost{Page: "/status/" + slug, Allow: []string{"/api/v1/uptime/public/"}, Paths: []string{"/history"}}, true, nil
}

var hostLabelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// checkDomain normalizes *d (lowercase, without scheme, path and trailing dot) and returns a
// field message when it is not a usable hostname. "" stays "" (no domain).
func (m *Module) checkDomain(d *string) string {
	s := strings.ToLower(strings.TrimSpace(*d))
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	s = strings.TrimSuffix(strings.TrimSuffix(s, "/"), ".")
	*d = s
	if s == "" {
		return ""
	}
	const msg = "must be a hostname such as status.example.com"
	labels := strings.Split(s, ".")
	if len(s) > 253 || len(labels) < 2 || net.ParseIP(s) != nil || strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return msg
	}
	for _, l := range labels {
		if !hostLabelRe.MatchString(l) {
			return msg
		}
	}
	if s == m.ownHost {
		return "is this instance's own address; use a separate hostname for the page"
	}
	return ""
}

// newDomain returns a field message when a page must not take domain: a claimed host serves nothing
// but its page, so never the host the dashboard is used on, which without a public
// PULSEWARD_BASE_URL is not even known. Domains saved earlier stay.
func (m *Module) newDomain(r *http.Request, domain string) string {
	ip := net.ParseIP(m.ownHost)
	if m.ownHost == "" || m.ownHost == "localhost" || strings.HasSuffix(m.ownHost, ".localhost") || ip != nil && ip.IsLoopback() {
		return "needs PULSEWARD_BASE_URL to be this instance's public address first"
	}
	// The forwarded host may come from the client, but can only refuse the client's own request.
	for _, h := range append([]string{r.Host}, strings.Split(strings.Join(r.Header.Values("X-Forwarded-Host"), ","), ",")...) {
		h = strings.TrimSpace(h)
		if host, _, err := net.SplitHostPort(h); err == nil {
			h = host
		}
		if strings.EqualFold(strings.TrimSuffix(h, "."), domain) {
			return "is an address of this instance; use a separate hostname for the page"
		}
	}
	return ""
}

// marker identifies this instance (all instances sharing PULSEWARD_SECRET_KEY) to "Check domain".
func newMarker(s sealer) string {
	key := s.key
	if key == nil {
		key = make([]byte, 32)
		_, _ = rand.Read(key)
	}
	h := hmac.New(sha256.New, key)
	h.Write([]byte("pulseward/uptime/domain-marker"))
	return "pulseward-" + hex.EncodeToString(h.Sum(nil))[:32]
}

func (m *Module) registerDomainAPI(r *kernel.Router) {
	r.Public("GET", "/public/domains/check", func(w http.ResponseWriter, r *http.Request) error {
		d := r.URL.Query().Get("domain")
		if m.checkDomain(&d) != "" {
			return kernel.Errorf(http.StatusNotFound, "not_found", "Unknown domain.")
		}
		slug, err := m.pageForHost(r.Context(), d)
		if err != nil {
			return err
		}
		if slug == "" {
			return kernel.Errorf(http.StatusNotFound, "not_found", "Unknown domain.")
		}
		w.WriteHeader(http.StatusOK)
		return nil
	})
	r.Public("GET", "/public/domains/marker", func(w http.ResponseWriter, _ *http.Request) error {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, m.marker)
		return nil
	})
	r.OrgWide("POST", "/status-pages/{id}/domain-check", "uptime.statuspages.manage", m.domainCheck)
}

func (m *Module) domainCheck(w http.ResponseWriter, r *http.Request) error {
	p, err := m.loadPage(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if p.Domain == "" {
		return kernel.Invalid(map[string]string{"domain": "set and save a domain first"})
	}
	ok, msg := m.probeDomain(r.Context(), p.Domain)
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"ok": ok, "message": msg})
	return nil
}

// probeDomain fetches the marker through domain, over HTTPS and, when that fails, over HTTP.
func (m *Module) probeDomain(ctx context.Context, domain string) (bool, string) {
	client := safehttp.New(safehttp.Options{AllowPrivate: m.checks.allowPrivate, Timeout: 8 * time.Second})
	fetch := func(scheme string) (bool, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, (&url.URL{Scheme: scheme, Host: domain, Path: "/api/v1/uptime/public/domains/marker"}).String(), nil)
		if err != nil {
			return false, err
		}
		res, err := client.Do(req)
		if err != nil {
			return false, err
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(res.Body, 256))
		return res.StatusCode == http.StatusOK && strings.TrimSpace(string(b)) == m.marker, nil
	}
	mine, err := fetch("https")
	switch {
	case err == nil && mine:
		return true, fmt.Sprintf("%s reaches this instance over HTTPS. The page is live at https://%s/ (once published).", domain, domain)
	case err == nil:
		return false, fmt.Sprintf("%s answers over HTTPS, but not from this Pulseward instance. Check that its DNS record points to this instance and that the proxy forwards the domain here.", domain)
	}
	httpsErr := cut(err.Error(), 200)
	if mine, err := fetch("http"); err == nil && mine {
		return false, fmt.Sprintf("%s reaches this instance over HTTP, but HTTPS failed (%s). Set up the proxy's certificate (on-demand TLS, see below) and check again.", domain, httpsErr)
	}
	return false, fmt.Sprintf("%s is not reachable yet (%s). Check its DNS record (changes can take a while) and the proxy setup.", domain, httpsErr)
}
