// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// Passkeys (WebAuthn). A ceremony has two requests: the options route stores a challenge
// (startChallenge) and the browser's answer takes it (takeChallenge), so it works once, on every
// instance. The library checks the answer; storage, single use, purpose and session are ours.

const (
	passkeyTTL  = 5 * time.Minute // lifetime of a challenge
	maxPasskeys = 10              // per user

	// Purposes of a challenge: one started for one of them is refused for every other.
	purposeAdd          = "add"
	purposeLogin        = "login"
	purposeSecondFactor = "second_factor"
	purposeReauth       = "reauth"
	purposeSetup        = "setup"
	purposeRegister     = "register"
)

var (
	errPasskeysOff     = kernel.Errorf(http.StatusNotFound, "passkeys_unavailable", "Passkeys are not available on this instance.")
	errPasskeyRejected = kernel.Errorf(http.StatusUnprocessableEntity, "passkey_rejected", "The passkey was not accepted. Try again.")
	errPasskeyUnknown  = kernel.Errorf(http.StatusUnprocessableEntity, "passkey_rejected", "This passkey is not registered here. It may have been removed.")
	errLastPasskey     = kernel.Errorf(http.StatusConflict, "last_sign_in_method", "This is your only way to sign in. Add another passkey, set a password or link another account first.")
	errPasskeyExists   = kernel.Errorf(http.StatusConflict, "passkey_exists", "This passkey is already registered.")
	errTooManyPasskeys = kernel.Errorf(http.StatusConflict, "too_many_passkeys", "You have %d passkeys. Remove one first.", maxPasskeys)
)

// newWebAuthn returns the library set up for baseURL and the one origin it accepts, written as
// browsers report location.origin. Browsers offer WebAuthn only on https (or http://localhost) and
// for a domain, not an IP address: nil and "" for any other base URL.
func newWebAuthn(baseURL string) (*webauthn.WebAuthn, string) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, ""
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme != "https" && (u.Scheme != "http" || host != "localhost") {
		return nil, ""
	}
	origin := u.Scheme + "://" + host
	if p := u.Port(); p != "" && p != map[string]string{"https": "443", "http": "80"}[u.Scheme] {
		origin += ":" + p
	}
	timeout := webauthn.TimeoutConfig{Timeout: passkeyTTL} // told to the browser; the row's expires_at decides
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          host,
		RPDisplayName: "Pulseward",
		RPOrigins:     []string{origin},
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			RequireResidentKey: new(true),
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			UserVerification:   protocol.VerificationRequired,
		},
		// Password managers send outputs nobody asked for; none are read.
		ExtensionsUnsolicitedOutputPolicy: protocol.UnsolicitedOutputPolicyIgnore,
		Timeouts:                          webauthn.TimeoutsConfig{Login: timeout, Registration: timeout},
	})
	if err != nil {
		return nil, ""
	}
	return wa, origin
}

// passkeyUser implements webauthn.User. The user handle is the user ID as text.
type passkeyUser struct {
	id, email, name string
	creds           []webauthn.Credential
}

func (u passkeyUser) WebAuthnID() []byte                         { return []byte(u.id) }
func (u passkeyUser) WebAuthnName() string                       { return u.email }
func (u passkeyUser) WebAuthnDisplayName() string                { return u.name }
func (u passkeyUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (m *Module) loadPasskeyUser(ctx context.Context, userID string) (passkeyUser, error) {
	u := passkeyUser{id: userID}
	err := m.deps.Pool.QueryRow(ctx, `SELECT u.email, u.name,
			coalesce((SELECT jsonb_agg(k.credential) FROM auth.passkeys k WHERE k.user_id = u.id), '[]')
		FROM auth.users u WHERE u.id = $1`, userID).Scan(&u.email, &u.name, &u.creds)
	if err != nil {
		return u, fmt.Errorf("load passkeys: %w", err)
	}
	return u, nil
}

// startChallenge stores a started ceremony and gives the browser the cookie that finishes it.
// sessionID binds it to a signed-in session, "" before sign-in.
func (m *Module) startChallenge(ctx context.Context, w http.ResponseWriter, purpose, sessionID string, data *webauthn.SessionData) error {
	if _, err := m.deps.Pool.Exec(ctx, `DELETE FROM auth.passkey_challenges WHERE expires_at < now()`); err != nil {
		return fmt.Errorf("start passkey challenge: %w", err)
	}
	tok, hash := newToken()
	if _, err := m.deps.Pool.Exec(ctx, `INSERT INTO auth.passkey_challenges (token_hash, purpose, session_id, data, expires_at)
		VALUES ($1, $2, nullif($3, '')::uuid, $4, now() + make_interval(secs => $5))`,
		hash, purpose, sessionID, data, passkeyTTL.Seconds()); err != nil {
		return fmt.Errorf("start passkey challenge: %w", err)
	}
	m.setCookie(w, passkeyCookie, tok, passkeyTTL)
	return nil
}

// takeChallenge returns the ceremony the browser started for this purpose and session, and deletes
// it. Call it before verifying the answer: a refused attempt uses the challenge up too.
func (m *Module) takeChallenge(w http.ResponseWriter, r *http.Request, purpose, sessionID string) (data webauthn.SessionData, err error) {
	c, err := r.Cookie(passkeyCookie)
	if err != nil || c.Value == "" {
		return data, errPasskeyRejected
	}
	m.clearCookie(w, passkeyCookie)
	err = m.deps.Pool.QueryRow(r.Context(), `DELETE FROM auth.passkey_challenges WHERE token_hash = $1 AND purpose = $2
		AND session_id IS NOT DISTINCT FROM nullif($3, '')::uuid AND expires_at > now() RETURNING data`,
		hashToken(c.Value), purpose, sessionID).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return data, errPasskeyRejected
	}
	if err != nil {
		return data, fmt.Errorf("take passkey challenge: %w", err)
	}
	return data, nil
}

// passkeyRefused logs why the library refused an answer and returns what the client gets to see.
// Only Type and Details: DevInfo holds the challenge and the origin.
func (m *Module) passkeyRefused(userID string, err error) error {
	var typ, details string
	if e, ok := errors.AsType[*protocol.Error](err); ok {
		typ, details = e.Type, e.Details
	}
	m.deps.Log.Warn("passkey refused", "user_id", userID, "type", typ, "details", details)
	return errPasskeyRejected
}

// registerPasskey checks the browser's answer to creation options; raw is the credential's toJSON().
func (m *Module) registerPasskey(user passkeyUser, data webauthn.SessionData, raw json.RawMessage) (*webauthn.Credential, error) {
	// The answer is stored with the passkey and read at every use; genuine ones are a few KB.
	if len(raw) > 64<<10 {
		return nil, errPasskeyRejected
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(raw)
	if err != nil {
		return nil, m.passkeyRefused(user.id, err)
	}
	cred, err := m.webauthn.CreateCredential(user, data, parsed)
	if err != nil {
		return nil, m.passkeyRefused(user.id, err)
	}
	return cred, nil
}

// usePasskey checks the browser's answer to request options for a known user.
func (m *Module) usePasskey(ctx context.Context, userID string, data webauthn.SessionData, raw json.RawMessage) error {
	parsed, err := protocol.ParseCredentialRequestResponseBytes(raw)
	if err != nil {
		return m.passkeyRefused(userID, err)
	}
	user, err := m.loadPasskeyUser(ctx, userID)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(user.creds, func(c webauthn.Credential) bool { return bytes.Equal(c.ID, parsed.RawID) }) {
		return errPasskeyUnknown
	}
	cred, err := m.webauthn.ValidateLogin(user, data, parsed)
	if err != nil {
		return m.passkeyRefused(userID, err)
	}
	return m.passkeyUsed(ctx, userID, cred)
}

// passkeyUsed stores the state of a passkey after an accepted answer. A passkey removed meanwhile
// is refused.
func (m *Module) passkeyUsed(ctx context.Context, userID string, cred *webauthn.Credential) error {
	if cred.Authenticator.CloneWarning {
		// Only a hint (synced passkeys do not count): refusing could lock out the owner.
		m.deps.Log.Warn("passkey signature counter went backwards", "user_id", userID)
		cred.Authenticator.CloneWarning = false // the library never resets it
	}
	tag, err := m.deps.Pool.Exec(ctx, `UPDATE auth.passkeys SET credential = $1, last_used_at = now()
		WHERE credential_id = $2 AND user_id = $3`, cred, cred.ID, userID)
	if err != nil {
		return fmt.Errorf("update passkey: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errPasskeyUnknown
	}
	return nil
}

// passkeyOptions starts a ceremony with the passkeys of a known user; confirmPasskey finishes it.
func (m *Module) passkeyOptions(w http.ResponseWriter, r *http.Request, purpose, sessionID, userID string) error {
	user, err := m.loadPasskeyUser(r.Context(), userID)
	if err != nil {
		return err
	}
	if len(user.creds) == 0 {
		return errPasskeyRejected
	}
	assertion, data, err := m.webauthn.BeginLogin(user)
	if err != nil {
		return fmt.Errorf("begin passkey confirmation: %w", err)
	}
	if err := m.startChallenge(r.Context(), w, purpose, sessionID, data); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, assertion.Response)
	return nil
}

// confirmPasskey has a limit of its own: wrong codes must not lock the owner's passkey out.
func (m *Module) confirmPasskey(w http.ResponseWriter, r *http.Request, purpose, sessionID, userID string, raw json.RawMessage) error {
	if !m.allowAccount("passkey-"+purpose+":user:"+userID, limitPerEmail) {
		return errRateLimited
	}
	data, err := m.takeChallenge(w, r, purpose, sessionID)
	if err != nil {
		return err
	}
	return m.usePasskey(r.Context(), userID, data, raw)
}

// passkeyLoginOptions starts a sign-in without an email: the browser offers the passkeys it has, and
// the answer is the same for everyone.
func (m *Module) passkeyLoginOptions(w http.ResponseWriter, r *http.Request) error {
	if err := requireXRW(r); err != nil {
		return err
	}
	if m.webauthn == nil {
		return errPasskeysOff
	}
	if !m.allowIP(r, "passkey-options", limitPerIP) {
		return errRateLimited
	}
	assertion, data, err := m.webauthn.BeginDiscoverableLogin()
	if err != nil {
		return fmt.Errorf("begin passkey sign-in: %w", err)
	}
	if err := m.startChallenge(r.Context(), w, purposeLogin, "", data); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, assertion.Response)
	return nil
}

// passkeyLogin signs in the owner of the passkey. It proves possession and the user (PIN, biometrics),
// so the session has passed 2FA.
func (m *Module) passkeyLogin(w http.ResponseWriter, r *http.Request) error {
	if err := requireXRW(r); err != nil {
		return err
	}
	if m.webauthn == nil {
		return errPasskeysOff
	}
	ctx := r.Context()
	var in struct {
		Passkey json.RawMessage `json:"passkey"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if !m.allowIP(r, "passkey", limitPerIP) {
		return errRateLimited
	}
	data, err := m.takeChallenge(w, r, purposeLogin, "")
	if err != nil {
		return err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(in.Passkey)
	if err != nil {
		return m.passkeyRefused("", err)
	}
	var userID string
	err = m.deps.Pool.QueryRow(ctx, `SELECT user_id::text FROM auth.passkeys WHERE credential_id = $1`, parsed.RawID).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		m.deps.Log.Warn("sign-in failed", "method", "passkey", "reason", "unknown_passkey")
		return errPasskeyUnknown
	}
	if err != nil {
		return fmt.Errorf("find passkey: %w", err)
	}
	user, err := m.loadPasskeyUser(ctx, userID)
	if err != nil {
		return err
	}
	// The owner is looked up above, not in the handler: the library would hide a database error.
	_, cred, err := m.webauthn.ValidatePasskeyLogin(func(_, _ []byte) (webauthn.User, error) { return user, nil }, data, parsed)
	if err != nil {
		m.auditFailed(ctx, userID, "passkey", "bad_passkey")
		return m.passkeyRefused(userID, err)
	}
	if !m.allowAccount("passkey:user:"+userID, limitPerEmail) {
		return errRateLimited
	}
	if err := m.passkeyUsed(ctx, userID, cred); err != nil {
		return err
	}
	if err := m.startSession(w, r, userID, "passkey", true); err != nil {
		return err
	}
	return ok(w, "ok")
}

// signupOptions starts a setup or sign-up with a passkey. It refuses whatever the finish would: once
// the browser has the options, the device stores a passkey. The new user's ID is made here, because
// the passkey carries it; the finish reads it from the challenge.
func (m *Module) signupOptions(purpose string) kernel.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		in, err := m.signupRequest(w, r, purpose, true)
		if err != nil {
			return err
		}
		ctx := r.Context()
		if purpose == purposeSetup {
			if empty, err := m.needsSetup(ctx); err != nil {
				return err
			} else if !empty {
				return errAlreadySetUp
			}
		} else {
			if err := m.registerAllowed(ctx, in); err != nil {
				return err
			}
			var taken bool
			if err := m.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM auth.users WHERE lower(email) = lower($1))`,
				strings.TrimSpace(in.Email)).Scan(&taken); err != nil {
				return fmt.Errorf("find address: %w", err)
			}
			if taken {
				return errEmailTaken
			}
		}
		creation, data, err := m.webauthn.BeginRegistration(passkeyUser{id: uuid.NewV7().String(),
			email: strings.TrimSpace(in.Email), name: strings.TrimSpace(in.Name)})
		if err != nil {
			return fmt.Errorf("begin passkey sign-up: %w", err)
		}
		if err := m.startChallenge(ctx, w, purpose, "", data); err != nil {
			return err
		}
		kernel.WriteJSON(w, http.StatusOK, creation.Response)
		return nil
	}
}

// signupPasskey checks the browser's answer to signupOptions.
func (m *Module) signupPasskey(w http.ResponseWriter, r *http.Request, purpose string, raw json.RawMessage) (newUser, error) {
	data, err := m.takeChallenge(w, r, purpose, "")
	if err != nil {
		return newUser{}, err
	}
	id := string(data.UserID)
	cred, err := m.registerPasskey(passkeyUser{id: id}, data, raw)
	return newUser{id: id, cred: cred}, err
}

type passkeyJSON struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
}

const passkeyCols = `id::text, name, created_at, last_used_at`

func (m *Module) insertPasskey(ctx context.Context, tx pgx.Tx, userID string, cred *webauthn.Credential, name string) (passkeyJSON, error) {
	rows, _ := tx.Query(ctx, `INSERT INTO auth.passkeys (user_id, credential_id, credential, name)
		VALUES ($1, $2, $3, $4) RETURNING `+passkeyCols, userID, cred.ID, cred, name)
	pk, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[passkeyJSON])
	if isUniqueViolation(err) {
		return pk, errPasskeyExists
	}
	if err != nil {
		return pk, fmt.Errorf("insert passkey: %w", err)
	}
	return pk, nil
}

func (m *Module) listPasskeys(w http.ResponseWriter, r *http.Request) error {
	if m.webauthn == nil {
		return errPasskeysOff
	}
	rows, _ := m.deps.Pool.Query(r.Context(), `SELECT `+passkeyCols+` FROM auth.passkeys
		WHERE user_id = $1 ORDER BY created_at`, principal(r).UserID)
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[passkeyJSON])
	if err != nil {
		return fmt.Errorf("list passkeys: %w", err)
	}
	kernel.WriteJSON(w, http.StatusOK, map[string]any{"passkeys": list})
	return nil
}

// addPasskeyOptions starts adding a passkey. It checks everything that can be checked now, name
// included: once the browser has the options, the device stores a passkey.
func (m *Module) addPasskeyOptions(w http.ResponseWriter, r *http.Request) error {
	if m.webauthn == nil {
		return errPasskeysOff
	}
	ctx := r.Context()
	p := principal(r)
	if !m.allowAccount("passkey-options:user:"+p.UserID, limitPerIP) {
		return errRateLimited
	}
	var in struct {
		Name string `json:"name"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	f := map[string]string{}
	validName(f, in.Name)
	if len(f) > 0 {
		return kernel.Invalid(f)
	}
	if err := m.requireRecentAuth(ctx, p.SessionID); err != nil {
		return err
	}
	user, err := m.loadPasskeyUser(ctx, p.UserID)
	if err != nil {
		return err
	}
	if len(user.creds) >= maxPasskeys {
		return errTooManyPasskeys
	}
	creation, data, err := m.webauthn.BeginRegistration(user,
		webauthn.WithExclusions(webauthn.Credentials(user.creds).CredentialDescriptors()))
	if err != nil {
		return fmt.Errorf("begin passkey registration: %w", err)
	}
	if err := m.startChallenge(ctx, w, purposeAdd, p.SessionID, data); err != nil {
		return err
	}
	kernel.WriteJSON(w, http.StatusOK, creation.Response)
	return nil
}

// addPasskey stores the new passkey. No second requireRecentAuth: the challenge is bound to a
// session that passed it, and the device has already stored the passkey.
func (m *Module) addPasskey(w http.ResponseWriter, r *http.Request) error {
	if m.webauthn == nil {
		return errPasskeysOff
	}
	ctx := r.Context()
	p := principal(r)
	var in struct {
		Name string `json:"name"`
		// Raw: authenticators and browsers add fields, which DecodeJSON would refuse.
		Passkey json.RawMessage `json:"passkey"`
	}
	if err := kernel.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if !m.allowAccount("passkey-add:user:"+p.UserID, limitPerIP) {
		return errRateLimited
	}
	f := map[string]string{}
	in.Name = strings.TrimSpace(in.Name)
	validName(f, in.Name)
	if len(f) > 0 {
		return kernel.Invalid(f)
	}
	data, err := m.takeChallenge(w, r, purposeAdd, p.SessionID)
	if err != nil {
		return err
	}
	cred, err := m.registerPasskey(passkeyUser{id: p.UserID}, data, in.Passkey)
	if err != nil {
		return err
	}
	var pk passkeyJSON
	codes := []string{}
	err = pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		// Under the lock, so the limit holds and only one factor is the first.
		hadPasskey, err := m.lockPasskeyOwner(ctx, tx, p)
		if err != nil {
			return err
		}
		var count int
		var totp bool
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM auth.passkeys k WHERE k.user_id = u.id), `+totpOn+`
			FROM auth.users u WHERE u.id = $1`, p.UserID).Scan(&count, &totp); err != nil {
			return err
		}
		if count >= maxPasskeys {
			return errTooManyPasskeys
		}
		if pk, err = m.insertPasskey(ctx, tx, p.UserID, cred, in.Name); err != nil {
			return err
		}
		if !totp && !hadPasskey {
			codes, err = m.firstFactorAdded(ctx, tx, p.UserID, p.SessionID)
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("add passkey: %w", err)
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.passkey.added", TargetType: "passkey", TargetID: pk.ID,
		Meta: map[string]any{"name": pk.Name}})
	m.securityMail(ctx, p.UserID, "A passkey was added to your Pulseward account", "A passkey named \""+oneLine(pk.Name)+"\" was added")
	kernel.WriteJSON(w, http.StatusCreated, map[string]any{"passkey": pk, "recoveryCodes": codes})
	return nil
}

func (m *Module) deletePasskey(w http.ResponseWriter, r *http.Request) error {
	if m.webauthn == nil {
		return errPasskeysOff
	}
	ctx := r.Context()
	p := principal(r)
	// Removing the last passkey can turn 2FA off: a stolen session alone must not be enough.
	if err := m.requireRecentAuth(ctx, p.SessionID); err != nil {
		return err
	}
	id := r.PathValue("id")
	var name string
	var twoFactor bool // still on
	err := pgx.BeginFunc(ctx, m.deps.Pool, func(tx pgx.Tx) error {
		// The lock serialises concurrent removals, so the last way in stays.
		if _, err := m.lockPasskeyOwner(ctx, tx, p); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `DELETE FROM auth.passkeys WHERE id::text = $1 AND user_id = $2 RETURNING name`, id, p.UserID).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		var wayIn bool
		if err := tx.QueryRow(ctx, `SELECT u.password_hash IS NOT NULL OR `+hasPasskey+`
				OR EXISTS (SELECT 1 FROM auth.identities i WHERE i.user_id = u.id), `+twoFactorOn+`
			FROM auth.users u WHERE u.id = $1`, p.UserID).Scan(&wayIn, &twoFactor); err != nil {
			return err
		}
		if !wayIn {
			return errLastPasskey
		}
		if !twoFactor {
			_, err = tx.Exec(ctx, `DELETE FROM auth.recovery_codes WHERE user_id = $1`, p.UserID)
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("remove passkey: %w", err)
	}
	m.audit(ctx, p.UserID, kernel.AuditEvent{Action: "auth.passkey.removed", TargetType: "passkey", TargetID: id,
		Meta: map[string]any{"name": name, "two_factor_on": twoFactor}})
	what := "A passkey named \"" + oneLine(name) + "\" was removed"
	if !twoFactor {
		what += " and two-factor authentication is now off"
	}
	m.securityMail(ctx, p.UserID, "A passkey was removed from your Pulseward account", what)
	w.WriteHeader(http.StatusNoContent)
	return nil
}
