package tui

import (
	"fmt"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/wanyakun/hive/internal/cockpit"
)

// BuildOSC22CursorSequence builds the OSC 22 mouse pointer shape escape sequence (e.g. "ew-resize"
// or "default"), automatically wrapped in tmux DCS passthrough when running inside tmux.
func BuildOSC22CursorSequence(shape string, inTmux bool) string {
	s := strings.TrimSpace(shape)
	if s == "" {
		s = "default"
	}
	if inTmux {
		return fmt.Sprintf("\x1bPtmux;\x1b\x1b]22;%s\x07\x1b\\", s)
	}
	return fmt.Sprintf("\x1b]22;%s\x07", s)
}

func (m *BoardModel) isCockpitMode() bool {
	return m.isCockpitLeft() || m.isCockpitCenter() || m.isCockpitRight()
}

type hitRegion struct {
	id    string
	start int
	end   int
}

func (m *BoardModel) surfaceInnerWidth(width int) int {
	if m.isCockpitMode() {
		return maxInt(10, width)
	}
	return maxInt(10, width-4)
}

func (m *BoardModel) surfaceInnerHeight(height int) int {
	if m.isCockpitLeft() || m.isCockpitRight() {
		return maxInt(1, height)
	}
	return maxInt(1, height-2)
}

func (m *BoardModel) renderSurface(title string, classicFocused bool, contentLines []string, width, height int) string {
	if m.isCockpitLeft() || m.isCockpitRight() {
		return renderFramelessBody(contentLines, width, height)
	}
	if m.isCockpitCenter() {
		return renderFlatPanel(title, m.paneFocused, contentLines, width, height)
	}
	return renderPanelBox(title, classicFocused, contentLines, width, height)
}

func (m *BoardModel) setCursorShape(shape string) {
	if shape == "" {
		shape = "default"
	}
	if m.cursorShape == shape {
		return
	}
	m.cursorShape = shape
	inTmux := strings.TrimSpace(os.Getenv("TMUX")) != "" || m.isCockpitMode()
	seq := BuildOSC22CursorSequence(shape, inTmux)
	if m.cursorWriteFn != nil {
		m.cursorWriteFn(seq)
		return
	}
	if fi, err := os.Stdout.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) != 0 {
		_, _ = os.Stdout.WriteString(seq)
	}
}

func (m *BoardModel) resetCursorShape() {
	if m.cursorShape != "" && m.cursorShape != "default" {
		m.setCursorShape("default")
	}
}

func (m *BoardModel) focusCockpitSlotCmd(slot string) tea.Cmd {
	if !m.isCockpitMode() {
		return nil
	}
	tmuxSess := m.cockpitTmuxSession()
	fn := m.focusSlotFn
	if fn == nil {
		fn = cockpit.FocusPaneSlot
	}
	return func() tea.Msg {
		_ = fn(tmuxSess, slot)
		return nil
	}
}

func (m *BoardModel) resizeCockpitColumnCmd(slot string, targetCols int) tea.Cmd {
	tmuxSess := m.cockpitTmuxSession()
	fn := m.resizeColFn
	if fn == nil {
		fn = cockpit.ResizeColumnWidth
	}
	return func() tea.Msg {
		_, _ = fn(tmuxSess, slot, targetCols)
		return nil
	}
}

func (m *BoardModel) isPointOnDragHandle(x int) bool {
	if m.isCockpitLeft() {
		return m.width >= 4 && x >= m.width-2
	}
	if m.isCockpitRight() {
		return m.width >= 4 && x <= 1
	}
	return false
}

type delayedLeftActionMsg struct {
	id string
}

func (m *BoardModel) handleMouseMsg(msg tea.MouseMsg) tea.Cmd {
	if m.modal != modalNone {
		if msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown {
			up := msg.Button == tea.MouseButtonWheelUp
			switch m.modal {
			case modalInfoViewer:
				if up {
					m.infoModalScroll = maxInt(0, m.infoModalScroll-3)
				} else {
					m.infoModalScroll += 3
				}
			case modalHelp:
				if up {
					m.helpScroll = maxInt(0, m.helpScroll-3)
				} else {
					m.helpScroll += 3
				}
			}
		}
		return nil
	}

	// 1. Complete left top-bar action clicks on mouse release (with a tiny 45ms delay before
	// opening tmux display-popup so residual release coordinates outside the popup never dismiss it).
	if msg.Action == tea.MouseActionRelease {
		if m.isCockpitLeft() && m.pressedLeftActionID != "" {
			armed := m.pressedLeftActionID
			m.pressedLeftActionID = ""
			if msg.Y == 0 {
				for _, hit := range m.leftActionHits {
					if hit.id == armed && msg.X >= hit.start && msg.X < hit.end {
						if armed == "collapse_left" {
							return m.toggleLeftSidebarCmd()
						}
						if armed == "restore_right" {
							return m.toggleSplitZoomCmd()
						}
						return tea.Tick(45*time.Millisecond, func(time.Time) tea.Msg {
							return delayedLeftActionMsg{id: armed}
						})
					}
				}
			}
		}
		return nil
	}

	// 2. Mouse wheel scrolling.
	if msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown {
		up := msg.Button == tea.MouseButtonWheelUp
		if m.isCockpitCenter() || m.inlineViewerOpen {
			step := 3
			if up {
				m.previewScroll = maxInt(0, m.previewScroll-step)
			} else {
				m.previewScroll += step
			}
			return nil
		}
		if m.isCockpitLeft() || (!m.isCockpitRight() && msg.X < m.effectiveRosterWidth()) {
			if m.opts.WorkspaceMode {
				nodes := m.workspaceTreeNodes()
				if len(nodes) == 0 {
					return nil
				}
				if up && m.treeIdx > 0 {
					m.treeIdx--
					return m.onTreeCursorChanged()
				}
				if !up && m.treeIdx < len(nodes)-1 {
					m.treeIdx++
					return m.onTreeCursorChanged()
				}
				return nil
			}
			maxIdx := len(m.status.Members) + 1
			if up && m.selectedMember > 0 {
				m.selectedMember--
				return m.publishCockpitFocusCmd()
			}
			if !up && m.selectedMember < maxIdx {
				m.selectedMember++
				return m.publishCockpitFocusCmd()
			}
			return nil
		}
		// Right inspector scrolling.
		switch m.activeTab {
		case tabBoard:
			if m.boardExpanded {
				if up {
					m.detailScroll = maxInt(0, m.detailScroll-2)
				} else {
					m.detailScroll += 2
				}
			} else if len(m.posts) > 0 {
				if up && m.selectedPost > 0 {
					m.selectedPost--
					m.detailScroll = 0
				} else if !up && m.selectedPost < len(m.posts)-1 {
					m.selectedPost++
					m.detailScroll = 0
				}
			}
		case tabGit:
			flatFiles := flattenGitChangedFiles(m.gitCtx)
			if len(flatFiles) > 0 {
				if up && m.gitFileIdx > 0 {
					m.gitFileIdx--
				} else if !up && m.gitFileIdx < len(flatFiles)-1 {
					m.gitFileIdx++
				}
			} else if up {
				m.gitScroll = maxInt(0, m.gitScroll-2)
			} else {
				m.gitScroll += 2
			}
		case tabFiles:
			if m.fileTree != nil {
				rows := m.fileTree.VisibleRows()
				if up && m.fileTreeIdx > 0 {
					m.fileTreeIdx--
				} else if !up && m.fileTreeIdx < len(rows)-1 {
					m.fileTreeIdx++
				}
			}
		default:
			if up {
				if m.liveScroll < 0 {
					m.liveScroll = maxInt(0, len(m.liveEvents)-10)
				} else {
					m.liveScroll = maxInt(0, m.liveScroll-2)
				}
			} else if m.liveScroll >= 0 {
				m.liveScroll += 2
			}
		}
		return nil
	}

	// 3. Left click selection (left sidebar top buttons & tree nodes, right inspector top tabs).
	if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
		if m.isCockpitRight() {
			// In renderCockpitRightView: row 0 is the full-width 1-line clickable tab strip.
			if msg.Y == 0 {
				contentX := msg.X
				for _, hit := range m.rightTabHits {
					if contentX >= hit.start && contentX < hit.end {
						switch hit.id {
						case "restore_left":
							return m.toggleLeftSidebarCmd()
						case "collapse_right":
							return m.toggleSplitZoomCmd()
						case "files":
							m.activeTab = tabFiles
							m.boardExpanded = false
							return m.reloadFileTreeCmd()
						case "git":
							m.activeTab = tabGit
							m.boardExpanded = false
							return m.reloadActiveGitCmd(true)
						case "board":
							m.activeTab = tabBoard
							m.boardExpanded = false
							return nil
						case "live":
							m.activeTab = tabLive
							m.boardExpanded = false
							return nil
						}
					}
				}
			}
			return nil
		}
		if m.isCockpitLeft() {
			// Row 0 right-aligned action buttons: [+] [⚙] [?] -> arm on press, open on release.
			if msg.Y == 0 {
				m.pressedLeftActionID = ""
				for _, hit := range m.leftActionHits {
					if msg.X >= hit.start && msg.X < hit.end {
						m.pressedLeftActionID = hit.id
						return nil
					}
				}
				return nil
			}
			m.pressedLeftActionID = ""
			if m.opts.WorkspaceMode {
				// In renderCockpitLeftView: row 0 = minimal header, row 1 = divider -> tree starts at Y=2.
				bodyRow := msg.Y - 2
				if bodyRow >= 0 && bodyRow < len(m.treeVisibleRowNode) {
					idx := m.treeVisibleRowNode[bodyRow]
					if idx >= 0 {
						m.treeIdx = idx
						m.treeCursorInitialized = true
						return m.onTreeCursorChanged()
					}
				}
			}
		}
	}
	return nil
}
