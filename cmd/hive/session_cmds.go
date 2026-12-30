package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/store"
)

func newNewSessionCmd() *cobra.Command {
	var (
		name        string
		coordDriver string
		coordModel  string
		repoDir     string
		mode        string
		governance  string
		templateID  string
		phase       string
		empty       bool
		launch      bool
		split       bool
	)

	cmd := &cobra.Command{
		Use:   "new",
		Short: "在指定仓库创建一个隔离的 Hive Session",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			if strings.TrimSpace(repoDir) == "" {
				cwd, err := os.Getwd()
				if err != nil {
					return err
				}
				repoDir = cwd
			}
			normMode := strings.ToLower(strings.TrimSpace(mode))
			if normMode != "" {
				switch normMode {
				case "solo", "team", "writing", "research":
				default:
					return fmt.Errorf("不支持的 --mode %q（允许：solo | team | writing | research）", mode)
				}
			}
			var res store.CreateSessionResult
			err = client.Call(ctx, "session.create", daemon.CreateSessionParams{
				Name:        name,
				RepoRoot:    repoDir,
				Mode:        normMode,
				Governance:  strings.ToLower(strings.TrimSpace(governance)),
				Template:    strings.TrimSpace(templateID),
				CoordDriver: coordDriver,
				CoordModel:  coordModel,
				Phase:       phase,
				Empty:       empty,
			}, &res)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res)
			}

			fmt.Printf("已创建 Hive Session：%s（名称: %s, 模式: %s）\n", res.Session.ID, res.Session.Name, emptyDash(res.Session.Mode))
			fmt.Printf("  仓库:     %s\n", res.Session.RepoRoot)
			fmt.Printf("  阶段:     %s | 判定: %s\n", res.Session.Phase, res.Session.Verdict)
			mainTreeLabel := "否（隔离 Worktree）"
			if res.Lease.UsesMainTree {
				mainTreeLabel = "是（独占主工作树）"
			}
			fmt.Printf("  写锁归属: @%s | 占用主树: %s\n", emptyDash(res.Lease.OwnerMember), mainTreeLabel)
			if len(res.DowngradedMembers) > 0 {
				fmt.Printf("  自动降级: 主工作树已被其他活跃 Session 占用，成员 %s 已自动切换为隔离 worktree\n",
					strings.Join(res.DowngradedMembers, ", "))
			}
			fmt.Println("  初始成员:")
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "    NAME\tROLE\tDRIVER\tMODEL\tWORKSPACE\tWORKTREE")
			for _, m := range res.Members {
				fmt.Fprintf(tw, "    @%s\t%s\t%s\t%s\t%s\t%s\n",
					m.Name, m.Role, m.Driver, emptyDash(m.Model), m.WorkspaceMode, emptyDash(m.WorktreePath))
			}
			_ = tw.Flush()
			if launch || split {
				return launchCoordSession(ctx, res.Session.ID, split, false)
			}
			fmt.Printf("\n下一步：运行 `hive up -s %s`（分屏起飞），或分别运行 `hive coord -s %s` 与 `hive board -s %s`。\n",
				res.Session.Name, res.Session.Name, res.Session.Name)
			return nil
		},
	}

	cmd.Flags().StringVar(&name, "name", "", "Hive Session 可读别名（同仓库活跃 Session 内唯一）")
	cmd.Flags().StringVar(&coordDriver, "coord", "", "Coordinator 原生 CLI 驱动（agy | codex | claude | gemini | opencode | acp）")
	cmd.Flags().StringVar(&coordModel, "model", "", "Coordinator 默认模型")
	cmd.Flags().StringVar(&repoDir, "repo", "", "目标 Git 仓库路径（默认为当前目录）")
	cmd.Flags().StringVar(&mode, "mode", "", "会话模式（solo | team | writing | research，默认 team）")
	cmd.Flags().StringVar(&governance, "governance", "", "协作治理策略（cooperative 协同分治 | adversarial 红蓝对抗 | open 自由研讨 | autonomous 自主弹性）")
	cmd.Flags().StringVar(&templateID, "template", "", "团队预设模板 ID（如 multirepo-cooperative | fullstack-redblue | writing-editorial | research-synthesis）")
	cmd.Flags().StringVar(&phase, "phase", "", "初始阶段名称（默认读取 .hive.toml）")
	cmd.Flags().BoolVar(&empty, "empty", false, "跳过 .hive.toml 模板，仅创建 @coord")
	cmd.Flags().BoolVar(&launch, "launch", false, "创建后直接 exec 进入原生 @coord 对话")
	cmd.Flags().BoolVar(&split, "split", false, "创建后自动右侧分屏打开 hive board 并进入左屏原生 @coord")
	return cmd
}

func newListSessionsCmd() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "列出 Hive Session（默认仅显示当前仓库下的活跃 Session）",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			repoRoot := ""
			if !all {
				cwd, err := os.Getwd()
				if err != nil {
					return err
				}
				repoRoot = cwd
			}
			var list []store.Session
			err = client.Call(ctx, "session.list", daemon.ListSessionsParams{
				RepoRoot:   repoRoot,
				IncludeAll: all,
			}, &list)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(list)
			}
			if len(list) == 0 {
				fmt.Println("当前没有匹配的 Hive Session。")
				return nil
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "SESSION_ID\tNAME\tSTATUS\tPHASE\tLOCK\tMAIN_TREE\tMEMBERS\tSEQ\tREPO")
			for _, s := range list {
				mt := "no"
				if s.UsesMainTree {
					mt = "yes"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d(%d busy)\t#%d\t%s\n",
					s.ID, s.Name, s.Status, s.Phase, emptyDash(s.LockOwner), mt,
					s.MemberCount, s.WorkingCount, s.LatestSeq, s.RepoRoot)
			}
			_ = tw.Flush()
			return nil
		},
	}
	cmd.Flags().BoolVarP(&all, "all", "a", false, "显示本机全部仓库（含 archived）的所有 Hive Session")
	return cmd
}

func newStatusCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "查看当前 Hive Session 的写锁、成员状态与近期留言板摘要",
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
			if flagJSON {
				return printJSON(st)
			}

			fmt.Printf("Hive Session: %s (%s) [%s / mode=%s / governance=%s]\n", st.Session.ID, st.Session.Name, st.Session.Status, emptyDash(st.Session.Mode), emptyDash(st.Session.EffectiveGovernance(false)))
			fmt.Printf("仓库路径:     %s\n", st.Session.RepoRoot)
			fmt.Printf("阶段 / 判定:  %s / %s | 最新帖: #%d\n", st.Session.Phase, st.Session.Verdict, st.Session.LatestSeq)
			fmt.Printf("写锁状态:     owner=%s | main_tree=%v | status=%s\n",
				emptyDash(st.Lease.OwnerMember), st.Lease.UsesMainTree, st.Lease.Status)
			if len(st.Leases) > 1 {
				fmt.Println("\n多仓写锁:")
				ltw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
				fmt.Fprintln(ltw, "  REPO\tOWNER\tMAIN_TREE\tSTATUS")
				for _, l := range st.Leases {
					fmt.Fprintf(ltw, "  %s\t%s\t%v\t%s\n",
						l.RepoRoot, emptyDash(l.OwnerMember), l.UsesMainTree, l.Status)
				}
				_ = ltw.Flush()
			}

			fmt.Println("\n成员列表:")
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "  NAME\tROLE\tDRIVER\tMODEL\tWORKSPACE\tSTATE\tREAD_SEQ\tWORKTREE")
			for _, m := range st.Members {
				stateStr := m.State
				if m.StateReason != "" {
					stateStr = fmt.Sprintf("%s(%s)", m.State, m.StateReason)
				}
				fmt.Fprintf(tw, "  @%s\t%s\t%s\t%s\t%s\t%s\t#%d\t%s\n",
					m.Name, m.Role, m.Driver, emptyDash(m.Model), m.WorkspaceMode, stateStr, m.LastReadSeq, emptyDash(m.WorktreePath))
			}
			_ = tw.Flush()

			fmt.Println("\n近期留言板:")
			if len(st.RecentPosts) == 0 {
				fmt.Println("  （暂无帖子）")
				return nil
			}
			for _, p := range st.RecentPosts {
				mentions := "-"
				if len(p.Mentions) > 0 {
					mentions = "@" + strings.Join(p.Mentions, ",@")
				}
				extra := ""
				if p.Silent {
					extra += " [静默]"
				}
				if p.Ask != "" || len(p.Options) > 0 {
					if p.AnsweredOption != "" {
						extra += fmt.Sprintf(" [决策卡:已拍板=%s(#%d)]", p.AnsweredOption, p.AnsweredBySeq)
					} else {
						extra += fmt.Sprintf(" [决策卡:待拍板 %q]", p.Ask)
					}
				}
				fmt.Printf("  #%d [%s] @%s -> %s | %s (lock=%s, verdict=%s)%s\n",
					p.Seq, p.Type, p.Author, mentions, p.Title, emptyDash(p.LockAfter), emptyDash(p.Verdict), extra)
			}
			return nil
		},
	}
	return cmd
}

func newRenameSessionCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rename <session> <new_name>",
		Short: "重命名指定的 Hive Session",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			sel := strings.TrimSpace(args[0])
			newName := strings.TrimSpace(args[1])
			if newName == "" {
				return fmt.Errorf("会话名称不能为空")
			}

			var updated store.Session
			client, err := ensureClient(ctx)
			if err == nil {
				sess, rerr := resolveSession(ctx, client, sel)
				if rerr != nil {
					return rerr
				}
				callErr := client.Call(ctx, "session.rename", daemon.RenameSessionParams{
					SessionID: sess.ID,
					Name:      newName,
				}, &updated)
				if callErr == nil {
					if flagJSON {
						return printJSON(updated)
					}
					fmt.Printf("已重命名 Hive Session：%s -> %s\n", updated.ID, updated.Name)
					return nil
				}
				if !strings.Contains(strings.ToLower(callErr.Error()), "unknown method") {
					return callErr
				}
				// Seamless fallback when an older live hived daemon does not yet expose `session.rename`:
				// update SQLite directly under WAL busy_timeout without restarting hived.
				sel = sess.ID
			}

			paths, perr := config.ResolveHomePaths()
			if perr != nil {
				return perr
			}
			st, oerr := store.Open(paths.DBPath)
			if oerr != nil {
				return oerr
			}
			defer st.Close()
			res, serr := st.RenameSession(ctx, sel, newName)
			if serr != nil {
				return serr
			}
			if flagJSON {
				return printJSON(res)
			}
			fmt.Printf("已重命名 Hive Session：%s -> %s\n", res.ID, res.Name)
			return nil
		},
	}
	return cmd
}

func newArchiveSessionCmd() *cobra.Command {
	var remember string
	cmd := &cobra.Command{
		Use:   "archive <session>",
		Short: "归档 Hive Session，释放主工作树占用、导出只读 BOARD.md 并可选沉淀经验至 .hive/MEMORY.md",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			sel := ""
			if len(args) > 0 {
				sel = args[0]
			}
			sess, err := resolveSession(ctx, client, sel)
			if err != nil {
				return err
			}
			var res map[string]any
			if err := client.Call(ctx, "session.archive", daemon.SessionIDParams{
				SessionID:  sess.ID,
				MemoryNote: strings.TrimSpace(remember),
			}, &res); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res)
			}
			if strings.TrimSpace(remember) != "" {
				fmt.Printf("已归档 Hive Session：%s (%s)，已释放主工作树占用并沉淀经验至 .hive/MEMORY.md。\n", sess.ID, sess.Name)
			} else {
				fmt.Printf("已归档 Hive Session：%s (%s)，已释放主工作树占用。\n", sess.ID, sess.Name)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&remember, "remember", "", "归档时顺带追加沉淀至项目 .hive/MEMORY.md 的经验摘要")
	return cmd
}

func newRemoveSessionCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:     "rm <session>",
		Aliases: []string{"delete"},
		Short:   "彻底删除 Hive Session 及其隔离 Worktree",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			sel := ""
			if len(args) > 0 {
				sel = args[0]
			}
			sess, err := resolveSession(ctx, client, sel)
			if err != nil {
				return err
			}
			var res map[string]any
			if err := client.Call(ctx, "session.delete", daemon.SessionIDParams{
				SessionID: sess.ID,
				Force:     force,
			}, &res); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res)
			}
			fmt.Printf("已彻底删除 Hive Session：%s (%s) 及其隔离工作树。\n", sess.ID, sess.Name)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "强制删除，即使隔离 Worktree 存在未提交改动或未合并提交")
	return cmd
}

type legacyCollabState struct {
	Phase          string `json:"phase"`
	Verdict        string `json:"verdict"`
	WriteLockOwner string `json:"write_lock_owner"`
	Roster         map[string]struct {
		LastReadSeq int `json:"last_read_seq"`
	} `json:"roster"`
}

type legacyCollabPost struct {
	Seq            int      `json:"seq"`
	Round          int      `json:"round"`
	TS             int64    `json:"ts"`
	Author         string   `json:"author"`
	Mentions       []string `json:"mentions"`
	Type           string   `json:"type"`
	Title          string   `json:"title"`
	Body           string   `json:"body"`
	Phase          string   `json:"phase"`
	Verdict        string   `json:"verdict"`
	WriteLockOwner string   `json:"write_lock_owner"`
	Commit         string   `json:"commit"`
}

func newImportCollabCmd() *cobra.Command {
	var (
		collabDir string
		rename    string
		goalTitle string
		goalLine  string
	)
	cmd := &cobra.Command{
		Use:   "import-collab",
		Short: "将文件级协作目录（docs/collab/state.json + board.jsonl）静默无损导入当前 Hive Session（零唤醒）",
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
			dir := strings.TrimSpace(collabDir)
			if dir == "" {
				dir = filepath.Join(sess.RepoRoot, "docs", "collab")
			}

			var st legacyCollabState
			if rawState, serr := os.ReadFile(filepath.Join(dir, "state.json")); serr == nil {
				if jerr := json.Unmarshal(rawState, &st); jerr != nil {
					return fmt.Errorf("解析 state.json 失败: %w", jerr)
				}
			}

			var posts []store.BoardPost
			boardPath := filepath.Join(dir, "board.jsonl")
			if f, ferr := os.Open(boardPath); ferr == nil {
				defer f.Close()
				sc := bufio.NewScanner(f)
				sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
				for sc.Scan() {
					line := strings.TrimSpace(sc.Text())
					if line == "" {
						continue
					}
					var lp legacyCollabPost
					if jerr := json.Unmarshal([]byte(line), &lp); jerr != nil {
						return fmt.Errorf("解析 board.jsonl 行失败: %w", jerr)
					}
					posts = append(posts, store.BoardPost{
						SessionID:   sess.ID,
						Seq:         lp.Seq,
						Author:      lp.Author,
						Mentions:    lp.Mentions,
						Type:        lp.Type,
						Title:       lp.Title,
						Body:        lp.Body,
						Verdict:     lp.Verdict,
						CommitSHA:   lp.Commit,
						LockAfter:   lp.WriteLockOwner,
						ReviewRound: lp.Round,
						CreatedAt:   lp.TS,
					})
				}
				if scErr := sc.Err(); scErr != nil {
					return fmt.Errorf("读取 board.jsonl 失败: %w", scErr)
				}
			}

			cursors := map[string]int{}
			for name, info := range st.Roster {
				if name != "human" {
					cursors[name] = info.LastReadSeq
				}
			}

			var plan *store.PlanSpec
			if strings.TrimSpace(goalTitle) != "" {
				plan = &store.PlanSpec{
					GoalTitle: strings.TrimSpace(goalTitle),
					GoalLine:  strings.TrimSpace(goalLine),
				}
			}

			var res daemon.ImportCollabResult
			if err := client.Call(ctx, "session.import_collab", daemon.ImportCollabParams{
				SessionID:     sess.ID,
				Rename:        strings.TrimSpace(rename),
				Phase:         strings.TrimSpace(st.Phase),
				Verdict:       strings.TrimSpace(st.Verdict),
				LockOwner:     strings.TrimSpace(st.WriteLockOwner),
				Plan:          plan,
				Posts:         posts,
				MemberCursors: cursors,
			}, &res); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res)
			}
			fmt.Printf("已静默导入协作快照至 Hive Session %s (%s)：\n", res.Session.ID, res.Session.Name)
			fmt.Printf("  导入帖子: %d 条（最新 #%d，零无头唤醒）\n", res.ImportedPosts, res.LatestSeq)
			fmt.Printf("  阶段/判定: %s / %s\n", emptyDash(res.Session.Phase), emptyDash(res.Session.Verdict))
			fmt.Printf("  代码写锁: @%s | 占用主树: %v\n", emptyDash(res.Lease.OwnerMember), res.Lease.UsesMainTree)
			return nil
		},
	}
	cmd.Flags().StringVar(&collabDir, "dir", "", "文件级协作目录路径（默认 <repo>/docs/collab）")
	cmd.Flags().StringVar(&rename, "rename", "", "可选：重命名当前 Hive Session 别名")
	cmd.Flags().StringVar(&goalTitle, "goal", "", "可选：设置导入后的全局目标标题")
	cmd.Flags().StringVar(&goalLine, "goal-line", "", "可选：设置导入后的全局目标摘要")
	return cmd
}
