package tui

import (
	"fmt"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/wanyakun/hive/internal/cockpit"
	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/ptyhost"
	"github.com/wanyakun/hive/internal/store"
)

type cockpitFocusTickMsg struct{}

type cockpitFocusWrittenMsg struct {
	modTime time.Time
}

func cockpitPollTickCmd() tea.Cmd {
	return tea.Tick(140*time.Millisecond, func(time.Time) tea.Msg {
		return cockpitFocusTickMsg{}
	})
}

func (m *BoardModel) isCockpitLeft() bool {
	return m.opts.CockpitRole == "left"
}

func (m *BoardModel) isCockpitRight() bool {
	return m.opts.CockpitRole == "right"
}

func (m *BoardModel) isCockpitCenter() bool {
	return m.opts.CockpitRole == "center"
}

func (m *BoardModel) cockpitTmuxSession() string {
	if m.opts.WorkspaceMode {
		return cockpit.WorkspaceTmuxSession
	}
	return cockpit.TmuxSessionName(m.sessionID)
}

func (m *BoardModel) buildCurrentFocusState() cockpit.FocusState {
	srcRole := m.opts.CockpitRole
	if m.isPopupMode() {
		srcRole = "popup"
	}
	st := cockpit.FocusState{
		SessionID:      m.sessionID,
		RepoRoot:       m.activeWorkspaceDir(),
		IsPlan:         m.isPlanSelected(),
		IsAddMember:    m.isAddMemberSelected(),
		CenterMode:     m.centerMode,
		PreviewRoot:    m.previewRoot,
		PreviewPath:    m.previewPath,
		PreviewMode:    m.previewMode,
		ThemeID:        m.themeID,
		SourceRole:     srcRole,
		LeftCollapsed:  m.leftSidebarCollapsed,
		RightCollapsed: m.rightSidebarCollapsed,
		UpdatedAt:      time.Now().UnixNano(),
	}
	if m.opts.WorkspaceMode {
		if node := m.selectedTreeNode(); node != nil {
			st.TreeKey = node.stableKey()
			switch node.kind {
			case nodeProject:
				st.IsProjectNode = true
				st.RepoRoot = node.repoRoot
				st.IsPlan = false
				st.IsAddMember = false
			case nodeNewSession, nodeAddProject:
				st.RepoRoot = node.repoRoot
				st.IsPlan = false
				st.IsAddMember = false
			case nodeSession, nodeMemberGroup:
				st.IsPlan = false
				st.IsAddMember = false
			case nodeMember:
				st.MemberName = node.memberName
				st.IsPlan = false
				st.IsAddMember = false
			case nodeAddMember:
				st.IsAddMember = true
				st.IsPlan = false
			case nodePlan:
				st.IsPlan = true
				st.IsAddMember = false
			}
			return st
		}
	}
	if cur := m.currentMember(); cur != nil {
		st.MemberName = cur.Name
	}
	return st
}

func (m *BoardModel) publishCockpitFocusCmd() tea.Cmd {
	if !m.isCockpitLeft() && !m.isCockpitRight() && !m.isCockpitCenter() {
		return nil
	}
	if !m.opts.WorkspaceMode && m.sessionID == "" {
		return nil
	}
	st := m.buildCurrentFocusState()
	wsMode := m.opts.WorkspaceMode
	tmuxSess := m.cockpitTmuxSession()
	isLeft := m.isCockpitLeft()
	return func() tea.Msg {
		var mt time.Time
		if wsMode {
			_ = cockpit.WriteWorkspaceFocus(st)
			if _, mod, err := cockpit.ReadWorkspaceFocus(); err == nil {
				mt = mod
			}
			if isLeft {
				_, _ = cockpit.SyncCenterOnWorkspaceSelect(tmuxSess, st.SessionID, st.MemberName, st.CenterMode)
			}
		} else {
			_ = cockpit.WriteFocusState(st)
			if _, mod, err := cockpit.ReadFocusState(st.SessionID); err == nil {
				mt = mod
			}
			if isLeft {
				_, _ = cockpit.SyncCenterOnSelect(st.SessionID, st.MemberName)
			}
		}
		return cockpitFocusWrittenMsg{modTime: mt}
	}
}

func (m *BoardModel) applyExternalFocusTick() tea.Cmd {
	if !m.isCockpitRight() && !m.isCockpitCenter() && !m.isCockpitLeft() {
		return nil
	}
	if !m.opts.WorkspaceMode && m.sessionID == "" {
		return nil
	}

	var regCmds []tea.Cmd
	if paths, perr := config.ResolveHomePaths(); perr == nil {
		if fi, serr := os.Stat(ptyhost.SharedRegistryPath(paths.Root)); serr == nil {
			regMod := fi.ModTime()
			if !regMod.Equal(m.ptyRegistryMod) {
				if m.isCockpitLeft() {
					if m.centerMode == "file" || m.centerMode == "diff" {
						m.ptyRegistryMod = regMod
					} else {
						tmuxSess := m.cockpitTmuxSession()
						centerMode := m.centerMode
						node := m.selectedTreeNode()
						if node != nil && node.kind == nodeStandaloneAgent && strings.TrimSpace(node.sharedPtyID) != "" {
							m.ptyRegistryMod = regMod
							pid := node.sharedPtyID
							wd := node.sharedWorkDir
							title := node.sharedTitle
							regCmds = append(regCmds, func() tea.Msg {
								_, _ = cockpit.SyncStandalonePTYInWorkspace("", tmuxSess, pid, wd, title)
								return nil
							})
						} else {
							sid := m.sessionID
							member := ""
							if node != nil && node.kind == nodeMember {
								if strings.TrimSpace(node.sessionID) != "" {
									sid = node.sessionID
								}
								member = node.memberName
							} else if cur := m.currentMember(); cur != nil {
								member = cur.Name
							}
							if strings.TrimSpace(sid) != "" && strings.TrimSpace(member) != "" {
								m.ptyRegistryMod = regMod
								regCmds = append(regCmds, func() tea.Msg {
									_, _ = cockpit.SyncCenterOnWorkspaceSelect(tmuxSess, sid, member, centerMode)
									return nil
								})
							}
						}
					}
				} else {
					m.ptyRegistryMod = regMod
				}
			}
		} else if !m.ptyRegistryMod.IsZero() {
			m.ptyRegistryMod = time.Time{}
		}
	}

	var (
		st  cockpit.FocusState
		mt  time.Time
		err error
	)
	if m.opts.WorkspaceMode {
		st, mt, err = cockpit.ReadWorkspaceFocus()
	} else {
		st, mt, err = cockpit.ReadFocusState(m.sessionID)
	}
	if err != nil || !mt.After(m.cockpitFocusMod) {
		if len(regCmds) > 0 {
			return tea.Batch(append([]tea.Cmd{cockpitPollTickCmd()}, regCmds...)...)
		}
		return cockpitPollTickCmd()
	}
	m.cockpitFocusMod = mt

	var cmds []tea.Cmd
	cmds = append(cmds, cockpitPollTickCmd())
	cmds = append(cmds, regCmds...)

	// 1. Live theme & sidebar visibility sync across all 3 panes.
	if st.ThemeID != "" && st.ThemeID != m.themeID {
		m.themeID = ApplyTheme(st.ThemeID).ID
	}
	m.leftSidebarCollapsed = st.LeftCollapsed
	m.rightSidebarCollapsed = st.RightCollapsed
	if st.SourceRole == "toggle" {
		return tea.Batch(cmds...)
	}

	// Left pane ignores its own focus writes (preventing 140ms self-reload cursor snap-back),
	// and only reacts to updates published by popups or center/right panes.
	if m.isCockpitLeft() {
		if st.SourceRole == "left" {
			return tea.Batch(cmds...)
		}
		if st.CenterMode != "" {
			m.centerMode = st.CenterMode
		}
		if st.PreviewPath != "" {
			m.previewRoot = st.PreviewRoot
			m.previewPath = st.PreviewPath
			m.previewMode = st.PreviewMode
		}
		if m.opts.WorkspaceMode {
			m.savedProjects = LoadSavedProjects()
			if cfg, cerr := config.LoadRepoConfig(m.effectiveRepoRoot()); cerr == nil && cfg != nil {
				m.limitsCfg = cfg.Limits
			}
			if st.SourceRole == "popup" {
				cmds = append(cmds, m.loadSessionsCmd(false))
				if st.SessionID != "" && st.SessionID != m.sessionID {
					cmds = append(cmds, m.switchActiveSessionInPlace(st.SessionID, st.MemberName))
				} else if m.sessionID != "" {
					cmds = append(cmds, m.loadSnapshotCmd(m.sessionID, false))
				}
			}
		}
		return tea.Batch(cmds...)
	}

	// 2. Cross-Session 0ms switch in unified workspace mode!
	if st.SessionID != "" && st.SessionID != m.sessionID {
		m.sessionID = st.SessionID
		m.mode = viewSession
		m.posts = nil
		m.liveEvents = nil
		m.selectedMember = 0
		m.selectedPost = 0
		m.liveScroll = -1
		m.gitScroll = 0
		m.gitFileIdx = 0
		m.fileTree = nil
		m.fileTreeIdx = 0
		if cached, ok := m.sessionStatuses[st.SessionID]; ok {
			m.status = cached
		}
		cmds = append(cmds,
			m.loadSnapshotCmd(st.SessionID, false),
			m.startSubscriptionCmd(st.SessionID),
			m.startAutoSyncCmd(),
		)
	} else if st.SessionID == "" && st.RepoRoot != "" && st.RepoRoot != m.opts.RepoRoot {
		m.opts.RepoRoot = st.RepoRoot
		cmds = append(cmds, m.loadGitContextForDirCmd("", st.RepoRoot, m.activeTab == tabGit))
		cmds = append(cmds, m.loadFileTreeForDirCmd(st.RepoRoot))
	}

	// 3. Center viewer file/diff sync: whenever PreviewPath is set (regardless of CenterMode),
	// keep preview loaded and never clear an existing preview just because the left cursor moved!
	if m.isCockpitCenter() && strings.TrimSpace(st.PreviewPath) != "" {
		nextMode := st.PreviewMode
		if nextMode != "diff" {
			nextMode = "file"
		}
		nextRoot := st.PreviewRoot
		if strings.TrimSpace(nextRoot) == "" {
			nextRoot = m.activeWorkspaceDir()
		}
		needReload := st.PreviewPath != m.previewPath || nextRoot != m.previewRoot || nextMode != m.previewMode || m.filePreview == nil
		if st.CenterMode == "file" || st.CenterMode == "diff" {
			m.centerMode = st.CenterMode
		} else if m.centerMode == "" {
			m.centerMode = nextMode
		}
		m.previewRoot = nextRoot
		m.previewPath = st.PreviewPath
		m.previewMode = nextMode
		if needReload {
			cmds = append(cmds, m.loadFilePreviewCmd(nextRoot, st.PreviewPath, nextMode))
		}
	} else if st.CenterMode != "" && (!m.isCockpitCenter() || strings.TrimSpace(m.previewPath) == "") {
		m.centerMode = st.CenterMode
	}

	// 4. Plan / AddMember / Member selection sync.
	if st.IsPlan {
		m.selectedMember = len(m.status.Members) + 1
		if m.isCockpitRight() {
			m.activeTab = tabLive
		}
		m.planScroll = 0
		return tea.Batch(cmds...)
	}
	if st.IsAddMember {
		m.selectedMember = len(m.status.Members)
		if m.isCockpitRight() {
			m.activeTab = tabLive
		}
		return tea.Batch(cmds...)
	}
	if st.MemberName != "" {
		for i, mem := range m.status.Members {
			if mem.Name == st.MemberName {
				if m.selectedMember != i {
					m.selectedMember = i
					m.liveScroll = -1
					m.gitScroll = 0
					m.gitFileIdx = 0
					cmds = append(cmds, m.loadMemberEventsCmd(m.sessionID, mem.Name))
					cmds = append(cmds, m.loadGitContextCmd(mem.Name, m.activeTab == tabGit))
					cmds = append(cmds, m.reloadFileTreeCmd())
				}
				break
			}
		}
	}
	return tea.Batch(cmds...)
}

func (m *BoardModel) renderCockpitLeftView(w, h int) string {
	contentW := maxInt(10, w)
	headerLine := m.renderMinimalLeftHeaderLine(contentW)
	dividerLine := padRightANSI(styleDivider.Render(strings.Repeat("─", contentW)), contentW)

	// Zero permanent bottom shortcut rows: only render temporary bar on delete confirmation or `/` command input.
	var footerLines []string
	if m.confirmDel != nil || m.cmdBarActive {
		footerLines = m.renderBottomBarLines(contentW, false)
	}

	bodyH := h - 2 - len(footerLines)
	if bodyH < 3 {
		bodyH = 3
	}
	var leftBox string
	if m.opts.WorkspaceMode {
		leftBox = renderWorkspaceTreeBox(m, contentW, bodyH)
	} else {
		leftBox = renderRosterBox(m, contentW, bodyH)
	}
	var frame []string
	frame = append(frame, headerLine, dividerLine)
	frame = append(frame, strings.Split(leftBox, "\n")...)
	frame = append(frame, footerLines...)
	return clampFrame(strings.Join(frame, "\n"), w, h)
}

func (m *BoardModel) renderMinimalLeftHeaderLine(width int) string {
	dot := styleMuted.Render("○")
	titleStyle := styleTitleMuted
	if m.paneFocused {
		dot = styleTitleFocused.Render("●")
		titleStyle = styleTitleFocused
	}
	btnCollapseLeft := styleMuted.Render("[◧]")
	if m.paneFocused {
		btnCollapseLeft = styleHeaderMeta.Render("[◧]")
	}
	collapseLeftW := visWidth(btnCollapseLeft)

	leftLabel := "项目"
	if !m.opts.WorkspaceMode && strings.TrimSpace(m.status.Session.Name) != "" {
		leftLabel = truncateANSI(m.status.Session.Name, maxInt(6, width-20))
	}
	leftTitle := btnCollapseLeft + " " + dot + " " + titleStyle.Render(leftLabel)

	btnAdd := styleFooterKey.Render("[+]")
	btnSet := styleMuted.Render("[⚙]")
	btnHelp := styleMuted.Render("[?]")
	if m.paneFocused {
		btnSet = styleHeaderMeta.Render("[⚙]")
		btnHelp = styleHeaderMeta.Render("[?]")
	}
	addW := visWidth(btnAdd)
	setW := visWidth(btnSet)
	helpW := visWidth(btnHelp)

	rightBtns := btnAdd + " " + btnSet + " " + btnHelp
	rightW := addW + 1 + setW + 1 + helpW
	restoreRightW := 0
	if m.rightSidebarCollapsed {
		btnRestoreRight := styleFooterKey.Render("[◨]")
		restoreRightW = visWidth(btnRestoreRight)
		rightBtns += " " + btnRestoreRight
		rightW += 1 + restoreRightW
	}

	leftW := visWidth(leftTitle)

	// Transient toast in the free gap when a recent notice exists (auto-expires after 3s / 5s for errors).
	midNotice := ""
	if m.notice != "" {
		ttl := 3 * time.Second
		if m.noticeIsErr {
			ttl = 5 * time.Second
		}
		if m.noticeAt.IsZero() || time.Since(m.noticeAt) <= ttl {
			availMid := width - leftW - rightW - 2
			if availMid >= 6 {
				if m.noticeIsErr {
					midNotice = styleError.Render(truncateANSI("✗"+m.notice, availMid))
				} else {
					midNotice = styleOK.Render(truncateANSI("·"+m.notice, availMid))
				}
			}
		}
	}

	var line string
	btnStartX := width - rightW
	if btnStartX < leftW+1 {
		btnStartX = leftW + 1
	}
	if midNotice != "" {
		midW := visWidth(midNotice)
		gap := width - leftW - 1 - midW - rightW
		if gap < 1 {
			gap = 1
		}
		btnStartX = leftW + 1 + midW + gap
		line = leftTitle + " " + midNotice + strings.Repeat(" ", gap) + rightBtns
	} else {
		gap := width - leftW - rightW
		if gap < 1 {
			gap = 1
		}
		btnStartX = leftW + gap
		line = leftTitle + strings.Repeat(" ", gap) + rightBtns
	}

	hits := []hitRegion{
		{id: "collapse_left", start: 0, end: collapseLeftW},
		{id: "add", start: btnStartX, end: btnStartX + addW},
		{id: "settings", start: btnStartX + addW + 1, end: btnStartX + addW + 1 + setW},
		{id: "help", start: btnStartX + addW + 1 + setW + 1, end: btnStartX + addW + 1 + setW + 1 + helpW},
	}
	if restoreRightW > 0 {
		rsStart := btnStartX + addW + 1 + setW + 1 + helpW + 1
		hits = append(hits, hitRegion{id: "restore_right", start: rsStart, end: rsStart + restoreRightW})
	}
	m.leftActionHits = hits
	return padRightANSI(line, width)
}

func (m *BoardModel) renderCockpitRightView(w, h int) string {
	m.focusPane = focusRight
	contentW := maxInt(10, w)

	tabRow := m.renderMinimalRightTabBarLine(contentW)
	dividerLine := padRightANSI(styleDivider.Render(strings.Repeat("─", contentW)), contentW)

	// Zero permanent bottom shortcut rows and zero pinned 2-line Git card.
	var footerLines []string
	if m.confirmDel != nil || m.cmdBarActive {
		footerLines = m.renderBottomBarLines(contentW, false)
	}

	bodyH := h - 2 - len(footerLines)
	if bodyH < 3 {
		bodyH = 3
	}
	rightBox := m.renderRightBox(contentW, bodyH)
	var frame []string
	frame = append(frame, tabRow, dividerLine)
	frame = append(frame, strings.Split(rightBox, "\n")...)
	frame = append(frame, footerLines...)
	return clampFrame(strings.Join(frame, "\n"), w, h)
}

func (m *BoardModel) renderMinimalRightTabBarLine(width int) string {
	dot := styleMuted.Render("○")
	if m.paneFocused {
		dot = styleTitleFocused.Render("●")
	}

	gitCount := totalGitDirtyCount(m.gitCtx)
	gitLabel := "Git"
	if gitCount > 0 {
		gitLabel = fmt.Sprintf("Git(%d)", gitCount)
	}
	boardLabel := "看板"
	if len(m.posts) > 0 {
		boardLabel = fmt.Sprintf("看板(%d)", len(m.posts))
	}

	type tabSpec struct {
		id    string
		tab   rightTab
		label string
	}
	specs := []tabSpec{
		{id: "files", tab: tabFiles, label: "文件"},
		{id: "git", tab: tabGit, label: gitLabel},
		{id: "board", tab: tabBoard, label: boardLabel},
		{id: "live", tab: tabLive, label: "动态"},
	}

	var sb strings.Builder
	hits := make([]hitRegion, 0, len(specs)+2)
	cursorX := 0

	if m.leftSidebarCollapsed {
		btnRestoreLeft := styleFooterKey.Render("[◧]")
		rw := visWidth(btnRestoreLeft)
		hits = append(hits, hitRegion{id: "restore_left", start: cursorX, end: cursorX + rw})
		sb.WriteString(btnRestoreLeft)
		sb.WriteString(" ")
		cursorX += rw + 1
	}

	sb.WriteString(dot)
	sb.WriteString(" ")
	cursorX += visWidth(dot) + 1

	for i, sp := range specs {
		if i > 0 {
			sb.WriteString(" ")
			cursorX++
		}
		var seg string
		if m.activeTab == sp.tab {
			seg = styleTabActive.Render(sp.label)
		} else {
			seg = styleTabInactive.Render(sp.label)
		}
		segW := visWidth(seg)
		hits = append(hits, hitRegion{
			id:    sp.id,
			start: cursorX,
			end:   cursorX + segW,
		})
		sb.WriteString(seg)
		cursorX += segW
	}

	btnCollapseRight := styleMuted.Render("[◨]")
	if m.paneFocused {
		btnCollapseRight = styleHeaderMeta.Render("[◨]")
	}
	crW := visWidth(btnCollapseRight)
	if gap := width - cursorX - crW; gap >= 1 {
		sb.WriteString(strings.Repeat(" ", gap))
		cursorX += gap
	} else {
		sb.WriteString(" ")
		cursorX++
	}
	hits = append(hits, hitRegion{id: "collapse_right", start: cursorX, end: cursorX + crW})
	sb.WriteString(btnCollapseRight)

	m.rightTabHits = hits
	return padRightANSI(sb.String(), width)
}

func (m *BoardModel) renderCockpitCenterPlaceholderView(w, h int) string {
	// Highest priority: whenever a file/diff preview is open, ALWAYS keep showing it
	// regardless of where the left sidebar cursor moves (member, +Add, PLAN, Session, or Project).
	if m.filePreview != nil || m.filePreviewErr != "" || strings.TrimSpace(m.previewPath) != "" {
		return clampFrame(renderCenterCodeViewerBox(m, w, h), w, h)
	}

	innerW := m.surfaceInnerWidth(w)
	if m.isPlanSelected() {
		return clampFrame(renderPlanDetailBox(m, w, h, innerW, maxInt(1, h-2), true), w, h)
	}

	// Center multi-tab header strip
	agentTab := styleTabActive.Render("[a] Agent CLI")
	shellTab := styleTabInactive.Render("[T] Shell 终端")
	fileTab := styleTabInactive.Render("[f] 代码 / Diff")
	if m.centerMode == "shell" {
		agentTab = styleTabInactive.Render("[a] Agent CLI")
		shellTab = styleTabActive.Render("[T] Shell 终端")
	}

	mem := m.currentMember()
	if mem == nil || m.isAddMemberSelected() {
		dir := m.activeWorkspaceDir()
		lines := []string{
			agentTab + " " + shellTab + " " + fileTab,
			styleDivider.Render(strings.Repeat("─", innerW)),
			"",
			styleMuted.Render(emptyOrDash(dir)),
			styleMuted.Render("[Enter] 启动 CLI · [T] Shell · [f] 代码/Diff · [Shift+←/→ 或 F1-F3] 切列 · [^K] 面板 · [^,] 设置"),
		}
		if h >= 12 {
			lines = append(lines, "", m.renderCompactStatusBarLine(innerW))
		}
		return clampFrame(m.renderSurface("中列工作区", false, lines, w, h), w, h)
	}

	modelStr := mem.Model
	if modelStr == "" {
		modelStr = "CLI 默认"
	}
	workDir := m.activeWorkspaceDir()
	isWorking := strings.EqualFold(strings.TrimSpace(mem.State), "working")

	var lines []string
	lines = append(lines,
		agentTab+" "+shellTab+" "+fileTab,
		styleDivider.Render(strings.Repeat("─", innerW)),
		"",
	)

	if isWorking {
		lines = append(lines,
			styleWarn.Render(fmt.Sprintf("@%s 正在后台执行中（按 Enter 实时跟随并自动切入原生 CLI）", mem.Name)),
			"",
			fmt.Sprintf("角色职责: %s  │  驱动: %s (%s)", mem.Role, mem.Driver, modelStr),
		)
		turnMeta := emptyOrDash(mem.StateReason)
		if strings.TrimSpace(mem.ActiveTurnID) != "" {
			turnMeta = "Turn " + mem.ActiveTurnID
		}
		lines = append(lines,
			fmt.Sprintf("当前状态: %s  │  轮次: %s", stateBadge(mem.State), turnMeta),
			fmt.Sprintf("真实目录: %s", workDir),
		)
		if m.gitCtx.IsGit {
			wtKind := "主工作树"
			if m.gitCtx.IsLinkedWorktree {
				wtKind = "独立 Linked Worktree"
			}
			lines = append(lines, fmt.Sprintf("Git 分支: ⎇ %s (%s)  │  变更: +%d ~%d ?%d",
				m.gitCtx.Branch, wtKind, m.gitCtx.StagedCount, m.gitCtx.ModifiedCount, m.gitCtx.UntrackedCount))
		}

		footerHints := []string{
			"",
			styleDivider.Render(strings.Repeat("─", innerW)),
			styleOK.Render("[Enter / a] 实时跟随并切入原生 " + mem.Driver + " CLI（Ctrl+X 可中断接管）"),
			styleMuted.Render("[T] Shell · [f] 代码/Diff · F1 左栏 / F2 中列 / F3 右栏"),
		}

		lines = append(lines,
			"",
			styleDivider.Render(strings.Repeat("─", innerW)),
			styleSectionTitle.Render("⚡ 最近后台执行动态"),
		)

		memberEvents := make([]store.TurnEvent, 0, len(m.liveEvents))
		for _, ev := range m.liveEvents {
			if ev.MemberName == "" || ev.MemberName == mem.Name {
				memberEvents = append(memberEvents, ev)
			}
		}

		innerH := maxInt(1, h-2)
		availEventRows := innerH - len(lines) - len(footerHints)
		if availEventRows < 2 {
			availEventRows = 2
		}
		if len(memberEvents) == 0 {
			lines = append(lines, styleMuted.Render("  等待后台无头执行推送 Thinking / Tool 实时事件..."))
		} else {
			start := 0
			if len(memberEvents) > availEventRows {
				start = len(memberEvents) - availEventRows
			}
			for _, ev := range memberEvents[start:] {
				lines = append(lines, formatCenterLiveEventLine(ev))
			}
		}

		lines = append(lines, footerHints...)
		return clampFrame(m.renderSurface("中列 · @"+mem.Name+" 后台执行中", false, lines, w, h), w, h)
	}

	isSlept := m.isMemberPaneSlept(m.sessionID, mem.Name)
	if isSlept {
		lines = append(lines,
			styleWarn.Render(fmt.Sprintf("💤 @%s 终端已空闲休眠释放内存 · 按 Enter 秒级 --resume 无损恢复", mem.Name)),
			"",
			styleMuted.Render(workDir),
			styleMuted.Render("[Enter / a] 唤醒原生 "+mem.Driver+" CLI · [T] Shell · [f] 代码/Diff · [^,] 设置"),
		)
		if h >= 12 {
			lines = append(lines, "", m.renderCompactStatusBarLine(innerW))
		}
		return clampFrame(m.renderSurface("中列 · @"+mem.Name, false, lines, w, h), w, h)
	}

	// Minimal non-preview view (no static onboarding/intro card): show live events if any, plus single-line dim shortcuts.
	lines = append(lines, styleMuted.Render(fmt.Sprintf("@%s (%s · %s) │ %s", mem.Name, mem.Driver, modelStr, workDir)))
	memberEvents := make([]store.TurnEvent, 0, len(m.liveEvents))
	for _, ev := range m.liveEvents {
		if ev.MemberName == "" || ev.MemberName == mem.Name {
			memberEvents = append(memberEvents, ev)
		}
	}
	if len(memberEvents) > 0 {
		maxRows := maxInt(2, h-10)
		start := 0
		if len(memberEvents) > maxRows {
			start = len(memberEvents) - maxRows
		}
		lines = append(lines, "")
		for _, ev := range memberEvents[start:] {
			lines = append(lines, formatCenterLiveEventLine(ev))
		}
	}
	lines = append(lines,
		"",
		styleMuted.Render("[Enter / a] 打开 "+mem.Driver+" CLI · [T] Shell · [f] 文件/Diff · [Shift+←/→ 或 F1-F3] 切列 · [^K] 面板 · [^,] 设置"),
	)
	if h >= 12 {
		lines = append(lines, "", m.renderCompactStatusBarLine(innerW))
	}
	return clampFrame(m.renderSurface("中列 · @"+mem.Name, false, lines, w, h), w, h)
}

func formatCenterLiveEventLine(ev store.TurnEvent) string {
	ts := "--:--:--"
	if ev.CreatedAt > 0 {
		ts = time.Unix(ev.CreatedAt, 0).Format("15:04:05")
	}
	var badge string
	switch strings.ToLower(strings.TrimSpace(ev.Kind)) {
	case "thinking":
		badge = styleMuted.Render("💭 THINK ")
	case "tool_call", "tool":
		badge = lipgloss.NewStyle().Foreground(colorAccent).Render("🔧 TOOL  ")
	case "tool_result":
		badge = styleOK.Render("✓ RESULT ")
	case "quota_halt":
		badge = styleWarn.Render("⚠ QUOTA  ")
	case "error", "failed":
		badge = styleError.Render("✗ ERROR  ")
	case "turn_start":
		badge = styleFooterKey.Render("▶ START  ")
	case "turn_end":
		badge = styleMuted.Render("■ END    ")
	default:
		badge = styleHeaderMeta.Render("📝 TEXT  ")
	}
	summary := firstNonEmptySingleLine(ev.Summary)
	if summary == "" {
		summary = firstNonEmptySingleLine(ev.Detail)
	}
	return fmt.Sprintf("  %s %s %s", styleMuted.Render(ts), badge, summary)
}

func firstNonEmptySingleLine(s string) string {
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	for _, line := range strings.Split(norm, "\n") {
		trimmed := strings.TrimSpace(strings.ReplaceAll(line, "\t", " "))
		if trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func isLikelyBinaryFilename(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, ext := range []string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".icns", ".ico", ".pdf", ".zip", ".tar", ".gz", ".exe", ".dll", ".so", ".dylib", ".db", ".sqlite", ".woff", ".woff2", ".ttf", ".otf"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// maybeAutoSelectDefaultCenterPreview lazily picks a meaningful default preview file on cold start
// (first git changed file in diff mode, else README.md / .hive.toml / first text file) so the center
// pane displays real code/diff rather than an empty onboarding card.
func (m *BoardModel) maybeAutoSelectDefaultCenterPreview() tea.Cmd {
	if !m.isCockpitCenter() || strings.TrimSpace(m.previewPath) != "" || m.filePreview != nil || m.filePreviewErr != "" {
		return nil
	}
	if cur := m.currentMember(); cur != nil {
		if strings.EqualFold(strings.TrimSpace(cur.State), "working") || m.isMemberPaneSlept(m.sessionID, cur.Name) {
			return nil
		}
	}
	if m.gitCtx.IsGit && len(m.gitCtx.ChangedFiles) > 0 && strings.TrimSpace(m.gitCtx.WorkDir) != "" {
		rel := strings.TrimSpace(m.gitCtx.ChangedFiles[0].Path)
		if rel != "" {
			m.previewRoot = m.gitCtx.WorkDir
			m.previewPath = rel
			m.previewMode = "diff"
			m.centerMode = "diff"
			return m.loadFilePreviewCmd(m.gitCtx.WorkDir, rel, "diff")
		}
	}
	if m.fileTree == nil {
		return nil
	}
	rows := m.fileTree.VisibleRows()
	var readmeRel, hiveTOMLRel, firstTextRel string
	for _, r := range rows {
		if r.IsDir || r.Truncated || strings.TrimSpace(r.RelPath) == "" {
			continue
		}
		lowerName := strings.ToLower(strings.TrimSpace(r.Name))
		if lowerName == "readme.md" && readmeRel == "" {
			readmeRel = r.RelPath
		} else if lowerName == ".hive.toml" && hiveTOMLRel == "" {
			hiveTOMLRel = r.RelPath
		} else if firstTextRel == "" && !isLikelyBinaryFilename(r.Name) {
			firstTextRel = r.RelPath
		}
	}
	pick := readmeRel
	if pick == "" {
		pick = hiveTOMLRel
	}
	if pick == "" {
		pick = firstTextRel
	}
	if pick == "" {
		return nil
	}
	root := m.fileTree.Root()
	m.previewRoot = root
	m.previewPath = pick
	m.previewMode = "file"
	m.centerMode = "file"
	return m.loadFilePreviewCmd(root, pick, "file")
}
