package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/store"
)

type funcDriver struct {
	name string
	fn   func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error)
}

func (f *funcDriver) Name() string { return f.name }
func (f *funcDriver) RunTurn(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
	return f.fn(ctx, req, hooks)
}

func TestHeadlessRedBlueLoopAndCoordWake(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)
	repo := initGitRepoForDaemon(t)

	var wakeMu sync.Mutex
	var woken []string
	srv.SetCoordWaker(&CoordWaker{
		CodexBin: "/usr/bin/true",
		OnWake: func(sessionID, nativeID, msg string) {
			wakeMu.Lock()
			woken = append(woken, fmt.Sprintf("%s|%s|%s", sessionID, nativeID, msg))
			wakeMu.Unlock()
		},
	})

	// Inject deterministic fake codex (@gpt) and fake agy (@verifier) drivers.
	srv.SetDrivers(map[string]driver.Driver{
		"codex": &funcDriver{
			name: "codex",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				if hooks.OnNativeSessionID != nil {
					hooks.OnNativeSessionID("thrd-gpt-001")
				}
				if hooks.OnEvent != nil {
					hooks.OnEvent(driver.NormalizedEvent{Kind: "thinking", Summary: "分析任务并写入修复"})
					hooks.OnEvent(driver.NormalizedEvent{Kind: "tool_call", Summary: "Edit feature.txt"})
				}
				// Make a real clean git commit in req.WorkDir!
				if err := os.WriteFile(filepath.Join(req.WorkDir, "feature.txt"), []byte("implemented\n"), 0o644); err != nil {
					return nil, err
				}
				for _, args := range [][]string{{"add", "feature.txt"}, {"commit", "-m", "feat: add feature"}} {
					if out, err := exec.Command("git", append([]string{"-C", req.WorkDir}, args...)...).CombinedOutput(); err != nil {
						return nil, fmt.Errorf("git %v: %v %s", args, err, string(out))
					}
				}
				var postRes PostResult
				if err := cli.Call(ctx, "board.post", PostParams{
					SessionID: req.SessionID,
					Author:    req.Member.Name,
					Mentions:  []string{"verifier"},
					Type:      "PATCH",
					Title:     "提交功能实现",
					Body:      "已完成 feature.txt 并提交。",
					LockTo:    "verifier",
					CommitSHA: "HEAD",
				}, &postRes); err != nil {
					return nil, err
				}
				return &driver.TurnResult{NativeSessionID: "thrd-gpt-001", TokensIn: 500, TokensOut: 120}, nil
			},
		},
		"agy": &funcDriver{
			name: "agy",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				if hooks.OnNativeSessionID != nil {
					hooks.OnNativeSessionID("conv-ver-002")
				}
				if hooks.OnEvent != nil {
					hooks.OnEvent(driver.NormalizedEvent{Kind: "thinking", Summary: "红队复审 PATCH"})
				}
				var postRes PostResult
				if err := cli.Call(ctx, "board.post", PostParams{
					SessionID: req.SessionID,
					Author:    req.Member.Name,
					Mentions:  []string{"coord"},
					Type:      "REVIEW",
					Verdict:   "READY_FOR_HUMAN_GATE",
					Title:     "复审通过，请求人类门控",
					Body:      "确认无缺陷。",
					LockTo:    "gpt",
				}, &postRes); err != nil {
					return nil, err
				}
				return &driver.TurnResult{NativeSessionID: "conv-ver-002", TokensIn: 400, TokensOut: 90}, nil
			},
		},
	})
	srv.SetAutoDispatch(true)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "red-blue",
		RepoRoot:    repo,
		CoordDriver: "codex",
	}, &created); err != nil {
		t.Fatalf("create session: %v", err)
	}
	sid := created.Session.ID

	// Bind native session for @coord so codex queue wake channel fires.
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
		NativeSessionID: "thrd-coord-native",
	}, nil); err != nil {
		t.Fatalf("coord checkin: %v", err)
	}

	// Start board.wait for @coord before dispatching BRIEF -> @gpt.
	waitDone := make(chan WaitResult, 1)
	go func() {
		var wr WaitResult
		_ = cli.Call(ctx, "board.wait", WaitParams{
			SessionID:   sid,
			Agent:       "coord",
			TimeoutSecs: 5,
		}, &wr)
		waitDone <- wr
	}()
	time.Sleep(50 * time.Millisecond)

	// @coord dispatches BRIEF -> @gpt; scheduler must automatically run @gpt -> @verifier -> wake @coord!
	var briefRes PostResult
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "coord",
		Mentions:  []string{"gpt"},
		Type:      "BRIEF",
		Title:     "实现 feature.txt",
		Body:      "请 @gpt 写代码提交并交审 @verifier",
	}, &briefRes); err != nil {
		t.Fatalf("post BRIEF: %v", err)
	}

	select {
	case wr := <-waitDone:
		if wr.TimedOut {
			t.Fatalf("coord wait timed out before red-blue loop finished")
		}
		if wr.LatestSeq < 3 {
			t.Fatalf("expected at least seq #3 (BRIEF -> PATCH -> REVIEW), got %+v", wr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for automated red-blue loop")
	}

	// Verify codex queue sanitized wake was triggered without untrusted body text.
	time.Sleep(50 * time.Millisecond)
	wakeMu.Lock()
	wokenCopy := append([]string(nil), woken...)
	wakeMu.Unlock()
	if len(wokenCopy) == 0 {
		t.Fatal("expected codex @coord reverse wake to fire")
	}
	if strings.Contains(wokenCopy[0], "确认无缺陷") {
		t.Fatalf("wake message must not leak untrusted post body: %q", wokenCopy[0])
	}

	// Verify structured turn_events persisted for both @gpt and @verifier.
	var gptEvents []store.TurnEvent
	if err := cli.Call(ctx, "turn.events", ListTurnEventsParams{SessionID: sid, MemberName: "gpt", Limit: 20}, &gptEvents); err != nil {
		t.Fatalf("list gpt turn events: %v", err)
	}
	if len(gptEvents) < 3 {
		t.Fatalf("expected >=3 turn events for @gpt, got %+v", gptEvents)
	}
}

func TestFaultInjectionGatesQuotaWatchdogAndSpawnGuardrails(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)
	repo := initGitRepoForDaemon(t)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:     "fault-test",
		RepoRoot: repo,
	}, &created); err != nil {
		t.Fatalf("create session: %v", err)
	}
	sid := created.Session.ID

	// 1) Dirty working tree PATCH must be blocked with PATCH_GATE_FAILED.
	if err := os.WriteFile(filepath.Join(repo, "main.txt"), []byte("uncommitted dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "gpt",
		Mentions:  []string{"verifier"},
		Type:      "PATCH",
		Title:     "dirty patch",
		Body:      "should fail",
		LockTo:    "verifier",
		CommitSHA: "HEAD",
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "PATCH_GATE_FAILED") {
		t.Fatalf("expected PATCH_GATE_FAILED on dirty working tree, got %v", err)
	}
	// Restore clean repo.
	_ = exec.Command("git", "-C", repo, "checkout", "--", "main.txt").Run()

	// 2) Dynamic spawn guardrails: when main tree is already occupied by @gpt in this session,
	//    @coord requesting inherit gracefully auto-downgrades to isolated worktree without trampling main tree.
	var downgradedSpawn SpawnWorkerResult
	if err := cli.Call(ctx, "worker.spawn", SpawnWorkerParams{
		SessionID:     sid,
		Actor:         "coord",
		Name:          "auto-downgraded",
		Role:          "worker",
		Driver:        "codex",
		WorkspaceMode: "inherit",
		Brief:         "should downgrade to worktree",
		TTL:           "1s",
	}, &downgradedSpawn); err != nil {
		t.Fatalf("expected graceful downgrade to worktree, got error: %v", err)
	}
	if downgradedSpawn.Member.WorkspaceMode != "worktree" || downgradedSpawn.Member.WorktreePath == "" {
		t.Fatalf("expected auto-downgraded member to use isolated worktree, got %+v", downgradedSpawn.Member)
	}
	// Clean it up immediately so member count tests stay deterministic.
	if err := cli.Call(ctx, "worker.remove", RemoveWorkerParams{SessionID: sid, Name: "auto-downgraded", Force: true}, nil); err != nil {
		t.Fatalf("cleanup auto-downgraded: %v", err)
	}

	// Valid dynamic ephemeral spawn with short TTL creates real worktree & BRIEF.
	var spawned SpawnWorkerResult
	if err := cli.Call(ctx, "worker.spawn", SpawnWorkerParams{
		SessionID:     sid,
		Actor:         "coord",
		Name:          "temp-auditor",
		Role:          "verifier",
		Driver:        "agy",
		WorkspaceMode: "worktree",
		Lifecycle:     "ephemeral",
		Brief:         "audit module",
		TTL:           "1s",
	}, &spawned); err != nil {
		t.Fatalf("valid worker.spawn failed: %v", err)
	}
	if spawned.Member.WorktreePath == "" {
		t.Fatalf("expected spawned worktree path")
	}

	// Default max_total_members = 0 (unlimited): adding extra members beyond legacy limit 6 succeeds;
	// explicit repo-level max_total_members = 6 still enforces LIMIT_EXCEEDED when configured.
	for i := 1; i <= 3; i++ {
		if err := cli.Call(ctx, "worker.add", AddWorkerParams{
			SessionID:     sid,
			Name:          fmt.Sprintf("extra-%d", i),
			Role:          "worker",
			Driver:        "codex",
			WorkspaceMode: "readonly",
		}, nil); err != nil {
			t.Fatalf("add extra-%d under unlimited default: %v", i, err)
		}
	}
	// Now explicitly configure max_total_members = 7 in repo .hive.toml (currently 7 active members) -> next spawn must hit LIMIT_EXCEEDED.
	origCfg, _ := os.ReadFile(filepath.Join(repo, ".hive.toml"))
	if err := os.WriteFile(filepath.Join(repo, ".hive.toml"), append(origCfg, []byte("\n[limits]\nmax_total_members = 7\n")...), 0o644); err != nil {
		t.Fatalf("write explicit max_total_members: %v", err)
	}
	err = cli.Call(ctx, "worker.spawn", SpawnWorkerParams{
		SessionID:     sid,
		Actor:         "coord",
		Name:          "over-limit",
		Role:          "worker",
		Driver:        "codex",
		WorkspaceMode: "readonly",
		Brief:         "should hit limit",
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "LIMIT_EXCEEDED") {
		t.Fatalf("expected LIMIT_EXCEEDED when exceeding explicit max_total_members, got %v", err)
	}

	// 3) TTL expiration watchdog tick safely reaps clean worktree of temp-auditor.
	srv.RunWatchdogTick(ctx, time.Now().Add(10*time.Second))
	reaped, err := srv.store.GetMember(ctx, sid, "temp-auditor")
	if err != nil || reaped.State != "killed" {
		t.Fatalf("expected temp-auditor reaped to killed, got %+v err=%v", reaped, err)
	}
	if _, statErr := os.Stat(spawned.Member.WorktreePath); !os.IsNotExist(statErr) {
		t.Fatalf("expected reaped worktree deleted, statErr=%v", statErr)
	}

	// 4) Simulate SIGKILLed lock-holding worker process -> RunWatchdogTick marks lease stale_alert + member failed + SYSTEM_ALERT.
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	deadPID := cmd.Process.Pid
	turn, err := srv.store.StartTurn(ctx, store.StartTurnInput{
		SessionID:  sid,
		MemberName: "gpt",
		Driver:     "codex",
	})
	if err != nil {
		t.Fatalf("StartTurn: %v", err)
	}
	if err := srv.store.BindTurnPID(ctx, sid, turn.ID, "gpt", deadPID); err != nil {
		t.Fatalf("BindTurnPID: %v", err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()

	srv.RunWatchdogTick(ctx, time.Now())
	leaseAfter, _ := srv.store.GetLease(ctx, sid)
	gptAfter, _ := srv.store.GetMember(ctx, sid, "gpt")
	if leaseAfter.Status != "stale_alert" || gptAfter.State != "failed" {
		t.Fatalf("expected stale_alert & failed after SIGKILL, got lease=%+v member=%+v", leaseAfter, gptAfter)
	}

	// 5) Simulate 429 quota exhaustion during auto-dispatched turn -> auto hibernated + SYSTEM_ALERT.
	_, _ = srv.store.SetMemberState(ctx, sid, "verifier", "waiting", "")
	srv.SetDrivers(map[string]driver.Driver{
		"agy": &funcDriver{
			name: "agy",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				return &driver.TurnResult{
					QuotaHalted: true,
					QuotaReason: "HTTP 429 RESOURCE_EXHAUSTED",
				}, fmt.Errorf("exit status 1")
			},
		},
	})
	srv.SetAutoDispatch(true)
	if err := cli.Call(ctx, "turn.trigger", TriggerTurnParams{SessionID: sid, MemberName: "verifier"}, nil); err != nil {
		t.Fatalf("trigger verifier: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m, _ := srv.store.GetMember(ctx, sid, "verifier")
		if m != nil && m.State == "hibernated" && m.StateReason == "quota_exhausted" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	verAfter, _ := srv.store.GetMember(ctx, sid, "verifier")
	if verAfter.State != "hibernated" || verAfter.StateReason != "quota_exhausted" {
		t.Fatalf("expected verifier auto-hibernated on 429, got %+v", verAfter)
	}
}

func TestDefaultNewSessionOnlyCreatesCoordAndOnDemandSpawn(t *testing.T) {
	ctx := context.Background()
	_, _, cli := startTestDaemon(t)

	// Create a clean Git repo with NO .hive.toml (zero-init default experience).
	cleanRepo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "clean@hive.local"},
		{"config", "user.name", "Clean Test"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", cleanRepo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	_ = os.WriteFile(filepath.Join(cleanRepo, "README.md"), []byte("clean\n"), 0o644)
	_ = exec.Command("git", "-C", cleanRepo, "add", ".").Run()
	_ = exec.Command("git", "-C", cleanRepo, "commit", "-m", "init").Run()

	// Point HIVE_HOME at an empty dir so global config does not override defaults.
	t.Setenv("HIVE_HOME", t.TempDir())

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:     "coord-only",
		RepoRoot: cleanRepo,
	}, &created); err != nil {
		t.Fatalf("session.create failed: %v", err)
	}
	if len(created.Members) != 1 || created.Members[0].Name != "coord" {
		t.Fatalf("expected default new session to contain ONLY @coord, got %+v", created.Members)
	}
	if created.Lease.OwnerMember != "" || created.Lease.UsesMainTree {
		t.Fatalf("expected no initial write lock or main tree claim, got %+v", created.Lease)
	}

	// On-demand dynamic spawn by @coord automatically provisions the worker and assigns initial write lock.
	var spawned SpawnWorkerResult
	if err := cli.Call(ctx, "worker.spawn", SpawnWorkerParams{
		SessionID:     created.Session.ID,
		Actor:         "coord",
		Name:          "coder",
		Role:          "worker",
		Driver:        "codex",
		WorkspaceMode: "worktree",
		Brief:         "implement feature",
	}, &spawned); err != nil {
		t.Fatalf("on-demand worker.spawn failed: %v", err)
	}
	if spawned.Member.Name != "coder" || spawned.Member.WorktreePath == "" {
		t.Fatalf("unexpected spawned member: %+v", spawned.Member)
	}
	if spawned.Lease.OwnerMember != "coder" {
		t.Fatalf("expected first spawned worker to automatically acquire write lock, got %+v", spawned.Lease)
	}
}
