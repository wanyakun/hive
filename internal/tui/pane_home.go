package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/wanyakun/hive/internal/store"
)

func (m *BoardModel) renderHomeView(width, height int) string {
	headerLines := m.renderHomeHeaderLines(width)
	footerLines := m.renderBottomBarLines(width, true)
	bodyH := height - len(headerLines) - len(footerLines)
	if bodyH < 5 {
		bodyH = 5
	}

	var bodyStr string
	if width >= fixedHomeListWidth+1+minHomeDetailWidth {
		leftW := fixedHomeListWidth
		rightW := width - leftW - 1
		leftBox := m.renderHomeListBox(leftW, bodyH)
		rightBox := m.renderHomeDetailBox(rightW, bodyH)
		bodyStr = joinColumnsExact(leftBox, rightBox, leftW, rightW, 1, bodyH)
	} else {
		topH := maxInt(6, bodyH*52/100)
		if topH > bodyH-5 {
			topH = maxInt(4, bodyH/2)
		}
		botH := bodyH - topH
		topBox := m.renderHomeListBox(width, topH)
		botBox := m.renderHomeDetailBox(width, botH)
		bodyStr = topBox + "\n" + botBox
	}

	var frame []string
	frame = append(frame, headerLines...)
	frame = append(frame, strings.Split(bodyStr, "\n")...)
	frame = append(frame, footerLines...)
	return clampFrame(strings.Join(frame, "\n"), width, height)
}

func (m *BoardModel) renderHomeHeaderLines(width int) []string {
	scope := "当前仓库"
	if m.showAllRepos {
		scope = "全部仓库"
	}
	repoName := filepath.Base(m.effectiveRepoRoot())
	if repoName == "" || repoName == "." || repoName == "/" {
		repoName = "(当前目录)"
	}
	activeCnt := 0
	for _, s := range m.sessions {
		if s.Status == "active" {
			activeCnt++
		}
	}

	line1 := fmt.Sprintf("%s %s  %s  %s",
		styleBrand.Render("HIVE"),
		styleHeaderMeta.Render(repoName),
		styleTabActive.Render(scope),
		styleMuted.Render(fmt.Sprintf("● %d 活跃 / 共 %d", activeCnt, len(m.sessions))),
	)

	var line2 string
	if m.notice != "" {
		if m.noticeIsErr {
			line2 = styleError.Render("✗ " + m.notice)
		} else {
			line2 = styleOK.Render("✓ " + m.notice)
		}
	} else {
		line2 = styleMuted.Render("Session 管理大厅：↑/↓ 选择会话或新建，Enter 进入，c 右侧分屏聊 @coord，d 删除")
	}

	return []string{
		padRightANSI(line1, width),
		padRightANSI(line2, width),
	}
}

func (m *BoardModel) renderHomeListBox(width, height int) string {
	innerW := maxInt(10, width-4)
	innerH := maxInt(1, height-2)

	totalItems := len(m.sessions) + 1 // 0..N-1 sessions + N "+ 新建 Hive Session..."
	type renderedItem struct {
		lines []string
	}
	items := make([]renderedItem, 0, totalItems)

	for i, s := range m.sessions {
		selected := i == m.homeIdx
		dot := "●"
		if s.Status != "active" {
			dot = "○"
		}
		lockStr := ""
		if s.LockOwner != "" {
			lockStr = " 🔒@" + s.LockOwner
		}
		phaseTag := ""
		if s.Phase != "" {
			phaseTag = " [" + s.Phase + "]"
		}
		prefix := "  "
		if selected {
			prefix = "▸ "
		}
		row1Plain := fmt.Sprintf("%s%s %s%s%s", prefix, dot, s.Name, phaseTag, lockStr)
		var row1 string
		if selected {
			row1 = renderHighlightRow(row1Plain, innerW)
		} else {
			styledDot := styleOK.Render("●")
			if s.Status != "active" {
				styledDot = styleMuted.Render("○")
			}
			row1 = fmt.Sprintf("  %s %s%s%s",
				styledDot,
				styleHeaderMeta.Render(s.Name),
				styleMuted.Render(phaseTag),
				styleWarn.Render(lockStr),
			)
		}

		repoPart := ""
		if m.showAllRepos && s.RepoRoot != "" {
			repoPart = " · " + filepath.Base(s.RepoRoot)
		}
		row2 := styleMuted.Render(fmt.Sprintf("    %s · %d角色 · #%d帖 · %s%s",
			s.ID, s.MemberCount, s.LatestSeq,
			time.Unix(s.UpdatedAt, 0).Format("01-02 15:04"), repoPart))
		items = append(items, renderedItem{lines: []string{row1, row2}})
	}

	// Final fixed item: "+ 新建 Hive Session..."
	createSelected := m.homeIdx == len(m.sessions)
	createLabel := "  + 新建 Hive Session..."
	if len(m.sessions) == 0 {
		createLabel = "  + 新建第一个 Hive Session..."
	}
	var createRow string
	if createSelected {
		createRow = renderHighlightRow("▸ "+strings.TrimSpace(createLabel), innerW)
	} else {
		createRow = styleOK.Render(createLabel)
	}
	items = append(items, renderedItem{lines: []string{createRow}})

	// Compute scroll window keeping m.homeIdx visible.
	startIdx := 0
	if len(items) > 1 {
		used := 0
		for i := m.homeIdx; i >= 0; i-- {
			h := len(items[i].lines)
			if i == len(m.sessions) && len(m.sessions) > 0 {
				h++ // blank separator before "+ 新建"
			}
			if used+h > innerH && i < m.homeIdx {
				startIdx = i + 1
				break
			}
			used += h
		}
	}

	var lines []string
	if len(m.sessions) == 0 {
		if m.showAllRepos {
			lines = append(lines, styleMuted.Render("本机目前没有任何 Hive Session。"))
		} else {
			lines = append(lines, styleMuted.Render("当前仓库暂无 Hive Session（按 a 可查看全部仓库）。"))
		}
		lines = append(lines, "")
	}
	for i := startIdx; i < len(items); i++ {
		if i == len(m.sessions) && len(m.sessions) > 0 && len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, items[i].lines...)
		if len(lines) >= innerH {
			break
		}
	}

	title := fmt.Sprintf("Sessions 会话列表 (%d)", len(m.sessions))
	return renderPanelBox(title, true, lines, width, height)
}

func (m *BoardModel) renderHomeDetailBox(width, height int) string {
	innerW := maxInt(10, width-4)
	var lines []string

	s := m.selectedHomeSession()
	if s == nil {
		lines = append(lines, styleSectionTitle.Render("新建隔离 Hive Session"))
		lines = append(lines, "")
		lines = append(lines, "按 "+styleFooterKey.Render("Enter")+" 打开新建卡片，立即创建新会话：")
		lines = append(lines, styleMuted.Render("• 每个 Session 拥有完全隔离的留言板、成员名册与 Git Worktree"))
		lines = append(lines, styleMuted.Render("• 默认仅初始化 @coord 一名总协调官，其余角色按需自动或手动添加"))
		lines = append(lines, styleMuted.Render("• 原生 agy / codex 对话在右侧分屏运行，⌘[ / ⌘] 秒切永不退出"))
		lines = append(lines, "")
		lines = append(lines, styleMuted.Render("当前目标仓库: "+m.effectiveRepoRoot()))
		return renderPanelBox("会话概览与操作", false, lines, width, height)
	}

	statusStr := styleOK.Render("● 活跃 (active)")
	if s.Status != "active" {
		statusStr = styleMuted.Render("○ 已归档 (archived)")
	}
	mainTreeStr := "独立隔离（未占用主树）"
	if s.UsesMainTree {
		mainTreeStr = "占用主工作树"
	}

	lines = append(lines, fmt.Sprintf("名称:   %s", lipgloss.NewStyle().Bold(true).Render(s.Name)))
	lines = append(lines, fmt.Sprintf("ID:     %s", styleMuted.Render(s.ID)))
	lines = append(lines, fmt.Sprintf("状态:   %s  │  阶段: %s", statusStr, emptyOrDash(s.Phase)))
	lines = append(lines, fmt.Sprintf("团队:   %d 成员（%d 运行中） │  留言板: #%d", s.MemberCount, s.WorkingCount, s.LatestSeq))
	lines = append(lines, fmt.Sprintf("写锁:   @%s  │  工作树: %s", emptyOrDash(s.LockOwner), mainTreeStr))
	lines = append(lines, fmt.Sprintf("仓库:   %s", truncateANSI(s.RepoRoot, maxInt(12, innerW-8))))
	lines = append(lines, fmt.Sprintf("更新:   %s", time.Unix(s.UpdatedAt, 0).Format("2006-01-02 15:04:05")))

	lines = append(lines, "")
	lines = append(lines, styleSectionTitle.Render("快捷操作"))
	lines = append(lines, "  "+styleFooterKey.Render("[Enter]")+"  进入该 Session 协作看板")
	lines = append(lines, "  "+styleFooterKey.Render("[c]")+"      进入并在右侧分屏打开原生 @coord")
	lines = append(lines, "  "+styleFooterKey.Render("[d]")+"      删除该 Session 及隔离工作树")
	lines = append(lines, "  "+styleFooterKey.Render("[A]")+"      归档该 Session（释放主树并导出 BOARD.md）")

	return renderPanelBox("会话概览与操作", false, lines, width, height)
}

func (m *BoardModel) renderBottomBarLines(width int, isHome bool) []string {
	// 1. Inline confirmation bar for delete Session / remove Worker.
	if m.confirmDel != nil {
		var prompt string
		if m.confirmDel.kind == "session" {
			prompt = fmt.Sprintf("⚠ 确认删除 Session %s (%s) 及隔离 Worktree？  [y]安全删除  [f]强制删除  [Esc]取消",
				m.confirmDel.name, m.confirmDel.id)
		} else {
			prompt = fmt.Sprintf("⚠ 确认移除成员 @%s 及隔离 Worktree？  [y]安全移除  [f]强制移除  [Esc]取消",
				m.confirmDel.name)
		}
		return []string{padRightANSI(styleWarn.Render(prompt), width)}
	}

	// 2. Inline `hive>` command bar.
	if m.cmdBarActive {
		hint := "Enter 执行 | Esc 取消 | /home /coord /tab /zoom /close /add <名> /lock <名> /rm /quit"
		if isHome {
			hint = "Enter 执行 | Esc 取消 | /new [名] [agy|codex] | /open <名> | /rm [名] [-f] | /all | /quit"
		}
		line1 := styleBrand.Render("hive>") + " " + renderSafeTextInput(m.cmdInput)
		line2 := styleMuted.Render(hint)
		return []string{
			padRightANSI(line1, width),
			padRightANSI(line2, width),
		}
	}

	// 3. Concise, adaptive shortcut bar (every key ANSI-safely fits even in 52-col narrow splits).
	var keys []struct{ k, d string }
	sep := "  "
	if isHome {
		switch {
		case width < 78:
			sep = " "
			keys = []struct{ k, d string }{
				{"↑↓", "选"},
				{"Enter", "进/建"},
				{"c", "@coord"},
				{"d", "删"},
				{"a", "全仓"},
				{"q", "退出"},
			}
		case width < 96:
			sep = " "
			keys = []struct{ k, d string }{
				{"↑/↓", "选"},
				{"Enter", "进入/建"},
				{"c", "分屏@coord"},
				{"n", "新建"},
				{"d", "删除"},
				{"a", "全仓"},
				{"/", "命令"},
				{"q", "退出"},
			}
		default:
			keys = []struct{ k, d string }{
				{"↑/↓", "选择"},
				{"Enter", "三列工作台"},
				{"D", "桌面端"},
				{"n", "新建"},
				{"d", "删除"},
				{"a", "全仓库"},
				{"/", "命令"},
				{"q", "退出"},
			}
		}
	} else {
		switch {
		case width < 78:
			sep = " "
			keys = []struct{ k, d string }{
				{"←→", "栏"},
				{"Enter", "菜单"},
				{"o", "开"},
				{"z", "隐"},
				{"Tab", "板"},
				{"Esc", "回大厅"},
			}
		case width < 116:
			sep = " "
			keys = []struct{ k, d string }{
				{"←→", "栏"},
				{"Enter", "菜单"},
				{"o", "打开"},
				{"z", "隐分屏"},
				{"c", "@coord"},
				{"Tab", "流/板"},
				{"/", "命令"},
				{"Esc", "回大厅"},
			}
		default:
			keys = []struct{ k, d string }{
				{"←/→", "切栏"},
				{"Enter", "操作菜单"},
				{"o", "打开角色"},
				{"t", "新Tab"},
				{"z", "隐藏/展开分屏"},
				{"w", "关分屏"},
				{"c", "@coord"},
				{"Tab", "流/板"},
				{"Esc", "回大厅"},
			}
		}
	}

	var parts []string
	for _, item := range keys {
		parts = append(parts, styleFooterKey.Render("["+item.k+"]")+item.d)
	}
	return []string{padRightANSI(strings.Join(parts, sep), width)}
}

func (m *BoardModel) selectedHomeSession() *store.Session {
	if m.homeIdx < 0 || m.homeIdx >= len(m.sessions) {
		return nil
	}
	return &m.sessions[m.homeIdx]
}

func (m *BoardModel) isHomeCreateSelected() bool {
	return m.homeIdx == len(m.sessions)
}
