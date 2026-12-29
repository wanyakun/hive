package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

func renderLiveBox(m *BoardModel, width, height int) string {
	innerW := m.surfaceInnerWidth(width)
	innerH := m.surfaceInnerHeight(height)
	focused := m.focusPane == focusRight

	if m.isPlanSelected() {
		return renderPlanDetailBox(m, width, height, innerW, innerH, focused)
	}

	if m.isAddMemberSelected() {
		lines := []string{
			styleSectionTitle.Render("添加团队新角色"),
			"",
			"按 " + styleFooterKey.Render("Enter") + " 打开添加角色向导，可按需新增：",
			"  • " + styleHeaderMeta.Render("worker") + styleMuted.Render("   — 代码开发与问题修复（推荐 codex + worktree 隔离分支）"),
			"  • " + styleHeaderMeta.Render("verifier") + styleMuted.Render(" — 独立红队复审与测试验收（异构模型交叉检查）"),
			"  • " + styleHeaderMeta.Render("monitor") + styleMuted.Render("  — 只读状态巡检与策略观测"),
			"",
			styleMuted.Render("提示：也可以直接在右侧原生 @coord 对话中让协调官自动按需创建角色。"),
		}
		return m.renderSurface("[1] 实时动态 (Live)", focused, lines, width, height)
	}

	mem := m.currentMember()
	if mem == nil {
		return m.renderSurface("[1] 实时动态 (Live)", focused, []string{styleMuted.Render("未选中任何成员。")}, width, height)
	}

	modelStr := mem.Model
	if modelStr == "" {
		modelStr = "CLI 默认"
	}

	var header []string
	meta := fmt.Sprintf("@%s (%s · %s/%s)  │  %s  │  已读 #%d",
		mem.Name, mem.Role, mem.Driver, modelStr, stateBadge(mem.State), mem.LastReadSeq)
	header = append(header, meta)
	if mem.WorktreePath != "" {
		header = append(header, styleMuted.Render(fmt.Sprintf("工作区: %s (%s)", mem.WorktreePath, mem.BranchName)))
	}
	header = append(header, styleDivider.Render(strings.Repeat("─", innerW)))

	bodyHeight := innerH - len(header)
	if bodyHeight < 1 {
		bodyHeight = 1
	}

	var bodyLines []string
	if mem.Role == "coordinator" {
		bodyLines = append(bodyLines, styleOK.Render("👉 按 Enter 打开操作菜单，按 c / o 在右侧分屏打开或聚焦原生 @coord 对话"))
		bodyLines = append(bodyLines, styleMuted.Render("💡 暂时收起右侧：按 z（或 Ghostty ⌘⇧Enter）放大看板，右侧原生会话后台 100% 保活不退出"))
		bodyLines = append(bodyLines, styleMuted.Render("💡 切换与关闭：⌘[ / ⌘] 左右切焦点，t 在独立新 Tab 打开，w 关闭 @coord 分屏窗口"))
		if mem.NativeSessionID != "" {
			bodyLines = append(bodyLines, styleMuted.Render("🔗 已绑定原生会话 ID: "+mem.NativeSessionID+"（关闭窗口不丢历史，下次自动 --resume 续接）"))
		} else {
			bodyLines = append(bodyLines, styleMuted.Render("🔗 首次进入对话后将自动绑定原生会话 ID，后续支持断线无损续接。"))
		}
		bodyLines = append(bodyLines, "")
		if len(m.posts) > 0 {
			bodyLines = append(bodyLines, styleSectionTitle.Render(fmt.Sprintf("最近留言板动态（共 %d 条 · 按 Tab 切至 [2] 留言板查看全文）", len(m.posts))))
			limit := minInt(len(m.posts), 5)
			for i := len(m.posts) - 1; i >= len(m.posts)-limit; i-- {
				p := m.posts[i]
				bodyLines = append(bodyLines, fmt.Sprintf("  #%d %s @%s: %s", p.Seq, postTypeBadge(p.Type), p.Author, p.Title))
			}
		} else {
			bodyLines = append(bodyLines, styleMuted.Render("当前留言板暂无派单记录。打开 @coord 对话并下达任务后，进度将实时同步在此。"))
		}
	} else if len(m.liveEvents) == 0 {
		bodyLines = append(bodyLines, styleMuted.Render("暂无结构化执行事件。当 @"+mem.Name+" 被 @mention 或获得写锁唤醒时，Thinking / Tool / Diff 将实时滚动。"))
		bodyLines = append(bodyLines, "")
		bodyLines = append(bodyLines, "快捷提示：")
		bodyLines = append(bodyLines, "  • 按 "+styleFooterKey.Render("Enter")+" 打开操作菜单（分屏切换 / 新 Tab / 隐藏分屏 / 插话 / 切锁 / 休眠 / 关窗）")
		bodyLines = append(bodyLines, "  • 按 "+styleFooterKey.Render("o")+" 右侧分屏原位切换至 @"+mem.Name+"（不挤占 @coord），按 "+styleFooterKey.Render("t")+" 在新 Tab 打开")
		bodyLines = append(bodyLines, "  • 按 "+styleFooterKey.Render("z")+" 暂时隐藏/展开右侧分屏（后台保活），按 "+styleFooterKey.Render("w")+" 关闭 @"+mem.Name+" 分屏窗口")
	} else {
		for _, ev := range m.liveEvents {
			ts := time.Unix(ev.CreatedAt, 0).Format("15:04:05")
			var badge string
			switch ev.Kind {
			case "thinking":
				badge = styleMuted.Render("💭 THINK ")
			case "tool_call":
				badge = lipgloss.NewStyle().Foreground(colorAccent).Render("🔧 TOOL  ")
			case "tool_result":
				badge = styleOK.Render("✓ RESULT ")
			case "quota_halt":
				badge = styleWarn.Render("⚠ QUOTA  ")
			case "error":
				badge = styleError.Render("✗ ERROR  ")
			case "turn_start":
				badge = lipgloss.NewStyle().Foreground(colorPrimary).Render("▶ START  ")
			case "turn_end":
				badge = styleMuted.Render("■ END    ")
			default:
				badge = styleHeaderMeta.Render("📝 TEXT  ")
			}
			line := fmt.Sprintf("%s %s %s", styleMuted.Render(ts), badge, ev.Summary)
			bodyLines = append(bodyLines, line)
			if strings.TrimSpace(ev.Detail) != "" && (ev.Kind == "error" || ev.Kind == "quota_halt" || ev.Kind == "tool_result") {
				for i, dl := range wrapLine(strings.TrimSpace(ev.Detail), maxInt(10, innerW-6)) {
					if i >= 3 {
						bodyLines = append(bodyLines, styleMuted.Render("    ..."))
						break
					}
					bodyLines = append(bodyLines, styleMuted.Render("    │ "+dl))
				}
			}
		}
	}

	// Tail-follow scroll window when liveScroll == -1.
	start := 0
	if len(bodyLines) > bodyHeight {
		if m.liveScroll < 0 || m.liveScroll > len(bodyLines)-bodyHeight {
			start = len(bodyLines) - bodyHeight
		} else {
			start = m.liveScroll
		}
	}
	end := minInt(len(bodyLines), start+bodyHeight)
	visible := append(header, bodyLines[start:end]...)

	title := fmt.Sprintf("[1] 实时动态 · @%s", mem.Name)
	return m.renderSurface(title, focused, visible, width, height)
}

func renderPlanDetailBox(m *BoardModel, width, height, innerW, innerH int, focused bool) string {
	plan := m.parseCurrentPlan()

	lockStr := "无锁"
	if len(m.status.Leases) > 1 {
		lockStr = fmt.Sprintf("多仓(%d)", len(m.status.Leases))
	} else if m.status.Lease.OwnerMember != "" {
		lockStr = "@" + m.status.Lease.OwnerMember
	}
	header := []string{
		fmt.Sprintf("阶段: %s  │  判定: %s  │  代码写锁: %s",
			styleHeaderMeta.Render(emptyOrDash(m.status.Session.Phase)),
			styleHeaderMeta.Render(emptyOrDash(m.status.Session.Verdict)),
			styleWarn.Render(lockStr)),
		styleDivider.Render(strings.Repeat("─", innerW)),
	}

	var body []string
	if len(m.status.Leases) > 1 {
		body = append(body, styleSectionTitle.Render(fmt.Sprintf("🔒 多仓写锁 (%d)", len(m.status.Leases))))
		body = append(body, formatMultiRepoLeaseRows(m.status, innerW)...)
		body = append(body, "")
	}
	if plan.GoalTitle == "" && plan.GoalLine == "" && len(plan.Threads) == 0 && len(plan.Tasks) == 0 {
		body = append(body, styleSectionTitle.Render("当前 Session 尚未设置全局计划 (PLAN)"))
		body = append(body, "")
		body = append(body, styleHeaderMeta.Render("什么是全局计划 (PLAN)？"))
		for _, dl := range wrapLine("它是当前 Hive Session 的顶层作战蓝图，用于记录总目标、阶段摘要、并行子任务线程进度以及成员职责分工。各角色每次被唤醒时都会参考这份计划，避免协作跑偏。", innerW) {
			body = append(body, styleMuted.Render(dl))
		}
		body = append(body, "")
		body = append(body, styleHeaderMeta.Render("如何设置或更新？"))
		body = append(body, "  • "+styleFooterKey.Render("[Enter]")+"  立即手动填写或修改总目标与阶段说明")
		body = append(body, "  • "+styleFooterKey.Render("@coord")+"   在右侧对话中让 @coord 调用 hive_plan_update 自动维护任务与进度")
		body = append(body, "  • "+styleFooterKey.Render("CLI")+"      运行 hive plan --goal \"总目标\" --line \"阶段说明\"")
	} else {
		if plan.GoalTitle != "" {
			body = append(body, styleSectionTitle.Render("🎯 全局目标 (Goal)"))
			for _, wl := range wrapLine(plan.GoalTitle, innerW) {
				body = append(body, lipgloss.NewStyle().Bold(true).Render(wl))
			}
		}
		if plan.GoalLine != "" {
			body = append(body, "")
			body = append(body, styleSectionTitle.Render("📝 阶段说明"))
			for _, wl := range wrapLine(plan.GoalLine, innerW) {
				body = append(body, wl)
			}
		}
		if len(plan.Threads) > 0 {
			body = append(body, "")
			body = append(body, styleSectionTitle.Render(fmt.Sprintf("🧵 并行子任务线程 (%d)", len(plan.Threads))))
			hasDAG := planHasDAGDeps(plan.Threads)
			depStyle := lipgloss.NewStyle().Foreground(colorAccent)
			for _, th := range plan.Threads {
				badge := styleMuted.Render("○ 待处理")
				switch strings.ToLower(th.Status) {
				case "done":
					badge = styleOK.Render("✓ 已完成")
				case "in_progress", "working":
					badge = styleWarn.Render("● 进行中")
				case "blocked", "failed":
					badge = styleError.Render("✗ 阻塞")
				}
				ownerPart := ""
				if th.Owner != "" {
					ownerPart = " (@" + th.Owner + ")"
				}
				displayName := th.Name
				if hasDAG && strings.TrimSpace(th.ID) != "" {
					displayName = fmt.Sprintf("[%s] %s", strings.TrimSpace(th.ID), th.Name)
				}
				head := fmt.Sprintf("  %s  %s%s", badge, styleHeaderMeta.Render(displayName), styleMuted.Render(ownerPart))
				depsTag := formatThreadDeps(th.Deps)
				if depsTag == "" {
					body = append(body, truncateANSI(head, innerW))
				} else if visWidth(head)+2+visWidth(depsTag) <= innerW {
					body = append(body, head+"  "+depStyle.Render(depsTag))
				} else {
					body = append(body, truncateANSI(head, innerW))
					for _, wl := range wrapLine(depsTag, maxInt(8, innerW-6)) {
						body = append(body, truncateANSI("      "+depStyle.Render(wl), innerW))
					}
				}
				if strings.TrimSpace(th.Summary) != "" {
					for _, wl := range wrapLine(strings.TrimSpace(th.Summary), maxInt(10, innerW-6)) {
						body = append(body, styleMuted.Render("      "+wl))
					}
				}
			}
		}
		if len(plan.Tasks) > 0 {
			body = append(body, "")
			body = append(body, styleSectionTitle.Render("📌 成员职责分工"))
			keys := make([]string, 0, len(plan.Tasks))
			for k := range plan.Tasks {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				prefix := "@" + k + ": "
				for i, wl := range wrapLine(plan.Tasks[k], maxInt(10, innerW-len(prefix)-2)) {
					if i == 0 {
						body = append(body, "  "+styleHeaderMeta.Render(prefix)+wl)
					} else {
						body = append(body, "  "+strings.Repeat(" ", len(prefix))+wl)
					}
				}
			}
		}
		body = append(body, "")
		body = append(body, styleDivider.Render(strings.Repeat("─", innerW)))
		for _, wl := range wrapLine("提示：按 Enter 手动编辑总目标与说明 │ 右侧 @coord 可调用 hive_plan_update 自动更新子线程与分工 │ 按 → 切至右栏后可用 ↑/↓ 滚动全文。", innerW) {
			body = append(body, styleMuted.Render(wl))
		}
	}

	bodyHeight := innerH - len(header)
	if bodyHeight < 1 {
		bodyHeight = 1
	}
	start := m.planScroll
	if start < 0 {
		start = 0
	}
	if len(body) > bodyHeight && start > len(body)-bodyHeight {
		start = len(body) - bodyHeight
	}
	if len(body) <= bodyHeight {
		start = 0
	}
	end := minInt(len(body), start+bodyHeight)
	visible := append(header, body[start:end]...)

	return m.renderSurface("[1] 全局计划详情 (PLAN · Enter 编辑)", focused, visible, width, height)
}
