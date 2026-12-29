package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestLegacySchemaMigrationIdempotent(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy-hive.db")

	// 1. Construct a legacy v1 SQLite database manually with single-column write_leases PK,
	// narrow members.driver CHECK, and legacy board_posts without PROGRESS or new columns.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy sqlite: %v", err)
	}
	legacyDDL := `
PRAGMA foreign_keys=ON;
CREATE TABLE hive_sessions (
    id             TEXT PRIMARY KEY,
    name           TEXT NOT NULL,
    repo_root      TEXT NOT NULL,
    phase          TEXT NOT NULL DEFAULT 'PLANNING',
    verdict        TEXT NOT NULL DEFAULT 'IN_PROGRESS',
    plan_json      TEXT NOT NULL DEFAULT '{}',
    status         TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'archived')),
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL
);
CREATE TABLE members (
    session_id         TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    name               TEXT NOT NULL,
    role               TEXT NOT NULL CHECK (role IN ('coordinator', 'worker', 'verifier', 'monitor')),
    driver             TEXT NOT NULL CHECK (driver IN ('agy', 'codex', 'claude')),
    model              TEXT NOT NULL DEFAULT '',
    native_session_id  TEXT UNIQUE,
    checkin_token      TEXT NOT NULL DEFAULT '',
    workspace_mode     TEXT NOT NULL CHECK (workspace_mode IN ('readonly', 'inherit', 'worktree')),
    worktree_path      TEXT NOT NULL DEFAULT '',
    branch_name        TEXT NOT NULL DEFAULT '',
    state              TEXT NOT NULL DEFAULT 'waiting'
                       CHECK (state IN ('waiting', 'working', 'hibernated', 'attached', 'failed', 'killed')),
    state_reason       TEXT NOT NULL DEFAULT '',
    last_read_seq      INTEGER NOT NULL DEFAULT 0,
    active_turn_id     TEXT NOT NULL DEFAULT '',
    active_turn_pid    INTEGER NOT NULL DEFAULT 0,
    created_by         TEXT NOT NULL DEFAULT 'human' CHECK (created_by IN ('human', 'coord', 'template')),
    ttl_expires_at     INTEGER,
    last_heartbeat_at  INTEGER NOT NULL,
    created_at         INTEGER NOT NULL,
    PRIMARY KEY (session_id, name)
);
CREATE TABLE board_posts (
    session_id    TEXT NOT NULL REFERENCES hive_sessions(id) ON DELETE CASCADE,
    seq           INTEGER NOT NULL,
    author        TEXT NOT NULL,
    mentions_json TEXT NOT NULL DEFAULT '[]',
    type          TEXT NOT NULL CHECK (type IN (
                      'BRIEF', 'PATCH', 'REVIEW', 'TELEMETRY',
                      'DECISION', 'QUESTION', 'HUMAN_STEER', 'SYSTEM_ALERT'
                  )),
    title         TEXT NOT NULL,
    body          TEXT NOT NULL,
    verdict       TEXT NOT NULL DEFAULT '',
    commit_sha    TEXT NOT NULL DEFAULT '',
    lock_after    TEXT NOT NULL DEFAULT '',
    review_round  INTEGER NOT NULL DEFAULT 1,
    created_at    INTEGER NOT NULL,
    PRIMARY KEY (session_id, seq)
);
CREATE TABLE write_leases (
    session_id     TEXT PRIMARY KEY REFERENCES hive_sessions(id) ON DELETE CASCADE,
    repo_root      TEXT NOT NULL,
    uses_main_tree INTEGER NOT NULL DEFAULT 0 CHECK (uses_main_tree IN (0, 1)),
    owner_member   TEXT NOT NULL DEFAULT '',
    holder_pid     INTEGER NOT NULL DEFAULT 0,
    status         TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'stale_alert', 'released')),
    updated_at     INTEGER NOT NULL
);
CREATE UNIQUE INDEX idx_main_tree_exclusive
    ON write_leases(repo_root) WHERE uses_main_tree = 1 AND status != 'released';
`
	if _, err := rawDB.Exec(legacyDDL); err != nil {
		t.Fatalf("create legacy schema: %v", err)
	}
	now := time.Now().Unix()
	if _, err := rawDB.Exec(`INSERT INTO hive_sessions (id, name, repo_root, phase, verdict, plan_json, status, created_at, updated_at) VALUES ('hs_legacy_1', 'legacy-sess', '/tmp/legacy-repo', 'EXEC', 'IN_PROGRESS', '{}', 'active', ?, ?)`, now, now); err != nil {
		t.Fatalf("insert legacy session: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO members (session_id, name, role, driver, workspace_mode, state, last_heartbeat_at, created_at) VALUES ('hs_legacy_1', 'coord', 'coordinator', 'agy', 'readonly', 'waiting', ?, ?)`, now, now); err != nil {
		t.Fatalf("insert legacy coord: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO members (session_id, name, role, driver, workspace_mode, state, last_heartbeat_at, created_at) VALUES ('hs_legacy_1', 'gpt', 'worker', 'codex', 'inherit', 'waiting', ?, ?)`, now, now); err != nil {
		t.Fatalf("insert legacy gpt: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO write_leases (session_id, repo_root, uses_main_tree, owner_member, holder_pid, status, updated_at) VALUES ('hs_legacy_1', '/tmp/legacy-repo', 1, 'gpt', 0, 'active', ?)`, now); err != nil {
		t.Fatalf("insert legacy lease: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO board_posts (session_id, seq, author, mentions_json, type, title, body, lock_after, created_at) VALUES ('hs_legacy_1', 1, 'coord', '["gpt"]', 'BRIEF', 'Legacy brief', 'keep me intact', 'gpt', ?)`, now); err != nil {
		t.Fatalf("insert legacy post: %v", err)
	}
	_ = rawDB.Close()

	// 2. Open with upgraded Store -> triggers automatic migrations.
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open migrated store: %v", err)
	}

	// Verify all legacy records survived intact.
	sess, err := st.GetSession(ctx, "hs_legacy_1")
	if err != nil || sess.Name != "legacy-sess" || sess.Mode != "team" {
		t.Fatalf("legacy session damaged: %+v err=%v", sess, err)
	}
	lease, err := st.GetLease(ctx, "hs_legacy_1")
	if err != nil || lease.OwnerMember != "gpt" || !lease.UsesMainTree {
		t.Fatalf("legacy lease damaged: %+v err=%v", lease, err)
	}
	posts, err := st.ReadPosts(ctx, ReadPostsInput{SessionID: "hs_legacy_1", SinceSeq: 0, FullBody: true})
	if err != nil || len(posts) != 1 || posts[0].Title != "Legacy brief" {
		t.Fatalf("legacy posts damaged: %+v err=%v", posts, err)
	}

	// Verify write_leases PK now has 2 columns (session_id, repo_root) and allows sub-repo lease rows.
	cols, err := inspectTableColumns(st.db, "write_leases")
	if err != nil {
		t.Fatalf("inspect write_leases: %v", err)
	}
	pkCount := 0
	for _, c := range cols {
		if c.pk > 0 {
			pkCount++
		}
	}
	if pkCount != 2 {
		t.Fatalf("expected composite 2-column PK on write_leases, got pkCount=%d cols=%+v", pkCount, cols)
	}

	// Verify new drivers ('gemini', 'opencode', 'acp') and PrimaryRepo/RemotePeer columns work.
	for _, drv := range []string{"gemini", "opencode", "acp"} {
		m, err := st.AddMember(ctx, AddMemberInput{
			SessionID:       "hs_legacy_1",
			Name:            "w-" + drv,
			Role:            "worker",
			Driver:          drv,
			WorkspaceMode:   "worktree",
			MaxTotalMembers: 10,
			PrimaryRepo:     "/tmp/legacy-sub-" + drv,
			RemotePeer:      "peer-" + drv,
		})
		if err != nil {
			t.Fatalf("AddMember with migrated driver %q failed: %v", drv, err)
		}
		if m.PrimaryRepo != "/tmp/legacy-sub-"+drv || m.RemotePeer != "peer-"+drv {
			t.Fatalf("expected primary_repo/remote_peer persisted, got %+v", m)
		}
	}

	// Verify PROGRESS post type and new board_posts columns work.
	prog, _, err := st.CreatePost(ctx, CreatePostInput{
		SessionID: "hs_legacy_1",
		Author:    "gpt",
		Type:      "PROGRESS",
		Title:     "step 1/3",
		Body:      "working silently",
	})
	if err != nil || !prog.Silent || prog.Seq != 2 {
		t.Fatalf("expected PROGRESS silent post #2, got %+v err=%v", prog, err)
	}

	// Verify session_triggers table works immediately.
	trg, err := st.CreateTrigger(ctx, Trigger{
		SessionID: "hs_legacy_1",
		Kind:      "condition",
		Name:      "ci-check",
		Expr:      "test -f /tmp/done",
	})
	if err != nil || trg.ID == "" {
		t.Fatalf("CreateTrigger after migration failed: %v", err)
	}

	_ = st.Close()

	// 3. Re-open to verify 100% idempotency on already-migrated database.
	st2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("re-Open migrated store failed: %v", err)
	}
	defer st2.Close()
	leases, err := st2.ListLeases(ctx, "hs_legacy_1")
	if err != nil || len(leases) != 4 {
		t.Fatalf("expected 4 leases (1 primary + 3 sub-repos), got %d err=%v", len(leases), err)
	}
}

func TestMultiRepoWriteLeasesParallelAndIsolation(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	root := t.TempDir()
	apiDir := filepath.Join(root, "api-py")
	iosDir := filepath.Join(root, "ios")
	webDir := filepath.Join(root, "web")

	res, err := st.CreateSession(ctx, CreateSessionInput{
		Name:        "multi-repo",
		RepoRoot:    root,
		Mode:        "team",
		CoordDriver: "agy",
		SubRepos: []SubRepoSpec{
			{Name: "api-py", Path: apiDir, IsGit: true, EffectivePath: apiDir},
			{Name: "ios", Path: iosDir, IsGit: true, EffectivePath: iosDir},
		},
		Empty: true,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := res.Session.ID

	// ListSessions must NOT duplicate rows despite 3 write_leases rows.
	listed, err := st.ListSessions(ctx, root, false)
	if err != nil || len(listed) != 1 {
		t.Fatalf("expected exactly 1 session from ListSessions, got %d err=%v", len(listed), err)
	}

	leases, err := st.ListLeases(ctx, sid)
	if err != nil || len(leases) != 3 {
		t.Fatalf("expected 3 initialized leases (root + api-py + ios), got %+v err=%v", leases, err)
	}

	// Add @py bound to api-py and @ios bound to ios -> auto-claims each sub-repo lock independently.
	pyMem, err := st.AddMember(ctx, AddMemberInput{
		SessionID:       sid,
		Name:            "py",
		Role:            "worker",
		Driver:          "codex",
		WorkspaceMode:   "worktree",
		MaxTotalMembers: 8,
		PrimaryRepo:     "api-py",
	})
	if err != nil || pyMem.PrimaryRepo != "api-py" {
		t.Fatalf("AddMember py: %+v err=%v", pyMem, err)
	}
	iosMem, err := st.AddMember(ctx, AddMemberInput{
		SessionID:       sid,
		Name:            "ios",
		Role:            "worker",
		Driver:          "claude",
		WorkspaceMode:   "worktree",
		MaxTotalMembers: 8,
		PrimaryRepo:     "ios",
		RemotePeer:      "mac-studio",
	})
	if err != nil || iosMem.PrimaryRepo != "ios" || iosMem.RemotePeer != "mac-studio" {
		t.Fatalf("AddMember ios: %+v err=%v", iosMem, err)
	}
	_, err = st.AddMember(ctx, AddMemberInput{
		SessionID:       sid,
		Name:            "py-rev",
		Role:            "verifier",
		Driver:          "agy",
		WorkspaceMode:   "worktree",
		MaxTotalMembers: 8,
		PrimaryRepo:     "api-py",
	})
	if err != nil {
		t.Fatalf("AddMember py-rev: %v", err)
	}

	apiLease, err := st.GetRepoLease(ctx, sid, "api-py")
	if err != nil || apiLease.OwnerMember != "py" {
		t.Fatalf("expected api-py lease owner=py, got %+v err=%v", apiLease, err)
	}
	iosLease, err := st.GetRepoLease(ctx, sid, iosDir)
	if err != nil || iosLease.OwnerMember != "ios" {
		t.Fatalf("expected ios lease owner=ios, got %+v err=%v", iosLease, err)
	}

	// @py PATCH mentioning same-repo peer @py-rev without --lock-to py-rev MUST fail.
	_, _, err = st.CreatePost(ctx, CreatePostInput{
		SessionID:          sid,
		Author:             "py",
		Mentions:           []string{"py-rev"},
		Type:               "PATCH",
		Title:              "api patch missing lock handoff",
		Body:               "forgot lock",
		LockTo:             "keep",
		EnforceLockHandoff: true,
	})
	if !errors.Is(err, ErrLockViolation) {
		t.Fatalf("expected ErrLockViolation when @py forgets api-py lock transfer to @py-rev, got %v", err)
	}

	// @py transfers api-py lock to @py-rev via PATCH; ios lock MUST remain owned by @ios untouched!
	pPy, lPy, err := st.CreatePost(ctx, CreatePostInput{
		SessionID:          sid,
		Author:             "py",
		Mentions:           []string{"py-rev", "coord"},
		Type:               "PATCH",
		Title:              "api-py feature ready",
		Body:               "please review",
		LockTo:             "py-rev",
		Commits:            map[string]string{"api-py": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		EnforceLockHandoff: true,
	})
	if err != nil || lPy.OwnerMember != "py-rev" || lPy.RepoRoot != apiDir || pPy.LockRepo != apiDir {
		t.Fatalf("expected api-py lock transferred to py-rev, got post=%+v lease=%+v err=%v", pPy, lPy, err)
	}

	// Parallel @ios PATCH (even mentioning @py from another sub-repo) succeeds with zero lock conflict!
	pIos, lIos, err := st.CreatePost(ctx, CreatePostInput{
		SessionID:          sid,
		Author:             "ios",
		Mentions:           []string{"py", "coord"},
		Type:               "PATCH",
		Title:              "ios parallel patch",
		Body:               "independent repo change",
		LockTo:             "keep",
		EnforceLockHandoff: true,
	})
	if err != nil || lIos.OwnerMember != "ios" || lIos.RepoRoot != iosDir || pIos.LockRepo != iosDir {
		t.Fatalf("expected parallel ios PATCH to succeed keeping ios lock, got post=%+v lease=%+v err=%v", pIos, lIos, err)
	}

	// Confirm api-py lock is still py-rev while ios lock is still ios.
	apiLeaseAfter, _ := st.GetRepoLease(ctx, sid, "api-py")
	iosLeaseAfter, _ := st.GetRepoLease(ctx, sid, "ios")
	if apiLeaseAfter.OwnerMember != "py-rev" || iosLeaseAfter.OwnerMember != "ios" {
		t.Fatalf("sub-repo locks interfered: api=%+v ios=%+v", apiLeaseAfter, iosLeaseAfter)
	}

	// TransferRepoLock by sub-repo name works & forbids coordinator target.
	if _, err := st.TransferRepoLock(ctx, sid, "api-py", "coord", "coord", "illegal"); !errors.Is(err, ErrLockViolation) {
		t.Fatalf("expected ErrLockViolation transferring api-py lock to coord, got %v", err)
	}
	reassigned, err := st.TransferRepoLock(ctx, sid, "api-py", "coord", "py", "return lock")
	if err != nil || reassigned.OwnerMember != "py" || reassigned.RepoRoot != apiDir {
		t.Fatalf("TransferRepoLock by name failed: %+v err=%v", reassigned, err)
	}

	// UpdateSessionSubRepos adds new sub-repo lease and migrates EffectivePath cleanly.
	webWT := filepath.Join(root, ".wt-web")
	if err := st.UpdateSessionSubRepos(ctx, sid, []SubRepoSpec{
		{Name: "api-py", Path: apiDir, IsGit: true, EffectivePath: apiDir},
		{Name: "ios", Path: iosDir, IsGit: true, EffectivePath: iosDir},
		{Name: "web", Path: webDir, IsGit: true, EffectivePath: webWT},
	}); err != nil {
		t.Fatalf("UpdateSessionSubRepos: %v", err)
	}
	status, err := st.GetSessionStatus(ctx, sid)
	if err != nil || len(status.Leases) != 4 {
		t.Fatalf("expected 4 leases in SessionStatus after adding web sub-repo, got %+v err=%v", status, err)
	}

	// ArchiveSession releases ALL sub-repo leases atomically.
	if err := st.ArchiveSession(ctx, sid); err != nil {
		t.Fatalf("ArchiveSession: %v", err)
	}
	archivedLeases, err := st.ListLeases(ctx, sid)
	if err != nil || len(archivedLeases) != 4 {
		t.Fatalf("ListLeases after archive: %+v err=%v", archivedLeases, err)
	}
	for _, l := range archivedLeases {
		if l.Status != "released" {
			t.Fatalf("expected all leases released after ArchiveSession, got %+v", l)
		}
	}
}

func TestPlanDAGValidationAndComputeReady(t *testing.T) {
	// 1. Valid diamond DAG.
	diamond := []PlanThread{
		{ID: "t1", Name: "Spec", Owner: "w1", Status: "in_progress"},
		{ID: "t2", Name: "Backend", Owner: "w2", Status: "pending", Deps: []string{"t1"}},
		{ID: "t3", Name: "Frontend", Owner: "w3", Status: "pending", Deps: []string{"t1"}},
		{ID: "t4", Name: "Integration", Owner: "w4", Status: "pending", Deps: []string{"t2", "t3"}, Deliverable: "report.md"},
	}
	if err := ValidatePlanDAG(diamond); err != nil {
		t.Fatalf("valid diamond DAG rejected: %v", err)
	}
	if ready := ComputeReadyThreads(diamond); len(ready) != 0 {
		t.Fatalf("expected 0 ready threads while t1 is in_progress, got %+v", ready)
	}

	// Complete t1 -> t2 and t3 become ready, t4 still blocked.
	diamond[0].Status = "done"
	ready1 := ComputeReadyThreads(diamond)
	if len(ready1) != 2 || ready1[0].ID != "t2" || ready1[1].ID != "t3" {
		t.Fatalf("expected [t2, t3] ready after t1 done, got %+v", ready1)
	}

	// Complete t2 while t3 is in_progress -> t4 still NOT ready.
	diamond[1].Status = "done"
	diamond[2].Status = "in_progress"
	if ready2 := ComputeReadyThreads(diamond); len(ready2) != 0 {
		t.Fatalf("expected 0 ready threads while t3 still in_progress, got %+v", ready2)
	}

	// Complete t3 -> t4 becomes ready!
	diamond[2].Status = "done"
	ready3 := ComputeReadyThreads(diamond)
	if len(ready3) != 1 || ready3[0].ID != "t4" {
		t.Fatalf("expected [t4] ready after both t2 & t3 done, got %+v", ready3)
	}

	// 2. Reject unknown dependency.
	unknownDep := []PlanThread{
		{ID: "a", Name: "A", Status: "pending", Deps: []string{"missing"}},
	}
	if err := ValidatePlanDAG(unknownDep); !errors.Is(err, ErrInvalidPlanDAG) {
		t.Fatalf("expected ErrInvalidPlanDAG for unknown dep, got %v", err)
	}

	// 3. Reject self-cycle.
	selfCycle := []PlanThread{
		{ID: "a", Name: "A", Status: "pending", Deps: []string{"a"}},
	}
	if err := ValidatePlanDAG(selfCycle); !errors.Is(err, ErrInvalidPlanDAG) {
		t.Fatalf("expected ErrInvalidPlanDAG for self-cycle, got %v", err)
	}

	// 4. Reject 3-node cycle a -> b -> c -> a.
	triCycle := []PlanThread{
		{ID: "a", Name: "A", Status: "pending", Deps: []string{"c"}},
		{ID: "b", Name: "B", Status: "pending", Deps: []string{"a"}},
		{ID: "c", Name: "C", Status: "pending", Deps: []string{"b"}},
	}
	if err := ValidatePlanDAG(triCycle); !errors.Is(err, ErrInvalidPlanDAG) {
		t.Fatalf("expected ErrInvalidPlanDAG for 3-node cycle, got %v", err)
	}

	// 5. Reject duplicate thread IDs.
	dupID := []PlanThread{
		{ID: "a", Name: "A1", Status: "pending"},
		{ID: "a", Name: "A2", Status: "pending"},
	}
	if err := ValidatePlanDAG(dupID); !errors.Is(err, ErrInvalidPlanDAG) {
		t.Fatalf("expected ErrInvalidPlanDAG for duplicate ID, got %v", err)
	}
}

func TestDecisionCardAnswerAtomic(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	res, err := st.CreateSession(ctx, CreateSessionInput{
		Name:        "decision-test",
		RepoRoot:    t.TempDir(),
		CoordDriver: "agy",
		Empty:       true,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := res.Session.ID
	if _, err := st.AddMember(ctx, AddMemberInput{
		SessionID:       sid,
		Name:            "architect",
		Role:            "worker",
		Driver:          "codex",
		WorkspaceMode:   "worktree",
		MaxTotalMembers: 6,
	}); err != nil {
		t.Fatalf("AddMember: %v", err)
	}

	opts := []DecisionOption{
		{ID: "sqlite", Label: "SQLite WAL", Description: "零外部依赖", Recommended: true},
		{ID: "pg", Label: "PostgreSQL", Description: "支持分布式部署"},
	}

	// Post 3 decision cards to test matching by 1-based index, Option.ID, and Option.Label.
	for i, choiceInput := range []struct {
		choice   string
		wantKey  string
	}{
		{"1", "sqlite"},
		{"PG", "pg"},
		{"SQLite WAL", "sqlite"},
	} {
		q, _, err := st.CreatePost(ctx, CreatePostInput{
			SessionID: sid,
			Author:    "architect",
			Mentions:  []string{"human", "coord"},
			Type:      "QUESTION",
			Title:     "选择存储引擎",
			Body:      "请拍板数据库选型",
			Ask:       "采用哪种存储引擎？",
			Options:   opts,
		})
		if err != nil {
			t.Fatalf("CreatePost card %d: %v", i, err)
		}

		// Invalid choice must fail without mutating state.
		if _, _, _, err := st.AnswerDecisionPost(ctx, sid, q.Seq, "human", "mysql", ""); err == nil {
			t.Fatalf("expected error for invalid option 'mysql'")
		}

		updatedQ, ansPost, _, err := st.AnswerDecisionPost(ctx, sid, q.Seq, "human", choiceInput.choice, "确认执行")
		if err != nil {
			t.Fatalf("AnswerDecisionPost (%s): %v", choiceInput.choice, err)
		}
		if updatedQ.AnsweredOption != choiceInput.wantKey || updatedQ.AnsweredBySeq != ansPost.Seq {
			t.Fatalf("expected answered=%q by #%d, got %+v", choiceInput.wantKey, ansPost.Seq, updatedQ)
		}
		if ansPost.Type != "HUMAN_STEER" || ansPost.Author != "human" {
			t.Fatalf("expected HUMAN_STEER answer post, got %+v", ansPost)
		}
		if !containsString(ansPost.Mentions, "architect") || !containsString(ansPost.Mentions, "coord") {
			t.Fatalf("expected answer post to mention architect and coord, got %v", ansPost.Mentions)
		}

		// Duplicate answer must be rejected.
		if _, _, _, err := st.AnswerDecisionPost(ctx, sid, q.Seq, "human", "1", ""); err == nil {
			t.Fatalf("expected duplicate answer on #%d to fail", q.Seq)
		}

		// Re-read from SQLite to confirm persistence.
		persisted, err := st.GetPost(ctx, sid, q.Seq)
		if err != nil || persisted.AnsweredOption != choiceInput.wantKey || persisted.AnsweredBySeq != ansPost.Seq {
			t.Fatalf("persisted decision post mismatch: %+v err=%v", persisted, err)
		}
	}
}

func TestTriggersCRUDAndDueQuery(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	res, err := st.CreateSession(ctx, CreateSessionInput{
		Name:        "trigger-sess",
		RepoRoot:    t.TempDir(),
		CoordDriver: "agy",
		Empty:       true,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := res.Session.ID
	now := time.Now().Unix()

	// Create due condition trigger & future cron trigger.
	t1, err := st.CreateTrigger(ctx, Trigger{
		SessionID:    sid,
		Kind:         "condition",
		Name:         "wait-build",
		Expr:         "gh run view 123",
		IntervalSecs: 15,
		TimeoutSecs:  600,
		WakeMember:   "coord",
		WakePrompt:   "构建已完成，请验收",
		NextCheckAt:  now - 5,
	})
	if err != nil {
		t.Fatalf("CreateTrigger t1: %v", err)
	}
	if t1.Status != "active" || t1.MaxRuns != 1 || t1.ExpiresAt == 0 {
		t.Fatalf("unexpected t1 defaults: %+v", t1)
	}

	t2, err := st.CreateTrigger(ctx, Trigger{
		SessionID:   sid,
		Kind:        "cron",
		Name:        "hourly-check",
		Expr:        "0 * * * *",
		WakeMember:  "coord",
		MaxRuns:     10,
		NextCheckAt: now + 3600,
	})
	if err != nil {
		t.Fatalf("CreateTrigger t2: %v", err)
	}

	// ListDueTriggers returns ONLY t1 (t2 is in the future).
	due, err := st.ListDueTriggers(ctx, now)
	if err != nil || len(due) != 1 || due[0].ID != t1.ID {
		t.Fatalf("expected only t1 due, got %+v err=%v", due, err)
	}

	// UpdateTriggerState transitions t1 to fired.
	fired, err := st.UpdateTriggerState(ctx, t1.ID, "fired", 1, now, now+15, "exit 0")
	if err != nil || fired.Status != "fired" || fired.RunCount != 1 || fired.LastResult != "exit 0" {
		t.Fatalf("UpdateTriggerState failed: %+v err=%v", fired, err)
	}

	// ListTriggers filter by status.
	activeOnly, err := st.ListTriggers(ctx, sid, "active")
	if err != nil || len(activeOnly) != 1 || activeOnly[0].ID != t2.ID {
		t.Fatalf("expected only t2 active, got %+v err=%v", activeOnly, err)
	}

	// CancelTrigger cancels t2.
	cancelled, err := st.CancelTrigger(ctx, sid, t2.ID)
	if err != nil || cancelled.Status != "cancelled" {
		t.Fatalf("CancelTrigger failed: %+v err=%v", cancelled, err)
	}

	// Missing trigger returns ErrTriggerNotFound.
	if _, err := st.GetTrigger(ctx, sid, "trg_missing"); !errors.Is(err, ErrTriggerNotFound) {
		t.Fatalf("expected ErrTriggerNotFound, got %v", err)
	}
}
