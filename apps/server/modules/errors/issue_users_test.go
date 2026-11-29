// SPDX-License-Identifier: AGPL-3.0-only

package errors

import (
	"bytes"
	"testing"
)

func TestUserKey(t *testing.T) {
	if userKey(nil) != nil || userKey(map[string]any{"id": ""}) != nil {
		t.Fatal("no user must give no key")
	}
	a := userKey(map[string]any{"id": float64(42), "email": "a@b.c"})
	if !bytes.Equal(a, userKey(map[string]any{"id": "42"})) {
		t.Fatal("numeric and string id differ")
	}
	if bytes.Equal(userKey(map[string]any{"email": "x"}), userKey(map[string]any{"username": "x"})) {
		t.Fatal("fields must not collide")
	}
}

func TestIngestUserCount(t *testing.T) {
	e := setup(t)
	webKey, _, webID, _ := e.tenant()
	send := func(user map[string]any) {
		t.Helper()
		x := ev("TypeError", "users", map[string]any{})
		if user != nil {
			x["user"] = user
		}
		if r := e.send(envelopePath, webKey, envelopeOf(x)); r.code != 200 {
			t.Fatalf("%d %s", r.code, r.body)
		}
	}
	send(map[string]any{"id": "1", "email": "a@example.com"})
	send(map[string]any{"id": "1"})
	send(map[string]any{"email": "b@example.com"})
	send(map[string]any{"ip_address": "203.0.113.9"})
	send(nil)
	if n := e.count(`SELECT user_count FROM errors.issues WHERE project_id = $1 AND title = 'TypeError: users'`, webID); n != 3 {
		t.Fatalf("user_count %d, want 3", n)
	}
}
