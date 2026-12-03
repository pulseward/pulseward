// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"encoding/json"
	"flag"
	"os"
	"testing"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata/requests.json")

// requestCase is one prompt request; the web's kernel/mcp.test.ts reads the same file, so the
// texts the Connect page and Fix with AI copy stay equal to the server's prompts.
type requestCase struct {
	Org     string `json:"org"`
	Project string `json:"project,omitempty"`
	Target  string `json:"target,omitempty"`
	Text    string `json:"text"`
}

// TestRequestsGolden pins setupRequest, fixRequest, analyzeRequest and checkRequest (go test ./core/mcp -run Golden -update rewrites them).
func TestRequestsGolden(t *testing.T) {
	got := map[string][]requestCase{
		"setup": {{Org: ""}, {Org: "acme"}, {Org: "acme", Project: "web"}},
		"fix":   {{Target: "WEB-42", Org: "acme"}, {Target: "trace:0af7651916cd43dd8448eb211c80319c", Org: "acme"}},
		"analyze": {
			{Target: "https://p.example/acme/security/events?type=auth.*%2Capi.key.invalid&outcome=failed&range=24h&project=web", Org: "acme"},
			{Target: "finding:0193c7a4-0d2e-7c11-9f0e-3b4f2a1c5d6e", Org: "acme"},
			{Target: "bad target \"x\"", Org: "acme"},
		},
		"check": {{Org: "acme"}, {Org: "acme", Project: "web"}},
	}
	for i, c := range got["setup"] {
		got["setup"][i].Text = setupRequest(c.Org, c.Project)
	}
	for i, c := range got["fix"] {
		got["fix"][i].Text = fixRequest(c.Target, c.Org)
	}
	for i, c := range got["analyze"] {
		got["analyze"][i].Text = analyzeRequest(c.Target, c.Org)
	}
	for i, c := range got["check"] {
		got["check"][i].Text = checkRequest(c.Org, c.Project)
	}
	b, _ := json.MarshalIndent(got, "", "  ")
	b = append(b, '\n')
	if *updateGolden {
		if err := os.WriteFile("testdata/requests.json", b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/requests.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(b) {
		t.Errorf("requests changed: run with -update and change the web's kernel/mcp.ts to match\n%s", b)
	}
}
