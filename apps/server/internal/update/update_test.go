// SPDX-License-Identifier: AGPL-3.0-only

package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.6.0", "0.5.3", true},
		{"v0.10.0", "0.9.9", true},
		{"0.5.3", "0.5.3", false},
		{"0.5.2", "0.5.3", false},
		{"1.0.0", "dev", false},
		{"0.6.0-rc.1", "0.5.0", false},
	} {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestEnabled(t *testing.T) {
	if Enabled("dev") || Enabled("0.5.3-4-gabc123") {
		t.Error("development builds must not check")
	}
	if !Enabled("0.5.3") {
		t.Error("release build: check expected")
	}
	t.Setenv("PULSEWARD_UPDATE_CHECK", "false")
	if Enabled("0.5.3") {
		t.Error("PULSEWARD_UPDATE_CHECK=false: no check expected")
	}
}

// The request carries the version in the User-Agent and nothing else: no query, no cookies, no body.
func TestFetch(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = w.Write([]byte(`{"tag_name":"v0.6.0","html_url":"https://github.com/pulseward/pulseward/releases/tag/v0.6.0","body":"notes"}`))
	}))
	defer srv.Close()
	r, err := fetch(context.Background(), srv.URL+"/latest", "0.5.3")
	if err != nil || r.Version != "0.6.0" || r.URL != "https://github.com/pulseward/pulseward/releases/tag/v0.6.0" {
		t.Fatalf("fetch = %+v, %v", r, err)
	}
	if got.URL.RawQuery != "" || got.ContentLength > 0 || len(got.Cookies()) > 0 || got.Header.Get("User-Agent") != "pulseward/0.5.3" {
		t.Errorf("request carried more than the version: %s %v", got.URL, got.Header)
	}
	for _, h := range []string{"Authorization", "X-Forwarded-For", "Referer"} {
		if got.Header.Get(h) != "" {
			t.Errorf("unexpected header %s", h)
		}
	}
}

func TestFetchRejects(t *testing.T) {
	for name, body := range map[string]string{
		"error":       "",
		"pre-release": `{"tag_name":"v0.6.0-rc.1","html_url":"https://github.com/x"}`,
		"foreign url": `{"tag_name":"v0.6.0","html_url":"https://evil.example/x"}`,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if body == "" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(body))
		}))
		if r, err := fetch(context.Background(), srv.URL, "0.5.3"); err == nil {
			t.Errorf("%s: got %+v, want an error", name, r)
		}
		srv.Close()
	}
}
