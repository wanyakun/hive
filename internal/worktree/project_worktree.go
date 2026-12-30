package worktree

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wanyakun/hive/internal/store"
)

// RepoBranchInfo summarizes a source repository's local & remote branches, checked-out worktrees,
// and submodule status so both CLI/TUI and desktop UI can present accurate branch selection without
// hardcoding any branch names or repository layouts.
type RepoBranchInfo struct {
	Name               string            `json:"name"`
	SourcePath         string            `json:"source_path"`
	MainRepoPath       string            `json:"main_repo_path"`
	IsGit              bool              `json:"is_git"`
	HasRemote          bool              `json:"has_remote"`
	HasSubmodules      bool              `json:"has_submodules"`
	SourceBranch       string            `json:"source_branch"`
	DefaultBaseRef     string            `json:"default_base_ref"`
	LocalBranches      []string          `json:"local_branches"`
	RemoteBranches     []string          `json:"remote_branches"`
	CheckedOutBranches map[string]string `json:"checked_out_branches,omitempty"`
	FetchWarning       string            `json:"fetch_warning,omitempty"`
}

// RepoWorktreePlan specifies how a single source repository or directory should be materialized
// inside a newly created Worktree project.
type RepoWorktreePlan struct {
	Name         string `json:"name,omitempty"`
	SourcePath   string `json:"source_path"`
	Action       string `json:"action"`                  // "new_branch" | "checkout" | "reference"
	BaseRef      string `json:"base_ref,omitempty"`      // local or remote ref to branch from (defaults to source repo's branch)
	TargetBranch string `json:"target_branch,omitempty"` // new branch name or existing branch/ref to checkout
}

// CreateWorktreeProjectInput describes a single-repo or multi-repo Worktree project creation request.
type CreateWorktreeProjectInput struct {
	ProjectName    string             `json:"project_name"`
	ParentDir      string             `json:"parent_dir"`
	Repos          []RepoWorktreePlan `json:"repos"`
	InitSubmodules bool               `json:"init_submodules"`
	LinkShared     bool               `json:"link_shared,omitempty"`
	SharedDirs     []string           `json:"shared_dirs,omitempty"`
}

// CreateWorktreeProjectResult returns the newly created project root and attached sub-repos.
type CreateWorktreeProjectResult struct {
	ProjectRoot           string              `json:"project_root"`
	SingleRepo            bool                `json:"single_repo"`
	SubRepos              []store.SubRepoSpec `json:"sub_repos,omitempty"`
	SourceProjectRoot     string              `json:"source_project_root,omitempty"`
	BackfilledSourceAtlas bool                `json:"backfilled_source_atlas,omitempty"`
}

// WorktreeProgressEvent describes a streaming progress milestone while creating a Worktree project.
type WorktreeProgressEvent struct {
	Phase      string `json:"phase"`      // "prepare" | "repo_start" | "submodules" | "link_shared" | "repo_done" | "atlas_sync" | "rollback" | "complete"
	RepoIndex  int    `json:"repo_index"` // 0-based index in Repos (-1 for global phases)
	TotalRepos int    `json:"total_repos"`
	RepoName   string `json:"repo_name,omitempty"`
	Action     string `json:"action,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Message    string `json:"message"`
}

// ExpandSourceRepoDirs resolves an input list of paths into concrete repository directories:
// if an entry itself has a .git marker, it is kept as-is; if it is a plain outer folder containing
// child Git repositories, its direct child Git repositories are expanded.
func ExpandSourceRepoDirs(dirs []string) []string {
	seen := make(map[string]struct{}, len(dirs))
	var out []string
	add := func(p string) {
		norm, err := NormalizePath(p)
		if err != nil || norm == "" {
			return
		}
		if _, ok := seen[norm]; ok {
			return
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}

	for _, raw := range dirs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		norm, err := NormalizePath(trimmed)
		if err != nil {
			continue
		}
		fi, statErr := os.Stat(norm)
		if statErr != nil || !fi.IsDir() {
			continue
		}
		if HasGitDir(norm) {
			add(norm)
			continue
		}
		children, scanErr := ScanChildRepos(norm)
		if scanErr == nil && len(children) > 0 {
			addedGit := false
			for _, ch := range children {
				if ch.IsGit {
					add(ch.Path)
					addedGit = true
				}
			}
			if addedGit {
				continue
			}
		}
		add(norm)
	}
	return out
}

// InspectRepoBranches inspects local/remote branches, checked-out worktrees, and submodule status
// for each source directory. When fetchRemote is true, repositories that have configured remotes
// are fetched concurrently with a bounded timeout; repositories without remotes are skipped cleanly.
func InspectRepoBranches(dirs []string, fetchRemote bool) ([]RepoBranchInfo, error) {
	if len(dirs) == 0 {
		return []RepoBranchInfo{}, nil
	}

	results := make([]RepoBranchInfo, len(dirs))
	var wg sync.WaitGroup
	// Deduplicate concurrent fetches per canonical main repository path.
	var fetchMu sync.Mutex
	fetchedMain := make(map[string]*sync.Once)
	fetchWarnByMain := make(map[string]string)

	for i, rawDir := range dirs {
		wg.Add(1)
		go func(idx int, dir string) {
			defer wg.Done()
			info := RepoBranchInfo{
				SourcePath:         strings.TrimSpace(dir),
				LocalBranches:      []string{},
				RemoteBranches:     []string{},
				CheckedOutBranches: map[string]string{},
			}
			if info.SourcePath == "" {
				results[idx] = info
				return
			}
			normSrc, err := NormalizePath(info.SourcePath)
			if err == nil {
				info.SourcePath = normSrc
			}
			info.Name = filepath.Base(info.SourcePath)

			fi, statErr := os.Stat(info.SourcePath)
			if statErr != nil || !fi.IsDir() {
				results[idx] = info
				return
			}

			if !HasGitDir(info.SourcePath) || !IsGitRepo(info.SourcePath) {
				results[idx] = info
				return
			}
			info.IsGit = true

			mainRepo, mErr := ResolveMainRepoRoot(info.SourcePath)
			if mErr != nil || mainRepo == "" {
				mainRepo = info.SourcePath
			}
			info.MainRepoPath = mainRepo
			if filepath.Base(mainRepo) != "" {
				info.Name = filepath.Base(mainRepo)
			}

			// Default base ref MUST faithfully reflect the selected source directory's own branch.
			info.SourceBranch = CurrentBranch(info.SourcePath)
			info.DefaultBaseRef = info.SourceBranch

			if _, subErr := os.Stat(filepath.Join(info.SourcePath, ".gitmodules")); subErr == nil {
				info.HasSubmodules = true
			}

			remotes := listRemotes(mainRepo)
			info.HasRemote = len(remotes) > 0

			if fetchRemote && info.HasRemote {
				fetchMu.Lock()
				once, ok := fetchedMain[mainRepo]
				if !ok {
					once = &sync.Once{}
					fetchedMain[mainRepo] = once
				}
				fetchMu.Unlock()

				once.Do(func() {
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					if _, ferr := runGitCtx(ctx, mainRepo, "fetch", "--prune", "--all"); ferr != nil {
						fetchMu.Lock()
						fetchWarnByMain[mainRepo] = ferr.Error()
						fetchMu.Unlock()
					}
				})

				fetchMu.Lock()
				info.FetchWarning = fetchWarnByMain[mainRepo]
				fetchMu.Unlock()
			}

			info.LocalBranches = listRefShortNames(mainRepo, "refs/heads")
			if info.HasRemote {
				info.RemoteBranches = listRemoteBranchShortNames(mainRepo, remotes)
			}
			info.CheckedOutBranches = listCheckedOutBranches(mainRepo)
			results[idx] = info
		}(i, rawDir)
	}
	wg.Wait()
	return results, nil
}

// CreateWorktreeProject creates a single-repo or multi-repo project made of Git linked worktrees
// (and optional plain reference directories) with full transactional rollback on any failure.
func CreateWorktreeProject(in CreateWorktreeProjectInput) (*CreateWorktreeProjectResult, error) {
	return CreateWorktreeProjectWithProgress(in, nil)
}

// CreateWorktreeProjectWithProgress creates a single-repo or multi-repo Git Worktree project
// while emitting live per-repository progress events via onProgress (optional).
func CreateWorktreeProjectWithProgress(
	in CreateWorktreeProjectInput,
	onProgress func(WorktreeProgressEvent),
) (*CreateWorktreeProjectResult, error) {
	emit := func(ev WorktreeProgressEvent) {
		if onProgress != nil {
			onProgress(ev)
		}
	}
	totalRepos := len(in.Repos)
	projName := strings.TrimSpace(in.ProjectName)
	if projName == "" || strings.ContainsAny(projName, `/\`) || projName == "." || projName == ".." {
		return nil, fmt.Errorf("无效的项目名称: %q", in.ProjectName)
	}
	parentRaw := strings.TrimSpace(in.ParentDir)
	if parentRaw == "" {
		return nil, fmt.Errorf("请指定新项目的存放父目录")
	}
	normParent, err := NormalizePath(parentRaw)
	if err != nil {
		return nil, fmt.Errorf("无效的父目录 %q: %w", parentRaw, err)
	}
	if totalRepos == 0 {
		return nil, fmt.Errorf("请至少选择一个源仓库")
	}

	projectDir := filepath.Join(normParent, projName)
	if fi, statErr := os.Stat(projectDir); statErr == nil {
		if !fi.IsDir() {
			return nil, fmt.Errorf("目标路径已存在且不是目录: %s", projectDir)
		}
		entries, rerr := os.ReadDir(projectDir)
		if rerr == nil && len(entries) > 0 {
			return nil, fmt.Errorf("目标项目目录已存在且非空: %s", projectDir)
		}
	}

	emit(WorktreeProgressEvent{
		Phase:      "prepare",
		RepoIndex:  -1,
		TotalRepos: totalRepos,
		Message:    fmt.Sprintf("正在准备目标目录 %s...", projectDir),
	})

	type createdRecord struct {
		mainRepo      string
		wtDir         string
		createdBranch string
	}
	var created []createdRecord
	createdProjectDir := false

	rollback := func(failedIdx int, failedName string) {
		if len(created) > 0 || createdProjectDir {
			msg := "创建中断，正在回滚已创建的目录与分支..."
			if failedName != "" {
				msg = fmt.Sprintf("仓库 %s 创建失败，正在回滚已创建的目录与分支...", failedName)
			}
			emit(WorktreeProgressEvent{
				Phase:      "rollback",
				RepoIndex:  failedIdx,
				TotalRepos: totalRepos,
				RepoName:   failedName,
				Message:    msg,
			})
		}
		for i := len(created) - 1; i >= 0; i-- {
			rec := created[i]
			_, _ = runGit(rec.mainRepo, "worktree", "remove", "--force", rec.wtDir)
			_ = os.RemoveAll(rec.wtDir)
			_, _ = runGit(rec.mainRepo, "worktree", "prune")
			if rec.createdBranch != "" {
				_, _ = runGit(rec.mainRepo, "branch", "-D", rec.createdBranch)
			}
		}
		if createdProjectDir {
			_ = os.RemoveAll(projectDir)
		}
	}

	sharedDirs := in.SharedDirs
	if len(sharedDirs) == 0 && in.LinkShared {
		sharedDirs = []string{".venv", "venv", "node_modules"}
	}

	// Determine single-repo vs multi-repo directory layout:
	// - Single Git repo creating a worktree: `<parent>/<project_name>` IS the worktree itself.
	// - Multi-repo (2+ entries): `<parent>/<project_name>/<repo_name>` preserves original repo names.
	singleWorktree := false
	if totalRepos == 1 {
		act := normalizeWorktreeAction(in.Repos[0].Action)
		if act != "reference" {
			if normSrc, nerr := NormalizePath(in.Repos[0].SourcePath); nerr == nil && HasGitDir(normSrc) && IsGitRepo(normSrc) {
				singleWorktree = true
			}
		}
	}

	if err := os.MkdirAll(normParent, 0o755); err != nil {
		return nil, fmt.Errorf("创建父目录失败: %w", err)
	}
	if !singleWorktree {
		if _, statErr := os.Stat(projectDir); os.IsNotExist(statErr) {
			if err := os.MkdirAll(projectDir, 0o755); err != nil {
				return nil, fmt.Errorf("创建项目目录失败: %w", err)
			}
			createdProjectDir = true
		}
	}

	usedSubNames := make(map[string]int, totalRepos)
	var subRepos []store.SubRepoSpec

	for idx, rawPlan := range in.Repos {
		srcRaw := strings.TrimSpace(rawPlan.SourcePath)
		if srcRaw == "" {
			rollback(idx, rawPlan.Name)
			return nil, fmt.Errorf("存在空的源仓库路径")
		}
		normSrc, nerr := NormalizePath(srcRaw)
		if nerr != nil {
			rollback(idx, rawPlan.Name)
			return nil, fmt.Errorf("无效的源仓库路径 %q: %w", srcRaw, nerr)
		}
		fi, serr := os.Stat(normSrc)
		if serr != nil || !fi.IsDir() {
			rollback(idx, rawPlan.Name)
			return nil, fmt.Errorf("源目录不存在: %s", normSrc)
		}

		isGit := HasGitDir(normSrc) && IsGitRepo(normSrc)
		mainRepo := normSrc
		if isGit {
			if mr, merr := ResolveMainRepoRoot(normSrc); merr == nil && mr != "" {
				mainRepo = mr
			}
		}

		repoName := strings.TrimSpace(rawPlan.Name)
		if repoName == "" {
			if isGit && filepath.Base(mainRepo) != "" {
				repoName = filepath.Base(mainRepo)
			} else {
				repoName = filepath.Base(normSrc)
			}
		}
		repoName = filepath.Base(repoName)
		if cnt := usedSubNames[repoName]; cnt > 0 {
			usedSubNames[repoName] = cnt + 1
			repoName = fmt.Sprintf("%s-%d", repoName, cnt+1)
		} else {
			usedSubNames[repoName] = 1
		}

		action := normalizeWorktreeAction(rawPlan.Action)
		if !isGit || action == "reference" {
			emit(WorktreeProgressEvent{
				Phase:      "repo_start",
				RepoIndex:  idx,
				TotalRepos: totalRepos,
				RepoName:   repoName,
				Action:     "reference",
				Message:    fmt.Sprintf("正在关联原目录 %s...", repoName),
			})
			curBr := ""
			if isGit {
				curBr = CurrentBranch(normSrc)
			}
			subRepos = append(subRepos, store.SubRepoSpec{
				Name:          repoName,
				Path:          normSrc,
				IsGit:         isGit,
				BaseBranch:    curBr,
				IsolationMode: "none",
				EffectivePath: normSrc,
			})
			emit(WorktreeProgressEvent{
				Phase:      "repo_done",
				RepoIndex:  idx,
				TotalRepos: totalRepos,
				RepoName:   repoName,
				Action:     "reference",
				Branch:     curBr,
				Message:    fmt.Sprintf("已关联原目录 %s", repoName),
			})
			continue
		}

		wtDir := projectDir
		if !singleWorktree {
			wtDir = filepath.Join(projectDir, repoName)
		}

		sourceBranch := CurrentBranch(normSrc)
		baseRef := strings.TrimSpace(rawPlan.BaseRef)
		if baseRef == "" {
			baseRef = sourceBranch
		}
		target := strings.TrimSpace(rawPlan.TargetBranch)

		emit(WorktreeProgressEvent{
			Phase:      "repo_start",
			RepoIndex:  idx,
			TotalRepos: totalRepos,
			RepoName:   repoName,
			Action:     action,
			Branch:     target,
			Message:    fmt.Sprintf("正在为 %s 创建 Git Worktree (%s)...", repoName, target),
		})

		finalBranch, createdBr, wtErr := addSingleRepoWorktree(mainRepo, wtDir, action, baseRef, target)
		if wtErr != nil {
			rollback(idx, repoName)
			return nil, fmt.Errorf("仓库 %s 创建 Worktree 失败: %w", repoName, wtErr)
		}
		if normWT, werr := NormalizePath(wtDir); werr == nil {
			wtDir = normWT
		}
		created = append(created, createdRecord{
			mainRepo:      mainRepo,
			wtDir:         wtDir,
			createdBranch: createdBr,
		})

		if in.InitSubmodules {
			if _, smErr := os.Stat(filepath.Join(wtDir, ".gitmodules")); smErr == nil {
				emit(WorktreeProgressEvent{
					Phase:      "submodules",
					RepoIndex:  idx,
					TotalRepos: totalRepos,
					RepoName:   repoName,
					Action:     action,
					Branch:     finalBranch,
					Message:    fmt.Sprintf("正在初始化 %s 的 Git 子模块...", repoName),
				})
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				_, subInitErr := runGitCtx(ctx, wtDir, "submodule", "update", "--init", "--recursive")
				cancel()
				if subInitErr != nil {
					rollback(idx, repoName)
					return nil, fmt.Errorf("仓库 %s 初始化 Git 子模块失败: %w", repoName, subInitErr)
				}
			}
		}

		if len(sharedDirs) > 0 {
			emit(WorktreeProgressEvent{
				Phase:      "link_shared",
				RepoIndex:  idx,
				TotalRepos: totalRepos,
				RepoName:   repoName,
				Action:     action,
				Branch:     finalBranch,
				Message:    fmt.Sprintf("正在软链 %s 的共享依赖缓存...", repoName),
			})
			linked, linkErr := LinkSharedDirs(normSrc, wtDir, sharedDirs)
			if linkErr != nil {
				rollback(idx, repoName)
				return nil, fmt.Errorf("仓库 %s 软链依赖目录失败: %w", repoName, linkErr)
			}
			EnsureLinkedSharedExcluded(wtDir, linked)
			_ = LinkGitIgnoredEnvFiles(normSrc, wtDir)
		}

		if !singleWorktree {
			subRepos = append(subRepos, store.SubRepoSpec{
				Name:          repoName,
				Path:          wtDir,
				IsGit:         true,
				BaseBranch:    finalBranch,
				IsolationMode: "none",
				TargetBranch:  finalBranch,
				EffectivePath: wtDir,
			})
		}

		emit(WorktreeProgressEvent{
			Phase:      "repo_done",
			RepoIndex:  idx,
			TotalRepos: totalRepos,
			RepoName:   repoName,
			Action:     action,
			Branch:     finalBranch,
			Message:    fmt.Sprintf("已完成 %s (%s)", repoName, finalBranch),
		})
	}

	normProjDir, err := NormalizePath(projectDir)
	if err == nil {
		projectDir = normProjDir
	}

	sourceProjectRoot := InferSourceProjectRoot(in.Repos, singleWorktree)
	emit(WorktreeProgressEvent{
		Phase:      "atlas_sync",
		RepoIndex:  totalRepos,
		TotalRepos: totalRepos,
		Message:    "正在同步源项目拓扑图谱（Atlas）与工作区记忆...",
	})
	var backfilledSourceAtlas bool
	if heritage, herr := ApplyWorkspaceHeritage(sourceProjectRoot, projectDir, singleWorktree, subRepos); herr == nil && heritage != nil {
		backfilledSourceAtlas = heritage.BackfilledSourceAtlas
		if heritage.SourceProjectRoot != "" {
			sourceProjectRoot = heritage.SourceProjectRoot
		}
	}

	emit(WorktreeProgressEvent{
		Phase:      "complete",
		RepoIndex:  totalRepos,
		TotalRepos: totalRepos,
		Message:    "全部仓库 Git Worktree 初始化完成",
	})

	return &CreateWorktreeProjectResult{
		ProjectRoot:           projectDir,
		SingleRepo:            singleWorktree,
		SubRepos:              subRepos,
		SourceProjectRoot:     sourceProjectRoot,
		BackfilledSourceAtlas: backfilledSourceAtlas,
	}, nil
}

func normalizeWorktreeAction(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "checkout", "existing", "existing_branch":
		return "checkout"
	case "reference", "ref", "readonly", "none":
		return "reference"
	default:
		return "new_branch"
	}
}

// addSingleRepoWorktree performs the exact Git worktree creation for one repository and returns
// (checkedOutBranchName, newlyCreatedBranchNameOrEmpty, err).
func addSingleRepoWorktree(mainRepo, wtDir, action, baseRef, target string) (string, string, error) {
	checkedOut := listCheckedOutBranches(mainRepo)
	remotes := listRemotes(mainRepo)

	verifyRef := func(ref string) bool {
		if strings.TrimSpace(ref) == "" {
			return false
		}
		_, err := runGit(mainRepo, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
		return err == nil
	}
	hasLocalBranch := func(branch string) bool {
		_, err := runGit(mainRepo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
		return err == nil
	}
	hasRemoteRef := func(remoteRef string) bool {
		_, err := runGit(mainRepo, "rev-parse", "--verify", "--quiet", "refs/remotes/"+remoteRef)
		return err == nil
	}
	findMatchingRemoteRef := func(shortBranch string) string {
		if hasRemoteRef("origin/" + shortBranch) {
			return "origin/" + shortBranch
		}
		for _, r := range remotes {
			cand := r + "/" + shortBranch
			if hasRemoteRef(cand) {
				return cand
			}
		}
		return ""
	}
	pickFreeDerivedBranch := func(base string) string {
		cand := base + "-wt"
		for i := 2; hasLocalBranch(cand) || checkedOut[cand] != ""; i++ {
			cand = fmt.Sprintf("%s-wt%d", base, i)
		}
		return cand
	}

	switch action {
	case "new_branch":
		newBr := strings.TrimSpace(target)
		if newBr == "" {
			return "", "", fmt.Errorf("请输入要创建的新分支名称")
		}
		if _, fmtErr := runGit(mainRepo, "check-ref-format", "--branch", newBr); fmtErr != nil {
			return "", "", fmt.Errorf("分支名称 %q 不合法", newBr)
		}
		if hasLocalBranch(newBr) {
			if usedAt := checkedOut[newBr]; usedAt != "" {
				return "", "", fmt.Errorf("本地分支 %q 已在目录 %s 中检出，请换一个分支名或选择检出已有分支", newBr, usedAt)
			}
			if _, err := runGit(mainRepo, "worktree", "add", wtDir, newBr); err != nil {
				return "", "", err
			}
			return newBr, "", nil
		}
		resolvedBase := baseRef
		if !verifyRef(resolvedBase) {
			if r := findMatchingRemoteRef(resolvedBase); r != "" {
				resolvedBase = r
			} else {
				resolvedBase = "HEAD"
			}
		}
		if _, err := runGit(mainRepo, "worktree", "add", "--no-track", "-b", newBr, wtDir, resolvedBase); err != nil {
			return "", "", err
		}
		return newBr, newBr, nil

	case "checkout":
		want := strings.TrimSpace(target)
		if want == "" {
			want = baseRef
		}
		if want == "" {
			return "", "", fmt.Errorf("请指定要检出的已有分支名称")
		}

		// Case 1: User explicitly picked a remote ref like `<remote>/<branch>` (e.g. `origin/feat-x`).
		if hasRemoteRef(want) {
			shortBr := stripRemotePrefix(want, remotes)
			if !hasLocalBranch(shortBr) {
				if _, err := runGit(mainRepo, "worktree", "add", "--track", "-b", shortBr, wtDir, want); err != nil {
					return "", "", err
				}
				return shortBr, shortBr, nil
			}
			if checkedOut[shortBr] == "" {
				if _, err := runGit(mainRepo, "worktree", "add", wtDir, shortBr); err != nil {
					return "", "", err
				}
				return shortBr, "", nil
			}
			derived := pickFreeDerivedBranch(shortBr)
			if _, err := runGit(mainRepo, "worktree", "add", "--track", "-b", derived, wtDir, want); err != nil {
				return "", "", err
			}
			return derived, derived, nil
		}

		// Case 2: Local branch `refs/heads/<want>` exists.
		if hasLocalBranch(want) {
			if checkedOut[want] == "" {
				if _, err := runGit(mainRepo, "worktree", "add", wtDir, want); err != nil {
					return "", "", err
				}
				return want, "", nil
			}
			// Local branch is already checked out in another worktree: derive a conflict-free branch
			// tracking the matching remote branch if one exists, or branching cleanly from local ref.
			derived := pickFreeDerivedBranch(want)
			if remoteRef := findMatchingRemoteRef(want); remoteRef != "" {
				if _, err := runGit(mainRepo, "worktree", "add", "--track", "-b", derived, wtDir, remoteRef); err != nil {
					return "", "", err
				}
				return derived, derived, nil
			}
			if _, err := runGit(mainRepo, "worktree", "add", "--no-track", "-b", derived, wtDir, want); err != nil {
				return "", "", err
			}
			return derived, derived, nil
		}

		// Case 3: Not yet local, but exists on a remote (`<remote>/<want>`).
		if remoteRef := findMatchingRemoteRef(want); remoteRef != "" {
			if _, err := runGit(mainRepo, "worktree", "add", "--track", "-b", want, wtDir, remoteRef); err != nil {
				return "", "", err
			}
			return want, want, nil
		}

		// Case 4: Branch does not exist locally or on remote in this repo -> create it from baseRef.
		if _, fmtErr := runGit(mainRepo, "check-ref-format", "--branch", want); fmtErr != nil {
			return "", "", fmt.Errorf("分支名称 %q 不合法", want)
		}
		resolvedBase := baseRef
		if !verifyRef(resolvedBase) {
			if r := findMatchingRemoteRef(resolvedBase); r != "" {
				resolvedBase = r
			} else {
				resolvedBase = "HEAD"
			}
		}
		if _, err := runGit(mainRepo, "worktree", "add", "--no-track", "-b", want, wtDir, resolvedBase); err != nil {
			return "", "", err
		}
		return want, want, nil

	default:
		return "", "", fmt.Errorf("不支持的 Worktree 操作模式: %q", action)
	}
}

func listRemotes(repoDir string) []string {
	out, err := runGit(repoDir, "remote")
	if err != nil {
		return nil
	}
	var remotes []string
	for _, line := range strings.Split(out, "\n") {
		r := strings.TrimSpace(line)
		if r != "" {
			remotes = append(remotes, r)
		}
	}
	sort.Slice(remotes, func(i, j int) bool {
		if remotes[i] == "origin" {
			return true
		}
		if remotes[j] == "origin" {
			return false
		}
		return remotes[i] < remotes[j]
	})
	return remotes
}

func listRefShortNames(repoDir, prefix string) []string {
	out, err := runGit(repoDir, "for-each-ref", "--sort=-committerdate", "--format=%(refname:short)", prefix)
	if err != nil {
		return []string{}
	}
	var refs []string
	for _, line := range strings.Split(out, "\n") {
		r := strings.TrimSpace(line)
		if r != "" {
			refs = append(refs, r)
		}
	}
	return refs
}

func listRemoteBranchShortNames(repoDir string, remotes []string) []string {
	raw := listRefShortNames(repoDir, "refs/remotes")
	remoteSet := make(map[string]struct{}, len(remotes))
	for _, r := range remotes {
		remoteSet[r] = struct{}{}
	}
	out := make([]string, 0, len(raw))
	for _, ref := range raw {
		if strings.HasSuffix(ref, "/HEAD") {
			continue
		}
		if _, isBareRemote := remoteSet[ref]; isBareRemote {
			continue
		}
		if !strings.Contains(ref, "/") {
			continue
		}
		out = append(out, ref)
	}
	return out
}

func stripRemotePrefix(remoteRef string, remotes []string) string {
	for _, r := range remotes {
		if strings.HasPrefix(remoteRef, r+"/") {
			return strings.TrimPrefix(remoteRef, r+"/")
		}
	}
	if idx := strings.Index(remoteRef, "/"); idx > 0 && idx+1 < len(remoteRef) {
		return remoteRef[idx+1:]
	}
	return remoteRef
}

func listCheckedOutBranches(repoDir string) map[string]string {
	res := make(map[string]string)
	out, err := runGit(repoDir, "worktree", "list", "--porcelain")
	if err != nil {
		return res
	}
	var curPath string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			curPath = ""
			continue
		}
		if strings.HasPrefix(line, "worktree ") {
			curPath = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
		} else if strings.HasPrefix(line, "branch ") && curPath != "" {
			ref := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			short := strings.TrimPrefix(ref, "refs/heads/")
			if short != "" {
				res[short] = curPath
			}
		}
	}
	return res
}

func runGitCtx(ctx context.Context, dir string, args ...string) (string, error) {
	cmdArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", cmdArgs...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, msg)
	}
	return stdout.String(), nil
}

// LinkedWorktreeEntry describes a verified Linked Git Worktree belonging to a project.
type LinkedWorktreeEntry struct {
	Name        string `json:"name"`
	WTDir       string `json:"wt_dir"`
	MainRepoDir string `json:"main_repo_dir"`
	IsDirty     bool   `json:"is_dirty"`
}

// ProjectWorktreeDeleteInfo summarizes Linked Git Worktrees detected for a project root.
type ProjectWorktreeDeleteInfo struct {
	Entries          []LinkedWorktreeEntry `json:"entries"`
	IsOuterContainer bool                  `json:"is_outer_container"`
}

func (p ProjectWorktreeDeleteInfo) HasWorktrees() bool {
	return len(p.Entries) > 0
}

func (p ProjectWorktreeDeleteInfo) DirtyCount() int {
	n := 0
	for _, e := range p.Entries {
		if e.IsDirty {
			n++
		}
	}
	return n
}

func parseLinkedWorktreeGitfile(dir string) (string, bool) {
	gitPath := filepath.Join(dir, ".git")
	fi, err := os.Lstat(gitPath)
	if err != nil || fi.IsDir() || !fi.Mode().IsRegular() {
		return "", false
	}
	raw, err := os.ReadFile(gitPath)
	if err != nil {
		return "", false
	}
	line := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(line, "gitdir:") {
		return "", false
	}
	rel := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if rel == "" {
		return "", false
	}
	gd := rel
	if !filepath.IsAbs(gd) {
		gd = filepath.Join(dir, rel)
	}
	if norm, nerr := NormalizePath(gd); nerr == nil && norm != "" {
		gd = norm
	} else {
		gd = filepath.Clean(gd)
	}
	parentWorktrees := filepath.Dir(gd)
	if filepath.Base(parentWorktrees) != "worktrees" {
		return "", false
	}
	commonGitDir := filepath.Dir(parentWorktrees)
	if filepath.Base(commonGitDir) == ".git" {
		return filepath.Dir(commonGitDir), true
	}
	return commonGitDir, true
}

// DetectProjectLinkedWorktreesFast inspects `.git` file headers only (zero git subprocesses, < 1ms)
// to detect single-repo or multi-repo Linked Git Worktrees while strictly protecting main `.git/` repos.
func DetectProjectLinkedWorktreesFast(projectRoot string) ProjectWorktreeDeleteInfo {
	root, err := NormalizePath(strings.TrimSpace(projectRoot))
	if err != nil || root == "" {
		return ProjectWorktreeDeleteInfo{}
	}
	fi, serr := os.Stat(root)
	if serr != nil || !fi.IsDir() {
		return ProjectWorktreeDeleteInfo{}
	}

	// Case 1: Single-repo linked worktree directly at projectRoot.
	if mainRepo, ok := parseLinkedWorktreeGitfile(root); ok {
		return ProjectWorktreeDeleteInfo{
			Entries: []LinkedWorktreeEntry{{
				Name:        filepath.Base(root),
				WTDir:       root,
				MainRepoDir: mainRepo,
			}},
			IsOuterContainer: false,
		}
	}

	// Main repo (.git directory) must NEVER be classified as linked worktree.
	if _, gerr := os.Lstat(filepath.Join(root, ".git")); gerr == nil {
		return ProjectWorktreeDeleteInfo{}
	}

	// Case 2: Multi-repo outer folder containing direct child linked worktrees.
	var entries []LinkedWorktreeEntry
	if rd, rerr := os.ReadDir(root); rerr == nil {
		for _, ent := range rd {
			child := filepath.Join(root, ent.Name())
			cfi, cerr := os.Stat(child)
			if cerr != nil || !cfi.IsDir() {
				continue
			}
			if mainRepo, ok := parseLinkedWorktreeGitfile(child); ok {
				normChild, nerr := NormalizePath(child)
				if nerr != nil || normChild == "" {
					normChild = child
				}
				entries = append(entries, LinkedWorktreeEntry{
					Name:        ent.Name(),
					WTDir:       normChild,
					MainRepoDir: mainRepo,
				})
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name < entries[j].Name
	})
	return ProjectWorktreeDeleteInfo{
		Entries:          entries,
		IsOuterContainer: len(entries) > 0,
	}
}

// PopulateWorktreeDirtyParallel checks `git status --porcelain` concurrently across all detected worktrees.
func PopulateWorktreeDirtyParallel(info *ProjectWorktreeDeleteInfo) {
	if info == nil || len(info.Entries) == 0 {
		return
	}
	var wg sync.WaitGroup
	for i := range info.Entries {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			out, err := runGit(info.Entries[idx].WTDir, "status", "--porcelain")
			if err == nil && strings.TrimSpace(out) != "" {
				info.Entries[idx].IsDirty = true
			}
		}(i)
	}
	wg.Wait()
}

// CleanupLinkedWorktrees safely deletes verified Linked Git Worktree directories via
// `git worktree remove --force` + `git worktree prune`, never touching main `.git/` repos.
func CleanupLinkedWorktrees(projectRoot string, info ProjectWorktreeDeleteInfo) (int, []string) {
	removed := 0
	var errs []string
	for _, entry := range info.Entries {
		if _, err := os.Stat(entry.WTDir); os.IsNotExist(err) {
			continue
		}
		if _, ok := parseLinkedWorktreeGitfile(entry.WTDir); !ok {
			errs = append(errs, fmt.Sprintf("跳过非工作树目录 %s", entry.Name))
			continue
		}
		if _, err := runGit(entry.MainRepoDir, "worktree", "remove", "--force", entry.WTDir); err != nil {
			if _, serr := os.Stat(entry.WTDir); serr == nil {
				if rmErr := os.RemoveAll(entry.WTDir); rmErr != nil {
					errs = append(errs, fmt.Sprintf("%s: %v", entry.Name, rmErr))
					continue
				}
			}
		}
		_, _ = runGit(entry.MainRepoDir, "worktree", "prune")
		removed++
	}
	if info.IsOuterContainer && strings.TrimSpace(projectRoot) != "" {
		if rd, rerr := os.ReadDir(projectRoot); rerr == nil {
			onlyJunk := true
			for _, ent := range rd {
				if !isCleanupRemovableOuterEntry(projectRoot, ent) {
					onlyJunk = false
					break
				}
			}
			if onlyJunk {
				_ = os.RemoveAll(projectRoot)
			}
		}
	}
	return removed, errs
}

func isCleanupRemovableOuterEntry(projectRoot string, ent os.DirEntry) bool {
	name := ent.Name()
	if name == ".DS_Store" {
		return true
	}
	if (name == "AGENTS.md" || name == "CLAUDE.md") && !ent.IsDir() {
		raw, err := os.ReadFile(filepath.Join(projectRoot, name))
		return err == nil && strings.HasPrefix(string(raw), OuterAgentsEntryHeader)
	}
	if name == ".hive" && ent.IsDir() {
		entries, err := os.ReadDir(filepath.Join(projectRoot, name))
		if err != nil {
			return false
		}
		for _, sub := range entries {
			switch sub.Name() {
			case ".DS_Store", "origin.json", "ATLAS.md", "MEMORY.md", "atlas.meta.json", "roles":
			default:
				return false
			}
		}
		return true
	}
	if name == ".hive.toml" && !ent.IsDir() {
		_, err := os.Stat(filepath.Join(projectRoot, ".hive", "origin.json"))
		return err == nil
	}
	return false
}
