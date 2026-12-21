// SPDX-License-Identifier: AGPL-3.0-only

package safehttp

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func lookupMap(m map[string]string) Lookup {
	return func(_ context.Context, host string) ([]netip.Addr, error) {
		if ip, ok := m[host]; ok {
			return []netip.Addr{netip.MustParseAddr(ip)}, nil
		}
		return nil, errors.New("no such host")
	}
}

func TestBlocked(t *testing.T) {
	for ip, want := range map[string]bool{
		"127.0.0.1": true, "127.8.9.1": true, "::1": true, "10.1.2.3": true, "172.16.0.1": true, "192.168.1.1": true,
		"169.254.169.254": true, "fe80::1": true, "fd00::1": true, "100.64.0.1": true, "0.0.0.0": true, "::": true,
		"224.0.0.1": true, "ff02::1": true, "255.255.255.255": true, "::ffff:127.0.0.1": true, "::ffff:10.0.0.1": true,
		"64:ff9b::a00:1": true, "::7f00:1": true, "64:ff9b:1::a00:1": true, "2001:0:4136:e378:8000:63bf:3fff:fdd2": true, "2001:db8::1": true, "fec0::1": true,
		"1.1.1.1": false, "93.184.215.14": false, "2606:4700:4700::1111": false, "100.128.0.1": false,
	} {
		if got := Blocked(netip.MustParseAddr(ip)); got != want {
			t.Errorf("Blocked(%s) = %v, want %v", ip, got, want)
		}
	}
}

func TestCheckURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://hooks.slack.com/services/x": true, "http://example.com/hook": true,
		"ftp://example.com": false, "file:///etc/passwd": false, "https://": false, "https://localhost/x": false,
		"https://127.0.0.1/x": false, "https://[::1]/x": false, "https://169.254.169.254/latest": false,
		"https://user:pw@example.com": false, "https://api.localhost/": false,
	} {
		if err := CheckURL(raw); (err == nil) != ok {
			t.Errorf("CheckURL(%q) = %v, want ok=%v", raw, err, ok)
		}
	}
}

func TestClientBlocksPrivateTargets(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":"):]
	c := NewClient(lookupMap(map[string]string{"rebind.example": "127.0.0.1", "meta.example": "169.254.169.254"}))
	for _, u := range []string{
		srv.URL, // 127.0.0.1 literal
		"http://[::1]" + port,
		"http://10.0.0.1" + port,
		"http://169.254.169.254/latest/meta-data",
		"http://rebind.example" + port, // a name resolving to loopback
		"http://meta.example/",
	} {
		_, err := c.Get(u)
		if !errors.Is(err, ErrBlocked) {
			t.Errorf("GET %s: err = %v, want ErrBlocked", u, err)
		}
	}
	if hit {
		t.Fatal("a blocked request reached the server")
	}
	if _, err := c.Get("ftp://example.com/"); err == nil {
		t.Error("ftp allowed")
	}
}

func TestClientAllowsPublicAndCaps(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://127.0.0.1/", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(strings.Repeat("x", MaxBody+100)))
	}))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":"):]
	// The test server listens on loopback: pretend 127.0.0.1 is public, as a real public IP would be.
	c := newClient(lookupMap(map[string]string{"public.example": "127.0.0.1"}), func(ip netip.Addr) bool {
		return ip != netip.MustParseAddr("127.0.0.1") && Blocked(ip)
	})
	res, err := c.Get("http://public.example" + port + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if len(b) != MaxBody {
		t.Fatalf("body %d bytes, want cap %d", len(b), MaxBody)
	}
	res, err = c.Get("http://public.example" + port + "/redirect")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("redirect followed: %d", res.StatusCode)
	}
}

func TestAllowPrivateOptIn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hop":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/meta":
			http.Redirect(w, r, "http://169.254.169.254/", http.StatusFound)
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()
	if _, err := New(Options{}).Get(srv.URL); !errors.Is(err, ErrBlocked) {
		t.Fatalf("default: err = %v, want ErrBlocked", err)
	}
	c := New(Options{AllowPrivate: true, MaxRedirects: 3})
	res, err := c.Get(srv.URL + "/hop")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != 200 || res.Request.URL.Path != "/ok" {
		t.Fatalf("redirect not followed: %d %s", res.StatusCode, res.Request.URL)
	}
	// Link-local (cloud metadata) stays blocked, also behind a redirect.
	if _, err := c.Get(srv.URL + "/meta"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("metadata: err = %v, want ErrBlocked", err)
	}
	if _, err := Dialer(nil, false)(t.Context(), "tcp", srv.Listener.Addr().String()); !errors.Is(err, ErrBlocked) {
		t.Fatalf("dialer: err = %v, want ErrBlocked", err)
	}
}

func TestTLSOption(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()
	if _, err := New(Options{AllowPrivate: true}).Get(srv.URL); err == nil {
		t.Fatal("self-signed certificate accepted without TLS option")
	}
	res, err := New(Options{AllowPrivate: true, TLS: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true}).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.TLS == nil || res.StatusCode != 200 {
		t.Fatalf("unexpected response %+v", res)
	}
}

func TestMetadataStaysBlocked(t *testing.T) {
	blocked := blockedFunc(true) // the private opt-in
	for ip, want := range map[string]bool{"fd00:ec2::254": true, "fd00:ec2::23": true, "fd20:ce::254": true, "100.100.100.200": true, "::ffff:100.100.100.200": true,
		"169.254.169.254": true, "fd00::1": false, "100.100.100.201": false, "10.0.0.1": false} {
		if got := blocked(netip.MustParseAddr(ip)); got != want {
			t.Errorf("%s: %v, want %v", ip, got, want)
		}
	}
}

// OriginHeaders are gone after the first hop to another origin, also when a later hop leads back.
func TestOriginHeaders(t *testing.T) {
	var log []string
	var a, b *httptest.Server
	note := func(name string, r *http.Request) {
		log = append(log, name+r.URL.Path+"="+r.Header.Get("X-Key")+"/"+r.Header.Get("X-Other"))
	}
	a = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		note("a", r)
		switch r.URL.Path {
		case "/1":
			http.Redirect(w, r, "/2", http.StatusFound)
		case "/2":
			http.Redirect(w, r, b.URL+"/3", http.StatusFound)
		}
	}))
	defer a.Close()
	b = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		note("b", r)
		http.Redirect(w, r, a.URL+"/4", http.StatusFound)
	}))
	defer b.Close()
	req, _ := http.NewRequest("GET", a.URL+"/1", nil)
	req.Header.Set("X-Key", "k")
	req.Header.Set("X-Other", "o")
	res, err := New(Options{AllowPrivate: true, MaxRedirects: 5, OriginHeaders: []string{"x-key"}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if got := strings.Join(log, " "); got != "a/1=k/o a/2=k/o b/3=/o a/4=/o" {
		t.Fatal(got)
	}
}

// Options.Timeout also covers a TLS handshake slower than the default 5 s.
func TestTimeoutCoversHandshake(t *testing.T) {
	t.Parallel()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		time.Sleep(5500 * time.Millisecond)
		return nil, nil
	}}
	srv.StartTLS()
	defer srv.Close()
	res, err := New(Options{AllowPrivate: true, Timeout: 20 * time.Second, TLS: &tls.Config{InsecureSkipVerify: true}}).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
}
