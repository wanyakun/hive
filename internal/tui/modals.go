package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/wanyakun/hive/internal/bootstrap"
	"github.com/wanyakun/hive/internal/cockpit"
	"github.com/wanyakun/hive/internal/fsview"
	"github.com/wanyakun/hive/internal/worktree"
)

type modalKind int

const (
	modalNone modalKind = iota
	modalLaunchpad
	modalSessionPicker
	modalQuickSteer
	modalSwitchModel
	modalRenameMember
	modalEditPlan
	modalAddWorker
	modalMemberMenu
	modalSessionMenu
	modalProjectMenu
	modalAddProject
	modalThemePicker
	modalQuickPalette
	modalSettings
	modalHelp
	modalConfirmQuitAll
	modalConfirmDeleteProject
)

type memberMenuItem struct {
	id    string
	label string
}

type paletteItem struct {
	kind       string // "session" | "member" | "file" | "theme" | "action"
	badge      string
	label      string
	detail     string
	sessionID  string
	memberName string
	repoRoot   string
	relPath    string
	themeID    string
	actionID   string
}

var (
	launchDriverChoices = []string{"agy", "codex"}
	launchDriverLabels  = []string{"agy (Antigravity)", "codex (OpenAI Codex)"}

	addRoleChoices      = []string{"worker", "verifier", "monitor"}
	addRoleLabels       = []string{"worker 开发", "verifier 评审", "monitor 巡检"}
	addRoleDefaultNames = []string{"coder", "verifier", "monitor"}

	addDriverChoices    = []string{"codex", "agy"}
	addWorkspaceChoices = []string{"inherit", "worktree", "external", "readonly"}
	addWorkspaceLabels  = []string{"inherit 原地目录", "worktree 独立分支", "external 已有目录", "readonly 只读"}
)

func newTextInput(placeholder string) textinput.Model {
	ti := textinput.New()
	ti.Placeholder = placeholder
	ti.CharLimit = 256
	ti.Width = 40
	return ti
}

func truncateRunesByDisplayWidth(s string, maxCols int) string {
	if maxCols <= 0 || s == "" {
		return ""
	}
	var sb strings.Builder
	cols := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if rw <= 0 {
			rw = 1
		}
		if cols+rw > maxCols {
			break
		}
		sb.WriteRune(r)
		cols += rw
	}
	return sb.String()
}

// renderSafeTextInput works around bubbles@v0.20.0 textinput.placeholderView() bug where
// `p[1:lipgloss.Width(p)]` panics with slice bounds out of range on double-width CJK placeholders
// whenever Width > 0 and Value() == "".
func renderSafeTextInput(ti textinput.Model) string {
	if ti.Value() == "" && ti.Placeholder != "" && ti.Width > 0 {
		safe := ti
		safe.Placeholder = truncateRunesByDisplayWidth(safe.Placeholder, safe.Width)
		safe.Width = 0
		return safe.View()
	}
	return ti.View()
}

func (m *BoardModel) openLaunchpadModal() {
	m.openLaunchpadModalForRepo("")
}

func (m *BoardModel) openLaunchpadModalForRepo(repoRoot string) {
	m.modal = modalLaunchpad
	m.launchTargetRepo = strings.TrimSpace(repoRoot)
	m.launchFocus = 0
	defaultName := m.nextAvailableSessionNameForRepo(m.launchModalRepoRoot())
	m.launchNameInput = newTextInput("输入 Session 名称（直接回车使用默认名）")
	m.launchNameInput.SetValue(defaultName)
	m.launchNameInput.CursorEnd()
	m.launchNameInput.Focus()
	m.launchAutoPrefilled = defaultName

	clis := m.supportedCLIChoices()
	m.launchDriverIdx = 0
	prefDrv := strings.ToLower(strings.TrimSpace(m.opts.DefaultDriver))
	if prefDrv != "" {
		for i, c := range clis {
			if c.ID == prefDrv {
				m.launchDriverIdx = i
				break
			}
		}
	}
	m.launchModelIdx = 0
	m.launchModelInput = newTextInput("自定义模型名（留空继承 CLI 默认）")
	m.launchModelInput.SetValue("")
	m.launchModelInput.Blur()
	m.launchActionIdx = 0 // 0: 创建并进入, 1: 创建并打开 @coord
}

func (m *BoardModel) launchModalRepoRoot() string {
	if strings.TrimSpace(m.launchTargetRepo) != "" {
		return m.launchTargetRepo
	}
	return m.effectiveRepoRoot()
}

func (m *BoardModel) openAddProjectModal() {
	m.modal = modalAddProject
	m.addProjWorktreeMode = false
	m.addProjBusy = false
	m.addProjFocus = 0
	m.addProjBranchModeIdx = 0
	m.addProjInitSubmodules = false
	m.addProjLinkShared = false
	m.addProjCandidateIdx = 0
	m.addProjBranchInfos = nil
	m.addProjBranchHint = ""
	m.input = newTextInput("输入路径（Tab 补全下钻 / · ↑↓ 选目录 · → 接受灰字补全）")
	m.input.SetValue("")
	m.input.Focus()
	m.pathCandidateIdx = 0
	m.refreshPathCompletion("")

	srcDefault := m.effectiveRepoRoot()
	parentDefault := ""
	if srcDefault != "" {
		parentDefault = filepath.Dir(srcDefault)
	}
	m.addProjSrcInput = newTextInput("源仓库或项目目录路径")
	m.addProjSrcInput.SetValue(srcDefault)
	m.addProjNameInput = newTextInput("新项目名称")
	m.addProjParentInput = newTextInput("新项目存放父目录")
	m.addProjParentInput.SetValue(parentDefault)
	m.addProjTargetInput = newTextInput("目标分支名称")
	m.addProjBaseInput = newTextInput("留空默认使用各来源仓库当前分支")
}

func (m *BoardModel) collectAddProjCandidateBranches() []string {
	seen := make(map[string]bool)
	var out []string
	for _, info := range m.addProjBranchInfos {
		if !info.IsGit {
			continue
		}
		for _, b := range info.LocalBranches {
			if b != "" && !seen[b] {
				seen[b] = true
				out = append(out, b)
			}
		}
		for _, r := range info.RemoteBranches {
			short := r
			if idx := strings.Index(r, "/"); idx > 0 && idx+1 < len(r) {
				short = r[idx+1:]
			}
			if short != "" && !seen[short] {
				seen[short] = true
				out = append(out, short)
			}
		}
	}
	return out
}

func (m *BoardModel) openConfirmDeleteProjectModal(repoRoot string) tea.Cmd {
	norm := normalizeProjectDir(repoRoot)
	wtInfo := worktree.DetectProjectLinkedWorktreesFast(norm)
	m.delProjRoot = norm
	m.delProjName = filepath.Base(norm)
	m.delProjCleanWT = false
	m.delProjWTInfo = wtInfo
	m.delProjChecking = wtInfo.HasWorktrees()
	m.delProjFocus = 0
	m.modal = modalConfirmDeleteProject
	if !wtInfo.HasWorktrees() {
		return nil
	}
	infoCopy := wtInfo
	return func() tea.Msg {
		worktree.PopulateWorktreeDirtyParallel(&infoCopy)
		return delProjDirtyLoadedMsg{repoRoot: norm, info: infoCopy}
	}
}

func (m *BoardModel) syncAddProjWorktreeFocus() {
	m.addProjSrcInput.Blur()
	m.addProjNameInput.Blur()
	m.addProjParentInput.Blur()
	m.addProjTargetInput.Blur()
	m.addProjBaseInput.Blur()
	switch m.addProjFocus {
	case 0:
		m.addProjSrcInput.Focus()
	case 1:
		m.addProjNameInput.Focus()
	case 2:
		m.addProjParentInput.Focus()
	case 4:
		m.addProjTargetInput.Focus()
	case 5:
		m.addProjBaseInput.Focus()
	}
}

func (m *BoardModel) openThemePickerModal() {
	m.modal = modalThemePicker
	m.themePrevID = m.themeID
	themes := AllThemes()
	m.themePickerIdx = 0
	for i, th := range themes {
		if th.ID == m.themeID {
			m.themePickerIdx = i
			break
		}
	}
}

func (m *BoardModel) openQuickPaletteModal() {
	m.modal = modalQuickPalette
	m.paletteInput = newTextInput("搜索 Session / @成员 / 文件 / 主题 / 命令...")
	m.paletteInput.SetValue("")
	m.paletteInput.Focus()
	m.paletteIdx = 0
	// Preload bounded workspace files so filtering is instant.
	m.paletteFiles = nil
	if root := m.activeWorkspaceDir(); root != "" {
		if hits, err := fsview.SearchFiles(root, "", 120); err == nil {
			m.paletteFiles = hits
		}
	}
	m.rebuildPaletteItems()
}

func (m *BoardModel) rebuildPaletteItems() {
	rawQ := strings.ToLower(strings.TrimSpace(m.paletteInput.Value()))
	onlyKind := ""
	q := rawQ
	if len(rawQ) > 0 {
		switch rawQ[0] {
		case '>':
			onlyKind = "action"
			q = strings.TrimSpace(rawQ[1:])
		case '@':
			onlyKind = "member"
			q = strings.TrimSpace(rawQ[1:])
		case '#':
			onlyKind = "session"
			q = strings.TrimSpace(rawQ[1:])
		case ':':
			onlyKind = "file"
			q = strings.TrimSpace(rawQ[1:])
		}
	}
	allowKind := func(k string) bool {
		if onlyKind == "" {
			return true
		}
		if onlyKind == "action" && k == "theme" {
			return true
		}
		return onlyKind == k
	}
	match := func(parts ...string) bool {
		if q == "" {
			return true
		}
		joined := strings.ToLower(strings.Join(parts, " "))
		if strings.Contains(joined, q) {
			return true
		}
		qi := 0
		for i := 0; i < len(joined) && qi < len(q); i++ {
			if joined[i] == q[qi] {
				qi++
			}
		}
		return qi == len(q)
	}

	var items []paletteItem

	// 1. Sessions (cross-project 0ms jump)
	if allowKind("session") {
		for _, s := range m.sessions {
			proj := filepath.Base(s.RepoRoot)
			if match("session", s.Name, s.ID, proj, s.Phase) {
				items = append(items, paletteItem{
					kind:      "session",
					badge:     "SESS",
					label:     fmt.Sprintf("%s (%s)", s.Name, proj),
					detail:    fmt.Sprintf("[%s · %d角色 · #%d]", emptyOrDash(s.Phase), s.MemberCount, s.LatestSeq),
					sessionID: s.ID,
					repoRoot:  s.RepoRoot,
				})
			}
		}
	}

	// 2. Team members (current + cached expanded sessions)
	if allowKind("member") {
		seenMem := map[string]bool{}
		addMemberItems := func(sid string, members []storeMemberAlias) {
			for _, mem := range members {
				key := sid + ":" + mem.Name
				if seenMem[key] {
					continue
				}
				seenMem[key] = true
				if match("member", "@"+mem.Name, mem.Role, mem.Driver, mem.BranchName) {
					items = append(items, paletteItem{
						kind:       "member",
						badge:      "ROLE",
						label:      fmt.Sprintf("@%s (%s/%s)", mem.Name, mem.Role, mem.Driver),
						detail:     strings.TrimSpace(mem.State + " " + mem.BranchName),
						sessionID:  sid,
						memberName: mem.Name,
					})
				}
			}
		}
		if m.sessionID != "" {
			addMemberItems(m.sessionID, m.status.Members)
		}
		for sid, st := range m.sessionStatuses {
			addMemberItems(sid, st.Members)
		}
	}

	// 3. Quick actions
	if allowKind("action") {
		actions := []paletteItem{
			{kind: "action", badge: "ACT", label: "打开当前角色 Shell 终端 (T)", detail: m.activeWorkspaceDir(), actionID: "open_shell"},
			{kind: "action", badge: "ACT", label: "新建 Hive Session (N)", detail: m.effectiveRepoRoot(), actionID: "new_session"},
			{kind: "action", badge: "ACT", label: "添加项目目录（0 强制 Worktree）", detail: "注册任意文件夹到左栏", actionID: "add_project"},
			{kind: "action", badge: "ACT", label: "切换配色主题 (Ctrl+T)", detail: "当前: " + ThemeByID(m.themeID).Name, actionID: "theme_picker"},
			{kind: "action", badge: "ACT", label: "打开设置中心 (Ctrl+, / /settings)", detail: "主题 / L0 内存·Swap·磁盘阈值 / 空闲休眠", actionID: "open_settings"},
			{kind: "action", badge: "ACT", label: "系统介绍与快捷键中心 (?)", detail: "三层模型 / 全部快捷键 / 本机已检出 CLI", actionID: "open_help"},
			{kind: "action", badge: "ACT", label: "切至右栏 [1] 实时动态", detail: "Live Stream", actionID: "tab_live"},
			{kind: "action", badge: "ACT", label: "切至右栏 [2] 协作留言板", detail: "Board", actionID: "tab_board"},
			{kind: "action", badge: "ACT", label: "切至右栏 [3] Git 工作区", detail: "Git Status & Diff", actionID: "tab_git"},
			{kind: "action", badge: "ACT", label: "切至右栏 [4] 工作区文件树", detail: "File Tree", actionID: "tab_files"},
			{kind: "action", badge: "ACT", label: "编辑全局计划 (PLAN)", detail: "更新目标与说明", actionID: "edit_plan"},
			{kind: "action", badge: "ACT", label: "折叠 / 展开左栏导航 ([ / Option+[)", detail: "聚焦中列工作区", actionID: "toggle_left"},
			{kind: "action", badge: "ACT", label: "折叠 / 展开右栏监控台 (] / z / Option+])", detail: "放大中列工作区", actionID: "toggle_right"},
		}
		for _, a := range actions {
			if match(a.label, a.detail, a.actionID) {
				items = append(items, a)
			}
		}
	}

	// 4. Built-in themes
	if allowKind("theme") {
		for _, th := range AllThemes() {
			if match("theme", "主题", th.ID, th.Name) {
				curMark := ""
				if th.ID == m.themeID {
					curMark = " (当前)"
				}
				items = append(items, paletteItem{
					kind:    "theme",
					badge:   "THEME",
					label:   "主题: " + th.Name + curMark,
					detail:  th.ID,
					themeID: th.ID,
				})
			}
		}
	}

	// 5. Workspace files (from fsview)
	if allowKind("file") {
		rootDir := m.activeWorkspaceDir()
		fileCount := 0
		for _, f := range m.paletteFiles {
			if match("file", f.RelPath, f.Name) {
				items = append(items, paletteItem{
					kind:     "file",
					badge:    "FILE",
					label:    f.RelPath,
					detail:   fsview.FormatByteSize(f.Size),
					repoRoot: rootDir,
					relPath:  f.RelPath,
				})
				fileCount++
				if fileCount >= 18 {
					break
				}
			}
		}
	}

	m.paletteItems = items
	if m.paletteIdx >= len(items) {
		m.paletteIdx = maxInt(0, len(items)-1)
	}
}

func (m *BoardModel) openQuickSteerModal() {
	mem := m.currentMember()
	target := "coord"
	if mem != nil {
		target = mem.Name
	}
	m.modal = modalQuickSteer
	m.input = newTextInput(fmt.Sprintf("向 @%s 发送插话指令...", target))
	m.input.Focus()
}

func (m *BoardModel) openSwitchModelModal() {
	mem := m.currentMember()
	if mem == nil {
		return
	}
	m.modal = modalSwitchModel
	choices := m.modelChoicesForDriver(mem.Driver)
	m.input = newTextInput("输入自定义模型名（留空继承 CLI 默认）")
	curModel := strings.TrimSpace(mem.Model)
	m.switchModelIdx = 0
	m.switchModelCustom = false
	if curModel != "" {
		matched := false
		for i, ch := range choices {
			if ch.value == curModel {
				m.switchModelIdx = i
				matched = true
				break
			}
		}
		if !matched {
			m.switchModelIdx = len(choices) - 1
			m.switchModelCustom = true
			m.input.SetValue(curModel)
			m.input.CursorEnd()
		}
	}
	if m.switchModelCustom {
		m.input.Focus()
	} else {
		m.input.Blur()
	}
}

func (m *BoardModel) openRenameMemberModal() {
	mem := m.currentMember()
	if mem == nil || mem.Role == "coordinator" {
		return
	}
	m.modal = modalRenameMember
	m.input = newTextInput("输入新角色名称（如 coder-5m / verifier），原生会话与写锁自动保留")
	m.input.SetValue(mem.Name)
	m.input.CursorEnd()
	m.input.Focus()
}

func (m *BoardModel) openEditPlanModal() {
	spec := m.parseCurrentPlan()
	m.modal = modalEditPlan
	m.planFocus = 0

	m.planGoalInput = newTextInput("输入全局目标")
	m.planGoalInput.CharLimit = 512
	m.planGoalInput.SetValue(spec.GoalTitle)
	m.planGoalInput.CursorEnd()
	m.planGoalInput.Focus()

	m.planLineInput = newTextInput("输入阶段说明")
	m.planLineInput.CharLimit = 1024
	m.planLineInput.SetValue(spec.GoalLine)
	m.planLineInput.CursorEnd()
	m.planLineInput.Blur()
}

func (m *BoardModel) syncEditPlanFocus() {
	if m.planFocus == 0 {
		m.planGoalInput.Focus()
		m.planLineInput.Blur()
	} else {
		m.planGoalInput.Blur()
		m.planLineInput.Focus()
	}
}

func (m *BoardModel) openAddWorkerModal() {
	m.modal = modalAddWorker
	m.addFocus = 0
	m.addRoleIdx = 0
	clis := m.supportedCLIChoices()
	m.addDriverIdx = 0
	for i, c := range clis {
		if c.ID == "codex" && c.Installed {
			m.addDriverIdx = i
			break
		}
	}
	m.addModelIdx = 0
	m.addWorkspaceIdx = 0

	defaultName := m.nextAvailableMemberName(addRoleDefaultNames[0])
	m.addNameInput = newTextInput("角色名称（如 coder / verifier）")
	m.addNameInput.SetValue(defaultName)
	m.addNameInput.CursorEnd()
	m.addNameInput.Blur()
	m.addAutoPrefilled = defaultName

	m.addModelInput = newTextInput("自定义模型名（留空继承默认）")
	m.addModelInput.SetValue("")
	m.addModelInput.Blur()

	m.addPathInput = newTextInput("外部目录路径（Tab 补全下钻 /）")
	m.addPathInput.SetValue("")
	m.addPathInput.Blur()
	m.pathCandidateIdx = 0
	m.refreshPathCompletion("")
}

func (m *BoardModel) openMemberMenuModal() {
	mem := m.currentMember()
	if mem == nil {
		return
	}

	var items []memberMenuItem
	inCockpit := m.isCockpitLeft()
	if isRetiredMember(*mem) && mem.Role != "coordinator" {
		items = []memberMenuItem{
			{id: "remove", label: "🗑 清理该已退役角色记录并回收 Worktree"},
		}
	} else if mem.Role == "coordinator" {
		if inCockpit {
			items = []memberMenuItem{
				{id: "open_split", label: "🖥 在中间列打开 / 聚焦 @coord 原生 CLI"},
				{id: "open_shell", label: "⌨ 在中间列打开当前目录 Shell 终端 (T)"},
				{id: "open_files", label: "📄 在中间列打开文件 / 代码阅读视图 (f)"},
				{id: "zoom_split", label: "🔍 收起 / 展开最右侧监控栏 (z)"},
				{id: "steer", label: "💬 向 @coord 发送插话留言 (HUMAN_STEER)"},
				{id: "model", label: "⚙ 切换 @coord 模型（保留上下文）"},
				{id: "close_pane", label: "✕ 关闭中间列 @coord 终端（历史已存，下次自动续接）"},
			}
		} else {
			items = []memberMenuItem{
				{id: "open_split", label: "🖥 右侧分屏打开 / 聚焦 @coord 对话"},
				{id: "open_tab", label: "🗂 在独立新 Tab 打开 @coord 对话"},
				{id: "zoom_split", label: "🔍 暂时隐藏 / 展开右侧分屏（后台保活不退出）"},
				{id: "steer", label: "💬 向 @coord 发送插话留言 (HUMAN_STEER)"},
				{id: "model", label: "⚙ 切换 @coord 模型（保留上下文）"},
				{id: "close_pane", label: "✕ 关闭 @coord 分屏窗口（历史已存，下次自动续接）"},
			}
		}
	} else {
		pauseLabel := "⏸ 暂停自动唤醒 (hibernated · 仅人工对话)"
		if mem.State == "hibernated" || mem.State == "failed" {
			pauseLabel = "▶ 恢复自动唤醒 (waiting)"
		}
		if inCockpit {
			items = []memberMenuItem{
				{id: "open_split", label: fmt.Sprintf("🖥 在中间列打开 / 聚焦 @%s 原生 CLI（共驾）", mem.Name)},
				{id: "open_shell", label: fmt.Sprintf("⌨ 在中间列打开 @%s 真实目录 Shell 终端 (T)", mem.Name)},
				{id: "open_files", label: fmt.Sprintf("📄 在中间列浏览 @%s 工作区文件与 Diff (f)", mem.Name)},
				{id: "zoom_split", label: "🔍 收起 / 展开最右侧监控栏 (z)"},
				{id: "steer", label: "💬 发送插话指令 (HUMAN_STEER)"},
			}
		} else {
			items = []memberMenuItem{
				{id: "open_split", label: fmt.Sprintf("🖥 右侧分屏打开 @%s 原生会话（共驾·不打断自动唤醒）", mem.Name)},
				{id: "open_tab", label: fmt.Sprintf("🗂 在独立新 Tab 打开 @%s 原生会话（共驾）", mem.Name)},
				{id: "zoom_split", label: "🔍 暂时隐藏 / 展开右侧分屏（后台保活不退出）"},
				{id: "steer", label: "💬 发送插话指令 (HUMAN_STEER)"},
			}
		}
		if mem.Role == "worker" || mem.Role == "verifier" {
			items = append(items, memberMenuItem{id: "lock", label: fmt.Sprintf("🔒 将代码写锁移交给 @%s", mem.Name)})
		}
		closeLabel := fmt.Sprintf("✕ 关闭 @%s 的分屏窗口", mem.Name)
		if inCockpit {
			closeLabel = fmt.Sprintf("✕ 关闭中间列 @%s 交互终端 (w)", mem.Name)
		}
		items = append(items,
			memberMenuItem{id: "pause", label: pauseLabel},
			memberMenuItem{id: "model", label: "⚙ 切换模型（保留上下文）"},
			memberMenuItem{id: "rename", label: "✏ 重命名该角色（保留原生会话与写锁）"},
			memberMenuItem{id: "close_pane", label: closeLabel},
			memberMenuItem{id: "remove", label: "🗑 移除该角色并回收 Worktree"},
		)
	}

	m.memberMenuTarget = mem.Name
	m.memberMenuItems = items
	m.memberMenuIdx = 0
	m.modal = modalMemberMenu
}

func (m *BoardModel) openSessionMenuModal(node treeNode) {
	name := node.sessionID
	if node.session != nil && node.session.Name != "" {
		name = node.session.Name
	}
	m.memberMenuTarget = name
	m.contextSessionID = node.sessionID
	m.contextRepoRoot = node.repoRoot
	m.memberMenuItems = []memberMenuItem{
		{id: "sess_toggle", label: "📂 展开 / 折叠成员列表"},
		{id: "sess_add_worker", label: "➕ 向此 Session 添加新角色"},
		{id: "sess_plan", label: "📋 编辑全局计划 (PLAN)"},
		{id: "sess_shell", label: "⌨ 在此目录打开中列 Shell 终端 (T)"},
		{id: "sess_archive", label: "📦 归档此 Session（释放主树）"},
		{id: "sess_delete", label: "🗑 删除此 Session 及隔离 Worktree"},
	}
	m.memberMenuIdx = 0
	m.modal = modalSessionMenu
}

func (m *BoardModel) openProjectMenuModal(node treeNode) {
	m.memberMenuTarget = node.projectName
	m.contextRepoRoot = node.repoRoot
	m.memberMenuItems = []memberMenuItem{
		{id: "proj_new_sess", label: "➕ 在此项目目录新建 Hive Session (n)"},
		{id: "proj_shell", label: "⌨ 在此项目目录打开中列 Shell 终端 (T)"},
		{id: "proj_toggle", label: "📁 展开 / 折叠项目节点"},
		{id: "proj_remove", label: "✕ 从项目列表移除（不删除磁盘文件）"},
	}
	m.memberMenuIdx = 0
	m.modal = modalProjectMenu
}

func (m *BoardModel) syncAddWorkerFocus() {
	if m.addFocus == 3 {
		m.addNameInput.Focus()
	} else {
		m.addNameInput.Blur()
	}
	clis := m.supportedCLIChoices()
	drv := "codex"
	if m.addDriverIdx >= 0 && m.addDriverIdx < len(clis) {
		drv = clis[m.addDriverIdx].ID
	}
	choices := m.modelChoicesForDriver(drv)
	if m.addModelIdx >= len(choices) {
		m.addModelIdx = 0
	}
	if m.addFocus == 4 && len(choices) > 0 && choices[m.addModelIdx].value == customModelSentinel {
		m.addModelInput.Focus()
	} else {
		m.addModelInput.Blur()
	}
	if m.addFocus == 5 {
		m.addPathInput.Focus()
		m.refreshPathCompletion(m.addPathInput.Value())
	} else {
		m.addPathInput.Blur()
	}
}

func (m *BoardModel) syncLaunchpadFocus() {
	if m.launchFocus == 0 {
		m.launchNameInput.Focus()
	} else {
		m.launchNameInput.Blur()
	}
	clis := m.supportedCLIChoices()
	drv := "agy"
	if m.launchDriverIdx >= 0 && m.launchDriverIdx < len(clis) {
		drv = clis[m.launchDriverIdx].ID
	}
	choices := m.modelChoicesForDriver(drv)
	if m.launchModelIdx >= len(choices) {
		m.launchModelIdx = 0
	}
	if m.launchFocus == 2 && len(choices) > 0 && choices[m.launchModelIdx].value == customModelSentinel {
		m.launchModelInput.Focus()
	} else {
		m.launchModelInput.Blur()
	}
}

func (m *BoardModel) updateModal(msg tea.KeyMsg) tea.Cmd {
	key := msg.String()
	if key == "ctrl+c" {
		m.Close()
		return tea.Quit
	}
	if key == "esc" {
		if (m.modal == modalThemePicker || m.modal == modalSettings) && m.themePrevID != "" && m.themePrevID != m.themeID {
			ApplyTheme(m.themePrevID)
			m.themeID = m.themePrevID
		}
		if m.isPopupMode() {
			m.Close()
			return tea.Quit
		}
		m.modal = modalNone
		return nil
	}

	switch m.modal {
	case modalHelp:
		return m.updateHelpModal(msg)

	case modalSettings:
		return m.updateSettingsModal(msg)

	case modalQuickPalette:
		switch key {
		case "up", "ctrl+p":
			if m.paletteIdx > 0 {
				m.paletteIdx--
			}
			return nil
		case "down", "ctrl+n":
			if m.paletteIdx < len(m.paletteItems)-1 {
				m.paletteIdx++
			}
			return nil
		case "enter":
			if m.paletteIdx < 0 || m.paletteIdx >= len(m.paletteItems) {
				m.modal = modalNone
				return nil
			}
			chosen := m.paletteItems[m.paletteIdx]
			m.modal = modalNone
			return m.executePaletteItem(chosen)
		}
		var cmd tea.Cmd
		m.paletteInput, cmd = m.paletteInput.Update(msg)
		m.rebuildPaletteItems()
		return cmd

	case modalThemePicker:
		themes := AllThemes()
		switch key {
		case "up", "k":
			if m.themePickerIdx > 0 {
				m.themePickerIdx--
				m.themeID = ApplyTheme(themes[m.themePickerIdx].ID).ID
			}
			return nil
		case "down", "j":
			if m.themePickerIdx < len(themes)-1 {
				m.themePickerIdx++
				m.themeID = ApplyTheme(themes[m.themePickerIdx].ID).ID
			}
			return nil
		case "enter":
			chosen := themes[m.themePickerIdx]
			m.modal = modalNone
			return m.applyAndPersistThemeCmd(chosen.ID)
		}
		return nil

	case modalAddProject:
		if key == "ctrl+w" {
			m.addProjWorktreeMode = !m.addProjWorktreeMode
			if m.addProjWorktreeMode {
				m.addProjFocus = 1
				if strings.TrimSpace(m.addProjSrcInput.Value()) == "" {
					m.addProjFocus = 0
				}
				m.syncAddProjWorktreeFocus()
				if src := strings.TrimSpace(m.addProjSrcInput.Value()); src != "" {
					m.addProjBusy = true
					return m.inspectAddProjBranchesCmd(src, false)
				}
			} else {
				m.input.Focus()
			}
			return nil
		}
		if m.addProjWorktreeMode {
			if m.addProjBusy {
				return nil
			}
			switch key {
			case "ctrl+f":
				src := strings.TrimSpace(m.addProjSrcInput.Value())
				if src != "" {
					m.addProjBusy = true
					m.addProjBranchHint = "正在同步远端分支..."
					return m.inspectAddProjBranchesCmd(src, true)
				}
				return nil
			case "tab", "down":
				m.addProjFocus = (m.addProjFocus + 1) % 8
				m.syncAddProjWorktreeFocus()
				return nil
			case "shift+tab", "up":
				m.addProjFocus = (m.addProjFocus + 7) % 8
				m.syncAddProjWorktreeFocus()
				return nil
			case "ctrl+n", "ctrl+p":
				if m.addProjFocus == 4 && m.addProjBranchModeIdx == 1 {
					cands := m.collectAddProjCandidateBranches()
					if len(cands) > 0 {
						if key == "ctrl+n" {
							m.addProjCandidateIdx = (m.addProjCandidateIdx + 1) % len(cands)
						} else {
							m.addProjCandidateIdx = (m.addProjCandidateIdx + len(cands) - 1) % len(cands)
						}
						m.addProjTargetInput.SetValue(cands[m.addProjCandidateIdx])
						m.addProjTargetInput.CursorEnd()
					}
					return nil
				}
			case "left", "right", " ":
				if m.addProjFocus == 3 {
					m.addProjBranchModeIdx = (m.addProjBranchModeIdx + 1) % 2
					return nil
				}
				if m.addProjFocus == 6 {
					m.addProjInitSubmodules = !m.addProjInitSubmodules
					return nil
				}
				if m.addProjFocus == 7 {
					m.addProjLinkShared = !m.addProjLinkShared
					return nil
				}
			case "enter":
				if m.addProjFocus == 3 {
					m.addProjBranchModeIdx = (m.addProjBranchModeIdx + 1) % 2
					return nil
				}
				if m.addProjFocus == 6 {
					m.addProjInitSubmodules = !m.addProjInitSubmodules
					return nil
				}
				if m.addProjFocus == 7 {
					m.addProjLinkShared = !m.addProjLinkShared
					return nil
				}
				src := strings.TrimSpace(m.addProjSrcInput.Value())
				name := strings.TrimSpace(m.addProjNameInput.Value())
				parent := strings.TrimSpace(m.addProjParentInput.Value())
				target := strings.TrimSpace(m.addProjTargetInput.Value())
				baseRef := strings.TrimSpace(m.addProjBaseInput.Value())
				if src == "" || name == "" || parent == "" || target == "" {
					m.setNotice("请完整填写源仓库目录、新项目名称、存放目录与目标分支名称", true)
					return nil
				}
				action := "new_branch"
				if m.addProjBranchModeIdx == 1 {
					action = "checkout"
				}
				m.addProjBusy = true
				if !m.isPopupMode() {
					m.modal = modalNone
				}
				m.setNotice(fmt.Sprintf("正在后台为项目 %s 创建 Git Worktree...", name), false)
				return m.createWorktreeProjectCmd(
					src,
					name,
					parent,
					action,
					target,
					baseRef,
					m.addProjInitSubmodules,
					m.addProjLinkShared,
				)
			}
			var cmd tea.Cmd
			switch m.addProjFocus {
			case 0:
				m.addProjSrcInput, cmd = m.addProjSrcInput.Update(msg)
			case 1:
				m.addProjNameInput, cmd = m.addProjNameInput.Update(msg)
			case 2:
				m.addProjParentInput, cmd = m.addProjParentInput.Update(msg)
			case 4:
				m.addProjTargetInput, cmd = m.addProjTargetInput.Update(msg)
			case 5:
				m.addProjBaseInput, cmd = m.addProjBaseInput.Update(msg)
			}
			return cmd
		}
		switch key {
		case "up", "ctrl+p":
			if m.pathCandidateIdx > 0 {
				m.pathCandidateIdx--
			}
			return nil
		case "down", "ctrl+n":
			if m.pathCandidateIdx < len(m.pathCandidates)-1 {
				m.pathCandidateIdx++
			}
			return nil
		case "tab":
			if len(m.pathCandidates) > 0 {
				idx := m.pathCandidateIdx
				if idx < 0 || idx >= len(m.pathCandidates) {
					idx = 0
				}
				nextVal := ApplyPathCompletion(m.pathCandidates[idx], true)
				m.input.SetValue(nextVal)
				m.input.CursorEnd()
				m.pathCandidateIdx = 0
				m.refreshPathCompletion(nextVal)
			}
			return nil
		case "right":
			if m.input.Position() == len([]rune(m.input.Value())) && m.pathInlineSuffix != "" {
				nextVal := m.input.Value() + m.pathInlineSuffix
				m.input.SetValue(nextVal)
				m.input.CursorEnd()
				m.pathCandidateIdx = 0
				m.refreshPathCompletion(nextVal)
				return nil
			}
		case "enter":
			rawDir := strings.TrimSpace(m.input.Value())
			if rawDir == "" && len(m.pathCandidates) > 0 && m.pathCandidateIdx >= 0 && m.pathCandidateIdx < len(m.pathCandidates) {
				rawDir = m.pathCandidates[m.pathCandidateIdx]
			}
			if rawDir == "" {
				if m.isPopupMode() {
					m.Close()
					return tea.Quit
				}
				m.modal = modalNone
				return nil
			}
			if !m.isPopupMode() {
				m.modal = modalNone
			}
			return m.addProjectDirCmd(rawDir)
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		m.pathCandidateIdx = 0
		m.refreshPathCompletion(m.input.Value())
		return cmd

	case modalSessionMenu:
		switch key {
		case "up", "k":
			if m.memberMenuIdx > 0 {
				m.memberMenuIdx--
			}
			return nil
		case "down", "j":
			if m.memberMenuIdx < len(m.memberMenuItems)-1 {
				m.memberMenuIdx++
			}
			return nil
		case "enter":
			if m.memberMenuIdx < 0 || m.memberMenuIdx >= len(m.memberMenuItems) {
				m.modal = modalNone
				return nil
			}
			action := m.memberMenuItems[m.memberMenuIdx].id
			m.modal = modalNone
			return m.executeSessionMenuAction(action)
		}
		return nil

	case modalProjectMenu:
		switch key {
		case "up", "k":
			if m.memberMenuIdx > 0 {
				m.memberMenuIdx--
			}
			return nil
		case "down", "j":
			if m.memberMenuIdx < len(m.memberMenuItems)-1 {
				m.memberMenuIdx++
			}
			return nil
		case "enter":
			if m.memberMenuIdx < 0 || m.memberMenuIdx >= len(m.memberMenuItems) {
				m.modal = modalNone
				return nil
			}
			action := m.memberMenuItems[m.memberMenuIdx].id
			m.modal = modalNone
			return m.executeProjectMenuAction(action)
		}
		return nil

	case modalLaunchpad:
		clis := m.supportedCLIChoices()
		if m.launchDriverIdx >= len(clis) {
			m.launchDriverIdx = 0
		}
		drv := clis[m.launchDriverIdx].ID
		modelChoices := m.modelChoicesForDriver(drv)
		if m.launchModelIdx >= len(modelChoices) {
			m.launchModelIdx = 0
		}
		isCustomModel := m.launchFocus == 2 && len(modelChoices) > 0 && modelChoices[m.launchModelIdx].value == customModelSentinel

		switch key {
		case "tab", "down":
			m.launchFocus = (m.launchFocus + 1) % 4
			m.syncLaunchpadFocus()
			return nil
		case "shift+tab", "up":
			m.launchFocus = (m.launchFocus + 3) % 4
			m.syncLaunchpadFocus()
			return nil
		case "left":
			if m.launchFocus == 1 {
				m.launchDriverIdx = (m.launchDriverIdx + len(clis) - 1) % len(clis)
				m.launchModelIdx = 0
				m.syncLaunchpadFocus()
				return nil
			}
			if m.launchFocus == 2 && (!isCustomModel || m.launchModelInput.Position() == 0) {
				m.launchModelIdx = (m.launchModelIdx + len(modelChoices) - 1) % len(modelChoices)
				m.syncLaunchpadFocus()
				return nil
			}
			if m.launchFocus == 3 {
				m.launchActionIdx = (m.launchActionIdx + 1) % 2
				return nil
			}
		case "right", " ":
			if m.launchFocus == 1 {
				m.launchDriverIdx = (m.launchDriverIdx + 1) % len(clis)
				m.launchModelIdx = 0
				m.syncLaunchpadFocus()
				return nil
			}
			if m.launchFocus == 2 && (!isCustomModel || (key == "right" && m.launchModelInput.Position() == len([]rune(m.launchModelInput.Value())))) {
				m.launchModelIdx = (m.launchModelIdx + 1) % len(modelChoices)
				m.syncLaunchpadFocus()
				return nil
			}
			if m.launchFocus == 3 {
				m.launchActionIdx = (m.launchActionIdx + 1) % 2
				return nil
			}
		case "enter", "ctrl+o":
			targetRepo := m.launchModalRepoRoot()
			name := strings.TrimSpace(m.launchNameInput.Value())
			if name == "" {
				name = m.nextAvailableSessionNameForRepo(targetRepo)
			}
			chosenModel := modelChoices[m.launchModelIdx].value
			if chosenModel == customModelSentinel {
				chosenModel = strings.TrimSpace(m.launchModelInput.Value())
			}
			openCoord := key == "ctrl+o" || (m.launchFocus == 3 && m.launchActionIdx == 1)
			if !m.isPopupMode() {
				m.modal = modalNone
			}
			m.setNotice("正在创建 Hive Session...", false)
			return m.createSessionForRepoCmd(targetRepo, name, drv, chosenModel, openCoord)
		}
		if m.launchFocus == 0 {
			var cmd tea.Cmd
			m.launchNameInput, cmd = m.launchNameInput.Update(msg)
			return cmd
		}
		if isCustomModel {
			var cmd tea.Cmd
			m.launchModelInput, cmd = m.launchModelInput.Update(msg)
			return cmd
		}
		return nil

	case modalAddWorker:
		clis := m.supportedCLIChoices()
		if m.addDriverIdx >= len(clis) {
			m.addDriverIdx = 0
		}
		drv := clis[m.addDriverIdx].ID
		modelChoices := m.modelChoicesForDriver(drv)
		if m.addModelIdx >= len(modelChoices) {
			m.addModelIdx = 0
		}
		isCustomModel := m.addFocus == 4 && len(modelChoices) > 0 && modelChoices[m.addModelIdx].value == customModelSentinel
		totalFields := 5
		if addWorkspaceChoices[m.addWorkspaceIdx] == "external" {
			totalFields = 6
		}
		if m.addFocus == 5 {
			switch key {
			case "ctrl+p":
				if m.pathCandidateIdx > 0 {
					m.pathCandidateIdx--
				}
				return nil
			case "ctrl+n":
				if m.pathCandidateIdx < len(m.pathCandidates)-1 {
					m.pathCandidateIdx++
				}
				return nil
			case "tab":
				if len(m.pathCandidates) > 0 {
					idx := m.pathCandidateIdx
					if idx < 0 || idx >= len(m.pathCandidates) {
						idx = 0
					}
					nextVal := ApplyPathCompletion(m.pathCandidates[idx], true)
					m.addPathInput.SetValue(nextVal)
					m.addPathInput.CursorEnd()
					m.pathCandidateIdx = 0
					m.refreshPathCompletion(nextVal)
					return nil
				}
			case "right":
				if m.addPathInput.Position() == len([]rune(m.addPathInput.Value())) && m.pathInlineSuffix != "" {
					nextVal := m.addPathInput.Value() + m.pathInlineSuffix
					m.addPathInput.SetValue(nextVal)
					m.addPathInput.CursorEnd()
					m.pathCandidateIdx = 0
					m.refreshPathCompletion(nextVal)
					return nil
				}
			}
		}
		switch key {
		case "tab", "down":
			m.addFocus = (m.addFocus + 1) % totalFields
			m.syncAddWorkerFocus()
			return nil
		case "shift+tab", "up":
			m.addFocus = (m.addFocus + totalFields - 1) % totalFields
			m.syncAddWorkerFocus()
			return nil
		case "left":
			switch m.addFocus {
			case 0:
				m.addRoleIdx = (m.addRoleIdx + len(addRoleChoices) - 1) % len(addRoleChoices)
				m.maybeRefreshAutoMemberName()
				return nil
			case 1:
				m.addDriverIdx = (m.addDriverIdx + len(clis) - 1) % len(clis)
				m.addModelIdx = 0
				m.syncAddWorkerFocus()
				return nil
			case 2:
				m.addWorkspaceIdx = (m.addWorkspaceIdx + len(addWorkspaceChoices) - 1) % len(addWorkspaceChoices)
				if m.addFocus >= 5 && addWorkspaceChoices[m.addWorkspaceIdx] != "external" {
					m.addFocus = 2
				}
				m.syncAddWorkerFocus()
				return nil
			case 4:
				if !isCustomModel || m.addModelInput.Position() == 0 {
					m.addModelIdx = (m.addModelIdx + len(modelChoices) - 1) % len(modelChoices)
					m.syncAddWorkerFocus()
					return nil
				}
			}
		case "right", " ":
			switch m.addFocus {
			case 0:
				m.addRoleIdx = (m.addRoleIdx + 1) % len(addRoleChoices)
				m.maybeRefreshAutoMemberName()
				return nil
			case 1:
				m.addDriverIdx = (m.addDriverIdx + 1) % len(clis)
				m.addModelIdx = 0
				m.syncAddWorkerFocus()
				return nil
			case 2:
				m.addWorkspaceIdx = (m.addWorkspaceIdx + 1) % len(addWorkspaceChoices)
				if m.addFocus >= 5 && addWorkspaceChoices[m.addWorkspaceIdx] != "external" {
					m.addFocus = 2
				}
				m.syncAddWorkerFocus()
				return nil
			case 4:
				if !isCustomModel || (key == "right" && m.addModelInput.Position() == len([]rune(m.addModelInput.Value()))) {
					m.addModelIdx = (m.addModelIdx + 1) % len(modelChoices)
					m.syncAddWorkerFocus()
					return nil
				}
			}
		case "enter":
			name := strings.TrimSpace(strings.TrimPrefix(m.addNameInput.Value(), "@"))
			if name == "" {
				name = m.nextAvailableMemberName(addRoleDefaultNames[m.addRoleIdx])
			}
			role := addRoleChoices[m.addRoleIdx]
			ws := addWorkspaceChoices[m.addWorkspaceIdx]
			model := modelChoices[m.addModelIdx].value
			if model == customModelSentinel {
				model = strings.TrimSpace(m.addModelInput.Value())
			}
			extPath := ""
			if ws == "external" {
				extPath = strings.TrimSpace(m.addPathInput.Value())
			}
			if !m.isPopupMode() {
				m.modal = modalNone
			}
			m.setNotice(fmt.Sprintf("正在创建角色 @%s (%s/%s)...", name, role, drv), false)
			return m.addWorkerWithPathCmd(name, role, drv, ws, model, extPath)
		}
		if m.addFocus == 3 {
			var cmd tea.Cmd
			m.addNameInput, cmd = m.addNameInput.Update(msg)
			return cmd
		}
		if isCustomModel {
			var cmd tea.Cmd
			m.addModelInput, cmd = m.addModelInput.Update(msg)
			return cmd
		}
		if m.addFocus == 5 {
			var cmd tea.Cmd
			m.addPathInput, cmd = m.addPathInput.Update(msg)
			m.pathCandidateIdx = 0
			m.refreshPathCompletion(m.addPathInput.Value())
			return cmd
		}
		return nil

	case modalMemberMenu:
		switch key {
		case "up", "k":
			if m.memberMenuIdx > 0 {
				m.memberMenuIdx--
			}
			return nil
		case "down", "j":
			if m.memberMenuIdx < len(m.memberMenuItems)-1 {
				m.memberMenuIdx++
			}
			return nil
		case "enter":
			if m.memberMenuIdx < 0 || m.memberMenuIdx >= len(m.memberMenuItems) {
				m.modal = modalNone
				return nil
			}
			action := m.memberMenuItems[m.memberMenuIdx].id
			m.modal = modalNone
			return m.executeMemberMenuAction(action)
		}
		return nil

	case modalSessionPicker:
		totalRows := len(m.sessions) + 1
		switch key {
		case "q":
			m.modal = modalNone
			return nil
		case "n", "N":
			m.openLaunchpadModal()
			return nil
		case "up", "k":
			if m.pickerIdx > 0 {
				m.pickerIdx--
			}
		case "down", "j":
			if m.pickerIdx < totalRows-1 {
				m.pickerIdx++
			}
		case "enter":
			if m.pickerIdx == len(m.sessions) {
				m.openLaunchpadModal()
				return nil
			}
			if m.pickerIdx >= 0 && m.pickerIdx < len(m.sessions) {
				chosen := m.sessions[m.pickerIdx].ID
				m.modal = modalNone
				return m.enterSessionCmd(chosen, false)
			}
		}
		return nil

	case modalQuickSteer:
		if key == "enter" {
			text := strings.TrimSpace(m.input.Value())
			m.modal = modalNone
			if text == "" {
				return nil
			}
			target := "coord"
			if mem := m.currentMember(); mem != nil {
				target = mem.Name
			}
			return m.sendSteerCmd(target, text)
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return cmd

	case modalSwitchModel:
		mem := m.currentMember()
		drv := "agy"
		if mem != nil {
			drv = mem.Driver
		}
		choices := m.modelChoicesForDriver(drv)
		if m.switchModelIdx >= len(choices) {
			m.switchModelIdx = 0
		}
		switch key {
		case "up", "ctrl+p":
			if m.switchModelIdx > 0 {
				m.switchModelIdx--
			} else {
				m.switchModelIdx = len(choices) - 1
			}
			m.switchModelCustom = choices[m.switchModelIdx].value == customModelSentinel
			if m.switchModelCustom {
				m.input.Focus()
			} else {
				m.input.Blur()
			}
			return nil
		case "down", "ctrl+n":
			m.switchModelIdx = (m.switchModelIdx + 1) % len(choices)
			m.switchModelCustom = choices[m.switchModelIdx].value == customModelSentinel
			if m.switchModelCustom {
				m.input.Focus()
			} else {
				m.input.Blur()
			}
			return nil
		case "enter":
			if mem == nil {
				if m.isPopupMode() {
					m.Close()
					return tea.Quit
				}
				m.modal = modalNone
				return nil
			}
			modelName := choices[m.switchModelIdx].value
			if modelName == customModelSentinel {
				modelName = strings.TrimSpace(m.input.Value())
			}
			if !m.isPopupMode() {
				m.modal = modalNone
			}
			return m.switchModelCmd(mem.Name, modelName)
		}
		if m.switchModelCustom {
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return cmd
		}
		return nil

	case modalRenameMember:
		if key == "enter" {
			newName := strings.TrimSpace(strings.TrimPrefix(m.input.Value(), "@"))
			m.modal = modalNone
			mem := m.currentMember()
			if mem == nil || newName == "" || newName == mem.Name {
				return nil
			}
			return m.renameMemberCmd(mem.Name, newName)
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return cmd

	case modalEditPlan:
		switch key {
		case "tab", "down":
			m.planFocus = (m.planFocus + 1) % 2
			m.syncEditPlanFocus()
			return nil
		case "shift+tab", "up":
			m.planFocus = (m.planFocus + 1) % 2
			m.syncEditPlanFocus()
			return nil
		case "enter":
			goalTitle := strings.TrimSpace(m.planGoalInput.Value())
			goalLine := strings.TrimSpace(m.planLineInput.Value())
			m.modal = modalNone
			return m.updatePlanCmd(goalTitle, goalLine)
		}
		if m.planFocus == 0 {
			var cmd tea.Cmd
			m.planGoalInput, cmd = m.planGoalInput.Update(msg)
			return cmd
		}
		var cmd tea.Cmd
		m.planLineInput, cmd = m.planLineInput.Update(msg)
		return cmd

	case modalConfirmQuitAll:
		switch key {
		case "left", "h", "right", "l", "tab", "shift+tab":
			m.quitConfirmFocus = 1 - m.quitConfirmFocus
			return nil
		case "n", "N", "esc", "q":
			m.modal = modalNone
			m.setNotice("已取消完全退出", false)
			return nil
		case "y", "Y":
			m.modal = modalNone
			return m.executeQuitAllCmd()
		case "enter":
			if m.quitConfirmFocus == 1 {
				m.modal = modalNone
				return m.executeQuitAllCmd()
			}
			m.modal = modalNone
			m.setNotice("已取消完全退出", false)
			return nil
		}
		return nil

	case modalConfirmDeleteProject:
		switch key {
		case " ":
			if m.delProjWTInfo.HasWorktrees() {
				m.delProjCleanWT = !m.delProjCleanWT
			}
			return nil
		case "left", "h", "right", "l", "tab", "shift+tab":
			m.delProjFocus = 1 - m.delProjFocus
			return nil
		case "n", "N", "esc", "q":
			m.modal = modalNone
			m.setNotice("已取消移除项目", false)
			return nil
		case "y", "Y":
			root := m.delProjRoot
			clean := m.delProjCleanWT
			info := m.delProjWTInfo
			m.modal = modalNone
			return m.deleteProjectWithOptionsCmd(root, clean, info)
		case "enter":
			if m.delProjFocus == 1 {
				root := m.delProjRoot
				clean := m.delProjCleanWT
				info := m.delProjWTInfo
				m.modal = modalNone
				return m.deleteProjectWithOptionsCmd(root, clean, info)
			}
			m.modal = modalNone
			m.setNotice("已取消移除项目", false)
			return nil
		}
		return nil
	}

	return nil
}

func (m *BoardModel) openConfirmQuitAllModal() {
	m.modal = modalConfirmQuitAll
	m.quitConfirmFocus = 0
}

func (m *BoardModel) executeQuitAllCmd() tea.Cmd {
	if m.isCockpitLeft() || m.isCockpitRight() || m.isCockpitCenter() {
		tmuxSess := m.cockpitTmuxSession()
		return func() tea.Msg {
			_ = cockpit.WriteExitIntent(tmuxSess, "quit")
			_ = cockpit.StopWorkspace(tmuxSess)
			return nil
		}
	}
	m.Close()
	return tea.Quit
}

func (m *BoardModel) maybeRefreshAutoMemberName() {
	if m.addNameInput.Value() == m.addAutoPrefilled || strings.TrimSpace(m.addNameInput.Value()) == "" {
		fresh := m.nextAvailableMemberName(addRoleDefaultNames[m.addRoleIdx])
		m.addNameInput.SetValue(fresh)
		m.addNameInput.CursorEnd()
		m.addAutoPrefilled = fresh
	}
}

func (m *BoardModel) executeMemberMenuAction(action string) tea.Cmd {
	mem := m.currentMember()
	if mem == nil {
		return nil
	}
	switch action {
	case "steer":
		m.openQuickSteerModal()
		return nil
	case "open_split":
		return m.attachCurrentMemberWithLayoutCmd(bootstrap.LayoutSplit, false)
	case "open_shell":
		return m.activateShellInCenterCmd()
	case "open_files":
		return m.toggleCenterFileViewerCmd()
	case "open_tab":
		return m.attachCurrentMemberWithLayoutCmd(bootstrap.LayoutTab, false)
	case "zoom_split":
		return m.toggleSplitZoomCmd()
	case "close_pane":
		return m.closeCurrentMemberPaneCmd()
	case "lock":
		return m.transferLockCmd(mem.Name)
	case "pause":
		return m.togglePauseCmd(mem)
	case "model":
		return m.openSwitchModelAction()
	case "rename":
		m.openRenameMemberModal()
		return nil
	case "remove":
		m.confirmDel = &deleteTarget{kind: "worker", id: m.sessionID, name: mem.Name}
		return nil
	}
	return nil
}

func (m *BoardModel) executeSessionMenuAction(action string) tea.Cmd {
	sid := m.contextSessionID
	if sid == "" {
		sid = m.sessionID
	}
	switch action {
	case "sess_toggle":
		return m.toggleSessionExpandedCmd(sid)
	case "sess_add_worker":
		if sid != "" && sid != m.sessionID {
			m.switchActiveSessionInPlace(sid, "")
		}
		return m.openAddWorkerAction()
	case "sess_plan":
		if sid != "" && sid != m.sessionID {
			m.switchActiveSessionInPlace(sid, "")
		}
		m.openEditPlanModal()
		return nil
	case "sess_shell":
		return m.activateShellInCenterCmd()
	case "sess_archive":
		return m.archiveSessionCmd(sid, m.memberMenuTarget)
	case "sess_delete":
		m.confirmDel = &deleteTarget{kind: "session", id: sid, name: m.memberMenuTarget}
		return nil
	}
	return nil
}

func (m *BoardModel) executeProjectMenuAction(action string) tea.Cmd {
	repo := m.contextRepoRoot
	switch action {
	case "proj_new_sess":
		return m.openLaunchpadAction(repo)
	case "proj_shell":
		return m.activateShellForDirCmd(repo, filepath.Base(repo))
	case "proj_toggle":
		m.expandedProjects[repo] = !m.expandedProjects[repo]
		return nil
	case "proj_remove":
		return m.openConfirmDeleteProjectModal(repo)
	}
	return nil
}

func (m *BoardModel) executePaletteItem(item paletteItem) tea.Cmd {
	switch item.kind {
	case "session":
		if item.repoRoot != "" {
			m.expandedProjects[normalizeProjectDir(item.repoRoot)] = true
		}
		m.expandedSessions[item.sessionID] = true
		return m.switchActiveSessionInPlace(item.sessionID, "")
	case "member":
		m.expandedSessions[item.sessionID] = true
		cmd := m.switchActiveSessionInPlace(item.sessionID, item.memberName)
		if m.isCockpitLeft() {
			if mem := m.findMemberByName(item.memberName); mem != nil {
				return tea.Batch(cmd, m.openMemberWithLayoutCmd(*mem, bootstrap.LayoutSplit, false))
			}
		}
		return cmd
	case "file":
		return m.openFilePreviewCmd(item.repoRoot, item.relPath, "file", true)
	case "theme":
		return m.applyAndPersistThemeCmd(item.themeID)
	case "action":
		switch item.actionID {
		case "open_shell":
			return m.activateShellInCenterCmd()
		case "new_session":
			m.openLaunchpadModalForRepo(m.activeProjectRoot())
			return nil
		case "add_project":
			m.openAddProjectModal()
			return nil
		case "theme_picker":
			m.openThemePickerModal()
			return nil
		case "open_settings":
			m.openSettingsModal()
			return nil
		case "open_help":
			m.openHelpModal()
			return nil
		case "tab_live":
			m.activeTab = tabLive
			m.inlineViewerOpen = false
			m.focusPane = focusRight
			return nil
		case "tab_board":
			m.activeTab = tabBoard
			m.inlineViewerOpen = false
			m.focusPane = focusRight
			return nil
		case "tab_git":
			m.activeTab = tabGit
			m.inlineViewerOpen = false
			m.focusPane = focusRight
			return m.reloadActiveGitCmd(true)
		case "tab_files":
			m.activeTab = tabFiles
			m.inlineViewerOpen = false
			m.focusPane = focusRight
			return m.reloadFileTreeCmd()
		case "edit_plan":
			if m.sessionID != "" {
				m.openEditPlanModal()
			}
			return nil
		case "toggle_left":
			return m.toggleLeftSidebarCmd()
		case "toggle_right":
			return m.toggleSplitZoomCmd()
		}
	}
	return nil
}

func renderRadioGroup(labels []string, selected int) string {
	parts := make([]string, 0, len(labels))
	for i, lbl := range labels {
		if i == selected {
			parts = append(parts, styleRadioActive.Render("(●) "+lbl))
		} else {
			parts = append(parts, styleRadioInactive.Render("(○) "+lbl))
		}
	}
	return strings.Join(parts, "   ")
}

func (m *BoardModel) renderModal(width, height int) string {
	preferredW := minInt(74, maxInt(36, width-6))
	inputW := maxInt(16, preferredW-22)

	switch m.modal {
	case modalHelp:
		return m.renderHelpModal(width, height)

	case modalSettings:
		return m.renderSettingsModal(width, height)

	case modalQuickPalette:
		palW := minInt(78, maxInt(38, width-6))
		if m.isPopupMode() {
			palW = maxInt(38, width)
		}
		innerW := maxInt(18, palW-4)
		m.paletteInput.Width = maxInt(16, innerW-8)

		lines := []string{
			styleBrand.Render("⌘K") + " " + renderSafeTextInput(m.paletteInput),
			styleDivider.Render(strings.Repeat("─", innerW)),
		}
		maxRows := maxInt(4, minInt(16, height-11))
		if len(m.paletteItems) == 0 {
			lines = append(lines, styleMuted.Render("没有匹配的结果（支持搜 Session / @角色 / 文件路径 / 主题 / 命令）"))
		} else {
			start := 0
			if m.paletteIdx >= maxRows {
				start = m.paletteIdx - maxRows + 1
			}
			end := minInt(len(m.paletteItems), start+maxRows)
			for i := start; i < end; i++ {
				it := m.paletteItems[i]
				if i == m.paletteIdx {
					plain := fmt.Sprintf("▎ [%s] %s  %s", it.badge, it.label, it.detail)
					lines = append(lines, renderHighlightRow(plain, innerW))
				} else {
					badge := styleFooterKey.Render("[" + it.badge + "]")
					lines = append(lines, fmt.Sprintf("  %s %s  %s", badge, styleHeaderMeta.Render(it.label), styleMuted.Render(it.detail)))
				}
			}
		}
		lines = append(lines,
			"",
			styleMuted.Render("↑/↓ 选择  │  Enter 立即跳转/打开  │  Esc 关闭"),
		)
		return m.renderModalFrame("全局快速面板 (Ctrl+K)", lines, width, height, palW)

	case modalThemePicker:
		thW := minInt(62, maxInt(34, width-6))
		innerW := maxInt(16, thW-4)
		themes := AllThemes()
		var lines []string
		for i, th := range themes {
			swatch := lipgloss.NewStyle().Foreground(lipgloss.Color(th.Primary)).Render("●") +
				lipgloss.NewStyle().Foreground(lipgloss.Color(th.Accent)).Render("●") +
				lipgloss.NewStyle().Foreground(lipgloss.Color(th.Success)).Render("●") +
				lipgloss.NewStyle().Foreground(lipgloss.Color(th.Warn)).Render("●")
			kindTag := "深色"
			if th.IsLight {
				kindTag = "浅色"
			}
			if i == m.themePickerIdx {
				plain := fmt.Sprintf("▎ %s (%s · %s)", th.Name, th.ID, kindTag)
				lines = append(lines, renderHighlightRow(plain, innerW))
			} else {
				lines = append(lines, fmt.Sprintf("  %s %s  %s", swatch, styleHeaderMeta.Render(th.Name), styleMuted.Render("("+th.ID+" · "+kindTag+")")))
			}
		}
		lines = append(lines, "", styleMuted.Render("↑/↓ 实时预览  │  Enter 保存并同步全栏  │  Esc 还原"))
		return m.renderModalFrame("切换界面与代码高亮主题 (Ctrl+T)", lines, width, height, thW)

	case modalAddProject:
		boxW := minInt(84, maxInt(48, width-6))
		if m.isPopupMode() {
			boxW = maxInt(48, width)
		}
		innerW := maxInt(24, boxW-4)
		tabImport := styleTabActive.Render("[1] 导入已有目录")
		tabWT := styleTabInactive.Render("[2] 基于分支新建 Worktree (Ctrl+W)")
		if m.addProjWorktreeMode {
			tabImport = styleTabInactive.Render("[1] 导入已有目录 (Ctrl+W)")
			tabWT = styleTabActive.Render("[2] 基于分支新建 Worktree")
		}
		if m.addProjWorktreeMode {
			inpW := maxInt(20, innerW-18)
			m.addProjSrcInput.Width = inpW
			m.addProjNameInput.Width = inpW
			m.addProjParentInput.Width = inpW
			m.addProjTargetInput.Width = inpW
			m.addProjBaseInput.Width = inpW
			mark := func(idx int, label string) string {
				if m.addProjFocus == idx {
					return styleOK.Render("▸ " + label)
				}
				return styleMuted.Render("  " + label)
			}
			modeLabel := "● 创建新分支  ○ 检出已有分支"
			if m.addProjBranchModeIdx == 1 {
				modeLabel = "○ 创建新分支  ● 检出已有分支"
			}
			subBox := "[ ] 自动初始化 Git 子模块"
			if m.addProjInitSubmodules {
				subBox = "[✓] 自动初始化 Git 子模块"
			}
			linkBox := "[ ] 软链复用主仓依赖缓存 (.venv / node_modules)"
			if m.addProjLinkShared {
				linkBox = "[✓] 软链复用主仓依赖缓存 (.venv / node_modules)"
			}
			lines := []string{
				tabImport + "  " + tabWT,
				styleDivider.Render(strings.Repeat("─", innerW)),
				mark(0, "源仓库目录: ") + renderSafeTextInput(m.addProjSrcInput),
				mark(1, "新项目名称: ") + renderSafeTextInput(m.addProjNameInput),
				mark(2, "存放父目录: ") + renderSafeTextInput(m.addProjParentInput),
				mark(3, "分支方式:   ") + styleHeaderMeta.Render(modeLabel),
				mark(4, "目标分支名: ") + renderSafeTextInput(m.addProjTargetInput),
				mark(5, "源分支(可选):") + renderSafeTextInput(m.addProjBaseInput),
				mark(6, "子模块选项: ") + styleHeaderMeta.Render(subBox),
				mark(7, "依赖缓存:   ") + styleHeaderMeta.Render(linkBox),
			}
			if m.addProjBranchModeIdx == 1 {
				if cands := m.collectAddProjCandidateBranches(); len(cands) > 0 {
					preview := cands
					if len(preview) > 5 {
						preview = preview[:5]
					}
					lines = append(lines, styleMuted.Render("候选分支(Ctrl+N/P 切选): "+truncateANSI(strings.Join(preview, ", "), maxInt(12, innerW-24))))
				}
			}
			if m.addProjBranchHint != "" {
				lines = append(lines, "", styleMuted.Render("仓库探测: "+truncateANSI(m.addProjBranchHint, maxInt(16, innerW-10))))
			}
			if m.addProjBusy {
				lines = append(lines, styleWarn.Render("⏳ 正在处理 Git Worktree / 同步远端，请稍候..."))
			}
			if m.notice != "" && m.noticeIsErr {
				lines = append(lines, "", styleError.Render("✗ "+m.notice))
			}
			lines = append(lines,
				"",
				styleMuted.Render("Tab/↑↓ 切项 │ Space/←→ 切开关 │ Ctrl+F 同步远端 │ Enter 创建 │ Ctrl+W 切回导入 │ Esc 取消"),
			)
			return m.renderModalFrame("新建项目 · 基于分支创建 Worktree", lines, width, height, boxW)
		}

		m.input.Width = maxInt(20, innerW-12)
		inputLine := renderSafeTextInput(m.input)
		if m.pathInlineSuffix != "" {
			inputLine += styleMuted.Render("  → " + m.pathInlineSuffix)
		}
		lines := []string{
			tabImport + "  " + tabWT,
			styleDivider.Render(strings.Repeat("─", innerW)),
			styleHeaderMeta.Render("目录路径: ") + inputLine,
			styleDivider.Render(strings.Repeat("─", innerW)),
		}
		if len(m.pathCandidates) == 0 {
			lines = append(lines, styleMuted.Render("  (无匹配目录，可继续输入任意本地文件夹路径，支持 ~)"))
		} else {
			for i, cand := range m.pathCandidates {
				if i == m.pathCandidateIdx {
					lines = append(lines, renderHighlightRow("▎ 📁 "+cand, innerW))
				} else {
					lines = append(lines, "  📁 "+styleHeaderMeta.Render(cand))
				}
			}
		}
		if m.notice != "" && m.noticeIsErr {
			lines = append(lines, "", styleError.Render("✗ "+m.notice))
		}
		lines = append(lines,
			"",
			styleMuted.Render("支持任意本地文件夹、Git 主仓或已有 Linked Worktree（按 Ctrl+W 切至基于分支新建 Worktree）"),
			styleMuted.Render("Tab 补全并下钻 /  │  ↑/↓ 选目录  │  → 接受灰字补全  │  Enter 添加  │  Esc 取消"),
		)
		return m.renderModalFrame("添加 / 新建项目", lines, width, height, boxW)

	case modalLaunchpad:
		boxW := minInt(84, maxInt(44, width-6))
		if m.isPopupMode() {
			boxW = maxInt(44, width)
		}
		m.launchNameInput.Width = maxInt(18, boxW-22)
		m.launchModelInput.Width = maxInt(18, boxW-22)
		repoLabel := m.launchModalRepoRoot()
		if repoLabel == "" {
			repoLabel = "(当前目录)"
		}
		clis := m.supportedCLIChoices()
		if m.launchDriverIdx >= len(clis) {
			m.launchDriverIdx = 0
		}
		drvLabels := make([]string, len(clis))
		for i, c := range clis {
			drvLabels[i] = m.formatDriverChoiceLabel(c)
		}
		drvID := clis[m.launchDriverIdx].ID
		modelChoices := m.modelChoicesForDriver(drvID)
		if m.launchModelIdx >= len(modelChoices) {
			m.launchModelIdx = 0
		}
		curModelChoice := modelChoices[m.launchModelIdx]

		pfx := func(idx int) string {
			if m.launchFocus == idx {
				return "▸ "
			}
			return "  "
		}

		btn0 := styleButtonInactive.Render("立即创建并进入")
		btn1 := styleButtonInactive.Render("创建并启动 @coord")
		if m.launchFocus == 3 {
			if m.launchActionIdx == 0 {
				btn0 = styleButtonActive.Render("立即创建并进入")
			} else {
				btn1 = styleButtonActive.Render("创建并启动 @coord")
			}
		} else {
			btn0 = styleButtonActive.Render("立即创建并进入")
		}

		modelLine := pfx(2) + styleHeaderMeta.Render("协调模型: ") + styleFooterKey.Render("◀ "+curModelChoice.label+" ▶")
		if curModelChoice.value == customModelSentinel {
			modelLine = pfx(2) + styleHeaderMeta.Render("自定义模型: ") + renderSafeTextInput(m.launchModelInput) + styleMuted.Render(" (◀ 切回预设)")
		}

		lines := []string{
			styleMuted.Render("目标项目: " + repoLabel),
			"",
			pfx(0) + styleHeaderMeta.Render("会话名称: ") + renderSafeTextInput(m.launchNameInput),
			pfx(1) + styleHeaderMeta.Render("协调驱动: ") + renderRadioGroup(drvLabels, m.launchDriverIdx),
			modelLine,
			styleMuted.Render("  ✓=本机已检出 CLI，○=未在 PATH 检出；模型列表随驱动实时联动"),
			"",
			pfx(3) + btn0 + "   " + btn1,
			"",
			styleMuted.Render("Enter 立即创建  │  ↑/↓ 切换行  │  ←/→ 切换驱动与模型  │  Esc 取消"),
		}
		return m.renderModalFrame("新建隔离 Hive Session", lines, width, height, boxW)

	case modalAddWorker:
		boxW := minInt(84, maxInt(44, width-6))
		if m.isPopupMode() {
			boxW = maxInt(44, width)
		}
		innerW := maxInt(20, boxW-4)
		m.addNameInput.Width = maxInt(18, boxW-22)
		m.addModelInput.Width = maxInt(18, boxW-22)
		m.addPathInput.Width = maxInt(18, boxW-22)

		clis := m.supportedCLIChoices()
		if m.addDriverIdx >= len(clis) {
			m.addDriverIdx = 0
		}
		drvLabels := make([]string, len(clis))
		for i, c := range clis {
			drvLabels[i] = m.formatDriverChoiceLabel(c)
		}
		drvID := clis[m.addDriverIdx].ID
		modelChoices := m.modelChoicesForDriver(drvID)
		if m.addModelIdx >= len(modelChoices) {
			m.addModelIdx = 0
		}
		curModelChoice := modelChoices[m.addModelIdx]

		pfx := func(idx int) string {
			if m.addFocus == idx {
				return "▸ "
			}
			return "  "
		}
		modelRow := pfx(4) + styleHeaderMeta.Render("指定模型: ") + styleFooterKey.Render("◀ "+curModelChoice.label+" ▶")
		if curModelChoice.value == customModelSentinel {
			modelRow = pfx(4) + styleHeaderMeta.Render("自定义模型: ") + renderSafeTextInput(m.addModelInput) + styleMuted.Render(" (◀ 切回预设)")
		}
		lines := []string{
			pfx(0) + styleHeaderMeta.Render("角色职责: ") + renderRadioGroup(addRoleLabels, m.addRoleIdx),
			pfx(1) + styleHeaderMeta.Render("底层驱动: ") + renderRadioGroup(drvLabels, m.addDriverIdx),
			pfx(2) + styleHeaderMeta.Render("工作区:   ") + renderRadioGroup(addWorkspaceLabels, m.addWorkspaceIdx),
			pfx(3) + styleHeaderMeta.Render("角色名称: ") + renderSafeTextInput(m.addNameInput),
			modelRow,
		}
		if addWorkspaceChoices[m.addWorkspaceIdx] == "external" {
			pathLine := pfx(5) + styleHeaderMeta.Render("已有目录: ") + renderSafeTextInput(m.addPathInput)
			if m.addFocus == 5 && m.pathInlineSuffix != "" {
				pathLine += styleMuted.Render("  → " + m.pathInlineSuffix)
			}
			lines = append(lines, pathLine)
			if m.addFocus == 5 && len(m.pathCandidates) > 0 {
				maxShow := minInt(4, len(m.pathCandidates))
				for i := 0; i < maxShow; i++ {
					cand := m.pathCandidates[i]
					if i == m.pathCandidateIdx {
						lines = append(lines, renderHighlightRow("    ▎ 📁 "+cand, innerW))
					} else {
						lines = append(lines, styleMuted.Render("      📁 "+cand))
					}
				}
			}
		}
		lines = append(lines,
			"",
			styleOK.Render("任意行按 Enter 立即添加角色")+styleMuted.Render("  │  ↑/↓ 换行  │  ←/→ 切换驱动/模型  │  Tab 补全目录  │  Esc 取消"),
		)
		return m.renderModalFrame("向当前 Session 添加角色", lines, width, height, boxW)

	case modalMemberMenu, modalSessionMenu, modalProjectMenu:
		menuW := minInt(62, maxInt(32, width-6))
		innerW := maxInt(16, menuW-4)
		title := fmt.Sprintf("操作 %s", m.memberMenuTarget)
		if m.modal == modalMemberMenu {
			if mem := m.currentMember(); mem != nil {
				title = fmt.Sprintf("操作 @%s (%s · %s)", mem.Name, mem.Role, mem.Driver)
			} else {
				title = fmt.Sprintf("操作成员 @%s", m.memberMenuTarget)
			}
		} else if m.modal == modalSessionMenu {
			title = fmt.Sprintf("Session 菜单 · %s", m.memberMenuTarget)
		} else if m.modal == modalProjectMenu {
			title = fmt.Sprintf("项目目录菜单 · %s", m.memberMenuTarget)
		}
		var lines []string
		for i, item := range m.memberMenuItems {
			if i == m.memberMenuIdx {
				lines = append(lines, renderHighlightRow("▎ "+item.label, innerW))
			} else {
				lines = append(lines, "  "+item.label)
			}
		}
		lines = append(lines, "")
		lines = append(lines, styleMuted.Render("↑/↓ 选择操作  │  Enter 执行  │  Esc 关闭"))
		return m.renderModalFrame(title, lines, width, height, menuW)

	case modalSessionPicker:
		pickW := minInt(68, maxInt(36, width-6))
		innerW := maxInt(16, pickW-4)
		var lines []string
		if len(m.sessions) == 0 {
			lines = append(lines, styleMuted.Render("本机暂无历史 Hive Session。"))
		} else {
			for i, s := range m.sessions {
				row := fmt.Sprintf("%s (%s) [%s] · #%d", s.Name, s.ID, s.Status, s.LatestSeq)
				if i == m.pickerIdx {
					lines = append(lines, renderHighlightRow("▎ "+row, innerW))
				} else {
					lines = append(lines, "  "+row)
				}
			}
		}
		lines = append(lines, "")
		if m.pickerIdx == len(m.sessions) {
			lines = append(lines, renderHighlightRow("▎ + 新建隔离 Hive Session", innerW))
		} else {
			lines = append(lines, styleOK.Render("  + 新建隔离 Hive Session"))
		}
		lines = append(lines, "")
		lines = append(lines, styleMuted.Render("↑/↓ 选择  │  Enter 确认  │  Esc 返回"))
		return m.renderModalFrame("切换 Hive Session", lines, width, height, pickW)

	case modalQuickSteer:
		m.input.Width = maxInt(20, preferredW-8)
		target := "coord"
		if mem := m.currentMember(); mem != nil {
			target = mem.Name
		}
		lines := []string{
			renderSafeTextInput(m.input),
			"",
			styleMuted.Render("Enter 发送并立即唤醒  │  Esc 取消"),
		}
		return m.renderModalFrame("向 @"+target+" 发送插话指令 (HUMAN_STEER)", lines, width, height, preferredW)

	case modalSwitchModel:
		boxW := minInt(74, maxInt(40, width-6))
		if m.isPopupMode() {
			boxW = maxInt(40, width)
		}
		innerW := maxInt(18, boxW-4)
		m.input.Width = maxInt(20, innerW-12)
		target := ""
		drv := "agy"
		if mem := m.currentMember(); mem != nil {
			target = mem.Name
			drv = mem.Driver
		}
		choices := m.modelChoicesForDriver(drv)
		if m.switchModelIdx >= len(choices) {
			m.switchModelIdx = 0
		}
		lines := []string{
			styleMuted.Render(fmt.Sprintf("当前驱动: %s（模型列表随底层 CLI 自动联动）", drv)),
			styleDivider.Render(strings.Repeat("─", innerW)),
		}
		for i, ch := range choices {
			if i == m.switchModelIdx {
				lines = append(lines, renderHighlightRow("▎ "+ch.label, innerW))
			} else {
				lines = append(lines, "  "+styleHeaderMeta.Render(ch.label))
			}
		}
		if m.switchModelCustom {
			lines = append(lines, "", styleHeaderMeta.Render("自定义模型: ")+renderSafeTextInput(m.input))
		}
		lines = append(lines,
			"",
			styleMuted.Render("↑/↓ 选预设或自定义  │  Enter 保存（保留上下文）  │  Esc 取消"),
		)
		return m.renderModalFrame("切换 @"+target+" 模型（"+drv+"）", lines, width, height, boxW)

	case modalRenameMember:
		m.input.Width = maxInt(20, preferredW-8)
		target := ""
		if mem := m.currentMember(); mem != nil {
			target = mem.Name
		}
		lines := []string{
			renderSafeTextInput(m.input),
			"",
			styleMuted.Render("保留原生会话历史、Worktree 路径与代码写锁  │  Enter 保存  │  Esc 取消"),
		}
		return m.renderModalFrame("重命名角色 @"+target, lines, width, height, preferredW)

	case modalEditPlan:
		m.planGoalInput.Width = inputW
		m.planLineInput.Width = inputW
		p0, p1 := "  ", "  "
		if m.planFocus == 0 {
			p0 = "▸ "
		} else {
			p1 = "▸ "
		}
		lines := []string{
			p0 + styleHeaderMeta.Render("全局目标: ") + renderSafeTextInput(m.planGoalInput),
			p1 + styleHeaderMeta.Render("阶段说明: ") + renderSafeTextInput(m.planLineInput),
			"",
			styleMuted.Render("保留现有子线程与成员分工  │  ↑/↓ 换行  │  Enter 保存  │  Esc 取消"),
		}
		return m.renderModalFrame("编辑全局计划 (PLAN)", lines, width, height, preferredW)

	case modalConfirmQuitAll:
		boxW := minInt(64, maxInt(40, width-6))
		cancelBtn := styleMuted.Render("  [ 取消 ]  ")
		confirmBtn := styleMuted.Render("  [ 停止并退出 ]  ")
		if m.quitConfirmFocus == 0 {
			cancelBtn = styleFooterKey.Render("▸ [ 取消 ] ")
		} else {
			confirmBtn = styleError.Render("▸ [ 停止并退出 ] ")
		}
		lines := []string{
			styleWarn.Render("⚠  停止所有终端会话并退出 Hive?"),
			"",
			styleHeaderMeta.Render("Hive 会关闭当前终端工作台中的所有终端与智能体会话并退出。"),
			styleMuted.Render("普通按 q 退出会保留这些会话，以便下次启动时重新连接。"),
			styleMuted.Render("后台 hived 守护进程与无头任务不受影响。此操作不可撤销。"),
			"",
			cancelBtn + "      " + confirmBtn,
			"",
			styleMuted.Render("←/→ 切换按钮  │  Enter 确认  │  y 立即停止并退出  │  Esc 取消"),
		}
		return m.renderModalFrame("完全退出确认", lines, width, height, boxW)

	case modalConfirmDeleteProject:
		boxW := minInt(68, maxInt(34, width-4))
		innerW := maxInt(20, boxW-4)
		hasWT := m.delProjWTInfo.HasWorktrees()
		title := "删除项目"
		if hasWT {
			title = "删除 Worktree 项目"
		}
		desc := fmt.Sprintf("将「%s」从 Hive 中移除，文件仍保留在磁盘上。", m.delProjName)
		if hasWT && m.delProjCleanWT {
			desc = fmt.Sprintf("将「%s」从 Hive 中移除，并同时清理下方本地 Git Worktree 目录。", m.delProjName)
		}
		var lines []string
		lines = append(lines, wrapTextANSI(styleHeaderMeta.Render(desc), innerW)...)
		if hasWT {
			lines = append(lines, "")
			chk := "[ ]"
			chkStyle := styleHeaderMeta
			if m.delProjCleanWT {
				chk = "[✓]"
				chkStyle = styleError
			}
			lines = append(lines, wrapTextANSI(chkStyle.Render(fmt.Sprintf(
				"%s 同时清理本地 Git Worktree 目录（共 %d 个工作树）",
				chk, len(m.delProjWTInfo.Entries),
			)), innerW)...)
			lines = append(lines, wrapTextANSI(styleMuted.Render("仅删除 Linked Worktree 目录并执行 git worktree prune，源主仓库与分支安全保留"), innerW)...)
			var names []string
			for _, ent := range m.delProjWTInfo.Entries {
				if ent.IsDirty {
					names = append(names, ent.Name+"·未提交")
				} else {
					names = append(names, ent.Name)
				}
			}
			lines = append(lines, wrapTextANSI(styleFooterKey.Render(strings.Join(names, "  ")), innerW)...)
			if m.delProjChecking {
				lines = append(lines, styleMuted.Render("正在后台检测各工作树未提交状态..."))
			} else if dirtyCnt := m.delProjWTInfo.DirtyCount(); dirtyCnt > 0 {
				lines = append(lines, wrapTextANSI(styleWarn.Render(fmt.Sprintf(
					"⚠ 检测到其中 %d 个工作树存在未提交更改，勾选清理将永久丢弃这些未提交改动", dirtyCnt,
				)), innerW)...)
			}
		}
		confirmLbl := "移除"
		if hasWT && m.delProjCleanWT {
			confirmLbl = "移除并清理 Worktree"
		} else if hasWT {
			confirmLbl = "仅从列表移除"
		}
		cancelBtn := styleMuted.Render("  [ 取消 ]  ")
		confirmBtn := styleMuted.Render("  [ " + confirmLbl + " ]  ")
		if m.delProjFocus == 0 {
			cancelBtn = styleFooterKey.Render("▸ [ 取消 ] ")
		} else {
			confirmBtn = styleError.Render("▸ [ " + confirmLbl + " ] ")
		}
		lines = append(lines, "", cancelBtn+"    "+confirmBtn, "")
		hint := "←/→ 切按钮 │ Enter/y 确认 │ Esc 取消"
		if hasWT {
			hint = "Space 勾选清理 Worktree │ ←/→ 切按钮 │ Enter/y 确认 │ Esc 取消"
		}
		lines = append(lines, wrapTextANSI(styleMuted.Render(hint), innerW)...)
		return m.renderModalFrame(title, lines, width, height, boxW)
	}

	return clampFrame("", width, height)
}

func (m *BoardModel) renderConfirmDelModal(width, height int) string {
	if m.confirmDel == nil {
		return clampFrame("", width, height)
	}
	boxW := minInt(62, maxInt(28, width-4))
	innerW := maxInt(16, boxW-4)
	title := "确认移除角色"
	body := fmt.Sprintf("确认从当前会话中移除成员 @%s 及隔离 Worktree 吗？不会删除项目源码主仓。", m.confirmDel.name)
	if m.confirmDel.kind == "session" {
		title = "确认删除会话"
		body = fmt.Sprintf("确认删除 Hive Session「%s」(%s) 及隔离 Worktree 吗？此操作不会删除您的项目目录或外部工作树文件。", m.confirmDel.name, m.confirmDel.id)
	}
	var lines []string
	lines = append(lines, wrapTextANSI(styleWarn.Render("⚠ "+body), innerW)...)
	lines = append(lines, "")
	lines = append(lines, wrapTextANSI(styleFooterKey.Render("[y / Enter] 安全删除")+"   "+styleError.Render("[f] 强制删除")+"   "+styleMuted.Render("[n / Esc] 取消"), innerW)...)
	return m.renderModalFrame(title, lines, width, height, boxW)
}
