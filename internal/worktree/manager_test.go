package worktree

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/wanyakun/hive/internal/store"
)

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init", "-b", "main")
	run("config", "user.email", "test@hive.local")
	run("config", "user.name", "Hive Test")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial")
	norm, err := NormalizePath(dir)
	if err != nil {
		t.Fatal(err)
	}
	return norm
}

func TestWorktreeLifecycleAndResolveFromInsideWorktree(t *testing.T) {
	repoRoot := initTempGitRepo(t)
	hiveHome := t.TempDir()

	// Create two worktrees belonging to two different Hive Sessions on the same repo.
	wtA, brA, err := Create(hiveHome, repoRoot, "hs_20261224_aaaaaa", "sess-a", "verifier")
	if err != nil {
		t.Fatalf("Create A failed: %v", err)
	}
	wtB, brB, err := Create(hiveHome, repoRoot, "hs_20261224_bbbbbb", "sess-b", "verifier")
	if err != nil {
		t.Fatalf("Create B failed: %v", err)
	}
	if wtA == wtB || brA == brB {
		t.Fatalf("expected isolated worktrees & branches, got (%s,%s) vs (%s,%s)", wtA, brA, wtB, brB)
	}

	// Resolving worktree root from inside nested linked worktree MUST stay faithful to wtA (NOT jump to main repo),
	// while ResolveMainRepoRoot returns the canonical main repoRoot for shared-object operations.
	subDir := filepath.Join(wtA, "nested", "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gotWorktree, err := ResolveRepoRoot(subDir)
	if err != nil {
		t.Fatalf("ResolveRepoRoot from worktree failed: %v", err)
	}
	if gotWorktree != wtA {
		t.Fatalf("ResolveRepoRoot should preserve linked worktree %q, got %q", wtA, gotWorktree)
	}
	gotMain, err := ResolveMainRepoRoot(subDir)
	if err != nil {
		t.Fatalf("ResolveMainRepoRoot from worktree failed: %v", err)
	}
	if gotMain != repoRoot {
		t.Fatalf("ResolveMainRepoRoot mismatch: got %q, want %q", gotMain, repoRoot)
	}

	// InspectGitContext on linked worktree reports its OWN folder name & branch (never main repo's!).
	ctxMain := InspectGitContext(repoRoot, false)
	if !ctxMain.IsGit || ctxMain.IsLinkedWorktree || ctxMain.Branch != "main" {
		t.Fatalf("unexpected main InspectGitContext: %+v", ctxMain)
	}
	ctxWT := InspectGitContext(subDir, false)
	if !ctxWT.IsGit || !ctxWT.IsLinkedWorktree || ctxWT.Branch != brA || ctxWT.WorkDir != wtA || ctxWT.FolderName != filepath.Base(wtA) {
		t.Fatalf("linked worktree InspectGitContext must report own branch %q & dir %q, got %+v", brA, wtA, ctxWT)
	}
	plainDir := t.TempDir()
	ctxPlain := InspectGitContext(plainDir, false)
	if ctxPlain.IsGit || ctxPlain.FolderName != filepath.Base(plainDir) {
		t.Fatalf("non-git InspectGitContext should succeed cleanly with IsGit=false, got %+v", ctxPlain)
	}

	// Dirty file blocks non-force removal.
	if err := os.WriteFile(filepath.Join(wtA, "untracked.txt"), []byte("dirty"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Remove(repoRoot, wtA, brA, false); !errors.Is(err, ErrDirtyWorktree) {
		t.Fatalf("expected ErrDirtyWorktree, got %v", err)
	}

	// Commit the file -> now clean working tree, but unmerged commit still blocks non-force removal.
	for _, args := range [][]string{
		{"-C", wtA, "add", "untracked.txt"},
		{"-C", wtA, "commit", "-m", "unmerged work"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	if err := Remove(repoRoot, wtA, brA, false); !errors.Is(err, ErrUnmergedCommits) {
		t.Fatalf("expected ErrUnmergedCommits, got %v", err)
	}

	// Force removal succeeds cleanly and leaves Session B intact.
	if err := Remove(repoRoot, wtA, brA, true); err != nil {
		t.Fatalf("force Remove A failed: %v", err)
	}
	if _, err := os.Stat(wtA); !os.IsNotExist(err) {
		t.Fatalf("expected wtA to be removed, stat err=%v", err)
	}
	if _, err := os.Stat(wtB); err != nil {
		t.Fatalf("expected wtB to remain intact, stat err=%v", err)
	}

	// Clean Session B removal without force succeeds because it has no changes.
	if err := Remove(repoRoot, wtB, brB, false); err != nil {
		t.Fatalf("clean Remove B failed: %v", err)
	}
}

func TestWorktreeSharedDirsSymlinkAndSafeRemove(t *testing.T) {
	repoRoot := initTempGitRepo(t)
	hiveHome := t.TempDir()

	// Create .venv and an un-gitignored data_cache directory in the main repo.
	venvBin := filepath.Join(repoRoot, ".venv", "bin")
	if err := os.MkdirAll(venvBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(venvBin, "pytest"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(repoRoot, "data_cache")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "prices.parquet"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}

	wt, br, err := Create(hiveHome, repoRoot, "hs_shared_1", "shared-test", "verifier")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	linked, err := LinkSharedDirs(repoRoot, wt, []string{".venv", "data_cache", "nonexistent", "../escape"})
	if err != nil {
		t.Fatalf("LinkSharedDirs failed: %v", err)
	}
	if len(linked) != 2 {
		t.Fatalf("expected 2 linked dirs, got %v", linked)
	}
	if _, err := os.Stat(filepath.Join(wt, ".venv", "bin", "pytest")); err != nil {
		t.Fatalf("expected symlinked .venv/bin/pytest accessible in worktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, "data_cache", "prices.parquet")); err != nil {
		t.Fatalf("expected symlinked data_cache accessible in worktree: %v", err)
	}

	// Shared symlinks MUST NOT mark the worktree dirty.
	dirty, unmerged, err := InspectStatus(repoRoot, wt, br)
	if err != nil || dirty || unmerged != 0 {
		t.Fatalf("expected clean worktree with shared symlinks, got dirty=%v unmerged=%d err=%v", dirty, unmerged, err)
	}

	// Safe non-force removal succeeds and MUST NOT delete files in main repo's .venv or data_cache!
	if err := Remove(repoRoot, wt, br, false); err != nil {
		t.Fatalf("safe Remove with shared symlinks failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, ".venv", "bin", "pytest")); err != nil {
		t.Fatalf("main repo .venv must remain intact after worktree Remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, "data_cache", "prices.parquet")); err != nil {
		t.Fatalf("main repo data_cache must remain intact after worktree Remove: %v", err)
	}
}

func TestScanChildReposAndPrepareSubRepos(t *testing.T) {
	outer := t.TempDir()
	// Create 2 sub git repos and 1 plain directory + 1 ignored directory.
	subA := filepath.Join(outer, "api-py")
	subB := filepath.Join(outer, "mobile-ios")
	subDoc := filepath.Join(outer, "docs")
	ignored := filepath.Join(outer, "node_modules")
	for _, d := range []string{subA, subB, subDoc, ignored} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	initAt := func(dir string) {
		t.Helper()
		for _, args := range [][]string{
			{"init", "-b", "main"},
			{"config", "user.email", "t@hive.local"},
			{"config", "user.name", "Hive"},
		} {
			if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, string(out))
			}
		}
		_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("hi\n"), 0o644)
		for _, args := range [][]string{{"add", "."}, {"commit", "-m", "init"}} {
			if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, string(out))
			}
		}
	}
	initAt(subA)
	initAt(subB)

	found, err := ScanChildRepos(outer)
	if err != nil {
		t.Fatalf("ScanChildRepos: %v", err)
	}
	if len(found) != 3 {
		t.Fatalf("expected 3 child dirs (excluding node_modules), got %+v", found)
	}
	if !found[0].IsGit || !found[1].IsGit || found[2].IsGit {
		t.Fatalf("expected git repos sorted before plain dir: %+v", found)
	}

	// Prepare: subA -> branch feat/v2, subB -> worktree feat/v2, subDoc -> none
	hiveHome := t.TempDir()
	specs := []store.SubRepoSpec{
		{Name: "api-py", Path: subA, IsGit: true, IsolationMode: "branch", TargetBranch: "feat/v2"},
		{Name: "mobile-ios", Path: subB, IsGit: true, IsolationMode: "worktree", TargetBranch: "feat/v2"},
		{Name: "docs", Path: subDoc, IsGit: false, IsolationMode: "none"},
	}
	prepared, err := PrepareSubRepos(hiveHome, "hs_test_sub", "suite", specs)
	if err != nil {
		t.Fatalf("PrepareSubRepos: %v", err)
	}
	if br := CurrentBranch(subA); br != "feat/v2" {
		t.Fatalf("expected api-py switched to feat/v2, got %q", br)
	}
	if !IsManagedWorktreePath(hiveHome, prepared[1].EffectivePath) {
		t.Fatalf("expected mobile-ios linked worktree under hiveHome, got %q", prepared[1].EffectivePath)
	}
	if br := CurrentBranch(prepared[1].EffectivePath); br != "feat/v2" {
		t.Fatalf("expected mobile-ios worktree on feat/v2, got %q", br)
	}
	// Cleanup worktree
	if err := Remove(subB, prepared[1].EffectivePath, prepared[1].TargetBranch, true); err != nil {
		t.Fatalf("cleanup sub worktree: %v", err)
	}
}

func TestScanChildReposInsideStandaloneGitRepoReturnsEmpty(t *testing.T) {
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "t@hive.local"},
		{"config", "user.name", "Hive"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, string(out))
		}
	}
	for _, sub := range []string{"assets", "docs", "scripts", "src", "tests"} {
		dir := filepath.Join(repo, sub)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("ok\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, string(out))
		}
	}

	found, err := ScanChildRepos(repo)
	if err != nil {
		t.Fatalf("ScanChildRepos: %v", err)
	}
	if len(found) != 0 {
		t.Fatalf("expected 0 child repos inside standalone git repo, got %+v", found)
	}
}
