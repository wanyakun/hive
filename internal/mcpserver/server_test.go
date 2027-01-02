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
	"sync"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/driver"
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
	if len(tools) != 16 {
		t.Fatalf("expected 16 MCP tools, got %d", len(tools))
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

// TestMCPMemoryAndTriggerToolsWithCrossSessionGuardrail covers T-17:
// validates all 6 new MCP tools (hive_memory_read, hive_memory_write, hive_wait_external,
// hive_trigger_cron, hive_trigger_list, hive_trigger_cancel) and strict LockedSessionID isolation.
func TestMCPMemoryAndTriggerToolsWithCrossSessionGuardrail(t *testing.T) {
	cli, repo, sA, sB := setupDaemonForMCP(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Unlocked coordinator exercises all 6 new MCP tools end-to-end.
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	coordSrv := New(cli, Options{DefaultWorkDir: repo})
	done := make(chan error, 1)
	go func() { done <- coordSrv.Serve(ctx, inR, outW) }()
	br := bufio.NewReader(outR)

	callOK := func(id int, tool string, args map[string]any) string {
		t.Helper()
		resp := sendRPC(t, inW, br, map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      tool,
				"arguments": args,
			},
		})
		res := resp["result"].(map[string]any)
		txt := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if res["isError"].(bool) {
			t.Fatalf("tool %s returned error: %s", tool, txt)
		}
		return txt
	}

	// Verify tools/list exposes all 14 tools including the 6 new ones.
	listResp := sendRPC(t, inW, br, map[string]any{"jsonrpc": "2.0", "id": 100, "method": "tools/list"})
	toolNames := map[string]bool{}
	for _, raw := range listResp["result"].(map[string]any)["tools"].([]any) {
		toolNames[raw.(map[string]any)["name"].(string)] = true
	}
	for _, want := range []string{
		"hive_memory_read", "hive_memory_write",
		"hive_wait_external", "hive_trigger_cron", "hive_trigger_list", "hive_trigger_cancel",
	} {
		if !toolNames[want] {
			t.Fatalf("expected tool %q in tools/list, got %+v", want, toolNames)
		}
	}

	// Memory read (v0) -> append (v1) -> set with expected_version=1 (v2) -> stale expected_version=1 conflict.
	m0 := callOK(101, "hive_memory_read", map[string]any{"session_id": sA.Session.ID})
	if !strings.Contains(m0, `"version": 0`) {
		t.Fatalf("expected initial memory version 0, got:\n%s", m0)
	}

	m1 := callOK(102, "hive_memory_write", map[string]any{
		"session_id": sA.Session.ID,
		"mode":       "append",
		"title":      "MCP 经验",
		"summary":    "统一经由 resolveIdentity 校验隔离边界。",
	})
	if !strings.Contains(m1, `"version": 1`) || !strings.Contains(m1, "resolveIdentity") {
		t.Fatalf("unexpected memory append output:\n%s", m1)
	}

	m2 := callOK(103, "hive_memory_write", map[string]any{
		"session_id":       sA.Session.ID,
		"mode":             "set",
		"content":          "# 项目记忆\n已通过 CAS 更新\n",
		"expected_version": 1,
	})
	if !strings.Contains(m2, `"version": 2`) {
		t.Fatalf("unexpected memory set output:\n%s", m2)
	}

	conflictResp := sendRPC(t, inW, br, map[string]any{
		"jsonrpc": "2.0", "id": 104, "method": "tools/call",
		"params": map[string]any{
			"name": "hive_memory_write",
			"arguments": map[string]any{
				"session_id":       sA.Session.ID,
				"mode":             "set",
				"content":          "stale overwrite",
				"expected_version": 1,
			},
		},
	})
	conflictRes := conflictResp["result"].(map[string]any)
	conflictTxt := conflictRes["content"].([]any)[0].(map[string]any)["text"].(string)
	if !conflictRes["isError"].(bool) || !strings.Contains(conflictTxt, "MEMORY_VERSION_CONFLICT") {
		t.Fatalf("expected MEMORY_VERSION_CONFLICT on stale expected_version, got %+v", conflictResp)
	}

	// Register condition trigger on Session A and cron trigger on Session B.
	condTxt := callOK(105, "hive_wait_external", map[string]any{
		"session_id":    sA.Session.ID,
		"agent":         "coord",
		"name":          "wait-ci",
		"cmd":           "test -f ci.done",
		"interval_secs": 10,
		"timeout_secs":  300,
		"wake_member":   "gpt",
		"wake_prompt":   "CI 已绿，请继续合并",
	})
	var condTrg store.Trigger
	if err := json.Unmarshal([]byte(condTxt), &condTrg); err != nil || condTrg.ID == "" || condTrg.Kind != "condition" || condTrg.MaxRuns != 1 {
		t.Fatalf("unexpected condition trigger result: %s (err=%v)", condTxt, err)
	}

	// Register a continuous condition trigger (max_runs=0) on Session A and verify MaxRuns persists as 0.
	contCondTxt := callOK(1051, "hive_wait_external", map[string]any{
		"session_id":    sA.Session.ID,
		"agent":         "coord",
		"name":          "watch-feishu-bugs",
		"cmd":           "test -f bug.ready",
		"interval_secs": 60,
		"timeout_secs":  0,
		"max_runs":      0,
		"wake_member":   "coord",
		"wake_prompt":   "持续监测新增 BUG",
	})
	var contCondTrg store.Trigger
	if err := json.Unmarshal([]byte(contCondTxt), &contCondTrg); err != nil || contCondTrg.ID == "" || contCondTrg.Kind != "condition" || contCondTrg.MaxRuns != 0 {
		t.Fatalf("unexpected continuous condition trigger result: %s (err=%v)", contCondTxt, err)
	}

	cronTxt := callOK(106, "hive_trigger_cron", map[string]any{
		"session_id":  sB.Session.ID,
		"agent":       "coord",
		"name":        "session-b-cron",
		"expr":        "*/15 * * * *",
		"wake_member": "coord",
		"wake_prompt": "定时巡检",
		"max_runs":    5,
	})
	var cronTrgB store.Trigger
	if err := json.Unmarshal([]byte(cronTxt), &cronTrgB); err != nil || cronTrgB.ID == "" || cronTrgB.Kind != "cron" {
		t.Fatalf("unexpected cron trigger result: %s (err=%v)", cronTxt, err)
	}

	// List Session A triggers (must include condTrg and NOT Session B's cronTrgB).
	listATxt := callOK(107, "hive_trigger_list", map[string]any{
		"session_id": sA.Session.ID,
		"status":     "active",
	})
	if !strings.Contains(listATxt, condTrg.ID) || strings.Contains(listATxt, cronTrgB.ID) {
		t.Fatalf("expected Session A trigger list to contain only %s, got:\n%s", condTrg.ID, listATxt)
	}

	// Cancel condTrg on Session A.
	cancelTxt := callOK(108, "hive_trigger_cancel", map[string]any{
		"session_id": sA.Session.ID,
		"trigger_id": condTrg.ID,
	})
	if !strings.Contains(cancelTxt, `"status": "cancelled"`) {
		t.Fatalf("expected cancelled trigger status, got:\n%s", cancelTxt)
	}

	_ = inW.Close()
	<-done

	// 2. Headless worker locked strictly to Session A & @gpt:
	//    - Cross-session access to Session B on ALL 6 new tools MUST fail with PERMISSION_DENIED.
	//    - Cancelling Session B's trigger ID without passing session_id MUST fail (scoped to Session A -> TRIGGER_NOT_FOUND).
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

	crossCases := []struct {
		tool string
		args map[string]any
	}{
		{"hive_memory_read", map[string]any{"session_id": sB.Session.ID}},
		{"hive_memory_write", map[string]any{"session_id": sB.Session.ID, "mode": "append", "title": "x", "summary": "y"}},
		{"hive_wait_external", map[string]any{"session_id": sB.Session.ID, "cmd": "true"}},
		{"hive_trigger_cron", map[string]any{"session_id": sB.Session.ID, "expr": "@hourly"}},
		{"hive_trigger_list", map[string]any{"session_id": sB.Session.ID}},
		{"hive_trigger_cancel", map[string]any{"session_id": sB.Session.ID, "trigger_id": cronTrgB.ID}},
	}
	for i, tc := range crossCases {
		resp := sendRPC(t, wInW, wBr, map[string]any{
			"jsonrpc": "2.0", "id": 200 + i, "method": "tools/call",
			"params": map[string]any{"name": tc.tool, "arguments": tc.args},
		})
		res := resp["result"].(map[string]any)
		txt := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if !res["isError"].(bool) || !strings.Contains(txt, "PERMISSION_DENIED") {
			t.Fatalf("expected PERMISSION_DENIED for locked worker calling %s on Session B, got %+v", tc.tool, resp)
		}
	}

	// Attempting to cancel Session B's trigger_id while omitting session_id is scoped to Session A and MUST fail.
	crossCancel := sendRPC(t, wInW, wBr, map[string]any{
		"jsonrpc": "2.0", "id": 250, "method": "tools/call",
		"params": map[string]any{
			"name":      "hive_trigger_cancel",
			"arguments": map[string]any{"trigger_id": cronTrgB.ID},
		},
	})
	ccRes := crossCancel["result"].(map[string]any)
	ccTxt := ccRes["content"].([]any)[0].(map[string]any)["text"].(string)
	if !ccRes["isError"].(bool) || !strings.Contains(ccTxt, "TRIGGER_NOT_FOUND") {
		t.Fatalf("expected TRIGGER_NOT_FOUND when Session A worker attempts to cancel Session B trigger, got %+v", crossCancel)
	}

	// Allowed self-session hive_memory_read succeeds for locked worker.
	selfMem := sendRPC(t, wInW, wBr, map[string]any{
		"jsonrpc": "2.0", "id": 251, "method": "tools/call",
		"params": map[string]any{"name": "hive_memory_read", "arguments": map[string]any{}},
	})
	if selfMem["result"].(map[string]any)["isError"].(bool) {
		t.Fatalf("expected locked worker self-session hive_memory_read to succeed, got %+v", selfMem)
	}

	_ = wInW.Close()
	<-wDone
}

type stubDriver struct {
	name string
	fn   func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error)
}

func (d *stubDriver) Name() string { return d.name }
func (d *stubDriver) RunTurn(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
	return d.fn(ctx, req, hooks)
}

func TestConcurrentSpawnWaitReturnsDeliverablesInParallel(t *testing.T) {
	shortDir, err := os.MkdirTemp("/tmp", "hive-mcp-par-*")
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
	cli := daemon.NewClient(paths)

	// Rendezvous barrier: BOTH probes must start executing concurrently before either can finish.
	// If MCP Serve() serialized tools/call requests, this test would time out!
	var arrivedMu sync.Mutex
	arrived := 0
	bothStarted := make(chan struct{})
	srv.SetDrivers(map[string]driver.Driver{
		"agy": &stubDriver{
			name: "agy",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				arrivedMu.Lock()
				arrived++
				if arrived == 2 {
					close(bothStarted)
				}
				arrivedMu.Unlock()
				select {
				case <-bothStarted:
				case <-time.After(5 * time.Second):
					return nil, context.DeadlineExceeded
				}
				var postRes daemon.PostResult
				if err := cli.Call(ctx, "board.post", daemon.PostParams{
					SessionID: req.SessionID,
					Author:    req.Member.Name,
					Mentions:  []string{"agy"},
					Type:      "REPORT",
					Title:     "并行探针结论: " + req.Member.Name,
					Body:      "证据路径: " + req.Member.Name + "/main.go:42",
				}, &postRes); err != nil {
					return nil, err
				}
				return &driver.TurnResult{NativeSessionID: "native-" + req.Member.Name}, nil
			},
		},
	})

	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	t.Cleanup(srv.Stop)

	plainRoot := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", daemon.CreateSessionParams{
		Name:        "solo-parallel-wait",
		RepoRoot:    plainRoot,
		Mode:        "solo",
		CoordDriver: "agy",
	}, &created); err != nil {
		t.Fatalf("session.create solo failed: %v", err)
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	mcpSrv := New(cli, Options{
		LockedSessionID: created.Session.ID,
		LockedAgent:     "agy",
		DefaultWorkDir:  plainRoot,
	})
	done := make(chan error, 1)
	go func() { done <- mcpSrv.Serve(ctx, inR, outW) }()
	br := bufio.NewReader(outR)

	// Send BOTH hive_worker_spawn(wait=true) requests back-to-back without waiting for the first response!
	for i, probeName := range []string{"probe-ios", "probe-py"} {
		req := map[string]any{
			"jsonrpc": "2.0",
			"id":      300 + i,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "hive_worker_spawn",
				"arguments": map[string]any{
					"name":              probeName,
					"role":              "worker",
					"driver":            "agy",
					"workspace":         "readonly",
					"lifecycle":         "ephemeral",
					"brief":             "parallel readonly probe " + probeName,
					"wait":              true,
					"wait_timeout_secs": 10,
				},
			},
		}
		b, _ := json.Marshal(req)
		if _, err := inW.Write(append(b, '\n')); err != nil {
			t.Fatalf("write parallel spawn %s: %v", probeName, err)
		}
	}

	resultsByName := map[string]daemon.SpawnWorkerResult{}
	for i := 0; i < 2; i++ {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read parallel spawn resp %d: %v", i, err)
		}
		var resp map[string]any
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("unmarshal resp: %v", err)
		}
		res := resp["result"].(map[string]any)
		txt := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if res["isError"].(bool) {
			t.Fatalf("parallel spawn returned error: %s", txt)
		}
		var sr daemon.SpawnWorkerResult
		if err := json.Unmarshal([]byte(txt), &sr); err != nil {
			t.Fatalf("decode SpawnWorkerResult: %v (%s)", err, txt)
		}
		resultsByName[sr.Member.Name] = sr
	}

	for _, probeName := range []string{"probe-ios", "probe-py"} {
		sr, ok := resultsByName[probeName]
		if !ok {
			t.Fatalf("missing result for %s", probeName)
		}
		if !sr.Waited || sr.TimedOut {
			t.Fatalf("expected waited=true timed_out=false for %s, got %+v", probeName, sr)
		}
		if sr.Member.State != "killed" {
			t.Fatalf("expected ephemeral %s auto-retired to killed, got %q", probeName, sr.Member.State)
		}
		if len(sr.Deliverables) != 1 || !strings.Contains(sr.Deliverables[0].Body, probeName+"/main.go:42") {
			t.Fatalf("expected deliverable report for %s, got %+v", probeName, sr.Deliverables)
		}
	}

	_ = inW.Close()
	<-done
}

func TestInitializeIncludesSilentCoordinatorInstructions(t *testing.T) {
	t.Setenv("HIVE_COORDINATOR_INSTRUCTIONS", "SILENT_COORD_ROLE_RULES_V1")

	srv := New(nil, Options{LockedSessionID: "hs_silent_1", LockedAgent: "coord"})
	resp := srv.handleRequest(context.Background(), rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`1`),
		Method:  "initialize",
		Params:  json.RawMessage(`{"protocolVersion":"2024-11-05"}`),
	})
	res, ok := resp.Result.(map[string]any)
	if !ok {
		t.Fatalf("expected map result, got %T", resp.Result)
	}
	if got, _ := res["instructions"].(string); got != "SILENT_COORD_ROLE_RULES_V1" {
		t.Fatalf("expected initialize instructions to equal env override, got %q", got)
	}

	// Fallback synthesis when explicit instructions env is unset for team @coord
	t.Setenv("HIVE_COORDINATOR_INSTRUCTIONS", "")
	t.Setenv("HIVE_SESSION_MODE", "team")
	t.Setenv("HIVE_SESSION_NAME", "silent-demo")
	t.Setenv("HIVE_CHECKIN_TOKEN", "tok_abc123")
	resp2 := srv.handleRequest(context.Background(), rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`2`),
		Method:  "initialize",
		Params:  json.RawMessage(`{"protocolVersion":"2024-11-05"}`),
	})
	res2 := resp2.Result.(map[string]any)
	instr2, _ := res2["instructions"].(string)
	if !strings.Contains(instr2, "hs_silent_1") || !strings.Contains(instr2, "tok_abc123") {
		t.Fatalf("expected synthesized silent coord instructions, got %q", instr2)
	}

	// Solo session should NOT inject team coordinator instructions
	t.Setenv("HIVE_SESSION_MODE", "solo")
	resp3 := srv.handleRequest(context.Background(), rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`3`),
		Method:  "initialize",
		Params:  json.RawMessage(`{"protocolVersion":"2024-11-05"}`),
	})
	res3 := resp3.Result.(map[string]any)
	if _, exists := res3["instructions"]; exists {
		t.Fatalf("expected no instructions in solo mode, got %v", res3["instructions"])
	}
}
