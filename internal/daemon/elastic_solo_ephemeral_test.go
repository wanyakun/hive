package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/store"
)

func pollUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for: %s", timeout, desc)
}

func TestElasticSoloEphemeralFanOutAutoRetireQuotaAndSingleBatchWake(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	paths, srv, cli := startTestDaemon(t)
	plainRoot := t.TempDir() // Non-Git plain directory to verify elastic Solo + scoped_dir together!
	if err := os.MkdirAll(filepath.Join(plainRoot, "part-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(plainRoot, "part-b"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Tighten MaxTotalMembers to 3 via .hive.toml (1 Solo Lead + 2 concurrent ephemeral workers)
	// so a second burst proves retired ephemeral workers genuinely free quota slots!
	if err := os.WriteFile(filepath.Join(plainRoot, ".hive.toml"), []byte("[limits]\nmax_total_members = 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var subSpawnErrMu sync.Mutex
	var subSpawnErr error

	srv.SetDrivers(map[string]driver.Driver{
		"agy": &funcDriver{
			name: "agy",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				if req.Member.Name == "scout-a" {
					// Subordinate worker must be denied spawn authority (PERMISSION_DENIED).
					err := cli.Call(ctx, "worker.spawn", SpawnWorkerParams{
						SessionID:     req.SessionID,
						Actor:         req.Member.Name,
						Name:          "illegal-nested",
						Role:          "worker",
						Driver:        "agy",
						WorkspaceMode: "readonly",
						Brief:         "nested spawn must fail",
					}, nil)
					subSpawnErrMu.Lock()
					subSpawnErr = err
					subSpawnErrMu.Unlock()
				}
				if req.Member.Name == "scoped-b" {
					// Slight stagger so scout-a retires first while scoped-b is still active,
					// exercising the Batch Wake Barrier (Fan-Out Barrier).
					time.Sleep(180 * time.Millisecond)
				}
				var postRes PostResult
				if err := cli.Call(ctx, "board.post", PostParams{
					SessionID: req.SessionID,
					Author:    req.Member.Name,
					Mentions:  []string{"agy"},
					Type:      "REPORT",
					Title:     "探针结论: " + req.Member.Name,
					Body:      "已定位关键路径并汇总精简报告。",
				}, &postRes); err != nil {
					return nil, err
				}
				return &driver.TurnResult{NativeSessionID: "native-" + req.Member.Name}, nil
			},
		},
	})
	srv.SetAutoDispatch(true)

	// 1. Create elastic Solo session.
	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "elastic-solo",
		RepoRoot:    plainRoot,
		Mode:        "solo",
		CoordDriver: "agy",
	}, &created); err != nil {
		t.Fatalf("create solo session failed: %v", err)
	}
	sid := created.Session.ID
	if created.Session.Governance != "autonomous" {
		t.Fatalf("expected solo governance=autonomous, got %q", created.Session.Governance)
	}
	if len(created.Members) != 1 {
		t.Fatalf("expected 1 solo lead member, got %d", len(created.Members))
	}
	leadName := created.Members[0].Name

	// Attach live TerminalBridge for the Solo Lead so we verify Batch Wake fires EXACTLY ONCE.
	bridgeCtx, bridgeCancel := context.WithCancel(ctx)
	defer bridgeCancel()
	var wakeMu sync.Mutex
	var wakes []TerminalWakeEvent
	go RunTerminalWakeBridge(bridgeCtx, paths, TerminalBridgeParams{
		SessionID:  sid,
		MemberName: leadName,
		Source:     "test-solo-bridge",
		PID:        os.Getpid(),
	}, func(ev TerminalWakeEvent) {
		wakeMu.Lock()
		wakes = append(wakes, ev)
		wakeMu.Unlock()
	})

	// Wait briefly for the terminal bridge registration to land.
	pollUntil(t, 3*time.Second, func() bool {
		var st store.SessionStatus
		if err := cli.Call(ctx, "session.status", SessionIDParams{SessionID: sid}, &st); err != nil {
			return false
		}
		for _, m := range st.Members {
			if m.Name == leadName && m.LiveTerminals > 0 {
				return true
			}
		}
		return false
	}, "solo lead live terminal bridge registration")

	// 2. Solo Lead spawns 2 parallel ephemeral workers (readonly + scoped_dir);
	// omit Lifecycle on scout-a to verify Solo defaults to "ephemeral".
	var spawnA SpawnWorkerResult
	if err := cli.Call(ctx, "worker.spawn", SpawnWorkerParams{
		SessionID:     sid,
		Actor:         leadName,
		Name:          "scout-a",
		Role:          "worker",
		Driver:        "agy",
		WorkspaceMode: "readonly",
		Brief:         "只读扫描目录结构并回报 REPORT",
	}, &spawnA); err != nil {
		t.Fatalf("solo lead spawn scout-a failed: %v", err)
	}
	if spawnA.Member.Lifecycle != "ephemeral" {
		t.Fatalf("expected solo spawn to default lifecycle=ephemeral, got %q", spawnA.Member.Lifecycle)
	}

	var spawnB SpawnWorkerResult
	if err := cli.Call(ctx, "worker.spawn", SpawnWorkerParams{
		SessionID:     sid,
		Actor:         leadName,
		Name:          "scoped-b",
		Role:          "worker",
		Driver:        "agy",
		WorkspaceMode: "scoped_dir",
		ScopePath:     "part-a",
		Lifecycle:     "ephemeral",
		Brief:         "分析 part-a 并回报 REPORT",
	}, &spawnB); err != nil {
		t.Fatalf("solo lead spawn scoped-b failed: %v", err)
	}
	if spawnB.Member.WorkspaceMode != "scoped_dir" || spawnB.Member.ScopePath != "part-a" {
		t.Fatalf("unexpected scoped-b workspace: mode=%q scope=%q", spawnB.Member.WorkspaceMode, spawnB.Member.ScopePath)
	}

	// 3. Wait until BOTH ephemeral workers auto-retire after posting REPORT.
	pollUntil(t, 8*time.Second, func() bool {
		var st store.SessionStatus
		if err := cli.Call(ctx, "session.status", SessionIDParams{SessionID: sid}, &st); err != nil {
			return false
		}
		retiredA, retiredB := false, false
		for _, m := range st.Members {
			if m.Name == "scout-a" && m.State == "killed" && m.StateReason == "auto_retired" {
				retiredA = true
			}
			if m.Name == "scoped-b" && m.State == "killed" && m.StateReason == "auto_retired" {
				retiredB = true
			}
		}
		return retiredA && retiredB
	}, "both ephemeral workers auto-retired")

	// 4. Verify subordinate worker spawn attempt was denied with PERMISSION_DENIED.
	subSpawnErrMu.Lock()
	gotSubErr := subSpawnErr
	subSpawnErrMu.Unlock()
	if gotSubErr == nil || !strings.Contains(gotSubErr.Error(), "PERMISSION_DENIED") {
		t.Fatalf("expected subordinate worker spawn to fail with PERMISSION_DENIED, got: %v", gotSubErr)
	}

	// 5. Verify Batch Wake Bridge woke Solo Lead EXACTLY ONCE after both settled.
	pollUntil(t, 3*time.Second, func() bool {
		wakeMu.Lock()
		defer wakeMu.Unlock()
		return len(wakes) >= 1
	}, "batch wake delivered to solo lead")
	time.Sleep(300 * time.Millisecond)
	wakeMu.Lock()
	wakeCount := len(wakes)
	wakeMu.Unlock()
	if wakeCount != 1 {
		t.Fatalf("expected Batch Wake Bridge to wake Solo Lead exactly 1 time for the 2-worker fan-out, got %d", wakeCount)
	}

	// 6. Verify retired ephemeral workers freed MaxTotalMembers (limit=3) quota slots for a 2nd burst!
	for _, nextName := range []string{"burst2-a", "burst2-b"} {
		if err := cli.Call(ctx, "worker.spawn", SpawnWorkerParams{
			SessionID:     sid,
			Actor:         leadName,
			Name:          nextName,
			Role:          "worker",
			Driver:        "agy",
			WorkspaceMode: "readonly",
			Lifecycle:     "ephemeral",
			Brief:         "第二波探针任务",
		}, nil); err != nil {
			t.Fatalf("second burst spawn %s failed (retired slots not freed?): %v", nextName, err)
		}
	}
}

func TestTeamCoordImmediateWakeOnHumanBoardInstructionEvenDuringEphemeralWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	paths, srv, cli := startTestDaemon(t)
	root := t.TempDir()

	workerStarted := make(chan struct{})
	releaseWorker := make(chan struct{})
	defer close(releaseWorker)

	srv.SetDrivers(map[string]driver.Driver{
		"agy": &funcDriver{
			name: "agy",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				select {
				case <-workerStarted:
				default:
					close(workerStarted)
				}
				select {
				case <-releaseWorker:
				case <-ctx.Done():
				}
				return &driver.TurnResult{NativeSessionID: "native-" + req.Member.Name}, nil
			},
		},
	})
	srv.SetAutoDispatch(true)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "team-coord-human-wake",
		RepoRoot:    root,
		Mode:        "team",
		CoordDriver: "agy",
	}, &created); err != nil {
		t.Fatalf("create team session failed: %v", err)
	}
	sid := created.Session.ID

	// Register Team @coord on TerminalBridge (matching HiveDesktop behavior).
	bridgeCtx, bridgeCancel := context.WithCancel(ctx)
	defer bridgeCancel()
	var wakeMu sync.Mutex
	var wakes []TerminalWakeEvent
	go RunTerminalWakeBridge(bridgeCtx, paths, TerminalBridgeParams{
		SessionID:  sid,
		MemberName: "coord",
		Source:     "test-team-coord-bridge",
		PID:        os.Getpid(),
	}, func(ev TerminalWakeEvent) {
		wakeMu.Lock()
		wakes = append(wakes, ev)
		wakeMu.Unlock()
	})

	pollUntil(t, 3*time.Second, func() bool {
		return srv.termBridge.HasLiveTerminal(sid, "coord")
	}, "team coord terminal bridge registered")

	// Spawn a long-running ephemeral worker to ensure the batch wake barrier is active.
	if err := cli.Call(ctx, "worker.spawn", SpawnWorkerParams{
		SessionID:     sid,
		Actor:         "coord",
		Name:          "slow-scout",
		Role:          "worker",
		Driver:        "agy",
		WorkspaceMode: "readonly",
		Lifecycle:     "ephemeral",
		Brief:         "后台长耗时探针",
	}, nil); err != nil {
		t.Fatalf("spawn slow-scout failed: %v", err)
	}
	select {
	case <-workerStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("slow-scout did not start in time")
	}

	// 1. Human posts HUMAN_STEER targeting @coord while ephemeral worker is still running -> must wake immediately!
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "human",
		Mentions:  []string{"coord"},
		Type:      "HUMAN_STEER",
		Title:     "立即调整方案",
		Body:      "请优先处理这个需求",
	}, nil); err != nil {
		t.Fatalf("post HUMAN_STEER failed: %v", err)
	}

	pollUntil(t, 2*time.Second, func() bool {
		wakeMu.Lock()
		defer wakeMu.Unlock()
		return len(wakes) >= 1
	}, "immediate coord wake for @human HUMAN_STEER")

	// 2. Human posts QUESTION with empty mentions (direct broadcast on board) -> must also wake @coord immediately!
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "human",
		Type:      "QUESTION",
		Title:     "进度确认",
		Body:      "当前进展如何？",
	}, nil); err != nil {
		t.Fatalf("post QUESTION failed: %v", err)
	}

	pollUntil(t, 2*time.Second, func() bool {
		wakeMu.Lock()
		defer wakeMu.Unlock()
		return len(wakes) >= 2
	}, "immediate coord wake for @human broadcast QUESTION")

	wakeMu.Lock()
	defer wakeMu.Unlock()
	for i, ev := range wakes[:2] {
		if !strings.Contains(ev.Prompt, "[HIVE 人类指令 #") {
			t.Fatalf("wake[%d] expected human instruction prompt, got %q", i, ev.Prompt)
		}
	}
}
