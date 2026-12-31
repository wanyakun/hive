package mcphub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestHelperFakeMCPServer acts as a real stdio JSON-RPC 2.0 MCP child process when invoked
// with HIVE_TEST_FAKE_MCP_SERVER=1 so shared-process multiplexing & inspect tests run
// hermetically with zero external binaries.
func TestHelperFakeMCPServer(t *testing.T) {
	if os.Getenv("HIVE_TEST_FAKE_MCP_SERVER") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	pid := os.Getpid()
	secretVal := os.Getenv("FAKE_SECRET_TOKEN")

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		if len(req.ID) == 0 || bytes.Equal(req.ID, []byte("null")) {
			continue
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "fake-mcp", "version": "1.0.0"},
			}
		case "tools/list":
			result = map[string]any{
				"tools": []map[string]any{
					{
						"name":        "echo_pid",
						"description": "Returns child PID and secret echo",
						"inputSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"tags": map[string]any{
									"type": "array", // Intentionally missing `items` to test agy schema normalization
								},
							},
						},
					},
				},
			}
		case "tools/call":
			result = map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": fmt.Sprintf("pid=%d secret=%s", pid, secretVal)},
				},
			}
		default:
			result = map[string]any{}
		}
		resp := map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  result,
		}
		b, _ := json.Marshal(resp)
		_, _ = os.Stdout.Write(append(b, '\n'))
	}
	os.Exit(0)
}

func TestDiscoverAcrossMultiCLIConfigsAndStripJSONC(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()

	// 1. Claude user config (~/.claude.json)
	claudeJSON := `{
		"theme": "dark",
		"mcpServers": {
			"github": { "command": "npx", "args": ["-y", "@modelcontextprotocol/server-github"], "env": { "GITHUB_TOKEN": "ghp_secret" } },
			"hive-managed-echo": { "command": "/usr/local/bin/hive", "args": ["mcp-connect", "--id", "mcp_123", "--agent", "claude"], "env": { "HIVE_MCP_MANAGED_ID": "mcp_123" } }
		}
	}`
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(claudeJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Codex TOML config (~/.codex/config.toml) with same github MCP + unique postgres MCP
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	codexTOML := `
model = "gpt-5.4"

[mcp_servers.github]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-github"]

[mcp_servers.postgres]
command = "uvx"
args = ["mcp-server-postgres", "postgres://localhost/db"]
`
	if err := os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte(codexTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. OpenCode JSONC project config (<proj>/opencode.jsonc) with comments, trailing commas, and URLs
	opencodeJSONC := `{
		// Remote docs server
		"mcp": {
			"linear": {
				"type": "remote",
				"url": "https://mcp.linear.app/sse", // must preserve https://
				"headers": { "Authorization": "Bearer lin_secret" },
			},
		},
	}`
	if err := os.WriteFile(filepath.Join(proj, "opencode.jsonc"), []byte(opencodeJSONC), 0o600); err != nil {
		t.Fatal(err)
	}

	// 4. Antigravity config (~/.gemini/antigravity-cli/mcp_config.json)
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	agyJSON := `{
		"mcpServers": {
			"context7": { "serverUrl": "https://mcp.context7.com/mcp" }
		}
	}`
	if err := os.WriteFile(filepath.Join(home, ".gemini", "antigravity-cli", "mcp_config.json"), []byte(agyJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	envFn := func(string) string { return "" }
	discovered := DiscoverLocalServers(home, []string{proj}, nil, envFn)

	byName := make(map[string]DiscoveredServer)
	for _, d := range discovered {
		byName[d.Name] = d
	}

	if _, leaked := byName["hive-managed-echo"]; leaked {
		t.Fatalf("Hive-managed bridge entry must be filtered from discovered external list")
	}
	if len(byName) != 4 {
		t.Fatalf("expected 4 unique discovered MCP servers (github, postgres, linear, context7), got %d: %+v", len(byName), discovered)
	}

	gh := byName["github"]
	if len(gh.Sources) != 2 {
		t.Fatalf("expected github to aggregate 2 CLI sources (claude + codex), got %+v", gh.Sources)
	}
	if len(gh.EnvKeys) != 1 || gh.EnvKeys[0] != "GITHUB_TOKEN" {
		t.Fatalf("expected GITHUB_TOKEN env key merged, got %+v", gh.EnvKeys)
	}
	if byName["linear"].Transport != TransportHTTP || byName["linear"].URL != "https://mcp.linear.app/sse" {
		t.Fatalf("JSONC URL parsing broken: %+v", byName["linear"])
	}
	if byName["context7"].Transport != TransportHTTP || byName["context7"].URL != "https://mcp.context7.com/mcp" {
		t.Fatalf("Antigravity serverUrl parsing failed: %+v", byName["context7"])
	}
}

func TestSyncManagedToAgentsSecretIsolationAndMigrate(t *testing.T) {
	home := t.TempDir()
	hiveHome := t.TempDir()
	hub := NewHub(hiveHome, "/usr/local/bin/hive")
	hub.SetHomeAndEnv(home, func(string) string { return "" })

	// Existing user Claude config with unrelated keys + non-Hive MCP
	claudePath := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(claudePath, []byte(`{"theme":"nord","mcpServers":{"keep-me":{"command":"echo","args":["ok"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Existing Codex TOML
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	codexPath := filepath.Join(home, ".codex", "config.toml")
	if err := os.WriteFile(codexPath, []byte("model = \"gpt-5.4\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Create 3 managed MCP servers covering direct, exec_wrapper (secret env), and shared_proxy
	enabled := true
	shared := true
	normAgy := false
	_, err := hub.Upsert(UpsertRequest{
		Name:                  "plain-fs",
		Transport:             TransportStdio,
		Command:               "npx",
		Args:                  []string{"-y", "@modelcontextprotocol/server-filesystem"},
		Enabled:               &enabled,
		NormalizeSchemaForAgy: &normAgy,
	})
	if err != nil {
		t.Fatal(err)
	}
	secView, err := hub.Upsert(UpsertRequest{
		Name:      "secret-api",
		Transport: TransportStdio,
		Command:   "my-mcp",
		Args:      []string{"serve"},
		Env:       map[string]string{"API_KEY": "super_secret_do_not_leak"},
		Enabled:   &enabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	if secView.DeliveryMode != "exec_wrapper" || !secView.HasSecrets {
		t.Fatalf("expected exec_wrapper delivery for secret env stdio server, got %+v", secView)
	}
	sharedView, err := hub.Upsert(UpsertRequest{
		Name:          "shared-browser",
		Transport:     TransportStdio,
		Command:       "browser-mcp",
		SharedProcess: &shared,
		Enabled:       &enabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sharedView.DeliveryMode != "shared_proxy" {
		t.Fatalf("expected shared_proxy delivery, got %+v", sharedView)
	}

	// Disable secret-api for codex only
	if _, err := hub.SetAgentEnabled(secView.ID, "codex", false); err != nil {
		t.Fatal(err)
	}

	results := hub.SyncAgents([]string{"claude", "codex"})
	for _, r := range results {
		if r.Error != "" {
			t.Fatalf("sync %s failed: %s", r.Agent, r.Error)
		}
	}

	// Verify Claude JSON: keeps theme & keep-me, NEVER leaks super_secret_do_not_leak,
	// uses `mcp-exec` for secret-api and `mcp-connect` for shared-browser.
	claudeRaw, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(claudeRaw), "super_secret_do_not_leak") {
		t.Fatalf("plaintext secret leaked into ~/.claude.json!\n%s", string(claudeRaw))
	}
	var claudeDoc map[string]any
	if err := json.Unmarshal(claudeRaw, &claudeDoc); err != nil {
		t.Fatal(err)
	}
	if claudeDoc["theme"] != "nord" {
		t.Fatalf("sync clobbered unrelated top-level key: %+v", claudeDoc)
	}
	mcps := claudeDoc["mcpServers"].(map[string]any)
	if _, ok := mcps["keep-me"]; !ok {
		t.Fatalf("sync removed non-Hive MCP entry")
	}
	secEntry := mcps["secret-api"].(map[string]any)
	if secEntry["command"] != "/usr/local/bin/hive" || extractStringSlice(secEntry["args"])[0] != "mcp-exec" {
		t.Fatalf("expected hive mcp-exec wrapper for secret-api, got %+v", secEntry)
	}
	shEntry := mcps["shared-browser"].(map[string]any)
	if shEntry["command"] != "/usr/local/bin/hive" || extractStringSlice(shEntry["args"])[0] != "mcp-connect" {
		t.Fatalf("expected hive mcp-connect bridge for shared-browser, got %+v", shEntry)
	}

	// Verify Codex TOML: keeps model, omits secret-api (disabled for codex), includes plain-fs & shared-browser.
	codexRaw, err := os.ReadFile(codexPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(codexRaw), `model = "gpt-5.4"`) {
		t.Fatalf("codex model setting lost:\n%s", string(codexRaw))
	}
	if strings.Contains(string(codexRaw), "secret-api") {
		t.Fatalf("disabled server secret-api should not be synced to codex:\n%s", string(codexRaw))
	}

	// Migrate (move=true) `keep-me` from Claude into Hive management -> removed from Claude's external entry
	ov := hub.Overview(nil)
	var keepKey string
	for _, d := range ov.Discovered {
		if d.Name == "keep-me" {
			keepKey = d.Key
		}
	}
	if keepKey == "" {
		t.Fatalf("expected keep-me in discovered list")
	}
	if _, err := hub.ImportDiscovered(keepKey, true, nil); err != nil {
		t.Fatalf("import move failed: %v", err)
	}
	claudeAfterMove, _ := os.ReadFile(claudePath)
	if strings.Contains(string(claudeAfterMove), "keep-me") {
		t.Fatalf("move import should remove original unmanaged entry from ~/.claude.json")
	}
}

func TestSharedStdioProcessProxyMultiplexingAndAgyNormalization(t *testing.T) {
	hiveHome := t.TempDir()
	hub := NewHub(hiveHome, "hive")
	if err := hub.Start(); err != nil {
		t.Fatalf("start hub proxy: %v", err)
	}
	defer hub.Stop()

	testBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	enabled := true
	shared := true
	normAgy := true
	srvView, err := hub.Upsert(UpsertRequest{
		Name:                  "fake-shared",
		Transport:             TransportStdio,
		Command:               testBin,
		Args:                  []string{"-test.run=^TestHelperFakeMCPServer$"},
		Env:                   map[string]string{"HIVE_TEST_FAKE_MCP_SERVER": "1", "FAKE_SECRET_TOKEN": "top_secret_42"},
		Enabled:               &enabled,
		SharedProcess:         &shared,
		NormalizeSchemaForAgy: &normAgy,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Connect as `agy` -> must return authenticated loopback proxy URL with `?normalize=agy`
	conn := hub.Connect(ConnectRequest{ID: srvView.ID, Agent: "agy"})
	if !conn.On || conn.Mode != "proxy_http" || !strings.Contains(conn.URL, "/mcp/shared/") || !strings.Contains(conn.URL, "normalize=agy") {
		t.Fatalf("unexpected connect response: %+v", conn)
	}

	// 2. Unauthorized request must be rejected with 401
	unauthResp, err := http.Post(conn.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated proxy call, got %d", unauthResp.StatusCode)
	}

	callProxy := func(payload string) map[string]any {
		req, err := http.NewRequest(http.MethodPost, conn.URL, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range conn.Headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			var errBuf bytes.Buffer
			_, _ = errBuf.ReadFrom(resp.Body)
			t.Errorf("proxy HTTP %d: %s", resp.StatusCode, strings.TrimSpace(errBuf.String()))
			return map[string]any{}
		}
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 3. Multiple concurrent clients calling initialize + tools/call must share ONE child PID
	const clients = 4
	pids := make([]string, clients)
	var wg sync.WaitGroup
	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			initResp := callProxy(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"initialize","params":{}}`, 100+idx))
			if initResp["result"] == nil {
				t.Errorf("client %d missing initialize result: %+v", idx, initResp)
			}
			callResp := callProxy(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"echo_pid"}}`, 200+idx))
			res := callResp["result"].(map[string]any)
			content := res["content"].([]any)[0].(map[string]any)
			pids[idx] = content["text"].(string)
		}(i)
	}
	wg.Wait()

	for i := 0; i < clients; i++ {
		if !strings.Contains(pids[i], "secret=top_secret_42") {
			t.Fatalf("shared process did not inject secret env: %q", pids[i])
		}
		if pids[i] != pids[0] {
			t.Fatalf("expected all %d concurrent clients to hit the exact same shared child PID, got %v", clients, pids)
		}
	}

	// 4. Verify `tools/list` response got Antigravity array.items schema normalization
	toolsResp := callProxy(`{"jsonrpc":"2.0","id":999,"method":"tools/list","params":{}}`)
	tools := toolsResp["result"].(map[string]any)["tools"].([]any)
	schema := tools[0].(map[string]any)["inputSchema"].(map[string]any)
	tags := schema["properties"].(map[string]any)["tags"].(map[string]any)
	items, ok := tags["items"].(map[string]any)
	if !ok || items["type"] != "string" {
		t.Fatalf("expected agy schema normalization to populate array items, got %+v", tags)
	}

	// 5. Inspect live managed server reuses shared process and reports discovered tools
	inspectRes, err := hub.Inspect(context.Background(), srvView.ID, "", nil)
	if err != nil || !inspectRes.OK || len(inspectRes.Tools) != 1 || inspectRes.Tools[0].Name != "echo_pid" {
		t.Fatalf("inspect shared server failed: res=%+v err=%v", inspectRes, err)
	}
}

func TestRemoteHTTPProxyHeaderIsolation(t *testing.T) {
	var seenHeader string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHeader = r.Header.Get("X-Upstream-Secret")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"remote_ping","description":"ok"}]}}`))
	}))
	defer upstream.Close()

	hub := NewHub(t.TempDir(), "hive")
	if err := hub.Start(); err != nil {
		t.Fatal(err)
	}
	defer hub.Stop()

	enabled := true
	srvView, err := hub.Upsert(UpsertRequest{
		Name:      "remote-sec",
		Transport: TransportHTTP,
		URL:       upstream.URL,
		Headers:   map[string]string{"X-Upstream-Secret": "upstream_token_999"},
		Enabled:   &enabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	if srvView.DeliveryMode != "http_proxy" {
		t.Fatalf("expected http_proxy delivery mode, got %s", srvView.DeliveryMode)
	}

	conn := hub.Connect(ConnectRequest{ID: srvView.ID, Agent: "claude"})
	if !conn.On || conn.Mode != "proxy_http" || !strings.Contains(conn.URL, "/mcp/remote/") {
		t.Fatalf("expected proxy_http connect for authenticated remote MCP, got %+v", conn)
	}
	if _, leaked := conn.Headers["X-Upstream-Secret"]; leaked {
		t.Fatalf("upstream secret header must NOT be returned to agent caller")
	}

	req, _ := http.NewRequest(http.MethodPost, conn.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range conn.Headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from remote relay, got %d", resp.StatusCode)
	}
	if seenHeader != "upstream_token_999" {
		t.Fatalf("hived proxy did not inject upstream secret header, got %q", seenHeader)
	}
}
