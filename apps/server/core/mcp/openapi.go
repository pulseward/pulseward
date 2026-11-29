// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

var pathParam = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)

var operationID = strings.NewReplacer("/", "_", "{", "", "}", "", "-", "_")

var scopeText = map[string]string{
	"user":    "Signed-in user.",
	"org":     "Organization.",
	"project": "The project in the path.",
	"orgwide": "All projects you may see with the permission; `?project=<slug>` narrows them (repeatable).",
}

// openAPI is an OpenAPI 3.1 document of the routes: methods, paths, path parameters, the project
// filter, permissions and scopes, for an interactive API client (the dashboard's API explorer).
// ponytail: no request or response schemas, the router does not know them; the request
// reference (reference.md) is the description. Add schemas per route when a module declares them.
func openAPI(routes []kernel.APIRoute, baseURL, reference string) map[string]any {
	paths := map[string]map[string]any{}
	var tags []map[string]any
	seenTag := map[string]bool{}
	for _, rt := range routes {
		path := strings.TrimPrefix(rt.Path, "/api/v1")
		params := []map[string]any{}
		for _, m := range pathParam.FindAllStringSubmatch(path, -1) {
			params = append(params, map[string]any{"name": m[1], "in": "path", "required": true, "schema": map[string]any{"type": "string"}})
		}
		if rt.Scope == "orgwide" {
			params = append(params, map[string]any{"name": "project", "in": "query", "description": "Project slug filter (repeatable)",
				"schema": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, "style": "form", "explode": true})
		}
		desc := scopeText[rt.Scope]
		if rt.Permission != "" {
			desc = "Permission `" + rt.Permission + "`. " + desc
		}
		op := map[string]any{
			"operationId": strings.ToLower(rt.Method) + operationID.Replace(path),
			"tags":        []string{rt.Module},
			"description": desc,
			"parameters":  params,
			"responses": map[string]any{
				"200":     map[string]any{"description": "OK", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{}}}},
				"default": map[string]any{"description": "Error", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Error"}}}},
			},
		}
		if rt.Method == http.MethodPost || rt.Method == http.MethodPut || rt.Method == http.MethodPatch {
			op["requestBody"] = map[string]any{"content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"type": "object"}}}}
		}
		if paths[path] == nil {
			paths[path] = map[string]any{}
		}
		paths[path][strings.ToLower(rt.Method)] = op
		if !seenTag[rt.Module] {
			seenTag[rt.Module] = true
			tags = append(tags, map[string]any{"name": rt.Module})
		}
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":   "Pulseward API",
			"version": "v1",
			"description": "Send a personal API token (Account > API tokens) as `Authorization: Bearer pwt_...`; it acts as you, limited to its scopes. " +
				"A 422 answer lists the invalid fields, 404 means missing or not permitted (the same answer on purpose), 403 `token_not_allowed` means the route needs a dashboard session.\n\n" +
				strings.ReplaceAll(reference, "{{ORIGIN}}", baseURL),
		},
		"servers": []map[string]any{{"url": baseURL + "/api/v1"}},
		"tags":    tags,
		"paths":   paths,
		// A token, or none: the dashboard's explorer sends the session.
		"security": []map[string]any{{"token": []string{}}, {}},
		"components": map[string]any{
			"securitySchemes": map[string]any{"token": map[string]any{"type": "http", "scheme": "bearer", "description": "Personal API token (pwt_...)"}},
			"schemas": map[string]any{"Error": map[string]any{"type": "object", "properties": map[string]any{"error": map[string]any{"type": "object", "properties": map[string]any{
				"code": map[string]any{"type": "string"}, "message": map[string]any{"type": "string"},
				"fields": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
			}}}}},
		},
	}
}

func (m *Module) getOpenAPI(w http.ResponseWriter, r *http.Request) error {
	p, _ := kernel.PrincipalFrom(r.Context())
	kernel.WriteJSON(w, http.StatusOK, openAPI(routesFor(m.cfg.Routes(), p, ""), m.cfg.BaseURL, reference))
	return nil
}
