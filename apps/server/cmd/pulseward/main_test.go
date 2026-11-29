// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The server speaks HTTP/1.1 and cleartext HTTP/2 (what gRPC clients send without TLS).
func TestServerProtocols(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := newServer("", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(r.Proto)) }))
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	for _, h2 := range []bool{false, true} {
		tr := &http.Transport{Protocols: new(http.Protocols)}
		if h2 {
			tr.Protocols.SetUnencryptedHTTP2(true)
		} else {
			tr.Protocols.SetHTTP1(true)
		}
		res, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Get("http://" + ln.Addr().String() + "/")
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if want := map[bool]int{false: 1, true: 2}[h2]; res.ProtoMajor != want {
			t.Errorf("h2=%v: %s", h2, res.Proto)
		}
	}
}

func TestParseAdminArgs(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{[]string{"reset", "a@x"}, "reset a@x"},
		{[]string{"reset", "--disable-2fa", "a@x"}, "reset a@x --disable-2fa"},
		{[]string{"reset", "a@x", "--disable-2fa"}, "reset a@x --disable-2fa"},
		{[]string{"promote", "a@x"}, "promote a@x"},
		{[]string{"promote", "--disable-2fa", "a@x"}, ""},
		{[]string{"reset", "--disable2fa", "a@x"}, ""},
		{[]string{"reset", "--disable-2fa", "--disable-2fa", "a@x"}, ""},
		{[]string{"reset"}, ""},
		{[]string{"other", "a@x"}, ""},
	} {
		got, ok := parseAdminArgs(c.in)
		if s := strings.Join(got, " "); s != c.want || ok != (c.want != "") {
			t.Errorf("%v: %q %v", c.in, s, ok)
		}
	}
}
