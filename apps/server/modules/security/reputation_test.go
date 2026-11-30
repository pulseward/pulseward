// SPDX-License-Identifier: AGPL-3.0-only

package security

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseReputationLists(t *testing.T) {
	l, err := parseIPLines([]byte("# comment\n203.0.113.5\n\n; other\n2001:4860::/32\n198.51.100.0/24\n"))
	if list := l.Prefixes; err != nil || len(list) != 3 || list[0] != netip.MustParsePrefix("203.0.113.5/32") {
		t.Fatalf("lines: %v %v", list, err)
	}
	for _, bad := range []string{
		"203.0.113.5\n<html>error</html>\n", // an error page instead of the list
		"10.0.0.0/8\n",                      // private
		"172.0.0.0/8\n",                     // contains 172.16.0.0/12
		"100.64.1.0/24\n",                   // shared address space (CGNAT)
		"::ffff:203.0.113.5/128\n",          // IPv4-mapped
		"fc00::/16\n",                       // unique local
		"127.0.0.1\n",                       // loopback
		"0.0.0.0/0\n",                       // too broad
		"2000::/3\n",                        // too broad
		"fe80::1%eth0\n",                    // zone, link-local
	} {
		if _, err := parseIPLines([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	var many strings.Builder
	for i := range repMaxEntries + 1 {
		fmt.Fprintf(&many, "%d.%d.%d.1\n", 11+i/65536, i/256%256, i%256)
	}
	if _, err := parseIPLines([]byte(many.String())); err == nil || !strings.Contains(err.Error(), "entries") {
		t.Errorf("no entry cap: %v", err)
	}

	drop := `{"cidr":"203.0.113.0/24","sblid":"SBL1","rir":"apnic"}
{"cidr":"2001:db8:1::/48","sblid":"SBL2","rir":"ripencc"}
{"type":"metadata","timestamp":1796036204,"size":100,"records":2,"copyright":"(c) 2026 The Spamhaus Project SLU","terms":"https://www.spamhaus.org/drop/terms/"}
`
	if list, err := parseDropJSON([]byte(drop)); err != nil || len(list.Prefixes) != 2 || list.Copyright != "(c) 2026 The Spamhaus Project SLU" ||
		list.ListedAt == nil || list.ListedAt.Unix() != 1796036204 {
		t.Fatalf("drop: %+v %v", list, err)
	}
	for _, bad := range []string{
		`{"cidr":"203.0.113.0/24"}` + "\n",                                            // truncated: no metadata line
		`{"cidr":"nonsense"}` + "\n" + `{"type":"metadata"}` + "\n",                   // not a CIDR
		`{"sblid":"SBL1"}` + "\n" + `{"type":"metadata"}` + "\n",                      // no cidr
		"not json\n" + `{"type":"metadata"}` + "\n",                                   // not JSON
		`{"cidr":"192.168.0.0/16"}` + "\n" + `{"type":"metadata"}` + "\n",             // private
		`{"cidr":"203.0.113.0/24"}` + "\n" + `{"type":"metadata","records":2}` + "\n", // fewer records than announced
	} {
		if _, err := parseDropJSON([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestReputationFetchLimits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			_, _ = w.Write([]byte(strings.Repeat("203.0.113.5\n", repMaxBody/12+1)))
		case "/empty":
		case "/gone":
			http.Error(w, "gone", http.StatusGone)
		}
	}))
	defer srv.Close()
	r := newReputation()
	for path, want := range map[string]string{"/big": "larger than", "/empty": "empty list", "/gone": "answered 410"} {
		_, err := r.fetch(context.Background(), repSource{Name: "x", URL: srv.URL + path, Parse: parseIPLines})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
	}
	if list, err := r.fetch(context.Background(), repSource{Name: "x", URL: srv.URL + "/empty", Parse: parseIPLines, AllowEmpty: true}); err != nil || len(list.Prefixes) != 0 {
		t.Errorf("allowed empty: %v %v", list, err)
	}
}

// Lists are downloaded only while a project has reputation on; events of such projects get tagged,
// the policy carries only the categories the project blocks, and other projects see nothing of it.
func TestReputation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/tor":
			_, _ = w.Write([]byte("203.0.113.66\n2001:db8:66::1\n"))
		case "/drop":
			_, _ = w.Write([]byte(`{"cidr":"198.51.100.0/24"}` + "\n" + `{"type":"metadata","timestamp":1796036204,"records":1,"copyright":"(c) 2026 The Spamhaus Project SLU"}` + "\n"))
		case "/broken":
			_, _ = w.Write([]byte("<html>maintenance</html>"))
		}
	}))
	defer srv.Close()
	n := uniq()
	tor, drop, broken := "t_tor_"+n, "t_drop_"+n, "t_broken_"+n
	e.mod.rep.sources = []repSource{
		{tor, "tor", srv.URL + "/tor", parseIPLines, false},
		{drop, "spamhaus", srv.URL + "/drop", parseDropJSON, false},
		{broken, "botnet", srv.URL + "/broken", parseIPLines, false},
	}
	clean := func() {
		_, _ = e.pool.Exec(ctx, `DELETE FROM security.reputation_sources WHERE source LIKE 't\_%'`)
		_, _ = e.pool.Exec(ctx, `UPDATE security.policies SET reputation = false`) // test database only: earlier runs
	}
	clean()
	t.Cleanup(clean)

	if err := e.mod.refreshDue(ctx); err != nil || hits.Load() != 0 {
		t.Fatalf("downloaded while off: %d requests, %v", hits.Load(), err)
	}

	p, other := e.project("", ""), e.project("", "")
	owner := map[string]string{"X-Test-User": p.owner}
	put := func(body map[string]any) (int, []byte) {
		body["mode"], body["autoBlockMinutes"] = "monitor", 60
		code, _, b := e.do("PUT", p.papi("/policy"), owner, body)
		return code, b
	}
	if code, b := put(map[string]any{"reputationBlock": []string{"datacenter"}}); code != 422 || !strings.Contains(string(b), "reputationBlock") {
		t.Errorf("datacenter block: %d %s", code, b)
	}
	if code, b := put(map[string]any{"blockCountries": []string{"KP"}, "allowCountries": []string{"AT"}}); code != 422 || !strings.Contains(string(b), "allowCountries") {
		t.Errorf("allow and block countries: %d %s", code, b)
	}
	if code, b := put(map[string]any{"allowCountries": []string{"at", "de", "at"}, "reputation": true, "reputationBlock": []string{"tor"}}); code != 200 {
		t.Fatalf("put: %d %s", code, b)
	}
	if !e.audit.has("security.policy.updated", p.id) {
		t.Error("not audited")
	}
	if err := e.mod.refreshDue(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.mod.rep.reload(ctx, e.pool); err != nil {
		t.Fatal(err)
	}
	if got := hits.Load(); got != 3 {
		t.Errorf("%d downloads, want 3", got)
	}
	var bad string
	_ = e.pool.QueryRow(ctx, `SELECT error FROM security.reputation_sources WHERE source = $1`, broken).Scan(&bad)
	if !strings.Contains(bad, "not an IP address") {
		t.Errorf("broken source error %q", bad)
	}
	if err := e.mod.refreshDue(ctx); err != nil || hits.Load() != 3 {
		t.Errorf("not due yet but downloaded again: %d, %v", hits.Load(), err)
	}
	// A failure is retried after an hour, a success after a day, never sooner.
	_, _ = e.pool.Exec(ctx, `UPDATE security.reputation_sources SET checked_at = now() - interval '59 minutes' WHERE source LIKE 't\_%'`)
	if err := e.mod.refreshDue(ctx); err != nil || hits.Load() != 3 {
		t.Errorf("downloaded within the hour: %d, %v", hits.Load(), err)
	}
	_, _ = e.pool.Exec(ctx, `UPDATE security.reputation_sources SET checked_at = now() - interval '61 minutes' WHERE source LIKE 't\_%'`)
	if err := e.mod.refreshDue(ctx); err != nil || hits.Load() != 4 {
		t.Errorf("only the failed source is due after an hour: %d, %v", hits.Load(), err)
	}
	src, err := e.mod.repSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range src {
		if x.Source == drop && (x.Copyright != "(c) 2026 The Spamhaus Project SLU" || x.ListedAt == nil || x.Entries != 1) {
			t.Errorf("drop source %+v", x) // the list's date and copyright stay with the data (DROP terms)
		}
	}

	policy := func(pr proj) policyDoc {
		code, _, b := e.do("GET", "/ingest/security/v1/policy", map[string]string{"Authorization": "Bearer " + pr.key}, nil)
		if code != 200 {
			t.Fatalf("policy: %d %s", code, b)
		}
		var d policyDoc
		_ = json.Unmarshal(b, &d)
		return d
	}
	d := policy(p)
	if !slices.Equal(d.BlockReputation["tor"], []string{"203.0.113.66/32", "2001:db8:66::/64"}) || len(d.BlockReputation) != 1 {
		t.Errorf("blockReputation %v", d.BlockReputation)
	}
	if !slices.Equal(d.AllowCountries, []string{"AT", "DE"}) {
		t.Errorf("allowCountries %v", d.AllowCountries)
	}
	if od := policy(other); len(od.BlockReputation) != 0 || len(od.AllowCountries) != 0 {
		t.Errorf("other project's policy %v %v", od.BlockReputation, od.AllowCountries)
	}

	e.send(p, failedLogin("203.0.113.66", "r@x"), failedLogin("198.51.100.9", "r@x"), failedLogin("203.0.113.67", "r@x"))
	e.send(other, failedLogin("203.0.113.66", "r@x"))
	type events struct{ Events []eventJSON }
	tagged := get[events](e, p.api("/events?reputation=tor"), p.owner).Events
	if len(tagged) != 1 || tagged[0].IP != "203.0.113.66" || !slices.Equal(tagged[0].Reputation, []string{"tor"}) {
		t.Errorf("tor events %+v", tagged)
	}
	if s := get[events](e, p.api("/events?reputation=spamhaus"), p.owner).Events; len(s) != 1 || s[0].IP != "198.51.100.9" {
		t.Errorf("spamhaus events %+v", s)
	}
	if o := get[events](e, other.api("/events"), other.owner).Events; len(o) != 1 || len(o[0].Reputation) != 0 {
		t.Errorf("project without reputation got tags: %+v", o)
	}
	if code, _, _ := e.do("GET", p.api("/events?reputation=evil"), owner, nil); code != 422 {
		t.Errorf("bad reputation filter: %d", code)
	}
	if code, _, _ := e.do("GET", p.api("/events?reputation=tor"), map[string]string{"X-Test-User": other.owner}, nil); code != 404 {
		t.Errorf("other org's user read the events: %d", code)
	}
	prof := get[struct{ Reputation []string }](e, p.api("/ips/203.0.113.66"), p.owner)
	if !slices.Equal(prof.Reputation, []string{"tor"}) {
		t.Errorf("ip profile %v", prof.Reputation)
	}
	if o := get[struct{ Reputation []string }](e, other.api("/ips/203.0.113.66"), other.owner); len(o.Reputation) != 0 {
		t.Errorf("ip profile of an org without reputation %v", o.Reputation)
	}
	if got := e.mod.rep.tags(netip.MustParseAddr("2001:db8:66::2"), 16509); !slices.Equal(got, []string{"tor", "datacenter"}) {
		t.Errorf("tags of a /64 neighbour on AWS: %v", got)
	}

	// Turning reputation off keeps the categories but serves no ranges.
	if code, b := put(map[string]any{"reputation": false}); code != 200 {
		t.Fatalf("put: %d %s", code, b)
	}
	if d := policy(p); len(d.BlockReputation) != 0 || !slices.Equal(d.AllowCountries, []string{"AT", "DE"}) {
		t.Errorf("off: %v %v", d.BlockReputation, d.AllowCountries)
	}
}
