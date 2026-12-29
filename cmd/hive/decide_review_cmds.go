package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/wanyakun/hive/internal/daemon"
)

func newDecideCmd() *cobra.Command {
	var (
		comment string
		actor   string
	)

	cmd := &cobra.Command{
		Use:   "decide <seq> <choice>",
		Short: "对当前 Hive Session 指定楼层的结构化决策卡拍板（支持序号、选项 ID 或标签）",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			seqRaw := strings.TrimPrefix(strings.TrimSpace(args[0]), "#")
			postSeq, err := strconv.Atoi(seqRaw)
			if err != nil || postSeq <= 0 {
				return fmt.Errorf("无效的楼层序号 %q（示例：hive decide 3 1）", args[0])
			}
			choice := strings.TrimSpace(args[1])
			if choice == "" {
				return fmt.Errorf("请指定拍板选项")
			}

			ctx := cmd.Context()
			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			sess, err := resolveSession(ctx, client, "")
			if err != nil {
				return err
			}

			actorName := strings.TrimPrefix(strings.TrimSpace(actor), "@")
			if actorName == "" {
				actorName = "human"
			}

			var res daemon.AnswerDecisionResult
			err = client.Call(ctx, "board.answer", daemon.AnswerDecisionParams{
				SessionID: sess.ID,
				PostSeq:   postSeq,
				Actor:     actorName,
				Choice:    choice,
				Comment:   strings.TrimSpace(comment),
			}, &res)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res)
			}
			fmt.Printf("已对决策卡 #%d 完成拍板：%s（生成 HUMAN_STEER #%d，Session=%s）\n",
				res.QuestionPost.Seq, res.QuestionPost.AnsweredOption, res.AnswerPost.Seq, sess.Name)
			return nil
		},
	}

	cmd.Flags().StringVarP(&comment, "comment", "m", "", "可选：拍板补充说明")
	cmd.Flags().StringVar(&actor, "from", "human", "拍板操作人（默认 human）")
	return cmd
}

type diffReviewComment struct {
	FilePath string
	LineNo   int
	Comment  string
}

func newReviewDiffCmd() *cobra.Command {
	var (
		toMember string
		comments []string
		lockTo   string
		lockRepo string
		title    string
		from     string
		verdict  string
	)

	cmd := &cobra.Command{
		Use:   "review-diff",
		Short: "按 file:line:意见 提交结构化 Git Diff 行级审查意见给指定 Worker 并可选移交写锁",
		RunE: func(cmd *cobra.Command, args []string) error {
			target := strings.TrimPrefix(strings.TrimSpace(toMember), "@")
			if target == "" {
				return fmt.Errorf("请通过 --to 指定接收审查意见的成员（如 --to worker1）")
			}
			if len(comments) == 0 {
				return fmt.Errorf("请至少通过 --comment 提供一条 \"path:line:意见\" 审查批注")
			}

			parsed := make([]diffReviewComment, 0, len(comments))
			for _, raw := range comments {
				item, err := parseDiffCommentSpec(raw)
				if err != nil {
					return err
				}
				parsed = append(parsed, item)
			}

			ctx := cmd.Context()
			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			sess, err := resolveSession(ctx, client, "")
			if err != nil {
				return err
			}

			authorName := strings.TrimPrefix(strings.TrimSpace(from), "@")
			if authorName == "" {
				authorName = "human"
			}
			effectiveLockTo := strings.TrimPrefix(strings.TrimSpace(lockTo), "@")
			if effectiveLockTo == "" {
				effectiveLockTo = "keep"
			}
			effectiveTitle := strings.TrimSpace(title)
			if effectiveTitle == "" {
				effectiveTitle = fmt.Sprintf("Diff 行级审校意见（%d 条 -> @%s）", len(parsed), target)
			}
			effectiveVerdict := strings.ToUpper(strings.TrimSpace(verdict))
			if effectiveVerdict == "" {
				effectiveVerdict = "CHANGES_REQUESTED"
			}

			body := formatDiffReviewCommentsMarkdown(parsed)
			var res daemon.PostResult
			err = client.Call(ctx, "board.post", daemon.PostParams{
				SessionID: sess.ID,
				Author:    authorName,
				Mentions:  []string{target},
				Type:      "REVIEW",
				Title:     effectiveTitle,
				Body:      body,
				Verdict:   effectiveVerdict,
				LockTo:    effectiveLockTo,
				LockRepo:  strings.TrimSpace(lockRepo),
			}, &res)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res)
			}
			fmt.Printf("已发布 Diff 审校意见 #%d [%s/%s] -> @%s（共 %d 条批注, 当前写锁=@%s）\n",
				res.Post.Seq, res.Post.Type, res.Post.Verdict, target, len(parsed), emptyDash(res.Lease.OwnerMember))
			return nil
		},
	}

	cmd.Flags().StringVar(&toMember, "to", "", "接收审查意见的目标成员（必填）")
	cmd.Flags().StringArrayVarP(&comments, "comment", "c", nil, "行级批注，格式 \"path:line:意见\"（可重复指定多条）")
	cmd.Flags().StringVar(&lockTo, "lock-to", "", "可选：同步移交写锁给目标成员（默认 keep）")
	cmd.Flags().StringVar(&lockRepo, "lock-repo", "", "可选：多仓场景指定写锁归属子仓")
	cmd.Flags().StringVar(&title, "title", "", "可选：自定义审查帖子标题")
	cmd.Flags().StringVar(&from, "from", "human", "审查发起人（默认 human）")
	cmd.Flags().StringVar(&verdict, "verdict", "CHANGES_REQUESTED", "审查结论（默认 CHANGES_REQUESTED）")
	return cmd
}

// parseDiffCommentSpec parses a "path:line:comment" specification (also safe with Windows drive paths like C:\a\b.go:42:msg).
func parseDiffCommentSpec(raw string) (diffReviewComment, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return diffReviewComment{}, fmt.Errorf("审查批注不能为空（应为 path:line:意见）")
	}

	// Skip Windows drive letter colon (e.g. "C:\...") when searching for the path/line delimiter.
	searchStart := 0
	if len(trimmed) >= 2 && trimmed[1] == ':' && ((trimmed[0] >= 'A' && trimmed[0] <= 'Z') || (trimmed[0] >= 'a' && trimmed[0] <= 'z')) {
		searchStart = 2
	}

	firstColon := strings.IndexByte(trimmed[searchStart:], ':')
	if firstColon < 0 {
		return diffReviewComment{}, fmt.Errorf("无效的 --comment 格式 %q（应为 \"path:line:意见\"）", raw)
	}
	firstColon += searchStart

	secondColonRel := strings.IndexByte(trimmed[firstColon+1:], ':')
	if secondColonRel < 0 {
		return diffReviewComment{}, fmt.Errorf("无效的 --comment 格式 %q（缺少行号或意见，应为 \"path:line:意见\"）", raw)
	}
	secondColon := firstColon + 1 + secondColonRel

	filePath := strings.TrimSpace(trimmed[:firstColon])
	lineStr := strings.TrimSpace(trimmed[firstColon+1 : secondColon])
	note := strings.TrimSpace(trimmed[secondColon+1:])

	if filePath == "" {
		return diffReviewComment{}, fmt.Errorf("无效的 --comment %q：文件路径不能为空", raw)
	}
	lineNo, err := strconv.Atoi(lineStr)
	if err != nil || lineNo <= 0 {
		return diffReviewComment{}, fmt.Errorf("无效的 --comment %q：行号 %q 必须为正整数", raw, lineStr)
	}
	if note == "" {
		return diffReviewComment{}, fmt.Errorf("无效的 --comment %q：审查意见不能为空", raw)
	}

	return diffReviewComment{
		FilePath: filePath,
		LineNo:   lineNo,
		Comment:  note,
	}, nil
}

// formatDiffReviewCommentsMarkdown formats grouped, line-sorted diff review items into a clean Markdown checklist.
func formatDiffReviewCommentsMarkdown(items []diffReviewComment) string {
	grouped := make(map[string][]diffReviewComment)
	var files []string
	for _, it := range items {
		if _, exists := grouped[it.FilePath]; !exists {
			files = append(files, it.FilePath)
		}
		grouped[it.FilePath] = append(grouped[it.FilePath], it)
	}
	sort.Strings(files)

	var lines []string
	lines = append(lines, "请按以下行级 Diff 审查意见逐项修改：")
	for _, f := range files {
		entries := grouped[f]
		sort.SliceStable(entries, func(i, j int) bool {
			return entries[i].LineNo < entries[j].LineNo
		})
		lines = append(lines, "", fmt.Sprintf("### `%s`", f))
		for _, e := range entries {
			lines = append(lines, fmt.Sprintf("- `%s:%d`: %s", e.FilePath, e.LineNo, e.Comment))
		}
	}
	return strings.Join(lines, "\n")
}
