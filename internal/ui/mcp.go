package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/nebuloss/ozone/internal/store"
)

// The MCP endpoint, POST /api/mcp: the UI's API as Model Context Protocol
// tools, for AI agents (Claude Code: claude mcp add --transport http).
// It speaks MCP's Streamable HTTP transport without a stream: each
// JSON-RPC request gets its answer as one JSON body, and no session is
// kept. It takes an API token only, and each tool is an ordinary call of
// the API, made with that token: the same scopes, checks and change log.

// mcpVersions are the protocol versions the endpoint speaks, newest
// first. Nothing it uses differs between them.
var mcpVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// mcpTool is a tool, and the API call it makes.
type mcpTool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
	// method and path stand for what the tool does, for the token's
	// scope: a tool the token can't use isn't listed.
	method, path string
	call         func(s *Server, r *http.Request, args map[string]any) (int, []byte)
}

func (s *Server) mcp(w http.ResponseWriter, r *http.Request, se *session) {
	if se.token == nil {
		writeError(w, http.StatusForbidden, "the MCP endpoint takes an API token (Authorization: Bearer), made on Settings")
		return
	}
	// Browsers send Origin: a page elsewhere has no business here.
	if o := r.Header.Get("Origin"); o != "" {
		if u, err := url.Parse(o); err != nil || u.Host != r.Host {
			writeError(w, http.StatusForbidden, "origin "+o+" refused")
			return
		}
	}
	var req rpcRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err == nil {
		err = json.Unmarshal(body, &req)
	}
	if err != nil || req.JSONRPC != "2.0" || req.Method == "" {
		writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"),
			Error: &rpcError{-32600, "send one JSON-RPC 2.0 request (batches aren't taken)"}})
		return
	}
	if len(req.ID) == 0 {
		// A notification (initialized, cancelled): nothing to answer.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	result, rerr := s.mcpCall(r, se, req)
	writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rerr})
}

func (s *Server) mcpCall(r *http.Request, se *session, req rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		v := mcpVersions[0]
		for _, x := range mcpVersions {
			if x == p.ProtocolVersion {
				v = x
			}
		}
		return map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "ozone", "title": "ozone " + s.cfg.Version, "version": s.cfg.Version},
			"instructions": "ozone is a reverse proxy and DNS agent. A site is a name proxied to an upstream; its DNS record " +
				"follows. Changes apply at once: a change the agent refuses, or that breaks a site's checks that passed, " +
				"is undone and reported. Read a site (get_site) before changing it.",
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		tools := []mcpTool{}
		for _, t := range mcpTools {
			probe, _ := http.NewRequest(t.method, t.path, nil)
			if tokenAllows(se.token.Scope, probe) {
				tools = append(tools, t)
			}
		}
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &rpcError{-32602, "bad params: " + err.Error()}
		}
		for _, t := range mcpTools {
			if t.Name == p.Name {
				if p.Arguments == nil {
					p.Arguments = map[string]any{}
				}
				status, body := t.call(s, r, p.Arguments)
				return toolResult(status, body), nil
			}
		}
		return nil, &rpcError{-32602, "unknown tool " + p.Name}
	}
	return nil, &rpcError{-32601, "method not found: " + req.Method}
}

// toolResult is an API answer as a tool's result: its JSON, or its error.
func toolResult(status int, body []byte) map[string]any {
	text := strings.TrimSpace(string(body))
	if status >= 400 {
		var e apiError
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			text = e.Error
		}
		return map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": fmt.Sprintf("%d: %s", status, text)}}}
	}
	if text == "" {
		text = "done"
	}
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
}

// api makes one call of the UI's API, with the MCP request's token.
func (s *Server) api(r *http.Request, method, path string, query url.Values, body any) (int, []byte) {
	var rd io.Reader = http.NoBody
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return http.StatusBadRequest, []byte(`{"error":"bad arguments"}`)
		}
		rd = bytes.NewReader(b)
	}
	u := path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	in, err := http.NewRequestWithContext(context.WithoutCancel(r.Context()), method, u, rd)
	if err != nil {
		return http.StatusBadRequest, []byte(`{"error":"bad arguments"}`)
	}
	in.Header.Set("Authorization", r.Header.Get("Authorization"))
	in.Header.Set("Content-Type", "application/json")
	in.RemoteAddr = r.RemoteAddr
	in.Host = r.Host
	rec := &recorder{header: http.Header{}}
	s.mux.ServeHTTP(rec, in)
	if rec.status == 0 {
		rec.status = http.StatusOK
	}
	return rec.status, rec.body.Bytes()
}

// recorder keeps an answer of the API for a tool.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }
func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
}
func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.body.Write(b)
}

// --- the tools

func str(args map[string]any, k string) string {
	v, _ := args[k].(string)
	return strings.TrimSpace(v)
}

func obj(props map[string]any, required ...string) map[string]any {
	o := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		o["required"] = required
	}
	return o
}

func prop(typ, desc string) map[string]any { return map[string]any{"type": typ, "description": desc} }

var (
	readOnly    = map[string]any{"readOnlyHint": true, "openWorldHint": false}
	changing    = map[string]any{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": false}
	destructive = map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false}
)

// siteProps are a site's fields, as the API takes them.
var siteProps = map[string]any{
	"name":                  prop("string", "The site's name, e.g. app.dev.example.org: under one of the agent's zones, which then answers it."),
	"upstream":              prop("string", "Where requests go: http://host:port or https://host:port."),
	"certificate":           prop("string", "The certificate for HTTPS, by name (list_certificates); empty: plain HTTP only."),
	"aliases":               map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Other names, redirected to the site: a single label (http://app/) or a name under a zone."},
	"websocket_upstream":    prop("string", "Another upstream for websocket upgrades."),
	"websocket_fallback":    prop("boolean", "When the websocket upstream errs, answer the site's page as a 404."),
	"tls_insecure_upstream": prop("boolean", "Don't verify an https upstream's certificate."),
	"block_exploits":        prop("boolean", "Refuse requests that look like exploit probes."),
	"max_body_mb":           prop("integer", "Largest request body in MiB; 0: no limit."),
	"redirects": map[string]any{"type": "array", "description": "Exact paths sent elsewhere.", "items": obj(map[string]any{
		"path": prop("string", "Exact path, e.g. /old"), "to": prop("string", "A path or an http(s) URL"), "code": prop("integer", "301, 302 (default), 307 or 308"),
	}, "path", "to")},
	"health_checks": map[string]any{"type": "array", "description": "Requests the site must keep answering: a later change that breaks one is undone.", "items": obj(map[string]any{
		"path": prop("string", "Path asked with GET, e.g. /health"), "status": prop("integer", "Status wanted; omitted: any answer below 500"),
	}, "path")},
}

var mcpTools = []mcpTool{
	{
		Name: "list_sites", Title: "List sites", Annotations: readOnly,
		Description: "The agent's sites, with their upstream, certificate, aliases, checks and certificate problems, and the agent's zones.",
		InputSchema: obj(map[string]any{}), method: "GET", path: "/api/sites",
		call: func(s *Server, r *http.Request, _ map[string]any) (int, []byte) {
			return s.api(r, "GET", "/api/sites", nil, nil)
		},
	},
	{
		Name: "get_site", Title: "Read a site", Annotations: readOnly,
		Description: "One site, with the results of its last status checks (DNS, certificate, upstream, its checks).",
		InputSchema: obj(map[string]any{"name": prop("string", "The site's name")}, "name"), method: "GET", path: "/api/sites/x",
		call: func(s *Server, r *http.Request, a map[string]any) (int, []byte) {
			return s.api(r, "GET", "/api/sites/"+url.PathEscape(str(a, "name")), nil, nil)
		},
	},
	{
		Name: "add_site", Title: "Add a site", Annotations: changing,
		Description: "Adds a site and applies it. Its DNS record follows from its name.",
		InputSchema: obj(siteProps, "name", "upstream"), method: "POST", path: "/api/sites",
		call: func(s *Server, r *http.Request, a map[string]any) (int, []byte) {
			return s.api(r, "POST", "/api/sites", nil, a)
		},
	},
	{
		Name: "update_site", Title: "Change a site", Annotations: changing,
		Description: "Changes the given fields of a site (the others are kept) and applies it. Renames it when changes has a new name.",
		InputSchema: obj(map[string]any{
			"name":    prop("string", "The site's current name"),
			"changes": obj(siteProps),
		}, "name", "changes"), method: "PUT", path: "/api/sites/x",
		call: func(s *Server, r *http.Request, a map[string]any) (int, []byte) {
			name := str(a, "name")
			status, body := s.api(r, "GET", "/api/sites/"+url.PathEscape(name), nil, nil)
			if status != http.StatusOK {
				return status, body
			}
			var cur store.Site
			if err := json.Unmarshal(body, &cur); err != nil {
				return http.StatusInternalServerError, []byte(`{"error":"the site couldn't be read"}`)
			}
			var site map[string]any
			b, _ := json.Marshal(cur)
			_ = json.Unmarshal(b, &site)
			changes, _ := a["changes"].(map[string]any)
			for k, v := range changes {
				site[k] = v
			}
			return s.api(r, "PUT", "/api/sites/"+url.PathEscape(name), nil, site)
		},
	},
	{
		Name: "remove_site", Title: "Remove a site", Annotations: destructive,
		Description: "Removes a site, and its DNS record, and applies it.",
		InputSchema: obj(map[string]any{"name": prop("string", "The site's name")}, "name"), method: "DELETE", path: "/api/sites/x",
		call: func(s *Server, r *http.Request, a map[string]any) (int, []byte) {
			return s.api(r, "DELETE", "/api/sites/"+url.PathEscape(str(a, "name")), nil, nil)
		},
	},
	{
		Name: "list_certificates", Title: "List certificates", Annotations: readOnly,
		Description: "The certificates sites can use: names covered, expiry, problems.",
		InputSchema: obj(map[string]any{}), method: "GET", path: "/api/certificates",
		call: func(s *Server, r *http.Request, _ map[string]any) (int, []byte) {
			return s.api(r, "GET", "/api/certificates", nil, nil)
		},
	},
	{
		Name: "status", Title: "Agent status", Annotations: readOnly,
		Description: "The agent's overview: the status checks' problems by site and DNS server, and counts.",
		InputSchema: obj(map[string]any{}), method: "GET", path: "/api/overview",
		call: func(s *Server, r *http.Request, _ map[string]any) (int, []byte) {
			return s.api(r, "GET", "/api/overview", nil, nil)
		},
	},
	{
		Name: "recent_requests", Title: "Recent requests", Annotations: readOnly,
		Description: "The newest HTTP requests and DNS questions the agent answered, oldest first; for one name with host.",
		InputSchema: obj(map[string]any{
			"host":  prop("string", "Only this name's requests and questions"),
			"limit": prop("integer", "How many, at most 2000 (default 100)"),
		}), method: "GET", path: "/api/logs",
		call: func(s *Server, r *http.Request, a map[string]any) (int, []byte) {
			q := url.Values{"tail": {"100"}}
			if h := str(a, "host"); h != "" {
				q.Set("host", h)
			}
			if n, ok := a["limit"].(float64); ok && n > 0 {
				q.Set("tail", strconv.Itoa(int(n)))
			}
			return s.api(r, "GET", "/api/logs", q, nil)
		},
	},
	{
		Name: "dns_lookup", Title: "DNS lookup", Annotations: readOnly,
		Description: "Asks the agent's resolver for a name, as one of its clients would be answered.",
		InputSchema: obj(map[string]any{
			"name": prop("string", "The name"),
			"type": map[string]any{"type": "string", "enum": []string{"A", "AAAA", "CNAME", "TXT", "MX", "NS", "SOA", "PTR", "SRV"}, "description": "Default A"},
		}, "name"), method: "GET", path: "/api/dns/lookup",
		call: func(s *Server, r *http.Request, a map[string]any) (int, []byte) {
			return s.api(r, "GET", "/api/dns/lookup", url.Values{"name": {str(a, "name")}, "type": {str(a, "type")}}, nil)
		},
	},
	{
		Name: "get_dns", Title: "Read the DNS setup", Annotations: readOnly,
		Description: "The agent's DNS: settings, zones, the DNS servers names are forwarded to, and the static record groups and records (with their ids).",
		InputSchema: obj(map[string]any{}), method: "GET", path: "/api/dns",
		call: func(s *Server, r *http.Request, _ map[string]any) (int, []byte) {
			return s.api(r, "GET", "/api/dns", nil, nil)
		},
	},
	{
		Name: "add_record", Title: "Add a DNS record", Annotations: changing,
		Description: "Adds a static DNS record to a group (get_dns lists the groups) and applies it. Needs a full token.",
		InputSchema: obj(map[string]any{
			"name":     prop("string", "The record's exact name"),
			"type":     map[string]any{"type": "string", "enum": []string{"A", "AAAA", "CNAME"}},
			"value":    prop("string", "An address, or a name (CNAME)"),
			"group_id": prop("integer", "The group's id"),
		}, "name", "type", "value", "group_id"), method: "POST", path: "/api/dns/records",
		call: func(s *Server, r *http.Request, a map[string]any) (int, []byte) {
			return s.api(r, "POST", "/api/dns/records", nil, a)
		},
	},
	{
		Name: "remove_record", Title: "Remove a DNS record", Annotations: destructive,
		Description: "Removes a static DNS record by id (get_dns) and applies it. Needs a full token.",
		InputSchema: obj(map[string]any{"id": prop("integer", "The record's id")}, "id"), method: "DELETE", path: "/api/dns/records/1",
		call: func(s *Server, r *http.Request, a map[string]any) (int, []byte) {
			id, _ := a["id"].(float64)
			return s.api(r, "DELETE", "/api/dns/records/"+strconv.FormatInt(int64(id), 10), nil, nil)
		},
	},
}
