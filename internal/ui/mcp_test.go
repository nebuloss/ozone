package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nebuloss/ozone/internal/store"
)

func (f *fixture) rpc(secret string, id int, method string, params any) (int, map[string]any) {
	f.t.Helper()
	req := map[string]any{"jsonrpc": "2.0", "method": method}
	if id > 0 {
		req["id"] = id
	}
	if params != nil {
		req["params"] = params
	}
	code, body := f.withToken(secret, "POST", "/api/mcp", req)
	var out map[string]any
	_ = json.Unmarshal([]byte(body), &out)
	return code, out
}

// toolText is a tools/call answer's text, and whether it is an error.
func toolText(t *testing.T, out map[string]any) (string, bool) {
	t.Helper()
	res, ok := out["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result: %v", out)
	}
	content := res["content"].([]any)
	isErr, _ := res["isError"].(bool)
	return content[0].(map[string]any)["text"].(string), isErr
}

func TestMCP(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	token := func(name, scope string) string {
		_, secret, err := f.db.AddToken(ctx, name, scope)
		if err != nil {
			t.Fatal(err)
		}
		return secret
	}
	sites, read := token("agent", store.ScopeSites), token("watcher", store.ScopeRead)

	code, out := f.rpc(sites, 1, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}})
	if code != http.StatusOK || out["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatalf("initialize: %d %v", code, out)
	}
	if code, _ := f.rpc(sites, 0, "notifications/initialized", nil); code != http.StatusAccepted {
		t.Fatalf("notification: %d", code)
	}

	names := func(secret string) string {
		_, out := f.rpc(secret, 2, "tools/list", nil)
		var n []string
		for _, x := range out["result"].(map[string]any)["tools"].([]any) {
			n = append(n, x.(map[string]any)["name"].(string))
		}
		return strings.Join(n, " ")
	}
	if got := names(sites); !strings.Contains(got, "add_site") || strings.Contains(got, "add_record") {
		t.Errorf("a sites token's tools: %s", got)
	}
	if got := names(read); strings.Contains(got, "add_site") || !strings.Contains(got, "list_sites") {
		t.Errorf("a read token's tools: %s", got)
	}

	call := func(secret, tool string, args map[string]any) (string, bool) {
		t.Helper()
		_, out := f.rpc(secret, 3, "tools/call", map[string]any{"name": tool, "arguments": args})
		return toolText(t, out)
	}
	if text, isErr := call(sites, "add_site", map[string]any{"name": "bot.dev.example.org", "upstream": "http://10.0.50.7:80", "certificate": "dev",
		"health_checks": []any{map[string]any{"path": "/"}}}); isErr || !strings.Contains(text, `"name":"bot.dev.example.org"`) {
		t.Fatalf("add_site: %v %s", isErr, text)
	}
	// update_site keeps what it isn't given.
	if text, isErr := call(sites, "update_site", map[string]any{"name": "bot.dev.example.org", "changes": map[string]any{"upstream": "http://10.0.50.8:80"}}); isErr {
		t.Fatalf("update_site: %s", text)
	}
	var bot store.Site
	for _, x := range f.data().Sites {
		if x.Name == "bot.dev.example.org" {
			bot = x
		}
	}
	if bot.Upstream != "http://10.0.50.8:80" || bot.Certificate != "dev" || len(bot.HealthChecks) != 1 {
		t.Fatalf("updated site: %+v", bot)
	}
	// A change its checks catch is undone, and said.
	if text, isErr := call(sites, "update_site", map[string]any{"name": "bot.dev.example.org", "changes": map[string]any{"upstream": "http://broken:80"}}); !isErr || !strings.Contains(text, "undone") {
		t.Fatalf("breaking update_site: %v %s", isErr, text)
	}
	if text, isErr := call(sites, "add_site", map[string]any{"name": "x.dev.example.org", "upstream": "http://10.0.50.7:80", "colour": "red"}); !isErr || !strings.Contains(text, "400") {
		t.Errorf("unknown field: %v %s", isErr, text)
	}
	if text, isErr := call(sites, "add_record", map[string]any{"name": "a.example.net", "type": "A", "value": "192.0.2.1", "group_id": 1}); !isErr || !strings.Contains(text, "403") {
		t.Errorf("add_record with a sites token: %v %s", isErr, text)
	}
	if text, isErr := call(read, "remove_site", map[string]any{"name": "bot.dev.example.org"}); !isErr || !strings.Contains(text, "403") {
		t.Errorf("remove_site with a read token: %v %s", isErr, text)
	}
	if text, isErr := call(read, "get_site", map[string]any{"name": "bot.dev.example.org"}); isErr || !strings.Contains(text, "10.0.50.8") {
		t.Errorf("get_site: %v %s", isErr, text)
	}
	if text, isErr := call(sites, "remove_site", map[string]any{"name": "bot.dev.example.org"}); isErr || text != "done" {
		t.Errorf("remove_site: %v %s", isErr, text)
	}
	if !strings.Contains(f.logged.String(), "user=token:agent") {
		t.Errorf("changes not logged as the token:\n%s", f.logged.String())
	}

	if _, out := f.rpc(sites, 4, "resources/list", nil); out["error"].(map[string]any)["code"] != float64(-32601) {
		t.Errorf("unknown method: %v", out)
	}
	if code, _ := f.withToken(sites, "GET", "/api/mcp", nil); code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", code)
	}
	f.login()
	if code, _ := f.do("POST", "/api/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}, nil); code != http.StatusForbidden {
		t.Errorf("with a session: %d", code)
	}
}
