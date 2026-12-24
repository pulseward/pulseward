// SPDX-License-Identifier: AGPL-3.0-only

// Package mcp is the Model Context Protocol endpoint (POST /mcp, Streamable HTTP, stateless, JSON
// responses). An AI assistant connects with a personal API token and sets up Pulseward for an app:
// projects, API keys, monitors, alert rules, and gets the integration prompts to wire the app.
//
// Every tool is a call into the dashboard API (/api/v1) on the same mux with the caller's token, so
// authentication, token scopes, permissions, validation and audit are exactly the HTTP API's. The
// module owns no schema and no permissions.
package mcp

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/internal/update"
	"github.com/pulseward/pulseward/apps/server/kernel"
)

//go:embed guide.md
var guide string

//go:embed reference.md
var reference string

//go:embed debug.md
var debugReference string

const (
	maxRequest  = 1 << 20  // JSON-RPC request body
	maxResponse = 64 << 10 // API response handed to the assistant; larger ones become a summary
	maxCapture  = 8 << 20  // API response read to summarize it
	// Newest first; an unknown client version gets the newest.
	serverName = "pulseward"
)

var protocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

// Config wires the module. Handler is the mux the API routes are mounted on; Routes and Modules are
// read lazily (after Platform.Register); Prompts holds prompts/<module>.md from the web build.
type Config struct {
	BaseURL string
	Handler http.Handler
	Auth    kernel.Authenticator
	Routes  func() []kernel.APIRoute
	Modules func() []kernel.Module
	Prompts fs.FS
}

type Module struct {
	deps kernel.Deps
	cfg  Config
}

func New(deps kernel.Deps, cfg Config) *Module {
	cfg.BaseURL = strings.TrimSuffix(cfg.BaseURL, "/")
	return &Module{deps: deps, cfg: cfg}
}

func (m *Module) Info() kernel.Info                { return kernel.Info{ID: "mcp", Label: "MCP", Core: true} }
func (m *Module) Migrations() fs.FS                { return nil }
func (m *Module) Permissions() []kernel.Permission { return nil }

func (m *Module) Register(r *kernel.Router) error {
	r.PublicAt("POST", "/mcp", m.serve)
	// No server-initiated stream and no sessions: GET and DELETE are not offered.
	notAllowed := func(w http.ResponseWriter, _ *http.Request) error {
		w.Header().Set("Allow", "POST")
		return kernel.Errorf(http.StatusMethodNotAllowed, "method_not_allowed", "Use POST.")
	}
	r.PublicAt("GET", "/mcp", notAllowed)
	r.PublicAt("DELETE", "/mcp", notAllowed)
	// The API reference page of the dashboard (Account > API reference): the route catalog as the
	// caller's token scopes see it (everything for a session), the request reference, the MCP URL.
	r.UserOrToken("GET", "/reference", m.getReference)
	// The same catalog as OpenAPI for the API explorer (Scalar) on that page.
	r.UserOrToken("GET", "/openapi.json", m.getOpenAPI)
	// The server version, for signed-in users only (not advertised to scanners); instance admins
	// also get the newest release from the update check.
	r.UserOrToken("GET", "/version", func(w http.ResponseWriter, r *http.Request) error {
		out := map[string]any{"version": config.Version}
		if p, _ := kernel.PrincipalFrom(r.Context()); p.InstanceAdmin {
			if rel := update.Latest(); rel != nil {
				out["latest"] = rel.Version
				out["latestUrl"] = rel.URL
				out["updateAvailable"] = update.Newer(rel.Version, config.Version)
			}
		}
		kernel.WriteJSON(w, http.StatusOK, out)
		return nil
	})
	return nil
}

func (m *Module) getReference(w http.ResponseWriter, r *http.Request) error {
	p, _ := kernel.PrincipalFrom(r.Context())
	kernel.WriteJSON(w, http.StatusOK, map[string]any{
		"routes":    routesFor(m.cfg.Routes(), p, ""),
		"reference": strings.ReplaceAll(reference, "{{ORIGIN}}", m.cfg.BaseURL),
		"mcpUrl":    m.cfg.BaseURL + "/mcp",
	})
	return nil
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (m *Module) serve(w http.ResponseWriter, r *http.Request) error {
	// DNS rebinding: a browser page on another origin must not drive the endpoint.
	if o := r.Header.Get("Origin"); o != "" && o != m.cfg.BaseURL {
		return kernel.Errorf(http.StatusForbidden, "origin", "Origin not allowed.")
	}
	if kernel.BearerKey(r) == "" {
		return m.unauthorized(w)
	}
	p, err := m.cfg.Auth.Authenticate(r)
	if errors.Is(err, kernel.ErrUnauthenticated) {
		return m.unauthorized(w)
	}
	if err != nil {
		return fmt.Errorf("mcp authenticate: %w", err)
	}
	read := kernel.BodyTimeout(w, r)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequest))
	read()
	if err != nil {
		return kernel.Errorf(http.StatusRequestEntityTooLarge, "too_large", "Request body over 1 MB.")
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil || req.JSONRPC != "2.0" {
		writeRPC(w, nil, nil, &rpcError{-32700, "parse error: expected one JSON-RPC 2.0 message"})
		return nil
	}
	// Notifications and client responses get no answer.
	if len(req.ID) == 0 || req.Method == "" {
		w.WriteHeader(http.StatusAccepted)
		return nil
	}
	result, rerr := m.dispatch(r, p, req)
	writeRPC(w, req.ID, result, rerr)
	return nil
}

func (m *Module) unauthorized(w http.ResponseWriter) error {
	w.Header().Set("WWW-Authenticate", `Bearer realm="pulseward"`)
	return kernel.Errorf(http.StatusUnauthorized, "unauthenticated",
		"Send a Pulseward API token as Authorization: Bearer pwt_... (create one in Account > API tokens).")
}

func writeRPC(w http.ResponseWriter, id json.RawMessage, result any, e *rpcError) {
	out := map[string]any{"jsonrpc": "2.0", "id": id}
	if id == nil {
		out["id"] = nil
	}
	if e != nil {
		out["error"] = e
	} else {
		out["result"] = result
	}
	kernel.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) dispatch(r *http.Request, p kernel.Principal, req rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		var in struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &in)
		v := protocolVersions[0]
		if slices.Contains(protocolVersions, in.ProtocolVersion) {
			v = in.ProtocolVersion
		}
		return map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{}, "prompts": map[string]any{}},
			"serverInfo":      map[string]any{"name": serverName, "title": "Pulseward", "version": config.Version},
			"instructions":    instructions,
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": toolList}, nil
	case "prompts/list":
		return map[string]any{"prompts": []any{setupPrompt, fixPrompt, analyzePrompt, checkPrompt}}, nil
	case "prompts/get":
		var in struct {
			Name      string            `json:"name"`
			Arguments map[string]string `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &in); err != nil {
			return nil, &rpcError{-32602, "unknown prompt"}
		}
		var def map[string]any
		var text string
		a := in.Arguments
		switch in.Name {
		case "setup":
			def, text = setupPrompt, setupRequest(a["org"], a["project"])
		case "fix":
			def, text = fixPrompt, fixRequest(a["target"], a["org"])
		case "analyze":
			def, text = analyzePrompt, analyzeRequest(a["target"], a["org"])
		case "check":
			def, text = checkPrompt, checkRequest(a["org"], a["project"])
		default:
			return nil, &rpcError{-32602, "unknown prompt"}
		}
		return map[string]any{
			"description": def["description"],
			"messages":    []any{map[string]any{"role": "user", "content": map[string]any{"type": "text", "text": text}}},
		}, nil
	case "tools/call":
		var in struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &in); err != nil {
			return nil, &rpcError{-32602, "invalid params"}
		}
		t, ok := tools[in.Name]
		if !ok {
			return nil, &rpcError{-32602, "unknown tool " + in.Name}
		}
		args := map[string]any{}
		if len(in.Arguments) > 0 && string(in.Arguments) != "null" {
			if err := json.Unmarshal(in.Arguments, &args); err != nil {
				return toolResult("arguments must be a JSON object", true), nil
			}
		}
		text, isErr := t.run(m, r, p, args)
		return toolResult(text, isErr), nil
	}
	return nil, &rpcError{-32601, "method not found: " + req.Method}
}

// setupPrompt is the MCP prompt clients offer as a command (Claude Code: /mcp__pulseward__setup).
var setupPrompt = map[string]any{
	"name": "setup", "title": "Set up Pulseward",
	"description": "Integrate this app with Pulseward and configure Pulseward for it (keys, environments, channel, monitors, alert rules).",
	"arguments": []any{
		map[string]any{"name": "org", "description": "Organization slug (optional)"},
		map[string]any{"name": "project", "description": "Project slug (optional)"},
	},
}

// setupRequest is the one-paragraph request that starts the setup. The Connect page copies the same
// text (web kernel/mcp.ts mcpSetupPrompt): change both together; testdata/requests.json pins both. Arguments that are no slug are ignored.
func setupRequest(org, project string) string {
	where, args := "", ""
	if slugRe.MatchString(org) {
		where, args = fmt.Sprintf(" in the organization %q", org), fmt.Sprintf(" with org %q", org)
		if slugRe.MatchString(project) {
			where += fmt.Sprintf(", project %q", project)
			args += fmt.Sprintf(" and project %q", project)
		}
	}
	return "Set up Pulseward for the app in this repository" + where + ", using the Pulseward MCP tools. Call get_setup_guide" + args +
		" first and follow it (it lists the products; fetch each product's integration prompt with get_setup_guide products when you need it):" +
		" integrate the app and configure Pulseward (environments, API keys, a notification channel, uptime monitors, alert rules)." +
		" Propose a plan and ask me before you create or change anything; ask me whatever you cannot find out yourself."
}

// fixPrompt, analyzePrompt and checkPrompt start the workflows of debug.md (Claude Code:
// /mcp__pulseward__fix WEB-42 acme, /mcp__pulseward__analyze <dashboard URL> acme,
// /mcp__pulseward__check acme web). Arguments go in that order.
var fixPrompt = map[string]any{
	"name": "fix", "title": "Fix a problem from Pulseward",
	"description": "Investigate one problem from Pulseward (an Errors issue, trace, finding, monitor or incident), fix its cause in this repository and record the outcome in Pulseward.",
	"arguments": []any{
		map[string]any{"name": "target", "description": "Errors short ID (WEB-42), trace:<id>, finding:<id>, event:<id>, monitor:<id>, incident:<id> or a dashboard URL", "required": true},
		map[string]any{"name": "org", "description": "Organization slug (optional)"},
	},
}

var analyzePrompt = map[string]any{
	"name": "analyze", "title": "Analyze data from Pulseward",
	"description": "Read one item or a filtered dashboard view from Pulseward (a list, an overview, logs, security events), explain what it shows and recommend what to do, without changing anything.",
	"arguments": []any{
		map[string]any{"name": "target", "description": "A dashboard URL (filters included) or an ID as for fix: WEB-42, trace:<id>, finding:<id>, event:<id>, monitor:<id>, incident:<id>", "required": true},
		map[string]any{"name": "org", "description": "Organization slug (optional)"},
	},
}

var checkPrompt = map[string]any{
	"name": "check", "title": "Check Pulseward for open work",
	"description": "Look through every product for what is open (regressions, new errors, firing alerts, security findings, failing monitors), report it and work through it.",
	"arguments": []any{
		map[string]any{"name": "org", "description": "Organization slug (optional)"},
		map[string]any{"name": "project", "description": "Project slug (optional)"},
	},
}

// targetRe limits the fix and analyze target to an ID, a prefixed ID or a URL without spaces or
// quotes, so the argument cannot smuggle text into the request. 2000 characters fit a filtered list's
// URL; the web encodes everything else (kernel/mcp.ts mcpTarget: change both together).
// (Go's regexp caps repetition counts at 1000, so the length is checked apart.)
var targetRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:/._?=&%#+*,@~!()-]*$`)

func validTarget(t string) bool { return len(t) <= 2000 && targetRe.MatchString(t) }

// fixRequest, analyzeRequest and checkRequest are the requests the prompts send. The web copies them
// as a command (kernel/mcp.ts mcpCommand: arguments and their order change together) and as text
// (mcpFixRequest, mcpAnalyzeRequest, mcpCheckRequest, pinned by testdata/requests.json on both sides).
func fixRequest(target, org string) string {
	what, in := targetIn(target, org, "the problem I will name")
	return "Investigate and fix " + what + " from Pulseward" + in + " in this repository, using the Pulseward MCP tools." +
		` Call get_api_reference with topic "debug" first and follow its "Fix one problem" steps: find the root cause in Pulseward's data and the code,` +
		" fix it with a test, then propose the Pulseward side (comment, resolve) and apply it after my OK."
}

func analyzeRequest(target, org string) string {
	what, in := targetIn(target, org, "what I will name")
	return "Analyze " + what + " from Pulseward" + in + ", using the Pulseward MCP tools." +
		` Call get_api_reference with topic "debug" first and follow its "Analyze" steps: read what it shows, explain what happened and what matters most,` +
		" and recommend what to do. Change nothing in Pulseward or the code until I say which of it to do."
}

// targetIn quotes a valid target (else fallback) and names a valid org.
func targetIn(target, org, fallback string) (what, in string) {
	what = fallback
	if validTarget(target) {
		what = fmt.Sprintf("%q", target)
	}
	if slugRe.MatchString(org) {
		in = fmt.Sprintf(" in the organization %q", org)
	}
	return what, in
}

func checkRequest(org, project string) string {
	where := " for the app in this repository"
	if slugRe.MatchString(org) {
		where = fmt.Sprintf(" in the organization %q", org)
		if slugRe.MatchString(project) {
			where += fmt.Sprintf(", project %q", project)
		}
	}
	return "Check Pulseward" + where + " for open work, using the Pulseward MCP tools." +
		` Call get_api_reference with topic "debug" first and follow its "Check for open work" steps: list what is open in every product and what to do about it,` +
		" then work through it: fix code problems in this repository one by one, and apply the Pulseward changes after my OK on the list."
}

func toolResult(text string, isErr bool) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isErr}
}

// call runs one dashboard API request with the caller's credentials and request origin.
func (m *Module) call(r *http.Request, method, path string, query url.Values, body any) (int, []byte, error) {
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "..") || strings.Contains(path, "//") || strings.ContainsAny(path, "?#\\") {
		return 0, nil, errors.New("path must start with / and must not contain .., //, ? or # (put query parameters into query)")
	}
	u := "/api/v1" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rd io.Reader = http.NoBody // handlers may read r.Body, which a server request never has nil
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(r.Context(), method, u, rd)
	if err != nil {
		return 0, nil, err
	}
	req.RemoteAddr = r.RemoteAddr
	for _, h := range []string{"Authorization", "X-Request-Id"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	req.Header["X-Forwarded-For"] = r.Header.Values("X-Forwarded-For") // every line: kernel meta counts hops from the last
	req.Header.Set("User-Agent", strings.TrimSpace(r.UserAgent()+" pulseward-mcp"))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := &recorder{header: http.Header{}}
	m.cfg.Handler.ServeHTTP(rec, req)
	if rec.code == 0 {
		rec.code = http.StatusOK
	}
	return rec.code, rec.buf.Bytes(), nil
}

// fit returns an answer for the assistant: as it is up to maxResponse, else a summary (summarize).
// Tools that parse an answer themselves read it before, in full.
func fit(body []byte) []byte {
	if len(body) <= maxResponse {
		return body
	}
	return summarize(body, len(body) >= maxCapture)
}

// summarize replaces an answer over maxResponse with valid JSON describing its shape: top-level
// keys, array lengths and short scalars (cursors, totals), so the assistant can ask again narrower
// instead of reading a body cut mid-value. cut: the answer was cut at maxCapture.
func summarize(body []byte, cut bool) []byte {
	size := fmt.Sprintf("%d KB", len(body)>>10)
	if cut {
		size = fmt.Sprintf("over %d MB", maxCapture>>20)
	}
	out := map[string]any{
		"truncated": true,
		"note": fmt.Sprintf("The answer is %s, over the %d KB limit, so only its shape is shown. Ask again narrower: filters, a smaller limit, the cursor of the previous page (nextCursor, before or next), a shorter time range, or one item by its ID.",
			size, maxResponse>>10),
	}
	var v any
	if cut || json.Unmarshal(body, &v) != nil {
		return mustJSON(out)
	}
	out["shape"] = shape(v, 0)
	return mustJSON(out)
}

// shape describes a JSON value: objects keep their keys (two levels, up to 50), arrays become their length,
// strings over 200 characters their length.
func shape(v any, depth int) any {
	switch x := v.(type) {
	case map[string]any:
		if depth >= 2 || len(x) > 50 {
			return fmt.Sprintf("object with %d keys", len(x))
		}
		o := make(map[string]any, len(x))
		for k, e := range x {
			o[k] = shape(e, depth+1)
		}
		return o
	case []any:
		return fmt.Sprintf("array of %d", len(x))
	case string:
		if len(x) > 200 {
			return fmt.Sprintf("string of %d characters", len(x))
		}
	}
	return v
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// recorder captures a handler's response up to maxCapture bytes.
type recorder struct {
	header http.Header
	code   int
	buf    bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }
func (r *recorder) WriteHeader(code int) {
	if r.code == 0 {
		r.code = code
	}
}
func (r *recorder) Write(b []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	if room := maxCapture - r.buf.Len(); len(b) > room {
		r.buf.Write(b[:max(room, 0)])
	} else {
		r.buf.Write(b)
	}
	return len(b), nil
}

// apiText formats an API answer for the assistant: the status line, then the body.
func apiText(status int, body []byte) (string, bool) {
	return fmt.Sprintf("HTTP %d\n%s", status, fit(body)), status >= 400
}

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// slugArg reads a required org or project slug argument.
func slugArg(args map[string]any, name string) (string, error) {
	s, _ := args[name].(string)
	if !slugRe.MatchString(s) {
		return "", fmt.Errorf("%s: a slug (lowercase letters, digits, hyphens) is required", name)
	}
	return s, nil
}

func str(args map[string]any, name string) string { s, _ := args[name].(string); return s }

// connection returns what the app needs besides the raw key, per product and key kind (mirrors the
// web's ModuleDef.ingest.connection).
func connection(origin, product, kind, key string) map[string]string {
	switch product + "/" + kind {
	case "errors/ingest":
		return map[string]string{"SENTRY_DSN": strings.Replace(origin, "://", "://"+key+"@", 1) + "/ingest/errors/1"}
	case "errors/upload":
		return map[string]string{"SENTRY_URL": origin, "SENTRY_AUTH_TOKEN": key}
	case "observe/ingest":
		return map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": origin + "/ingest/observe", "OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
			"OTEL_EXPORTER_OTLP_HEADERS": "Authorization=Bearer%20" + key} // OTel spec: the value is percent-encoded
	case "security/ingest":
		return map[string]string{"PULSEWARD_SECURITY_ENDPOINT": origin + "/ingest/security", "PULSEWARD_SECURITY_KEY": key}
	case "uptime/ingest":
		return map[string]string{"push URL (append the monitor ID)": origin + "/ingest/uptime/v1/heartbeat/", "header": "Authorization: Bearer " + key}
	}
	return nil
}

// products are the product modules (non-core), in module order.
func (m *Module) products() []string {
	var out []string
	for _, mod := range m.cfg.Modules() {
		if i := mod.Info(); !i.Core {
			out = append(out, i.ID)
		}
	}
	return out
}

// prompt returns a product's integration prompt with this server's URLs filled in.
func (m *Module) prompt(id string) (string, bool) {
	if m.cfg.Prompts == nil {
		return "", false
	}
	b, err := fs.ReadFile(m.cfg.Prompts, "prompts/"+id+".md")
	if err != nil {
		return "", false
	}
	s := strings.ReplaceAll(string(b), "{{ORIGIN}}", m.cfg.BaseURL)
	return strings.ReplaceAll(s, "{{ENDPOINT}}", m.cfg.BaseURL+"/ingest/security"), true
}

// routesFor lists the API routes p's token scopes cover (an org restriction is checked per call).
func routesFor(all []kernel.APIRoute, p kernel.Principal, module string) []kernel.APIRoute {
	out := []kernel.APIRoute{}
	for _, rt := range all {
		if module != "" && rt.Module != module {
			continue
		}
		if rt.Permission == "" || p.TokenAllows(rt.Permission, p.TokenOrg) {
			out = append(out, rt)
		}
	}
	return out
}
