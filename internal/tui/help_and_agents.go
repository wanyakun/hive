package tui

import (
	"fmt"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/wanyakun/hive/internal/cockpit"
	"github.com/wanyakun/hive/internal/driver"
)

const customModelSentinel = "__custom__"

type modelChoice struct {
	value string // "" = inherit CLI default, customModelSentinel = custom input, else explicit model name
	label string
}

func (m *BoardModel) ensureDetectedCLIs() []driver.DetectedAgentCLI {
	if len(m.detectedCLIs) == 0 {
		if m.cliScannerFn != nil {
			m.detectedCLIs = m.cliScannerFn()
		} else {
			m.detectedCLIs = driver.ScanInstalledAgentCLIs()
		}
	}
	return m.detectedCLIs
}

func (m *BoardModel) supportedCLIChoices() []driver.DetectedAgentCLI {
	all := m.ensureDetectedCLIs()
	var installed, rest []driver.DetectedAgentCLI
	for _, c := range all {
		if !c.Supported {
			continue
		}
		if c.Installed {
			installed = append(installed, c)
		} else {
			rest = append(rest, c)
		}
	}
	out := append(installed, rest...)
	if len(out) == 0 {
		return []driver.DetectedAgentCLI{
			{ID: "agy", Name: "Antigravity", Binary: "agy", Supported: true, Models: []string{"gemini-4-carbon-high", "gemini-4-neon-xhigh", "gemini-4-neon-high", "gemini-4-helium-high"}},
			{ID: "codex", Name: "OpenAI Codex", Binary: "codex", Supported: true, Models: []string{"gpt-5.4", "gpt-5.3-codex", "o3", "o4-mini"}},
			{ID: "claude", Name: "Claude Code", Binary: "claude", Supported: true, Models: []string{"opus", "sonnet", "haiku"}},
			{ID: "gemini", Name: "Gemini CLI", Binary: "gemini", Supported: true, Models: []string{"gemini-2.5-pro", "gemini-2.5-flash", "gemini-2.5-flash-lite"}},
			{ID: "opencode", Name: "OpenCode", Binary: "opencode", Supported: true, Models: []string{"anthropic/claude-sonnet-4-5", "openai/gpt-5.4", "google/gemini-2.5-pro"}},
			{ID: "acp", Name: "ACP Agent", Binary: "acp-agent", Supported: true, Models: []string{"default"}},
		}
	}
	return out
}

func (m *BoardModel) formatDriverChoiceLabel(c driver.DetectedAgentCLI) string {
	mark := "○"
	if c.Installed {
		mark = "✓"
	}
	return fmt.Sprintf("%s %s", mark, c.ID)
}

func (m *BoardModel) modelChoicesForDriver(driverID string) []modelChoice {
	id := strings.ToLower(strings.TrimSpace(driverID))
	var presets []string
	var defModel string
	for _, c := range m.ensureDetectedCLIs() {
		if c.ID == id {
			presets = c.Models
			defModel = c.DefaultModel
			break
		}
	}
	defaultLabel := "继承 CLI 默认"
	if defModel != "" {
		defaultLabel = fmt.Sprintf("继承默认 (%s)", defModel)
	} else if id == "claude" {
		defaultLabel = "继承 Claude 默认"
	}
	choices := []modelChoice{{value: "", label: defaultLabel}}
	for _, p := range presets {
		choices = append(choices, modelChoice{value: p, label: p})
	}
	choices = append(choices, modelChoice{value: customModelSentinel, label: "自定义输入..."})
	return choices
}

func (m *BoardModel) isPopupMode() bool {
	return strings.TrimSpace(m.opts.PopupModalKind) != ""
}

// launchGlobalPopupCmd opens a centered cross-column tmux display-popup running `hive _cockpit-modal`
// when operating inside the 3-column tmux cockpit (outside unit tests or explicit inline fallback).
func (m *BoardModel) launchGlobalPopupCmd(kind, title, repoRoot, memberName string) (bool, tea.Cmd) {
	if !m.isCockpitMode() || m.isPopupMode() {
		return false, nil
	}
	// Only use tmux display-popup when running in a real tmux pane (TMUX set) or when a test injects popupLauncherFn.
	if m.popupLauncherFn == nil && (strings.TrimSpace(os.Getenv("TMUX")) == "" || !cockpit.IsSupported()) {
		return false, nil
	}

	args := []string{"--kind", kind}
	if strings.TrimSpace(m.sessionID) != "" {
		args = append(args, "-s", m.sessionID)
	}
	if strings.TrimSpace(repoRoot) != "" {
		args = append(args, "--repo", repoRoot)
	}
	if strings.TrimSpace(memberName) != "" {
		args = append(args, "--member", memberName)
	}

	tmuxSess := m.cockpitTmuxSession()
	launcher := m.popupLauncherFn
	if launcher == nil {
		exe, _ := os.Executable()
		launcher = func(sess, popupTitle string, wPct, hPct int, extra ...string) error {
			return cockpit.OpenGlobalPopup(exe, sess, popupTitle, wPct, hPct, extra...)
		}
	}
	return true, func() tea.Msg {
		err := launcher(tmuxSess, title, 78, 74, args...)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return popupClosedRefreshMsg{kind: kind}
	}
}

type popupClosedRefreshMsg struct {
	kind string
}

// renderModalFrame fills the whole window cleanly inside tmux display-popup (avoiding double borders),
// and falls back to centerOverlayBox when rendering inline inside a normal pane.
func (m *BoardModel) renderModalFrame(title string, contentLines []string, width, height, preferredW int) string {
	if m.isPopupMode() {
		return clampFrame(renderFlatPanel(title, true, contentLines, width, height), width, height)
	}
	return centerOverlayBox(title, contentLines, width, height, preferredW)
}

func (m *BoardModel) touchWorkspaceFocusAfterPopup(overrideSessionID, overrideRepoRoot string) {
	st, _, err := cockpit.ReadWorkspaceFocus()
	if err != nil {
		st = m.buildCurrentFocusState()
	}
	if strings.TrimSpace(overrideSessionID) != "" {
		st.SessionID = strings.TrimSpace(overrideSessionID)
	}
	if strings.TrimSpace(overrideRepoRoot) != "" {
		st.RepoRoot = strings.TrimSpace(overrideRepoRoot)
	}
	if strings.TrimSpace(m.themeID) != "" {
		st.ThemeID = m.themeID
	}
	st.SourceRole = "popup"
	st.UpdatedAt = time.Now().UnixNano()
	_ = cockpit.WriteWorkspaceFocus(st)
}

func (m *BoardModel) openAddProjectAction() tea.Cmd {
	if launched, cmd := m.launchGlobalPopupCmd("add-project", " 添加项目目录 (0 强制 Worktree) ", "", ""); launched {
		return cmd
	}
	m.openAddProjectModal()
	return nil
}

func (m *BoardModel) openLaunchpadAction(repoRoot string) tea.Cmd {
	target := strings.TrimSpace(repoRoot)
	if target == "" {
		target = m.activeProjectRoot()
	}
	if launched, cmd := m.launchGlobalPopupCmd("new-session", " 新建隔离 Hive Session ", target, ""); launched {
		return cmd
	}
	m.openLaunchpadModalForRepo(target)
	return nil
}

func (m *BoardModel) openAddWorkerAction() tea.Cmd {
	if launched, cmd := m.launchGlobalPopupCmd("add-worker", " 添加团队新角色 ", m.activeProjectRoot(), ""); launched {
		return cmd
	}
	return m.openAddWorkerModal()
}

func (m *BoardModel) openSwitchModelAction() tea.Cmd {
	mem := m.currentMember()
	if mem == nil {
		return nil
	}
	if launched, cmd := m.launchGlobalPopupCmd("switch-model", fmt.Sprintf(" 切换 @%s 模型 ", mem.Name), "", mem.Name); launched {
		return cmd
	}
	m.openSwitchModelModal()
	return nil
}

func (m *BoardModel) openSettingsAction() tea.Cmd {
	if launched, cmd := m.launchGlobalPopupCmd("settings", " 设置中心 (Ctrl+,) ", "", ""); launched {
		return cmd
	}
	m.openSettingsModal()
	return nil
}

func (m *BoardModel) openHelpAction() tea.Cmd {
	if launched, cmd := m.launchGlobalPopupCmd("help", " Hive 系统介绍与快捷键中心 (?) ", "", ""); launched {
		return cmd
	}
	m.openHelpModal()
	return nil
}

func (m *BoardModel) openPaletteAction() tea.Cmd {
	if launched, cmd := m.launchGlobalPopupCmd("palette", " 全局快速面板 (Ctrl+K) ", "", ""); launched {
		return cmd
	}
	m.openQuickPaletteModal()
	return nil
}

func (m *BoardModel) refreshPathCompletion(rawInput string) {
	cands, suffix := CompleteDirectoryPaths(rawInput, m.activeWorkspaceDir(), "", 8)
	m.pathCandidates = cands
	m.pathInlineSuffix = suffix
	if m.pathCandidateIdx >= len(cands) {
		m.pathCandidateIdx = 0
	}
	if m.pathCandidateIdx < 0 {
		m.pathCandidateIdx = 0
	}
}

func (m *BoardModel) openHelpModal() {
	m.modal = modalHelp
	m.helpScroll = 0
}

func (m *BoardModel) updateHelpModal(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "q", "?", "enter":
		if m.isPopupMode() {
			m.Close()
			return tea.Quit
		}
		m.modal = modalNone
		return nil
	case "up", "k":
		if m.helpScroll > 0 {
			m.helpScroll--
		}
	case "down", "j":
		m.helpScroll++
	case "pgup", "ctrl+u":
		m.helpScroll = maxInt(0, m.helpScroll-8)
	case "pgdown", "ctrl+d":
		m.helpScroll += 8
	}
	return nil
}

func (m *BoardModel) renderHelpModal(width, height int) string {
	boxW := minInt(86, maxInt(46, width-6))
	if m.isPopupMode() {
		boxW = maxInt(44, width-2)
	}
	innerW := maxInt(20, boxW-4)

	var all []string
	all = append(all,
		styleSectionTitle.Render("一、Hive 系统核心介绍"),
		"  • "+styleHeaderMeta.Render("三层隔离模型：")+"项目目录 ➔ 一等公民 Hive Session ➔ 异构多 Agent 团队（agy / codex / claude / gemini / opencode / acp）",
		"  • "+styleHeaderMeta.Render("0 强制 Worktree：")+"任意文件夹、主 Git 仓或 Linked Worktree 直接纳入；Worktree 下沉为角色级按需选择",
		"  • "+styleHeaderMeta.Render("共驾不打断唤醒：")+"打开原生 CLI 即亮绿色在线状态点，新任务自动投递前台终端；关窗秒回无头托管",
		"  • "+styleHeaderMeta.Render("L0 安全气囊：")+"单 Turn 6G / 全机汇总 10G 物理足迹 + 12G Swap + 8G 磁盘熔断 + 递归整树清除孤儿",
		"",
		styleDivider.Render(strings.Repeat("─", innerW)),
		styleSectionTitle.Render("二、快捷键速查表"),
		"",
		styleHeaderMeta.Render("  跨列焦点与布局"),
		"    Shift+← / Shift+→  三列（含原生 agy/codex/claude CLI）全对称零冲突切列（推荐）",
		"    Option+← / →       备选三列全对称切列；鼠标点击任意列亦可直接切换焦点",
		"    F1 / F2 / F3       一键直达 左栏 / 中列 / 右栏；鼠标按住轻细边框丝滑调宽",
		"    ← / →              仅用于左栏项目树 / 右栏文件树的目录折叠与展开，绝不误切面板",
		"    [ / Option+[ / [◧] 折叠 / 展开左侧导航栏（单侧折叠时另一侧顶栏自动浮现恢复按钮）",
		"    ] / z / Option+]   折叠 / 展开最右监控栏（双侧全折自动开启顶部可点击恢复条）",
		"",
		styleHeaderMeta.Render("  项目、会话与角色操作"),
		"    + / Ctrl+O         全局大弹窗添加项目目录（支持 Tab / ↑↓ / → 实时目录自动补全）",
		"    n / N              全局大弹窗新建隔离 Hive Session（自动探测本机 CLI + 模型联动）",
		"    Enter              中列打开/唤醒原生 CLI（working 态实时跟随，空闲休眠态秒级 --resume）",
		"    Space / .          打开角色 / Session / 项目上下文菜单（换模型 / 切写锁 / 暂停 / 删除）",
		"    T / f              在中列打开当前真实工作树目录的 Shell 终端 / 代码与红绿 Diff 阅读器",
		"",
		styleHeaderMeta.Render("  全局弹窗与系统工具"),
		"    Ctrl+K             全局快速命令与跳转面板（Session / @成员 / 文件 / 记忆 / 触发器 / 远端节点 / 归档）",
		"    Ctrl+, / ,         设置中心（主题热切 / L0 内存·Swap·磁盘阈值 / 空闲终端休眠分钟数）",
		"    ? / /help          打开本系统介绍与快捷键中心",
		"    /                  临时呼出命令行（/memory /triggers /peers /archive-memory /settings /add /lock /quit）",
	)

	// Show detected CLIs summary at bottom of help.
	var cliTags []string
	for _, c := range m.ensureDetectedCLIs() {
		if c.Installed {
			cliTags = append(cliTags, styleOK.Render("✓ "+c.ID))
		}
	}
	if len(cliTags) > 0 {
		all = append(all,
			"",
			styleMuted.Render("  本机已检出 Agent CLI:"),
			"    "+strings.Join(cliTags, "  "),
		)
	}

	maxBody := maxInt(6, height-8)
	if m.isPopupMode() {
		maxBody = maxInt(6, height-6)
	}
	if m.helpScroll > maxInt(0, len(all)-maxBody) {
		m.helpScroll = maxInt(0, len(all)-maxBody)
	}
	end := minInt(len(all), m.helpScroll+maxBody)
	visible := append([]string{}, all[m.helpScroll:end]...)
	visible = append(visible,
		"",
		styleMuted.Render("↑/↓ 或 PgUp/PgDn 滚动  │  Esc / q / ? 关闭"),
	)
	return m.renderModalFrame("Hive 系统介绍与快捷键中心 (?)", visible, width, height, boxW)
}
