package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/ptyhost"
	"github.com/wanyakun/hive/internal/store"
)

func startTestDaemon(t *testing.T) (config.HomePaths, *Server, *Client) {
	t.Helper()
	// CRITICAL on macOS: use short /tmp/hive-* path so Unix Domain Socket stays well under 104 bytes!
	shortDir, err := os.MkdirTemp("/tmp", "hive-*")
	if err != nil {
		t.Fatalf("MkdirTemp /tmp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortDir) })
	t.Setenv("HIVE_HOME", shortDir)

	paths := config.HomePathsFromRoot(shortDir)
	st, err := store.Open(paths.DBPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	srv := NewServer(paths, st)
	srv.SetAutoDispatch(false)
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	t.Cleanup(srv.Stop)

	return paths, srv, NewClient(paths)
}

func initGitRepoForDaemon(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "daemon@hive.local"},
		{"config", "user.name", "Hive Daemon Test"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "main.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testTOML := `version = 1
[[roster_template]]
name = "gpt"
role = "worker"
driver = "codex"
workspace = "inherit"

[[roster_template]]
name = "verifier"
role = "verifier"
driver = "agy"
model = "gemini-4-neon-high"
workspace = "worktree"
`
	if err := os.WriteFile(filepath.Join(dir, ".hive.toml"), []byte(testTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "."},
		{"commit", "-m", "init"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	return dir
}

func TestDaemonSessionIsolationCoordMilestoneWaitAndWorktreeCleanup(t *testing.T) {
	ctx := context.Background()
	_, _, cli := startTestDaemon(t)
	repo := initGitRepoForDaemon(t)

	// Ping daemon.
	var ping PingResult
	if err := cli.Call(ctx, "daemon.ping", nil, &ping); err != nil {
		t.Fatalf("ping failed: %v", err)
	}

	// Create two isolated Hive Sessions on the same git repo.
	var resA, resB store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{Name: "sess-a", RepoRoot: repo}, &resA); err != nil {
		t.Fatalf("create sess-a: %v", err)
	}
	if err := cli.Call(ctx, "session.create", CreateSessionParams{Name: "sess-b", RepoRoot: repo}, &resB); err != nil {
		t.Fatalf("create sess-b: %v", err)
	}

	// Verify verifier worktree was physically created on disk for Session A and B in distinct paths.
	var wtA, wtB string
	for _, m := range resA.Members {
		if m.Name == "verifier" {
			wtA = m.WorktreePath
		}
	}
	for _, m := range resB.Members {
		if m.Name == "verifier" {
			wtB = m.WorktreePath
		}
	}
	if wtA == "" || wtB == "" || wtA == wtB {
		t.Fatalf("expected distinct worktree paths, got wtA=%q wtB=%q", wtA, wtB)
	}
	if _, err := os.Stat(wtA); err != nil {
		t.Fatalf("expected wtA to exist: %v", err)
	}

	// Start @coord waiting on Session A (milestone filter active).
	waitDone := make(chan WaitResult, 1)
	waitErr := make(chan error, 1)
	go func() {
		var wr WaitResult
		err := cli.Call(ctx, "board.wait", WaitParams{
			SessionID:   resA.Session.ID,
			Agent:       "coord",
			TimeoutSecs: 5,
			WakeAll:     false,
		}, &wr)
		if err != nil {
			waitErr <- err
			return
		}
		waitDone <- wr
	}()

	time.Sleep(80 * time.Millisecond)

	// 1) A DECISION post on Session B mentioning coord MUST NOT wake Session A's coord!
	var postB PostResult
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: resB.Session.ID,
		Author:    "gpt",
		Mentions:  []string{"coord"},
		Type:      "DECISION",
		Title:     "Noise from Session B",
		Body:      "must not leak to A",
	}, &postB); err != nil {
		t.Fatalf("post on B: %v", err)
	}

	// 2) A non-milestone BRIEF on Session A between gpt -> verifier MUST NOT wake Session A's coord!
	var postA1 PostResult
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: resA.Session.ID,
		Author:    "gpt",
		Mentions:  []string{"verifier"},
		Type:      "BRIEF",
		Title:     "Internal dev note",
		Body:      "still working",
	}, &postA1); err != nil {
		t.Fatalf("post A1: %v", err)
	}

	select {
	case wr := <-waitDone:
		t.Fatalf("coord on Session A woke prematurely on cross-session or non-milestone post: %+v", wr)
	case err := <-waitErr:
		t.Fatalf("wait returned unexpected error: %v", err)
	case <-time.After(150 * time.Millisecond):
		// Good: still silently waiting!
	}

	// 3) Now verifier posts a REVIEW milestone on Session A -> coord MUST wake immediately!
	startWake := time.Now()
	var postA2 PostResult
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: resA.Session.ID,
		Author:    "verifier",
		Mentions:  []string{"gpt"},
		Type:      "REVIEW",
		Verdict:   "APPROVED_FOR_ISOLATED_DRY_RUN",
		Title:     "Milestone review passed",
		Body:      "all green",
	}, &postA2); err != nil {
		t.Fatalf("post A2: %v", err)
	}

	select {
	case err := <-waitErr:
		t.Fatalf("wait failed: %v", err)
	case wr := <-waitDone:
		if wr.TimedOut || wr.Reason != "milestone_post" || wr.LatestSeq != 2 || len(wr.Posts) != 2 {
			t.Fatalf("unexpected wake result: %+v", wr)
		}
		if elapsed := time.Since(startWake); elapsed > 500*time.Millisecond {
			t.Fatalf("expected sub-500ms wake, took %v", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for coord milestone wakeup")
	}

	// 4) Offline unread immediate wake check: coord has not marked read yet, so a second board.wait returns immediate!
	var imm WaitResult
	if err := cli.Call(ctx, "board.wait", WaitParams{
		SessionID:   resA.Session.ID,
		Agent:       "coord",
		TimeoutSecs: 2,
	}, &imm); err != nil {
		t.Fatalf("immediate wait failed: %v", err)
	}
	if !imm.Immediate || imm.LatestSeq != 2 {
		t.Fatalf("expected immediate wake with seq=2, got %+v", imm)
	}

	// 5) Delete Session A cascades worktree cleanup while leaving Session B worktree intact.
	if err := cli.Call(ctx, "session.delete", SessionIDParams{SessionID: resA.Session.ID}, nil); err != nil {
		t.Fatalf("delete sess-a: %v", err)
	}
	if _, err := os.Stat(wtA); !os.IsNotExist(err) {
		t.Fatalf("expected wtA removed on session delete, stat err=%v", err)
	}
	if _, err := os.Stat(wtB); err != nil {
		t.Fatalf("expected wtB to remain intact: %v", err)
	}
}

func TestAdoptCoordExternalWorktreeProtectionAndSilentImport(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)
	srv.SetAutoDispatch(true) // Keep scheduler ON to verify import_collab triggers ZERO headless turns!
	repo := initGitRepoForDaemon(t)

	// Create an external user-managed git worktree outside HIVE_HOME/worktrees.
	extWT := filepath.Join(t.TempDir(), "external-agy-wt")
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-B", "track/agy-5m", extWT, "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("create external worktree: %v\n%s", err, string(out))
	}

	// Create an empty session (coord only).
	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "adopt-demo",
		RepoRoot:    repo,
		CoordDriver: "agy",
		Empty:       true,
	}, &created); err != nil {
		t.Fatalf("create session: %v", err)
	}
	sid := created.Session.ID

	// 1. Adopt @coord in place.
	seq354 := 354
	var coordM store.Member
	if err := cli.Call(ctx, "worker.adopt", AdoptWorkerParams{
		SessionID:       sid,
		Name:            "coord",
		Role:            "coordinator",
		Driver:          "agy",
		NativeSessionID: "conv-coord-ext-1",
		WorkspaceMode:   "readonly",
		LastReadSeq:     &seq354,
	}, &coordM); err != nil {
		t.Fatalf("adopt coord: %v", err)
	}
	if coordM.NativeSessionID != "conv-coord-ext-1" || coordM.LastReadSeq != 354 {
		t.Fatalf("unexpected adopted coord: %+v", coordM)
	}

	// 2. Adopt @agy bound to existing external worktree path + @gpt hibernated on inherit main tree.
	var agyM store.Member
	if err := cli.Call(ctx, "worker.adopt", AdoptWorkerParams{
		SessionID:       sid,
		Name:            "agy",
		Role:            "verifier",
		Driver:          "agy",
		NativeSessionID: "conv-agy-ext-2",
		WorkspaceMode:   "worktree",
		WorktreePath:    extWT,
		State:           "waiting",
		LastReadSeq:     &seq354,
	}, &agyM); err != nil {
		t.Fatalf("adopt agy external worktree: %v", err)
	}
	if agyM.BranchName != "track/agy-5m" || agyM.WorktreePath == "" {
		t.Fatalf("expected external worktree bound with branch track/agy-5m, got %+v", agyM)
	}

	seq349 := 349
	var gptM store.Member
	if err := cli.Call(ctx, "worker.adopt", AdoptWorkerParams{
		SessionID:       sid,
		Name:            "gpt",
		Role:            "worker",
		Driver:          "codex",
		NativeSessionID: "thrd-gpt-ext-3",
		WorkspaceMode:   "inherit",
		State:           "hibernated",
		StateReason:     "weekly_quota_paused",
		LastReadSeq:     &seq349,
	}, &gptM); err != nil {
		t.Fatalf("adopt gpt hibernated: %v", err)
	}
	if gptM.State != "hibernated" || gptM.LastReadSeq != 349 {
		t.Fatalf("unexpected adopted gpt: %+v", gptM)
	}

	// 3. Silent historical import: imports posts + renames session + sets lock=@agy, triggers ZERO turns.
	var imp ImportCollabResult
	if err := cli.Call(ctx, "session.import_collab", ImportCollabParams{
		SessionID: sid,
		Rename:    "polymarket-5m",
		Phase:     "MODEL_RND_5M_V5",
		Verdict:   "IN_PROGRESS",
		LockOwner: "agy",
		Posts: []store.BoardPost{
			{Seq: 1, Author: "agy", Mentions: []string{"gpt"}, Type: "BRIEF", Title: "first", Body: "body1", ReviewRound: 1, CreatedAt: 1700000001},
			{Seq: 2, Author: "agy", Mentions: []string{"coord"}, Type: "TELEMETRY", Title: "latest", Body: "body2", LockAfter: "agy", ReviewRound: 17, CreatedAt: 1700000002},
		},
		MemberCursors: map[string]int{"coord": 2, "agy": 2, "gpt": 1},
	}, &imp); err != nil {
		t.Fatalf("import_collab failed: %v", err)
	}
	if imp.ImportedPosts != 2 || imp.Session.Name != "polymarket-5m" || imp.Lease.OwnerMember != "agy" || !imp.Lease.UsesMainTree {
		t.Fatalf("unexpected import result: %+v", imp)
	}
	time.Sleep(100 * time.Millisecond)
	var evs []store.TurnEvent
	_ = cli.Call(ctx, "turn.events", ListTurnEventsParams{SessionID: sid, Limit: 10}, &evs)
	if len(evs) != 0 {
		t.Fatalf("expected ZERO headless turn events after silent import, got %d", len(evs))
	}

	// 4. Force-deleting the Hive Session MUST NEVER delete user's external worktree!
	if err := cli.Call(ctx, "session.delete", SessionIDParams{SessionID: sid, Force: true}, nil); err != nil {
		t.Fatalf("delete session with external worktree: %v", err)
	}
	if _, err := os.Stat(extWT); err != nil {
		t.Fatalf("CRITICAL: external worktree %s must remain untouched after session delete, got err=%v", extWT, err)
	}
}

func TestAttachPreservesHibernatedStateAndIsIdempotent(t *testing.T) {
	_, srv, cli := startTestDaemon(t)

	repo := initGitRepoForDaemon(t)
	ctx := context.Background()

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "attach-hibernate-test",
		RepoRoot:    repo,
		CoordDriver: "agy",
		Empty:       true,
	}, &created); err != nil {
		t.Fatalf("create session: %v", err)
	}
	sid := created.Session.ID

	var gpt store.Member
	if err := cli.Call(ctx, "worker.adopt", AdoptWorkerParams{
		SessionID:       sid,
		Name:            "gpt",
		Role:            "worker",
		Driver:          "codex",
		NativeSessionID: "thrd-hib-1",
		WorkspaceMode:   "inherit",
		State:           "hibernated",
		StateReason:     "weekly_quota_paused",
	}, &gpt); err != nil {
		t.Fatalf("adopt hibernated gpt: %v", err)
	}

	// Begin attach (legacy compatibility): co-pilot terminal never forces blocking "attached" state;
	// an explicitly hibernated member remains hibernated until human resumes it.
	var attached store.Member
	if err := cli.Call(ctx, "worker.attach_begin", AttachWorkerParams{SessionID: sid, Name: "gpt"}, &attached); err != nil {
		t.Fatalf("attach_begin: %v", err)
	}
	if attached.State != "hibernated" || attached.StateReason != "weekly_quota_paused" {
		t.Fatalf("expected hibernated state preserved on attach_begin, got: %+v", attached)
	}

	// Simulate legacy persisted `state="attached"` rows and verify self-healing migration works.
	if _, err := srv.store.SetMemberState(ctx, sid, "gpt", "attached", "prev_hibernated:weekly_quota_paused"); err != nil {
		t.Fatalf("seed legacy attached hibernated: %v", err)
	}
	var agy store.Member
	if err := cli.Call(ctx, "worker.add", AddWorkerParams{
		SessionID: sid, Name: "agy", Role: "verifier", Driver: "agy", WorkspaceMode: "inherit",
	}, &agy); err != nil {
		t.Fatalf("add agy: %v", err)
	}
	if _, err := srv.store.SetMemberState(ctx, sid, "agy", "attached", "human_attached"); err != nil {
		t.Fatalf("seed legacy attached waiting: %v", err)
	}
	migrated, err := srv.store.MigrateLegacyAttachedStates(ctx)
	if err != nil || migrated != 2 {
		t.Fatalf("expected 2 migrated rows, got %d err=%v", migrated, err)
	}
	var stAfter store.SessionStatus
	if err := cli.Call(ctx, "session.status", SessionIDParams{SessionID: sid}, &stAfter); err != nil {
		t.Fatalf("session.status: %v", err)
	}
	for _, m := range stAfter.Members {
		if m.Name == "gpt" && (m.State != "hibernated" || m.StateReason != "weekly_quota_paused") {
			t.Fatalf("expected legacy prev_hibernated gpt restored to hibernated, got %+v", m)
		}
		if m.Name == "agy" && (m.State != "waiting" || m.StateReason != "") {
			t.Fatalf("expected legacy human_attached agy restored to waiting, got %+v", m)
		}
	}

	// Calling attach_end when hibernated must be a no-op and never flip to waiting.
	var noop store.Member
	if err := cli.Call(ctx, "worker.attach_end", AttachWorkerParams{SessionID: sid, Name: "gpt"}, &noop); err != nil {
		t.Fatalf("attach_end noop: %v", err)
	}
	if noop.State != "hibernated" || noop.StateReason != "weekly_quota_paused" {
		t.Fatalf("expected noop attach_end to keep hibernated, got: %+v", noop)
	}
}

func TestCoPilotLiveTerminalAutoWakesWithoutBlockingAndRespectsManualPause(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sh PTY assertion runs on darwin/linux")
	}

	paths, srv, cli := startTestDaemon(t)
	var headlessCalls atomic.Int32
	headlessDone := make(chan int, 4)
	srv.SetDrivers(map[string]driver.Driver{
		"agy": &funcDriver{
			name: "agy",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				n := int(headlessCalls.Add(1))
				headlessDone <- n
				return &driver.TurnResult{NativeSessionID: "agy-headless-1"}, nil
			},
		},
	})
	srv.SetAutoDispatch(true)

	repo := initGitRepoForDaemon(t)
	ctx := context.Background()

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "copilot-wake-test",
		RepoRoot:    repo,
		CoordDriver: "agy",
		Empty:       true,
	}, &created); err != nil {
		t.Fatalf("create session: %v", err)
	}
	sid := created.Session.ID

	if err := cli.Call(ctx, "worker.add", AddWorkerParams{
		SessionID: sid, Name: "agy", Role: "verifier", Driver: "agy", WorkspaceMode: "inherit",
	}, nil); err != nil {
		t.Fatalf("add agy: %v", err)
	}

	// 1. Open a real interactive PTY (simulating `hive open agy` / Desktop PTY) and connect terminal bridge.
	mgr := ptyhost.NewManager()
	defer mgr.CloseAll()
	ptySess, _, err := mgr.OpenOrGet(ptyhost.SpawnOptions{
		SessionID:  sid,
		MemberName: "agy",
		Argv:       []string{"/bin/sh", "-c", `while IFS= read -r line; do printf "GOT_WAKE:%s\n" "$line"; done`},
		WorkDir:    repo,
		Cols:       120,
		Rows:       30,
	})
	if err != nil {
		t.Fatalf("open pty: %v", err)
	}
	_, outCh, unsubOut := ptySess.Subscribe()
	defer unsubOut()

	bridgeCtx, bridgeCancel := context.WithCancel(ctx)
	defer bridgeCancel()
	var wakeReceived atomic.Int32
	go RunTerminalWakeBridge(bridgeCtx, paths, TerminalBridgeParams{
		SessionID:  sid,
		MemberName: "agy",
		Source:     "test-open",
		PID:        ptySess.Info().PID,
	}, func(ev TerminalWakeEvent) {
		wakeReceived.Add(1)
		go func(prompt string) {
			_ = ptySess.InjectWakePrompt(bridgeCtx, prompt, 0)
		}(ev.Prompt)
	})

	// Wait until hived registers LiveTerminals == 1 while State remains waiting (non-blocking!).
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var st store.SessionStatus
		if err := cli.Call(ctx, "session.status", SessionIDParams{SessionID: sid}, &st); err == nil {
			for _, m := range st.Members {
				if m.Name == "agy" && m.LiveTerminals == 1 && m.State == "waiting" {
					goto bridgeReady
				}
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for agy live_terminals=1 with state=waiting")

bridgeReady:
	// 2. Post a new task mentioning @agy -> live interactive PTY must automatically receive the wake prompt + CR!
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "coord",
		Mentions:  []string{"agy"},
		Type:      "DECISION",
		Title:     "Pull 657MB archive and generate report",
		Body:      "Execute task #1 immediately",
	}, nil); err != nil {
		t.Fatalf("post #1: %v", err)
	}

	var ptyOutput strings.Builder
	readDeadline := time.After(4 * time.Second)
	for {
		select {
		case chunk := <-outCh:
			ptyOutput.Write(chunk)
			if strings.Contains(ptyOutput.String(), "GOT_WAKE:[HIVE 自动任务 #1]") {
				goto wakeVerified
			}
		case <-readDeadline:
			t.Fatalf("expected live PTY to receive auto-wake prompt, got output=%q wakeCount=%d", ptyOutput.String(), wakeReceived.Load())
		}
	}

wakeVerified:
	if headlessCalls.Load() != 0 {
		t.Fatalf("expected 0 headless turns while live terminal handled wake (zero split-brain), got %d", headlessCalls.Load())
	}

	// 3. Human explicitly pauses @agy (`paused` -> normalized to `hibernated`): new task MUST NOT wake it!
	if err := cli.Call(ctx, "worker.state", WorkerStateParams{
		SessionID: sid,
		Name:      "agy",
		State:     "paused",
		Reason:    "manual_pause",
	}, nil); err != nil {
		t.Fatalf("pause agy: %v", err)
	}
	beforePauseWake := wakeReceived.Load()
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "coord",
		Mentions:  []string{"agy"},
		Type:      "DECISION",
		Title:     "Should stay paused",
		Body:      "Must not wake while human paused",
	}, nil); err != nil {
		t.Fatalf("post #2: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	if wakeReceived.Load() != beforePauseWake || headlessCalls.Load() != 0 {
		t.Fatalf("paused member must not be woken: wake=%d->%d headless=%d", beforePauseWake, wakeReceived.Load(), headlessCalls.Load())
	}

	// 4. Close live terminal bridge & resume @agy -> LiveTerminals drops to 0 and Scheduler falls back seamlessly to headless turn!
	bridgeCancel()
	mgr.CloseAll()
	dropDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(dropDeadline) {
		if !srv.termBridge.HasLiveTerminal(sid, "agy") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if srv.termBridge.HasLiveTerminal(sid, "agy") {
		t.Fatalf("expected live terminal to unregister promptly after disconnect")
	}

	if err := cli.Call(ctx, "worker.state", WorkerStateParams{
		SessionID: sid,
		Name:      "agy",
		State:     "waiting",
	}, nil); err != nil {
		t.Fatalf("resume agy: %v", err)
	}
	select {
	case <-headlessDone:
		// Success: unread post #2 automatically woke headless scheduler after resume!
	case <-time.After(4 * time.Second):
		t.Fatalf("expected headless scheduler fallback turn after closing live terminal & resuming")
	}
}

func TestWorkerRenameAtomicPreservesLockWorktreeAndPlan(t *testing.T) {
	_, _, cli := startTestDaemon(t)

	repo := initGitRepoForDaemon(t)
	extWT := filepath.Join(t.TempDir(), "ext-wt")
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-b", "track/rename-test", extWT).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, string(out))
	}

	ctx := context.Background()
	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "rename-atomic-test",
		RepoRoot:    repo,
		CoordDriver: "agy",
		Empty:       true,
	}, &created); err != nil {
		t.Fatalf("create session: %v", err)
	}
	sid := created.Session.ID

	var agy store.Member
	if err := cli.Call(ctx, "worker.adopt", AdoptWorkerParams{
		SessionID:       sid,
		Name:            "agy",
		Role:            "verifier",
		Driver:          "agy",
		NativeSessionID: "conv-rename-1",
		WorkspaceMode:   "worktree",
		WorktreePath:    extWT,
	}, &agy); err != nil {
		t.Fatalf("adopt agy: %v", err)
	}

	// Update plan with owner="agy" and tasks["agy"].
	if err := cli.Call(ctx, "session.plan_update", PlanUpdateParams{
		SessionID: sid,
		Actor:     "coord",
		GoalTitle: "重命名原子测试",
		Tasks:     map[string]string{"agy": "核查5m策略"},
		Threads:   []store.PlanThread{{ID: "t1", Name: "验收流", Owner: "agy", Status: "in_progress"}},
	}, nil); err != nil {
		t.Fatalf("plan_update: %v", err)
	}

	// Cannot rename @coord.
	if err := cli.Call(ctx, "worker.rename", RenameWorkerParams{
		SessionID: sid,
		OldName:   "coord",
		NewName:   "boss",
	}, nil); err == nil {
		t.Fatal("expected error when renaming @coord")
	}

	// Rename @agy -> @verifier-5m.
	var renamed store.Member
	if err := cli.Call(ctx, "worker.rename", RenameWorkerParams{
		SessionID: sid,
		OldName:   "agy",
		NewName:   "verifier-5m",
	}, &renamed); err != nil {
		t.Fatalf("worker.rename failed: %v", err)
	}
	if renamed.Name != "verifier-5m" || renamed.NativeSessionID != "conv-rename-1" || renamed.WorktreePath != agy.WorktreePath {
		t.Fatalf("unexpected renamed member: %+v (orig wt=%q)", renamed, agy.WorktreePath)
	}

	var st store.SessionStatus
	if err := cli.Call(ctx, "session.status", SessionIDParams{SessionID: sid}, &st); err != nil {
		t.Fatalf("session.status: %v", err)
	}
	if st.Lease.OwnerMember != "verifier-5m" {
		t.Fatalf("expected write lease owner_member to follow rename -> verifier-5m, got %q", st.Lease.OwnerMember)
	}
	if !strings.Contains(st.Session.PlanJSON, `"owner":"verifier-5m"`) || !strings.Contains(st.Session.PlanJSON, `"verifier-5m":"核查5m策略"`) {
		t.Fatalf("expected plan_json updated with verifier-5m, got: %s", st.Session.PlanJSON)
	}
}

func TestExternalWorkspaceModeNonGitSessionAndMemberGitContext(t *testing.T) {
	_, _, cli := startTestDaemon(t)
	ctx := context.Background()

	// 1. Plain non-Git folder creates a Session cleanly with zero forced worktree.
	plainDir := t.TempDir()
	var plainSess store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "plain-folder-sess",
		RepoRoot:    plainDir,
		CoordDriver: "agy",
		Empty:       true,
	}, &plainSess); err != nil {
		t.Fatalf("create session in non-git folder failed: %v", err)
	}
	var plainGC map[string]any
	if err := cli.Call(ctx, "git.context", GitContextParams{SessionID: plainSess.Session.ID}, &plainGC); err != nil {
		t.Fatalf("git.context in non-git folder failed: %v", err)
	}
	if isGit, _ := plainGC["is_git"].(bool); isGit {
		t.Fatalf("expected is_git=false for plain folder, got %+v", plainGC)
	}

	// 2. Git repo with external linked worktree: worker.add workspace_mode=external binds without creating a new worktree,
	// and git.context follows each member's real folder & real branch!
	repo := initGitRepoForDaemon(t)
	extWT := filepath.Join(t.TempDir(), "my-linked-wt")
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-b", "track/custom-feature", extWT).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, string(out))
	}
	var gitSess store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "git-follow-test",
		RepoRoot:    repo,
		CoordDriver: "agy",
		Empty:       true,
	}, &gitSess); err != nil {
		t.Fatalf("create git session: %v", err)
	}
	var extMember store.Member
	if err := cli.Call(ctx, "worker.add", AddWorkerParams{
		SessionID:     gitSess.Session.ID,
		Name:          "ext-agy",
		Role:          "verifier",
		Driver:        "agy",
		WorkspaceMode: "external",
		WorktreePath:  extWT,
	}, &extMember); err != nil {
		t.Fatalf("worker.add external failed: %v", err)
	}
	if extMember.BranchName != "track/custom-feature" {
		t.Fatalf("expected branch track/custom-feature, got %+v", extMember)
	}

	var coordGC, extGC map[string]any
	if err := cli.Call(ctx, "git.context", GitContextParams{SessionID: gitSess.Session.ID, MemberName: "coord"}, &coordGC); err != nil {
		t.Fatalf("git.context coord: %v", err)
	}
	if err := cli.Call(ctx, "git.context", GitContextParams{SessionID: gitSess.Session.ID, MemberName: "ext-agy"}, &extGC); err != nil {
		t.Fatalf("git.context ext-agy: %v", err)
	}
	if coordGC["branch"] != "main" {
		t.Fatalf("expected coord branch=main, got %+v", coordGC)
	}
	if extGC["branch"] != "track/custom-feature" || extGC["folder_name"] != "my-linked-wt" || extGC["is_linked_worktree"] != true {
		t.Fatalf("expected ext-agy git.context to report own linked worktree branch & folder, got %+v", extGC)
	}
}

func TestSubscribeAutoReconnectResyncAndMemberBroadcasts(t *testing.T) {
	shortDir, err := os.MkdirTemp("/tmp", "hive-sync-test-*")
	if err != nil {
		t.Fatalf("MkdirTemp /tmp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortDir) })

	paths := config.HomePathsFromRoot(shortDir)
	st1, err := store.Open(paths.DBPath)
	if err != nil {
		t.Fatalf("store.Open 1: %v", err)
	}
	srv1 := NewServer(paths, st1)
	srv1.SetAutoDispatch(false)
	if err := srv1.Start(context.Background()); err != nil {
		t.Fatalf("srv1.Start: %v", err)
	}
	srv1Stopped := false
	t.Cleanup(func() {
		if !srv1Stopped {
			srv1.Stop()
			_ = st1.Close()
		}
	})

	cli := NewClient(paths)
	ctx := context.Background()
	repo := initGitRepoForDaemon(t)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "sync-reconnect-test",
		RepoRoot:    repo,
		CoordDriver: "agy",
		Empty:       true,
	}, &created); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	sid := created.Session.ID

	var agy store.Member
	if err := cli.Call(ctx, "worker.add", AddWorkerParams{
		SessionID:     sid,
		Name:          "agy",
		Role:          "worker",
		Driver:        "agy",
		WorkspaceMode: "inherit",
	}, &agy); err != nil {
		t.Fatalf("worker.add: %v", err)
	}

	subCtx, subCancel := context.WithCancel(ctx)
	defer subCancel()
	evCh := make(chan StreamEvent, 32)
	subDone := make(chan error, 1)
	go func() {
		subDone <- cli.Subscribe(subCtx, sid, func(ev StreamEvent) {
			evCh <- ev
		})
	}()

	// Wait briefly for initial subscribe ACK.
	time.Sleep(80 * time.Millisecond)

	waitForEvent := func(desc string, timeout time.Duration, match func(StreamEvent) bool) StreamEvent {
		t.Helper()
		deadline := time.After(timeout)
		for {
			select {
			case ev := <-evCh:
				if match(ev) {
					return ev
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s", desc)
			}
		}
	}

	// 1. Post #1, then board.read with mark_read=true -> must broadcast member event with LastReadSeq=1.
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "coord",
		Mentions:  []string{"agy"},
		Type:      "BRIEF",
		Title:     "Task 1",
		Body:      "hello",
	}, nil); err != nil {
		t.Fatalf("board.post #1: %v", err)
	}
	waitForEvent("post #1", 2*time.Second, func(ev StreamEvent) bool {
		return ev.Kind == "post" && ev.Post != nil && ev.Post.Seq == 1
	})

	var readPosts []store.BoardPost
	if err := cli.Call(ctx, "board.read", ReadParams{
		SessionID: sid,
		Agent:     "agy",
		SinceSeq:  0,
		MarkRead:  true,
	}, &readPosts); err != nil {
		t.Fatalf("board.read mark_read: %v", err)
	}
	waitForEvent("member broadcast after board.read", 2*time.Second, func(ev StreamEvent) bool {
		return ev.Kind == "member" && ev.Member != nil && ev.Member.Name == "agy" && ev.Member.LastReadSeq == 1
	})

	// 2. worker.checkin -> must broadcast member event with updated NativeSessionID.
	if err := cli.Call(ctx, "worker.checkin", CheckinParams{
		SessionID:       sid,
		Agent:           "agy",
		CheckinToken:    agy.CheckinToken,
		NativeSessionID: "native-sync-checkin-1",
	}, nil); err != nil {
		t.Fatalf("worker.checkin: %v", err)
	}
	waitForEvent("member broadcast after worker.checkin", 2*time.Second, func(ev StreamEvent) bool {
		return ev.Kind == "member" && ev.Member != nil && ev.Member.Name == "agy" && ev.Member.NativeSessionID == "native-sync-checkin-1"
	})

	// 3. Stop srv1 and restart srv2 on the same socket -> Subscribe must auto-reconnect with 400ms backoff and emit resync!
	srv1.Stop()
	_ = st1.Close()
	srv1Stopped = true

	time.Sleep(150 * time.Millisecond)

	st2, err := store.Open(paths.DBPath)
	if err != nil {
		t.Fatalf("store.Open 2: %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	srv2 := NewServer(paths, st2)
	srv2.SetAutoDispatch(false)
	if err := srv2.Start(context.Background()); err != nil {
		t.Fatalf("srv2.Start: %v", err)
	}
	t.Cleanup(srv2.Stop)

	resyncEv := waitForEvent("resync event after daemon restart", 3*time.Second, func(ev StreamEvent) bool {
		return ev.Kind == "resync" && ev.SessionID == sid && ev.Summary == "reconnected"
	})
	if resyncEv.TS == 0 {
		t.Fatalf("expected non-zero TS on resync event: %+v", resyncEv)
	}

	// 4. Subsequent post on srv2 flows through the reconnected Subscribe stream seamlessly!
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "agy",
		Mentions:  []string{"coord"},
		Type:      "TELEMETRY",
		Title:     "After reconnect",
		Body:      "live again",
	}, nil); err != nil {
		t.Fatalf("board.post #2: %v", err)
	}
	waitForEvent("post #2 after reconnect", 2*time.Second, func(ev StreamEvent) bool {
		return ev.Kind == "post" && ev.Post != nil && ev.Post.Seq == 2
	})

	subCancel()
	select {
	case err := <-subDone:
		if err != nil {
			t.Fatalf("expected nil error on Subscribe ctx cancel, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Subscribe did not exit promptly on ctx cancel")
	}
}
