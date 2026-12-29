package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/store"
)

func newPostCmd() *cobra.Command {
	var (
		author         string
		mentions       []string
		postType       string
		title          string
		body           string
		bodyFile       string
		lockTo         string
		lockRepo       string
		phase          string
		verdict        string
		commitSHA      string
		commitsRaw     []string
		silent         bool
		askQuestion    string
		optionSpecs    []string
		completeThread string
	)

	cmd := &cobra.Command{
		Use:   "post",
		Short: "向当前 Hive Session 的结构化留言板发布帖子并原子同步写锁",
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

			authorName := strings.TrimPrefix(strings.TrimSpace(author), "@")
			if authorName == "" {
				authorName = strings.TrimPrefix(strings.TrimSpace(os.Getenv("HIVE_AGENT")), "@")
			}
			if authorName == "" {
				return fmt.Errorf("请通过 --from（或环境变量 HIVE_AGENT）指定发帖者")
			}
			if strings.TrimSpace(postType) == "" {
				return fmt.Errorf("请通过 --type 指定帖子类型（BRIEF|PATCH|REVIEW|TELEMETRY|DECISION|QUESTION|HUMAN_STEER|SYSTEM_ALERT|PROGRESS）")
			}
			if strings.TrimSpace(title) == "" {
				return fmt.Errorf("请通过 --title 指定帖子标题")
			}

			resolvedBody := body
			if bodyFile != "" {
				data, err := os.ReadFile(bodyFile)
				if err != nil {
					return fmt.Errorf("读取 --body-file %s 失败: %w", bodyFile, err)
				}
				resolvedBody = string(data)
			} else if resolvedBody == "" {
				if fi, err := os.Stdin.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) == 0 {
					data, err := io.ReadAll(os.Stdin)
					if err != nil {
						return fmt.Errorf("读取 stdin 失败: %w", err)
					}
					resolvedBody = string(data)
				}
			}

			commitsMap, err := parseCommitsFlag(commitsRaw)
			if err != nil {
				return err
			}
			options := parseDecisionOptionsFlag(optionSpecs)
			normType := strings.ToUpper(strings.TrimSpace(postType))
			effectiveSilent := silent || normType == "PROGRESS"

			var res daemon.PostResult
			err = client.Call(ctx, "board.post", daemon.PostParams{
				SessionID:        sess.ID,
				Author:           authorName,
				Mentions:         parseMentions(mentions),
				Type:             normType,
				Title:            title,
				Body:             resolvedBody,
				LockTo:           strings.TrimPrefix(strings.TrimSpace(lockTo), "@"),
				LockRepo:         strings.TrimSpace(lockRepo),
				Phase:            phase,
				Verdict:          verdict,
				CommitSHA:        commitSHA,
				Commits:          commitsMap,
				Silent:           effectiveSilent,
				Ask:              strings.TrimSpace(askQuestion),
				Options:          options,
				CompleteThreadID: strings.TrimSpace(completeThread),
			}, &res)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res)
			}
			silentLabel := ""
			if res.Post.Silent {
				silentLabel = ", 静默"
			}
			fmt.Printf("已发布 #%d [%s] @%s: %s（Session=%s, 当前写锁=@%s%s）\n",
				res.Post.Seq, res.Post.Type, res.Post.Author, res.Post.Title,
				sess.Name, emptyDash(res.Lease.OwnerMember), silentLabel)
			return nil
		},
	}

	cmd.Flags().StringVar(&author, "from", "", "发帖者名称（如 coord / gpt / verifier / human）")
	cmd.Flags().StringSliceVar(&mentions, "mention", nil, "点名成员，支持逗号分隔或重复传入（如 --mention gpt,verifier）")
	cmd.Flags().StringVar(&postType, "type", "", "帖子类型（BRIEF|PATCH|REVIEW|TELEMETRY|DECISION|QUESTION|HUMAN_STEER|SYSTEM_ALERT|PROGRESS）")
	cmd.Flags().StringVar(&title, "title", "", "帖子标题")
	cmd.Flags().StringVar(&body, "body", "", "帖子正文（未指定且存在管道输入时自动读取 stdin）")
	cmd.Flags().StringVar(&bodyFile, "body-file", "", "从指定文件读取帖子正文")
	cmd.Flags().StringVar(&lockTo, "lock-to", "", "交接写锁目标成员（或 keep 保持当前持锁人）")
	cmd.Flags().StringVar(&lockRepo, "lock-repo", "", "可选：多仓场景指定写锁归属子仓名称或路径")
	cmd.Flags().StringVar(&phase, "phase", "", "同时推进 Session 阶段")
	cmd.Flags().StringVar(&verdict, "verdict", "", "结构化判定（如 CHANGES_REQUESTED / APPROVED / READY_FOR_HUMAN_GATE）")
	cmd.Flags().StringVar(&commitSHA, "commit", "", "关联的 Git Commit SHA")
	cmd.Flags().StringArrayVar(&commitsRaw, "commits", nil, "可选：多仓提交映射，格式 repo=sha（可重复或逗号分隔，或传 JSON 对象）")
	cmd.Flags().BoolVar(&silent, "silent", false, "静默进展贴：不触发下游唤醒（PROGRESS 默认开启）")
	cmd.Flags().StringVar(&askQuestion, "ask", "", "可选：结构化人类决策卡问题标题")
	cmd.Flags().StringArrayVar(&optionSpecs, "option", nil, "可选：决策卡选项（可重复，支持 id:label[:desc] 或 *id:label[:desc] 标推荐）")
	cmd.Flags().StringVar(&completeThread, "complete-thread", "", "可选：标记完成的 Plan DAG 线程 ID，自动解锁下游依赖线程")
	return cmd
}

func parseCommitsFlag(entries []string) (map[string]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	out := make(map[string]string)
	for _, raw := range entries {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "{") {
			var parsed map[string]string
			if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
				return nil, fmt.Errorf("解析 --commits JSON 失败: %w", err)
			}
			for k, v := range parsed {
				if ks := strings.TrimSpace(k); ks != "" && strings.TrimSpace(v) != "" {
					out[ks] = strings.TrimSpace(v)
				}
			}
			continue
		}
		for _, pair := range strings.Split(trimmed, ",") {
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			eq := strings.IndexByte(pair, '=')
			if eq <= 0 || eq == len(pair)-1 {
				return nil, fmt.Errorf("无效的 --commits 项 %q（应为 repo=sha）", pair)
			}
			out[strings.TrimSpace(pair[:eq])] = strings.TrimSpace(pair[eq+1:])
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func parseDecisionOptionsFlag(specs []string) []store.DecisionOption {
	if len(specs) == 0 {
		return nil
	}
	var opts []store.DecisionOption
	for i, raw := range specs {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		rec := false
		if strings.HasPrefix(s, "*") {
			rec = true
			s = strings.TrimSpace(strings.TrimPrefix(s, "*"))
		}
		parts := strings.SplitN(s, ":", 3)
		opt := store.DecisionOption{Recommended: rec}
		switch len(parts) {
		case 1:
			opt.ID = strconv.Itoa(i + 1)
			opt.Label = strings.TrimSpace(parts[0])
		case 2:
			opt.ID = strings.TrimSpace(parts[0])
			opt.Label = strings.TrimSpace(parts[1])
		default:
			opt.ID = strings.TrimSpace(parts[0])
			opt.Label = strings.TrimSpace(parts[1])
			opt.Description = strings.TrimSpace(parts[2])
		}
		if opt.ID == "" {
			opt.ID = strconv.Itoa(i + 1)
		}
		if opt.Label == "" {
			opt.Label = opt.ID
		}
		opts = append(opts, opt)
	}
	return opts
}

func newReadCmd() *cobra.Command {
	var (
		agent    string
		since    int
		limit    int
		markRead bool
		full     bool
	)

	cmd := &cobra.Command{
		Use:   "read",
		Short: "按游标增量读取当前 Hive Session 的留言板帖子",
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
			agentName := strings.TrimPrefix(strings.TrimSpace(agent), "@")
			if agentName == "" {
				agentName = strings.TrimPrefix(strings.TrimSpace(os.Getenv("HIVE_AGENT")), "@")
			}

			var posts []store.BoardPost
			err = client.Call(ctx, "board.read", daemon.ReadParams{
				SessionID: sess.ID,
				Agent:     agentName,
				SinceSeq:  since,
				Limit:     limit,
				MarkRead:  markRead,
				FullBody:  full,
			}, &posts)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(posts)
			}
			if len(posts) == 0 {
				fmt.Printf("Session %s (%s) 暂无未读帖子。\n", sess.ID, sess.Name)
				return nil
			}
			for _, p := range posts {
				mentions := "-"
				if len(p.Mentions) > 0 {
					mentions = "@" + strings.Join(p.Mentions, ",@")
				}
				fmt.Printf("#%d [%s] %s | @%s -> %s | lock=%s | verdict=%s\n",
					p.Seq, p.Type, formatTS(p.CreatedAt), p.Author, mentions,
					emptyDash(p.LockAfter), emptyDash(p.Verdict))
				fmt.Printf("  标题: %s\n", p.Title)
				if p.Silent {
					fmt.Printf("  属性: 静默进展贴\n")
				}
				if p.LockRepo != "" {
					fmt.Printf("  锁仓: %s\n", p.LockRepo)
				}
				if p.CommitSHA != "" {
					fmt.Printf("  提交: %s\n", p.CommitSHA)
				}
				if p.Ask != "" || len(p.Options) > 0 {
					status := "待拍板"
					if p.AnsweredOption != "" {
						status = fmt.Sprintf("已拍板=%s (#%d)", p.AnsweredOption, p.AnsweredBySeq)
					}
					fmt.Printf("  决策卡: %s [%s]\n", emptyDash(p.Ask), status)
					for idx, opt := range p.Options {
						rec := ""
						if opt.Recommended {
							rec = " [推荐]"
						}
						fmt.Printf("    %d. (%s) %s%s\n", idx+1, opt.ID, opt.Label, rec)
					}
				}
				if strings.TrimSpace(p.Body) != "" {
					for _, line := range strings.Split(strings.TrimRight(p.Body, "\n"), "\n") {
						fmt.Printf("  | %s\n", line)
					}
				}
				fmt.Println()
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&agent, "agent", "", "按该成员已读游标增量读取（默认读 HIVE_AGENT）")
	cmd.Flags().IntVar(&since, "since", -1, "从指定楼层之后读取（默认 -1 表示按 --agent 游标增量读；0 表示从头读）")
	cmd.Flags().IntVar(&limit, "limit", 20, "最多返回条数")
	cmd.Flags().BoolVar(&markRead, "mark-read", false, "读取后推进该成员的 last_read_seq 游标")
	cmd.Flags().BoolVar(&full, "full", false, "输出完整正文，不截断")
	return cmd
}

func newLockCmd() *cobra.Command {
	var (
		toMember string
		repoRoot string
		from     string
		reason   string
	)

	cmd := &cobra.Command{
		Use:   "lock",
		Short: "在当前 Hive Session 内显式调拨代码写锁（支持多仓 --repo）",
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
			target := strings.TrimPrefix(strings.TrimSpace(toMember), "@")
			if target == "" {
				return fmt.Errorf("请通过 --to 指定新的写锁持有人")
			}
			actor := strings.TrimPrefix(strings.TrimSpace(from), "@")
			if actor == "" {
				actor = "coord"
			}
			var lease store.WriteLease
			err = client.Call(ctx, "lock.transfer", daemon.TransferLockParams{
				SessionID: sess.ID,
				RepoRoot:  strings.TrimSpace(repoRoot),
				Actor:     actor,
				ToMember:  target,
				Reason:    reason,
			}, &lease)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(lease)
			}
			fmt.Printf("已将 Session %s (%s) 仓库 %s 的写锁调拨至 @%s（操作人=@%s, 原因=%s）。\n",
				sess.ID, sess.Name, lease.RepoRoot, lease.OwnerMember, actor, emptyDash(reason))
			return nil
		},
	}

	cmd.Flags().StringVar(&toMember, "to", "", "新的写锁持有人名称（禁止为 coord 或 monitor）")
	cmd.Flags().StringVar(&repoRoot, "repo", "", "可选：多仓场景指定目标子仓名称或路径（留空默认主仓）")
	cmd.Flags().StringVar(&from, "from", "coord", "调拨操作人（默认 coord）")
	cmd.Flags().StringVar(&reason, "reason", "", "调拨原因")
	return cmd
}

func newWaitCmd() *cobra.Command {
	var (
		agent   string
		timeout int
		wakeAll bool
	)

	cmd := &cobra.Command{
		Use:   "wait",
		Short: "零轮询阻塞等待当前 Hive Session 的相关事件或离线未读消息",
		RunE: func(cmd *cobra.Command, args []string) error {
			sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stopSig()

			client, err := ensureClient(sigCtx)
			if err != nil {
				return err
			}
			sess, err := resolveSession(sigCtx, client, "")
			if err != nil {
				return err
			}
			agentName := strings.TrimPrefix(strings.TrimSpace(agent), "@")
			if agentName == "" {
				agentName = strings.TrimPrefix(strings.TrimSpace(os.Getenv("HIVE_AGENT")), "@")
			}
			if agentName == "" {
				return fmt.Errorf("请通过 --agent（或环境变量 HIVE_AGENT）指定等待唤醒的成员")
			}

			var res daemon.WaitResult
			var deadline time.Time
			if timeout > 0 {
				deadline = time.Now().Add(time.Duration(timeout) * time.Second)
			}
			for {
				remTimeout := timeout
				if timeout > 0 {
					rem := int(time.Until(deadline).Seconds())
					if rem <= 0 {
						res = daemon.WaitResult{TimedOut: true, SessionID: sess.ID}
						break
					}
					remTimeout = rem
				}
				err = client.Call(sigCtx, "board.wait", daemon.WaitParams{
					SessionID:   sess.ID,
					Agent:       agentName,
					TimeoutSecs: remTimeout,
					WakeAll:     wakeAll,
				}, &res)
				if err == nil {
					break
				}
				if sigCtx.Err() != nil {
					return sigCtx.Err()
				}
				// Auto-reconnect across brief hived restarts without dropping a blocking waiter.
				msgLower := strings.ToLower(err.Error())
				if strings.Contains(msgLower, "closed connection") || strings.Contains(msgLower, "dial hived") || strings.Contains(msgLower, "eof") {
					select {
					case <-sigCtx.Done():
						return sigCtx.Err()
					case <-time.After(350 * time.Millisecond):
					}
					_ = client.EnsureRunning(sigCtx)
					continue
				}
				return err
			}
			if flagJSON {
				return printJSON(res)
			}
			if res.TimedOut {
				fmt.Printf("等待超时（Session=%s, latest=#%d, lock=@%s）。\n",
					sess.Name, res.LatestSeq, emptyDash(res.Lease.OwnerMember))
				return nil
			}
			fmt.Printf("已唤醒 @%s（原因=%s, Session=%s, latest=#%d, lock=@%s, 未读=%d 条）：\n",
				agentName, res.Reason, sess.Name, res.LatestSeq, emptyDash(res.Lease.OwnerMember), len(res.Posts))
			for _, p := range res.Posts {
				fmt.Printf("  #%d [%s] @%s: %s\n", p.Seq, p.Type, p.Author, p.Title)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&agent, "agent", "", "等待唤醒的成员名称（如 coord / gpt / verifier）")
	cmd.Flags().IntVar(&timeout, "timeout", 0, "超时秒数（0 表示持续阻塞直至唤醒或中断）")
	cmd.Flags().BoolVar(&wakeAll, "wake-all", false, "任何新帖均触发唤醒（默认 @coord 仅被里程碑/@mention 唤醒）")
	return cmd
}

func newWatchCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "watch",
		Short: "实时流式订阅当前 Hive Session 的留言板与成员事件",
		RunE: func(cmd *cobra.Command, args []string) error {
			sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stopSig()

			client, err := ensureClient(sigCtx)
			if err != nil {
				return err
			}
			sess, err := resolveSession(sigCtx, client, "")
			if err != nil {
				return err
			}
			if !flagJSON {
				fmt.Printf("正在订阅 Hive Session %s (%s) 的实时事件流（按 Ctrl-C 退出）...\n", sess.ID, sess.Name)
			}
			return client.Subscribe(sigCtx, sess.ID, func(ev daemon.StreamEvent) {
				if flagJSON {
					_ = printJSON(ev)
					return
				}
				fmt.Printf("[%s] (%s) %s\n", formatTS(ev.TS), ev.Kind, ev.Summary)
			})
		},
	}
	return cmd
}
