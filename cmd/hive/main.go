package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/wanyakun/hive/internal/bootstrap"
	"github.com/wanyakun/hive/internal/cockpit"
	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/sysproc"
	"github.com/wanyakun/hive/internal/tui"
	"github.com/wanyakun/hive/internal/worktree"
)

// Version is injected at build time via -ldflags "-X main.Version=...".
var Version = "v0.1.0"

var (
	flagSession string
	flagJSON    bool
	flagYes     bool
	flagTwoCol  bool
)

func main() {
	sysproc.EnsureFastProcessPath()
	rootCmd := newRootCmd()
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "错误: %v\n", err)
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	rootCmd := &cobra.Command{
		Use:           "hive",
		Version:       Version,
		Short:         "Hive：面向异构 AI CLI 的多 Agent Session 隔离编排系统（直接运行 `hive` 即可起飞）",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE:          runBareHive,
	}

	rootCmd.PersistentFlags().StringVarP(&flagSession, "session", "s", "", "指定 Hive Session ID 或名称（默认读取 HIVE_SESSION_ID）")
	rootCmd.PersistentFlags().BoolVar(&flagJSON, "json", false, "以 JSON 格式输出结果")
	rootCmd.Flags().BoolVarP(&flagYes, "yes", "y", false, "当前仓库 0 活跃 Session 时跳过启动卡直接按默认名创建")
	rootCmd.Flags().BoolVar(&flagTwoCol, "2col", false, "使用传统双栏看板模式（默认在支持 tmux 的终端自动启用左中右三列工作台）")

	rootCmd.AddGroup(
		&cobra.Group{ID: "everyday", Title: "日常核心命令（平时在任意仓库直接敲 `hive` 即可）:"},
		&cobra.Group{ID: "plumbing", Title: "高级管理与底层协议命令:"},
	)

	addGrouped := func(groupID string, cmds ...*cobra.Command) {
		for _, c := range cmds {
			c.GroupID = groupID
			rootCmd.AddCommand(c)
		}
	}

	addGrouped("everyday",
		newUpCmd(),
		newCockpitCmd(),
		newDesktopCmd(),
		newProjectCmd(),
		newCoordCmd(),
		newListSessionsCmd(),
		newRemoveSessionCmd(),
		newInstallCmd(),
		newDoctorCmd(),
	)

	addGrouped("plumbing",
		newNewSessionCmd(),
		newImportCollabCmd(),
		newResumeCmd(),
		newBoardCmd(),
		newRenameSessionCmd(),
		newArchiveSessionCmd(),
		newStatusCmd(),
		newPlanCmd(),
		newWorkerCmd(),
		newOpenCmd(),
		newConfigCmd(),
		newPostCmd(),
		newReadCmd(),
		newLockCmd(),
		newWaitCmd(),
		newWatchCmd(),
		newMemoryCmd(),
		newTemplatesCmd(),
		newTriggerCmd(),
		newDecideCmd(),
		newReviewDiffCmd(),
		newServeCmd(),
		newPeerCmd(),
		newDaemonCmd(),
		newMCPCmd(),
		newMCPHubCmd(),
		newVersionCmd(),
	)

	// Hidden backwards-compatible aliases and internal cockpit pane workers.
	initAlias := newInitCmd()
	initAlias.Hidden = true
	mcpInstallAlias := newMCPInstallCmd()
	mcpInstallAlias.Hidden = true
	rootCmd.AddCommand(
		initAlias,
		mcpInstallAlias,
		newMCPExecCmd(),
		newMCPConnectCmd(),
		newCockpitPaneCmd("_cockpit-left", "left"),
		newCockpitPaneCmd("_cockpit-center", "center"),
		newCockpitPaneCmd("_cockpit-right", "right"),
		newCockpitHealCmd(),
		newCockpitModalCmd(),
		newCockpitToggleSideCmd(),
		newCockpitClickLinkCmd(),
		newCockpitOpenPreviewCmd(),
		newCockpitPreviewCmd(),
		newCockpitPtyAttachCmd(),
	)

	return rootCmd
}

func runBareHive(cmd *cobra.Command, args []string) error {
	sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()

	// Silent <1ms fast-path auto-bootstrap on first run (global config + global skills + MCP).
	bootstrap.EnsureAutoBootstrapped(sigCtx, Version)

	client, err := ensureClient(sigCtx)
	if err != nil {
		return err
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	repoRoot, _ := worktree.ResolveWorktreeRoot(cwd)
	if strings.TrimSpace(repoRoot) == "" {
		repoRoot = cwd
	}
	cfg, _ := config.LoadRepoConfig(repoRoot)
	if cfg == nil {
		cfg = config.DefaultConfig()
	}

	preferCockpit := !flagTwoCol && cockpit.IsSupported()
	initialSID := ""
	startCoord := false

	// Explicit -s / HIVE_SESSION_ID selects that specific Session.
	if sel := currentSelector(""); sel != "" {
		sess, err := resolveSession(sigCtx, client, sel)
		if err != nil {
			return err
		}
		initialSID = sess.ID
		repoRoot = sess.RepoRoot
	} else if flagYes {
		// Explicit -y: resume single active session or immediately create a unique new one.
		var list []store.Session
		_ = client.Call(sigCtx, "session.list", daemon.ListSessionsParams{RepoRoot: repoRoot, IncludeAll: false}, &list)
		var active []store.Session
		for _, s := range list {
			if s.Status == "active" {
				active = append(active, s)
			}
		}
		if len(active) == 1 {
			initialSID = active[0].ID
		} else {
			name := uniqueSessionName(worktree.DefaultSessionName(repoRoot), active)
			var created store.CreateSessionResult
			if err := client.Call(sigCtx, "session.create", daemon.CreateSessionParams{
				Name:        name,
				RepoRoot:    repoRoot,
				CoordDriver: cfg.Coordinator.Driver,
				CoordModel:  cfg.Coordinator.Model,
			}, &created); err != nil {
				return err
			}
			initialSID = created.Session.ID
		}
	} else {
		// Zero-jump default: pick best active session in current worktree (or any active session) if present.
		initialSID = pickInitialWorkspaceSession(sigCtx, client, repoRoot)
	}

	// Step straight into the unified 3-column workspace (`hive_workspace`) with zero Home Lobby jump!
	if preferCockpit {
		exe, err := os.Executable()
		if err != nil {
			exe = "hive"
		}
		if err := cockpit.EnsureWorkspaceAndAttach(exe, initialSID, repoRoot, startCoord); err != nil {
			return err
		}
		printConsoleExitSummary(client, &tui.ExitSummary{RepoRoot: repoRoot})
		return nil
	}

	// Fallback (--2col or Windows without tmux): launch unified zero-jump workspace directly in TUI.
	opts := tui.BoardOptions{
		InitialSessionID: initialSID,
		RepoRoot:         repoRoot,
		DefaultName:      worktree.DefaultSessionName(repoRoot),
		DefaultDriver:    cfg.Coordinator.Driver,
		DefaultModel:     cfg.Coordinator.Model,
		WorkspaceMode:    true,
		PreferCockpit:    false,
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
}

func pickInitialWorkspaceSession(ctx context.Context, client *daemon.Client, repoRoot string) string {
	var all []store.Session
	if err := client.Call(ctx, "session.list", daemon.ListSessionsParams{IncludeAll: true}, &all); err != nil {
		return ""
	}
	normRepo, _ := worktree.NormalizePath(repoRoot)
	fallbackActive := ""
	for _, s := range all {
		if s.Status != "active" {
			continue
		}
		if fallbackActive == "" {
			fallbackActive = s.ID
		}
		sNorm, _ := worktree.NormalizePath(s.RepoRoot)
		if normRepo != "" && sNorm == normRepo {
			return s.ID
		}
	}
	return fallbackActive
}

func execReloadHive(summary *tui.ExitSummary) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{exe}
	if summary != nil && strings.TrimSpace(summary.ReloadSessionID) != "" {
		args = append(args, "-s", strings.TrimSpace(summary.ReloadSessionID))
	}
	return sysproc.ExecReplace(exe, args, os.Environ())
}

func uniqueSessionName(base string, existing []store.Session) string {
	used := map[string]bool{}
	for _, s := range existing {
		if s.Status == "active" {
			used[s.Name] = true
		}
	}
	if !used[base] {
		return base
	}
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !used[cand] {
			return cand
		}
	}
	return fmt.Sprintf("%s-%d", base, time.Now().Unix()%10000)
}

func printConsoleExitSummary(client *daemon.Client, summary *tui.ExitSummary) {
	if flagJSON {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	repoRoot := ""
	if summary != nil {
		repoRoot = summary.RepoRoot
	}
	var sessions []store.Session
	if client != nil {
		_ = client.Call(ctx, "session.list", daemon.ListSessionsParams{
			RepoRoot:   repoRoot,
			IncludeAll: repoRoot == "",
		}, &sessions)
	}

	if len(sessions) == 0 {
		fmt.Println("已退出 Hive 主控台（当前仓库暂无 Hive Session）。")
		return
	}

	fmt.Println("已退出 Hive 主控台（后台 hived 与其他分屏会话保持运行）。当前 Hive Sessions：")
	for _, s := range sessions {
		fmt.Printf("  • %-24s (%s)  [%s · %d 角色 · #%d]\n",
			s.Name, s.ID, s.Status, s.MemberCount, s.LatestSeq)
	}
	target := sessions[0].Name
	if summary != nil && summary.LastSession != nil && summary.LastSession.Name != "" {
		target = summary.LastSession.Name
	}
	fmt.Printf("快捷命令: 管理大厅 `hive` | 直入会话 `hive -s %s` | 删除会话 `hive rm %s`\n", target, target)
}

func newInitCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "init",
		Short: "在当前 Git 仓库初始化 .hive.toml 与 .agents/skills 模板",
		RunE: func(cmd *cobra.Command, args []string) error {
			repoRoot, err := worktree.ResolveRepoRoot(".")
			if err != nil {
				return err
			}
			res, err := bootstrap.InitRepo(repoRoot, force)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res)
			}
			fmt.Printf("已在仓库 %s 完成 Hive 初始化：\n", res.RepoRoot)
			for _, f := range res.CreatedFiles {
				fmt.Printf("  + 创建 %s\n", f)
			}
			for _, f := range res.SkippedFiles {
				fmt.Printf("  = 已存在（跳过） %s\n", f)
			}
			mcpStatus := bootstrap.CheckMCPRegistration()
			if !mcpStatus["agy"] || !mcpStatus["codex"] {
				fmt.Printf("\nMCP 注册状态：agy=%v, codex=%v（可运行 `hive mcp-install` 一键注册）\n",
					mcpStatus["agy"], mcpStatus["codex"])
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "覆盖已存在的 .hive.toml 与技能文件")
	return cmd
}

func newDaemonCmd() *cobra.Command {
	daemonCmd := &cobra.Command{
		Use:   "daemon",
		Short: "管理本地 hived 守护进程（start / status / stop / run）",
	}

	startCmd := &cobra.Command{
		Use:   "start",
		Short: "确保 hived 后台守护进程已启动",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := newDaemonClient()
			if err != nil {
				return err
			}
			if err := client.EnsureRunning(ctx); err != nil {
				return err
			}
			var ping daemon.PingResult
			if err := client.Call(ctx, "daemon.ping", nil, &ping); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(ping)
			}
			fmt.Printf("hived 运行中（PID=%d, Socket=%s, DB=%s）\n", ping.PID, ping.SocketPath, ping.DBPath)
			return nil
		},
	}

	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "查看 hived 守护进程状态",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			paths, err := config.ResolveHomePaths()
			if err != nil {
				return err
			}
			client := daemon.NewClient(paths)
			if !client.IsRunning() {
				if flagJSON {
					return printJSON(map[string]any{
						"running":     false,
						"socket_path": paths.SocketPath,
						"db_path":     paths.DBPath,
					})
				}
				fmt.Printf("hived 未运行（Socket=%s）\n", paths.SocketPath)
				return nil
			}
			var ping daemon.PingResult
			if err := client.Call(ctx, "daemon.ping", nil, &ping); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(map[string]any{
					"running":     true,
					"pid":         ping.PID,
					"socket_path": ping.SocketPath,
					"db_path":     ping.DBPath,
					"started_at":  ping.StartedAt,
				})
			}
			fmt.Printf("hived 运行中（PID=%d, 启动于 %s）\n  Socket: %s\n  DB:     %s\n",
				ping.PID, formatTS(ping.StartedAt), ping.SocketPath, ping.DBPath)
			return nil
		},
	}

	stopCmd := &cobra.Command{
		Use:   "stop",
		Short: "优雅停止 hived 守护进程",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			paths, err := config.ResolveHomePaths()
			if err != nil {
				return err
			}
			client := daemon.NewClient(paths)
			if !client.IsRunning() {
				if flagJSON {
					return printJSON(map[string]any{"stopped": false, "reason": "not_running"})
				}
				fmt.Println("hived 当前未运行。")
				return nil
			}
			if err := client.Call(ctx, "daemon.stop", nil, nil); err != nil {
				return err
			}
			// Wait briefly for socket cleanup.
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				if !client.IsRunning() {
					break
				}
				time.Sleep(30 * time.Millisecond)
			}
			if flagJSON {
				return printJSON(map[string]any{"stopped": true})
			}
			fmt.Println("已停止 hived 守护进程。")
			return nil
		},
	}

	runCmd := &cobra.Command{
		Use:   "run",
		Short: "在前台运行 hived 守护进程",
		RunE: func(cmd *cobra.Command, args []string) error {
			sysproc.EnsureFastProcessPath()
			paths, err := config.ResolveHomePaths()
			if err != nil {
				return err
			}
			st, err := store.Open(paths.DBPath)
			if err != nil {
				return err
			}
			defer st.Close()

			sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stopSig()

			srv := daemon.NewServer(paths, st)
			if err := srv.Start(sigCtx); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "hived listening on %s (db=%s, pid=%d)\n", paths.SocketPath, paths.DBPath, os.Getpid())

			// Warm up full login-shell PATH and proxy variables asynchronously after the IPC socket
			// is already accepting connections so GUI startup never times out waiting for .zshrc.
			go sysproc.EnsureEnrichedProcessPath()

			select {
			case <-sigCtx.Done():
				srv.Stop()
			case <-srv.Done():
			}
			return nil
		},
	}

	daemonCmd.AddCommand(startCmd, statusCmd, stopCmd, runCmd)
	return daemonCmd
}

func newDaemonClient() (*daemon.Client, error) {
	paths, err := config.ResolveHomePaths()
	if err != nil {
		return nil, err
	}
	return daemon.NewClient(paths), nil
}

func ensureClient(ctx context.Context) (*daemon.Client, error) {
	client, err := newDaemonClient()
	if err != nil {
		return nil, err
	}
	if err := client.EnsureRunning(ctx); err != nil {
		return nil, err
	}
	return client, nil
}

func currentSelector(explicit string) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return s
	}
	if s := strings.TrimSpace(flagSession); s != "" {
		return s
	}
	return strings.TrimSpace(os.Getenv("HIVE_SESSION_ID"))
}

func resolveSession(ctx context.Context, client *daemon.Client, explicitSelector string) (*store.Session, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	var sess store.Session
	err = client.Call(ctx, "session.resolve", daemon.ResolveSessionParams{
		Selector: currentSelector(explicitSelector),
		RepoRoot: cwd,
	}, &sess)
	if err != nil {
		return nil, err
	}
	return &sess, nil
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func formatTS(ts int64) string {
	if ts <= 0 {
		return "-"
	}
	return time.Unix(ts, 0).Format("2006-01-02 15:04:05")
}

func parseMentions(raw []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), "@"))
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

func emptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
