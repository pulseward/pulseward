// SPDX-License-Identifier: AGPL-3.0-only

package notifications

import (
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/internal/clientinfo"
	"github.com/pulseward/pulseward/apps/server/internal/safehttp"
	"github.com/pulseward/pulseward/apps/server/internal/webpush"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Web Push: personal notifications and alerts (channel type Push of core/notify) on the devices
// where a user turned it on. A device is bound to its session (sign-out ends it) and every message
// is checked against that session's permissions right before it is sent.

const (
	maxDevices   = 20   // per user; the oldest goes
	pushQueue    = 1000 // waiting personal pushes; beyond, only the inbox gets the item
	pushWorkers  = 4
	testsPerHour = 10 // test pushes per user
)

// newClient builds the outbound client. Tests replace it to reach a push service on loopback.
var newClient = func() *http.Client { return safehttp.NewClient(nil) }

type pusher struct {
	key    []byte       // seals subscriptions; nil without PULSEWARD_SECRET_KEY: push is off
	vapid  *webpush.Key // nil like key
	client *http.Client
	queue  chan pushJob
}

func newPusher() pusher {
	p := pusher{client: newClient(), queue: make(chan pushJob, pushQueue)}
	// ponytail: read here because kernel.Deps carries no secret; auth validates the same variable at startup.
	if master, err := base64.StdEncoding.DecodeString(os.Getenv("PULSEWARD_SECRET_KEY")); err == nil && len(master) == 32 {
		if p.vapid, err = webpush.NewKey(master); err == nil {
			h := hmac.New(sha256.New, master)
			h.Write([]byte("pulseward/notifications/push-subscription"))
			p.key = h.Sum(nil)
		}
	}
	return p
}

func (p *pusher) gcm() cipher.AEAD {
	block, _ := aes.NewCipher(p.key)
	gcm, _ := cipher.NewGCM(block)
	return gcm
}

func (p *pusher) seal(s *webpush.Subscription) []byte {
	plain, _ := json.Marshal(s)
	gcm := p.gcm()
	nonce := make([]byte, gcm.NonceSize())
	_, _ = rand.Read(nonce)
	return gcm.Seal(nonce, nonce, plain, nil)
}

func (p *pusher) open(b []byte) (*webpush.Subscription, error) {
	gcm := p.gcm()
	if len(b) < gcm.NonceSize() {
		return nil, errors.New("sealed subscription too short")
	}
	plain, err := gcm.Open(nil, b[:gcm.NonceSize()], b[gcm.NonceSize():], nil)
	if err != nil {
		return nil, err
	}
	var s webpush.Subscription
	return &s, json.Unmarshal(plain, &s)
}

// pushMessage is the payload public/sw.js shows. Tag makes a repeat replace its predecessor.
type pushMessage struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Path  string `json:"path,omitempty"`
	Tag   string `json:"tag,omitempty"`
}

// newPush cuts n so that it always fits into one push message (webpush.MaxPayload).
func newPush(n kernel.Notification, body, key string) pushMessage {
	p := pushMessage{Title: clip(n.Title, 150), Body: clip(body, 300), Path: pathOf(n.URL)}
	if len(p.Path) > 800 {
		p.Path = ""
	}
	if key != "" {
		sum := sha256.Sum256([]byte(key))
		p.Tag = hex.EncodeToString(sum[:16])
	}
	return p
}

type pushJob struct {
	user   string
	org    *kernel.Org // nil: an account notification
	proj   *kernel.Project
	perm   string
	msg    pushMessage
	hidden string // the title on devices that hide details
	urgent bool
	device string // only this device ("" = all of the user)
}

// enqueue hands a personal notification to the workers. The inbox item exists already, so a full
// queue or a restart loses only the push.
func (m *Module) enqueue(j pushJob) {
	if m.push.vapid == nil {
		return
	}
	select {
	case m.push.queue <- j:
	default:
		m.deps.Log.Warn("push queue full, notification only in the inbox", "user_id", j.user)
	}
}

func (m *Module) pushWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-m.push.queue:
			var pe *pushError
			if err := m.deliver(ctx, j); err != nil && !errors.As(err, &pe) && ctx.Err() == nil {
				m.deps.Log.Error("push notification", "user_id", j.user, "err", err)
			}
		}
	}
}

// pushError: no device of the user got the message.
type pushError struct {
	msg       string
	permanent bool
}

func (e *pushError) Error() string   { return e.msg }
func (e *pushError) Permanent() bool { return e.permanent }

var (
	errNoDevice   = &pushError{"no signed-in device with push notifications turned on", true}
	errNotAllowed = &pushError{"may not see this project or organization (any more), or not with this sign-in", true}
)

// deliver sends j to the user's devices whose session is alive and may see the subject. It succeeds
// when one device's push service accepted the message; otherwise a *pushError says why not.
func (m *Module) deliver(ctx context.Context, j pushJob) error {
	if m.push.vapid == nil || m.auth == nil || m.ten == nil {
		return errNoDevice
	}
	type device struct {
		ID, Session string
		Sealed      []byte
		Hide        bool
	}
	rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, session_id::text, sealed, hide_details FROM notifications.push_subscriptions
		WHERE user_id::text = $1 AND ($2 = '' OR id::text = $2)`, j.user, j.device)
	devices, err := pgx.CollectRows(rows, pgx.RowToStructByPos[device])
	if err != nil {
		return fmt.Errorf("load push devices: %w", err)
	}
	if len(devices) == 0 {
		return errNoDevice
	}
	ids := make([]string, len(devices))
	for i, d := range devices {
		ids[i] = d.Session
	}
	sessions, err := m.auth.SessionPrincipals(ctx, ids)
	if err != nil {
		return fmt.Errorf("push sessions: %w", err)
	}
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		sent   bool
		failed = errNoDevice
	)
	for _, d := range devices {
		pr, ok := sessions[d.Session]
		if !ok || pr.UserID != j.user {
			continue // signed out
		}
		if j.org != nil {
			// With the device's own session, so the org's 2FA and sign-in rules apply as in the dashboard.
			ok, err := m.ten.Can(ctx, pr, j.perm, *j.org, j.proj)
			if err != nil && !errors.Is(err, kernel.ErrTwoFactorRequired) && !errors.Is(err, kernel.ErrSignInMethod) {
				return fmt.Errorf("push permission check: %w", err)
			}
			if !ok || err != nil {
				mu.Lock()
				if failed == errNoDevice {
					failed = errNotAllowed
				}
				mu.Unlock()
				continue
			}
		}
		wg.Go(func() {
			err := m.sendTo(ctx, d.ID, d.Sealed, d.Hide, j)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				sent = true
			} else if failed.permanent {
				failed = err // a temporary failure wins: then a retry makes sense
			}
		})
	}
	wg.Wait()
	if sent {
		return nil
	}
	return failed
}

// sendTo sends j to one device and removes a device that no longer exists.
func (m *Module) sendTo(ctx context.Context, id string, sealed []byte, hide bool, j pushJob) *pushError {
	sub, err := m.push.open(sealed)
	if err == nil {
		msg := j.msg
		if hide {
			msg.Title, msg.Body = j.hidden, ""
		}
		payload, _ := json.Marshal(msg)
		err = webpush.Send(ctx, m.push.client, m.push.vapid, m.baseURL, sub, payload, j.urgent)
	} else {
		err = webpush.ErrGone // sealed with another PULSEWARD_SECRET_KEY: the browser's key pair is void too
	}
	sql := `UPDATE notifications.push_subscriptions SET last_sent_at = now() WHERE id = $1`
	if errors.Is(err, webpush.ErrGone) {
		sql = `DELETE FROM notifications.push_subscriptions WHERE id = $1`
	}
	if err == nil || errors.Is(err, webpush.ErrGone) {
		if _, dbErr := m.deps.Pool.Exec(context.WithoutCancel(ctx), sql, id); dbErr != nil {
			m.deps.Log.Error("record push", "device", id, "err", dbErr)
		}
	}
	if err == nil {
		return nil
	}
	return &pushError{err.Error(), errors.Is(err, webpush.ErrGone) || errors.Is(err, webpush.ErrRejected)}
}

// PushAlert sends an alert of org to a member's devices right away, for the Push channels of
// core/notify, which keeps the retries and the delivery log. The member must (still) be allowed to
// see the subject. Errors implement Permanent() bool unless they are internal.
func (m *Module) PushAlert(ctx context.Context, userID string, org kernel.Org, n kernel.Notification) error {
	perm := n.Source + ".overview.view"
	if n.Source == "notify" { // a channel test has no product
		perm = "notify.channels.view"
	}
	key := ""
	if n.DedupKey != "" {
		key = org.ID + ":alert:" + n.Source + ":" + n.DedupKey
	}
	return m.deliver(ctx, pushJob{user: userID, org: &org, proj: n.Project, perm: perm, msg: newPush(n, n.Body, key),
		hidden: "New alert in Pulseward", urgent: true})
}

type deviceJSON struct {
	ID          string     `json:"id"`
	Label       string     `json:"label"` // "Chrome on Android"
	HideDetails bool       `json:"hideDetails"`
	CreatedAt   time.Time  `json:"createdAt"`
	LastSentAt  *time.Time `json:"lastSentAt"`
	Current     bool       `json:"current"`
	session     string
}

var errNoPush = kernel.Errorf(http.StatusServiceUnavailable, "no_secret_key", "Set PULSEWARD_SECRET_KEY to use push notifications.")

func (m *Module) listDevices(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	pr, _ := kernel.PrincipalFrom(ctx)
	out := struct {
		PublicKey string       `json:"publicKey"` // "" = push is not available on this instance
		Devices   []deviceJSON `json:"devices"`
	}{Devices: []deviceJSON{}}
	if m.push.vapid == nil || m.auth == nil {
		kernel.WriteJSON(w, http.StatusOK, out)
		return nil
	}
	out.PublicKey = m.push.vapid.Public()
	rows, _ := m.deps.Pool.Query(ctx, `SELECT id::text, label, hide_details, created_at, last_sent_at, session_id::text
		FROM notifications.push_subscriptions WHERE user_id = $1 ORDER BY created_at DESC, id DESC`, pr.UserID)
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (d deviceJSON, err error) {
		err = row.Scan(&d.ID, &d.Label, &d.HideDetails, &d.CreatedAt, &d.LastSentAt, &d.session)
		d.Current = d.session == pr.SessionID
		return d, err
	})
	if err != nil {
		return fmt.Errorf("push devices: %w", err)
	}
	ids := make([]string, len(list))
	for i, d := range list {
		ids[i] = d.session
	}
	alive, err := m.auth.SessionPrincipals(ctx, ids)
	if err != nil {
		return fmt.Errorf("push sessions: %w", err)
	}
	for _, d := range list {
		if _, ok := alive[d.session]; ok {
			out.Devices = append(out.Devices, d)
		}
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (m *Module) addDevice(w http.ResponseWriter, r *http.Request) error {
	id, err := m.saveDevice(w, r, false)
	if err != nil {
		return err
	}
	m.deps.Audit.Record(r.Context(), kernel.AuditEvent{Action: "notifications.push_device.added", TargetType: "push_device", TargetID: id})
	kernel.WriteJSON(w, http.StatusCreated, map[string]string{"id": id})
	return nil
}

// renewDevice: the dashboard calls it once per page load in a browser with a subscription. It binds
// a device the user had turned on to the session of today, and stores an endpoint the browser changed.
func (m *Module) renewDevice(w http.ResponseWriter, r *http.Request) error {
	id, err := m.saveDevice(w, r, true)
	if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]bool{"renewed": id != ""})
	return nil
}

// saveDevice stores the caller's subscription for the caller's session, replacing what the browser
// or the session had. knownOnly: only if the user had turned push on in this browser ("" if not), so
// a second person signing in there gets nothing without asking for it.
func (m *Module) saveDevice(w http.ResponseWriter, r *http.Request, knownOnly bool) (id string, err error) {
	var sub webpush.Subscription
	if err := decodeSubscription(w, r, &sub); err != nil {
		return "", err
	}
	if m.push.vapid == nil {
		return "", errNoPush
	}
	ctx := r.Context()
	pr, _ := kernel.PrincipalFrom(ctx)
	hash := sha256.Sum256([]byte(sub.Endpoint))
	label := cmp.Or(clientinfo.Lookup(netip.Addr{}, kernel.MetaFrom(ctx).UserAgent).Device(), "Browser")
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		var session string
		var same, hide bool
		err := tx.QueryRow(ctx, `SELECT id::text, session_id::text, endpoint_hash = $2, hide_details FROM notifications.push_subscriptions
			WHERE user_id = $1 AND (endpoint_hash = $2 OR session_id = $3) ORDER BY endpoint_hash = $2 DESC LIMIT 1 FOR UPDATE`,
			pr.UserID, hash[:], pr.SessionID).Scan(&id, &session, &same, &hide)
		switch {
		case errors.Is(err, pgx.ErrNoRows) && knownOnly:
			return nil
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			return err
		case same && session == pr.SessionID:
			return nil
		}
		if _, err := tx.Exec(ctx, `DELETE FROM notifications.push_subscriptions WHERE endpoint_hash = $1 OR session_id = $2`, hash[:], pr.SessionID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO notifications.push_subscriptions (user_id, session_id, endpoint_hash, sealed, label, hide_details)
			VALUES ($1, $2, $3, $4, $5, $6) RETURNING id::text`, pr.UserID, pr.SessionID, hash[:], m.push.seal(&sub), clip(label, 100), hide).Scan(&id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM notifications.push_subscriptions WHERE id IN (
			SELECT id FROM notifications.push_subscriptions WHERE user_id = $1 ORDER BY created_at DESC, id DESC OFFSET $2)`, pr.UserID, maxDevices)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("save push device: %w", err)
	}
	return id, nil
}

func decodeSubscription(w http.ResponseWriter, r *http.Request, sub *webpush.Subscription) error {
	var in struct {
		webpush.Subscription
		ExpirationTime any `json:"expirationTime"` // browsers send it (null); 404 and 410 tell the end
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	*sub = in.Subscription
	if err := sub.Check(); err != nil {
		return kernel.Invalid(map[string]string{"endpoint": err.Error()})
	}
	return nil
}

var errNoSuchDevice = kernel.Errorf(http.StatusNotFound, "not_found", "Device not found.")

func (m *Module) updateDevice(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		HideDetails bool `json:"hideDetails"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	pr, _ := kernel.PrincipalFrom(r.Context())
	tag, err := m.deps.Pool.Exec(r.Context(), `UPDATE notifications.push_subscriptions SET hide_details = $3 WHERE id::text = $1 AND user_id = $2`,
		r.PathValue("id"), pr.UserID, in.HideDetails)
	if err != nil {
		return fmt.Errorf("update push device: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errNoSuchDevice
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (m *Module) removeDevice(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	pr, _ := kernel.PrincipalFrom(ctx)
	id := r.PathValue("id")
	tag, err := m.deps.Pool.Exec(ctx, `DELETE FROM notifications.push_subscriptions WHERE id::text = $1 AND user_id = $2`, id, pr.UserID)
	if err != nil {
		return fmt.Errorf("remove push device: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errNoSuchDevice
	}
	m.deps.Audit.Record(ctx, kernel.AuditEvent{Action: "notifications.push_device.removed", TargetType: "push_device", TargetID: id})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (m *Module) testDevice(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	pr, _ := kernel.PrincipalFrom(ctx)
	id := r.PathValue("id")
	var own bool
	if err := m.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM notifications.push_subscriptions WHERE id::text = $1 AND user_id = $2)`,
		id, pr.UserID).Scan(&own); err != nil {
		return fmt.Errorf("test push device: %w", err)
	}
	if !own {
		return errNoSuchDevice
	}
	if !m.pushes.Allow("test:"+pr.UserID, testsPerHour, time.Hour) {
		return kernel.Errorf(http.StatusTooManyRequests, "rate_limited", "Too many test notifications: at most 10 per hour. Try again later.")
	}
	err := m.deliver(ctx, pushJob{user: pr.UserID, device: id, hidden: "New notification in Pulseward", urgent: true,
		msg: pushMessage{Title: "Test notification from Pulseward", Body: "Push notifications work on this device.", Path: "/account/notifications"}})
	out := map[string]any{"ok": err == nil}
	var pe *pushError
	if errors.As(err, &pe) {
		out["error"] = pe.msg
	} else if err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, out)
	return nil
}
