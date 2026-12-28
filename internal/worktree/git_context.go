package worktree

import (
	"os"
	"path/filepath"
	"strings"
)

// GitFileStatus describes a single modified/staged/untracked file in a working tree.
type GitFileStatus struct {
	Code string `json:"code"` // XY porcelain code (e.g. " M", "M ", "??")
	Path string `json:"path"`
}

// GitContext holds real-time Git metadata faithful to the exact directory inspected
// (never silently jumping from a linked worktree back to the main repository's branch or folder).
type GitContext struct {
	WorkDir          string          `json:"work_dir"`
	FolderName       string          `json:"folder_name"`
	IsGit            bool            `json:"is_git"`
	IsLinkedWorktree bool            `json:"is_linked_worktree"`
	CommonRepoRoot   string          `json:"common_repo_root,omitempty"`
	Branch           string          `json:"branch,omitempty"`
	HeadSHA          string          `json:"head_sha,omitempty"`
	HeadSubject      string          `json:"head_subject,omitempty"`
	StagedCount      int             `json:"staged_count"`
	ModifiedCount    int             `json:"modified_count"`
	UntrackedCount   int             `json:"untracked_count"`
	ChangedFiles     []GitFileStatus `json:"changed_files,omitempty"`
	DiffText         string          `json:"diff_text,omitempty"`
}

// InspectGitContext probes dir directly and reports its true worktree folder, active branch,
// linked-worktree status, dirty file summary, and optional bounded unified diff.
func InspectGitContext(dir string, includeDiff bool) GitContext {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		if cwd, err := os.Getwd(); err == nil {
			trimmed = cwd
		}
	}
	normDir, err := NormalizePath(trimmed)
	if err != nil {
		normDir = filepath.Clean(trimmed)
	}

	ctx := GitContext{
		WorkDir:    normDir,
		FolderName: filepath.Base(normDir),
	}
	if normDir == "" {
		return ctx
	}
	if fi, serr := os.Stat(normDir); serr != nil || !fi.IsDir() {
		return ctx
	}

	topRaw, err := runGit(normDir, "rev-parse", "--show-toplevel")
	if err != nil || strings.TrimSpace(topRaw) == "" {
		// Plain non-Git folder: zero error, faithful directory display.
		return ctx
	}
	topDir, err := NormalizePath(strings.TrimSpace(topRaw))
	if err != nil {
		topDir = filepath.Clean(strings.TrimSpace(topRaw))
	}
	ctx.WorkDir = topDir
	ctx.FolderName = filepath.Base(topDir)
	ctx.IsGit = true

	// Linked worktrees have a regular `.git` file pointing to `<common>/.git/worktrees/<name>`.
	if gitEntry, serr := os.Lstat(filepath.Join(topDir, ".git")); serr == nil && !gitEntry.IsDir() {
		ctx.IsLinkedWorktree = true
	}
	if mainRoot, merr := ResolveMainRepoRoot(topDir); merr == nil && mainRoot != "" && mainRoot != topDir {
		ctx.CommonRepoRoot = mainRoot
	}

	ctx.Branch = CurrentBranch(topDir)
	if headLine, herr := runGit(topDir, "log", "-1", "--format=%h\t%s"); herr == nil {
		parts := strings.SplitN(strings.TrimSpace(headLine), "\t", 2)
		if len(parts) >= 1 {
			ctx.HeadSHA = strings.TrimSpace(parts[0])
		}
		if len(parts) == 2 {
			ctx.HeadSubject = strings.TrimSpace(parts[1])
		}
	}

	commonForSymlink := ctx.CommonRepoRoot
	if commonForSymlink == "" {
		commonForSymlink = topDir
	}
	if stOut, serr := runGit(topDir, "status", "--porcelain"); serr == nil {
		for _, line := range strings.Split(strings.TrimRight(stOut, "\n"), "\n") {
			if len(line) < 4 {
				continue
			}
			if ctx.IsLinkedWorktree && IsSharedSymlinkStatusLine(commonForSymlink, topDir, line) {
				continue
			}
			xy := line[:2]
			pathPart := strings.TrimSpace(line[3:])
			switch {
			case xy == "??":
				ctx.UntrackedCount++
			default:
				if xy[0] != ' ' && xy[0] != '?' {
					ctx.StagedCount++
				}
				if xy[1] != ' ' && xy[1] != '?' {
					ctx.ModifiedCount++
				}
			}
			if len(ctx.ChangedFiles) < 60 {
				ctx.ChangedFiles = append(ctx.ChangedFiles, GitFileStatus{
					Code: xy,
					Path: pathPart,
				})
			}
		}
	}

	if includeDiff {
		var diffBuilder strings.Builder
		if d1, derr := runGit(topDir, "diff", "--no-color"); derr == nil && strings.TrimSpace(d1) != "" {
			diffBuilder.WriteString(d1)
		}
		if d2, derr := runGit(topDir, "diff", "--cached", "--no-color"); derr == nil && strings.TrimSpace(d2) != "" {
			if diffBuilder.Len() > 0 {
				diffBuilder.WriteString("\n")
			}
			diffBuilder.WriteString(d2)
		}
		rawDiff := strings.TrimRight(diffBuilder.String(), "\n")
		if rawDiff != "" {
			lines := strings.Split(rawDiff, "\n")
			if len(lines) > 200 {
				lines = append(lines[:200], "... (diff 已截断，仅展示前 200 行)")
			}
			ctx.DiffText = strings.Join(lines, "\n")
		}
	}

	return ctx
}
