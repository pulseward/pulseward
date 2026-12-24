// SPDX-License-Identifier: AGPL-3.0-only

package notifications

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// pushService stands in for the browsers' push services: it counts requests per endpoint path and
// answers codes[path] (201 by default).
type pushService struct {
	mu    sync.Mutex
	hits  map[string]int
	codes map[string]int
}

func (s *pushService) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

func (s *pushService) answer(path string, code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.codes[path] = code
}

func setupPush(t *testing.T) (*env, *pushService) {
	t.Helper()
	t.Setenv("PULSEWARD_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	s := &pushService{hits: map[string]int{}, codes: map[string]int{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.hits[r.URL.Path]++
		w.WriteHeader(max(s.codes[r.URL.Path], http.StatusCreated))
	}))
	t.Cleanup(srv.Close)
	prev := newClient
	newClient = func() *http.Client { // every host leads to srv; safehttp refuses loopback
		return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test server
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
			}}}
	}
	t.Cleanup(func() { newClient = prev })
	return setup(t), s
}

func (e *env) session(user string) string {
	e.t.Helper()
	var id string
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO auth.sessions (user_id, token_hash, expires_at, method)
		VALUES ($1, sha256($2::text::bytea), now() + interval '1 day', 'password') RETURNING id::text`, user, uniq()).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) sql(q string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), q, args...); err != nil {
		e.t.Fatal(err)
	}
}

// as calls the API with a session.
func (e *env) as(method, path, user, session string, body any, code int) []byte {
	e.t.Helper()
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(method, "/api/v1/notifications/push"+path, bytes.NewReader(b))
	r.Header.Set("X-Requested-With", "pulseward")
	r.Header.Set("X-Test-User", user)
	r.Header.Set("X-Test-Session", session)
	r.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	if rec.Code != code {
		e.t.Fatalf("%s %s: %d %s, want %d", method, path, rec.Code, rec.Body, code)
	}
	return rec.Body.Bytes()
}

func subscription(path string) map[string]any {
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	b64 := base64.RawURLEncoding
	return map[string]any{"endpoint": "https://push.example.com" + path, "expirationTime": nil,
		"keys": map[string]string{"p256dh": b64.EncodeToString(k.PublicKey().Bytes()), "auth": b64.EncodeToString(make([]byte, 16))}}
}

func (e *env) devices(user, session string) (out []deviceJSON) {
	e.t.Helper()
	var r struct {
		PublicKey string
		Devices   []deviceJSON
	}
	if err := json.Unmarshal(e.as("GET", "", user, session, nil, 200), &r); err != nil || r.PublicKey == "" {
		e.t.Fatalf("devices: %v, key %q", err, r.PublicKey)
	}
	return r.Devices
}

func TestPushDevices(t *testing.T) {
	e, s := setupPush(t)
	alice, bob := e.user("Alice"), e.user("Bob")
	sa, sb := e.session(alice), e.session(bob)
	pa := "/" + uniq()
	sub := subscription(pa)

	if b := e.as("POST", "", alice, sa, map[string]any{"endpoint": "https://10.0.0.1/x"}, 422); !strings.Contains(string(b), "endpoint") {
		t.Errorf("private endpoint: %s", b)
	}
	// Renewing never turns push on by itself.
	if b := e.as("POST", "/renew", alice, sa, sub, 200); !strings.Contains(string(b), "false") {
		t.Errorf("renewed an unknown browser: %s", b)
	}
	e.as("POST", "", alice, sa, sub, 201)
	e.as("POST", "", alice, sa, sub, 201) // again: still one device
	d := e.devices(alice, sa)
	if len(d) != 1 || !d[0].Current || d[0].Label != "Chrome on Android" {
		t.Fatalf("devices %+v", d)
	}
	var stored string
	_ = e.pool.QueryRow(context.Background(), `SELECT encode(sealed, 'escape') FROM notifications.push_subscriptions WHERE id = $1`, d[0].ID).Scan(&stored)
	if stored == "" || strings.Contains(stored, "push.example.com") {
		t.Error("the endpoint is stored in clear text")
	}

	// Another user reaches nothing of it, not even from the same browser.
	id := "/" + d[0].ID
	if len(e.devices(bob, sb)) != 0 {
		t.Error("bob sees alice's device")
	}
	e.as("PUT", id, bob, sb, map[string]bool{"hideDetails": true}, 404)
	e.as("DELETE", id, bob, sb, nil, 404)
	e.as("POST", id+"/test", bob, sb, nil, 404)
	if b := e.as("POST", "/renew", bob, sb, sub, 200); !strings.Contains(string(b), "false") {
		t.Errorf("bob took over the subscription: %s", b)
	}
	e.req("GET", "/api/v1/notifications/push", alice, nil, 403, true) // no API tokens

	if b := e.as("POST", id+"/test", alice, sa, nil, 200); !strings.Contains(string(b), `"ok":true`) || s.count(pa) != 1 {
		t.Errorf("test: %s, %d requests", b, s.count(pa))
	}
	e.as("PUT", id, alice, sa, map[string]bool{"hideDetails": true}, 204)

	// Signed out: gone from the list, nothing sent. Signing in again in that browser brings it back, settings kept.
	e.sql(`UPDATE auth.sessions SET revoked_at = now() WHERE id = $1`, sa)
	again := e.session(alice)
	if len(e.devices(alice, again)) != 0 {
		t.Error("signed-out device listed")
	}
	if b := e.as("POST", id+"/test", alice, again, nil, 200); !strings.Contains(string(b), "no signed-in device") || s.count(pa) != 1 {
		t.Errorf("signed-out test: %s, %d requests", b, s.count(pa))
	}
	e.as("POST", "/renew", alice, again, sub, 200)
	if d = e.devices(alice, again); len(d) != 1 || !d[0].HideDetails || !d[0].Current {
		t.Errorf("renewed %+v", d)
	}
	// An endpoint the browser changed replaces the old one.
	pb := "/" + uniq()
	e.as("POST", "/renew", alice, again, subscription(pb), 200)
	if d = e.devices(alice, again); len(d) != 1 {
		t.Fatalf("changed endpoint %+v", d)
	}
	// The push service says the subscription is gone: the device goes too.
	s.answer(pb, 410)
	if b := e.as("POST", "/"+d[0].ID+"/test", alice, again, nil, 200); !strings.Contains(string(b), "has ended") {
		t.Errorf("gone: %s", b)
	}
	if len(e.devices(alice, again)) != 0 {
		t.Error("gone device listed")
	}
	e.as("POST", "", alice, again, sub, 201)
	e.as("DELETE", "/"+e.devices(alice, again)[0].ID, alice, again, nil, 204)
}

func TestPushSending(t *testing.T) {
	e, s := setupPush(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = e.m.Run(ctx) }()
	owner, alice := e.user("Owner"), e.user("Alice")
	o := e.org(owner)
	web := e.project(o, owner, "web")
	e.member(o, alice, kernel.RoleMember)
	sa := e.session(alice)
	path := "/" + uniq()
	e.as("POST", "", alice, sa, subscription(path), 201)
	reached := func(n int) bool {
		for range 100 {
			if s.count(path) >= n {
				return true
			}
			time.Sleep(20 * time.Millisecond)
		}
		return false
	}

	// Personal: reaches the device; a switched-off category does not.
	if err := e.m.NotifyUsers(ctx, &o, []string{alice}, kernel.CategoryAssigned, note(web, "One")); err != nil || !reached(1) {
		t.Fatalf("personal push: %v, %d requests", err, s.count(path))
	}
	e.want("PUT", "/api/v1/notifications/preferences", alice, map[string]any{"categories": map[string]bool{"assigned": false}}, 200)
	_ = e.m.NotifyUsers(ctx, &o, []string{alice}, kernel.CategoryAssigned, note(web, "Two"))
	if len(e.m.push.queue) != 0 || s.count(path) != 1 {
		t.Error("pushed a switched-off category")
	}

	// Alerts: allowed while alice may see the project.
	alert := note(web, "Down")
	permanent := func(err error) bool {
		var p interface{ Permanent() bool }
		return errors.As(err, &p) && p.Permanent()
	}
	if err := e.m.PushAlert(ctx, alice, o, alert); err != nil || s.count(path) != 2 {
		t.Fatalf("alert: %v, %d requests", err, s.count(path))
	}
	s.answer(path, 503)
	if err := e.m.PushAlert(ctx, alice, o, alert); err == nil || permanent(err) {
		t.Errorf("503 must be retried: %v", err)
	}
	s.answer(path, 201)
	sent := s.count(path)
	// The org requires 2FA, which this session has not passed.
	e.sql(`UPDATE tenancy.organizations SET require_two_factor = true WHERE id = $1`, o.ID)
	if err := e.m.PushAlert(ctx, alice, o, alert); !permanent(err) {
		t.Errorf("2FA policy: %v", err)
	}
	e.sql(`UPDATE tenancy.organizations SET require_two_factor = false WHERE id = $1`, o.ID)
	e.sql(`UPDATE tenancy.memberships SET role = 'viewer' WHERE org_id = $1 AND user_id = $2`, o.ID, alice)
	if err := e.m.PushAlert(ctx, alice, o, alert); !permanent(err) {
		t.Errorf("lost permission: %v", err)
	}
	// Another organization's alerts never reach her.
	other := e.org(owner)
	op := e.project(other, owner, "web")
	if err := e.m.PushAlert(ctx, alice, other, note(op, "Down")); !permanent(err) {
		t.Errorf("foreign org: %v", err)
	}
	if s.count(path) != sent {
		t.Errorf("%d requests, want %d", s.count(path), sent)
	}
}

func TestPushPayload(t *testing.T) {
	long := strings.Repeat("<", 5000)
	b, _ := json.Marshal(newPush(kernel.Notification{Title: long, URL: "https://pw.example/" + strings.Repeat("a", 799)}, long, "k"))
	if len(b) > 3993 {
		t.Errorf("payload of %d bytes does not fit", len(b))
	}
}
