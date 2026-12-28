package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/store"
)

func setupDaemonForMCP(t *testing.T) (*daemon.Client, string, store.CreateSessionResult, store.CreateSessionResult) {
	t.Helper()
	shortDir, err := os.MkdirTemp("/tmp", "hive-mcp-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortDir) })

	paths := config.HomePathsFromRoot(shortDir)
	st, err := store.Open(paths.DBPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	srv := daemon.NewServer(paths, st)
	srv.SetAutoDispatch(false)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	t.Cleanup(srv.Stop)

	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "mcp@hive.local"},
		{"config", "user.name", "MCP Test"},
	} {
		_ = exec.Command("git", append([]string{"-C", repo}, args...)...).Run()
	}
	_ = os.WriteFile(filepath.Join(repo, "README.md"), []byte("mcp\n"), 0o644)
	testTOML := `version = 1
[[roster_template]]
name = "gpt"
role = "worker"
driver = "codex"
workspace = "inherit"
`
	_ = os.WriteFile(filepath.Join(repo, ".hive.toml"), []byte(testTOML), 0o644)
	_ = exec.Command("git", "-C", repo, "add", ".").Run()
	_ = exec.Command("git", "-C", repo, "commit", "-m", "init").Run()

	cli := daemon.NewClient(paths)
	ctx := context.Background()
	var sA, sB store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", daemon.CreateSessionParams{Name: "mcp-a", RepoRoot: repo}, &sA); err != nil {
		t.Fatalf("create mcp-a: %v", err)
	}
	if err := cli.Call(ctx, "session.create", daemon.CreateSessionParams{Name: "mcp-b", RepoRoot: repo}, &sB); err != nil {
		t.Fatalf("create mcp-b: %v", err)
	}
	return cli, repo, sA, sB
}

func sendRPC(t *testing.T, w io.Writer, br *bufio.Reader, req map[string]any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(req)
	if _, err := w.Write(append(b, '\n')); err != nil {
		t.Fatalf("write rpc: %v", err)
	}
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read rpc resp: %v", err)
	}
	var resp map[string]any
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		t.Fatalf("unmarshal resp %q: %v", line, err)
	}
	return resp
}

func TestMCPToolsAndFourLayerAntiCrossTalk(t *testing.T) {
	cli, repo, sA, sB := setupDaemonForMCP(t)

	// 1. Coordinator MCP server (shared, unlocked): initialize, tools/list, checkin, plan_update.
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	coordSrv := New(cli, Options{DefaultWorkDir: repo})
	done := make(chan error, 1)
	go func() { done <- coordSrv.Serve(ctx, inR, outW) }()
	br := bufio.NewReader(outR)

	initResp := sendRPC(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2024-11-05"},
	})
	if initResp["error"] != nil {
		t.Fatalf("initialize error: %+v", initResp)
	}

	listResp := sendRPC(t, inW, br, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	tools := listResp["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 8 {
		t.Fatalf("expected 8 MCP tools, got %d", len(tools))
	}

	var coordToken string
	for _, m := range sA.Members {
		if m.Name == "coord" {
			coordToken = m.CheckinToken
		}
	}
	checkinResp := sendRPC(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{
			"name": "hive_checkin",
			"arguments": map[string]any{
				"session_id":        sA.Session.ID,
				"agent":             "coord",
				"checkin_token":     coordToken,
				"native_session_id": "conv-coord-shared-a",
			},
		},
	})
	if checkinResp["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("hive_checkin failed: %+v", checkinResp)
	}

	planResp := sendRPC(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{
			"name": "hive_plan_update",
			"arguments": map[string]any{
				"session_id": sA.Session.ID,
				"agent":      "coord",
				"goal_title": "完成 V1 交付",
				"goal_line":  "全部单测通过",
			},
		},
	})
	if planResp["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("hive_plan_update failed: %+v", planResp)
	}
	_ = inW.Close()
	<-done

	// 2. Headless Worker MCP server pinned strictly to Session A & @gpt:
	//    - Cross-session access to Session B MUST be rejected with PERMISSION_DENIED.
	//    - Worker calling coord-only hive_worker_spawn MUST be rejected with PERMISSION_DENIED.
	wInR, wInW := io.Pipe()
	wOutR, wOutW := io.Pipe()
	workerSrv := New(cli, Options{
		LockedSessionID: sA.Session.ID,
		LockedAgent:     "gpt",
		DefaultWorkDir:  repo,
	})
	wDone := make(chan error, 1)
	go func() { wDone <- workerSrv.Serve(ctx, wInR, wOutW) }()
	wBr := bufio.NewReader(wOutR)

	crossResp := sendRPC(t, wInW, wBr, map[string]any{
		"jsonrpc": "2.0", "id": 10, "method": "tools/call",
		"params": map[string]any{
			"name":      "hive_status",
			"arguments": map[string]any{"session_id": sB.Session.ID},
		},
	})
	crossRes := crossResp["result"].(map[string]any)
	crossText := crossRes["content"].([]any)[0].(map[string]any)["text"].(string)
	if !crossRes["isError"].(bool) || !strings.Contains(crossText, "PERMISSION_DENIED") {
		t.Fatalf("expected PERMISSION_DENIED on cross-session read, got %+v", crossResp)
	}

	spawnResp := sendRPC(t, wInW, wBr, map[string]any{
		"jsonrpc": "2.0", "id": 11, "method": "tools/call",
		"params": map[string]any{
			"name": "hive_worker_spawn",
			"arguments": map[string]any{
				"name":      "rogue",
				"role":      "worker",
				"driver":    "codex",
				"workspace": "readonly",
				"brief":     "illegal",
			},
		},
	})
	spawnRes := spawnResp["result"].(map[string]any)
	spawnText := spawnRes["content"].([]any)[0].(map[string]any)["text"].(string)
	if !spawnRes["isError"].(bool) || !strings.Contains(spawnText, "PERMISSION_DENIED") {
		t.Fatalf("expected PERMISSION_DENIED when worker calls hive_worker_spawn, got %+v", spawnResp)
	}
	_ = wInW.Close()
	<-wDone
}
