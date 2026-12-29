package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/wanyakun/hive/internal/bootstrap"
	"github.com/wanyakun/hive/internal/cockpit"
	"github.com/wanyakun/hive/internal/fsview"
	"github.com/wanyakun/hive/internal/memory"
	"github.com/wanyakun/hive/internal/remote"
	"github.com/wanyakun/hive/internal/store"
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
	modalInfoViewer
	modalArchiveMemory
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

type launchPresetOption struct {
	label      string
	mode       string
	governance string
	template   string
	desc       string
}

type labeledOption struct {
	value string
	label string
}

type addWorkerField int

const (
	addFieldRole addWorkerField = iota
	addFieldDriver
	addFieldWorkspace
	addFieldName
	addFieldModel
	addFieldExternalPath
	addFieldScopePath
	addFieldPrimaryRepo
	addFieldRemotePeer
	addFieldLifecycle
)

var (
	launchDriverChoices = []string{"agy", "codex", "claude", "gemini", "opencode", "acp"}
	launchDriverLabels  = []string{
		"agy (Antigravity)",
		"codex (OpenAI Codex)",
		"claude (Claude Code)",
		"gemini (Gemini CLI)",
		"opencode (OpenCode)",
		"acp (ACP Agent)",
	}

	launchPresetChoices = []launchPresetOption{
		{label: "协同分治团队 (team · cooperative)", mode: "team", governance: "cooperative", template: "", desc: "默认仅创建 @coord，非对抗自由分治，随时按需孵化角色"},
		{label: "多模块协同预设 (multirepo-cooperative)", mode: "team", governance: "cooperative", template: "multirepo-cooperative", desc: "跨仓/多目录协作 · @scout 只读探针 + @builder 实现"},
		{label: "红蓝对抗团队 (fullstack-redblue · adversarial)", mode: "team", governance: "adversarial", template: "fullstack-redblue", desc: "自动初始化 @coder + @verifier 红蓝对抗验收"},
		{label: "写作编审组 (writing-editorial)", mode: "writing", governance: "cooperative", template: "writing-editorial", desc: "文档快照门控 · @writer + @fact-checker + @humanizer"},
		{label: "调研综合组 (research-synthesis)", mode: "research", governance: "cooperative", template: "research-synthesis", desc: "双路取证 · @researcher-a + @researcher-b + @synthesizer"},
		{label: "弹性单主控 (solo)", mode: "solo", governance: "autonomous", template: "", desc: "轻量单主控原生会话，复杂任务可随时派生即用即毁探针"},
	}

	addRoleChoices      = []string{"worker", "verifier", "monitor"}
	addRoleLabels       = []string{"worker 开发", "verifier 评审", "monitor 巡检"}
	addRoleDefaultNames = []string{"coder", "verifier", "monitor"}

	addDriverChoices    = []string{"codex", "agy", "claude", "gemini", "opencode", "acp"}
	addWorkspaceChoices = []string{"inherit", "worktree", "scoped_dir", "external", "readonly"}
	addWorkspaceLabels  = []string{"inherit 原地目录", "worktree 独立分支", "scoped_dir 子目录隔离", "external 已有目录", "readonly 只读"}
	addLifecycleChoices = []string{"persistent", "ephemeral"}
	addLifecycleLabels  = []string{"persistent 常驻", "ephemeral 即用即毁"}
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
	m.launchPresetIdx = 0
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
	m.addProjLinkShared = true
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
			{kind: "action", badge: "ACT", label: "生成 / 刷新项目拓扑图谱 (ATLAS.md)", detail: "零 Token L0 静态扫描 + 异步 L1 深度语义精炼", actionID: "build_atlas"},
			{kind: "action", badge: "ACT", label: "查看项目拓扑图谱 (.hive/ATLAS.md)", detail: "阅读项目模块拓扑、技术栈与关键入口", actionID: "view_atlas"},
			{kind: "action", badge: "ACT", label: "查看项目长期记忆 (.hive/MEMORY.md)", detail: "阅读跨会话项目记忆与踩坑沉淀", actionID: "view_memory"},
			{kind: "action", badge: "ACT", label: "查看当前会话自动触发器 (Triggers)", detail: "条件等待与定时 Cron 巡检任务", actionID: "view_triggers"},
			{kind: "action", badge: "ACT", label: "查看远端配对节点 (Peers)", detail: "跨机器分布式执行节点列表", actionID: "view_peers"},
			{kind: "action", badge: "ACT", label: "归档当前会话并沉淀记忆", detail: "归档当前 Session 并写入 .hive/MEMORY.md", actionID: "archive_with_memory"},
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

func (m *BoardModel) addWorkerFields() []addWorkerField {
	fields := []addWorkerField{
		addFieldRole,
		addFieldDriver,
		addFieldWorkspace,
		addFieldName,
		addFieldModel,
	}
	if m.addWorkspaceIdx >= 0 && m.addWorkspaceIdx < len(addWorkspaceChoices) {
		switch addWorkspaceChoices[m.addWorkspaceIdx] {
		case "external":
			fields = append(fields, addFieldExternalPath)
		case "scoped_dir":
			fields = append(fields, addFieldScopePath)
		}
	}
	if len(m.status.Session.SubRepos) > 0 {
		fields = append(fields, addFieldPrimaryRepo)
	}
	fields = append(fields, addFieldRemotePeer, addFieldLifecycle)
	return fields
}

func (m *BoardModel) currentAddWorkerField() addWorkerField {
	fields := m.addWorkerFields()
	if m.addFocus < 0 || m.addFocus >= len(fields) {
		m.addFocus = 0
	}
	return fields[m.addFocus]
}

func (m *BoardModel) addPrimaryRepoOptions() []labeledOption {
	opts := []labeledOption{{value: "", label: "默认主仓"}}
	for _, sr := range m.status.Session.SubRepos {
		name := strings.TrimSpace(sr.Name)
		if name == "" {
			name = filepath.Base(strings.TrimSpace(sr.Path))
		}
		if name == "" {
			continue
		}
		opts = append(opts, labeledOption{value: name, label: name})
	}
	return opts
}

func (m *BoardModel) addRemotePeerOptions() []labeledOption {
	opts := []labeledOption{{value: "", label: "本机 (Local)"}}
	for _, p := range m.addPeerList {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			continue
		}
		lbl := name
		if u := strings.TrimSpace(p.URL); u != "" {
			lbl = fmt.Sprintf("%s (%s)", name, u)
		}
		opts = append(opts, labeledOption{value: name, label: lbl})
	}
	return opts
}

func (m *BoardModel) openAddWorkerModal() tea.Cmd {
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
	m.addLifecycleIdx = 0
	m.addPrimaryRepoIdx = 0
	m.addRemotePeerIdx = 0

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
	m.addScopePathInput = newTextInput("相对项目根的子目录（如 services/api 或 chapter-1）")
	m.addScopePathInput.SetValue("")
	m.addScopePathInput.Blur()
	m.pathCandidateIdx = 0
	m.refreshPathCompletion("")

	if m.client != nil {
		m.addPeersLoading = true
		return m.loadPeersCmd(false)
	}
	m.addPeersLoading = false
	return nil
}

func (m *BoardModel) openMemoryInfoModal(doc memory.MemoryDoc, repoRoot string) {
	m.modal = modalInfoViewer
	m.infoModalKind = "memory"
	m.infoModalTitle = "项目长期记忆 (.hive/MEMORY.md)"
	m.infoModalScroll = 0
	m.infoModalRepoRoot = strings.TrimSpace(repoRoot)
	if m.infoModalRepoRoot == "" && strings.TrimSpace(doc.Path) != "" {
		m.infoModalRepoRoot = filepath.Dir(filepath.Dir(doc.Path))
	}
	m.infoModalMemExists = doc.Version > 0 || strings.TrimSpace(doc.Content) != ""

	var lines []string
	pathLabel := doc.Path
	if pathLabel == "" && m.infoModalRepoRoot != "" {
		pathLabel = memory.MemoryPath(m.infoModalRepoRoot)
	}
	meta := fmt.Sprintf("版本: v%d  ·  体积: %d B / 16 KiB", doc.Version, doc.ByteSize)
	if doc.UpdatedAt > 0 {
		meta += "  ·  更新: " + time.Unix(doc.UpdatedAt, 0).Format("2006-01-02 15:04")
	}
	lines = append(lines, styleHeaderMeta.Render(meta))
	if pathLabel != "" {
		lines = append(lines, styleMuted.Render("路径: "+pathLabel))
	}
	lines = append(lines, "")
	if strings.TrimSpace(doc.Content) == "" {
		lines = append(lines,
			styleMuted.Render("当前项目尚无长期记忆记录。"),
			styleMuted.Render("可在 Ctrl+K 选择「归档当前会话并沉淀记忆」，或执行 `hive memory write` 写入经验。"),
		)
	} else {
		for _, ln := range strings.Split(strings.ReplaceAll(doc.Content, "\r\n", "\n"), "\n") {
			if strings.HasPrefix(strings.TrimSpace(ln), "## ") {
				lines = append(lines, styleSectionTitle.Render(ln))
			} else if strings.HasPrefix(strings.TrimSpace(ln), "# ") {
				lines = append(lines, styleBrand.Render(ln))
			} else {
				lines = append(lines, ln)
			}
		}
	}
	m.infoModalLines = lines
}

func (m *BoardModel) openAtlasInfoModal(doc memory.AtlasDoc, repoRoot string) {
	m.modal = modalInfoViewer
	m.infoModalKind = "atlas"
	m.infoModalTitle = "项目拓扑图谱 (.hive/ATLAS.md)"
	m.infoModalScroll = 0
	m.infoModalRepoRoot = strings.TrimSpace(repoRoot)
	if m.infoModalRepoRoot == "" && strings.TrimSpace(doc.Path) != "" {
		m.infoModalRepoRoot = filepath.Dir(filepath.Dir(doc.Path))
	}
	m.infoModalMemExists = doc.Exists && strings.TrimSpace(doc.Content) != ""

	var lines []string
	lvl := doc.Level
	if lvl == "" {
		lvl = "未生成"
	}
	meta := fmt.Sprintf("等级: %s  ·  体积: %d B / 8 KiB", lvl, doc.ByteSize)
	if doc.Building {
		meta += "  ·  L1 精炼进行中..."
	}
	if doc.UpdatedAt > 0 {
		meta += "  ·  更新: " + time.Unix(doc.UpdatedAt, 0).Format("2006-01-02 15:04")
	}
	lines = append(lines, styleHeaderMeta.Render(meta))
	pathLabel := doc.Path
	if pathLabel == "" && m.infoModalRepoRoot != "" {
		pathLabel = memory.AtlasPath(m.infoModalRepoRoot)
	}
	if pathLabel != "" {
		lines = append(lines, styleMuted.Render("路径: "+pathLabel))
	}
	if doc.SourceProject != "" {
		lines = append(lines, styleMuted.Render("继承源项目: "+doc.SourceProject))
	}
	lines = append(lines, "")
	if !doc.Exists || strings.TrimSpace(doc.Content) == "" {
		lines = append(lines,
			styleMuted.Render("当前项目尚未生成拓扑图谱 (.hive/ATLAS.md)。"),
			styleMuted.Render("按 r 立即触发零 Token L0 扫描 + 异步 L1 精炼，或在项目菜单选择「生成 / 刷新项目拓扑图谱」。"),
		)
	} else {
		for _, ln := range strings.Split(strings.ReplaceAll(doc.Content, "\r\n", "\n"), "\n") {
			if strings.HasPrefix(strings.TrimSpace(ln), "## ") {
				lines = append(lines, styleSectionTitle.Render(ln))
			} else if strings.HasPrefix(strings.TrimSpace(ln), "# ") {
				lines = append(lines, styleBrand.Render(ln))
			} else {
				lines = append(lines, ln)
			}
		}
		lines = append(lines, "", styleMuted.Render("提示: 按 r 刷新图谱  │  按 e 在中间列打开 .hive/ATLAS.md"))
	}
	m.infoModalLines = lines
}

func (m *BoardModel) openTriggersInfoModal(sessionID string, triggers []store.Trigger) {
	m.modal = modalInfoViewer
	m.infoModalKind = "triggers"
	m.infoModalTitle = fmt.Sprintf("当前会话自动触发器 (Triggers · %d)", len(triggers))
	m.infoModalScroll = 0
	m.infoModalRepoRoot = ""
	m.infoModalMemExists = false

	var lines []string
	lines = append(lines, styleMuted.Render("Session: "+sessionID))
	lines = append(lines, "")
	if len(triggers) == 0 {
		lines = append(lines,
			styleMuted.Render("当前会话暂无自动触发器。"),
			styleMuted.Render("可通过 CLI 添加条件等待或定时巡检："),
			styleFooterKey.Render("  hive trigger add --kind condition --expr 'test -f ready.flag' --wake coder"),
			styleFooterKey.Render("  hive trigger add --kind cron --expr '@every 5m' --wake coord"),
		)
	} else {
		for _, tr := range triggers {
			name := strings.TrimSpace(tr.Name)
			if name == "" {
				name = tr.ID
			}
			statusStyle := styleMuted
			switch strings.ToLower(strings.TrimSpace(tr.Status)) {
			case "active":
				statusStyle = styleOK
			case "expired", "failed":
				statusStyle = styleError
			case "fired":
				statusStyle = styleWarn
			}
			runs := fmt.Sprintf("runs=%d", tr.RunCount)
			if tr.MaxRuns > 0 {
				runs = fmt.Sprintf("runs=%d/%d", tr.RunCount, tr.MaxRuns)
			}
			lines = append(lines,
				fmt.Sprintf("%s %s  %s  %s",
					styleFooterKey.Render("["+tr.Kind+"]"),
					styleHeaderMeta.Render(name),
					statusStyle.Render("["+tr.Status+"]"),
					styleMuted.Render(runs),
				),
				styleMuted.Render(fmt.Sprintf("  ID: %s  ·  表达式: %s  ·  唤醒: @%s", tr.ID, tr.Expr, tr.WakeMember)),
			)
			if strings.TrimSpace(tr.LastResult) != "" {
				lines = append(lines, styleMuted.Render("  最近结果: "+strings.TrimSpace(tr.LastResult)))
			}
			lines = append(lines, "")
		}
	}
	m.infoModalLines = lines
}

func (m *BoardModel) openPeersInfoModal(peers []remote.PeerConfig) {
	m.modal = modalInfoViewer
	m.infoModalKind = "peers"
	m.infoModalTitle = fmt.Sprintf("远端配对节点 (Peers · %d)", len(peers))
	m.infoModalScroll = 0
	m.infoModalRepoRoot = ""
	m.infoModalMemExists = false

	var lines []string
	if len(peers) == 0 {
		lines = append(lines,
			styleMuted.Render("本机尚未配对任何远端执行节点。"),
			"",
			styleHeaderMeta.Render("远端宿主机启动网关："),
			styleFooterKey.Render("  hive serve --listen 0.0.0.0:9477 --token <你的密钥>"),
			"",
			styleHeaderMeta.Render("本机添加配对节点："),
			styleFooterKey.Render("  hive peer add linux-gpu http://192.168.1.20:9477 --token <你的密钥>"),
		)
	} else {
		for _, p := range peers {
			lines = append(lines,
				fmt.Sprintf("%s  %s",
					styleOK.Render("● "+p.Name),
					styleHeaderMeta.Render(p.URL),
				),
			)
			meta := ""
			if strings.TrimSpace(p.DefaultWorkDir) != "" {
				meta = "默认目录: " + p.DefaultWorkDir
			}
			if p.AddedAt > 0 {
				if meta != "" {
					meta += "  ·  "
				}
				meta += "配对时间: " + time.Unix(p.AddedAt, 0).Format("2006-01-02 15:04")
			}
			if meta != "" {
				lines = append(lines, styleMuted.Render("  "+meta))
			}
			lines = append(lines, "")
		}
		lines = append(lines, styleMuted.Render("在「添加角色」弹窗中可直接将新角色绑定至以上远端节点执行。"))
	}
	m.infoModalLines = lines
}

func (m *BoardModel) openArchiveMemoryModal(sid, name string) {
	if strings.TrimSpace(sid) == "" {
		m.setNotice("请先进入一个活跃 Session 再归档沉淀记忆", true)
		return
	}
	m.modal = modalArchiveMemory
	m.archiveMemSessionID = sid
	m.archiveMemSessionName = name
	m.archiveMemInput = newTextInput("留空则自动汇总里程碑，或手写关键结论写入 .hive/MEMORY.md")
	m.archiveMemInput.CharLimit = 512
	m.archiveMemInput.SetValue("")
	m.archiveMemInput.Focus()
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
		{id: "sess_archive_memory", label: "🧠 归档此 Session 并沉淀长期记忆"},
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
		{id: "proj_atlas_build", label: "🗺 生成 / 刷新项目拓扑图谱 (ATLAS.md)"},
		{id: "proj_atlas_view", label: "🗺 查看项目拓扑图谱 (.hive/ATLAS.md)"},
		{id: "proj_shell", label: "⌨ 在此项目目录打开中列 Shell 终端 (T)"},
		{id: "proj_toggle", label: "📁 展开 / 折叠项目节点"},
		{id: "proj_remove", label: "✕ 从项目列表移除（不删除磁盘文件）"},
	}
	m.memberMenuIdx = 0
	m.modal = modalProjectMenu
}

func (m *BoardModel) syncAddWorkerFocus() {
	curField := m.currentAddWorkerField()
	if curField == addFieldName {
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
	if curField == addFieldModel && len(choices) > 0 && choices[m.addModelIdx].value == customModelSentinel {
		m.addModelInput.Focus()
	} else {
		m.addModelInput.Blur()
	}
	if curField == addFieldExternalPath {
		m.addPathInput.Focus()
		m.refreshPathCompletion(m.addPathInput.Value())
	} else {
		m.addPathInput.Blur()
	}
	if curField == addFieldScopePath {
		m.addScopePathInput.Focus()
	} else {
		m.addScopePathInput.Blur()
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

	case modalInfoViewer:
		switch key {
		case "q", "enter":
			if m.isPopupMode() {
				m.Close()
				return tea.Quit
			}
			m.modal = modalNone
			return nil
		case "e":
			if !m.isPopupMode() && m.infoModalMemExists && m.infoModalRepoRoot != "" {
				root := m.infoModalRepoRoot
				if m.infoModalKind == "memory" {
					m.modal = modalNone
					return m.openFilePreviewCmd(root, ".hive/MEMORY.md", "file", true)
				}
				if m.infoModalKind == "atlas" {
					m.modal = modalNone
					return m.openFilePreviewCmd(root, ".hive/ATLAS.md", "file", true)
				}
			}
			return nil
		case "r":
			if m.infoModalKind == "atlas" && m.infoModalRepoRoot != "" {
				root := m.infoModalRepoRoot
				m.modal = modalNone
				return m.buildAtlasCmd(root, true)
			}
			return nil
		case "up", "k":
			if m.infoModalScroll > 0 {
				m.infoModalScroll--
			}
		case "down", "j":
			m.infoModalScroll++
		case "pgup", "ctrl+u":
			m.infoModalScroll = maxInt(0, m.infoModalScroll-8)
		case "pgdown", "ctrl+d":
			m.infoModalScroll += 8
		}
		return nil

	case modalArchiveMemory:
		if key == "enter" {
			sid := m.archiveMemSessionID
			name := m.archiveMemSessionName
			note := strings.TrimSpace(m.archiveMemInput.Value())
			if !m.isPopupMode() {
				m.modal = modalNone
			}
			return m.archiveSessionWithMemoryCmd(sid, name, note)
		}
		var cmd tea.Cmd
		m.archiveMemInput, cmd = m.archiveMemInput.Update(msg)
		return cmd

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
		if m.launchPresetIdx < 0 || m.launchPresetIdx >= len(launchPresetChoices) {
			m.launchPresetIdx = 0
		}
		drv := clis[m.launchDriverIdx].ID
		modelChoices := m.modelChoicesForDriver(drv)
		if m.launchModelIdx >= len(modelChoices) {
			m.launchModelIdx = 0
		}
		isCustomModel := m.launchFocus == 2 && len(modelChoices) > 0 && modelChoices[m.launchModelIdx].value == customModelSentinel

		switch key {
		case "tab", "down":
			m.launchFocus = (m.launchFocus + 1) % 5
			m.syncLaunchpadFocus()
			return nil
		case "shift+tab", "up":
			m.launchFocus = (m.launchFocus + 4) % 5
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
				m.launchPresetIdx = (m.launchPresetIdx + len(launchPresetChoices) - 1) % len(launchPresetChoices)
				return nil
			}
			if m.launchFocus == 4 {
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
				m.launchPresetIdx = (m.launchPresetIdx + 1) % len(launchPresetChoices)
				return nil
			}
			if m.launchFocus == 4 {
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
			preset := launchPresetChoices[m.launchPresetIdx]
			openCoord := key == "ctrl+o" || (m.launchFocus == 4 && m.launchActionIdx == 1)
			if !m.isPopupMode() {
				m.modal = modalNone
			}
			m.setNotice("正在创建 Hive Session...", false)
			return m.createSessionWithOptionsCmd(targetRepo, name, preset.mode, preset.governance, preset.template, drv, chosenModel, openCoord)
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
		fields := m.addWorkerFields()
		totalFields := len(fields)
		if m.addFocus < 0 || m.addFocus >= totalFields {
			m.addFocus = 0
		}
		curField := fields[m.addFocus]
		isCustomModel := curField == addFieldModel && len(modelChoices) > 0 && modelChoices[m.addModelIdx].value == customModelSentinel
		primaryOpts := m.addPrimaryRepoOptions()
		if m.addPrimaryRepoIdx < 0 || m.addPrimaryRepoIdx >= len(primaryOpts) {
			m.addPrimaryRepoIdx = 0
		}
		peerOpts := m.addRemotePeerOptions()
		if m.addRemotePeerIdx < 0 || m.addRemotePeerIdx >= len(peerOpts) {
			m.addRemotePeerIdx = 0
		}

		if curField == addFieldExternalPath {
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
			switch curField {
			case addFieldRole:
				m.addRoleIdx = (m.addRoleIdx + len(addRoleChoices) - 1) % len(addRoleChoices)
				m.maybeRefreshAutoMemberName()
				return nil
			case addFieldDriver:
				m.addDriverIdx = (m.addDriverIdx + len(clis) - 1) % len(clis)
				m.addModelIdx = 0
				m.syncAddWorkerFocus()
				return nil
			case addFieldWorkspace:
				m.addWorkspaceIdx = (m.addWorkspaceIdx + len(addWorkspaceChoices) - 1) % len(addWorkspaceChoices)
				m.syncAddWorkerFocus()
				return nil
			case addFieldModel:
				if !isCustomModel || m.addModelInput.Position() == 0 {
					m.addModelIdx = (m.addModelIdx + len(modelChoices) - 1) % len(modelChoices)
					m.syncAddWorkerFocus()
					return nil
				}
			case addFieldPrimaryRepo:
				m.addPrimaryRepoIdx = (m.addPrimaryRepoIdx + len(primaryOpts) - 1) % len(primaryOpts)
				return nil
			case addFieldRemotePeer:
				m.addRemotePeerIdx = (m.addRemotePeerIdx + len(peerOpts) - 1) % len(peerOpts)
				return nil
			case addFieldLifecycle:
				m.addLifecycleIdx = (m.addLifecycleIdx + len(addLifecycleChoices) - 1) % len(addLifecycleChoices)
				return nil
			}
		case "right", " ":
			switch curField {
			case addFieldRole:
				m.addRoleIdx = (m.addRoleIdx + 1) % len(addRoleChoices)
				m.maybeRefreshAutoMemberName()
				return nil
			case addFieldDriver:
				m.addDriverIdx = (m.addDriverIdx + 1) % len(clis)
				m.addModelIdx = 0
				m.syncAddWorkerFocus()
				return nil
			case addFieldWorkspace:
				m.addWorkspaceIdx = (m.addWorkspaceIdx + 1) % len(addWorkspaceChoices)
				m.syncAddWorkerFocus()
				return nil
			case addFieldModel:
				if !isCustomModel || (key == "right" && m.addModelInput.Position() == len([]rune(m.addModelInput.Value()))) {
					m.addModelIdx = (m.addModelIdx + 1) % len(modelChoices)
					m.syncAddWorkerFocus()
					return nil
				}
			case addFieldPrimaryRepo:
				m.addPrimaryRepoIdx = (m.addPrimaryRepoIdx + 1) % len(primaryOpts)
				return nil
			case addFieldRemotePeer:
				m.addRemotePeerIdx = (m.addRemotePeerIdx + 1) % len(peerOpts)
				return nil
			case addFieldLifecycle:
				m.addLifecycleIdx = (m.addLifecycleIdx + 1) % len(addLifecycleChoices)
				return nil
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
			scopePath := ""
			if ws == "scoped_dir" {
				scopePath = strings.TrimSpace(m.addScopePathInput.Value())
			}
			lifecycle := addLifecycleChoices[0]
			if m.addLifecycleIdx >= 0 && m.addLifecycleIdx < len(addLifecycleChoices) {
				lifecycle = addLifecycleChoices[m.addLifecycleIdx]
			}
			primaryRepo := ""
			if len(m.status.Session.SubRepos) > 0 && m.addPrimaryRepoIdx >= 0 && m.addPrimaryRepoIdx < len(primaryOpts) {
				primaryRepo = primaryOpts[m.addPrimaryRepoIdx].value
			}
			remotePeer := ""
			if m.addRemotePeerIdx >= 0 && m.addRemotePeerIdx < len(peerOpts) {
				remotePeer = peerOpts[m.addRemotePeerIdx].value
			}
			if !m.isPopupMode() {
				m.modal = modalNone
			}
			m.setNotice(fmt.Sprintf("正在创建角色 @%s (%s/%s)...", name, role, drv), false)
			return m.addWorkerFullCmd(name, role, drv, ws, model, extPath, primaryRepo, remotePeer, lifecycle, scopePath)
		}
		if curField == addFieldName {
			var cmd tea.Cmd
			m.addNameInput, cmd = m.addNameInput.Update(msg)
			return cmd
		}
		if isCustomModel {
			var cmd tea.Cmd
			m.addModelInput, cmd = m.addModelInput.Update(msg)
			return cmd
		}
		if curField == addFieldExternalPath {
			var cmd tea.Cmd
			m.addPathInput, cmd = m.addPathInput.Update(msg)
			m.pathCandidateIdx = 0
			m.refreshPathCompletion(m.addPathInput.Value())
			return cmd
		}
		if curField == addFieldScopePath {
			var cmd tea.Cmd
			m.addScopePathInput, cmd = m.addScopePathInput.Update(msg)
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
	case "sess_archive_memory":
		m.openArchiveMemoryModal(sid, m.memberMenuTarget)
		return nil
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
	case "proj_atlas_build":
		return m.buildAtlasCmd(repo, true)
	case "proj_atlas_view":
		return m.loadAtlasForViewerCmd(repo)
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
		case "build_atlas":
			return m.buildAtlasCmd(m.activeProjectRoot(), true)
		case "view_atlas":
			return m.loadAtlasForViewerCmd(m.activeProjectRoot())
		case "view_memory":
			return m.loadMemoryForViewerCmd()
		case "view_triggers":
			return m.loadTriggersForViewerCmd()
		case "view_peers":
			return m.loadPeersCmd(true)
		case "archive_with_memory":
			m.openArchiveMemoryModal(m.sessionID, m.status.Session.Name)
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

// renderWrappedRadioGroup renders a labeled radio option group across one or more lines,
// guaranteeing every emitted line stays strictly within innerW display columns (CJK-safe).
func renderWrappedRadioGroup(prefix string, labels []string, selected int, innerW int) []string {
	if innerW < 12 {
		innerW = 12
	}
	prefixW := ansi.StringWidth(prefix)
	indentW := prefixW
	if indentW >= innerW-12 {
		indentW = 2
	}
	indent := strings.Repeat(" ", indentW)

	var rows []string
	curLine := prefix
	curW := prefixW
	countOnLine := 0

	for i, lbl := range labels {
		var opt string
		if i == selected {
			opt = styleRadioActive.Render("(●) " + lbl)
		} else {
			opt = styleRadioInactive.Render("(○) " + lbl)
		}
		optW := ansi.StringWidth(opt)
		sep := ""
		sepW := 0
		if countOnLine > 0 {
			sep = "  "
			sepW = 2
		}
		if countOnLine > 0 && curW+sepW+optW > innerW {
			rows = append(rows, truncateANSI(curLine, innerW))
			curLine = indent + opt
			curW = indentW + optW
			countOnLine = 1
			continue
		}
		curLine += sep + opt
		curW += sepW + optW
		countOnLine++
	}
	rows = append(rows, truncateANSI(curLine, innerW))
	return rows
}

func (m *BoardModel) renderModal(width, height int) string {
	preferredW := minInt(74, maxInt(36, width-6))
	inputW := maxInt(16, preferredW-22)

	switch m.modal {
	case modalHelp:
		return m.renderHelpModal(width, height)

	case modalInfoViewer:
		boxW := minInt(86, maxInt(44, width-6))
		if m.isPopupMode() {
			boxW = maxInt(44, width)
		}
		innerW := maxInt(20, boxW-4)
		var wrapped []string
		for _, ln := range m.infoModalLines {
			if ln == "" {
				wrapped = append(wrapped, "")
				continue
			}
			wrapped = append(wrapped, wrapTextANSI(ln, innerW)...)
		}
		maxBody := maxInt(5, height-9)
		if m.isPopupMode() {
			maxBody = maxInt(5, height-7)
		}
		if m.infoModalScroll > maxInt(0, len(wrapped)-maxBody) {
			m.infoModalScroll = maxInt(0, len(wrapped)-maxBody)
		}
		end := minInt(len(wrapped), m.infoModalScroll+maxBody)
		visible := append([]string{}, wrapped[m.infoModalScroll:end]...)
		hint := "↑/↓ 或 PgUp/PgDn 滚动  │  Esc / q / Enter 关闭"
		if !m.isPopupMode() && m.infoModalKind == "memory" && m.infoModalMemExists && m.infoModalRepoRoot != "" {
			hint = "↑/↓ 滚动  │  e 在阅读器打开 MEMORY.md  │  Esc / q 关闭"
		}
		visible = append(visible, "", truncateANSI(styleMuted.Render(hint), innerW))
		title := m.infoModalTitle
		if title == "" {
			title = "详情"
		}
		return m.renderModalFrame(title, visible, width, height, boxW)

	case modalArchiveMemory:
		boxW := minInt(78, maxInt(40, width-6))
		if m.isPopupMode() {
			boxW = maxInt(40, width)
		}
		innerW := maxInt(20, boxW-4)
		m.archiveMemInput.Width = maxInt(18, innerW-4)
		sessTitle := m.archiveMemSessionName
		if sessTitle == "" {
			sessTitle = m.archiveMemSessionID
		} else if m.archiveMemSessionID != "" {
			sessTitle = fmt.Sprintf("%s (%s)", sessTitle, m.archiveMemSessionID)
		}
		lines := []string{
			truncateANSI(styleHeaderMeta.Render("目标会话: "+sessTitle), innerW),
			truncateANSI(styleMuted.Render("归档后将释放主工作树并向 .hive/MEMORY.md 追加一条长期记忆："), innerW),
			"",
			renderSafeTextInput(m.archiveMemInput),
			"",
			truncateANSI(styleMuted.Render("留空直接按 Enter 将由 hived 自动汇总关键里程碑  │  Esc 取消"), innerW),
		}
		return m.renderModalFrame("归档当前会话并沉淀记忆", lines, width, height, boxW)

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
		innerW := maxInt(20, boxW-4)
		m.launchNameInput.Width = maxInt(18, innerW-16)
		m.launchModelInput.Width = maxInt(18, innerW-16)
		repoLabel := m.launchModalRepoRoot()
		if repoLabel == "" {
			repoLabel = "(当前目录)"
		}
		clis := m.supportedCLIChoices()
		if m.launchDriverIdx >= len(clis) {
			m.launchDriverIdx = 0
		}
		if m.launchPresetIdx < 0 || m.launchPresetIdx >= len(launchPresetChoices) {
			m.launchPresetIdx = 0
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
		curPreset := launchPresetChoices[m.launchPresetIdx]

		pfx := func(idx int) string {
			if m.launchFocus == idx {
				return "▸ "
			}
			return "  "
		}

		btn0 := styleButtonInactive.Render("立即创建并进入")
		btn1 := styleButtonInactive.Render("创建并启动 @coord")
		if m.launchFocus == 4 {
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
		presetLine := pfx(3) + styleHeaderMeta.Render("团队模板: ") + styleFooterKey.Render("◀ "+curPreset.label+" ▶")

		lines := []string{
			truncateANSI(styleMuted.Render("目标项目: "+repoLabel), innerW),
			"",
			pfx(0) + styleHeaderMeta.Render("会话名称: ") + renderSafeTextInput(m.launchNameInput),
		}
		lines = append(lines, renderWrappedRadioGroup(pfx(1)+styleHeaderMeta.Render("协调驱动: "), drvLabels, m.launchDriverIdx, innerW)...)
		lines = append(lines,
			truncateANSI(modelLine, innerW),
			truncateANSI(presetLine, innerW),
			truncateANSI(styleMuted.Render("  模板说明: "+curPreset.desc), innerW),
			truncateANSI(styleMuted.Render("  ✓=本机已检出 CLI，○=未在 PATH 检出；支持 6 大一等驱动"), innerW),
			"",
			pfx(4)+btn0+"   "+btn1,
			"",
			truncateANSI(styleMuted.Render("Enter 创建  │  ↑/↓ 换行  │  ←/→ 切换驱动/模型/模板  │  Esc 取消"), innerW),
		)
		return m.renderModalFrame("新建隔离 Hive Session", lines, width, height, boxW)

	case modalAddWorker:
		boxW := minInt(84, maxInt(44, width-6))
		if m.isPopupMode() {
			boxW = maxInt(44, width)
		}
		innerW := maxInt(20, boxW-4)
		m.addNameInput.Width = maxInt(18, innerW-16)
		m.addModelInput.Width = maxInt(18, innerW-16)
		m.addPathInput.Width = maxInt(18, innerW-16)
		m.addScopePathInput.Width = maxInt(18, innerW-16)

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
		curField := m.currentAddWorkerField()
		primaryOpts := m.addPrimaryRepoOptions()
		if m.addPrimaryRepoIdx < 0 || m.addPrimaryRepoIdx >= len(primaryOpts) {
			m.addPrimaryRepoIdx = 0
		}
		peerOpts := m.addRemotePeerOptions()
		if m.addRemotePeerIdx < 0 || m.addRemotePeerIdx >= len(peerOpts) {
			m.addRemotePeerIdx = 0
		}

		pfxField := func(f addWorkerField) string {
			if curField == f {
				return "▸ "
			}
			return "  "
		}
		modelRow := pfxField(addFieldModel) + styleHeaderMeta.Render("指定模型: ") + styleFooterKey.Render("◀ "+curModelChoice.label+" ▶")
		if curModelChoice.value == customModelSentinel {
			modelRow = pfxField(addFieldModel) + styleHeaderMeta.Render("自定义模型: ") + renderSafeTextInput(m.addModelInput) + styleMuted.Render(" (◀ 切回预设)")
		}
		var lines []string
		lines = append(lines, renderWrappedRadioGroup(pfxField(addFieldRole)+styleHeaderMeta.Render("角色职责: "), addRoleLabels, m.addRoleIdx, innerW)...)
		lines = append(lines, renderWrappedRadioGroup(pfxField(addFieldDriver)+styleHeaderMeta.Render("底层驱动: "), drvLabels, m.addDriverIdx, innerW)...)
		lines = append(lines, renderWrappedRadioGroup(pfxField(addFieldWorkspace)+styleHeaderMeta.Render("工作区:   "), addWorkspaceLabels, m.addWorkspaceIdx, innerW)...)
		lines = append(lines,
			pfxField(addFieldName)+styleHeaderMeta.Render("角色名称: ")+renderSafeTextInput(m.addNameInput),
			truncateANSI(modelRow, innerW),
		)
		if addWorkspaceChoices[m.addWorkspaceIdx] == "external" {
			pathLine := pfxField(addFieldExternalPath) + styleHeaderMeta.Render("已有目录: ") + renderSafeTextInput(m.addPathInput)
			if curField == addFieldExternalPath && m.pathInlineSuffix != "" {
				pathLine += styleMuted.Render("  → " + m.pathInlineSuffix)
			}
			lines = append(lines, pathLine)
			if curField == addFieldExternalPath && len(m.pathCandidates) > 0 {
				maxShow := minInt(4, len(m.pathCandidates))
				for i := 0; i < maxShow; i++ {
					cand := m.pathCandidates[i]
					if i == m.pathCandidateIdx {
						lines = append(lines, renderHighlightRow("    ▎ 📁 "+cand, innerW))
					} else {
						lines = append(lines, truncateANSI(styleMuted.Render("      📁 "+cand), innerW))
					}
				}
			}
		}
		if addWorkspaceChoices[m.addWorkspaceIdx] == "scoped_dir" {
			lines = append(lines, pfxField(addFieldScopePath)+styleHeaderMeta.Render("隔离目录: ")+renderSafeTextInput(m.addScopePathInput))
		}
		if len(m.status.Session.SubRepos) > 0 {
			curRepo := primaryOpts[m.addPrimaryRepoIdx]
			repoRow := pfxField(addFieldPrimaryRepo) + styleHeaderMeta.Render("主责子仓: ") + styleFooterKey.Render("◀ "+curRepo.label+" ▶")
			lines = append(lines, truncateANSI(repoRow, innerW))
		}
		curPeer := peerOpts[m.addRemotePeerIdx]
		peerSuffix := ""
		if m.addPeersLoading {
			peerSuffix = styleMuted.Render(" (加载节点中...)")
		} else if len(m.addPeerList) == 0 {
			peerSuffix = styleMuted.Render(" (无已配对远端节点)")
		}
		peerRow := pfxField(addFieldRemotePeer) + styleHeaderMeta.Render("执行节点: ") + styleFooterKey.Render("◀ "+curPeer.label+" ▶") + peerSuffix
		lines = append(lines, truncateANSI(peerRow, innerW))
		if m.addLifecycleIdx < 0 || m.addLifecycleIdx >= len(addLifecycleLabels) {
			m.addLifecycleIdx = 0
		}
		lines = append(lines, renderWrappedRadioGroup(pfxField(addFieldLifecycle)+styleHeaderMeta.Render("生命周期: "), addLifecycleLabels, m.addLifecycleIdx, innerW)...)
		lines = append(lines,
			"",
			truncateANSI(styleOK.Render("任意行 Enter 创建")+styleMuted.Render(" │ ↑/↓ 换行 │ ←/→ 切驱动/模型/子仓/节点 │ Esc 取消"), innerW),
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
