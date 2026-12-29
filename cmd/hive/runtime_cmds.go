package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/wanyakun/hive/internal/bootstrap"
	"github.com/wanyakun/hive/internal/cockpit"
	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/mcpserver"
	"github.com/wanyakun/hive/internal/memory"
	"github.com/wanyakun/hive/internal/ptyhost"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/tui"
	"github.com/wanyakun/hive/internal/worktree"
)

func newMCPCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "启动标准 MCP stdio JSON-RPC 2.0 Server（供 agy / codex 原生调用）",
		RunE: func(cmd *cobra.Command, args []string) error {
			sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stopSig()

			client, err := newDaemonClient()
			if err != nil {
				return err
			}
			srv := mcpserver.New(client, mcpserver.DefaultOptions())
			return srv.Serve(sigCtx, os.Stdin, os.Stdout)
		},
	}
}

func newMCPInstallCmd() *cobra.Command {
	var (
		targetDriver string
		dryRun       bool
	)
	cmd := &cobra.Command{
		Use:   "mcp-install",
		Short: "一键向本机 agy / codex 注册 hive MCP Server",
		RunE: func(cmd *cobra.Command, args []string) error {
			exe, err := os.Executable()
			if err != nil {
				exe = "hive"
			}
			cmds, err := bootstrap.InstallMCPCommands(exe, targetDriver)
			if err != nil {
				return err
			}
			if dryRun {
				if flagJSON {
					return printJSON(map[string]any{"commands": cmds})
				}
				for _, argv := range cmds {
					fmt.Println(strings.Join(argv, " "))
				}
				return nil
			}
			var results []map[string]any
			for _, argv := range cmds {
				c := exec.Command(argv[0], argv[1:]...)
				out, runErr := c.CombinedOutput()
				entry := map[string]any{
					"command": strings.Join(argv, " "),
					"ok":      runErr == nil,
					"output":  strings.TrimSpace(string(out)),
				}
				if runErr != nil {
					entry["error"] = runErr.Error()
				}
				results = append(results, entry)
				if !flagJSON {
					if runErr == nil {
						fmt.Printf("✓ 已注册: %s\n", strings.Join(argv, " "))
					} else {
						fmt.Printf("✗ 注册失败 (%s): %v %s\n", strings.Join(argv, " "), runErr, strings.TrimSpace(string(out)))
					}
				}
			}
			if flagJSON {
				return printJSON(results)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&targetDriver, "driver", "all", "目标 CLI 驱动（agy | codex | all）")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "仅打印注册命令而不执行")
	return cmd
}

func newCoordCmd() *cobra.Command {
	var printCmd bool
	cmd := &cobra.Command{
		Use:   "coord",
		Short: "以 100% 原生 agy / codex CLI 进入当前 Hive Session 的 @coord 对话",
		RunE: func(cmd *cobra.Command, args []string) error {
			return launchCoordSession(cmd.Context(), "", false, printCmd)
		},
	}
	cmd.Flags().BoolVar(&printCmd, "print-cmd", false, "仅打印将要 exec 的原生命令而不真正替换进程")
	return cmd
}

func newResumeCmd() *cobra.Command {
	var (
		split    bool
		printCmd bool
	)
	cmd := &cobra.Command{
		Use:   "resume [session]",
		Short: "恢复进入指定的已有 Hive Session（左屏无损续接 @coord 原生会话）",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sel := ""
			if len(args) > 0 {
				sel = args[0]
			}
			return launchCoordSession(cmd.Context(), sel, split, printCmd)
		},
	}
	cmd.Flags().BoolVar(&split, "split", false, "自动右侧原生分屏打开伴生 hive board 看板")
	cmd.Flags().BoolVar(&printCmd, "print-cmd", false, "仅打印将要执行的原生命令")
	return cmd
}

func newOpenCmd() *cobra.Command {
	var printCmd bool
	cmd := &cobra.Command{
		Use:     "open <member>",
		Aliases: []string{"attach"},
		Short:   "用原生 agy / codex 终端接管指定成员（退出后自动归还 hived 托管）",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			sess, err := resolveSession(ctx, client, "")
			if err != nil {
				return err
			}
			var st store.SessionStatus
			if err := client.Call(ctx, "session.status", daemon.SessionIDParams{SessionID: sess.ID}, &st); err != nil {
				return err
			}
			targetName := strings.TrimPrefix(strings.TrimSpace(args[0]), "@")
			var target *store.Member
			for i := range st.Members {
				if st.Members[i].Name == targetName {
					target = &st.Members[i]
					break
				}
			}
			if target == nil {
				return fmt.Errorf("当前 Session %s (%s) 不存在成员 @%s", sess.ID, sess.Name, targetName)
			}

			if printCmd {
				argv, workDir, err := bootstrap.BuildAttachCommand(st.Session, *target)
				if err != nil {
					return err
				}
				if flagJSON {
					return printJSON(map[string]any{
						"session_id": sess.ID,
						"member":     target.Name,
						"work_dir":   workDir,
						"argv":       argv,
					})
				}
				fmt.Printf("WorkDir: %s\nCommand: %s\n", workDir, strings.Join(argv, " "))
				return nil
			}

			needRestoreWaiting := false
			baseLiveTerminals := target.LiveTerminals
			if target.Role != "coordinator" && strings.EqualFold(strings.TrimSpace(target.State), "working") {
				followCtx, stopFollowSig := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
				followRes, ferr := followWorkingTurnBeforeAttach(followCtx, client, st.Session, *target, followWorkingOptions{
					In:  os.Stdin,
					Out: os.Stderr,
				})
				stopFollowSig()
				if ferr != nil {
					return ferr
				}
				if followRes.Outcome == followOutcomeQuit {
					return nil
				}
				st.Session = followRes.Session
				updatedTarget := followRes.Member
				target = &updatedTarget
				baseLiveTerminals = target.LiveTerminals
				needRestoreWaiting = followRes.NeedRestoreWaiting
			}

			for {
				var failedArgv []string
				runErr := withHumanTakeoverGuard(client, sess.ID, target.Name, needRestoreWaiting, func() error {
					argv, workDir, err := bootstrap.BuildAttachCommand(st.Session, *target)
					if err != nil {
						return err
					}
					failedArgv = argv
					setCurrentTmuxPaneCrashed(false)

					extraEnv := map[string]string{
						"HIVE_SESSION_ID": sess.ID,
						"HIVE_AGENT_NAME": target.Name,
						"HIVE_AGENT":      target.Name,
						"HIVE_GOVERNANCE": st.Session.EffectiveGovernance(false),
						"HIVE_ATLAS_PATH": memory.AtlasPath(st.Session.RepoRoot),
					}
					fmt.Fprintf(os.Stderr, "\033[36m── HIVE @%s │ 会话: %s (%s) │ 驱动: %s │ 共驾模式（新任务自动唤醒开启，需暂停可运行 hive worker pause %s）──\033[0m\n",
						target.Name, st.Session.Name, sess.ID, target.Driver, target.Name)

					if ptyhost.IsInteractiveTerminal() {
						paths, perr := config.ResolveHomePaths()
						if perr != nil {
							return perr
						}
						bridgeCtx, bridgeCancel := context.WithCancel(ctx)
						defer bridgeCancel()

						// Prefer shared out-of-process `hive-pty-host` so Desktop & Terminal share
						// the exact same native Agent CLI PTY seamlessly when both are open.
						if _, herr := ptyhost.EnsureSharedHostRunning(paths.Root); herr == nil {
							err = ptyhost.RunSharedInteractive(ctx, ptyhost.SpawnOrAttachOptions{
								HiveHome:   paths.Root,
								LogicalKey: ptyhost.AgentLogicalKey(sess.ID, target.Name),
								SessionID:  sess.ID,
								MemberName: target.Name,
								Driver:     target.Driver,
								Title:      "@" + target.Name,
								WorkDir:    workDir,
								Argv:       argv,
								ExtraEnv:   extraEnv,
							}, "", func(sharedSess *ptyhost.SharedSession) {
								var wakeMu sync.Mutex
								lastSeq := 0
								go daemon.RunTerminalWakeBridge(bridgeCtx, paths, daemon.TerminalBridgeParams{
									SessionID:  sess.ID,
									MemberName: target.Name,
									Source:     "hive-open",
									PID:        sharedSess.PID(),
								}, func(ev daemon.TerminalWakeEvent) {
									wakeMu.Lock()
									if ev.TriggerSeq > 0 && ev.TriggerSeq <= lastSeq {
										wakeMu.Unlock()
										return
									}
									if ev.TriggerSeq > lastSeq {
										lastSeq = ev.TriggerSeq
									}
									wakeMu.Unlock()
									go func(prompt string) {
										_ = sharedSess.InjectWakePrompt(bridgeCtx, prompt, 10*time.Second)
									}(ev.Prompt)
								})
								if needRestoreWaiting {
									go restoreWorkerWaitingAfterBridge(
										bridgeCtx,
										client,
										sess.ID,
										target.Name,
										baseLiveTerminals,
										4*time.Second,
										40*time.Millisecond,
									)
								}
							})
							bridgeCancel()
							return err
						}

						err = ptyhost.RunTransparentInteractive(ctx, ptyhost.SpawnOptions{
							SessionID:  sess.ID,
							MemberName: target.Name,
							Argv:       argv,
							WorkDir:    workDir,
							ExtraEnv:   extraEnv,
						}, func(ptySess *ptyhost.Session) {
							var wakeMu sync.Mutex
							lastSeq := 0
							go daemon.RunTerminalWakeBridge(bridgeCtx, paths, daemon.TerminalBridgeParams{
								SessionID:  sess.ID,
								MemberName: target.Name,
								Source:     "hive-open",
								PID:        ptySess.Info().PID,
							}, func(ev daemon.TerminalWakeEvent) {
								wakeMu.Lock()
								if ev.TriggerSeq > 0 && ev.TriggerSeq <= lastSeq {
									wakeMu.Unlock()
									return
								}
								if ev.TriggerSeq > lastSeq {
									lastSeq = ev.TriggerSeq
								}
								wakeMu.Unlock()
								go func(prompt string) {
									_ = ptySess.InjectWakePrompt(bridgeCtx, prompt, 10*time.Second)
								}(ev.Prompt)
							})
							if needRestoreWaiting {
								go restoreWorkerWaitingAfterBridge(
									bridgeCtx,
									client,
									sess.ID,
									target.Name,
									baseLiveTerminals,
									4*time.Second,
									40*time.Millisecond,
								)
							}
						})
						bridgeCancel()
						return err
					}
					return bootstrap.RunInteractiveWithEnv(argv, workDir, extraEnv)
				})
				if runErr == nil || len(failedArgv) == 0 {
					setCurrentTmuxPaneCrashed(false)
					return runErr
				}
				if !promptRetryOnTerminalError("@"+target.Name, failedArgv, runErr) {
					setCurrentTmuxPaneCrashed(false)
					return runErr
				}
				// Refresh member metadata before retrying so latest native_session_id is resumed.
				needRestoreWaiting = false
				var freshSt store.SessionStatus
				if err := client.Call(ctx, "session.status", daemon.SessionIDParams{SessionID: sess.ID}, &freshSt); err == nil {
					st = freshSt
					for i := range st.Members {
						if st.Members[i].Name == target.Name {
							target = &st.Members[i]
							break
						}
					}
				}
			}
		},
	}
	cmd.Flags().BoolVar(&printCmd, "print-cmd", false, "仅打印原生接管命令而不真正启动")
	return cmd
}

func newBoardCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "board",
		Short: "打开纯净的结构化伴生看板 TUI（实时监控成员流、Plan、写锁与留言板）",
		RunE: func(cmd *cobra.Command, args []string) error {
			sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stopSig()

			client, err := ensureClient(sigCtx)
			if err != nil {
				return err
			}

			cwd, _ := os.Getwd()
			repoRoot, _ := worktree.ResolveRepoRoot(cwd)
			cfg, _ := config.LoadRepoConfig(repoRoot)
			if cfg == nil {
				cfg = config.DefaultConfig()
			}

			opts := tui.BoardOptions{
				RepoRoot:      repoRoot,
				DefaultName:   worktree.DefaultSessionName(repoRoot),
				DefaultDriver: cfg.Coordinator.Driver,
				DefaultModel:  cfg.Coordinator.Model,
				StartMode:     "home",
			}

			if sel := currentSelector(""); sel != "" {
				sess, err := resolveSession(sigCtx, client, sel)
				if err != nil {
					return err
				}
				opts.InitialSessionID = sess.ID
				opts.RepoRoot = sess.RepoRoot
				opts.DefaultName = worktree.DefaultSessionName(sess.RepoRoot)
				opts.StartMode = ""
			} else if sess, err := resolveSession(sigCtx, client, ""); err == nil {
				opts.InitialSessionID = sess.ID
				opts.RepoRoot = sess.RepoRoot
				opts.DefaultName = worktree.DefaultSessionName(sess.RepoRoot)
				opts.StartMode = ""
			} else {
				isTTY := false
				if fi, statErr := os.Stdout.Stat(); statErr == nil && (fi.Mode()&os.ModeCharDevice) != 0 {
					isTTY = true
				}
				if !isTTY {
					return err
				}
			}

			summary, err := tui.RunConsole(sigCtx, client, opts)
			if err != nil {
				return err
			}
			if summary != nil && summary.ReloadRequested {
				return execReloadHive(summary)
			}
			printConsoleExitSummary(client, summary)
			return nil
		},
	}
}

func newUpCmd() *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "up",
		Short: "一键原生左右分屏：右侧打开 hive board 看板，左侧进入原生 @coord",
		RunE: func(cmd *cobra.Command, args []string) error {
			return launchCoordSession(cmd.Context(), "", true, dryRun)
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "仅预览探测到的分屏策略与左右启动命令")
	return cmd
}

func newPlanCmd() *cobra.Command {
	var (
		goalTitle string
		goalLine  string
		actor     string
	)
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "查看或更新当前 Hive Session 的结构化全局 Plan",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			sess, err := resolveSession(ctx, client, "")
			if err != nil {
				return err
			}
			if strings.TrimSpace(goalTitle) != "" {
				var existing store.PlanSpec
				if strings.TrimSpace(sess.PlanJSON) != "" && sess.PlanJSON != "{}" {
					_ = json.Unmarshal([]byte(sess.PlanJSON), &existing)
				}
				nextLine := goalLine
				if !cmd.Flags().Changed("line") && existing.GoalLine != "" {
					nextLine = existing.GoalLine
				}
				var updated store.Session
				if err := client.Call(ctx, "session.plan_update", daemon.PlanUpdateParams{
					SessionID: sess.ID,
					Actor:     actor,
					GoalTitle: goalTitle,
					GoalLine:  nextLine,
					Tasks:     existing.Tasks,
					Threads:   existing.Threads,
				}, &updated); err != nil {
					return err
				}
				if flagJSON {
					return printJSON(updated)
				}
				fmt.Printf("已更新 Session %s (%s) 的 Plan：%s\n", updated.ID, updated.Name, goalTitle)
				return nil
			}
			var spec store.PlanSpec
			_ = json.Unmarshal([]byte(sess.PlanJSON), &spec)
			if flagJSON {
				return printJSON(spec)
			}
			if spec.GoalTitle == "" && len(spec.Threads) == 0 && len(spec.Tasks) == 0 {
				fmt.Printf("Session %s (%s) 尚未设置 Plan。\n", sess.ID, sess.Name)
				return nil
			}
			fmt.Printf("目标: %s\n", spec.GoalTitle)
			if spec.GoalLine != "" {
				fmt.Printf("摘要: %s\n", spec.GoalLine)
			}
			for _, th := range spec.Threads {
				fmt.Printf("  - [%s] %s (@%s) %s\n", th.Status, th.Name, emptyDash(th.Owner), th.Summary)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&goalTitle, "goal", "", "设置全局目标标题")
	cmd.Flags().StringVar(&goalLine, "line", "", "设置目标补充说明")
	cmd.Flags().StringVar(&actor, "from", "human", "操作者（coord | human）")
	return cmd
}

func launchCoordSession(ctx context.Context, explicitSelector string, withSplit bool, dryRun bool) error {
	client, err := ensureClient(ctx)
	if err != nil {
		return err
	}
	sess, err := resolveSession(ctx, client, explicitSelector)
	if err != nil {
		return err
	}
	var st store.SessionStatus
	if err := client.Call(ctx, "session.status", daemon.SessionIDParams{SessionID: sess.ID}, &st); err != nil {
		return err
	}
	var coord *store.Member
	for i := range st.Members {
		if st.Session.IsLeadMember(&st.Members[i]) {
			coord = &st.Members[i]
			break
		}
	}
	if coord == nil {
		return fmt.Errorf("Session %s 缺少主控成员", sess.ID)
	}

	coordArgv, workDir, err := bootstrap.BuildCoordCommand(st.Session, *coord)
	if err != nil {
		return err
	}

	var splitPlan *bootstrap.SplitPlan
	if withSplit {
		exe, _ := os.Executable()
		p := bootstrap.DetectAndPlanSplit(exe, sess.ID, st.Session.RepoRoot)
		splitPlan = &p
	}

	if dryRun {
		payload := map[string]any{
			"session_id": sess.ID,
			"name":       sess.Name,
			"work_dir":   workDir,
			"coord_argv": coordArgv,
		}
		if splitPlan != nil {
			payload["split_plan"] = splitPlan
		}
		if flagJSON {
			return printJSON(payload)
		}
		if splitPlan != nil {
			fmt.Printf("右侧分屏后端: %s (supported=%v)\n", splitPlan.Backend, splitPlan.Supported)
			if splitPlan.Supported {
				fmt.Printf("右侧分屏命令: %s\n", strings.Join(splitPlan.Command, " "))
			} else {
				fmt.Printf("分屏提示:     %s\n", splitPlan.ManualGuide)
			}
		}
		fmt.Printf("左侧工作目录: %s\n", workDir)
		fmt.Printf("左侧原生命令: %s\n", strings.Join(coordArgv, " "))
		return nil
	}

	if splitPlan != nil {
		if splitPlan.Supported {
			if err := bootstrap.LaunchRightBoardSplit(*splitPlan); err != nil {
				fmt.Fprintf(os.Stderr, "提示：%v\n请手动在新分屏运行：%s\n", err, splitPlan.BoardCmd)
			}
		} else if splitPlan.ManualGuide != "" {
			fmt.Fprintln(os.Stderr, splitPlan.ManualGuide)
		}
	}

	extraEnv := map[string]string{
		"HIVE_SESSION_ID": sess.ID,
		"HIVE_AGENT_NAME": coord.Name,
		"HIVE_AGENT":      coord.Name,
		"HIVE_GOVERNANCE": st.Session.EffectiveGovernance(false),
		"HIVE_ATLAS_PATH": memory.AtlasPath(st.Session.RepoRoot),
	}
	for {
		setCurrentTmuxPaneCrashed(false)
		fmt.Fprintf(os.Stderr, "\033[36m── HIVE @%s │ 会话: %s (%s) │ 驱动: %s │ 切回看板: F1 / Alt+← (tmux) / ⌘[ (Ghostty) ──\033[0m\n",
			coord.Name, st.Session.Name, sess.ID, coord.Driver)
		var runErr error
		if ptyhost.IsInteractiveTerminal() {
			if paths, perr := config.ResolveHomePaths(); perr == nil {
				if _, herr := ptyhost.EnsureSharedHostRunning(paths.Root); herr == nil {
					bridgeCtx, bridgeCancel := context.WithCancel(ctx)
					runErr = ptyhost.RunSharedInteractive(ctx, ptyhost.SpawnOrAttachOptions{
						HiveHome:   paths.Root,
						LogicalKey: ptyhost.AgentLogicalKey(sess.ID, coord.Name),
						SessionID:  sess.ID,
						MemberName: coord.Name,
						Driver:     coord.Driver,
						Title:      "@" + coord.Name,
						WorkDir:    workDir,
						Argv:       coordArgv,
						ExtraEnv:   extraEnv,
					}, "", func(sharedSess *ptyhost.SharedSession) {
						var wakeMu sync.Mutex
						lastSeq := 0
						go daemon.RunTerminalWakeBridge(bridgeCtx, paths, daemon.TerminalBridgeParams{
							SessionID:  sess.ID,
							MemberName: coord.Name,
							Source:     "hive-up",
							PID:        sharedSess.PID(),
						}, func(ev daemon.TerminalWakeEvent) {
							wakeMu.Lock()
							if ev.TriggerSeq > 0 && ev.TriggerSeq <= lastSeq {
								wakeMu.Unlock()
								return
							}
							if ev.TriggerSeq > lastSeq {
								lastSeq = ev.TriggerSeq
							}
							wakeMu.Unlock()
							go func(prompt string) {
								_ = sharedSess.InjectWakePrompt(bridgeCtx, prompt, 10*time.Second)
							}(ev.Prompt)
						})
					})
					bridgeCancel()
				} else {
					runErr = bootstrap.RunInteractiveWithEnv(coordArgv, workDir, extraEnv)
				}
			} else {
				runErr = bootstrap.RunInteractiveWithEnv(coordArgv, workDir, extraEnv)
			}
		} else {
			runErr = bootstrap.RunInteractiveWithEnv(coordArgv, workDir, extraEnv)
		}
		if runErr == nil {
			setCurrentTmuxPaneCrashed(false)
			return nil
		}
		if !promptRetryOnTerminalError("@"+coord.Name, coordArgv, runErr) {
			setCurrentTmuxPaneCrashed(false)
			return runErr
		}
		// Refresh latest session status so `--resume` picks up the latest native_session_id.
		var freshSt store.SessionStatus
		if err := client.Call(ctx, "session.status", daemon.SessionIDParams{SessionID: sess.ID}, &freshSt); err == nil {
			st = freshSt
			for i := range st.Members {
				if st.Session.IsLeadMember(&st.Members[i]) {
					coord = &st.Members[i]
					break
				}
			}
			if nextArgv, nextDir, berr := bootstrap.BuildCoordCommand(st.Session, *coord); berr == nil {
				coordArgv = nextArgv
				workDir = nextDir
			}
		}
	}
}

// resetCorruptedTerminalState exits alternate screen, disables mouse/paste tracking, resets scroll
// region and attributes, restores cursor visibility, and clears the viewport so crash messages
// never overlap stale TUI frames.
func resetCorruptedTerminalState(w io.Writer) {
	_, _ = io.WriteString(w, "\033[?1049l\033[?1000l\033[?1002l\033[?1003l\033[?1006l\033[?2004l\033[r\033[0m\033[?25h\033[2J\033[H")
}

func setCurrentTmuxPaneCrashed(crashed bool) {
	if os.Getenv("HIVE_COCKPIT_PANE") != "1" && os.Getenv("TMUX") == "" {
		return
	}
	val := "0"
	if crashed {
		val = "1"
	}
	args := []string{"-L", cockpit.TmuxSocketName, "set-option", "-p"}
	if paneID := strings.TrimSpace(os.Getenv("TMUX_PANE")); paneID != "" {
		args = append(args, "-t", paneID)
	}
	args = append(args, "@hive_crashed", val)
	_ = exec.Command("tmux", args...).Run()
}

// promptRetryOnTerminalError clears any stale full-screen CLI artifacts, marks the pane as crashed
// for cockpit auto-recovery, and lets the user press Enter to immediately reconnect (--resume) or
// enter `q` to close the pane cleanly.
func promptRetryOnTerminalError(label string, argv []string, err error) bool {
	resetCorruptedTerminalState(os.Stderr)
	setCurrentTmuxPaneCrashed(true)
	fmt.Fprintf(os.Stderr, "\033[31m✗ %s 原生 CLI 异常退出: %v\033[0m\n\n", label, err)
	fmt.Fprintf(os.Stderr, "  执行命令: %s\n", strings.Join(argv, " "))
	fmt.Fprintf(os.Stderr, "  说明: 对话上下文已保存，按 Enter 可原地重新连接原会话（--resume）。\n\n")
	if fi, statErr := os.Stdin.Stat(); statErr == nil && (fi.Mode()&os.ModeCharDevice) != 0 {
		fmt.Fprintf(os.Stderr, "\033[36m[Enter]\033[0m 立即重新连接 %s    \033[2m[q + Enter]\033[0m 关闭此窗格返回工作台 > ", label)
		line, readErr := bufio.NewReader(os.Stdin).ReadString('\n')
		if readErr != nil {
			return false
		}
		choice := strings.ToLower(strings.TrimSpace(line))
		if choice == "" || choice == "r" || choice == "y" || choice == "retry" {
			resetCorruptedTerminalState(os.Stderr)
			return true
		}
	}
	return false
}

func newInstallCmd() *cobra.Command {
	var (
		binDir         string
		skipBinaryCopy bool
		skipSkills     bool
		skipMCP        bool
	)
	cmd := &cobra.Command{
		Use:   "install",
		Short: "正式安装 hive 实体二进制、全局 Skills（~/.agents/skills）并注册 agy/codex MCP",
		RunE: func(cmd *cobra.Command, args []string) error {
			rep, err := bootstrap.RunInstall(cmd.Context(), bootstrap.InstallOptions{
				Version:        Version,
				BinDir:         binDir,
				SkipBinaryCopy: skipBinaryCopy,
				SkipSkills:     skipSkills,
				SkipMCP:        skipMCP,
			})
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(rep)
			}
			fmt.Printf("hive (%s) 用户级安装完成：\n", Version)
			binNote := "已就位"
			if rep.BinaryInstalled {
				binNote = "已原子安装独立实体文件"
			}
			fmt.Printf("  ✓ 二进制:     %s（%s）\n", rep.BinaryPath, binNote)
			cfgNote := "保留已有配置"
			if rep.ConfigCreated {
				cfgNote = "已初始化默认全局配置"
			}
			fmt.Printf("  ✓ 全局配置:   %s（%s）\n", rep.ConfigPath, cfgNote)
			if len(rep.SkillsInstalled) > 0 {
				fmt.Printf("  ✓ 全局 Skills: 已安装 %d 项至 ~/.agents/skills/hive-{status,spawn,lock}\n", len(rep.SkillsInstalled))
			}
			for drv, status := range rep.MCPResults {
				fmt.Printf("  ✓ MCP (%s): %s\n", drv, status)
			}
			if !rep.InPATH {
				fmt.Printf("\n提示：请将 %s 加入你的 PATH（例如写入 ~/.zshrc），即可在任意目录直接运行 `hive`。\n", binDir)
			} else {
				fmt.Println("\n现在进入任意 Git 仓库直接运行 `hive` 即可零 init 起飞！")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&binDir, "bin-dir", "", "实体二进制安装目录（默认 ~/.local/bin）")
	cmd.Flags().BoolVar(&skipBinaryCopy, "skip-binary", false, "跳过二进制拷贝，仅安装全局配置、Skills 与 MCP")
	cmd.Flags().BoolVar(&skipSkills, "skip-skills", false, "跳过写入全局 ~/.agents/skills")
	cmd.Flags().BoolVar(&skipMCP, "skip-mcp", false, "跳过向 agy / codex 注册 MCP")
	return cmd
}

func newDoctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "全面体检 hive 二进制安装、hived 守护进程、全局 Skills 与 agy/codex MCP 状态",
		RunE: func(cmd *cobra.Command, args []string) error {
			rep, err := bootstrap.RunDoctor(cmd.Context(), Version)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(rep)
			}
			fmt.Printf("hive doctor (%s)\n", rep.Version)
			for _, ck := range rep.Checks {
				mark := "✓"
				if !ck.OK {
					mark = "✗"
				}
				fmt.Printf("  %s %-26s %s\n", mark, ck.Name, ck.Detail)
			}
			if !rep.AllOK {
				fmt.Println("\n存在未就绪项，建议运行 `hive install` 一键修复。")
			}
			return nil
		},
	}
}

func newConfigCmd() *cobra.Command {
	cfgCmd := &cobra.Command{
		Use:   "config",
		Short: "管理全局 ~/.hive/config.toml 或可选项目级 .hive.toml 覆盖配置",
	}

	var (
		force           bool
		withLocalSkills bool
	)
	initLocalCmd := &cobra.Command{
		Use:   "init",
		Short: "（可选）在当前仓库生成项目级 .hive.toml 定制门控钩子（日常免 init 即可直接使用）",
		RunE: func(cmd *cobra.Command, args []string) error {
			repoRoot, err := worktree.ResolveRepoRoot(".")
			if err != nil {
				return err
			}
			res, err := bootstrap.InitRepoWithOptions(repoRoot, force, withLocalSkills)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res)
			}
			fmt.Printf("已在仓库 %s 写入项目级覆盖配置：\n", res.RepoRoot)
			for _, f := range res.CreatedFiles {
				fmt.Printf("  + 创建 %s\n", f)
			}
			for _, f := range res.SkippedFiles {
				fmt.Printf("  = 已存在（跳过） %s\n", f)
			}
			return nil
		},
	}
	initLocalCmd.Flags().BoolVar(&force, "force", false, "覆盖已存在的 .hive.toml")
	initLocalCmd.Flags().BoolVar(&withLocalSkills, "with-local-skills", false, "同时写入仓库级 .agents/skills（通常全局安装即可，无需写入仓库）")

	showCmd := &cobra.Command{
		Use:   "show",
		Short: "查看当前目录生效的三层合并配置（内置默认 + 全局 ~/.hive/config.toml + 仓库 .hive.toml）",
		RunE: func(cmd *cobra.Command, args []string) error {
			repoRoot, _ := worktree.ResolveRepoRoot(".")
			cfg, err := config.LoadRepoConfig(repoRoot)
			if err != nil {
				return err
			}
			return printJSON(cfg)
		},
	}

	cfgCmd.AddCommand(initLocalCmd, showCmd)
	return cfgCmd
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "输出 hive 当前版本号",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Println("hive " + Version)
		},
	}
}
