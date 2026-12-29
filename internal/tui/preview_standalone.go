package tui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/wanyakun/hive/internal/fsview"
)

// StandalonePreviewOptions configures `hive _cockpit-preview` for right-split or centered popup viewing.
type StandalonePreviewOptions struct {
	FilePath   string
	TargetLine int
	ThemeID    string
}

type standalonePreviewModel struct {
	absPath     string
	targetLine  int
	themeID     string
	width       int
	height      int
	preview     *fsview.FilePreview
	media       *fsview.MediaPreview
	mediaKind   fsview.MediaKind
	loadErr     string
	mdReading   bool
	wrapLines   bool
	scroll      int
	notice      string
	rendered    []string
	lastRenderW int
	lastRenderH int
	btnHits     []hitRegion
	audioCmd    *exec.Cmd
	audioActive bool
}

// RunStandaloneFilePreview launches the interactive Code / Markdown / Multimedia terminal previewer
// inside a tmux right-split pane or display-popup.
func RunStandaloneFilePreview(opts StandalonePreviewOptions) error {
	themeID := strings.TrimSpace(opts.ThemeID)
	if themeID == "" {
		themeID = ActiveTheme().ID
	}
	ApplyTheme(themeID)

	absPath := strings.TrimSpace(opts.FilePath)
	if absPath != "" {
		if a, err := filepath.Abs(absPath); err == nil {
			absPath = a
		}
	}

	m := &standalonePreviewModel{
		absPath:    absPath,
		targetLine: opts.TargetLine,
		themeID:    themeID,
		width:      90,
		height:     32,
		mdReading:  true,
		wrapLines:  true,
		mediaKind:  fsview.DetectMediaKind(absPath),
	}
	m.loadContent()

	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion())
	_, err := p.Run()
	m.stopAudio()
	return err
}

func (m *standalonePreviewModel) loadContent() {
	m.loadErr = ""
	m.preview = nil
	m.media = nil
	if m.absPath == "" {
		m.loadErr = "未指定预览文件路径"
		return
	}
	if m.mediaKind != fsview.MediaNone {
		mp, err := fsview.BuildMediaPreview(m.absPath, maxInt(40, m.width-2), maxInt(16, m.height-4))
		if err != nil {
			m.loadErr = err.Error()
			return
		}
		m.media = mp
		m.lastRenderW = m.width
		m.lastRenderH = m.height
		return
	}
	prev, err := fsview.ReadAbsoluteFile(m.absPath, fsview.ReadOptions{})
	if err != nil {
		m.loadErr = err.Error()
		return
	}
	m.preview = prev
	m.rebuildRenderedLines()
	if m.targetLine > 0 && !(m.preview.Language == "markdown" && m.mdReading) {
		m.scroll = maxInt(0, m.targetLine-6)
	}
}

func (m *standalonePreviewModel) rebuildRenderedLines() {
	m.lastRenderW = m.width
	m.lastRenderH = m.height
	if m.mediaKind != fsview.MediaNone {
		if mp, err := fsview.BuildMediaPreview(m.absPath, maxInt(36, m.width-2), maxInt(14, m.height-4)); err == nil {
			m.media = mp
		}
		return
	}
	if m.preview == nil {
		m.rendered = nil
		return
	}
	pal := fsview.PaletteForTheme(m.themeID)
	innerW := maxInt(24, m.width-2)
	if m.preview.Language == "markdown" && m.mdReading {
		m.rendered = fsview.RenderMarkdownDocument(m.preview, pal, innerW)
		return
	}
	rawLines := fsview.RenderNumberedLinesWithTarget(m.preview, pal, 4, m.targetLine)
	if !m.wrapLines {
		m.rendered = rawLines
		return
	}
	wrapped := make([]string, 0, len(rawLines))
	for _, rl := range rawLines {
		wrapped = append(wrapped, fsview.WrapRenderedLine(rl, innerW)...)
	}
	m.rendered = wrapped
}

func (m *standalonePreviewModel) stopAudio() {
	if m.audioCmd != nil && m.audioCmd.Process != nil {
		_ = m.audioCmd.Process.Kill()
		_, _ = m.audioCmd.Process.Wait()
	}
	m.audioCmd = nil
	m.audioActive = false
}

func (m *standalonePreviewModel) toggleAudioPlayback() {
	if m.mediaKind != fsview.MediaAudio || runtime.GOOS != "darwin" {
		return
	}
	if m.audioActive {
		m.stopAudio()
		m.notice = "已停止音频试听"
		return
	}
	cmd := exec.Command("/usr/bin/afplay", m.absPath)
	if err := cmd.Start(); err != nil {
		m.notice = "音频试听启动失败: " + err.Error()
		return
	}
	m.audioCmd = cmd
	m.audioActive = true
	m.notice = "正在试听音频（按 Space/p 停止）"
	go func(c *exec.Cmd) {
		_ = c.Wait()
	}(cmd)
}

func (m *standalonePreviewModel) openQuickLook() {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("/usr/bin/qlmanage", "-p", m.absPath).Start()
		m.notice = "已调起系统 Quick Look 预览"
	} else {
		m.openDefaultApp()
	}
}

func (m *standalonePreviewModel) openDefaultApp() {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("/usr/bin/open", m.absPath).Start()
		m.notice = "已使用系统默认应用打开"
	} else {
		_ = exec.Command("xdg-open", m.absPath).Start()
		m.notice = "已调起默认应用打开"
	}
}

func (m *standalonePreviewModel) revealInFinder() {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("/usr/bin/open", "-R", m.absPath).Start()
		m.notice = "已在 Finder 中定位文件"
	}
}

func (m *standalonePreviewModel) copyPath() {
	txt := m.absPath
	if m.targetLine > 0 {
		txt = fmt.Sprintf("%s:%d", m.absPath, m.targetLine)
	}
	if runtime.GOOS == "darwin" {
		cmd := exec.Command("/usr/bin/pbcopy")
		cmd.Stdin = strings.NewReader(txt)
		_ = cmd.Run()
	}
	m.notice = "已复制路径到剪贴板"
}

func (m *standalonePreviewModel) Init() tea.Cmd {
	return nil
}

func (m *standalonePreviewModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		if m.width != m.lastRenderW || m.height != m.lastRenderH {
			m.rebuildRenderedLines()
		}
		return m, nil

	case tea.MouseMsg:
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			m.scroll = maxInt(0, m.scroll-3)
			return m, nil
		case tea.MouseButtonWheelDown:
			m.scroll += 3
			return m, nil
		case tea.MouseButtonLeft:
			if msg.Action == tea.MouseActionPress && msg.Y == 0 {
				for _, hit := range m.btnHits {
					if msg.X >= hit.start && msg.X < hit.end {
						switch hit.id {
						case "close":
							m.stopAudio()
							return m, tea.Quit
						case "md_toggle":
							if m.preview != nil && m.preview.Language == "markdown" {
								m.mdReading = !m.mdReading
								m.scroll = 0
								m.rebuildRenderedLines()
							}
						case "wrap_toggle":
							m.wrapLines = !m.wrapLines
							m.rebuildRenderedLines()
						case "quicklook":
							if m.mediaKind == fsview.MediaAudio {
								m.toggleAudioPlayback()
							} else {
								m.openQuickLook()
							}
						case "open":
							m.openDefaultApp()
						case "finder":
							m.revealInFinder()
						case "copy":
							m.copyPath()
						}
						return m, nil
					}
				}
			}
		}
		return m, nil

	case tea.KeyMsg:
		pageStep := maxInt(6, m.height-8)
		switch msg.String() {
		case "q", "esc", "ctrl+w", "ctrl+c":
			m.stopAudio()
			return m, tea.Quit
		case "up", "k":
			m.scroll = maxInt(0, m.scroll-1)
		case "down", "j":
			m.scroll++
		case "pgup", "ctrl+u":
			m.scroll = maxInt(0, m.scroll-pageStep)
		case "pgdown", "ctrl+d":
			m.scroll += pageStep
		case "g", "home":
			m.scroll = 0
		case "G", "end":
			if len(m.rendered) > 0 {
				m.scroll = maxInt(0, len(m.rendered)-1)
			}
		case "m":
			if m.preview != nil && m.preview.Language == "markdown" {
				m.mdReading = !m.mdReading
				m.scroll = 0
				m.rebuildRenderedLines()
			}
		case "w":
			if m.mediaKind == fsview.MediaNone && !(m.preview != nil && m.preview.Language == "markdown" && m.mdReading) {
				m.wrapLines = !m.wrapLines
				m.rebuildRenderedLines()
			}
		case " ", "p":
			if m.mediaKind == fsview.MediaAudio {
				m.toggleAudioPlayback()
			} else if m.mediaKind != fsview.MediaNone {
				m.openQuickLook()
			} else if msg.String() == " " {
				m.scroll += pageStep
			}
		case "v":
			m.openQuickLook()
		case "o":
			m.openDefaultApp()
		case "f":
			m.revealInFinder()
		case "c":
			m.copyPath()
		case "r":
			m.loadContent()
			m.notice = "已重新加载预览"
		}
	}
	return m, nil
}

func (m *standalonePreviewModel) View() string {
	w := maxInt(32, m.width)
	h := maxInt(10, m.height)
	innerW := maxInt(24, w-2)

	// Top interactive toolbar line (row 0) with mouse-clickable action buttons
	baseName := filepath.Base(m.absPath)
	if baseName == "" {
		baseName = "文件预览"
	}
	icon := "📄"
	switch m.mediaKind {
	case fsview.MediaImage:
		icon = "🖼"
	case fsview.MediaVideo:
		icon = "🎬"
	case fsview.MediaAudio:
		icon = "🎵"
	case fsview.MediaPDF:
		icon = "📕"
	default:
		if m.preview != nil && m.preview.Language == "markdown" {
			icon = "📝"
		}
	}
	titleSeg := lipgloss.NewStyle().Bold(true).Foreground(colorPrimary).Render(icon + " " + baseName)
	if m.targetLine > 0 {
		titleSeg += styleMuted.Render(fmt.Sprintf(":%d", m.targetLine))
	}

	type btnSpec struct {
		id    string
		label string
		style lipgloss.Style
	}
	var btns []btnSpec
	if m.preview != nil && m.preview.Language == "markdown" {
		if m.mdReading {
			btns = append(btns, btnSpec{"md_toggle", "[阅读|源码]", styleTabActive})
		} else {
			btns = append(btns, btnSpec{"md_toggle", "[源码|阅读]", styleHeaderMeta})
		}
	} else if m.mediaKind == fsview.MediaNone {
		lbl := "[折行:开]"
		if !m.wrapLines {
			lbl = "[折行:关]"
		}
		btns = append(btns, btnSpec{"wrap_toggle", lbl, styleMuted})
	} else if m.mediaKind == fsview.MediaAudio {
		lbl := "[▶ 试听]"
		if m.audioActive {
			lbl = "[■ 停止]"
		}
		btns = append(btns, btnSpec{"quicklook", lbl, styleFooterKey})
	} else {
		btns = append(btns, btnSpec{"quicklook", "[QuickLook]", styleFooterKey})
	}
	btns = append(btns,
		btnSpec{"open", "[打开]", styleHeaderMeta},
		btnSpec{"finder", "[Finder]", styleMuted},
		btnSpec{"copy", "[复制]", styleMuted},
		btnSpec{"close", "[× 关闭]", styleError},
	)

	var rightParts []string
	var renderedBtns []struct {
		id string
		s  string
		w  int
	}
	totalBtnsW := 0
	for i, b := range btns {
		rs := b.style.Render(b.label)
		rw := visWidth(rs)
		renderedBtns = append(renderedBtns, struct {
			id string
			s  string
			w  int
		}{b.id, rs, rw})
		rightParts = append(rightParts, rs)
		totalBtnsW += rw
		if i > 0 {
			totalBtnsW++
		}
	}

	maxTitleW := maxInt(8, w-totalBtnsW-2)
	titleStr := truncateANSI(titleSeg, maxTitleW)
	titleW := visWidth(titleStr)
	gap := w - titleW - totalBtnsW
	if gap < 1 {
		gap = 1
	}
	topLine := titleStr + strings.Repeat(" ", gap) + strings.Join(rightParts, " ")

	// Record exact mouse hitboxes for row 0 buttons
	hits := make([]hitRegion, 0, len(renderedBtns))
	curX := titleW + gap
	for i, rb := range renderedBtns {
		if i > 0 {
			curX++
		}
		hits = append(hits, hitRegion{id: rb.id, start: curX, end: curX + rb.w})
		curX += rb.w
	}
	m.btnHits = hits

	divider := styleDivider.Render(strings.Repeat("─", w))

	// Body lines
	bodyH := maxInt(3, h-4)
	var body []string

	if m.loadErr != "" {
		body = append(body,
			"",
			styleError.Render("  ✗ 预览失败: "+m.loadErr),
			"",
			styleMuted.Render("  可按 [o] 使用系统默认应用打开，或按 [f] 在 Finder 中显示。"),
		)
	} else if m.media != nil {
		for _, ml := range m.media.MetaLines {
			body = append(body, " "+styleHeaderMeta.Render(truncateANSI(ml, innerW)))
		}
		if len(m.media.CanvasRows) > 0 {
			body = append(body, "")
			for _, cr := range m.media.CanvasRows {
				body = append(body, "  "+cr)
			}
		} else if m.mediaKind == fsview.MediaAudio {
			body = append(body,
				"",
				"  "+lipgloss.NewStyle().Foreground(colorPrimary).Render("▁▃▅▇█▇▅▃▁ 音频预览就绪 ▁▃▅▇█▇▅▃▁"),
				"",
				"  "+styleMuted.Render("按 [Space / p] 在终端直接试听或停止，按 [o] 使用默认播放器打开"),
			)
		} else {
			body = append(body,
				"",
				"  "+styleMuted.Render("按 [v / Space] 调起系统 Quick Look 高清预览，或按 [o] 使用默认应用打开"),
			)
		}
	} else {
		maxScroll := maxInt(0, len(m.rendered)-bodyH)
		if m.scroll > maxScroll {
			m.scroll = maxScroll
		}
		if m.scroll < 0 {
			m.scroll = 0
		}
		end := minInt(len(m.rendered), m.scroll+bodyH)
		for i := m.scroll; i < end; i++ {
			body = append(body, " "+truncateANSI(m.rendered[i], innerW))
		}
	}

	if len(body) > bodyH {
		body = body[:bodyH]
	}
	for len(body) < bodyH {
		body = append(body, "")
	}

	// Footer hint bar
	footerLeft := m.notice
	if footerLeft == "" {
		compactP := m.absPath
		if home, herr := os.UserHomeDir(); herr == nil && home != "" && strings.HasPrefix(compactP, home+"/") {
			compactP = "~/" + strings.TrimPrefix(compactP, home+"/")
		}
		footerLeft = compactP
	}
	var footerHints string
	if m.mediaKind == fsview.MediaAudio {
		footerHints = "[Space/p]试听 [o]打开 [f]Finder [c]复制 [q/Esc]关闭"
	} else if m.mediaKind != fsview.MediaNone {
		footerHints = "[v/Space]QuickLook [o]打开 [f]Finder [c]复制 [q/Esc]关闭"
	} else if m.preview != nil && m.preview.Language == "markdown" {
		footerHints = "[↑↓/滚轮]滚 [m]切阅读/源码 [o]打开 [f]Finder [q/Esc]关闭"
	} else {
		footerHints = "[↑↓/滚轮]滚 [w]折行 [o]打开 [f]Finder [c]复制 [q/Esc]关闭"
	}
	footerLine := " " + styleMuted.Render(truncateANSI(footerLeft, maxInt(10, w-visWidth(footerHints)-4))) +
		"  " + styleFooterKey.Render(footerHints)

	frame := make([]string, 0, h)
	frame = append(frame, padRightANSI(topLine, w), divider)
	frame = append(frame, body...)
	frame = append(frame, divider, padRightANSI(truncateANSI(footerLine, w), w))
	return clampFrame(strings.Join(frame, "\n"), w, h)
}
