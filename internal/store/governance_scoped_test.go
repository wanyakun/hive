package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNonGitScopedDirParallelLocksAndHierarchyConflict(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	plainRoot := t.TempDir() // Pure non-Git folder (no .git anywhere)
	if err := os.MkdirAll(filepath.Join(plainRoot, "part-a", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(plainRoot, "part-b"), 0o755); err != nil {
		t.Fatal(err)
	}

	created, err := st.CreateSession(ctx, CreateSessionInput{
		Name:        "non-git-coop",
		RepoRoot:    plainRoot,
		Mode:        "team",
		Governance:  "cooperative",
		CoordDriver: "agy",
		Empty:       true,
	})
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	sid := created.Session.ID
	if created.Session.Governance != "cooperative" {
		t.Fatalf("expected governance=cooperative, got %q", created.Session.Governance)
	}

	// Two disjoint scoped_dir workers succeed concurrently without conflict.
	mA, err := st.AddMember(ctx, AddMemberInput{
		SessionID:       sid,
		Name:            "writer-a",
		Role:            "worker",
		Driver:          "codex",
		WorkspaceMode:   "scoped_dir",
		ScopePath:       "part-a",
		CreatedBy:       "human",
		MaxTotalMembers: 8,
	})
	if err != nil {
		t.Fatalf("AddMember writer-a failed: %v", err)
	}
	if mA.ScopePath != "part-a" || mA.WorkspaceMode != "scoped_dir" {
		t.Fatalf("unexpected writer-a fields: %+v", mA)
	}

	mB, err := st.AddMember(ctx, AddMemberInput{
		SessionID:       sid,
		Name:            "writer-b",
		Role:            "worker",
		Driver:          "codex",
		WorkspaceMode:   "scoped_dir",
		ScopePath:       "part-b",
		CreatedBy:       "human",
		MaxTotalMembers: 8,
	})
	if err != nil {
		t.Fatalf("AddMember writer-b on disjoint scope failed: %v", err)
	}
	if mB.ScopePath != "part-b" {
		t.Fatalf("unexpected writer-b scope_path: %q", mB.ScopePath)
	}

	// Overlapping descendant scope (part-a/sub) must be blocked by hierarchical lease conflict.
	if _, err := st.AddMember(ctx, AddMemberInput{
		SessionID:       sid,
		Name:            "writer-overlap",
		Role:            "worker",
		Driver:          "codex",
		WorkspaceMode:   "scoped_dir",
		ScopePath:       "part-a/sub",
		CreatedBy:       "human",
		MaxTotalMembers: 8,
	}); !errors.Is(err, ErrLockViolation) {
		t.Fatalf("expected ErrLockViolation for overlapping descendant scope part-a/sub, got: %v", err)
	}

	// Path traversal outside project root must be rejected.
	if _, err := ResolveScopePath(plainRoot, "../escape"); err == nil {
		t.Fatalf("expected path traversal rejection for ../escape")
	}

	// Both disjoint scoped_dir workers can submit PATCH and REPORT in parallel in cooperative mode.
	if _, _, err := st.CreatePost(ctx, CreatePostInput{
		SessionID: sid,
		Author:    "writer-a",
		Type:      "PATCH",
		Title:     "完成 part-a 章节",
		Body:      "part-a 已落盘",
	}); err != nil {
		t.Fatalf("writer-a PATCH failed: %v", err)
	}
	if _, _, err := st.CreatePost(ctx, CreatePostInput{
		SessionID: sid,
		Author:    "writer-b",
		Type:      "REPORT",
		Title:     "完成 part-b 调研报告",
		Body:      "part-b 报告已生成",
	}); err != nil {
		t.Fatalf("writer-b REPORT failed: %v", err)
	}
}

func TestGovernancePoliciesAdversarialVsCooperativeVsOpen(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	// 1. Adversarial: mandatory lock handoff when mentioning a peer on PATCH, and non-owner cannot hijack lock.
	repoAdv := t.TempDir()
	adv, err := st.CreateSession(ctx, CreateSessionInput{
		Name:        "adv-sess",
		RepoRoot:    repoAdv,
		Mode:        "team",
		Governance:  "adversarial",
		CoordDriver: "agy",
		Empty:       true,
	})
	if err != nil {
		t.Fatalf("create adversarial session: %v", err)
	}
	for _, name := range []string{"coder", "other"} {
		if _, err := st.AddMember(ctx, AddMemberInput{
			SessionID:       adv.Session.ID,
			Name:            name,
			Role:            "worker",
			Driver:          "codex",
			WorkspaceMode:   "inherit",
			CreatedBy:       "human",
			MaxTotalMembers: 8,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.TransferRepoLock(ctx, adv.Session.ID, "", "human", "coder", "assign coder"); err != nil {
		t.Fatal(err)
	}
	// Mentioning @other during PATCH without lock handoff must fail in adversarial mode even if caller passed EnforceLockHandoff=false.
	if _, _, err := st.CreatePost(ctx, CreatePostInput{
		SessionID: adv.Session.ID,
		Author:    "coder",
		Mentions:  []string{"other"},
		Type:      "PATCH",
		Title:     "未移交写锁的 PATCH",
		Body:      "should fail",
		LockTo:    "keep",
	}); !errors.Is(err, ErrLockViolation) {
		t.Fatalf("expected ErrLockViolation for PATCH without lock handoff in adversarial mode, got: %v", err)
	}
	// Non-owner attempting to hijack write lock must fail.
	if _, _, err := st.CreatePost(ctx, CreatePostInput{
		SessionID: adv.Session.ID,
		Author:    "other",
		Type:      "PATCH",
		Title:     "越权夺锁",
		Body:      "should fail",
		LockTo:    "other",
	}); !errors.Is(err, ErrLockViolation) {
		t.Fatalf("expected ErrLockViolation for non-owner lock hijack in adversarial mode, got: %v", err)
	}

	// 2. Cooperative: mentioning peer on PATCH with LockTo=keep succeeds without forced red-blue handoff.
	repoCoop := t.TempDir()
	coopSess, err := st.CreateSession(ctx, CreateSessionInput{
		Name:        "coop-sess",
		RepoRoot:    repoCoop,
		Mode:        "team",
		Governance:  "cooperative",
		CoordDriver: "agy",
		Empty:       true,
	})
	if err != nil {
		t.Fatalf("create cooperative session: %v", err)
	}
	for _, name := range []string{"builder", "helper"} {
		if _, err := st.AddMember(ctx, AddMemberInput{
			SessionID:       coopSess.Session.ID,
			Name:            name,
			Role:            "worker",
			Driver:          "codex",
			WorkspaceMode:   "inherit",
			CreatedBy:       "human",
			MaxTotalMembers: 8,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := st.CreatePost(ctx, CreatePostInput{
		SessionID:          coopSess.Session.ID,
		Author:             "builder",
		Mentions:           []string{"helper"},
		Type:               "PATCH",
		Title:              "协同分治提交",
		Body:               "no forced adversarial handoff",
		LockTo:             "keep",
		EnforceLockHandoff: true,
	}); err != nil {
		t.Fatalf("expected PATCH mentioning peer with LockTo=keep to succeed in cooperative mode, got: %v", err)
	}

	// 3. Open: any member can post PATCH & REPORT freely without write-lock handoff blocking.
	repoOpen := t.TempDir()
	openSess, err := st.CreateSession(ctx, CreateSessionInput{
		Name:        "open-sess",
		RepoRoot:    repoOpen,
		Mode:        "team",
		Governance:  "open",
		CoordDriver: "agy",
		Empty:       true,
	})
	if err != nil {
		t.Fatalf("create open session: %v", err)
	}
	if _, err := st.AddMember(ctx, AddMemberInput{
		SessionID:       openSess.Session.ID,
		Name:            "debater",
		Role:            "worker",
		Driver:          "codex",
		WorkspaceMode:   "inherit",
		CreatedBy:       "human",
		MaxTotalMembers: 8,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreatePost(ctx, CreatePostInput{
		SessionID:          openSess.Session.ID,
		Author:             "debater",
		Type:               "PATCH",
		Title:              "自由提交草案",
		Body:               "open governance allows free posting",
		EnforceLockHandoff: true,
	}); err != nil {
		t.Fatalf("expected PATCH to succeed in open governance mode, got: %v", err)
	}
}
