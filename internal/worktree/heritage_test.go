package worktree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceHeritageAutoBackfillSymlinksAndCleanStatus(t *testing.T) {
	srcParent := t.TempDir()
	apiSrc := filepath.Join(srcParent, "api-py")
	webSrc := filepath.Join(srcParent, "web-app")

	initTestRepoWithBranch(t, apiSrc, "main")
	initTestRepoWithBranch(t, webSrc, "main")

	// Seed .gitignore + git-ignored .env.local + tracked .env.example + .venv/venv in api-py.
	if err := os.WriteFile(filepath.Join(apiSrc, ".gitignore"), []byte(".venv/\nvenv/\n.env.local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(apiSrc, ".env.example"), []byte("APP_ENV=example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(apiSrc, "pyproject.toml"), []byte("[project]\nname = \"api-py\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(apiSrc, "add", ".gitignore", ".env.example", "pyproject.toml"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(apiSrc, "commit", "-m", "add project config"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(apiSrc, ".venv", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(apiSrc, "venv", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(apiSrc, ".env.local"), []byte("SECRET_TOKEN=local\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed .gitignore + node_modules + package.json in web-app.
	if err := os.WriteFile(filepath.Join(webSrc, ".gitignore"), []byte("node_modules/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webSrc, "package.json"), []byte(`{"name":"web-app"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(webSrc, "add", ".gitignore", "package.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(webSrc, "commit", "-m", "add web package"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(webSrc, "node_modules", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Seed source .hive/roles/coder.md and .hive.toml, intentionally WITHOUT .hive/ATLAS.md.
	if err := os.MkdirAll(filepath.Join(srcParent, ".hive", "roles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcParent, ".hive", "roles", "coder.md"), []byte("# Coder Soul\n保持最小改动。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcParent, ".hive.toml"), []byte("[limits]\nmax_total_members = 12\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(srcParent, ".hive", "ATLAS.md")); !os.IsNotExist(err) {
		t.Fatalf("source ATLAS.md must not exist before CreateWorktreeProject")
	}

	dstParent := t.TempDir()
	res, err := CreateWorktreeProject(CreateWorktreeProjectInput{
		ProjectName: "derived-multi-wt",
		ParentDir:   dstParent,
		LinkShared:  true,
		Repos: []RepoWorktreePlan{
			{SourcePath: apiSrc, Action: "new_branch", BaseRef: "main", TargetBranch: "feat/heritage-test"},
			{SourcePath: webSrc, Action: "new_branch", BaseRef: "main", TargetBranch: "feat/heritage-test"},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorktreeProject failed: %v", err)
	}

	normSrcParent, _ := NormalizePath(srcParent)
	if !res.BackfilledSourceAtlas {
		t.Fatalf("expected BackfilledSourceAtlas=true")
	}
	if res.SourceProjectRoot != normSrcParent {
		t.Fatalf("expected SourceProjectRoot=%q, got %q", normSrcParent, res.SourceProjectRoot)
	}

	// 1. Source project now has auto-backfilled ATLAS.md and initialized MEMORY.md.
	srcAtlasBytes, err := os.ReadFile(filepath.Join(normSrcParent, ".hive", "ATLAS.md"))
	if err != nil || !strings.Contains(string(srcAtlasBytes), "api-py") || !strings.Contains(string(srcAtlasBytes), "web-app") {
		t.Fatalf("expected source ATLAS.md to contain api-py and web-app, err=%v content=%s", err, string(srcAtlasBytes))
	}
	if _, err := os.Stat(filepath.Join(normSrcParent, ".hive", "MEMORY.md")); err != nil {
		t.Fatalf("expected source MEMORY.md initialized: %v", err)
	}

	// 2. Derived project symlinks ATLAS.md & MEMORY.md, copies roles & .hive.toml, writes origin.json & outer AGENTS.md.
	for _, linked := range []string{"ATLAS.md", "MEMORY.md"} {
		dstLink := filepath.Join(res.ProjectRoot, ".hive", linked)
		fi, lerr := os.Lstat(dstLink)
		if lerr != nil {
			t.Fatalf("expected derived .hive/%s: %v", linked, lerr)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected derived .hive/%s to be a symlink", linked)
		}
		target, _ := os.Readlink(dstLink)
		if target != filepath.Join(normSrcParent, ".hive", linked) {
			t.Fatalf("unexpected symlink target for %s: got %q", linked, target)
		}
	}
	if _, err := os.Stat(filepath.Join(res.ProjectRoot, ".hive", "origin.json")); err != nil {
		t.Fatalf("expected .hive/origin.json: %v", err)
	}
	if _, err := os.Stat(filepath.Join(res.ProjectRoot, ".hive", "roles", "coder.md")); err != nil {
		t.Fatalf("expected copied .hive/roles/coder.md: %v", err)
	}
	if _, err := os.Stat(filepath.Join(res.ProjectRoot, ".hive.toml")); err != nil {
		t.Fatalf("expected copied .hive.toml: %v", err)
	}
	agentsRaw, err := os.ReadFile(filepath.Join(res.ProjectRoot, "AGENTS.md"))
	if err != nil || !strings.Contains(string(agentsRaw), ".hive/ATLAS.md") {
		t.Fatalf("expected outer AGENTS.md pointing to .hive/ATLAS.md, err=%v", err)
	}

	// 3. Default sharedDirs (.venv, venv, node_modules) and git-ignored .env.local are symlinked; tracked .env.example stays regular.
	apiWT := filepath.Join(res.ProjectRoot, "api-py")
	webWT := filepath.Join(res.ProjectRoot, "web-app")
	for _, p := range []string{
		filepath.Join(apiWT, ".venv"),
		filepath.Join(apiWT, "venv"),
		filepath.Join(apiWT, ".env.local"),
		filepath.Join(webWT, "node_modules"),
	} {
		fi, lerr := os.Lstat(p)
		if lerr != nil {
			t.Fatalf("expected symlink at %s: %v", p, lerr)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected %s to be a symlink", p)
		}
	}
	if fi, lerr := os.Lstat(filepath.Join(apiWT, ".env.example")); lerr != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("tracked .env.example must remain a regular file, err=%v mode=%v", lerr, fi)
	}

	// 4. Every source repo and derived worktree must have 100% clean git status.
	for _, dir := range []string{apiSrc, webSrc, apiWT, webWT} {
		out, gerr := runGit(dir, "status", "--porcelain")
		if gerr != nil {
			t.Fatalf("git status failed in %s: %v", dir, gerr)
		}
		if strings.TrimSpace(out) != "" {
			t.Fatalf("expected clean git status in %s, got:\n%s", dir, out)
		}
	}
}

func TestBackfillExistingWorkspaceHeritageRepairsLegacyWorktreeAndOuterEntries(t *testing.T) {
	srcParent := t.TempDir()
	pySrc := filepath.Join(srcParent, "polygenix")
	iosSrc := filepath.Join(srcParent, "perf-ios")

	initTestRepoWithBranch(t, pySrc, "main")
	initTestRepoWithBranch(t, iosSrc, "main")

	if err := os.WriteFile(filepath.Join(pySrc, ".gitignore"), []byte(".venv/\n.env.local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(pySrc, "add", ".gitignore"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(pySrc, "commit", "-m", "add gitignore"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pySrc, ".venv", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pySrc, ".env.local"), []byte("KEY=val\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Simulate a legacy derived multi-repo worktree created BEFORE Heritage Protocol existed:
	// raw `git worktree add` directly with NO origin.json, NO .venv symlink, NO outer AGENTS.md/CLAUDE.md.
	legacyRoot := filepath.Join(t.TempDir(), "bugs-legacy")
	pyWT := filepath.Join(legacyRoot, "polygenix")
	iosWT := filepath.Join(legacyRoot, "perf-ios")
	if err := os.MkdirAll(legacyRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(pySrc, "worktree", "add", "-b", "fix/legacy", pyWT, "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(iosSrc, "worktree", "add", "-b", "fix/legacy", iosWT, "main"); err != nil {
		t.Fatal(err)
	}

	res, err := BackfillExistingWorkspaceHeritage(legacyRoot, nil, nil)
	if err != nil {
		t.Fatalf("BackfillExistingWorkspaceHeritage failed: %v", err)
	}
	normSrcParent, _ := NormalizePath(srcParent)
	if res.SourceProjectRoot != normSrcParent {
		t.Fatalf("expected inferred SourceProjectRoot=%q, got %q", normSrcParent, res.SourceProjectRoot)
	}
	if !res.UpdatedOuterEntry {
		t.Fatalf("expected UpdatedOuterEntry=true")
	}

	// Verify .venv & .env.local symlinked cleanly with zero git status noise.
	for _, p := range []string{filepath.Join(pyWT, ".venv"), filepath.Join(pyWT, ".env.local")} {
		fi, lerr := os.Lstat(p)
		if lerr != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected symlink at %s, err=%v", p, lerr)
		}
	}
	statusOut, err := runGit(pyWT, "status", "--porcelain")
	if err != nil || strings.TrimSpace(statusOut) != "" {
		t.Fatalf("expected clean git status in backfilled worktree, err=%v out=%q", err, statusOut)
	}

	// Verify outer AGENTS.md and CLAUDE.md both exist with Anti-Creep + wait=true guidance.
	for _, fname := range []string{"AGENTS.md", "CLAUDE.md"} {
		raw, rerr := os.ReadFile(filepath.Join(legacyRoot, fname))
		if rerr != nil {
			t.Fatalf("expected outer %s: %v", fname, rerr)
		}
		txt := string(raw)
		for _, want := range []string{OuterAgentsEntryHeader, ".hive/ATLAS.md", "invoke_subagent", "wait=true", "超过 8 个文件"} {
			if !strings.Contains(txt, want) {
				t.Fatalf("expected %q in outer %s, got:\n%s", want, fname, txt)
			}
		}
	}

	// Verify CleanupLinkedWorktrees still removes the entire container cleanly (including CLAUDE.md).
	wtInfo := DetectProjectLinkedWorktreesFast(legacyRoot)
	removed, errs := CleanupLinkedWorktrees(legacyRoot, wtInfo)
	if removed != 2 || len(errs) != 0 {
		t.Fatalf("CleanupLinkedWorktrees failed: removed=%d errs=%v", removed, errs)
	}
	if _, serr := os.Stat(legacyRoot); !os.IsNotExist(serr) {
		t.Fatalf("expected legacy outer container %s completely cleaned up, stat err=%v", legacyRoot, serr)
	}
}
