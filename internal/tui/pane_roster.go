package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

func renderRosterBox(m *BoardModel, width, height int) string {
	innerW := m.surfaceInnerWidth(width)
	innerH := m.surfaceInnerHeight(height)

	var memberLines []string
	selectedStart, selectedEnd := 0, 0

	var abnormalCount, retiredCount int
	for _, mem := range m.status.Members {
		switch memberDisplayTier(mem) {
		case tierAbnormal:
			abnormalCount++
		case tierRetired:
			retiredCount++
		}
	}

	shownAbnormalHdr := false
	shownRetiredHdr := false
	for idx, mem := range m.status.Members {
		tier := memberDisplayTier(mem)
		if tier == tierAbnormal && !shownAbnormalHdr {
			shownAbnormalHdr = true
			if len(memberLines) > 0 {
				memberLines = append(memberLines, "")
			}
			memberLines = append(memberLines, styleWarn.Render(fmt.Sprintf("── ⚠ 异常角色 (%d) ──", abnormalCount)))
		}
		if tier == tierRetired && !shownRetiredHdr {
			shownRetiredHdr = true
			if len(memberLines) > 0 {
				memberLines = append(memberLines, "")
			}
			memberLines = append(memberLines, styleMuted.Render(fmt.Sprintf("── 📦 已退役 (%d) ──", retiredCount)))
		}

		startLine := len(memberLines)
		selected := idx == m.selectedMember
		prefix := "  "
		if selected {
			prefix = "▸ "
		}
		isRetired := tier == tierRetired
		isAbnormal := tier == tierAbnormal
		hasLiveTTY := !isRetired && (mem.LiveTerminals > 0 || strings.EqualFold(strings.TrimSpace(mem.State), "attached"))
		statusStyled, statusPlain := memberRowStatusDot(mem, hasLiveTTY, false, m.pulsePhase)
		brand := agentBrandGlyph(mem.Driver)
		lockMark := ""
		if !isRetired && memberHasAnyWriteLock(m.status, mem.Name) {
			lockMark = " 🔒"
		}
		ageTS := mem.LastHeartbeatAt
		if mem.CreatedAt > ageTS {
			ageTS = mem.CreatedAt
		}
		ageStr := formatCompactAge(ageTS, time.Now().Unix())

		if selected {
			leftPlain := fmt.Sprintf("%s%s %s @%s%s", prefix, statusPlain, brand, mem.Name, lockMark)
			memberLines = append(memberLines, renderHighlightRow(composeRowWithRightMeta(leftPlain, ageStr, innerW), innerW))
		} else if isRetired {
			leftStyled := styleMuted.Render(fmt.Sprintf("  %s %s @%s", statusPlain, brand, mem.Name))
			rightStyled := ""
			if ageStr != "" {
				rightStyled = styleMuted.Render(ageStr)
			}
			memberLines = append(memberLines, composeRowWithRightMeta(leftStyled, rightStyled, innerW))
		} else {
			nameRendered := styleHeaderMeta.Render("@" + mem.Name)
			if isAbnormal {
				nameRendered = styleWarn.Render("@" + mem.Name)
			}
			leftStyled := fmt.Sprintf("  %s %s %s%s",
				statusStyled,
				styleMuted.Render(brand),
				nameRendered,
				styleWarn.Render(lockMark),
			)
			rightStyled := ""
			if ageStr != "" {
				rightStyled = styleMuted.Render(ageStr)
			}
			memberLines = append(memberLines, composeRowWithRightMeta(leftStyled, rightStyled, innerW))
		}
		if isAbnormal && strings.TrimSpace(mem.StateReason) != "" {
			memberLines = append(memberLines, styleError.Render("      "+strings.TrimSpace(mem.StateReason)))
		}
		if !isRetired && strings.TrimSpace(mem.BranchName) != "" {
			memberLines = append(memberLines, styleMuted.Render("      ⎇ "+truncateANSI(strings.TrimSpace(mem.BranchName), maxInt(8, innerW-10))))
		}
		if selected {
			selectedStart = startLine
			selectedEnd = len(memberLines)
		}
	}

	// Fixed visual action row at the end of members list: "+ 添加角色..."
	addStart := len(memberLines)
	addSelected := m.isAddMemberSelected()
	addLabel := "+ 添加角色..."
	if addSelected {
		memberLines = append(memberLines, renderHighlightRow("▸ "+addLabel, innerW))
		selectedStart = addStart
		selectedEnd = len(memberLines)
	} else {
		memberLines = append(memberLines, styleOK.Render("  "+addLabel))
	}

	// Hint line when only @coord exists.
	if len(m.status.Members) == 1 && m.status.Members[0].Role == "coordinator" && innerH >= len(memberLines)+4 {
		memberLines = append(memberLines, "")
		memberLines = append(memberLines, styleMuted.Render("选中 @coord 按 Enter 分屏对话"))
	}

	// Multi-repo write leases summary when session tracks multiple sub-repos.
	if len(m.status.Leases) > 1 {
		memberLines = append(memberLines, "")
		memberLines = append(memberLines, styleMuted.Render(truncateANSI(fmt.Sprintf("── 🔒 子仓写锁 (%d) ──", len(m.status.Leases)), innerW)))
		memberLines = append(memberLines, formatMultiRepoLeaseRows(m.status, innerW)...)
	}

	// Plan section below members: now a first-class selectable item (index = len(Members)+1)!
	plan := m.parseCurrentPlan()
	planSelected := m.isPlanSelected()

	memberLines = append(memberLines, "")
	memberLines = append(memberLines, styleDivider.Render(strings.Repeat("─", innerW)))

	planStart := len(memberLines)
	if planSelected {
		memberLines = append(memberLines, renderHighlightRow("▸ 📋 全局计划 (PLAN)", innerW))
	} else {
		memberLines = append(memberLines, "  "+styleSectionTitle.Render("📋 全局计划 (PLAN)"))
	}
	if plan.GoalTitle != "" || len(plan.Threads) > 0 || len(plan.Tasks) > 0 {
		if plan.GoalTitle != "" {
			memberLines = append(memberLines, "  "+lipgloss.NewStyle().Bold(true).Render(plan.GoalTitle))
		}
		if plan.GoalLine != "" {
			memberLines = append(memberLines, styleMuted.Render("  "+plan.GoalLine))
		}
		hasDAG := planHasDAGDeps(plan.Threads)
		for _, th := range plan.Threads {
			icon := "○"
			switch strings.ToLower(th.Status) {
			case "done":
				icon = styleOK.Render("✓")
			case "in_progress", "working":
				icon = styleWarn.Render("●")
			case "blocked", "failed":
				icon = styleError.Render("✗")
			}
			label := th.Name
			if hasDAG && strings.TrimSpace(th.ID) != "" {
				label = fmt.Sprintf("[%s] %s", strings.TrimSpace(th.ID), th.Name)
			}
			if th.Owner != "" {
				label += " (@" + th.Owner + ")"
			}
			base := fmt.Sprintf("  %s %s", icon, label)
			depsTag := formatThreadDeps(th.Deps)
			if depsTag == "" {
				memberLines = append(memberLines, truncateANSI(base, innerW))
			} else if visWidth(base)+1+visWidth(depsTag) <= innerW {
				memberLines = append(memberLines, base+" "+styleMuted.Render(depsTag))
			} else {
				memberLines = append(memberLines, truncateANSI(base, innerW))
				for _, wl := range wrapLine(depsTag, maxInt(6, innerW-4)) {
					memberLines = append(memberLines, styleMuted.Render("    "+wl))
				}
			}
		}
		if len(plan.Tasks) > 0 {
			keys := make([]string, 0, len(plan.Tasks))
			for k := range plan.Tasks {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				memberLines = append(memberLines, styleMuted.Render("  · "+k+": "+plan.Tasks[k]))
			}
		}
	} else {
		memberLines = append(memberLines, styleMuted.Render("  (尚未设置 · 选中查看或按 Enter 编辑)"))
	}
	if planSelected {
		selectedStart = planStart
		selectedEnd = minInt(len(memberLines), planStart+2)
	}

	var allLines []string
	if selectedEnd > innerH {
		start := selectedEnd - innerH
		if start > selectedStart {
			start = selectedStart
		}
		allLines = append(allLines, memberLines[start:]...)
	} else {
		allLines = append(allLines, memberLines...)
	}

	_, activeTotal := activeMemberCounts(m.status.Members)
	title := fmt.Sprintf("团队角色 (%d)", activeTotal)
	if retiredCount > 0 {
		title = fmt.Sprintf("团队角色 (%d · %d已退役)", activeTotal, retiredCount)
	}
	return m.renderSurface(title, m.focusPane == focusLeft, allLines, width, height)
}
