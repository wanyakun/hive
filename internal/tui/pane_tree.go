package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/wanyakun/hive/internal/store"
)

// memberRowStatusDot maps member runtime state & live terminal attachment to the unified
// desktop 8-state visual semantics:
//   - Retired: muted dash "─"
//   - Blocked / NeedsHuman: orange question mark "?"
//   - Error / Failed: coral red solid dot "●"
//   - Working / Running: amber rotating spinner glyph "◐"/"◑"
//   - Done + Unread: emerald check "✓"
//   - Live TTY attached (local or shared host): green solid dot "●"
//   - Idle / Paused / Hibernated: muted hollow circle "○"
func memberRowStatusDot(mem store.Member, hasLiveTTY bool, hasUnread bool, pulse bool) (styled string, plain string) {
	if isRetiredMember(mem) {
		return styleMuted.Render("─"), "─"
	}
	st := strings.ToLower(strings.TrimSpace(mem.State))
	if isAbnormalMember(mem) {
		switch st {
		case "blocked", "needs_human":
			return lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#EA580C", Dark: "#FB923C"}).Render("?"), "?"
		default:
			return styleError.Render("●"), "●"
		}
	}
	switch st {
	case "working", "running":
		if pulse {
			return styleWarn.Render("◐"), "◐"
		}
		return styleWarn.Render("◑"), "◑"
	case "done":
		if hasUnread {
			return lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#059669", Dark: "#34D399"}).Render("✓"), "✓"
		}
		return styleMuted.Render("✓"), "✓"
	case "hibernated", "paused", "offline":
		return styleMuted.Render("○"), "○"
	default:
		if hasUnread && hasLiveTTY {
			return lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#059669", Dark: "#34D399"}).Render("✓"), "✓"
		}
		if hasLiveTTY {
			return styleOK.Render("●"), "●"
		}
		return styleMuted.Render("○"), "○"
	}
}

// agentBrandGlyph returns a crisp monochrome single-cell geometric glyph aligned with the
// desktop brand icons so terminal rows follow `[status] [logo] @name` without noisy driver text.
func agentBrandGlyph(driver string) string {
	d := strings.ToLower(strings.TrimSpace(driver))
	switch {
	case strings.Contains(d, "agy") || strings.Contains(d, "antigravity"):
		return "▲"
	case strings.Contains(d, "claude"):
		return "✻"
	case strings.Contains(d, "codex") || strings.Contains(d, "openai"):
		return "◈"
	case strings.Contains(d, "gemini"):
		return "✦"
	case strings.Contains(d, "cursor"):
		return "◩"
	case d == "shell" || d == "bash" || d == "zsh" || d == "sh":
		return ">"
	default:
		return "◆"
	}
}

func formatCompactAge(ts, now int64) string {
	// Guard against unset or placeholder timestamps prior to year 2000.
	if ts < 946684800 || now <= 0 {
		return ""
	}
	d := now - ts
	if d < 0 {
		d = 0
	}
	switch {
	case d < 60:
		return "<1m"
	case d < 3600:
		return fmt.Sprintf("%dm", d/60)
	case d < 86400:
		return fmt.Sprintf("%dh", d/3600)
	default:
		return fmt.Sprintf("%dd", d/86400)
	}
}

func composeRowWithRightMeta(left, right string, innerW int) string {
	if right == "" {
		return left
	}
	leftW := lipgloss.Width(left)
	rightW := lipgloss.Width(right)
	if leftW+2+rightW > innerW {
		return left
	}
	return left + strings.Repeat(" ", innerW-leftW-rightW) + right
}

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
			if n.multiLeaseTag != "" {
				lockTag = truncateANSI(n.multiLeaseTag, maxInt(10, innerW/2))
			} else if n.leaseOwner != "" {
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
			subIndent := "        "
			if n.groupKind != "" {
				indent = "      "
				subIndent = "          "
			}
			hasLiveTTY := !isRetired && (mem.LiveTerminals > 0 || n.hasSharedTTY || strings.EqualFold(strings.TrimSpace(mem.State), "attached"))
			statusStyled, statusPlain := memberRowStatusDot(*mem, hasLiveTTY, n.unreadCount > 0, m.pulsePhase)
			brand := agentBrandGlyph(mem.Driver)

			lockMark := ""
			if !isRetired && (n.hasWriteLock || n.leaseOwner == mem.Name) {
				lockMark = " 🔒"
			}
			unreadMark := ""
			if !isRetired && n.unreadCount > 0 {
				unreadMark = " •"
			}
			ageTS := mem.LastHeartbeatAt
			if mem.CreatedAt > ageTS {
				ageTS = mem.CreatedAt
			}
			ageStr := formatCompactAge(ageTS, time.Now().Unix())

			if selected {
				leftPlain := fmt.Sprintf("▎%s%s %s @%s%s%s",
					indent, statusPlain, brand, mem.Name, lockMark, unreadMark)
				rowPlain := composeRowWithRightMeta(leftPlain, ageStr, innerW)
				allLines = append(allLines, renderHighlightRow(rowPlain, innerW))
			} else if isRetired {
				leftStyled := styleMuted.Render(fmt.Sprintf(" %s%s %s @%s", indent, statusPlain, brand, mem.Name))
				rightStyled := ""
				if ageStr != "" {
					rightStyled = styleMuted.Render(ageStr)
				}
				allLines = append(allLines, composeRowWithRightMeta(leftStyled, rightStyled, innerW))
			} else {
				unreadStyled := ""
				if unreadMark != "" {
					unreadStyled = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ThemeByID(m.themeID).Unread)).Render(unreadMark)
				}
				nameRendered := styleHeaderMeta.Render("@" + mem.Name)
				if isAbnormal {
					nameRendered = styleWarn.Render("@" + mem.Name)
				}
				leftStyled := fmt.Sprintf(" %s%s %s %s%s%s",
					indent,
					statusStyled,
					styleMuted.Render(brand),
					nameRendered,
					styleWarn.Render(lockMark),
					unreadStyled)
				rightStyled := ""
				if ageStr != "" {
					rightStyled = styleMuted.Render(ageStr)
				}
				allLines = append(allLines, composeRowWithRightMeta(leftStyled, rightStyled, innerW))
			}

			// Secondary line only when abnormal reason or explicit branch exists (aligned with desktop:
			// no redundant driver/model line beneath the brand logo).
			abnormalReason := ""
			if isAbnormal {
				if r := strings.TrimSpace(mem.StateReason); r != "" {
					abnormalReason = r
				}
			}
			branchBadge := ""
			if !isRetired {
				if b := strings.TrimSpace(mem.BranchName); b != "" {
					branchBadge = "⎇ " + truncateANSI(b, maxInt(8, innerW-len(subIndent)-4))
				}
			}
			if abnormalReason != "" && branchBadge != "" {
				allLines = append(allLines, styleError.Render(subIndent+truncateANSI(abnormalReason, maxInt(8, innerW-len(subIndent)-len(branchBadge)-2)))+" "+styleMuted.Render(branchBadge))
			} else if abnormalReason != "" {
				allLines = append(allLines, styleError.Render(subIndent+abnormalReason))
			} else if branchBadge != "" {
				allLines = append(allLines, styleMuted.Render(subIndent+branchBadge))
			}

		case nodeStandaloneAgent:
			brand := agentBrandGlyph(n.sharedDriver)
			ageStr := formatCompactAge(n.sharedUpdatedAt, time.Now().Unix())
			if selected {
				leftPlain := fmt.Sprintf("▎    ● %s %s", brand, n.sharedTitle)
				allLines = append(allLines, renderHighlightRow(composeRowWithRightMeta(leftPlain, ageStr, innerW), innerW))
			} else {
				leftStyled := fmt.Sprintf("     %s %s %s",
					styleOK.Render("●"),
					styleMuted.Render(brand),
					styleHeaderMeta.Render(n.sharedTitle),
				)
				rightStyled := ""
				if ageStr != "" {
					rightStyled = styleMuted.Render(ageStr)
				}
				allLines = append(allLines, composeRowWithRightMeta(leftStyled, rightStyled, innerW))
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
