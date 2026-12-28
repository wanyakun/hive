package main

import (
	"context"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/wanyakun/hive/internal/cockpit"
	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/tui"
	"github.com/wanyakun/hive/internal/worktree"
)

func newCockpitCmd() *cobra.Command {
	var autoCoord bool
	var noAutoCoord bool
	cmd := &cobra.Command{
		Use:     "cockpit [session]",
		Aliases: []string{"3col"},
		Short:   "单终端窗口内一步直入零跳转左中右三列工作台（左:项目/Session/角色树 | 中:CLI/Shell/代码Diff | 右:Git/动态/留言/文件）",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sel := ""
			if len(args) > 0 {
				sel = args[0]
			}
			startCoord := autoCoord && !noAutoCoord
			return launchCockpitSession(cmd.Context(), sel, startCoord)
		},
	}
	cmd.Flags().BoolVar(&autoCoord, "auto-coord", false, "启动时自动在中列拉起 @coord 原生 CLI（默认按需点击启动，防止与外部会话冲突）")
	cmd.Flags().BoolVar(&noAutoCoord, "no-auto-coord", false, "启动时不自动在中列拉起 @coord 原生 CLI（兼容旧参数）")
	return cmd
}

func launchCockpitSession(ctx context.Context, explicitSelector string, startCoordLive bool) error {
	client, err := ensureClient(ctx)
	if err != nil {
		return err
	}
	cwd, _ := os.Getwd()
	workDir, _ := worktree.ResolveWorktreeRoot(cwd)
	if strings.TrimSpace(workDir) == "" {
		workDir = cwd
	}
	sid := ""
	if sel := currentSelector(explicitSelector); sel != "" {
		sess, err := resolveSession(ctx, client, sel)
		if err != nil {
			return err
		}
		sid = sess.ID
		workDir = sess.RepoRoot
	} else {
		sid = pickInitialWorkspaceSession(ctx, client, workDir)
	}
	exe, err := os.Executable()
	if err != nil {
		exe = "hive"
	}
	return cockpit.EnsureWorkspaceAndAttach(exe, sid, workDir, startCoordLive)
}

func newCockpitPaneCmd(use, role string) *cobra.Command {
	var workspace bool
	cmd := &cobra.Command{
		Use:    use,
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stopSig()

			client, err := ensureClient(sigCtx)
			if err != nil {
				return err
			}
			isWorkspace := workspace || os.Getenv("HIVE_COCKPIT_WORKSPACE") == "1"

			cwd, _ := os.Getwd()
			repoRoot, _ := worktree.ResolveWorktreeRoot(cwd)
			if strings.TrimSpace(repoRoot) == "" {
				repoRoot = cwd
			}
			sid := ""

			if isWorkspace {
				if sel := currentSelector(""); sel != "" {
					if sess, serr := resolveSession(sigCtx, client, sel); serr == nil {
						sid = sess.ID
						repoRoot = sess.RepoRoot
					}
				}
				if sid == "" {
					if foc, _, ferr := cockpit.ReadWorkspaceFocus(); ferr == nil && strings.TrimSpace(foc.SessionID) != "" {
						sid = foc.SessionID
						if strings.TrimSpace(foc.RepoRoot) != "" {
							repoRoot = foc.RepoRoot
						}
					}
				}
				if sid == "" {
					sid = pickInitialWorkspaceSession(sigCtx, client, repoRoot)
				}
			} else {
				sess, err := resolveSession(sigCtx, client, "")
				if err != nil {
					return err
				}
				sid = sess.ID
				repoRoot = sess.RepoRoot
			}

			cfg, _ := config.LoadRepoConfig(repoRoot)
			if cfg == nil {
				cfg = config.DefaultConfig()
			}
			_, err = tui.RunConsole(sigCtx, client, tui.BoardOptions{
				InitialSessionID: sid,
				RepoRoot:         repoRoot,
				DefaultName:      worktree.DefaultSessionName(repoRoot),
				DefaultDriver:    cfg.Coordinator.Driver,
				DefaultModel:     cfg.Coordinator.Model,
				CockpitRole:      role,
				WorkspaceMode:    isWorkspace,
			})
			return err
		},
	}
	cmd.Flags().BoolVar(&workspace, "workspace", false, "启用跨项目/跨 Session 零跳转统一三列工作台模式")
	return cmd
}

func newCockpitHealCmd() *cobra.Command {
	var (
		tmuxSess      string
		preferredRole string
	)
	cmd := &cobra.Command{
		Use:    "_cockpit-heal",
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			exe, err := os.Executable()
			if err != nil {
				exe = "hive"
			}
			_, err = cockpit.HealWorkspaceLayout(exe, tmuxSess, preferredRole)
			return err
		},
	}
	cmd.Flags().StringVar(&tmuxSess, "tmux-session", cockpit.WorkspaceTmuxSession, "目标 tmux 工作台会话名")
	cmd.Flags().StringVar(&preferredRole, "preferred-role", "", "优先恢复到中列的 @hive_role")
	return cmd
}

func newCockpitModalCmd() *cobra.Command {
	var (
		kind       string
		repoFlag   string
		memberFlag string
	)
	cmd := &cobra.Command{
		Use:    "_cockpit-modal",
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stopSig()

			client, err := ensureClient(sigCtx)
			if err != nil {
				return err
			}

			cwd, _ := os.Getwd()
			repoRoot := strings.TrimSpace(repoFlag)
			sid := ""

			if sel := currentSelector(""); sel != "" {
				if sess, serr := resolveSession(sigCtx, client, sel); serr == nil {
					sid = sess.ID
					if repoRoot == "" {
						repoRoot = sess.RepoRoot
					}
				}
			}
			if foc, _, ferr := cockpit.ReadWorkspaceFocus(); ferr == nil {
				if sid == "" && strings.TrimSpace(foc.SessionID) != "" {
					sid = foc.SessionID
				}
				if repoRoot == "" && strings.TrimSpace(foc.RepoRoot) != "" {
					repoRoot = foc.RepoRoot
				}
				if strings.TrimSpace(memberFlag) == "" && strings.TrimSpace(foc.MemberName) != "" {
					memberFlag = foc.MemberName
				}
			}
			if repoRoot == "" {
				if wt, werr := worktree.ResolveWorktreeRoot(cwd); werr == nil && wt != "" {
					repoRoot = wt
				} else {
					repoRoot = cwd
				}
			}
			if sid == "" {
				sid = pickInitialWorkspaceSession(sigCtx, client, repoRoot)
			}

			cfg, _ := config.LoadRepoConfig(repoRoot)
			if cfg == nil {
				cfg = config.DefaultConfig()
			}
			_, err = tui.RunConsole(sigCtx, client, tui.BoardOptions{
				InitialSessionID: sid,
				RepoRoot:         repoRoot,
				DefaultName:      worktree.DefaultSessionName(repoRoot),
				DefaultDriver:    cfg.Coordinator.Driver,
				DefaultModel:     cfg.Coordinator.Model,
				WorkspaceMode:    true,
				PopupModalKind:   strings.TrimSpace(kind),
				PopupRepoRoot:    strings.TrimSpace(repoFlag),
				PopupMemberName:  strings.TrimSpace(memberFlag),
			})
			return err
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "help", "弹窗类型 (add-project|new-session|add-worker|switch-model|settings|help|palette)")
	cmd.Flags().StringVar(&repoFlag, "repo", "", "目标项目目录")
	cmd.Flags().StringVar(&memberFlag, "member", "", "目标成员名称")
	return cmd
}

func newCockpitToggleSideCmd() *cobra.Command {
	var (
		tmuxSess string
		side     string
	)
	cmd := &cobra.Command{
		Use:    "_cockpit-toggle-side",
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			switch strings.ToLower(strings.TrimSpace(side)) {
			case "left":
				_, err := cockpit.ToggleLeftSidebarInSession(tmuxSess)
				return err
			case "right":
				_, err := cockpit.ToggleRightInspectorInSession(tmuxSess)
				return err
			default:
				return nil
			}
		},
	}
	cmd.Flags().StringVar(&tmuxSess, "tmux-session", cockpit.WorkspaceTmuxSession, "目标 tmux 工作台会话名")
	cmd.Flags().StringVar(&side, "side", "right", "要折叠或展开的侧栏 (left|right)")
	return cmd
}
