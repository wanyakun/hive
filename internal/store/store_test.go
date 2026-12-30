package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/wanyakun/hive/internal/config"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "hive.db"))
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestMultiSessionIsolationAndMainTreeExclusivity(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	templates := config.DefaultTestTemplates()
	repo := "/tmp/fake-repo-a"

	// Create Session A: claims main working tree via template member "gpt" (inherit).
	resA, err := st.CreateSession(ctx, CreateSessionInput{
		Name:        "5m-v5",
		RepoRoot:    repo,
		CoordDriver: "agy",
		Templates:   templates,
	})
	if err != nil {
		t.Fatalf("CreateSession A: %v", err)
	}
	if !resA.Lease.UsesMainTree {
		t.Fatalf("expected Session A to claim uses_main_tree=true")
	}
	if resA.Lease.OwnerMember != "gpt" {
		t.Fatalf("expected Session A initial lock owner=gpt, got %q", resA.Lease.OwnerMember)
	}
	if len(resA.DowngradedMembers) != 0 {
		t.Fatalf("expected no downgraded members on Session A, got %v", resA.DowngradedMembers)
	}

	// Create Session B on the SAME repo: main tree is occupied by A -> template inherit MUST auto-downgrade to worktree!
	resB, err := st.CreateSession(ctx, CreateSessionInput{
		Name:        "e1-weather",
		RepoRoot:    repo,
		CoordDriver: "codex",
		Templates:   templates,
	})
	if err != nil {
		t.Fatalf("CreateSession B: %v", err)
	}
	if resB.Lease.UsesMainTree {
		t.Fatalf("expected Session B uses_main_tree=false while Session A is active")
	}
	if len(resB.DowngradedMembers) != 1 || resB.DowngradedMembers[0] != "gpt" {
		t.Fatalf("expected Session B gpt to auto-downgrade to worktree, got %v", resB.DowngradedMembers)
	}

	// Explicit manual AddMember with workspace=inherit on Session B MUST fail with ErrMainTreeOccupied.
	_, err = st.AddMember(ctx, AddMemberInput{
		SessionID:       resB.Session.ID,
		Name:            "worker-2",
		Role:            "worker",
		Driver:          "agy",
		WorkspaceMode:   "inherit",
		MaxTotalMembers: 6,
	})
	if !errors.Is(err, ErrMainTreeOccupied) {
		t.Fatalf("expected ErrMainTreeOccupied, got %v", err)
	}

	// Ambiguous ResolveSession without explicit selector MUST fail (never guess!).
	_, err = st.ResolveSession(ctx, "", repo)
	var ambErr *AmbiguousSessionError
	if !errors.As(err, &ambErr) || len(ambErr.Candidates) != 2 {
		t.Fatalf("expected AmbiguousSessionError with 2 candidates, got %v", err)
	}

	// Independent per-session board sequences: both A and B MUST start from #1 independently.
	pA1, _, err := st.CreatePost(ctx, CreatePostInput{
		SessionID:          resA.Session.ID,
		Author:             "coord",
		Mentions:           []string{"gpt"},
		Type:               "DECISION",
		Title:              "Session A post 1",
		Body:               "hello A1",
		EnforceLockHandoff: true,
	})
	if err != nil || pA1.Seq != 1 {
		t.Fatalf("expected A seq=1, got post=%+v err=%v", pA1, err)
	}
	pA2, _, err := st.CreatePost(ctx, CreatePostInput{
		SessionID:          resA.Session.ID,
		Author:             "gpt",
		Mentions:           []string{"verifier", "coord"},
		Type:               "PATCH",
		Title:              "Session A patch",
		Body:               "code ready",
		LockTo:             "verifier",
		EnforceLockHandoff: true,
	})
	if err != nil || pA2.Seq != 2 {
		t.Fatalf("expected A seq=2, got post=%+v err=%v", pA2, err)
	}

	pB1, _, err := st.CreatePost(ctx, CreatePostInput{
		SessionID:          resB.Session.ID,
		Author:             "coord",
		Mentions:           []string{"gpt"},
		Type:               "DECISION",
		Title:              "Session B post 1",
		Body:               "hello B1",
		EnforceLockHandoff: true,
	})
	if err != nil || pB1.Seq != 1 {
		t.Fatalf("expected B seq=1 (independent from A), got post=%+v err=%v", pB1, err)
	}

	// Cross-session read isolation.
	postsB, err := st.ReadPosts(ctx, ReadPostsInput{SessionID: resB.Session.ID, SinceSeq: 0, FullBody: true})
	if err != nil || len(postsB) != 1 || postsB[0].Title != "Session B post 1" {
		t.Fatalf("Session B posts leaked or wrong: %+v err=%v", postsB, err)
	}

	// Renaming Session A updates name cleanly and rejects empty or duplicate active names in same repo.
	if _, err := st.RenameSession(ctx, resA.Session.ID, "   "); err == nil {
		t.Fatalf("expected error on empty session name")
	}
	if _, err := st.RenameSession(ctx, resA.Session.ID, resB.Session.Name); err == nil {
		t.Fatalf("expected duplicate active session name error")
	}
	renamedA, err := st.RenameSession(ctx, resA.Session.ID, "session-a-renamed")
	if err != nil || renamedA.Name != "session-a-renamed" {
		t.Fatalf("RenameSession A failed: sess=%+v err=%v", renamedA, err)
	}
	if gotA, err := st.GetSession(ctx, resA.Session.ID); err != nil || gotA.Name != "session-a-renamed" {
		t.Fatalf("expected persisted renamed session A, got %+v err=%v", gotA, err)
	}

	// Archiving Session A frees main tree & resolves single active Session B cleanly.
	if err := st.ArchiveSession(ctx, resA.Session.ID); err != nil {
		t.Fatalf("ArchiveSession A: %v", err)
	}
	resolved, err := st.ResolveSession(ctx, "", repo)
	if err != nil || resolved.ID != resB.Session.ID {
		t.Fatalf("expected single active Session B after archiving A, got %+v err=%v", resolved, err)
	}

	// Deleting Session A cascades ONLY Session A, leaving Session B completely untouched.
	if err := st.DeleteSession(ctx, resA.Session.ID); err != nil {
		t.Fatalf("DeleteSession A: %v", err)
	}
	if _, err := st.GetSession(ctx, resA.Session.ID); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("expected Session A deleted, got %v", err)
	}
	statusB, err := st.GetSessionStatus(ctx, resB.Session.ID)
	if err != nil || len(statusB.Members) != 3 || len(statusB.RecentPosts) != 1 {
		t.Fatalf("expected Session B intact after deleting A, got %+v err=%v", statusB, err)
	}
}

func TestLockGovernanceAndHandoffRules(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	res, err := st.CreateSession(ctx, CreateSessionInput{
		Name:        "gov-test",
		RepoRoot:    "/tmp/fake-repo-b",
		CoordDriver: "agy",
		Templates:   config.DefaultTestTemplates(),
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := res.Session.ID

	// 1. PATCH mentioning peer verifier without --lock-to verifier MUST be rejected.
	_, _, err = st.CreatePost(ctx, CreatePostInput{
		SessionID:          sid,
		Author:             "gpt",
		Mentions:           []string{"verifier", "coord"},
		Type:               "PATCH",
		Title:              "forgot lock transfer",
		Body:               "oops",
		LockTo:             "keep",
		EnforceLockHandoff: true,
	})
	if !errors.Is(err, ErrLockViolation) {
		t.Fatalf("expected ErrLockViolation when PATCH forgets --lock-to verifier, got %v", err)
	}

	// 2. PATCH mentioning ONLY coord (hibernation solo mode) allows --lock-to keep.
	_, lease, err := st.CreatePost(ctx, CreatePostInput{
		SessionID:          sid,
		Author:             "gpt",
		Mentions:           []string{"coord"},
		Type:               "PATCH",
		Title:              "solo update",
		Body:               "ok",
		LockTo:             "keep",
		EnforceLockHandoff: true,
	})
	if err != nil || lease.OwnerMember != "gpt" {
		t.Fatalf("expected solo PATCH to succeed keeping lock=gpt, got lease=%+v err=%v", lease, err)
	}

	// 3. Coordinator CANNOT receive write lock.
	_, err = st.TransferLock(ctx, sid, "coord", "coord", "illegal")
	if !errors.Is(err, ErrLockViolation) {
		t.Fatalf("expected ErrLockViolation when transferring lock to coord, got %v", err)
	}

	// 4. Coordinator CAN transfer write lock between gpt <-> verifier (anti-deadlock).
	lease, err = st.TransferLock(ctx, sid, "coord", "verifier", "anti-deadlock handoff")
	if err != nil || lease.OwnerMember != "verifier" {
		t.Fatalf("expected coord to dispatch lock to verifier, got lease=%+v err=%v", lease, err)
	}

	// 5. REVIEW CHANGES_REQUESTED mentioning gpt without --lock-to gpt MUST fail.
	_, _, err = st.CreatePost(ctx, CreatePostInput{
		SessionID:          sid,
		Author:             "verifier",
		Mentions:           []string{"gpt", "coord"},
		Type:               "REVIEW",
		Verdict:            "CHANGES_REQUESTED",
		Title:              "found bugs",
		Body:               "fix please",
		LockTo:             "keep",
		EnforceLockHandoff: true,
	})
	if !errors.Is(err, ErrLockViolation) {
		t.Fatalf("expected ErrLockViolation when CHANGES_REQUESTED forgets --lock-to gpt, got %v", err)
	}

	// 6. Proper lock return succeeds and increments review_round to 2.
	post, lease, err := st.CreatePost(ctx, CreatePostInput{
		SessionID:          sid,
		Author:             "verifier",
		Mentions:           []string{"gpt", "coord"},
		Type:               "REVIEW",
		Verdict:            "CHANGES_REQUESTED",
		Title:              "found bugs",
		Body:               "fix please",
		LockTo:             "gpt",
		EnforceLockHandoff: true,
	})
	if err != nil || lease.OwnerMember != "gpt" || post.ReviewRound != 2 {
		t.Fatalf("expected proper lock return + round=2, got post=%+v lease=%+v err=%v", post, lease, err)
	}
}

func TestAddMemberInitialLastReadSeqDefaultAndOverride(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	res, err := st.CreateSession(ctx, CreateSessionInput{
		Name:        "cursor-align-test",
		RepoRoot:    "/tmp/fake-repo-cursor",
		CoordDriver: "agy",
		Empty:       true,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := res.Session.ID

	// Empty session: newly added member defaults to LastReadSeq == 0.
	mEmpty, err := st.AddMember(ctx, AddMemberInput{
		SessionID:       sid,
		Name:            "early-worker",
		Role:            "worker",
		Driver:          "agy",
		WorkspaceMode:   "worktree",
		MaxTotalMembers: 8,
	})
	if err != nil {
		t.Fatalf("AddMember on empty session: %v", err)
	}
	if mEmpty.LastReadSeq != 0 {
		t.Fatalf("expected LastReadSeq=0 on empty session, got %d", mEmpty.LastReadSeq)
	}

	// Seed 5 historical posts (#1..#5).
	for i := 1; i <= 5; i++ {
		if _, _, err := st.CreatePost(ctx, CreatePostInput{
			SessionID: sid,
			Author:    "coord",
			Type:      "TELEMETRY",
			Title:     fmt.Sprintf("history #%d", i),
			Body:      fmt.Sprintf("historical body %d", i),
		}); err != nil {
			t.Fatalf("CreatePost #%d: %v", i, err)
		}
	}

	// Default AddMember aligns LastReadSeq to current board head (5).
	mDefault, err := st.AddMember(ctx, AddMemberInput{
		SessionID:       sid,
		Name:            "late-worker",
		Role:            "worker",
		Driver:          "agy",
		WorkspaceMode:   "worktree",
		MaxTotalMembers: 8,
	})
	if err != nil {
		t.Fatalf("AddMember default cursor: %v", err)
	}
	if mDefault.LastReadSeq != 5 {
		t.Fatalf("expected default LastReadSeq=5, got %d", mDefault.LastReadSeq)
	}
	persisted, err := st.GetMember(ctx, sid, "late-worker")
	if err != nil || persisted.LastReadSeq != 5 {
		t.Fatalf("expected persisted LastReadSeq=5, got %+v err=%v", persisted, err)
	}

	// Post #6 arrives after late-worker joined -> unread query returns ONLY #6.
	if _, _, err := st.CreatePost(ctx, CreatePostInput{
		SessionID: sid,
		Author:    "coord",
		Mentions:  []string{"late-worker"},
		Type:      "BRIEF",
		Title:     "birth brief #6",
		Body:      "only this should be unread",
	}); err != nil {
		t.Fatalf("CreatePost #6: %v", err)
	}
	unreadLate, err := st.ReadPosts(ctx, ReadPostsInput{
		SessionID: sid,
		Agent:     "late-worker",
		SinceSeq:  persisted.LastReadSeq,
	})
	if err != nil || len(unreadLate) != 1 || unreadLate[0].Seq != 6 {
		t.Fatalf("expected only post #6 unread for late-worker, got %+v err=%v", unreadLate, err)
	}

	// Explicit InitialLastReadSeq=0 overrides default board head alignment.
	zero := 0
	mOverride, err := st.AddMember(ctx, AddMemberInput{
		SessionID:          sid,
		Name:               "full-history-worker",
		Role:               "verifier",
		Driver:             "agy",
		WorkspaceMode:      "readonly",
		MaxTotalMembers:    8,
		InitialLastReadSeq: &zero,
	})
	if err != nil {
		t.Fatalf("AddMember override cursor=0: %v", err)
	}
	if mOverride.LastReadSeq != 0 {
		t.Fatalf("expected overridden LastReadSeq=0, got %d", mOverride.LastReadSeq)
	}
	unreadFull, err := st.ReadPosts(ctx, ReadPostsInput{
		SessionID: sid,
		Agent:     "full-history-worker",
		SinceSeq:  mOverride.LastReadSeq,
	})
	if err != nil || len(unreadFull) != 6 {
		t.Fatalf("expected all 6 posts unread when InitialLastReadSeq=0, got len=%d err=%v", len(unreadFull), err)
	}
}

func TestFinishTurnPreservesAllResourceCircuitBreakerReasons(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	res, err := st.CreateSession(ctx, CreateSessionInput{
		Name:        "breaker-preserve",
		RepoRoot:    t.TempDir(),
		CoordDriver: "agy",
		Empty:       true,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := res.Session.ID

	reasons := []string{
		"oom_circuit_breaker",
		"swap_pressure_guard",
		"low_disk_swap_guard",
	}

	for i, reason := range reasons {
		memberName := fmt.Sprintf("worker-%d", i)
		if _, err := st.AddMember(ctx, AddMemberInput{
			SessionID:       sid,
			Name:            memberName,
			Role:            "worker",
			Driver:          "codex",
			WorkspaceMode:   "worktree",
			MaxTotalMembers: 8,
		}); err != nil {
			t.Fatalf("AddMember %s: %v", memberName, err)
		}

		turn, err := st.StartTurn(ctx, StartTurnInput{
			SessionID:  sid,
			MemberName: memberName,
			TriggerSeq: 1,
			Driver:     "codex",
		})
		if err != nil {
			t.Fatalf("StartTurn %s: %v", memberName, err)
		}

		// Watchdog persists failed(<breaker_reason>) first.
		_, memAfterBreaker, err := st.FinishTurn(ctx, FinishTurnInput{
			SessionID:       sid,
			TurnID:          turn.ID,
			MemberName:      memberName,
			Status:          "error",
			ErrorMsg:        "tripped " + reason,
			NextMemberState: "failed",
			StateReason:     reason,
		})
		if err != nil {
			t.Fatalf("FinishTurn breaker (%s): %v", reason, err)
		}
		if memAfterBreaker.State != "failed" || memAfterBreaker.StateReason != reason {
			t.Fatalf("expected failed(%s), got %+v", reason, memAfterBreaker)
		}

		// Concurrent FinishTurn from scheduler unwind with turn_error must NOT clobber the breaker reason!
		_, memAfterTurnErr, err := st.FinishTurn(ctx, FinishTurnInput{
			SessionID:       sid,
			TurnID:          turn.ID,
			MemberName:      memberName,
			Status:          "error",
			ErrorMsg:        "signal: killed",
			NextMemberState: "failed",
			StateReason:     "turn_error",
		})
		if err != nil {
			t.Fatalf("FinishTurn concurrent turn_error (%s): %v", reason, err)
		}
		if memAfterTurnErr.State != "failed" || memAfterTurnErr.StateReason != reason {
			t.Fatalf("FinishTurn clobbered %s with turn_error: got state=%q reason=%q",
				reason, memAfterTurnErr.State, memAfterTurnErr.StateReason)
		}

		// Concurrent FinishTurn with cancelled/waiting must also NOT clobber the breaker reason!
		_, memAfterCancel, err := st.FinishTurn(ctx, FinishTurnInput{
			SessionID:       sid,
			TurnID:          turn.ID,
			MemberName:      memberName,
			Status:          "cancelled",
			ErrorMsg:        "turn cancelled",
			NextMemberState: "waiting",
			StateReason:     "",
		})
		if err != nil {
			t.Fatalf("FinishTurn concurrent cancelled (%s): %v", reason, err)
		}
		if memAfterCancel.State != "failed" || memAfterCancel.StateReason != reason {
			t.Fatalf("FinishTurn clobbered %s with waiting: got state=%q reason=%q",
				reason, memAfterCancel.State, memAfterCancel.StateReason)
		}
	}
}

func TestSoloSessionModeAndSubRepos(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	repo := t.TempDir()

	subRepos := []SubRepoSpec{
		{Name: "api-py", Path: filepath.Join(repo, "api-py"), IsGit: true, BaseBranch: "main", IsolationMode: "none", EffectivePath: filepath.Join(repo, "api-py")},
		{Name: "web-app", Path: filepath.Join(repo, "web-app"), IsGit: true, BaseBranch: "main", IsolationMode: "branch", TargetBranch: "feat/v2", EffectivePath: filepath.Join(repo, "web-app")},
	}

	res1, err := st.CreateSession(ctx, CreateSessionInput{
		Name:        "solo-1",
		RepoRoot:    repo,
		Mode:        "solo",
		SubRepos:    subRepos,
		CoordDriver: "agy",
	})
	if err != nil {
		t.Fatalf("CreateSession solo-1: %v", err)
	}
	if !res1.Session.IsSolo() || len(res1.Members) != 1 || res1.Members[0].Name != "agy" || res1.Members[0].WorkspaceMode != "inherit" {
		t.Fatalf("unexpected solo-1 result: %+v members=%+v", res1.Session, res1.Members)
	}
	if res1.Lease.UsesMainTree {
		t.Fatalf("solo session must not hold exclusive main tree lease")
	}

	// Multiple solo sessions in the same repo_root must coexist without ErrMainTreeOccupied or downgrade.
	res2, err := st.CreateSession(ctx, CreateSessionInput{
		Name:        "solo-2",
		RepoRoot:    repo,
		Mode:        "solo",
		CoordDriver: "claude",
	})
	if err != nil {
		t.Fatalf("CreateSession solo-2: %v", err)
	}
	if !res2.Session.IsSolo() || len(res2.Members) != 1 || res2.Members[0].Name != "claude" {
		t.Fatalf("unexpected solo-2 result: %+v members=%+v", res2.Session, res2.Members)
	}

	got, err := st.GetSession(ctx, res1.Session.ID)
	if err != nil {
		t.Fatalf("GetSession solo-1: %v", err)
	}
	if !got.IsSolo() || len(got.SubRepos) != 2 {
		t.Fatalf("expected persisted solo mode and 2 sub_repos, got mode=%q sub_repos=%+v", got.Mode, got.SubRepos)
	}
	extra := got.EffectiveExtraDirs(repo)
	if len(extra) != 2 {
		t.Fatalf("expected 2 effective extra dirs, got %v", extra)
	}
}
