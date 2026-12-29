package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/tui"
	"github.com/wanyakun/hive/internal/worktree"
)

func newProjectCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "project",
		Short: "管理单仓/多仓项目与基于分支批量创建 Git Worktree 项目",
	}
	cmd.AddCommand(
		newProjectInspectBranchesCmd(),
		newProjectCreateWorktreeCmd(),
	)
	return cmd
}

func newProjectInspectBranchesCmd() *cobra.Command {
	var fetchRemote bool
	cmd := &cobra.Command{
		Use:   "inspect-branches [dir...]",
		Short: "检视一个或多个源仓库的本地分支、远端分支与占用状态",
		RunE: func(cmd *cobra.Command, args []string) error {
			dirs := args
			if len(dirs) == 0 {
				cwd, err := os.Getwd()
				if err != nil {
					return err
				}
				dirs = []string{cwd}
			}
			expanded := worktree.ExpandSourceRepoDirs(dirs)
			infos, err := worktree.InspectRepoBranches(expanded, fetchRemote)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(infos)
			}
			for _, info := range infos {
				if !info.IsGit {
					fmt.Printf("• %s (%s) [非 Git 目录]\n", info.Name, info.SourcePath)
					continue
				}
				remoteState := "纯本地仓库（无远端）"
				if info.HasRemote {
					remoteState = fmt.Sprintf("远端分支 %d 个", len(info.RemoteBranches))
				}
				fmt.Printf("• %s  源分支: %s  │  本地分支 %d 个 · %s\n",
					info.Name, info.SourceBranch, len(info.LocalBranches), remoteState)
				if info.FetchWarning != "" {
					fmt.Printf("  ⚠ Fetch 提示: %s\n", info.FetchWarning)
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&fetchRemote, "fetch", false, "先对含远端的源仓库并发执行 git fetch --prune --all")
	return cmd
}

func newProjectCreateWorktreeCmd() *cobra.Command {
	var (
		fromDirs       []string
		intoDir        string
		newBranch      string
		checkoutBranch string
		baseRef        string
		fetchRemote    bool
		initSubmodules bool
		linkShared     bool
		planJSONPath   string
		noSession      bool
		progressJSONL  bool
	)

	cmd := &cobra.Command{
		Use:   "create-wt [project-name]",
		Short: "基于源仓库的本地或远端分支创建单仓/多仓 Git Worktree 项目",
		RunE: func(cmd *cobra.Command, args []string) error {
			var input worktree.CreateWorktreeProjectInput

			if strings.TrimSpace(planJSONPath) != "" {
				var raw []byte
				var err error
				if planJSONPath == "-" {
					raw, err = io.ReadAll(os.Stdin)
				} else {
					raw, err = os.ReadFile(planJSONPath)
				}
				if err != nil {
					return fmt.Errorf("读取 Worktree 计划 JSON 失败: %w", err)
				}
				if err := json.Unmarshal(raw, &input); err != nil {
					return fmt.Errorf("解析 Worktree 计划 JSON 失败: %w", err)
				}
			} else {
				if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
					return fmt.Errorf("请指定新项目名称，例如: hive project create-wt <project-name> --from <dir> --new-branch <branch>")
				}
				input.ProjectName = strings.TrimSpace(args[0])
				if len(fromDirs) == 0 {
					cwd, err := os.Getwd()
					if err != nil {
						return err
					}
					fromDirs = []string{cwd}
				}
				expanded := worktree.ExpandSourceRepoDirs(fromDirs)
				if len(expanded) == 0 {
					return fmt.Errorf("未找到有效的源仓库目录")
				}
				if strings.TrimSpace(intoDir) == "" {
					firstParent := filepath.Dir(expanded[0])
					if len(fromDirs) == 1 {
						if norm, err := worktree.NormalizePath(fromDirs[0]); err == nil && !worktree.HasGitDir(norm) {
							firstParent = filepath.Dir(norm)
						}
					}
					intoDir = firstParent
				}
				input.ParentDir = intoDir

				if fetchRemote {
					_, _ = worktree.InspectRepoBranches(expanded, true)
				}

				action := "new_branch"
				target := strings.TrimSpace(newBranch)
				if strings.TrimSpace(checkoutBranch) != "" {
					action = "checkout"
					target = strings.TrimSpace(checkoutBranch)
				}
				if target == "" {
					return fmt.Errorf("请通过 --new-branch <新分支名> 或 --branch <已有分支名> 指定目标分支")
				}

				for _, d := range expanded {
					input.Repos = append(input.Repos, worktree.RepoWorktreePlan{
						SourcePath:   d,
						Action:       action,
						BaseRef:      strings.TrimSpace(baseRef),
						TargetBranch: target,
					})
				}
				input.InitSubmodules = initSubmodules
				input.LinkShared = linkShared
			}

			if len(input.SharedDirs) == 0 && input.LinkShared {
				cfgRoot := input.ParentDir
				if len(input.Repos) > 0 && input.Repos[0].SourcePath != "" {
					cfgRoot = input.Repos[0].SourcePath
				}
				if cfg, cerr := config.LoadRepoConfig(cfgRoot); cerr == nil && len(cfg.Worktree.SharedDirs) > 0 {
					input.SharedDirs = cfg.Worktree.SharedDirs
				}
			}

			var progressFn func(worktree.WorktreeProgressEvent)
			if progressJSONL {
				progressFn = func(ev worktree.WorktreeProgressEvent) {
					if b, merr := json.Marshal(ev); merr == nil {
						fmt.Fprintln(os.Stderr, string(b))
					}
				}
			}

			res, err := worktree.CreateWorktreeProjectWithProgress(input, progressFn)
			if err != nil {
				return err
			}

			if !noSession && !flagJSON {
				_, _, _ = tui.AddProjectDir(res.ProjectRoot)
				ctx := context.Background()
				if client, cerr := ensureClient(ctx); cerr == nil {
					var out map[string]any
					_ = client.Call(ctx, "session.create", daemon.CreateSessionParams{
						Name:        filepath.Base(res.ProjectRoot),
						RepoRoot:    res.ProjectRoot,
						Mode:        "solo",
						SubRepos:    res.SubRepos,
						CoordDriver: "agy",
						Phase:       "PLANNING",
					}, &out)
				}
			}

			if flagJSON {
				return printJSON(res)
			}
			fmt.Printf("✓ 已创建 Worktree 项目: %s\n", res.ProjectRoot)
			if res.SingleRepo {
				fmt.Printf("  模式: 单仓独立 Worktree (分支: %s)\n", worktree.CurrentBranch(res.ProjectRoot))
			} else {
				for _, sr := range res.SubRepos {
					fmt.Printf("  • %s -> %s (%s)\n", sr.Name, sr.EffectivePath, sr.BaseBranch)
				}
			}
			return nil
		},
	}

	cmd.Flags().StringArrayVar(&fromDirs, "from", nil, "源仓库目录或外层项目目录（可重复指定多个）")
	cmd.Flags().StringVar(&intoDir, "into", "", "新项目存放的父目录（默认与源目录同级）")
	cmd.Flags().StringVar(&newBranch, "new-branch", "", "基于源分支创建的新分支名称")
	cmd.Flags().StringVar(&checkoutBranch, "branch", "", "检出已存在的本地或远端分支名称")
	cmd.Flags().StringVar(&baseRef, "base", "", "源分支（本地或远端分支名；留空默认使用来源仓库当前分支）")
	cmd.Flags().BoolVar(&fetchRemote, "fetch", false, "创建前先同步各源仓库远端分支")
	cmd.Flags().BoolVar(&initSubmodules, "submodules", false, "自动初始化并更新 Git 子模块")
	cmd.Flags().BoolVar(&linkShared, "link-shared", false, "软链复用主仓依赖目录 (.venv / node_modules)")
	cmd.Flags().StringVar(&planJSONPath, "plan-json", "", "从 JSON 文件或 '-' (stdin) 读取完整 CreateWorktreeProjectInput")
	cmd.Flags().BoolVar(&noSession, "no-session", false, "仅创建 Worktree 项目，不自动注册默认会话")
	cmd.Flags().BoolVar(&progressJSONL, "progress-jsonl", false, "向 stderr 实时流式输出 JSONL 逐仓创建进度事件")
	return cmd
}
