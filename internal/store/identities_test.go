package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestThreeTierIdentityNamingAndValidation(t *testing.T) {
	pidA := ProjectIDForRoot("/tmp/repo-alpha")
	pidA2 := ProjectIDForRoot("/tmp/repo-alpha/")
	pidB := ProjectIDForRoot("/tmp/repo-beta")

	if !strings.HasPrefix(pidA, ProjectIDPrefix) || len(pidA) != len(ProjectIDPrefix)+12 {
		t.Fatalf("unexpected project_id format: %q", pidA)
	}
	if pidA != pidA2 {
		t.Fatalf("project_id should be deterministic across trailing slashes: %q vs %q", pidA, pidA2)
	}
	if pidA == pidB {
		t.Fatalf("different projects must have distinct project_ids: %q", pidA)
	}

	key := AgentSessionKey("antigravity", "d78d966d-a882-4a1c-856c-4acb3381ba05")
	if key != "as_agy_d78d966d-a882-4a1c-856c-4acb3381ba05" {
		t.Fatalf("unexpected agent_session_key: %q", key)
	}
	// Passing an already-prefixed key should not double-prefix.
	if got := AgentSessionKey("agy", key); got != key {
		t.Fatalf("double-prefixed agent_session_key: %q", got)
	}

	if err := ValidateNativeSessionID("hs_20270102_abcdef"); !errors.Is(err, ErrInvalidCheckin) {
		t.Fatalf("expected hs_* to be rejected as native_session_id, got %v", err)
	}
	if err := ValidateNativeSessionID("prj_123456789abc"); !errors.Is(err, ErrInvalidCheckin) {
		t.Fatalf("expected prj_* to be rejected as native_session_id, got %v", err)
	}
	if err := ValidateNativeSessionID("d78d966d-a882-4a1c-856c-4acb3381ba05"); err != nil {
		t.Fatalf("expected valid UUID to pass, got %v", err)
	}
}

func TestAgentSessionBindingsPreventCrossProjectConflict(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "hive.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	repoA := filepath.Join(t.TempDir(), "proj-a")
	repoB := filepath.Join(t.TempDir(), "proj-b")
	resA, err := st.CreateSession(ctx, CreateSessionInput{Name: "sess-a", RepoRoot: repoA, CoordDriver: "agy"})
	if err != nil {
		t.Fatalf("CreateSession A: %v", err)
	}
	resB, err := st.CreateSession(ctx, CreateSessionInput{Name: "sess-b", RepoRoot: repoB, CoordDriver: "agy"})
	if err != nil {
		t.Fatalf("CreateSession B: %v", err)
	}

	if resA.Session.ProjectID == "" || resA.Session.ProjectID == resB.Session.ProjectID {
		t.Fatalf("expected distinct project IDs, got A=%q B=%q", resA.Session.ProjectID, resB.Session.ProjectID)
	}

	// 1. Member checkin claims global binding.
	if err := st.CheckinNativeSession(ctx, resA.Session.ID, "coord", "", "uuid-shared-001"); err != nil {
		t.Fatalf("checkin A coord: %v", err)
	}

	// 2. Different project's member cannot hijack the same native session ID.
	if err := st.CheckinNativeSession(ctx, resB.Session.ID, "coord", "", "uuid-shared-001"); !errors.Is(err, ErrSessionBindingConflict) {
		t.Fatalf("expected ErrSessionBindingConflict for cross-project member hijack, got %v", err)
	}

	// 3. Standalone tab cannot hijack member's native session ID.
	if _, err := st.ClaimAgentSessionBinding(ctx, ClaimAgentSessionInput{
		Driver:          "agy",
		NativeSessionID: "uuid-shared-001",
		HiveSessionID:   resB.Session.ID,
		OwnerKind:       "standalone_tab",
		OwnerID:         "ht_11223344",
		WorkDir:         repoB,
	}); !errors.Is(err, ErrSessionBindingConflict) {
		t.Fatalf("expected ErrSessionBindingConflict for standalone tab hijacking member, got %v", err)
	}

	// 4. Standalone tab claims its own fresh native session ID; member cannot hijack it.
	b, err := st.ClaimAgentSessionBinding(ctx, ClaimAgentSessionInput{
		Driver:          "codex",
		NativeSessionID: "codex-tab-999",
		HiveSessionID:   resB.Session.ID,
		OwnerKind:       "standalone_tab",
		OwnerID:         "ht_aabbccdd",
		WorkDir:         repoB,
	})
	if err != nil {
		t.Fatalf("claim standalone tab: %v", err)
	}
	if b.AgentSessionKey != "as_codex_codex-tab-999" || b.ProjectID != resB.Session.ProjectID {
		t.Fatalf("unexpected binding metadata: %+v", b)
	}
	// Idempotent re-claim by same owner succeeds.
	if _, err := st.ClaimAgentSessionBinding(ctx, ClaimAgentSessionInput{
		Driver:          "codex",
		NativeSessionID: "codex-tab-999",
		HiveSessionID:   resB.Session.ID,
		OwnerKind:       "standalone_tab",
		OwnerID:         "ht_aabbccdd",
		WorkDir:         repoB,
	}); err != nil {
		t.Fatalf("expected idempotent re-claim to succeed, got %v", err)
	}
	// Another member trying to bind the standalone tab's native session fails.
	if err := st.BindNativeSessionID(ctx, resB.Session.ID, "coord", "codex-tab-999"); !errors.Is(err, ErrSessionBindingConflict) {
		t.Fatalf("expected ErrSessionBindingConflict when member claims standalone tab session, got %v", err)
	}

	// 5. DeleteSession cleans up its bindings cleanly.
	if err := st.DeleteSession(ctx, resB.Session.ID); err != nil {
		t.Fatalf("DeleteSession B: %v", err)
	}
	if _, err := st.LookupAgentSessionBinding(ctx, "codex", "codex-tab-999"); !errors.Is(err, ErrMemberNotFound) {
		t.Fatalf("expected deleted session's binding to be removed, got %v", err)
	}
}

func TestPersistentMembersNeverKeepTTLAndMigrationCleansLegacyRows(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "hive.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	repo := filepath.Join(t.TempDir(), "repo")
	res, err := st.CreateSession(ctx, CreateSessionInput{Name: "ttl-test", RepoRoot: repo, CoordDriver: "agy"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	exp := time.Now().Unix() + 60
	pm, err := st.AddMember(ctx, AddMemberInput{
		SessionID:     res.Session.ID,
		Name:          "dev-persist",
		Role:          "worker",
		Driver:        "agy",
		WorkspaceMode: "worktree",
		CreatedBy:     "coord",
		Lifecycle:     "persistent",
		TTLExpiresAt:  &exp,
	})
	if err != nil {
		t.Fatalf("AddMember persistent: %v", err)
	}
	if pm.TTLExpiresAt != nil {
		t.Fatalf("persistent member must NEVER retain ttl_expires_at, got %v", *pm.TTLExpiresAt)
	}

	em, err := st.AddMember(ctx, AddMemberInput{
		SessionID:     res.Session.ID,
		Name:          "probe-ephemeral",
		Role:          "worker",
		Driver:        "agy",
		WorkspaceMode: "readonly",
		CreatedBy:     "coord",
		Lifecycle:     "ephemeral",
		TTLExpiresAt:  &exp,
	})
	if err != nil {
		t.Fatalf("AddMember ephemeral: %v", err)
	}
	if em.TTLExpiresAt == nil || *em.TTLExpiresAt != exp {
		t.Fatalf("ephemeral member should preserve ttl_expires_at=%d, got %v", exp, em.TTLExpiresAt)
	}

	// Simulate legacy DB dirty row: forcibly inject a past ttl_expires_at on persistent member.
	if _, err := st.db.ExecContext(ctx, `UPDATE members SET ttl_expires_at = ? WHERE session_id = ? AND name = ?`,
		time.Now().Unix()-100, res.Session.ID, "dev-persist"); err != nil {
		t.Fatalf("inject legacy ttl: %v", err)
	}
	_ = st.Close()

	// Re-opening Store must automatically clear legacy persistent TTLs while keeping ephemeral TTLs intact.
	st2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("re-Open: %v", err)
	}
	defer st2.Close()

	pmAfter, err := st2.GetMember(ctx, res.Session.ID, "dev-persist")
	if err != nil {
		t.Fatalf("GetMember persistent: %v", err)
	}
	if pmAfter.TTLExpiresAt != nil {
		t.Fatalf("expected startup migration to clear legacy persistent TTL, got %v", *pmAfter.TTLExpiresAt)
	}
	emAfter, err := st2.GetMember(ctx, res.Session.ID, "probe-ephemeral")
	if err != nil {
		t.Fatalf("GetMember ephemeral: %v", err)
	}
	if emAfter.TTLExpiresAt == nil || *emAfter.TTLExpiresAt != exp {
		t.Fatalf("ephemeral member TTL must not be cleared by migration, got %v", emAfter.TTLExpiresAt)
	}
}
