package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/trigger"
)

func newTriggerCmd() *cobra.Command {
	triggerCmd := &cobra.Command{
		Use:   "trigger",
		Short: "管理内核轻量触发器（wait 条件探测 / cron 定时巡检 / ls / cancel）",
	}

	triggerCmd.AddCommand(
		newTriggerWaitCmd(),
		newTriggerCronCmd(),
		newTriggerListCmd(),
		newTriggerCancelCmd(),
	)
	return triggerCmd
}

func newTriggerWaitCmd() *cobra.Command {
	var (
		cmdExpr  string
		name     string
		interval int
		timeout  int
		maxRuns  int
		wake     string
		prompt   string
	)

	cmd := &cobra.Command{
		Use:   "wait",
		Short: "注册条件探测触发器（命令退出码为 0 时自动发帖并唤醒指定成员）",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(cmdExpr) == "" {
				return fmt.Errorf("请通过 --cmd 指定条件探测命令")
			}
			if interval <= 0 {
				return fmt.Errorf("--interval 必须大于 0")
			}
			if timeout < 0 {
				return fmt.Errorf("--timeout 必须 >= 0")
			}
			if maxRuns < 0 {
				return fmt.Errorf("--max-runs 必须 >= 0")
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

			var created store.Trigger
			err = client.Call(ctx, "trigger.add", daemon.TriggerAddParams{
				SessionID:    sess.ID,
				Kind:         "condition",
				Name:         strings.TrimSpace(name),
				Expr:         strings.TrimSpace(cmdExpr),
				IntervalSecs: interval,
				TimeoutSecs:  timeout,
				WakeMember:   strings.TrimPrefix(strings.TrimSpace(wake), "@"),
				WakePrompt:   strings.TrimSpace(prompt),
				MaxRuns:      maxRuns,
				Repeat:       maxRuns == 0,
			}, &created)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(created)
			}
			fmt.Printf("已创建条件触发器 %s（Session=%s, interval=%ds, timeout=%ds, max_runs=%d, wake=@%s）\n  探测命令: %s\n",
				created.ID, sess.Name, created.IntervalSecs, created.TimeoutSecs, created.MaxRuns, created.WakeMember, created.Expr)
			return nil
		},
	}

	cmd.Flags().StringVar(&cmdExpr, "cmd", "", "条件探测命令（在 Session 仓库根目录执行，退出码 0 触发唤醒）")
	cmd.Flags().StringVar(&name, "name", "", "可选：触发器名称")
	cmd.Flags().IntVar(&interval, "interval", 15, "失败时的低频轮询间隔（秒）")
	cmd.Flags().IntVar(&timeout, "timeout", 3600, "超时自动告警时长（秒，0 表示永不超时）")
	cmd.Flags().IntVar(&maxRuns, "max-runs", 1, "最大触发次数（默认 1=单次触发；0 表示持续监测直至取消或超时）")
	cmd.Flags().StringVar(&wake, "wake", "coord", "条件达成时唤醒的目标成员（默认 coord）")
	cmd.Flags().StringVar(&prompt, "prompt", "", "触发唤醒时附带的说明或任务提示词")
	return cmd
}

func newTriggerCronCmd() *cobra.Command {
	var (
		expr    string
		name    string
		wake    string
		prompt  string
		maxRuns int
		timeout int
	)

	cmd := &cobra.Command{
		Use:   "cron",
		Short: "注册定时巡检触发器（支持标准 5 段 Cron 及 @every/@hourly/@daily）",
		RunE: func(cmd *cobra.Command, args []string) error {
			expr = strings.TrimSpace(expr)
			if expr == "" {
				return fmt.Errorf("请通过 --expr 指定 Cron 表达式（如 \"*/5 * * * *\" 或 \"@every 10m\"）")
			}
			if _, err := trigger.NextCronTime(expr, time.Now()); err != nil {
				return fmt.Errorf("无效的 Cron 表达式 %q: %w", expr, err)
			}
			if maxRuns < 0 {
				return fmt.Errorf("--max-runs 必须 >= 0")
			}
			if timeout < 0 {
				return fmt.Errorf("--timeout 必须 >= 0")
			}
			if maxRuns < 0 {
				return fmt.Errorf("--max-runs 必须 >= 0")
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

			var created store.Trigger
			err = client.Call(ctx, "trigger.add", daemon.TriggerAddParams{
				SessionID:   sess.ID,
				Kind:        "cron",
				Name:        strings.TrimSpace(name),
				Expr:        expr,
				TimeoutSecs: timeout,
				WakeMember:  strings.TrimPrefix(strings.TrimSpace(wake), "@"),
				WakePrompt:  strings.TrimSpace(prompt),
				MaxRuns:     maxRuns,
			}, &created)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(created)
			}
			fmt.Printf("已创建定时触发器 %s（Session=%s, expr=%q, wake=@%s, max_runs=%d, next=%s）\n",
				created.ID, sess.Name, created.Expr, created.WakeMember, created.MaxRuns, formatTS(created.NextCheckAt))
			return nil
		},
	}

	cmd.Flags().StringVar(&expr, "expr", "", "Cron 表达式（如 \"*/5 * * * *\", \"@every 5m\", \"@hourly\", \"@daily\"）")
	cmd.Flags().StringVar(&name, "name", "", "可选：触发器名称")
	cmd.Flags().StringVar(&wake, "wake", "coord", "到点唤醒的目标成员（默认 coord）")
	cmd.Flags().StringVar(&prompt, "prompt", "", "定时巡检提示词")
	cmd.Flags().IntVar(&maxRuns, "max-runs", 0, "最大触发次数（0 表示持续触发直至取消或会话归档）")
	cmd.Flags().IntVar(&timeout, "timeout", 0, "可选有效期（秒，0 表示不限）")
	return cmd
}

func newTriggerListCmd() *cobra.Command {
	var (
		status string
		all    bool
	)

	cmd := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "查看当前 Hive Session（或全部会话）的轻量触发器列表",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			sessionID := ""
			if !all {
				sess, err := resolveSession(ctx, client, "")
				if err != nil {
					return err
				}
				sessionID = sess.ID
			}

			var triggers []store.Trigger
			err = client.Call(ctx, "trigger.list", daemon.TriggerListParams{
				SessionID: sessionID,
				Status:    strings.TrimSpace(status),
			}, &triggers)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(triggers)
			}
			if len(triggers) == 0 {
				fmt.Println("暂无触发器记录。")
				return nil
			}
			for _, t := range triggers {
				runs := fmt.Sprintf("%d", t.RunCount)
				if t.MaxRuns > 0 {
					runs = fmt.Sprintf("%d/%d", t.RunCount, t.MaxRuns)
				}
				namePart := ""
				if t.Name != "" {
					namePart = fmt.Sprintf(" (%s)", t.Name)
				}
				fmt.Printf("• %s%s [%s | %s] wake=@%s runs=%s next=%s\n  expr: %s\n",
					t.ID, namePart, t.Kind, t.Status, t.WakeMember, runs, formatTS(t.NextCheckAt), t.Expr)
				if t.LastResult != "" {
					fmt.Printf("  last: %s\n", t.LastResult)
				}
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&status, "status", "", "按状态筛选（active | fired | expired | cancelled）")
	cmd.Flags().BoolVar(&all, "all", false, "列出全部 Hive Session 的触发器")
	return cmd
}

func newTriggerCancelCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "cancel <trigger-id>",
		Aliases: []string{"rm", "delete"},
		Short:   "取消指定 ID 的活跃触发器",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			triggerID := strings.TrimSpace(args[0])
			if triggerID == "" {
				return fmt.Errorf("请指定要取消的触发器 ID")
			}

			ctx := cmd.Context()
			client, err := ensureClient(ctx)
			if err != nil {
				return err
			}
			sessionID := ""
			if sel := currentSelector(""); sel != "" {
				sess, err := resolveSession(ctx, client, sel)
				if err != nil {
					return err
				}
				sessionID = sess.ID
			}

			var cancelled store.Trigger
			err = client.Call(ctx, "trigger.cancel", daemon.TriggerCancelParams{
				SessionID: sessionID,
				TriggerID: triggerID,
			}, &cancelled)
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(cancelled)
			}
			fmt.Printf("已取消触发器 %s（Session=%s, status=%s）。\n", cancelled.ID, cancelled.SessionID, cancelled.Status)
			return nil
		},
	}
	return cmd
}
