package daemon

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/memory"
	"github.com/wanyakun/hive/internal/store"
)

// TestSessionArchiveMemoryCarryoverAndSoulFirstTurnOnly covers T-18:
// Session A (created via template + archived with MemoryNote) -> persists .hive/MEMORY.md ->
// Session B spawns in the same repo -> Fake Driver's first-turn prompt automatically contains
// both the archived MEMORY entry and the member's SOUL prompt, while turn 2 does not re-inject them.
func TestSessionArchiveMemoryCarryoverAndSoulFirstTurnOnly(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)
	repo := initGitRepoForDaemon(t)

	// 1. Create Session A with built-in template "fullstack-redblue" (seeds .hive/roles/coder.md & verifier.md).
	var sessA store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:     "session-a-archive",
		RepoRoot: repo,
		Template: "fullstack-redblue",
	}, &sessA); err != nil {
		t.Fatalf("create session A with template: %v", err)
	}
	if sessA.Session.Mode != "team" {
		t.Fatalf("expected template mode=team, got %q", sessA.Session.Mode)
	}
	if gotSoul := memory.LoadMemberSoul(repo, "coder", "worker"); !strings.Contains(gotSoul, "主程开发官") {
		t.Fatalf("expected template to seed .hive/roles/coder.md, got: %q", gotSoul)
	}

	// 2. Archive Session A with an explicit MemoryNote so it writes to <repo>/.hive/MEMORY.md.
	const archivedLesson = "历史踩坑：所有分页 SQL 必须命中覆盖索引 idx_board_session_seq，禁止全表扫。"
	var archRes map[string]any
	if err := cli.Call(ctx, "session.archive", SessionIDParams{
		SessionID:  sessA.Session.ID,
		MemoryNote: archivedLesson,
	}, &archRes); err != nil {
		t.Fatalf("archive session A with memory_note: %v", err)
	}

	// Verify MEMORY.md on disk & via memory.read RPC.
	var memDoc memory.MemoryDoc
	if err := cli.Call(ctx, "memory.read", MemoryReadParams{RepoRoot: repo}, &memDoc); err != nil {
		t.Fatalf("memory.read after archive: %v", err)
	}
	if memDoc.Version < 1 || !strings.Contains(memDoc.Content, archivedLesson) {
		t.Fatalf("expected archived lesson in MEMORY.md, got v%d:\n%s", memDoc.Version, memDoc.Content)
	}

	// 3. Register deterministic Fake Driver capturing every turn's prompt for @coder in Session B.
	var (
		mu      sync.Mutex
		prompts []string
	)
	turnCh := make(chan int, 4)

	srv.SetDrivers(map[string]driver.Driver{
		"codex": &funcDriver{
			name: "codex",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				mu.Lock()
				prompts = append(prompts, req.Prompt)
				n := len(prompts)
				mu.Unlock()
				if hooks.OnNativeSessionID != nil {
					hooks.OnNativeSessionID("native-coder-session-b")
				}
				turnCh <- n
				return &driver.TurnResult{
					NativeSessionID: "native-coder-session-b",
					TokensIn:        120,
					TokensOut:       40,
				}, nil
			},
		},
	})
	srv.SetAutoDispatch(true)

	// 4. Create Session B in the same repo with the same template so @coder gets SOUL + MEMORY.
	var sessB store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:     "session-b-carryover",
		RepoRoot: repo,
		Template: "fullstack-redblue",
	}, &sessB); err != nil {
		t.Fatalf("create session B: %v", err)
	}

	// 5. Dispatch first BRIEF to @coder -> verify turn 1 prompt includes both MEMORY entry and SOUL.
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sessB.Session.ID,
		Author:    "coord",
		Mentions:  []string{"coder"},
		Type:      "BRIEF",
		Title:     "实现新分页接口",
		Body:      "请 @coder 开始第一轮任务。",
		LockTo:    "keep",
	}, nil); err != nil {
		t.Fatalf("post first BRIEF: %v", err)
	}

	select {
	case n := <-turnCh:
		if n != 1 {
			t.Fatalf("expected turn 1, got %d", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for @coder turn 1")
	}

	// Wait briefly until scheduler records native_session_id and transitions member back to waiting.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m, err := srv.store.GetMember(ctx, sessB.Session.ID, "coder")
		if err == nil && m.State == "waiting" && m.NativeSessionID == "native-coder-session-b" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 6. Dispatch second BRIEF to @coder -> verify turn 2 does NOT redundantly re-inject SOUL/MEMORY.
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sessB.Session.ID,
		Author:    "coord",
		Mentions:  []string{"coder"},
		Type:      "BRIEF",
		Title:     "补充第二轮细节",
		Body:      "请 @coder 顺带补一下边界单测。",
		LockTo:    "keep",
	}, nil); err != nil {
		t.Fatalf("post second BRIEF: %v", err)
	}

	select {
	case n := <-turnCh:
		if n != 2 {
			t.Fatalf("expected turn 2, got %d", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for @coder turn 2")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(prompts) < 2 {
		t.Fatalf("expected 2 captured prompts, got %d", len(prompts))
	}
	p1, p2 := prompts[0], prompts[1]
	if !strings.Contains(p1, "## 项目长期记忆沉淀 (MEMORY)") || !strings.Contains(p1, archivedLesson) {
		t.Fatalf("expected turn 1 prompt to contain archived MEMORY.md entry, got:\n%s", p1)
	}
	if !strings.Contains(p1, "## 角色灵魂与职责边界 (SOUL)") || !strings.Contains(p1, "主程开发官") {
		t.Fatalf("expected turn 1 prompt to contain coder SOUL.md, got:\n%s", p1)
	}
	if strings.Contains(p2, "## 项目长期记忆沉淀 (MEMORY)") || strings.Contains(p2, "## 角色灵魂与职责边界 (SOUL)") {
		t.Fatalf("expected turn 2 prompt (with bound NativeSessionID) NOT to re-inject SOUL/MEMORY, got:\n%s", p2)
	}
}

// TestSchedulerDispatchesRemotePeerMemberEndToEnd verifies that Scheduler transparently routes
// a member with RemotePeer != "" through Server.ResolveRemoteDriver to a paired remote Gateway.
func TestSchedulerDispatchesRemotePeerMemberEndToEnd(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)
	repo := initGitRepoForDaemon(t)

	var (
		mu             sync.Mutex
		remoteReceived []string
	)
	doneCh := make(chan struct{}, 1)

	const peerToken = "sched-remote-secret"
	gw := srv.NewRemoteGateway(peerToken, "v0.2.0-test", t.TempDir(), map[string]driver.Driver{
		"gemini": &funcDriver{
			name: "gemini",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				if hooks.OnEvent != nil {
					hooks.OnEvent(driver.NormalizedEvent{Kind: "text", Summary: "远端节点执行完成"})
				}
				mu.Lock()
				remoteReceived = append(remoteReceived, req.Member.Name+":"+req.Prompt)
				mu.Unlock()
				select {
				case doneCh <- struct{}{}:
				default:
				}
				return &driver.TurnResult{NativeSessionID: "remote-gem-001", TokensIn: 88, TokensOut: 22}, nil
			},
		},
	})
	baseURL, httpClient, closeGW := startDaemonTestGatewayServer(t, gw)
	defer closeGW()

	setPeerHTTPClient(httpClient)
	t.Cleanup(func() { setPeerHTTPClient(nil) })

	// Pair remote node via wired RPC `peer.add`.
	if err := cli.Call(ctx, "peer.add", PeerAddParams{
		Name:  "remote-gpu",
		URL:   baseURL,
		Token: peerToken,
	}, nil); err != nil {
		t.Fatalf("peer.add via daemon RPC failed: %v", err)
	}

	srv.SetAutoDispatch(true)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:     "remote-dispatch",
		RepoRoot: repo,
		Empty:    true,
	}, &created); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	sid := created.Session.ID

	// Add a remote member using gemini driver bound to peer "remote-gpu".
	if err := cli.Call(ctx, "worker.add", AddWorkerParams{
		SessionID:     sid,
		Name:          "remote-worker",
		Role:          "worker",
		Driver:        "gemini",
		WorkspaceMode: "readonly",
		RemotePeer:    "remote-gpu",
	}, nil); err != nil {
		t.Fatalf("worker.add remote-worker: %v", err)
	}

	// Mention @remote-worker -> scheduler must stream turn over RemotePeerDriver to gateway.
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "coord",
		Mentions:  []string{"remote-worker"},
		Type:      "BRIEF",
		Title:     "远端推理验证",
		Body:      "请远端节点执行本次任务。",
		LockTo:    "keep",
	}, nil); err != nil {
		t.Fatalf("board.post to remote-worker: %v", err)
	}

	select {
	case <-doneCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for remote peer turn execution")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(remoteReceived) != 1 || !strings.Contains(remoteReceived[0], "请远端节点执行本次任务。") {
		t.Fatalf("unexpected remoteReceived: %+v", remoteReceived)
	}

	// Confirm remote native_session_id synced back to local store.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m, err := srv.store.GetMember(ctx, sid, "remote-worker")
		if err == nil && m.NativeSessionID == "remote-gem-001" && m.State == "waiting" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	m, _ := srv.store.GetMember(ctx, sid, "remote-worker")
	t.Fatalf("expected remote-worker native_session_id=remote-gem-001 and waiting, got %+v", m)
}

func TestSessionCreateInvalidTemplateReturnsError(t *testing.T) {
	ctx := context.Background()
	_, _, cli := startTestDaemon(t)
	repo := t.TempDir()
	_ = os.WriteFile(repo+"/README.md", []byte("hi"), 0o644)

	var res store.CreateSessionResult
	err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:     "bad-tpl",
		RepoRoot: repo,
		Template: "non-existent-template-xyz",
	}, &res)
	if err == nil || !strings.Contains(err.Error(), "TEMPLATE_NOT_FOUND") {
		t.Fatalf("expected TEMPLATE_NOT_FOUND error, got %v", err)
	}
}
