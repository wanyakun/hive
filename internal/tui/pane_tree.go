package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

func breathingDot(state string, pulse bool) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "working":
		if pulse {
			return styleOK.Render("◉")
		}
		return styleOK.Render("●")
	case "waiting":
		return styleMuted.Render("○")
	case "hibernated", "paused":
		return styleWarn.Render("⏸")
	case "attached":
		return lipgloss.NewStyle().Foreground(colorAccent).Render("⚡")
	case "blocked", "needs_human":
		return styleWarn.Render("▲")
	case "failed", "error":
		return styleError.Render("✗")
	case "killed", "retired":
		return styleMuted.Render("⊘")
	default:
		return styleMuted.Render("·")
	}
}

func breathingDotPlain(state string, pulse bool) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "working":
		if pulse {
			return "◉"
		}
		return "●"
	case "waiting":
		return "○"
	case "hibernated", "paused":
		return "⏸"
	case "attached":
		return "⚡"
	case "blocked", "needs_human":
		return "▲"
	case "failed", "error":
		return "✗"
	case "killed", "retired":
		return "⊘"
	default:
		return "·"
	}
}

func renderWorkspaceTreeBox(m *BoardModel, width, height int) string {
	innerW := m.surfaceInnerWidth(width)
	innerH := m.surfaceInnerHeight(height)
	focused := m.focusPane == focusLeft || m.isCockpitLeft()

	nodes := m.workspaceTreeNodes()
	if len(nodes) == 0 {
		m.treeVisibleRowNode = nil
		return m.renderSurface("项目与会话工作台", focused, []string{styleMuted.Render("暂无项目目录，按 + 或点击右上 [+] 添加")}, width, height)
	}

	var allLines []string
	var allRowNode []int
	selStart, selEnd := 0, 0

	for idx, n := range nodes {
		startLine := len(allLines)
		selected := idx == m.treeIdx

		switch n.kind {
		case nodeProject:
			arrow := "▸"
			if n.expanded {
				arrow = "▾"
			}
			wtTag := ""
			if n.isLinkedWorktree {
				wtTag = " [WT]"
			}
			countBadge := fmt.Sprintf("(%d)", n.sessionCount)
			if n.activeCount > 0 {
				countBadge = fmt.Sprintf("(%d活/%d)", n.activeCount, n.sessionCount)
			}
			if selected {
				plain := fmt.Sprintf("▎ %s 📁 %s%s %s", arrow, n.projectName, wtTag, countBadge)
				allLines = append(allLines, renderHighlightRow(plain, innerW))
			} else {
				wtStyled := ""
				if wtTag != "" {
					wtStyled = " " + styleOK.Render("[WT]")
				}
				allLines = append(allLines, fmt.Sprintf("  %s %s%s %s",
					styleMuted.Render(arrow),
					styleSectionTitle.Render("📁 "+n.projectName),
					wtStyled,
					styleMuted.Render(countBadge),
				))
			}

		case nodeSession:
			arrow := "▸"
			if n.expanded {
				arrow = "▾"
			}
			s := n.session
			dot := "○"
			dotStyled := styleMuted.Render("○")
			if s != nil && s.Status == "active" {
				dot = "●"
				dotStyled = styleOK.Render("●")
				if s.WorkingCount > 0 && m.pulsePhase {
					dot = "◉"
					dotStyled = styleWarn.Render("◉")
				}
			}
			isActiveSess := n.sessionID == m.sessionID
			lockTag := ""
			if n.leaseOwner != "" {
				lockTag = " 🔒@" + n.leaseOwner
			}
			unreadTag := ""
			if n.unreadCount > 0 {
				unreadTag = fmt.Sprintf(" •%d", n.unreadCount)
			}
			phaseTag := ""
			if s != nil && s.Phase != "" {
				phaseTag = " [" + truncateANSI(s.Phase, 12) + "]"
			}
			nameStr := n.sessionID
			if s != nil && s.Name != "" {
				nameStr = s.Name
			}
			if selected {
				plain := fmt.Sprintf("▎  %s %s %s%s%s%s", arrow, dot, nameStr, phaseTag, lockTag, unreadTag)
				allLines = append(allLines, renderHighlightRow(plain, innerW))
			} else {
				nameStyled := styleHeaderMeta.Render(nameStr)
				if isActiveSess {
					nameStyled = lipgloss.NewStyle().Bold(true).Foreground(colorPrimary).Render(nameStr)
				}
				unreadStyled := ""
				if unreadTag != "" {
					unreadStyled = lipgloss.NewStyle().Foreground(lipgloss.Color(ThemeByID(m.themeID).Unread)).Render(unreadTag)
				}
				allLines = append(allLines, fmt.Sprintf("   %s %s %s%s%s%s",
					styleMuted.Render(arrow), dotStyled, nameStyled,
					styleMuted.Render(phaseTag), styleWarn.Render(lockTag), unreadStyled))
			}

		case nodeMemberGroup:
			arrow := "▸"
			if n.expanded {
				arrow = "▾"
			}
			var label string
			var styledLabel string
			if n.groupKind == "abnormal" {
				label = fmt.Sprintf("%s ⚠ 异常角色 (%d)", arrow, n.memberCount)
				styledLabel = styleWarn.Render(label)
			} else {
				label = fmt.Sprintf("%s 📦 已退役 (%d)", arrow, n.memberCount)
				styledLabel = styleMuted.Render(label)
			}
			if selected {
				allLines = append(allLines, renderHighlightRow("▎    "+label, innerW))
			} else {
				allLines = append(allLines, "     "+styledLabel)
			}

		case nodeMember:
			mem := n.member
			if mem == nil {
				continue
			}
			isRetired := isRetiredMember(*mem)
			isAbnormal := isAbnormalMember(*mem)
			indent := "    "
			subIndent := "       "
			if n.groupKind != "" {
				indent = "      "
				subIndent = "         "
			}
			lockMark := ""
			if !isRetired && n.leaseOwner == mem.Name {
				lockMark = " 🔒"
			}
			ttyMark := ""
			if !isRetired && mem.LiveTerminals > 0 {
				ttyMark = " [TTY]"
			} else if !isRetired && m.isMemberPaneSlept(n.sessionID, mem.Name) {
				ttyMark = " 💤"
			}
			unreadMark := ""
			if !isRetired && n.unreadCount > 0 {
				unreadMark = " •"
			}
			roleTag := ""
			if mem.Role == "coordinator" {
				roleTag = "·协调"
			} else if isRetired {
				roleTag = "·已退役"
			}
			branchTag := ""
			if strings.TrimSpace(mem.BranchName) != "" {
				branchTag = " ⎇" + truncateANSI(mem.BranchName, 14)
			}
			drvTag := mem.Driver
			if mem.Model != "" {
				drvTag += "/" + truncateANSI(mem.Model, 10)
			}

			if selected {
				plain1 := fmt.Sprintf("▎%s%s @%s%s%s%s%s",
					indent, breathingDotPlain(mem.State, m.pulsePhase), mem.Name, roleTag, lockMark, ttyMark, unreadMark)
				allLines = append(allLines, renderHighlightRow(plain1, innerW))
			} else if isRetired {
				allLines = append(allLines, styleMuted.Render(fmt.Sprintf(" %s⊘ @%s%s", indent, mem.Name, roleTag)))
			} else {
				ttyStyled := ""
				if ttyMark == " [TTY]" {
					ttyStyled = " " + styleOK.Render("[TTY]")
				} else if ttyMark != "" {
					ttyStyled = styleMuted.Render(ttyMark)
				}
				unreadStyled := ""
				if unreadMark != "" {
					unreadStyled = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ThemeByID(m.themeID).Unread)).Render(unreadMark)
				}
				nameRendered := styleHeaderMeta.Render("@" + mem.Name)
				if isAbnormal {
					nameRendered = styleWarn.Render("@" + mem.Name)
				}
				allLines = append(allLines, fmt.Sprintf(" %s%s %s%s%s%s%s",
					indent,
					breathingDot(mem.State, m.pulsePhase),
					nameRendered,
					styleMuted.Render(roleTag),
					styleWarn.Render(lockMark),
					ttyStyled,
					unreadStyled))
			}
			// Second compact metadata line: branch + driver/model (or state reason)
			subMeta := drvTag + branchTag
			if mem.StateReason != "" {
				subMeta = mem.StateReason
			}
			if isAbnormal && mem.StateReason != "" {
				allLines = append(allLines, styleError.Render(subIndent+subMeta))
			} else {
				allLines = append(allLines, styleMuted.Render(subIndent+subMeta))
			}

		case nodeAddMember:
			if selected {
				allLines = append(allLines, renderHighlightRow("▎    + 添加角色...", innerW))
			} else {
				allLines = append(allLines, styleOK.Render("     + 添加角色..."))
			}

		case nodePlan:
			goalSnippet := ""
			if strings.TrimSpace(n.planGoal) != "" {
				goalSnippet = " · " + truncateANSI(n.planGoal, maxInt(8, innerW-18))
			}
			if selected {
				allLines = append(allLines, renderHighlightRow("▎    📋 全局计划 (PLAN)"+goalSnippet, innerW))
			} else {
				allLines = append(allLines, "     "+styleSectionTitle.Render("📋 全局计划 (PLAN)")+styleMuted.Render(goalSnippet))
			}

		case nodeNewSession:
			if selected {
				allLines = append(allLines, renderHighlightRow("▎  + 新建 Session (n)", innerW))
			} else {
				allLines = append(allLines, styleOK.Render("   + 新建 Session"))
			}
		}

		for len(allRowNode) < len(allLines) {
			allRowNode = append(allRowNode, idx)
		}
		if selected {
			selStart = startLine
			selEnd = len(allLines)
		}
	}

	// Keep selected node smoothly inside viewport.
	visible := allLines
	visibleRowNode := allRowNode
	if len(allLines) > innerH {
		start := 0
		if selEnd > innerH {
			start = selEnd - innerH
			if start > selStart {
				start = selStart
			}
		}
		if start+innerH > len(allLines) {
			start = maxInt(0, len(allLines)-innerH)
		}
		end := minInt(len(allLines), start+innerH)
		visible = allLines[start:end]
		visibleRowNode = allRowNode[start:end]
	}
	m.treeVisibleRowNode = visibleRowNode

	title := fmt.Sprintf("工作区导航 (%d 会话)", len(m.sessions))
	return m.renderSurface(title, focused, visible, width, height)
}
