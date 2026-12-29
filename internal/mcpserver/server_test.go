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

func TestMCPExtendedToolsDAGSilentDecisionAndMultiRepo(t *testing.T) {
	cli, repo, sA, _ := setupDaemonForMCP(t)

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	coordSrv := New(cli, Options{DefaultWorkDir: repo})
	done := make(chan error, 1)
	go func() { done <- coordSrv.Serve(ctx, inR, outW) }()
	br := bufio.NewReader(outR)

	// 1. Spawn a worker using new primary_repo, peer, and acp driver params.
	spawnResp := sendRPC(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 20, "method": "tools/call",
		"params": map[string]any{
			"name": "hive_worker_spawn",
			"arguments": map[string]any{
				"session_id":   sA.Session.ID,
				"agent":        "coord",
				"name":         "acp-worker",
				"role":         "worker",
				"driver":       "acp",
				"workspace":    "readonly",
				"primary_repo": repo,
				"peer":         "remote-node-1",
				"brief":        "execute t2 after t1",
			},
		},
	})
	if spawnResp["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("hive_worker_spawn with acp/peer failed: %+v", spawnResp)
	}

	// 2. Reject cyclic plan via hive_plan_update.
	badPlan := sendRPC(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 21, "method": "tools/call",
		"params": map[string]any{
			"name": "hive_plan_update",
			"arguments": map[string]any{
				"session_id": sA.Session.ID,
				"agent":      "coord",
				"goal_title": "bad cycle",
				"threads": []map[string]any{
					{"id": "a", "name": "A", "status": "pending", "deps": []string{"b"}},
					{"id": "b", "name": "B", "status": "pending", "deps": []string{"a"}},
				},
			},
		},
	})
	if !badPlan["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("expected cyclic hive_plan_update to return isError=true, got %+v", badPlan)
	}

	// 3. Valid plan with deps & deliverable.
	goodPlan := sendRPC(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 22, "method": "tools/call",
		"params": map[string]any{
			"name": "hive_plan_update",
			"arguments": map[string]any{
				"session_id": sA.Session.ID,
				"agent":      "coord",
				"goal_title": "DAG Plan",
				"threads": []map[string]any{
					{"id": "t1", "name": "Step 1", "owner": "gpt", "status": "in_progress", "deliverable": "README.md"},
					{"id": "t2", "name": "Step 2", "owner": "acp-worker", "status": "pending", "deps": []string{"t1"}},
				},
			},
		},
	})
	if goodPlan["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("valid hive_plan_update failed: %+v", goodPlan)
	}

	// 4. Silent PROGRESS post + Decision Card post + complete_thread_id via hive_post.
	progResp := sendRPC(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 23, "method": "tools/call",
		"params": map[string]any{
			"name": "hive_post",
			"arguments": map[string]any{
				"session_id": sA.Session.ID,
				"agent":      "coord",
				"type":       "PROGRESS",
				"title":      "进度 50%",
				"body":       "静默记录",
			},
		},
	})
	progRes := progResp["result"].(map[string]any)
	if progRes["isError"].(bool) || !strings.Contains(progRes["content"].([]any)[0].(map[string]any)["text"].(string), `"silent": true`) {
		t.Fatalf("expected silent PROGRESS post, got %+v", progResp)
	}

	cardResp := sendRPC(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 24, "method": "tools/call",
		"params": map[string]any{
			"name": "hive_post",
			"arguments": map[string]any{
				"session_id":         sA.Session.ID,
				"agent":              "coord",
				"type":               "QUESTION",
				"title":              "需要决策",
				"body":               "请选择",
				"ask":                "是否开启灰度？",
				"complete_thread_id": "t1",
				"options": []map[string]any{
					{"id": "yes", "label": "开启灰度", "recommended": true},
					{"id": "no", "label": "暂不开启"},
				},
			},
		},
	})
	if cardResp["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("hive_post with decision card & complete_thread_id failed: %+v", cardResp)
	}

	// 5. hive_lock_transfer with repo_root.
	lockResp := sendRPC(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 25, "method": "tools/call",
		"params": map[string]any{
			"name": "hive_lock_transfer",
			"arguments": map[string]any{
				"session_id": sA.Session.ID,
				"agent":      "coord",
				"to_member":  "acp-worker",
				"repo_root":  repo,
				"reason":     "handoff via mcp",
			},
		},
	})
	if lockResp["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("hive_lock_transfer with repo_root failed: %+v", lockResp)
	}

	_ = inW.Close()
	<-done
}
