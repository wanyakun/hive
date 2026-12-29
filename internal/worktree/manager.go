package worktree

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/wanyakun/hive/internal/store"
)

var (
	ErrDirtyWorktree    = errors.New("worktree has uncommitted changes")
	ErrUnmergedCommits  = errors.New("worktree branch has unmerged commits")
	nonBranchCharRegexp = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)
)

// NormalizePath resolves absolute path and evaluates symlinks (critical on macOS /var & volume symlinks).
func NormalizePath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		// If path does not exist yet, resolve its existing parent.
		if os.IsNotExist(err) {
			parent := filepath.Dir(abs)
			if parent != abs {
				if resolvedParent, perr := filepath.EvalSymlinks(parent); perr == nil {
					return filepath.Clean(filepath.Join(resolvedParent, filepath.Base(abs))), nil
				}
			}
		}
		return filepath.Clean(abs), nil
	}
	return filepath.Clean(resolved), nil
}

// ResolveWorktreeRoot returns the real top-level directory of the Git worktree containing dir
// (preserving linked worktrees as first-class directories rather than jumping back to the main repo).
// If dir is not inside a Git repository, returns the normalized absolute dir with nil error.
func ResolveWorktreeRoot(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("getwd: %w", err)
		}
	}
	normDir, err := NormalizePath(dir)
	if err != nil {
		return "", fmt.Errorf("normalize dir: %w", err)
	}
	if top, topErr := runGit(normDir, "rev-parse", "--show-toplevel"); topErr == nil && strings.TrimSpace(top) != "" {
		return NormalizePath(strings.TrimSpace(top))
	}
	return normDir, nil
}

// ResolveGitCommonDir returns the normalized shared .git directory for dir (or "" if not a Git repo).
func ResolveGitCommonDir(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("getwd: %w", err)
		}
	}
	normDir, err := NormalizePath(dir)
	if err != nil {
		return "", fmt.Errorf("normalize dir: %w", err)
	}
	out, err := runGit(normDir, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", nil
	}
	commonDir := strings.TrimSpace(out)
	if commonDir == "" {
		return "", nil
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(normDir, commonDir)
	}
	return NormalizePath(commonDir)
}

// ResolveMainRepoRoot returns the canonical main Git repository root (via --git-common-dir).
// Use ONLY for internal shared-object operations or legacy fallback, NEVER to overwrite a linked worktree's own folder/branch!
func ResolveMainRepoRoot(dir string) (string, error) {
	normDir, err := NormalizePath(dir)
	if err != nil {
		return "", err
	}
	commonDir, err := ResolveGitCommonDir(normDir)
	if err != nil || commonDir == "" {
		return normDir, nil
	}
	candidate := filepath.Dir(commonDir)
	if top, topErr := runGit(candidate, "rev-parse", "--show-toplevel"); topErr == nil && strings.TrimSpace(top) != "" {
		return NormalizePath(strings.TrimSpace(top))
	}
	return NormalizePath(candidate)
}

// ResolveRepoRoot returns the real entry worktree root of dir (faithful to linked worktrees & plain folders).
func ResolveRepoRoot(dir string) (string, error) {
	return ResolveWorktreeRoot(dir)
}

// IsGitRepo reports whether dir is inside a valid git repository with at least one commit (HEAD).
func IsGitRepo(dir string) bool {
	_, err := runGit(dir, "rev-parse", "--verify", "--quiet", "HEAD")
	return err == nil
}

// HasGitDir reports whether dir itself has a .git directory or file (including freshly initialized repos without HEAD).
func HasGitDir(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

var ignoredChildDirs = map[string]bool{
	"node_modules": true,
	"target":       true,
	"dist":         true,
	"build":        true,
	"vendor":       true,
	"__pycache__":  true,
	"unpackage":    true,
	"pods":         true,
	"deriveddata":  true,
}

// ScanChildRepos discovers direct child directories / sub Git repositories under root.
func ScanChildRepos(root string) ([]store.SubRepoSpec, error) {
	if strings.TrimSpace(root) == "" {
		return nil, nil
	}
	normRoot, err := NormalizePath(root)
	if err != nil {
		return nil, err
	}
	rootIsGit := HasGitDir(normRoot)
	entries, err := os.ReadDir(normRoot)
	if err != nil {
		return nil, err
	}
	var out []store.SubRepoSpec
	for _, ent := range entries {
		name := ent.Name()
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		if ignoredChildDirs[strings.ToLower(name)] {
			continue
		}
		fullPath := filepath.Join(normRoot, name)
		fi, serr := os.Stat(fullPath)
		if serr != nil || !fi.IsDir() {
			continue
		}
		normChild, nerr := NormalizePath(fullPath)
		if nerr == nil {
			fullPath = normChild
		}
		isGit := HasGitDir(fullPath)
		if rootIsGit && !isGit {
			continue
		}
		baseBranch := ""
		if isGit {
			baseBranch = CurrentBranch(fullPath)
		}
		out = append(out, store.SubRepoSpec{
			Name:          name,
			Path:          fullPath,
			IsGit:         isGit,
			BaseBranch:    baseBranch,
			IsolationMode: "none",
			EffectivePath: fullPath,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsGit != out[j].IsGit {
			return out[i].IsGit
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// PrepareSubRepos applies optional batch branch checkout or linked worktree creation to selected sub-repos.
func PrepareSubRepos(hiveHome, sessionID, sessionName string, specs []store.SubRepoSpec) ([]store.SubRepoSpec, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	normHome, err := NormalizePath(hiveHome)
	if err != nil {
		normHome = filepath.Clean(hiveHome)
	}
	slugPart := SanitizeBranchPart(sessionName)
	if slugPart == "" {
		slugPart = SanitizeBranchPart(sessionID)
	}
	out := make([]store.SubRepoSpec, 0, len(specs))
	var createdWTs []store.SubRepoSpec

	rollback := func() {
		for _, c := range createdWTs {
			if c.EffectivePath != "" && IsManagedWorktreePath(normHome, c.EffectivePath) {
				_ = Remove(c.Path, c.EffectivePath, c.TargetBranch, true)
			}
		}
	}

	for _, raw := range specs {
		sp := raw
		normPath, nerr := NormalizePath(sp.Path)
		if nerr != nil {
			rollback()
			return nil, fmt.Errorf("无效的子仓库路径 %q: %w", sp.Path, nerr)
		}
		fi, serr := os.Stat(normPath)
		if serr != nil || !fi.IsDir() {
			rollback()
			return nil, fmt.Errorf("子目录不存在: %s", normPath)
		}
		sp.Path = normPath
		if strings.TrimSpace(sp.Name) == "" {
			sp.Name = filepath.Base(normPath)
		}
		sp.IsGit = HasGitDir(normPath)
		if sp.IsGit && strings.TrimSpace(sp.BaseBranch) == "" {
			sp.BaseBranch = CurrentBranch(normPath)
		}
		mode := strings.ToLower(strings.TrimSpace(sp.IsolationMode))
		if mode == "" {
			mode = "none"
		}
		sp.IsolationMode = mode
		sp.EffectivePath = normPath

		switch mode {
		case "branch":
			targetBranch := strings.TrimSpace(sp.TargetBranch)
			if sp.IsGit && targetBranch != "" {
				if _, verErr := runGit(normPath, "rev-parse", "--verify", "--quiet", "refs/heads/"+targetBranch); verErr == nil {
					if _, coErr := runGit(normPath, "checkout", targetBranch); coErr != nil {
						rollback()
						return nil, fmt.Errorf("子仓库 %s 切换分支 %s 失败: %w", sp.Name, targetBranch, coErr)
					}
				} else {
					if _, coErr := runGit(normPath, "checkout", "-b", targetBranch); coErr != nil {
						rollback()
						return nil, fmt.Errorf("子仓库 %s 创建分支 %s 失败: %w", sp.Name, targetBranch, coErr)
					}
				}
				sp.TargetBranch = targetBranch
			}
		case "worktree":
			if sp.IsGit && IsGitRepo(normPath) {
				targetBranch := strings.TrimSpace(sp.TargetBranch)
				if targetBranch == "" {
					targetBranch = fmt.Sprintf("hive/%s/%s", slugPart, SanitizeBranchPart(sp.Name))
				}
				wtPath := filepath.Join(
					normHome,
					"worktrees",
					SanitizeBranchPart(sessionID),
					"sub_"+SanitizeBranchPart(sp.Name),
				)
				if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
					rollback()
					return nil, fmt.Errorf("创建子仓库 worktree 目录失败: %w", err)
				}
				finalBr, _, wtErr := addSingleRepoWorktree(normPath, wtPath, "checkout", sp.BaseBranch, targetBranch)
				if wtErr != nil {
					rollback()
					return nil, fmt.Errorf("子仓库 %s 创建 worktree 失败: %w", sp.Name, wtErr)
				}
				targetBranch = finalBr
				if normWT, werr := NormalizePath(wtPath); werr == nil {
					wtPath = normWT
				}
				sp.TargetBranch = targetBranch
				sp.EffectivePath = wtPath
				createdWTs = append(createdWTs, sp)
			}
		}
		out = append(out, sp)
	}
	return out, nil
}

// CurrentBranch returns the active branch name of a Git repo (falling back to short SHA or "main").
func CurrentBranch(dir string) string {
	if out, err := runGit(dir, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		b := strings.TrimSpace(out)
		if b != "" && b != "HEAD" {
			return b
		}
	}
	if out, err := runGit(dir, "rev-parse", "--short", "HEAD"); err == nil {
		if sha := strings.TrimSpace(out); sha != "" {
			return sha
		}
	}
	return "main"
}

// DefaultSessionName computes a friendly pre-filled session name "<repo>-<branch>" for Launchpad.
func DefaultSessionName(repoRoot string) string {
	base := SanitizeBranchPart(filepath.Base(repoRoot))
	if !IsGitRepo(repoRoot) {
		return base
	}
	branch := SanitizeBranchPart(CurrentBranch(repoRoot))
	if branch == "" || branch == "default" {
		return base
	}
	return base + "-" + branch
}

// LinkSharedDirs symlinks configured untracked dependency/cache directories (e.g. .venv, node_modules)
// from repoRoot into wtPath without overwriting any tracked files in the worktree.
func LinkSharedDirs(repoRoot, wtPath string, sharedDirs []string) ([]string, error) {
	if strings.TrimSpace(repoRoot) == "" || strings.TrimSpace(wtPath) == "" || len(sharedDirs) == 0 {
		return nil, nil
	}
	normRepo, err := NormalizePath(repoRoot)
	if err != nil {
		normRepo = filepath.Clean(repoRoot)
	}
	var linked []string
	for _, raw := range sharedDirs {
		rel := filepath.Clean(strings.Trim(strings.TrimSpace(raw), "/"))
		if rel == "" || rel == "." || rel == ".git" || filepath.IsAbs(rel) || strings.HasPrefix(rel, "..") {
			continue
		}
		src := filepath.Join(normRepo, rel)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		dst := filepath.Join(wtPath, rel)
		if _, err := os.Lstat(dst); err == nil {
			// Already exists in worktree (tracked or previously linked): never overwrite.
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return linked, fmt.Errorf("mkdir shared dir parent %s: %w", dst, err)
		}
		if err := os.Symlink(src, dst); err != nil {
			return linked, fmt.Errorf("symlink shared dir %s -> %s: %w", dst, src, err)
		}
		linked = append(linked, rel)
	}
	return linked, nil
}

// IsSharedSymlinkStatusLine reports whether a `git status --porcelain` line is purely
// an untracked symlink inside wtPath pointing back into repoRoot (created by LinkSharedDirs).
func IsSharedSymlinkStatusLine(repoRoot, wtPath, porcelainLine string) bool {
	if len(porcelainLine) < 4 || !strings.HasPrefix(porcelainLine, "?? ") {
		return false
	}
	rel := strings.TrimRight(strings.Trim(strings.TrimSpace(porcelainLine[3:]), `"`), "/")
	if rel == "" {
		return false
	}
	dst := filepath.Join(wtPath, rel)
	fi, err := os.Lstat(dst)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return false
	}
	target, err := os.Readlink(dst)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(dst), target)
	}
	normTarget, err := NormalizePath(target)
	if err != nil {
		normTarget = filepath.Clean(target)
	}
	normRepo, err := NormalizePath(repoRoot)
	if err != nil {
		normRepo = filepath.Clean(repoRoot)
	}
	return normTarget == normRepo || strings.HasPrefix(normTarget, normRepo+string(filepath.Separator))
}

// SanitizeBranchPart converts an arbitrary slug/member name into a safe Git branch component.
func SanitizeBranchPart(s string) string {
	s = strings.TrimSpace(s)
	s = nonBranchCharRegexp.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-./")
	if s == "" {
		return "default"
	}
	return s
}

// IsManagedWorktreePath reports whether wtPath lives strictly inside <hiveHome>/worktrees/.
// External user-created git worktrees outside hiveHome/worktrees must never be removed by hive cleanup.
func IsManagedWorktreePath(hiveHome, wtPath string) bool {
	if strings.TrimSpace(hiveHome) == "" || strings.TrimSpace(wtPath) == "" {
		return false
	}
	managedRoot, err := NormalizePath(filepath.Join(hiveHome, "worktrees"))
	if err != nil {
		managedRoot = filepath.Clean(filepath.Join(hiveHome, "worktrees"))
	}
	normWT, err := NormalizePath(wtPath)
	if err != nil {
		normWT = filepath.Clean(wtPath)
	}
	return strings.HasPrefix(normWT, managedRoot+string(filepath.Separator))
}

// Create provisions an isolated git worktree under <hiveHome>/worktrees/<sessionID>/<memberName>
// on branch hive/<sessionSlug>/<memberName>.
func Create(hiveHome, repoRoot, sessionID, sessionSlug, memberName string) (string, string, error) {
	if !IsGitRepo(repoRoot) {
		return "", "", fmt.Errorf("repo %q is not a git repository with an initial commit", repoRoot)
	}
	normHome, err := NormalizePath(hiveHome)
	if err != nil {
		return "", "", err
	}
	wtPath := filepath.Join(normHome, "worktrees", SanitizeBranchPart(sessionID), SanitizeBranchPart(memberName))
	if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
		return "", "", fmt.Errorf("mkdir worktree parent: %w", err)
	}

	slugPart := SanitizeBranchPart(sessionSlug)
	if slugPart == "" {
		slugPart = SanitizeBranchPart(sessionID)
	}
	branch := fmt.Sprintf("hive/%s/%s", slugPart, SanitizeBranchPart(memberName))

	if _, err := runGit(repoRoot, "worktree", "add", "-B", branch, wtPath, "HEAD"); err != nil {
		return "", "", fmt.Errorf("git worktree add %s (%s): %w", wtPath, branch, err)
	}
	normWT, err := NormalizePath(wtPath)
	if err != nil {
		return wtPath, branch, nil
	}
	return normWT, branch, nil
}

// InspectStatus checks whether a worktree has dirty/untracked files or commits ahead of main repo HEAD.
func InspectStatus(repoRoot, wtPath, branch string) (dirty bool, unmergedCommits int, err error) {
	if wtPath != "" {
		if _, statErr := os.Stat(wtPath); statErr == nil {
			out, gitErr := runGit(wtPath, "status", "--porcelain")
			if gitErr != nil {
				return false, 0, fmt.Errorf("git status in worktree %s: %w", wtPath, gitErr)
			}
			for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
				if strings.TrimSpace(line) == "" {
					continue
				}
				if IsSharedSymlinkStatusLine(repoRoot, wtPath, line) {
					continue
				}
				dirty = true
				break
			}
		}
	}
	if branch != "" && IsGitRepo(repoRoot) {
		if _, verifyErr := runGit(repoRoot, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); verifyErr == nil {
			out, gitErr := runGit(repoRoot, "rev-list", "--count", "HEAD.."+branch)
			if gitErr != nil {
				return dirty, 0, fmt.Errorf("git rev-list HEAD..%s: %w", branch, gitErr)
			}
			n, convErr := strconv.Atoi(strings.TrimSpace(out))
			if convErr != nil {
				return dirty, 0, fmt.Errorf("parse rev-list count %q: %w", out, convErr)
			}
			unmergedCommits = n
		}
	}
	return dirty, unmergedCommits, nil
}

// Remove safely tears down a member's git worktree and branch.
// When force is false, refuses if dirty files or unmerged commits are present.
func Remove(repoRoot, wtPath, branch string, force bool) error {
	if !force {
		dirty, unmerged, err := InspectStatus(repoRoot, wtPath, branch)
		if err != nil {
			return err
		}
		if dirty {
			return fmt.Errorf("%w: %s (请先提交/清理改动或使用 --force)", ErrDirtyWorktree, wtPath)
		}
		if unmerged > 0 {
			return fmt.Errorf("%w: 分支 %s 领先主仓 %d 个提交（请先合并或使用 --force）", ErrUnmergedCommits, branch, unmerged)
		}
	}

	if wtPath != "" {
		if _, statErr := os.Stat(wtPath); statErr == nil {
			if _, err := runGit(repoRoot, "worktree", "remove", "--force", wtPath); err != nil {
				// Fallback to filesystem remove + prune if git lost track of it.
				if rmErr := os.RemoveAll(wtPath); rmErr != nil {
					return fmt.Errorf("remove worktree %s: %w (fallback rm: %v)", wtPath, err, rmErr)
				}
				_, _ = runGit(repoRoot, "worktree", "prune")
			}
		} else {
			_, _ = runGit(repoRoot, "worktree", "prune")
		}
		// Try removing empty <hiveHome>/worktrees/<sessionID> parent directory.
		_ = os.Remove(filepath.Dir(wtPath))
	}

	if branch != "" && IsGitRepo(repoRoot) {
		if _, verifyErr := runGit(repoRoot, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); verifyErr == nil {
			if _, err := runGit(repoRoot, "branch", "-D", branch); err != nil {
				return fmt.Errorf("delete branch %s: %w", branch, err)
			}
		}
	}
	return nil
}

func runGit(dir string, args ...string) (string, error) {
	cmdArgs := append([]string{"-C", dir}, args...)
	cmd := exec.Command("git", cmdArgs...)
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
