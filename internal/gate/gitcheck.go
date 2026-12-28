package gate

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/worktree"
)

// ResolveMemberWorkDir returns the effective working directory for a member.
func ResolveMemberWorkDir(repoRoot string, m *store.Member) string {
	if m != nil && m.WorkspaceMode == "worktree" && strings.TrimSpace(m.WorktreePath) != "" {
		return m.WorktreePath
	}
	return repoRoot
}

// ValidatePatchSubmission enforces Git commit SHA validity, clean working tree checks on
// protected_paths (falling back to the full tree if none of protected_paths exist), and
// optional pre_patch_cmd validation. Returns the canonical 40-char commit SHA.
func ValidatePatchSubmission(ctx context.Context, workDir string, gatesCfg config.GatesConfig, commitSHA string) (string, error) {
	resolvedSHA := strings.TrimSpace(commitSHA)
	isGit := workDir != "" && worktree.IsGitRepo(workDir)

	if gatesCfg.RequireCleanGitOnPatch && isGit {
		if resolvedSHA == "" {
			return "", fmt.Errorf("%w: 发布 PATCH 必须先在本地 git commit 并提供有效的 commit SHA（--commit）", store.ErrPatchGateFailed)
		}
		shaOut, err := runGit(ctx, workDir, "rev-parse", "--verify", resolvedSHA+"^{commit}")
		if err != nil {
			return "", fmt.Errorf("%w: commit SHA %q 无效或不存在于仓库 %s: %v", store.ErrPatchGateFailed, resolvedSHA, workDir, err)
		}
		resolvedSHA = strings.TrimSpace(shaOut)

		// Determine which protected_paths exist in workDir; if none exist, check full tree.
		var checkPaths []string
		for _, p := range gatesCfg.ProtectedPaths {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			abs := filepath.Join(workDir, p)
			if _, err := os.Stat(abs); err == nil {
				checkPaths = append(checkPaths, p)
			}
		}

		statusArgs := []string{"status", "--porcelain"}
		if len(checkPaths) > 0 {
			statusArgs = append(statusArgs, "--")
			statusArgs = append(statusArgs, checkPaths...)
		}
		dirtyOut, err := runGit(ctx, workDir, statusArgs...)
		if err != nil {
			return "", fmt.Errorf("%w: 检查 git 工作树洁净度失败: %v", store.ErrPatchGateFailed, err)
		}
		repoRoot, _ := worktree.ResolveRepoRoot(workDir)
		var dirtyLines []string
		for _, line := range strings.Split(strings.TrimRight(dirtyOut, "\n"), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			if repoRoot != "" && worktree.IsSharedSymlinkStatusLine(repoRoot, workDir, line) {
				continue
			}
			dirtyLines = append(dirtyLines, line)
		}
		if len(dirtyLines) > 0 {
			return "", fmt.Errorf("%w: 工作树 %s 存在未提交改动，请先 git commit 后再发布 PATCH:\n%s",
				store.ErrPatchGateFailed, workDir, strings.Join(dirtyLines, "\n"))
		}
	}

	if cmdStr := strings.TrimSpace(gatesCfg.PrePatchCmd); cmdStr != "" && workDir != "" {
		cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(cmdCtx, "sh", "-c", cmdStr)
		cmd.Dir = workDir
		var combined bytes.Buffer
		cmd.Stdout = &combined
		cmd.Stderr = &combined
		if err := cmd.Run(); err != nil {
			out := strings.TrimSpace(combined.String())
			if len(out) > 600 {
				out = out[len(out)-600:]
			}
			return "", fmt.Errorf("%w: pre_patch_cmd (%s) 校验未通过: %v\n%s",
				store.ErrPatchGateFailed, cmdStr, err, out)
		}
	}

	return resolvedSHA, nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
