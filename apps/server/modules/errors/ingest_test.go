package errors

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
)

func TestParseEnvelope(t *testing.T) {
	cases := []struct {
		name  string
		in    string
		types []string
		data  []string
		bad   bool
	}{
		{name: "newline items", in: "{\"event_id\":\"x\"}\n{\"type\":\"event\"}\n{\"a\":1}\n{\"type\":\"session\"}\n{}\n",
			types: []string{"event", "session"}, data: []string{`{"a":1}`, `{}`}},
		{name: "length items with newlines inside", in: "{}\n{\"type\":\"attachment\",\"length\":6}\nab\ncd\n\n{\"type\":\"event\",\"length\":2}\n{}",
			types: []string{"attachment", "event"}, data: []string{"ab\ncd\n", "{}"}},
		{name: "no final newline", in: "{}\n{\"type\":\"event\"}\n{\"b\":2}", types: []string{"event"}, data: []string{`{"b":2}`}},
		{name: "trailing empty lines", in: "{}\n{\"type\":\"event\"}\n{}\n\n\n", types: []string{"event"}, data: []string{"{}"}},
		{name: "zero length", in: "{}\n{\"type\":\"client_report\",\"length\":0}\n", types: []string{"client_report"}, data: []string{""}},
		{name: "header only", in: "{}"},
		{name: "junk", in: "hello world", bad: true},
		{name: "junk item header", in: "{}\nnope\n{}", bad: true},
		{name: "item without type", in: "{}\n{\"length\":2}\n{}", bad: true},
		{name: "length past end", in: "{}\n{\"type\":\"event\",\"length\":99}\n{}", bad: true},
		{name: "length mismatch", in: "{}\n{\"type\":\"event\",\"length\":1}\n{}\n", bad: true},
		{name: "negative length", in: "{}\n{\"type\":\"event\",\"length\":-1}\n{}", bad: true},
		{name: "empty", in: "", bad: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, items, err := parseEnvelope([]byte(c.in))
			if c.bad {
				if err == nil {
					t.Fatal("want error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != len(c.types) {
				t.Fatalf("got %d items, want %d", len(items), len(c.types))
			}
			for i, it := range items {
				if it.typ != c.types[i] || string(it.payload) != c.data[i] {
					t.Errorf("item %d = %s %q", i, it.typ, it.payload)
				}
			}
		})
	}
}

func compress(t *testing.T, enc string, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w io.WriteCloser
	switch enc {
	case "gzip":
		w = gzip.NewWriter(&buf)
	case "deflate":
		w = zlib.NewWriter(&buf)
	case "rawdeflate":
		w, _ = flate.NewWriter(&buf, flate.DefaultCompression)
	case "br":
		w = brotli.NewWriter(&buf)
	}
	_, _ = w.Write(b)
	_ = w.Close()
	return buf.Bytes()
}

func TestReadBody(t *testing.T) {
	plain := []byte(strings.Repeat("{\"type\":\"event\"}\n", 100))
	for _, enc := range []string{"", "gzip", "deflate", "rawdeflate", "br"} {
		body := plain
		header := enc
		if enc != "" {
			body = compress(t, enc, plain)
		}
		if enc == "rawdeflate" {
			header = "deflate"
		}
		r := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		r.Header.Set("Content-Encoding", header)
		got, err := readBody(r)
		if err != nil || !bytes.Equal(got, plain) {
			t.Errorf("%s: %v %q", enc, err, got)
		}
	}
	r := httptest.NewRequest("POST", "/", strings.NewReader("x"))
	r.Header.Set("Content-Encoding", "zstd")
	if _, err := readBody(r); err != errBadEncoding {
		t.Errorf("zstd: %v", err)
	}
	r = httptest.NewRequest("POST", "/", strings.NewReader("not gzip"))
	r.Header.Set("Content-Encoding", "gzip")
	if _, err := readBody(r); err != errBadBody {
		t.Errorf("broken gzip: %v", err)
	}
	// A zip bomb stops at the decompressed limit.
	bomb := compress(t, "gzip", make([]byte, maxBody+1))
	r = httptest.NewRequest("POST", "/", bytes.NewReader(bomb))
	r.Header.Set("Content-Encoding", "gzip")
	if _, err := readBody(r); err != errTooLarge {
		t.Errorf("bomb: %v", err)
	}
	if _, err := readMax(bytes.NewReader(make([]byte, 11)), 10); err != errTooLarge {
		t.Errorf("readMax: %v", err)
	}
}

func TestSentryKey(t *testing.T) {
	const key = "pwk_0123456789abcdefghijABCDEFGHIJ01"
	envelope := `{"event_id":"5d1f3a7c9b2e4f60a1b2c3d4e5f60718","dsn":"https://` + key + `@errors.example.com/ingest/errors/1"}` + "\n{\"type\":\"event\"}\n{}\n"
	cases := []struct {
		name string
		req  func() *http.Request
	}{
		{"x-sentry-auth", func() *http.Request {
			r := httptest.NewRequest("POST", "/ingest/errors/api/1/envelope/", nil)
			r.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_client=sentry.python/2.19.0, sentry_key="+key)
			return r
		}},
		{"authorization", func() *http.Request {
			r := httptest.NewRequest("POST", "/ingest/errors/api/1/store/", nil)
			r.Header.Set("Authorization", "Sentry sentry_key="+key+",sentry_version=7")
			return r
		}},
		{"query", func() *http.Request {
			return httptest.NewRequest("POST", "/ingest/errors/api/1/envelope/?sentry_version=7&sentry_key="+key, nil)
		}},
		{"envelope dsn, gzip", func() *http.Request {
			r := httptest.NewRequest("POST", "/ingest/errors/api/1/envelope/", bytes.NewReader(compress(t, "gzip", []byte(envelope))))
			r.Header.Set("Content-Encoding", "gzip")
			return r
		}},
	}
	for _, c := range cases {
		r := c.req()
		if got := sentryKey(r); got != key {
			t.Errorf("%s: got %q", c.name, got)
		}
		if c.name == "envelope dsn, gzip" {
			if body, err := readBody(r); err != nil || string(body) != envelope {
				t.Errorf("body not replayed: %q %v", body, err)
			}
		}
	}
	if got := sentryKey(httptest.NewRequest("POST", "/ingest/errors/api/1/envelope/", strings.NewReader("{}\n"))); got != "" {
		t.Errorf("no key: %q", got)
	}
}

// countingReader counts the bytes read from it.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// Without a header or query key, only the first line (at most maxDSNScan decompressed bytes) is
// read before authentication: a bomb or a huge body costs nothing until the key is valid.
func TestSentryKeyPreAuthBound(t *testing.T) {
	for _, enc := range []string{"gzip", "br", "deflate", ""} {
		plain := make([]byte, maxBody) // no newline at all
		body := plain
		if enc != "" {
			body = compress(t, enc, plain)
		}
		cr := &countingReader{r: bytes.NewReader(body)}
		r := httptest.NewRequest("POST", "/ingest/errors/api/1/envelope/", nil)
		r.Body = io.NopCloser(cr)
		r.Header.Set("Content-Encoding", enc)
		if got := sentryKey(r); got != "" {
			t.Errorf("%s: key %q", enc, got)
		}
		if limit := maxDSNScan + 64<<10; cr.n > limit { // decoder read-ahead aside, nothing beyond the scan
			t.Errorf("%s: read %d of %d bytes before auth", enc, cr.n, len(body))
		}
	}
	// The header line found within the cap; the rest of a large body is not read yet.
	envelope := append([]byte(`{"dsn":"https://pwk_0123456789abcdefghijABCDEFGHIJ01@x/ingest/errors/1"}`+"\n"), make([]byte, maxBody-1000)...)
	cr := &countingReader{r: bytes.NewReader(envelope)}
	r := httptest.NewRequest("POST", "/ingest/errors/api/1/envelope/", nil)
	r.Body = io.NopCloser(cr)
	if got := sentryKey(r); got != "pwk_0123456789abcdefghijABCDEFGHIJ01" || cr.n > maxDSNScan {
		t.Errorf("key %q after reading %d bytes", got, cr.n)
	}
	if b, err := readBody(r); err != nil || !bytes.Equal(b, envelope) {
		t.Errorf("replayed body: %d bytes, %v", len(b), err)
	}
}

func TestRateLimit(t *testing.T) {
	l := newLimiter(defaultRate)
	now := testNow
	for i := range int(l.burst) {
		if ok, _ := l.allow("p", now); !ok {
			t.Fatalf("denied after %d", i)
		}
	}
	ok, wait := l.allow("p", now)
	if ok || wait <= 0 {
		t.Fatalf("burst exceeded: %v %v", ok, wait)
	}
	if ok, _ := l.allow("other", now); !ok {
		t.Error("other project limited")
	}
	if ok, _ := l.allow("p", now.Add(wait)); !ok {
		t.Error("no refill")
	}
}
