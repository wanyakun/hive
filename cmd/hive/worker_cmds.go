package main

import (
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/store"
)

func newWorkerCmd() *cobra.Command {
	workerCmd := &cobra.Command{
		Use:   "worker",
		Short: "管理当前 Hive Session 内的成员（add / adopt / list / pause / resume / model / rename / rm）",
	}

	workerCmd.AddCommand(
		newWorkerAddCmd(),
		newWorkerAdoptCmd(),
		newWorkerListCmd(),
		newWorkerPauseCmd(),
		newWorkerResumeCmd(),
		newWorkerModelCmd(),
		newWorkerRenameCmd(),
		newWorkerRemoveCmd(),
	)
	return workerCmd
}

func newWorkerAddCmd() *cobra.Command {
	var (
		role         string
		driver       string
		model        string
		workspace    string
		worktreePath string
		branchName   string
		primaryRepo  string
		peer         string
		lifecycle    string
		scopePath    string
		ttlStr       string
		createdBy    string
	)

	cmd := &cobra.Command{
		Use:   "add <name>",
		Short: "向当前 Hive Session 添加新成员",
		Args:  cobra.ExactArgs(1),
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
			var ttlSecs int64
			if strings.TrimSpace(ttlStr) != "" {
				d, err := time.ParseDuration(ttlStr)
				if err != nil {
					return fmt.Errorf("解析 --ttl %q 失败: %w", ttlStr, err)
				}
				ttlSecs = int64(d.Seconds())
			}

			name := strings.TrimPrefix(strings.TrimSpace(args[0]), "@")
			var m store.Member
			err = client.Call(ctx, "worker.add", daemon.AddWorkerParams{
				SessionID:     sess.ID,
				Name:          name,
				Role:          role,
				Driver:        driver,
				Model:         model,
				WorkspaceMode: workspace,
				WorktreePath:  strings.TrimSpace(worktreePath),
				BranchName:    strings.TrimSpace(branchName),
				CreatedBy:     createdBy,
				TTLSeconds:    ttlSecs,
				PrimaryRepo:   strings.TrimSpace(primaryRepo),
				RemotePeer:    strings.TrimSpace(peer),
				Lifecycle:     strings.TrimSpace(lifecycle),
				ScopePath:     strings.TrimSpace(scopePath),
			}, &m)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(m)
			}
			fmt.Printf("已在 Session %s (%s) 添加成员 @%s（role=%s, driver=%s, model=%s, workspace=%s）\n",
				sess.ID, sess.Name, m.Name, m.Role, m.Driver, emptyDash(m.Model), m.WorkspaceMode)
			if m.PrimaryRepo != "" {
				fmt.Printf("  主攻子仓: %s\n", m.PrimaryRepo)
			}
			if m.RemotePeer != "" {
				fmt.Printf("  远端节点: %s\n", m.RemotePeer)
			}
			if m.WorktreePath != "" {
				fmt.Printf("  隔离 Worktree: %s（分支: %s）\n", m.WorktreePath, m.BranchName)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&role, "role", "worker", "成员角色（worker | verifier | monitor）")
	cmd.Flags().StringVar(&driver, "driver", "codex", "底层 CLI 驱动（agy | codex | claude | gemini | opencode | acp）")
	cmd.Flags().StringVar(&model, "model", "", "绑定模型名（留空使用 CLI 默认）")
	cmd.Flags().StringVar(&workspace, "workspace", "inherit", "工作区模式（inherit 原地目录 | scoped_dir 子目录隔离 | worktree 新建分支 | external 已有目录 | readonly 只读）")
	cmd.Flags().StringVar(&worktreePath, "worktree-path", "", "可选：绑定外部已有目录/Worktree（搭配 --workspace external 使用，不新建且防误删）")
	cmd.Flags().StringVar(&branchName, "branch", "", "可选：指定外部目录分支名（留空自动读取真实 HEAD 分支）")
	cmd.Flags().StringVar(&primaryRepo, "primary-repo", "", "可选：多仓场景下主攻子仓名称或路径")
	cmd.Flags().StringVar(&peer, "peer", "", "可选：远端协作节点标识")
	cmd.Flags().StringVar(&lifecycle, "lifecycle", "persistent", "成员生命周期（persistent 常驻 | ephemeral 即用即毁自动退役）")
	cmd.Flags().StringVar(&scopePath, "scope-path", "", "可选：搭配 --workspace scoped_dir 指定相对子目录路径（原生支持非 Git 目录隔离）")
	cmd.Flags().StringVar(&ttlStr, "ttl", "", "动态成员自动回收 TTL，例如 2h / 30m")
	cmd.Flags().StringVar(&createdBy, "created-by", "human", "创建来源（human | coord）")
	return cmd
}

func newWorkerListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "列出当前 Hive Session 的全部成员",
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
			var members []store.Member
			if err := client.Call(ctx, "worker.list", daemon.SessionIDParams{SessionID: sess.ID}, &members); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(members)
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tROLE\tDRIVER\tMODEL\tWORKSPACE\tSTATE\tREAD_SEQ\tBRANCH\tWORKTREE")
			for _, m := range members {
				stateStr := m.State
				if m.StateReason != "" {
					stateStr = fmt.Sprintf("%s(%s)", m.State, m.StateReason)
				}
				fmt.Fprintf(tw, "@%s\t%s\t%s\t%s\t%s\t%s\t#%d\t%s\t%s\n",
					m.Name, m.Role, m.Driver, emptyDash(m.Model), m.WorkspaceMode, stateStr,
					m.LastReadSeq, emptyDash(m.BranchName), emptyDash(m.WorktreePath))
			}
			_ = tw.Flush()
			return nil
		},
	}
	return cmd
}

func newWorkerPauseCmd() *cobra.Command {
	var reason string
	cmd := &cobra.Command{
		Use:   "pause <name>",
		Short: "将指定成员置为 hibernated 休眠态",
		Args:  cobra.ExactArgs(1),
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
			name := strings.TrimPrefix(strings.TrimSpace(args[0]), "@")
			var m store.Member
			err = client.Call(ctx, "worker.state", daemon.WorkerStateParams{
				SessionID: sess.ID,
				Name:      name,
				State:     "hibernated",
				Reason:    reason,
			}, &m)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(m)
			}
			fmt.Printf("成员 @%s 已休眠（hibernated，原因: %s）。\n", m.Name, emptyDash(m.StateReason))
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "manual_pause", "休眠原因")
	return cmd
}

func newWorkerResumeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "resume <name>",
		Short: "将休眠或暂停的成员恢复为 waiting 待命态",
		Args:  cobra.ExactArgs(1),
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
			name := strings.TrimPrefix(strings.TrimSpace(args[0]), "@")
			var m store.Member
			err = client.Call(ctx, "worker.state", daemon.WorkerStateParams{
				SessionID: sess.ID,
				Name:      name,
				State:     "waiting",
				Reason:    "",
			}, &m)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(m)
			}
			fmt.Printf("成员 @%s 已恢复待命（waiting）。\n", m.Name)
			return nil
		},
	}
	return cmd
}

func newWorkerModelCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "model <name> <model>",
		Short: "切换指定成员的模型配置（保留原有会话上下文）",
		Args:  cobra.ExactArgs(2),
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
			name := strings.TrimPrefix(strings.TrimSpace(args[0]), "@")
			var m store.Member
			err = client.Call(ctx, "worker.model", daemon.WorkerModelParams{
				SessionID: sess.ID,
				Name:      name,
				Model:     args[1],
			}, &m)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(m)
			}
			fmt.Printf("已将成员 @%s 的模型切换为 %s。\n", m.Name, m.Model)
			return nil
		},
	}
	return cmd
}

func newWorkerRenameCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "rename <old-name> <new-name>",
		Aliases: []string{"mv"},
		Short:   "原子重命名指定成员（原生会话、Worktree 与写锁归属 100% 保留，不支持改名 @coord）",
		Args:    cobra.ExactArgs(2),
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
			oldName := strings.TrimPrefix(strings.TrimSpace(args[0]), "@")
			newName := strings.TrimPrefix(strings.TrimSpace(args[1]), "@")
			var m store.Member
			err = client.Call(ctx, "worker.rename", daemon.RenameWorkerParams{
				SessionID: sess.ID,
				OldName:   oldName,
				NewName:   newName,
			}, &m)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(m)
			}
			fmt.Printf("已将 Session %s (%s) 中的成员 @%s 重命名为 @%s（原生会话、Worktree 与代码写锁归属已无缝保留）。\n",
				sess.ID, sess.Name, oldName, m.Name)
			return nil
		},
	}
	return cmd
}

func newWorkerRemoveCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:     "rm <name>",
		Aliases: []string{"remove", "retire"},
		Short:   "从当前 Hive Session 移除成员并回收其隔离 Worktree",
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
			name := strings.TrimPrefix(strings.TrimSpace(args[0]), "@")
			var res map[string]any
			err = client.Call(ctx, "worker.remove", daemon.RemoveWorkerParams{
				SessionID: sess.ID,
				Name:      name,
				Force:     force,
			}, &res)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res)
			}
			fmt.Printf("已从 Session %s (%s) 移除成员 @%s。\n", sess.ID, sess.Name, name)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "强制移除，即使该成员 Worktree 有未提交改动或未合并提交")
	return cmd
}

func newWorkerAdoptCmd() *cobra.Command {
	var (
		nativeID     string
		role         string
		driver       string
		model        string
		workspace    string
		worktreePath string
		branchName   string
		state        string
		reason       string
		lastReadSeq  int
	)
	cmd := &cobra.Command{
		Use:   "adopt <name>",
		Short: "将外部已有的 AI CLI 原生会话无损纳管进当前 Hive Session（支持 @coord 与外部已有 Worktree）",
		Args:  cobra.ExactArgs(1),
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
			if strings.TrimSpace(nativeID) == "" {
				return fmt.Errorf("请通过 --native-id 指定已有原生会话的 conversation_id 或 thread_id")
			}
			name := strings.TrimPrefix(strings.TrimSpace(args[0]), "@")
			var seqPtr *int
			if cmd.Flags().Changed("last-read-seq") {
				v := lastReadSeq
				seqPtr = &v
			}
			var m store.Member
			err = client.Call(ctx, "worker.adopt", daemon.AdoptWorkerParams{
				SessionID:       sess.ID,
				Name:            name,
				Role:            role,
				Driver:          driver,
				Model:           model,
				NativeSessionID: strings.TrimSpace(nativeID),
				WorkspaceMode:   workspace,
				WorktreePath:    strings.TrimSpace(worktreePath),
				BranchName:      strings.TrimSpace(branchName),
				State:           strings.TrimSpace(state),
				StateReason:     strings.TrimSpace(reason),
				LastReadSeq:     seqPtr,
			}, &m)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(m)
			}
			fmt.Printf("已将外部会话 %s 纳管为 Session %s (%s) 成员 @%s（%s/%s, %s, state=%s, read=#%d）。\n",
				m.NativeSessionID, sess.ID, sess.Name, m.Name, m.Role, m.Driver, m.WorkspaceMode, m.State, m.LastReadSeq)
			if m.WorktreePath != "" {
				fmt.Printf("  工作树路径: %s（分支: %s）\n", m.WorktreePath, emptyDash(m.BranchName))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&nativeID, "native-id", "", "已有原生 agy conversation_id 或 codex thread_id")
	cmd.Flags().StringVar(&role, "role", "worker", "成员角色（coordinator | worker | verifier | monitor）")
	cmd.Flags().StringVar(&driver, "driver", "codex", "底层 CLI 驱动（agy | codex | claude | gemini | opencode | acp）")
	cmd.Flags().StringVar(&model, "model", "", "绑定模型名（留空继承原会话/CLI 默认）")
	cmd.Flags().StringVar(&workspace, "workspace", "inherit", "工作区模式（inherit 原地目录 | worktree 新建分支 | external 已有目录 | readonly 只读）")
	cmd.Flags().StringVar(&worktreePath, "worktree-path", "", "可选：绑定外部已有目录/Worktree（搭配 --workspace external 使用，不新建且防误删）")
	cmd.Flags().StringVar(&branchName, "branch", "", "可选：指定外部目录分支名（留空自动读取真实 HEAD 分支）")
	cmd.Flags().StringVar(&state, "state", "", "可选：初始状态（waiting | hibernated）")
	cmd.Flags().StringVar(&reason, "reason", "", "可选：状态备注（如休眠原因）")
	cmd.Flags().IntVar(&lastReadSeq, "last-read-seq", 0, "可选：初始化已读留言板游标")
	return cmd
}
