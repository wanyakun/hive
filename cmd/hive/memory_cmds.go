package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/memory"
	"github.com/wanyakun/hive/internal/worktree"
)

func newMemoryCmd() *cobra.Command {
	memCmd := &cobra.Command{
		Use:   "memory",
		Short: "管理项目长期记忆库（.hive/MEMORY.md，带乐观锁与 16 KiB 有界淘汰）",
	}

	memCmd.AddCommand(
		newMemoryShowCmd(),
		newMemoryAddCmd(),
		newMemorySetCmd(),
	)
	return memCmd
}

func newMemoryShowCmd() *cobra.Command {
	var repoDir string

	cmd := &cobra.Command{
		Use:   "show",
		Short: "查看当前项目 .hive/MEMORY.md 的版本与内容",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			repoRoot, sessionID, err := resolveMemoryTarget(ctx, repoDir)
			if err != nil {
				return err
			}

			doc, err := callMemoryRead(ctx, sessionID, repoRoot)
			if err != nil {
				return err
			}
			if flagJSON {
				return writeCmdJSON(cmd.OutOrStdout(), doc)
			}

			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "项目记忆路径: %s\n", doc.Path)
			fmt.Fprintf(out, "版本 / 大小:  v%d | %d / %d bytes | 更新时间: %s\n",
				doc.Version, doc.ByteSize, memory.MaxMemoryBytes, formatTS(doc.UpdatedAt))
			if strings.TrimSpace(doc.Content) == "" {
				fmt.Fprintln(out, "\n（当前仓库尚未沉淀项目记忆，可使用 `hive memory add --title \"...\" --summary \"...\"` 追加。）")
				return nil
			}
			fmt.Fprintln(out, "\n---")
			fmt.Fprintln(out, strings.TrimRight(doc.Content, "\n"))
			return nil
		},
	}

	cmd.Flags().StringVar(&repoDir, "repo", "", "目标仓库路径（默认当前目录或 -s 指定 Session 所属仓库）")
	return cmd
}

func newMemoryAddCmd() *cobra.Command {
	var (
		repoDir string
		title   string
		summary string
		file    string
	)

	cmd := &cobra.Command{
		Use:   "add [summary...]",
		Short: "向项目 .hive/MEMORY.md 追加一条带日期的经验条目（超 16 KiB 自动淘汰最旧条目）",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			repoRoot, sessionID, err := resolveMemoryTarget(ctx, repoDir)
			if err != nil {
				return err
			}

			body, err := readMemoryTextInput(cmd.InOrStdin(), summary, file, args)
			if err != nil {
				return err
			}
			if strings.TrimSpace(title) == "" && strings.TrimSpace(body) == "" {
				return fmt.Errorf("请至少提供 --title 或摘要内容（--summary / --file / 位置参数）")
			}

			doc, err := callMemoryAppend(ctx, sessionID, repoRoot, title, body)
			if err != nil {
				return err
			}
			if flagJSON {
				return writeCmdJSON(cmd.OutOrStdout(), doc)
			}

			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "已追加项目记忆：v%d (%d / %d bytes)\n", doc.Version, doc.ByteSize, memory.MaxMemoryBytes)
			fmt.Fprintf(out, "路径: %s\n", doc.Path)
			return nil
		},
	}

	cmd.Flags().StringVar(&repoDir, "repo", "", "目标仓库路径（默认当前目录或 -s 指定 Session 所属仓库）")
	cmd.Flags().StringVarP(&title, "title", "t", "", "记忆条目标题（例如“架构约定”）")
	cmd.Flags().StringVar(&summary, "summary", "", "记忆条目正文内容")
	cmd.Flags().StringVar(&summary, "body", "", "记忆条目正文内容（--summary 别名）")
	cmd.Flags().StringVarP(&file, "file", "f", "", "从文件（或 '-' 标准输入）读取记忆条目正文")
	return cmd
}

func newMemorySetCmd() *cobra.Command {
	var (
		repoDir         string
		content         string
		file            string
		expectedVersion int
		force           bool
	)

	cmd := &cobra.Command{
		Use:   "set [content...]",
		Short: "使用乐观锁全量更新项目 .hive/MEMORY.md（传 --expected-version N 校验版本，或 --force 强制覆盖）",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			repoRoot, sessionID, err := resolveMemoryTarget(ctx, repoDir)
			if err != nil {
				return err
			}

			body, err := readMemoryTextInput(cmd.InOrStdin(), content, file, args)
			if err != nil {
				return err
			}

			expVer := 0
			if force {
				expVer = -1
			} else if cmd.Flags().Changed("expected-version") {
				expVer = expectedVersion
			}

			doc, err := callMemorySet(ctx, sessionID, repoRoot, body, expVer)
			if err != nil {
				return err
			}
			if flagJSON {
				return writeCmdJSON(cmd.OutOrStdout(), doc)
			}

			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "已更新项目记忆：v%d (%d / %d bytes)\n", doc.Version, doc.ByteSize, memory.MaxMemoryBytes)
			fmt.Fprintf(out, "路径: %s\n", doc.Path)
			return nil
		},
	}

	cmd.Flags().StringVar(&repoDir, "repo", "", "目标仓库路径（默认当前目录或 -s 指定 Session 所属仓库）")
	cmd.Flags().StringVar(&content, "content", "", "写入 MEMORY.md 的完整正文")
	cmd.Flags().StringVar(&content, "body", "", "写入 MEMORY.md 的完整正文（--content 别名）")
	cmd.Flags().StringVarP(&file, "file", "f", "", "从文件（或 '-' 标准输入）读取写入正文")
	cmd.Flags().IntVar(&expectedVersion, "expected-version", 0, "乐观锁期望版本号（0=仅新建，N=匹配当前版本，-1=强制覆盖）")
	cmd.Flags().BoolVar(&force, "force", false, "忽略版本冲突强制覆盖写入（等价 --expected-version -1）")
	return cmd
}

func newTemplatesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "templates [id]",
		Aliases: []string{"template", "tpl"},
		Short:   "查看内置与自定义团队预设模板（含角色灵魂 SOUL 与模式配置）",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if len(args) == 1 {
				return runTemplateDetail(ctx, cmd.OutOrStdout(), args[0])
			}
			return runTemplateList(ctx, cmd.OutOrStdout())
		},
	}

	showCmd := &cobra.Command{
		Use:   "show <id>",
		Short: "查看指定团队模板的详细角色与 SOUL 提示词",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTemplateDetail(cmd.Context(), cmd.OutOrStdout(), args[0])
		},
	}
	cmd.AddCommand(showCmd)
	return cmd
}

func runTemplateList(ctx context.Context, out io.Writer) error {
	templates, err := callTemplateList(ctx)
	if err != nil {
		return err
	}
	if flagJSON {
		return writeCmdJSON(out, templates)
	}
	if len(templates) == 0 {
		fmt.Fprintln(out, "当前没有可用的团队预设模板。")
		return nil
	}

	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tMODE\tSOURCE\tROLES\tDESCRIPTION")
	for _, tpl := range templates {
		src := "builtin"
		if !tpl.Builtin {
			src = "custom"
		}
		var roleNames []string
		for _, r := range tpl.Roles {
			roleNames = append(roleNames, fmt.Sprintf("@%s(%s/%s)", r.Name, r.Role, r.Driver))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			tpl.ID, emptyDash(tpl.Mode), src, strings.Join(roleNames, ", "), tpl.Description)
	}
	_ = tw.Flush()
	return nil
}

func runTemplateDetail(ctx context.Context, out io.Writer, id string) error {
	templates, err := callTemplateList(ctx)
	if err != nil {
		return err
	}
	needle := strings.TrimSpace(id)
	var matched *memory.TeamTemplate
	for i := range templates {
		if templates[i].ID == needle || strings.EqualFold(templates[i].ID, needle) {
			cp := templates[i]
			matched = &cp
			break
		}
	}
	if matched == nil {
		return fmt.Errorf("%w: %q", memory.ErrTemplateNotFound, needle)
	}
	if flagJSON {
		return writeCmdJSON(out, matched)
	}

	src := "builtin"
	if !matched.Builtin {
		src = matched.SourcePath
	}
	fmt.Fprintf(out, "模板 ID: %s (%s)\n", matched.ID, matched.Name)
	fmt.Fprintf(out, "模式:    %s | 来源: %s\n", emptyDash(matched.Mode), src)
	if strings.TrimSpace(matched.Description) != "" {
		fmt.Fprintf(out, "说明:    %s\n", matched.Description)
	}
	if len(matched.CharterRules) > 0 {
		fmt.Fprintln(out, "\n硬规范 (Charter Rules):")
		for _, rule := range matched.CharterRules {
			fmt.Fprintf(out, "  - %s\n", rule)
		}
	}
	if len(matched.Roles) > 0 {
		fmt.Fprintln(out, "\n预设角色:")
		tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "  NAME\tROLE\tDRIVER\tMODEL\tWORKSPACE\tSOUL")
		for _, r := range matched.Roles {
			hasSoul := "no"
			if strings.TrimSpace(r.SoulPrompt) != "" {
				hasSoul = fmt.Sprintf("yes (%dB)", len(r.SoulPrompt))
			}
			fmt.Fprintf(tw, "  @%s\t%s\t%s\t%s\t%s\t%s\n",
				r.Name, r.Role, r.Driver, emptyDash(r.Model), emptyDash(r.Workspace), hasSoul)
		}
		_ = tw.Flush()
	}
	return nil
}

func resolveMemoryTarget(ctx context.Context, explicitRepo string) (repoRoot string, sessionID string, err error) {
	if strings.TrimSpace(explicitRepo) != "" {
		root, rerr := worktree.ResolveRepoRoot(explicitRepo)
		if rerr != nil {
			return "", "", rerr
		}
		return root, "", nil
	}
	if sel := currentSelector(""); sel != "" {
		client, cerr := ensureClient(ctx)
		if cerr != nil {
			return "", "", cerr
		}
		sess, serr := resolveSession(ctx, client, sel)
		if serr != nil {
			return "", "", serr
		}
		return sess.RepoRoot, sess.ID, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", "", err
	}
	root, err := worktree.ResolveRepoRoot(cwd)
	if err != nil {
		return "", "", err
	}
	return root, "", nil
}

func readMemoryTextInput(stdin io.Reader, flagVal, filePath string, args []string) (string, error) {
	if strings.TrimSpace(filePath) != "" {
		if strings.TrimSpace(filePath) == "-" {
			data, err := io.ReadAll(stdin)
			if err != nil {
				return "", fmt.Errorf("read stdin: %w", err)
			}
			return string(data), nil
		}
		data, err := os.ReadFile(filePath)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", filePath, err)
		}
		return string(data), nil
	}
	if flagVal != "" {
		return flagVal, nil
	}
	if len(args) > 0 {
		return strings.Join(args, " "), nil
	}
	return "", nil
}

func isUnknownRPCMethodErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNKNOWN_METHOD") || strings.Contains(msg, "unknown method")
}

func callMemoryRead(ctx context.Context, sessionID, repoRoot string) (*memory.MemoryDoc, error) {
	if client, err := newDaemonClient(); err == nil && client.IsRunning() {
		var doc memory.MemoryDoc
		callErr := client.Call(ctx, "memory.read", daemon.MemoryReadParams{
			SessionID: sessionID,
			RepoRoot:  repoRoot,
		}, &doc)
		if callErr == nil {
			return &doc, nil
		}
		if !isUnknownRPCMethodErr(callErr) {
			return nil, callErr
		}
	}
	return memory.ReadMemory(repoRoot)
}

func callMemoryAppend(ctx context.Context, sessionID, repoRoot, title, summary string) (*memory.MemoryDoc, error) {
	if client, err := newDaemonClient(); err == nil && client.IsRunning() {
		var doc memory.MemoryDoc
		callErr := client.Call(ctx, "memory.write", daemon.MemoryWriteParams{
			SessionID: sessionID,
			RepoRoot:  repoRoot,
			Mode:      "append",
			Title:     title,
			Summary:   summary,
		}, &doc)
		if callErr == nil {
			return &doc, nil
		}
		if !isUnknownRPCMethodErr(callErr) {
			return nil, callErr
		}
	}
	return memory.AppendMemoryEntry(repoRoot, sessionID, title, summary)
}

func callMemorySet(ctx context.Context, sessionID, repoRoot, content string, expectedVersion int) (*memory.MemoryDoc, error) {
	if client, err := newDaemonClient(); err == nil && client.IsRunning() {
		var doc memory.MemoryDoc
		exp := expectedVersion
		callErr := client.Call(ctx, "memory.write", daemon.MemoryWriteParams{
			SessionID:       sessionID,
			RepoRoot:        repoRoot,
			Mode:            "set",
			Content:         content,
			ExpectedVersion: &exp,
		}, &doc)
		if callErr == nil {
			return &doc, nil
		}
		if !isUnknownRPCMethodErr(callErr) {
			return nil, callErr
		}
	}
	return memory.WriteMemory(repoRoot, content, expectedVersion)
}

func callTemplateList(ctx context.Context) ([]memory.TeamTemplate, error) {
	if client, err := newDaemonClient(); err == nil && client.IsRunning() {
		var list []memory.TeamTemplate
		callErr := client.Call(ctx, "template.list", nil, &list)
		if callErr == nil {
			return list, nil
		}
		if !isUnknownRPCMethodErr(callErr) {
			return nil, callErr
		}
	}
	paths, err := config.ResolveHomePaths()
	if err != nil {
		return memory.ListTemplates("")
	}
	return memory.ListTemplates(paths.Root)
}

func writeCmdJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
