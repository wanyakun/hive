package daemon

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/store"
)

func initCleanSubRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "sub@hive.local"},
		{"config", "user.name", "SubRepo"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "main.go"), []byte("package src\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
}

func TestPlanDAGCycleRejectAndAutoUnlockWake(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)
	repo := initGitRepoForDaemon(t)

	var wakeMu sync.Mutex
	wokenWorkers := map[string]int{}
	srv.SetDrivers(map[string]driver.Driver{
		"codex": &funcDriver{
			name: "codex",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				wakeMu.Lock()
				wokenWorkers[req.Member.Name]++
				wakeMu.Unlock()
				return &driver.TurnResult{TokensIn: 10, TokensOut: 5}, nil
			},
		},
		"agy": &funcDriver{
			name: "agy",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				wakeMu.Lock()
				wokenWorkers[req.Member.Name]++
				wakeMu.Unlock()
				return &driver.TurnResult{TokensIn: 10, TokensOut: 5}, nil
			},
		},
	})
	srv.SetAutoDispatch(true)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:     "dag-e2e",
		RepoRoot: repo,
		Empty:    true,
	}, &created); err != nil {
		t.Fatalf("create session: %v", err)
	}
	sid := created.Session.ID

	for _, name := range []string{"w1", "w2", "w3"} {
		if err := cli.Call(ctx, "worker.add", AddWorkerParams{
			SessionID:     sid,
			Name:          name,
			Role:          "worker",
			Driver:        "codex",
			WorkspaceMode: "readonly",
		}, nil); err != nil {
			t.Fatalf("add %s: %v", name, err)
		}
	}

	// 1. Cyclic DAG MUST be rejected with INVALID_DAG.
	err := cli.Call(ctx, "session.plan_update", PlanUpdateParams{
		SessionID: sid,
		Actor:     "coord",
		GoalTitle: "cyclic plan",
		Threads: []store.PlanThread{
			{ID: "t1", Name: "A", Owner: "w1", Status: "pending", Deps: []string{"t2"}},
			{ID: "t2", Name: "B", Owner: "w2", Status: "pending", Deps: []string{"t1"}},
		},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "INVALID_DAG") {
		t.Fatalf("expected INVALID_DAG error on cyclic plan, got %v", err)
	}

	// 2. Valid DAG: t1(in_progress) -> t2(pending, w2) & t3(pending, w3).
	var updatedSess store.Session
	if err := cli.Call(ctx, "session.plan_update", PlanUpdateParams{
		SessionID: sid,
		Actor:     "coord",
		GoalTitle: "DAG Delivery",
		Threads: []store.PlanThread{
			{ID: "t1", Name: "Foundation", Owner: "w1", Status: "in_progress"},
			{ID: "t2", Name: "API", Owner: "w2", Status: "pending", Deps: []string{"t1"}},
			{ID: "t3", Name: "UI", Owner: "w3", Status: "pending", Deps: []string{"t1"}},
		},
	}, &updatedSess); err != nil {
		t.Fatalf("valid plan_update failed: %v", err)
	}

	// Subscribe to stream events to verify "plan" StreamEvent broadcast.
	subCtx, subCancel := context.WithCancel(ctx)
	defer subCancel()
	planEvCh := make(chan StreamEvent, 8)
	go func() {
		_ = cli.Subscribe(subCtx, sid, func(ev StreamEvent) {
			if ev.Kind == "plan" {
				planEvCh <- ev
			}
		})
	}()
	time.Sleep(60 * time.Millisecond)

	// 3. @w1 completes t1 via board.post(CompleteThreadID="t1") -> t2 & t3 auto-promote and wake w2 & w3!
	var postRes PostResult
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID:        sid,
		Author:           "w1",
		Mentions:         []string{"coord"},
		Type:             "PATCH",
		Title:            "完成底座 t1",
		Body:             "底座已提交",
		LockTo:           "keep",
		CommitSHA:        "HEAD",
		CompleteThreadID: "t1",
	}, &postRes); err != nil {
		t.Fatalf("post completing t1 failed: %v", err)
	}

	// Verify plan StreamEvent arrived.
	select {
	case ev := <-planEvCh:
		var plan store.PlanSpec
		if err := json.Unmarshal([]byte(ev.PlanJSON), &plan); err != nil {
			t.Fatalf("unmarshal broadcasted plan_json: %v", err)
		}
		if len(plan.Threads) != 3 ||
			plan.Threads[0].Status != "done" || plan.Threads[0].PostSeq != postRes.Post.Seq || len(plan.Threads[0].CommitSHA) != 40 ||
			plan.Threads[1].Status != "in_progress" || plan.Threads[2].Status != "in_progress" {
			t.Fatalf("unexpected DAG progression after t1 complete: %+v", plan.Threads)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for plan StreamEvent")
	}

	// Verify both downstream owners w2 and w3 were auto-woken by scheduler.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		wakeMu.Lock()
		ok := wokenWorkers["w2"] >= 1 && wokenWorkers["w3"] >= 1
		wakeMu.Unlock()
		if ok {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	wakeMu.Lock()
	c2, c3 := wokenWorkers["w2"], wokenWorkers["w3"]
	wakeMu.Unlock()
	if c2 < 1 || c3 < 1 {
		t.Fatalf("expected downstream owners w2 and w3 auto-woken, got w2=%d w3=%d", c2, c3)
	}
}

func TestSilentProgressPostDoesNotWakeAnyConsumer(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)
	repo := initGitRepoForDaemon(t)

	var workerRuns atomic.Int32
	var coordWakes atomic.Int32
	srv.SetDrivers(map[string]driver.Driver{
		"codex": &funcDriver{
			name: "codex",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				workerRuns.Add(1)
				return &driver.TurnResult{}, nil
			},
		},
	})
	srv.SetCoordWaker(&CoordWaker{
		CodexBin: "/usr/bin/true",
		OnWake: func(sessionID, nativeID, msg string) {
			coordWakes.Add(1)
		},
	})
	srv.SetAutoDispatch(true)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "silent-test",
		RepoRoot:    repo,
		CoordDriver: "codex",
		Empty:       true,
	}, &created); err != nil {
		t.Fatalf("create session: %v", err)
	}
	sid := created.Session.ID

	var coordToken string
	for _, m := range created.Members {
		if m.Name == "coord" {
			coordToken = m.CheckinToken
		}
	}
	if err := cli.Call(ctx, "worker.checkin", CheckinParams{
		SessionID:       sid,
		Agent:           "coord",
		CheckinToken:    coordToken,
		NativeSessionID: "thrd-silent-coord",
	}, nil); err != nil {
		t.Fatalf("coord checkin: %v", err)
	}
	if err := cli.Call(ctx, "worker.add", AddWorkerParams{
		SessionID:     sid,
		Name:          "dev",
		Role:          "worker",
		Driver:        "codex",
		WorkspaceMode: "readonly",
	}, nil); err != nil {
		t.Fatalf("add dev: %v", err)
	}

	// Subscribe to verify StreamEvent IS still published for UI/watch visibility.
	subCtx, subCancel := context.WithCancel(ctx)
	defer subCancel()
	streamed := make(chan StreamEvent, 4)
	go func() {
		_ = cli.Subscribe(subCtx, sid, func(ev StreamEvent) {
			if ev.Kind == "post" {
				streamed <- ev
			}
		})
	}()

	// Start default board.wait (WakeAll=false) for @coord — MUST NOT wake on silent posts.
	waitDone := make(chan WaitResult, 1)
	go func() {
		var wr WaitResult
		_ = cli.Call(ctx, "board.wait", WaitParams{
			SessionID:   sid,
			Agent:       "coord",
			TimeoutSecs: 1,
			WakeAll:     false,
		}, &wr)
		waitDone <- wr
	}()
	time.Sleep(80 * time.Millisecond)

	// 1. PROGRESS post (Silent omitted -> defaults to true) mentioning both @dev and @coord.
	var p1 PostResult
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "human",
		Mentions:  []string{"dev", "coord"},
		Type:      "PROGRESS",
		Title:     "编译进度 60%",
		Body:      "仍在执行中",
	}, &p1); err != nil {
		t.Fatalf("post PROGRESS: %v", err)
	}
	if !p1.Post.Silent {
		t.Fatalf("expected PROGRESS post to default to Silent=true, got %+v", p1.Post)
	}

	// 2. Explicit Silent=true TELEMETRY post mentioning @dev and @coord.
	var p2 PostResult
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "human",
		Mentions:  []string{"dev", "coord"},
		Type:      "TELEMETRY",
		Title:     "静默心跳",
		Body:      "不应该触发任何唤醒",
		Silent:    true,
	}, &p2); err != nil {
		t.Fatalf("post silent TELEMETRY: %v", err)
	}

	// Stream subscriber MUST still see both posts.
	for i := 0; i < 2; i++ {
		select {
		case ev := <-streamed:
			if ev.Post == nil || !ev.Post.Silent {
				t.Fatalf("expected streamed silent post, got %+v", ev)
			}
		case <-time.After(1 * time.Second):
			t.Fatalf("expected silent post #%d broadcast over events.subscribe", i+1)
		}
	}

	// Default board.wait MUST time out without waking!
	select {
	case wr := <-waitDone:
		if !wr.TimedOut {
			t.Fatalf("default board.wait should NOT wake on silent posts, got %+v", wr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("board.wait did not finish within timeout")
	}

	if workerRuns.Load() != 0 {
		t.Fatalf("expected 0 scheduler wakes on silent posts, got %d", workerRuns.Load())
	}
	if coordWakes.Load() != 0 {
		t.Fatalf("expected 0 CoordWaker triggers on silent posts, got %d", coordWakes.Load())
	}

	// Explicitly setting WakeAll=true on board.wait DOES wake immediately for unread silent posts.
	var wakeAllRes WaitResult
	if err := cli.Call(ctx, "board.wait", WaitParams{
		SessionID:   sid,
		Agent:       "coord",
		TimeoutSecs: 1,
		WakeAll:     true,
	}, &wakeAllRes); err != nil {
		t.Fatalf("board.wait(WakeAll=true) failed: %v", err)
	}
	if wakeAllRes.TimedOut || len(wakeAllRes.Posts) != 2 {
		t.Fatalf("expected WakeAll=true to return both silent posts immediately, got %+v", wakeAllRes)
	}
}

func TestDecisionCardAnswerRPCAndMultiRepoWritingEndToEnd(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)

	// Part A: Decision Card RPC (board.answer) wakes original author and @coord.
	var wokenAuthor atomic.Int32
	var wokenCoord atomic.Int32
	srv.SetDrivers(map[string]driver.Driver{
		"codex": &funcDriver{
			name: "codex",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				if req.Member.Name == "planner" {
					wokenAuthor.Add(1)
				}
				return &driver.TurnResult{}, nil
			},
		},
	})
	srv.SetCoordWaker(&CoordWaker{
		CodexBin: "/usr/bin/true",
		OnWake: func(sessionID, nativeID, msg string) {
			wokenCoord.Add(1)
		},
	})
	srv.SetAutoDispatch(true)

	// Create a writing-mode session in a non-Git folder to verify dual-mode PATCH gate + decision card together.
	writingDir := t.TempDir()
	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "write-decision",
		RepoRoot:    writingDir,
		Mode:        "writing",
		CoordDriver: "codex",
		Empty:       true,
	}, &created); err != nil {
		t.Fatalf("create writing session: %v", err)
	}
	sid := created.Session.ID

	var coordToken string
	for _, m := range created.Members {
		if m.Name == "coord" {
			coordToken = m.CheckinToken
		}
	}
	_ = cli.Call(ctx, "worker.checkin", CheckinParams{
		SessionID:       sid,
		Agent:           "coord",
		CheckinToken:    coordToken,
		NativeSessionID: "thrd-write-coord",
	}, nil)

	if err := cli.Call(ctx, "worker.add", AddWorkerParams{
		SessionID:     sid,
		Name:          "planner",
		Role:          "worker",
		Driver:        "codex",
		WorkspaceMode: "readonly",
	}, nil); err != nil {
		t.Fatalf("add planner: %v", err)
	}

	// Writing mode PATCH without git repo succeeds with doc-sha256 fingerprint!
	if err := os.WriteFile(filepath.Join(writingDir, "proposal.md"), []byte("# 方案草案\n\n详细内容。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var writePatch PostResult
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "planner",
		Mentions:  []string{"coord"},
		Type:      "PATCH",
		Title:     "提交方案文档",
		Body:      "已完成 proposal.md",
	}, &writePatch); err != nil {
		t.Fatalf("writing mode PATCH failed: %v", err)
	}
	if !strings.HasPrefix(writePatch.Post.CommitSHA, "doc-sha256:") {
		t.Fatalf("expected doc-sha256 commit fingerprint in writing mode, got %q", writePatch.Post.CommitSHA)
	}

	// Planner posts a structured Ask+Options decision card.
	var qRes PostResult
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "planner",
		Mentions:  []string{"human", "coord"},
		Type:      "QUESTION",
		Title:     "架构选型请拍板",
		Body:      "请选择发布策略",
		Ask:       "灰度发布采用哪种节奏？",
		Options: []store.DecisionOption{
			{ID: "canary", Label: "10% 灰度 24h", Recommended: true},
			{ID: "full", Label: "全量直接发布"},
		},
	}, &qRes); err != nil {
		t.Fatalf("post decision card: %v", err)
	}

	// Human answers via board.answer RPC -> updates original card + posts HUMAN_STEER + wakes @planner & @coord.
	var ansRes AnswerDecisionResult
	if err := cli.Call(ctx, "board.answer", AnswerDecisionParams{
		SessionID: sid,
		PostSeq:   qRes.Post.Seq,
		Actor:     "human",
		Choice:    "1",
		Comment:   "先稳妥灰度",
	}, &ansRes); err != nil {
		t.Fatalf("board.answer failed: %v", err)
	}
	if ansRes.QuestionPost.AnsweredOption != "canary" || ansRes.QuestionPost.AnsweredBySeq != ansRes.AnswerPost.Seq {
		t.Fatalf("unexpected board.answer result: %+v", ansRes)
	}
	if ansRes.AnswerPost.Type != "HUMAN_STEER" {
		t.Fatalf("expected HUMAN_STEER answer post, got %+v", ansRes.AnswerPost)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if wokenAuthor.Load() >= 1 && wokenCoord.Load() >= 1 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if wokenAuthor.Load() < 1 || wokenCoord.Load() < 1 {
		t.Fatalf("expected both @planner and @coord woken after board.answer, got author=%d coord=%d",
			wokenAuthor.Load(), wokenCoord.Load())
	}

	// Part B: Multi-repo lock.list & lock.transfer RPC with RepoRoot.
	srv.SetAutoDispatch(false)
	parentDir := t.TempDir()
	apiSub := filepath.Join(parentDir, "api-py")
	iosSub := filepath.Join(parentDir, "ios")
	initCleanSubRepo(t, apiSub)
	initCleanSubRepo(t, iosSub)

	var multiCreated store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:     "multi-rpc",
		RepoRoot: parentDir,
		SubRepos: []store.SubRepoSpec{
			{Name: "api-py", Path: apiSub, IsGit: true, EffectivePath: apiSub},
			{Name: "ios", Path: iosSub, IsGit: true, EffectivePath: iosSub},
		},
		Empty: true,
	}, &multiCreated); err != nil {
		t.Fatalf("create multi-repo session: %v", err)
	}
	msid := multiCreated.Session.ID

	if err := cli.Call(ctx, "worker.add", AddWorkerParams{
		SessionID:     msid,
		Name:          "py",
		Role:          "worker",
		Driver:        "codex",
		WorkspaceMode: "readonly",
		PrimaryRepo:   "api-py",
	}, nil); err != nil {
		t.Fatalf("add py: %v", err)
	}
	if err := cli.Call(ctx, "worker.add", AddWorkerParams{
		SessionID:     msid,
		Name:          "ios",
		Role:          "worker",
		Driver:        "claude",
		WorkspaceMode: "readonly",
		PrimaryRepo:   "ios",
	}, nil); err != nil {
		t.Fatalf("add ios: %v", err)
	}

	var leases []store.WriteLease
	if err := cli.Call(ctx, "lock.list", SessionIDParams{SessionID: msid}, &leases); err != nil {
		t.Fatalf("lock.list failed: %v", err)
	}
	if len(leases) != 3 {
		t.Fatalf("expected 3 leases from lock.list, got %+v", leases)
	}

	// Transfer only api-py lock to @ios via lock.transfer(RepoRoot="api-py").
	var transferred store.WriteLease
	if err := cli.Call(ctx, "lock.transfer", TransferLockParams{
		SessionID: msid,
		RepoRoot:  "api-py",
		Actor:     "coord",
		ToMember:  "ios",
		Reason:    "cross-repo fix",
	}, &transferred); err != nil {
		t.Fatalf("lock.transfer(api-py): %v", err)
	}
	expectedAPIRoot, err := filepath.EvalSymlinks(apiSub)
	if err != nil {
		expectedAPIRoot = apiSub
	}
	if transferred.OwnerMember != "ios" || filepath.Clean(transferred.RepoRoot) != filepath.Clean(expectedAPIRoot) {
		t.Fatalf("unexpected transferred lease: got %+v want repo_root=%s", transferred, expectedAPIRoot)
	}

	// Verify multi-repo PATCH with commits map succeeds over board.post RPC.
	var multiPatch PostResult
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: msid,
		Author:    "ios",
		Mentions:  []string{"coord"},
		Type:      "PATCH",
		Title:     "双仓联调提交",
		Body:      "api-py + ios 同步提交",
		Commits:   map[string]string{"api-py": "HEAD", "ios": "HEAD"},
	}, &multiPatch); err != nil {
		t.Fatalf("multi-repo board.post PATCH failed: %v", err)
	}
	if len(multiPatch.Post.Commits) != 2 || len(multiPatch.Post.Commits["api-py"]) != 40 || len(multiPatch.Post.Commits["ios"]) != 40 {
		t.Fatalf("expected canonical 40-char commits map, got %+v", multiPatch.Post.Commits)
	}
}
