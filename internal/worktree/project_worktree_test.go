package worktree

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func initTestRepoWithBranch(t *testing.T, dir, initialBranch string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-b", initialBranch},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Tester"},
	} {
		if _, err := runGit(dir, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# "+filepath.Base(dir)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(dir, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(dir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
}

func TestInspectAndCreateWorktreeProject_LocalOnlyNoRemote(t *testing.T) {
	tmp := t.TempDir()
	localRepo := filepath.Join(tmp, "local-app")
	initTestRepoWithBranch(t, localRepo, "develop")
	// Add a second local branch without any remote configured.
	if _, err := runGit(localRepo, "branch", "release/v1"); err != nil {
		t.Fatal(err)
	}

	infos, err := InspectRepoBranches([]string{localRepo}, true)
	if err != nil {
		t.Fatalf("InspectRepoBranches local-only failed: %v", err)
	}
	if len(infos) != 1 {
		t.Fatalf("expected 1 info, got %d", len(infos))
	}
	info := infos[0]
	if !info.IsGit || info.HasRemote {
		t.Fatalf("expected IsGit=true HasRemote=false, got %+v", info)
	}
	if info.SourceBranch != "develop" || info.DefaultBaseRef != "develop" {
		t.Fatalf("expected default base ref to equal source branch 'develop', got %+v", info)
	}
	if !slices.Contains(info.LocalBranches, "develop") || !slices.Contains(info.LocalBranches, "release/v1") {
		t.Fatalf("expected local branches to include develop and release/v1, got %v", info.LocalBranches)
	}
	if len(info.RemoteBranches) != 0 {
		t.Fatalf("expected 0 remote branches on remote-less repo, got %v", info.RemoteBranches)
	}

	// Single-repo worktree created directly at <parent>/<project_name> from custom base branch `release/v1`.
	outParent := filepath.Join(tmp, "workspaces")
	res, err := CreateWorktreeProject(CreateWorktreeProjectInput{
		ProjectName: "local-app-feature",
		ParentDir:   outParent,
		Repos: []RepoWorktreePlan{
			{
				Name:         "local-app",
				SourcePath:   localRepo,
				Action:       "new_branch",
				BaseRef:      "release/v1",
				TargetBranch: "feat/my-local-task",
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorktreeProject single local repo failed: %v", err)
	}
	if !res.SingleRepo {
		t.Fatalf("expected SingleRepo=true for 1 worktree repo")
	}
	if filepath.Base(res.ProjectRoot) != "local-app-feature" {
		t.Fatalf("unexpected project root: %s", res.ProjectRoot)
	}
	if got := CurrentBranch(res.ProjectRoot); got != "feat/my-local-task" {
		t.Fatalf("expected checked-out branch feat/my-local-task, got %q", got)
	}
	if got := CurrentBranch(localRepo); got != "develop" {
		t.Fatalf("source repo branch must remain untouched ('develop'), got %q", got)
	}
}

func TestCreateWorktreeProject_MultiRepoRemoteCheckoutFallbackAndReference(t *testing.T) {
	tmp := t.TempDir()

	// Create bare remotes for two repos so we can simulate colleague-pushed remote branches.
	makeRepoWithRemote := func(name string, pushRemoteBranch string) (string, string) {
		bare := filepath.Join(tmp, "remotes", name+".git")
		if err := os.MkdirAll(bare, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := runGit(bare, "init", "--bare"); err != nil {
			t.Fatal(err)
		}
		local := filepath.Join(tmp, "src", name)
		initTestRepoWithBranch(t, local, "main")
		if _, err := runGit(local, "remote", "add", "origin", bare); err != nil {
			t.Fatal(err)
		}
		if _, err := runGit(local, "push", "-u", "origin", "main"); err != nil {
			t.Fatal(err)
		}
		if pushRemoteBranch != "" {
			// Simulate colleague pushing a branch from a separate clone.
			colleague := filepath.Join(tmp, "colleague", name)
			if _, err := runGit(tmp, "clone", bare, colleague); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{
				{"config", "user.email", "peer@example.com"},
				{"config", "user.name", "Peer"},
				{"checkout", "-b", pushRemoteBranch},
			} {
				if _, err := runGit(colleague, args...); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(colleague, "peer.txt"), []byte("from peer\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{
				{"add", "."},
				{"commit", "-m", "peer commit"},
				{"push", "-u", "origin", pushRemoteBranch},
			} {
				if _, err := runGit(colleague, args...); err != nil {
					t.Fatal(err)
				}
			}
		}
		return local, bare
	}

	repoA, _ := makeRepoWithRemote("backend-api", "topic/shared-v2")
	repoB, _ := makeRepoWithRemote("mobile-client", "") // does NOT have topic/shared-v2 on remote
	repoC, _ := makeRepoWithRemote("shared-docs", "")   // reference-only

	// Fetch remote branches via InspectRepoBranches.
	infos, err := InspectRepoBranches([]string{repoA, repoB, repoC}, true)
	if err != nil {
		t.Fatalf("InspectRepoBranches failed: %v", err)
	}
	if !slices.Contains(infos[0].RemoteBranches, "origin/topic/shared-v2") {
		t.Fatalf("expected repoA remote branches to include origin/topic/shared-v2, got %v", infos[0].RemoteBranches)
	}
	if slices.Contains(infos[1].RemoteBranches, "origin/topic/shared-v2") {
		t.Fatalf("repoB should not have origin/topic/shared-v2, got %v", infos[1].RemoteBranches)
	}

	// Create multi-repo worktree project:
	// - repoA checks out colleague's remote branch `topic/shared-v2` with tracking
	// - repoB creates `topic/shared-v2` from its default source branch `main`
	// - repoC attaches directly as reference without creating a worktree
	outParent := filepath.Join(tmp, "projects")
	res, err := CreateWorktreeProject(CreateWorktreeProjectInput{
		ProjectName: "workspace-v2",
		ParentDir:   outParent,
		Repos: []RepoWorktreePlan{
			{Name: "backend-api", SourcePath: repoA, Action: "checkout", BaseRef: "main", TargetBranch: "topic/shared-v2"},
			{Name: "mobile-client", SourcePath: repoB, Action: "checkout", BaseRef: "main", TargetBranch: "topic/shared-v2"},
			{Name: "shared-docs", SourcePath: repoC, Action: "reference"},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorktreeProject multi-repo failed: %v", err)
	}
	if res.SingleRepo || len(res.SubRepos) != 3 {
		t.Fatalf("expected multi-repo result with 3 sub-repos, got %+v", res)
	}

	// Verify subdirectory names preserve exact original repo names.
	wtA := filepath.Join(res.ProjectRoot, "backend-api")
	wtB := filepath.Join(res.ProjectRoot, "mobile-client")
	if _, err := os.Stat(filepath.Join(wtA, "peer.txt")); err != nil {
		t.Fatalf("expected colleague's peer.txt in repoA worktree: %v", err)
	}
	if got := CurrentBranch(wtA); got != "topic/shared-v2" {
		t.Fatalf("expected wtA on topic/shared-v2, got %q", got)
	}
	upstream, err := runGit(wtA, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}")
	if err != nil || strings.TrimSpace(upstream) != "origin/topic/shared-v2" {
		t.Fatalf("expected wtA upstream origin/topic/shared-v2, got %q err=%v", upstream, err)
	}
	if got := CurrentBranch(wtB); got != "topic/shared-v2" {
		t.Fatalf("expected wtB on newly created topic/shared-v2, got %q", got)
	}
	// Reference repo must point directly to repoC without creating a copy inside ProjectRoot.
	if _, err := os.Stat(filepath.Join(res.ProjectRoot, "shared-docs")); !os.IsNotExist(err) {
		t.Fatalf("reference-only repo should not create a worktree directory inside ProjectRoot")
	}

	// Reusing an existing linked worktree (`wtA`) as a source must trace back to mainRepo and
	// default its SourceBranch to `wtA`'s branch (`topic/shared-v2`)!
	reusedInfos, err := InspectRepoBranches([]string{wtA}, false)
	if err != nil {
		t.Fatalf("InspectRepoBranches on linked worktree failed: %v", err)
	}
	normMainA, _ := NormalizePath(repoA)
	if reusedInfos[0].MainRepoPath != normMainA {
		t.Fatalf("expected MainRepoPath=%s, got %s", normMainA, reusedInfos[0].MainRepoPath)
	}
	if reusedInfos[0].SourceBranch != "topic/shared-v2" {
		t.Fatalf("expected SourceBranch from linked worktree to be topic/shared-v2, got %q", reusedInfos[0].SourceBranch)
	}
}

func TestCreateWorktreeProject_OccupiedBranchAndTransactionalRollback(t *testing.T) {
	tmp := t.TempDir()
	repoA := filepath.Join(tmp, "repo-a")
	repoB := filepath.Join(tmp, "repo-b")
	initTestRepoWithBranch(t, repoA, "main")
	initTestRepoWithBranch(t, repoB, "main")

	// 1. Checkout an already-occupied local branch (`main`) via `checkout` action -> auto-derives `main-wt`.
	outParent := filepath.Join(tmp, "out")
	res, err := CreateWorktreeProject(CreateWorktreeProjectInput{
		ProjectName: "repo-a-copy",
		ParentDir:   outParent,
		Repos: []RepoWorktreePlan{
			{Name: "repo-a", SourcePath: repoA, Action: "checkout", TargetBranch: "main"},
		},
	})
	if err != nil {
		t.Fatalf("checkout occupied branch should derive conflict-free branch, got err: %v", err)
	}
	if got := CurrentBranch(res.ProjectRoot); got != "main-wt" {
		t.Fatalf("expected derived branch main-wt, got %q", got)
	}

	// 2. Transactional rollback when second repo fails (invalid branch name), verifying streaming progress events.
	rollbackDir := filepath.Join(outParent, "should-rollback")
	var rollbackPhases []string
	_, err = CreateWorktreeProjectWithProgress(CreateWorktreeProjectInput{
		ProjectName: "should-rollback",
		ParentDir:   outParent,
		Repos: []RepoWorktreePlan{
			{Name: "repo-a", SourcePath: repoA, Action: "new_branch", BaseRef: "main", TargetBranch: "feat/good"},
			{Name: "repo-b", SourcePath: repoB, Action: "new_branch", BaseRef: "main", TargetBranch: "bad..branch//name"},
		},
	}, func(ev WorktreeProgressEvent) {
		rollbackPhases = append(rollbackPhases, ev.Phase)
	})
	if err == nil {
		t.Fatal("expected error when second repo has invalid branch name")
	}
	if !slices.Contains(rollbackPhases, "prepare") || !slices.Contains(rollbackPhases, "repo_start") || !slices.Contains(rollbackPhases, "repo_done") || !slices.Contains(rollbackPhases, "rollback") {
		t.Fatalf("expected prepare/repo_start/repo_done/rollback progress events, got %v", rollbackPhases)
	}
	if _, statErr := os.Stat(rollbackDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected failed project dir %s to be rolled back and removed", rollbackDir)
	}
	// Newly created branch `feat/good` on repoA must also have been rolled back.
	if _, verErr := runGit(repoA, "rev-parse", "--verify", "--quiet", "refs/heads/feat/good"); verErr == nil {
		t.Fatal("expected newly created branch feat/good on repoA to be cleaned up on rollback")
	}
}

func TestCreateWorktreeProjectWithProgress_SuccessEventsOrder(t *testing.T) {
	tmp := t.TempDir()
	repoA := filepath.Join(tmp, "svc-a")
	repoB := filepath.Join(tmp, "svc-b")
	initTestRepoWithBranch(t, repoA, "main")
	initTestRepoWithBranch(t, repoB, "main")

	var events []WorktreeProgressEvent
	_, err := CreateWorktreeProjectWithProgress(CreateWorktreeProjectInput{
		ProjectName: "progress-ok",
		ParentDir:   filepath.Join(tmp, "ws"),
		Repos: []RepoWorktreePlan{
			{Name: "svc-a", SourcePath: repoA, Action: "new_branch", BaseRef: "main", TargetBranch: "feat/stream"},
			{Name: "svc-b", SourcePath: repoB, Action: "reference"},
		},
	}, func(ev WorktreeProgressEvent) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("CreateWorktreeProjectWithProgress failed: %v", err)
	}
	if len(events) < 6 {
		t.Fatalf("expected at least 6 progress events, got %d: %+v", len(events), events)
	}
	if events[0].Phase != "prepare" || events[len(events)-1].Phase != "complete" {
		t.Fatalf("expected prepare -> ... -> complete, got first=%+v last=%+v", events[0], events[len(events)-1])
	}
}

func TestInspectMultiGitContext_AndFastLinkedWorktreeCleanup(t *testing.T) {
	tmp := t.TempDir()
	repoA := filepath.Join(tmp, "alpha-svc")
	repoB := filepath.Join(tmp, "beta-web")
	initTestRepoWithBranch(t, repoA, "main")
	initTestRepoWithBranch(t, repoB, "main")

	res, err := CreateWorktreeProject(CreateWorktreeProjectInput{
		ProjectName: "multi-wt-proj",
		ParentDir:   filepath.Join(tmp, "ws"),
		Repos: []RepoWorktreePlan{
			{Name: "alpha-svc", SourcePath: repoA, Action: "new_branch", BaseRef: "main", TargetBranch: "feat/multi-sc"},
			{Name: "beta-web", SourcePath: repoB, Action: "new_branch", BaseRef: "main", TargetBranch: "feat/multi-sc"},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorktreeProject failed: %v", err)
	}

	// Make alpha-svc dirty (1 modified + 1 untracked), keep beta-web clean.
	alphaWT := filepath.Join(res.ProjectRoot, "alpha-svc")
	if err := os.WriteFile(filepath.Join(alphaWT, "README.md"), []byte("modified content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(alphaWT, "new_file.txt"), []byte("untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. InspectMultiGitContext on outer non-git project folder populates SubRepos concurrently.
	ctx := InspectMultiGitContext(res.ProjectRoot, nil, false)
	if ctx.IsGit {
		t.Fatalf("expected outer container %s IsGit=false", res.ProjectRoot)
	}
	if len(ctx.SubRepos) != 2 {
		t.Fatalf("expected 2 sub_repos, got %d: %+v", len(ctx.SubRepos), ctx.SubRepos)
	}
	if ctx.SubRepos[0].FolderName != "alpha-svc" || ctx.SubRepos[1].FolderName != "beta-web" {
		t.Fatalf("expected alphabetical sub_repos [alpha-svc, beta-web], got [%s, %s]",
			ctx.SubRepos[0].FolderName, ctx.SubRepos[1].FolderName)
	}
	if ctx.SubRepos[0].Branch != "feat/multi-sc" || !ctx.SubRepos[0].IsLinkedWorktree {
		t.Fatalf("expected linked worktree on feat/multi-sc, got %+v", ctx.SubRepos[0])
	}
	if ctx.ModifiedCount != 1 || ctx.UntrackedCount != 1 {
		t.Fatalf("expected aggregated counts modified=1 untracked=1, got staged=%d mod=%d unt=%d",
			ctx.StagedCount, ctx.ModifiedCount, ctx.UntrackedCount)
	}

	// 2. Main repo must NEVER be classified as linked worktree.
	if mainInfo := DetectProjectLinkedWorktreesFast(repoA); mainInfo.HasWorktrees() {
		t.Fatalf("main repository must be strictly protected, got %+v", mainInfo)
	}

	// 3. Fast detection + parallel dirty probe + safe cleanup.
	wtInfo := DetectProjectLinkedWorktreesFast(res.ProjectRoot)
	if !wtInfo.HasWorktrees() || !wtInfo.IsOuterContainer || len(wtInfo.Entries) != 2 {
		t.Fatalf("expected outer container with 2 linked worktrees, got %+v", wtInfo)
	}
	if wtInfo.DirtyCount() != 0 {
		t.Fatalf("fast scan must not shell out to git status, got dirty=%d", wtInfo.DirtyCount())
	}
	PopulateWorktreeDirtyParallel(&wtInfo)
	if wtInfo.DirtyCount() != 1 {
		t.Fatalf("expected exactly 1 dirty worktree after parallel probe, got %d: %+v", wtInfo.DirtyCount(), wtInfo.Entries)
	}

	removed, errs := CleanupLinkedWorktrees(res.ProjectRoot, wtInfo)
	if removed != 2 || len(errs) != 0 {
		t.Fatalf("expected 2 removed worktrees with 0 errors, got removed=%d errs=%v", removed, errs)
	}
	if _, statErr := os.Stat(res.ProjectRoot); !os.IsNotExist(statErr) {
		t.Fatalf("expected empty outer container %s removed", res.ProjectRoot)
	}
	// Source main repos must remain completely intact!
	if _, err := os.Stat(filepath.Join(repoA, ".git")); err != nil {
		t.Fatalf("main repoA must remain intact: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoB, ".git")); err != nil {
		t.Fatalf("main repoB must remain intact: %v", err)
	}
}
