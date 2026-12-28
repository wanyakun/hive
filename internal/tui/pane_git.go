package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// renderPinnedGitCardLines renders the compact, permanently visible Real Git Workspace Card
// at the top of the right inspector, faithfully reflecting linked worktrees without pointing back to main repo.
func renderPinnedGitCardLines(m *BoardModel, width int) []string {
	ctx := m.gitCtx
	targetLabel := "工作区"
	if mem := m.currentMember(); mem != nil {
		targetLabel = "@" + mem.Name
	} else if node := m.selectedTreeNode(); node != nil && node.projectName != "" {
		targetLabel = node.projectName
	}

	folder := ctx.FolderName
	if folder == "" {
		folder = "(未检测)"
	}

	var line1, line2 string
	if !ctx.IsGit {
		line1 = fmt.Sprintf("%s %s  %s",
			styleSectionTitle.Render(targetLabel),
			styleHeaderMeta.Render("📁 "+folder),
			styleMuted.Render("[普通目录·非Git]"))
		line2 = styleMuted.Render("路径: " + truncateANSI(emptyOrDash(ctx.WorkDir), maxInt(10, width-6)))
	} else {
		wtBadge := styleMuted.Render("[主工作树]")
		if ctx.IsLinkedWorktree {
			wtBadge = styleOK.Render("[linked-worktree]")
		}
		branchBadge := lipgloss.NewStyle().Bold(true).Foreground(colorPrimary).Render("⎇ " + emptyOrDash(ctx.Branch))
		statBadge := styleOK.Render("✓洁净")
		if ctx.StagedCount+ctx.ModifiedCount+ctx.UntrackedCount > 0 {
			statBadge = fmt.Sprintf("%s %s %s",
				styleOK.Render(fmt.Sprintf("+%d", ctx.StagedCount)),
				styleWarn.Render(fmt.Sprintf("~%d", ctx.ModifiedCount)),
				styleMuted.Render(fmt.Sprintf("?%d", ctx.UntrackedCount)),
			)
		}
		line1 = fmt.Sprintf("%s %s %s %s",
			styleSectionTitle.Render(targetLabel),
			styleHeaderMeta.Render(folder),
			branchBadge,
			wtBadge)
		shaPart := ""
		if ctx.HeadSHA != "" {
			shaPart = styleFooterKey.Render(ctx.HeadSHA) + " "
		}
		line2 = fmt.Sprintf("%s%s  %s",
			shaPart,
			statBadge,
			styleMuted.Render(truncateANSI(ctx.HeadSubject, maxInt(8, width-24))))
	}
	return []string{
		padRightANSI(line1, width),
		padRightANSI(line2, width),
	}
}

func renderGitBox(m *BoardModel, width, height int) string {
	innerW := m.surfaceInnerWidth(width)
	innerH := m.surfaceInnerHeight(height)
	focused := m.focusPane == focusRight || m.isCockpitRight()

	ctx := m.gitCtx
	targetLabel := "当前目录"
	if mem := m.currentMember(); mem != nil {
		targetLabel = "@" + mem.Name
	}

	var header []string
	folder := ctx.FolderName
	if folder == "" {
		folder = "(未检测)"
	}
	if !ctx.IsGit {
		header = append(header, fmt.Sprintf("目录: %s  │  %s",
			styleHeaderMeta.Render(folder),
			styleMuted.Render("普通文件夹（非 Git 仓库，零强制 Worktree）")))
	} else {
		wtBadge := styleMuted.Render("[主工作树]")
		if ctx.IsLinkedWorktree {
			wtBadge = styleOK.Render("[linked-worktree]")
		}
		if innerW < 58 {
			header = append(header, fmt.Sprintf("目录: %s", styleHeaderMeta.Render(folder)))
			header = append(header, fmt.Sprintf("%s %s",
				lipgloss.NewStyle().Bold(true).Foreground(colorPrimary).Render("⎇ "+emptyOrDash(ctx.Branch)),
				wtBadge))
		} else {
			header = append(header, fmt.Sprintf("目录: %s  │  分支: %s %s",
				styleHeaderMeta.Render(folder),
				lipgloss.NewStyle().Bold(true).Foreground(colorPrimary).Render("⎇ "+emptyOrDash(ctx.Branch)),
				wtBadge))
		}
	}
	if ctx.WorkDir != "" {
		header = append(header, styleMuted.Render("路径: "+truncateANSI(ctx.WorkDir, maxInt(12, innerW-6))))
	}
	header = append(header, styleDivider.Render(strings.Repeat("─", innerW)))

	var body []string
	selFileLine := -1
	if !ctx.IsGit {
		body = append(body, styleMuted.Render("当前选中的 "+targetLabel+" 工作目录不是 Git 仓库。"))
		body = append(body, "")
		body = append(body, styleMuted.Render("Hive 不强制要求目录必须是 Git 仓库，也不会强建 Worktree；你可以直接在此目录协作。"))
	} else {
		if ctx.HeadSHA != "" {
			body = append(body, fmt.Sprintf("最近提交: %s %s",
				styleFooterKey.Render(ctx.HeadSHA),
				truncateANSI(ctx.HeadSubject, maxInt(10, innerW-12-len(ctx.HeadSHA)))))
		}
		if ctx.IsLinkedWorktree && ctx.CommonRepoRoot != "" {
			body = append(body, styleMuted.Render("共享对象库主仓: "+ctx.CommonRepoRoot+"（忠实显示本 Worktree 分支）"))
		}
		body = append(body, fmt.Sprintf("工作区变更: 暂存 %d  │  已修改 %d  │  未跟踪 %d",
			ctx.StagedCount, ctx.ModifiedCount, ctx.UntrackedCount))
		body = append(body, "")

		if len(ctx.ChangedFiles) == 0 {
			body = append(body, styleOK.Render("✓ 工作区洁净（无未提交变更）"))
		} else {
			if m.gitFileIdx >= len(ctx.ChangedFiles) {
				m.gitFileIdx = len(ctx.ChangedFiles) - 1
			}
			if m.gitFileIdx < 0 {
				m.gitFileIdx = 0
			}
			body = append(body, styleSectionTitle.Render(fmt.Sprintf("变更文件 (%d · Enter 中列看Diff · v 看源码)", len(ctx.ChangedFiles))))
			for i, f := range ctx.ChangedFiles {
				if i == m.gitFileIdx {
					selFileLine = len(body)
					body = append(body, renderHighlightRow(fmt.Sprintf("▸ %s %s", f.Code, f.Path), innerW))
					continue
				}
				codeStyle := styleWarn
				if strings.TrimSpace(f.Code) == "??" {
					codeStyle = styleMuted
				} else if len(f.Code) > 0 && f.Code[0] != ' ' {
					codeStyle = styleOK
				}
				body = append(body, fmt.Sprintf("  %s %s", codeStyle.Render(f.Code), f.Path))
			}
		}

		if strings.TrimSpace(ctx.DiffText) != "" {
			body = append(body, "")
			body = append(body, styleSectionTitle.Render("快速 Diff 摘要"))
			for _, dl := range strings.Split(ctx.DiffText, "\n") {
				switch {
				case strings.HasPrefix(dl, "+") && !strings.HasPrefix(dl, "+++"):
					body = append(body, styleDiffAdd.Render(dl))
				case strings.HasPrefix(dl, "-") && !strings.HasPrefix(dl, "---"):
					body = append(body, styleDiffDel.Render(dl))
				case strings.HasPrefix(dl, "@@"):
					body = append(body, styleDiffHunk.Render(dl))
				default:
					body = append(body, styleMuted.Render(dl))
				}
			}
		}
	}

	bodyHeight := innerH - len(header)
	if bodyHeight < 1 {
		bodyHeight = 1
	}
	start := m.gitScroll
	if selFileLine >= 0 && len(ctx.ChangedFiles) > 0 {
		if selFileLine < start {
			start = selFileLine
		} else if selFileLine >= start+bodyHeight {
			start = selFileLine - bodyHeight + 1
		}
	}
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

	title := fmt.Sprintf("[3] Git 工作区 · %s", targetLabel)
	return m.renderSurface(title, focused, visible, width, height)
}
