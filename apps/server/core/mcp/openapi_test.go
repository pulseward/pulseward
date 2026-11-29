// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

func TestOpenAPI(t *testing.T) {
	routes := []kernel.APIRoute{
		{Method: "GET", Path: "/api/v1/orgs", Module: "tenancy", Scope: "user"},
		{Method: "GET", Path: "/api/v1/orgs/{org}/uptime/monitors", Module: "uptime", Permission: "uptime.monitors.view", Scope: "orgwide"},
		{Method: "POST", Path: "/api/v1/orgs/{org}/uptime/monitors", Module: "uptime", Permission: "uptime.monitors.manage", Scope: "orgwide"},
		{Method: "PUT", Path: "/api/v1/orgs/{org}/projects/{project}/uptime/alerts", Module: "uptime", Permission: "uptime.settings.manage", Scope: "project"},
	}
	doc := openAPI(routes, "https://pw.example.com", "Push URL = {{ORIGIN}} + pushPath")
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Info    struct{ Description string }
		Servers []struct{ URL string }
		Tags    []struct{ Name string }
		Paths   map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Description string
			Parameters  []struct{ Name, In string }
			RequestBody *struct{} `json:"requestBody"`
		}
	}
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	if d.Servers[0].URL != "https://pw.example.com/api/v1" {
		t.Errorf("server %q", d.Servers[0].URL)
	}
	if len(d.Tags) != 2 || d.Tags[0].Name != "tenancy" || d.Tags[1].Name != "uptime" {
		t.Errorf("tags %+v", d.Tags)
	}
	if want := "Push URL = https://pw.example.com + pushPath"; !strings.Contains(d.Info.Description, want) {
		t.Errorf("description lacks %q", want)
	}
	list := d.Paths["/orgs/{org}/uptime/monitors"]["get"]
	if len(list.Parameters) != 2 || list.Parameters[0].Name != "org" || list.Parameters[1].Name != "project" || list.Parameters[1].In != "query" {
		t.Errorf("orgwide params %+v", list.Parameters)
	}
	if list.RequestBody != nil || d.Paths["/orgs/{org}/uptime/monitors"]["post"].RequestBody == nil {
		t.Error("only writes take a body")
	}
	alerts := d.Paths["/orgs/{org}/projects/{project}/uptime/alerts"]["put"]
	if len(alerts.Parameters) != 2 || alerts.OperationID != "put_orgs_org_projects_project_uptime_alerts" || !strings.Contains(alerts.Description, "`uptime.settings.manage`") {
		t.Errorf("project route %+v", alerts)
	}
}
