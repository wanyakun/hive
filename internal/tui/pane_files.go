package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/wanyakun/hive/internal/fsview"
)

func renderFilesBox(m *BoardModel, width, height int) string {
	innerW := m.surfaceInnerWidth(width)
	innerH := m.surfaceInnerHeight(height)
	focused := m.focusPane == focusRight || m.isCockpitRight()

	rootPath := m.activeWorkspaceDir()
	rootLabel := filepath.Base(rootPath)
	if rootLabel == "" || rootLabel == "." {
		rootLabel = "(未加载)"
	}

	hiddenLabel := "隐藏:关"
	if m.fileShowHidden {
		hiddenLabel = "隐藏:开"
	}
	header := []string{
		fmt.Sprintf("%s  %s",
			styleHeaderMeta.Render("📁 "+rootLabel),
			styleMuted.Render("["+hiddenLabel+" · H/r]")),
		styleDivider.Render(strings.Repeat("─", innerW)),
	}
	if !m.isCockpitRight() {
		header = []string{
			fmt.Sprintf("根目录: %s  %s",
				styleHeaderMeta.Render(rootLabel),
				styleMuted.Render("["+hiddenLabel+" · H切换 · r刷新]")),
			styleMuted.Render("操作: ↑/↓ 移动 · ←/→ 折叠/展开 · Enter 中列高亮阅读 · d 看Diff"),
			styleDivider.Render(strings.Repeat("─", innerW)),
		}
	}

	bodyH := innerH - len(header)
	if bodyH < 1 {
		bodyH = 1
	}

	var rows []string
	if m.fileTreeErr != "" {
		rows = append(rows, styleError.Render("✗ "+m.fileTreeErr))
	} else if m.fileTree == nil {
		rows = append(rows, styleMuted.Render("正在加载工作区文件树..."))
	} else {
		entries := m.fileTree.VisibleRows()
		if len(entries) == 0 {
			rows = append(rows, styleMuted.Render("(目录为空)"))
		} else {
			if m.fileTreeIdx >= len(entries) {
				m.fileTreeIdx = len(entries) - 1
			}
			if m.fileTreeIdx < 0 {
				m.fileTreeIdx = 0
			}
			for i, ent := range entries {
				indent := strings.Repeat("  ", ent.Depth)
				selected := i == m.fileTreeIdx
				var icon string
				if ent.Truncated {
					icon = "…"
				} else if ent.IsDir {
					if ent.Expanded {
						icon = "▾ 📁"
					} else {
						icon = "▸ 📁"
					}
				} else {
					icon = fileIconForLang(fsview.DetectLanguage(ent.Name))
				}

				sizeStr := ""
				if !ent.IsDir && !ent.Truncated && innerW >= 34 {
					sizeStr = "  " + fsview.FormatByteSize(ent.Size)
				}
				if selected {
					plain := fmt.Sprintf("▎ %s%s %s%s", indent, icon, ent.Name, sizeStr)
					rows = append(rows, renderHighlightRow(plain, innerW))
				} else if ent.IsDir {
					rows = append(rows, fmt.Sprintf("  %s%s %s", indent, styleMuted.Render(icon), styleSectionTitle.Render(ent.Name)))
				} else if ent.Truncated {
					rows = append(rows, styleMuted.Render("  "+indent+ent.Name))
				} else {
					rows = append(rows, fmt.Sprintf("  %s%s %s%s", indent, icon, styleHeaderMeta.Render(ent.Name), styleMuted.Render(sizeStr)))
				}
			}
		}
	}

	start := 0
	if len(rows) > bodyH {
		if m.fileTreeIdx >= bodyH {
			start = m.fileTreeIdx - bodyH + 1
		}
		if start+bodyH > len(rows) {
			start = maxInt(0, len(rows)-bodyH)
		}
	}
	end := minInt(len(rows), start+bodyH)
	visible := append(header, rows[start:end]...)

	title := "[4] 工作区文件树"
	if m.fileTree != nil {
		title = fmt.Sprintf("[4] 文件树 · %s", m.fileTree.RootName())
	}
	return m.renderSurface(title, focused, visible, width, height)
}

func fileIconForLang(lang string) string {
	switch lang {
	case "go":
		return "🐹"
	case "rust":
		return "🦀"
	case "python":
		return "🐍"
	case "markdown":
		return "📝"
	case "json", "toml", "yaml":
		return "⚙"
	case "shell", "makefile":
		return "⌘"
	case "diff":
		return "∓"
	default:
		return "📄"
	}
}

// renderCenterCodeViewerBox renders the built-in syntax-highlighted Code & red/green Diff viewer
// with tab bar, line numbers, scroll position, and safe binary/truncation notices.
func renderCenterCodeViewerBox(m *BoardModel, width, height int) string {
	innerW := m.surfaceInnerWidth(width)
	innerH := maxInt(1, height-2)

	// Center Tab Strip (Agent | Shell | File/Diff)
	agentLabel := "Agent CLI"
	if cur := m.currentMember(); cur != nil {
		agentLabel = "@" + cur.Name + " CLI"
	}
	fileTabLabel := "📄 文件阅读"
	if m.filePreview != nil && m.filePreview.RelPath != "" {
		if m.centerMode == "diff" || m.filePreview.Language == "diff" {
			fileTabLabel = "∓ Diff: " + filepath.Base(m.filePreview.RelPath)
		} else {
			fileTabLabel = "📄 " + filepath.Base(m.filePreview.RelPath)
		}
	}
	tabBar := styleTabInactive.Render("[a] "+agentLabel) + " " +
		styleTabInactive.Render("[T] Shell") + " " +
		styleTabActive.Render(fileTabLabel)

	var header []string
	header = append(header, tabBar)

	if m.filePreviewErr != "" {
		header = append(header, styleDivider.Render(strings.Repeat("─", innerW)))
		body := []string{
			styleError.Render("✗ 打开文件失败: " + m.filePreviewErr),
			"",
			styleMuted.Render("提示：按 Esc 返回原视图，或在右栏 [3]Git / [4]文件 中选择其他文件。"),
		}
		return m.renderSurface("中列 · 文件与 Diff 阅读器", true, append(header, body...), width, height)
	}

	if m.filePreview == nil {
		header = append(header, styleDivider.Render(strings.Repeat("─", innerW)))
		body := []string{
			styleMuted.Render("尚未打开任何文件。"),
			"",
			"• 在右栏 " + styleFooterKey.Render("[3]Git") + " 选中变更文件按 " + styleFooterKey.Render("Enter") + " 直接在此查看红绿 Diff",
			"• 在右栏 " + styleFooterKey.Render("[4]文件") + " 选中任意源码文件按 " + styleFooterKey.Render("Enter") + " 查看带行号语法高亮内容",
			"• 按 " + styleFooterKey.Render("Ctrl+K") + " 全局快速搜索并打开工作区任意文件",
		}
		return m.renderSurface("中列 · 文件与 Diff 阅读器", true, append(header, body...), width, height)
	}

	modeTag := "源码高亮"
	if m.centerMode == "diff" || m.filePreview.Language == "diff" {
		modeTag = "红绿 Diff"
	} else if fsview.DetectMediaKind(m.filePreview.AbsPath) != fsview.MediaNone {
		modeTag = "多媒体预览"
	} else if m.filePreview.Language == "markdown" {
		if m.previewMarkdownRaw {
			modeTag = "Markdown 源码"
		} else {
			modeTag = "Markdown 阅读"
		}
	}
	metaLine := fmt.Sprintf("%s  │  %s  │  %s  │  %s",
		lipgloss.NewStyle().Bold(true).Foreground(colorPrimary).Render(m.filePreview.RelPath),
		styleMuted.Render(modeTag),
		styleMuted.Render(strings.ToUpper(emptyOrDash(m.filePreview.Language))),
		styleMuted.Render(fsview.FormatByteSize(m.filePreview.Size)),
	)
	header = append(header, metaLine)
	header = append(header, styleDivider.Render(strings.Repeat("─", innerW)))

	rendered := m.renderedPreviewLines(innerW, innerH-len(header)-1)
	bodyH := innerH - len(header) - 1 // reserve 1 line for bottom status hint
	if bodyH < 1 {
		bodyH = 1
	}

	maxScroll := maxInt(0, len(rendered)-bodyH)
	if m.previewScroll > maxScroll {
		m.previewScroll = maxScroll
	}
	if m.previewScroll < 0 {
		m.previewScroll = 0
	}
	end := minInt(len(rendered), m.previewScroll+bodyH)
	bodySlice := make([]string, 0, bodyH+1)
	for i := m.previewScroll; i < end; i++ {
		bodySlice = append(bodySlice, truncateANSI(rendered[i], innerW))
	}
	for len(bodySlice) < bodyH {
		bodySlice = append(bodySlice, "")
	}

	posInfo := fmt.Sprintf("L%d-%d/%d", m.previewScroll+1, end, len(rendered))
	if len(rendered) == 0 {
		posInfo = "0 行"
	}
	hintBar := styleMuted.Render(posInfo+"  ") +
		styleFooterKey.Render("[↑↓/PgUp/Dn]") + "滚 " +
		styleFooterKey.Render("[d]") + "Diff "
	if m.filePreview.Language == "markdown" {
		hintBar += styleFooterKey.Render("[m]") + "阅读/源码 "
	}
	if fsview.DetectMediaKind(m.filePreview.AbsPath) != fsview.MediaNone {
		hintBar += styleFooterKey.Render("[v]") + "QuickLook " + styleFooterKey.Render("[o]") + "打开 "
	}
	hintBar += styleFooterKey.Render("[a]") + "CLI " +
		styleFooterKey.Render("[T]") + "Shell " +
		styleFooterKey.Render("[Esc]") + "返回"
	bodySlice = append(bodySlice, hintBar)

	title := fmt.Sprintf("中列阅读器 · %s", m.filePreview.RelPath)
	return m.renderSurface(title, true, append(header, bodySlice...), width, height)
}

func (m *BoardModel) renderedPreviewLines(innerW, bodyH int) []string {
	if m.filePreview == nil {
		return nil
	}
	pal := fsview.PaletteForTheme(m.themeID)
	if m.centerMode != "diff" && m.filePreview.Language != "diff" {
		if m.filePreview.IsBinary && fsview.DetectMediaKind(m.filePreview.AbsPath) != fsview.MediaNone {
			if mp, err := fsview.BuildMediaPreview(m.filePreview.AbsPath, innerW, bodyH); err == nil && mp != nil {
				out := make([]string, 0, len(mp.MetaLines)+len(mp.CanvasRows)+2)
				for _, ml := range mp.MetaLines {
					out = append(out, styleHeaderMeta.Render(ml))
				}
				if len(mp.CanvasRows) > 0 {
					out = append(out, "")
					out = append(out, mp.CanvasRows...)
				} else {
					out = append(out, "", styleMuted.Render("按 [v] 调起系统 Quick Look，按 [o] 使用默认应用打开"))
				}
				return out
			}
		}
		if m.filePreview.Language == "markdown" && !m.previewMarkdownRaw {
			return fsview.RenderMarkdownDocument(m.filePreview, pal, innerW)
		}
	}
	return fsview.RenderNumberedLines(m.filePreview, pal, 4)
}
