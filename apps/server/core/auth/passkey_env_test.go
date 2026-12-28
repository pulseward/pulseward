// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-webauthn/webauthn/protocol/webauthncbor"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// passkeyEnv is newEnv at http://localhost:<port>, where passkeys are available (newEnv's
// 127.0.0.1 is an IP address). Base URL, client address and accepted origin are the same.
func passkeyEnv(t *testing.T, invites map[string]string, tweak func(*Config)) *env {
	t.Helper()
	local := func(s string) string { return strings.Replace(s, "127.0.0.1", "localhost", 1) }
	e := newEnv(t, invites, func(c *Config) {
		c.BaseURL = local(c.BaseURL)
		if tweak != nil {
			tweak(c)
		}
	})
	e.srv.URL = local(e.srv.URL)
	return e
}

// softKey is a software authenticator holding one P-256 passkey. The zero values of the lower
// fields behave correctly; set them to spoil a ceremony.
type softKey struct {
	id     []byte
	key    *ecdsa.PrivateKey
	user   string // user.id of the creation options (base64url), the userHandle of assertions
	origin string
	count  uint32

	rpID   string // instead of the one in the options
	flags  byte   // instead of user present and verified
	badSig bool
}

func (e *env) newKey() *softKey {
	id := make([]byte, 16)
	rand.Read(id)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		e.t.Fatal(err)
	}
	return &softKey{id: id, key: key, origin: e.mod.passkeyOrigin}
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (k *softKey) authData(rpID string, flags byte) []byte {
	if k.rpID != "" {
		rpID = k.rpID
	}
	if k.flags != 0 {
		flags = flags&0x40 | k.flags
	}
	sum := sha256.Sum256([]byte(rpID))
	return binary.BigEndian.AppendUint32(append(sum[:], flags), k.count)
}

func (k *softKey) clientData(typ string, options map[string]any) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": options["challenge"], "origin": k.origin, "crossOrigin": false})
	return b
}

func (k *softKey) credential(response map[string]any) map[string]any {
	return map[string]any{"id": b64(k.id), "rawId": b64(k.id), "type": "public-key",
		"clientExtensionResults": map[string]any{"credProps": map[string]any{"rk": true}}, "response": response}
}

// create answers creation options as navigator.credentials.create().toJSON() does.
func (k *softKey) create(options map[string]any) map[string]any {
	k.user = options["user"].(map[string]any)["id"].(string)
	pub, _ := k.key.PublicKey.Bytes()
	cose, _ := webauthncbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: pub[1:33], -3: pub[33:65]})
	ad := k.authData(options["rp"].(map[string]any)["id"].(string), 0x45) // user present, verified, attested data
	ad = append(ad, make([]byte, 16)...)                                  // AAGUID
	ad = binary.BigEndian.AppendUint16(ad, uint16(len(k.id)))
	ad = append(append(ad, k.id...), cose...)
	obj, _ := webauthncbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": ad})
	return k.credential(map[string]any{"clientDataJSON": b64(k.clientData("webauthn.create", options)),
		"attestationObject": b64(obj), "transports": []string{"internal"}})
}

// get answers request options as navigator.credentials.get().toJSON() does.
func (k *softKey) get(options map[string]any) map[string]any {
	ad := k.authData(options["rpId"].(string), 0x05) // user present and verified
	cd := k.clientData("webauthn.get", options)
	hash := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, ad...), hash[:]...))
	if k.badSig {
		digest[0] ^= 1
	}
	sig, _ := ecdsa.SignASN1(rand.Reader, k.key, digest[:])
	return k.credential(map[string]any{"clientDataJSON": b64(cd), "authenticatorData": b64(ad),
		"signature": b64(sig), "userHandle": k.user})
}

const passkeysPath = "/api/v1/account/passkeys"

// addKey registers k for the signed-in user of c and returns the answer.
func (c *client) addKey(k *softKey, name string) map[string]any {
	c.t.Helper()
	options := c.must(200, `"challenge"`, "POST", passkeysPath+"/options", map[string]string{"name": name})
	return c.must(201, `"recoveryCodes":[`, "POST", passkeysPath, map[string]any{"name": name, "passkey": k.create(options)})
}

func (c *client) setCookie(name, value string) {
	u, _ := url.Parse(c.base)
	c.http.Jar.SetCookies(u, []*http.Cookie{{Name: name, Value: value, Path: "/"}})
}

// principal is what the server makes of the client's session.
func (e *env) principal(c *client) kernel.Principal {
	e.t.Helper()
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: c.cookie(sessionCookie)})
	p, err := e.mod.Authenticate(r)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}
