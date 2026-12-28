package tui

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/wanyakun/hive/internal/cockpit"
	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/sysproc"
)

type hostResourceSnapshot struct {
	TurnsFootprintMB int64
	SwapMB           int64
	FreeDiskGB       float64
	SampledAt        time.Time
}

type hostResourcesLoadedMsg struct {
	snap hostResourceSnapshot
}

type idlePanesSleptMsg struct {
	slept []cockpit.SleptPane
	at    time.Time
}

type settingsSavedMsg struct {
	themeID string
	limits  config.LimitsConfig
	err     error
}

type settingsFieldSpec struct {
	label string
	unit  string
	step  int
}

var settingsNumericSpecs = [5]settingsFieldSpec{
	{label: "单 Turn 物理足迹上限", unit: "MiB", step: 512},
	{label: "全机 Turn 汇总上限", unit: "MiB", step: 512},
	{label: "全机 Swap 熔断上限", unit: "MiB", step: 1024},
	{label: "系统盘最低安全余量", unit: "GiB", step: 1},
	{label: "空闲终端自动休眠", unit: "分钟", step: 5},
}

func memberPaneKey(sessionID, memberName string) string {
	return strings.TrimSpace(sessionID) + ":" + strings.TrimSpace(memberName)
}

func (m *BoardModel) initM4TerminalState() {
	if m.sleptPanes == nil {
		m.sleptPanes = make(map[string]time.Time)
	}
	if m.paneLastActive == nil {
		m.paneLastActive = make(map[string]time.Time)
	}
	cfg, err := config.LoadRepoConfig(m.effectiveRepoRoot())
	if err != nil || cfg == nil {
		cfg = config.DefaultConfig()
	}
	m.limitsCfg = cfg.Limits
}

func (m *BoardModel) isMemberPaneSlept(sessionID, memberName string) bool {
	if m.sleptPanes == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(memberName) == "" {
		return false
	}
	_, ok := m.sleptPanes[memberPaneKey(sessionID, memberName)]
	return ok
}

func (m *BoardModel) markMemberPaneActive(sessionID, memberName string, now time.Time) bool {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(memberName) == "" {
		return false
	}
	if m.paneLastActive == nil {
		m.paneLastActive = make(map[string]time.Time)
	}
	key := memberPaneKey(sessionID, memberName)
	m.paneLastActive[key] = now
	if m.sleptPanes != nil {
		if _, wasSlept := m.sleptPanes[key]; wasSlept {
			delete(m.sleptPanes, key)
			return true
		}
	}
	return false
}

func (m *BoardModel) collectActiveTurnPIDs() []int {
	seen := make(map[int]bool)
	var pids []int
	addFrom := func(members []store.Member) {
		for _, mem := range members {
			if mem.State == "working" && mem.ActiveTurnPID > 0 && !seen[mem.ActiveTurnPID] {
				seen[mem.ActiveTurnPID] = true
				pids = append(pids, mem.ActiveTurnPID)
			}
		}
	}
	addFrom(m.status.Members)
	for _, st := range m.sessionStatuses {
		addFrom(st.Members)
	}
	return pids
}

func (m *BoardModel) sampleHostResourcesCmd() tea.Cmd {
	pids := m.collectActiveTurnPIDs()
	return func() tea.Msg {
		var totalMB int64
		for _, pid := range pids {
			totalMB += sysproc.InspectProcessTreeFootprintMB(pid)
		}
		return hostResourcesLoadedMsg{
			snap: hostResourceSnapshot{
				TurnsFootprintMB: totalMB,
				SwapMB:           sysproc.InspectSystemSwapMB(),
				FreeDiskGB:       sysproc.InspectFreeDiskGB(os.TempDir()),
				SampledAt:        time.Now(),
			},
		}
	}
}

func (m *BoardModel) collectWorkingMemberKeys() map[string]bool {
	out := make(map[string]bool)
	addFrom := func(sid string, members []store.Member) {
		if strings.TrimSpace(sid) == "" {
			return
		}
		for _, mem := range members {
			if strings.EqualFold(strings.TrimSpace(mem.State), "working") {
				out[memberPaneKey(sid, mem.Name)] = true
			}
		}
	}
	addFrom(m.sessionID, m.status.Members)
	for sid, st := range m.sessionStatuses {
		addFrom(sid, st.Members)
	}
	return out
}

func (m *BoardModel) reapIdleTmuxPanesCmd(now time.Time) tea.Cmd {
	if !m.isCockpitLeft() && !m.opts.WorkspaceMode {
		return nil
	}
	idleMins := m.limitsCfg.IdleTerminalSleepMins
	if idleMins <= 0 {
		return nil
	}
	sleepFn := m.idleSleepFn
	if sleepFn == nil {
		if !cockpit.IsSupported() {
			return nil
		}
		sleepFn = cockpit.SleepIdleCenterPanes
	}

	tmuxSess := m.cockpitTmuxSession()
	activeSID := m.sessionID
	activeMem := ""
	if cur := m.currentMember(); cur != nil {
		activeMem = cur.Name
	}
	working := m.collectWorkingMemberKeys()
	lastAct := make(map[string]time.Time, len(m.paneLastActive))
	for k, v := range m.paneLastActive {
		lastAct[k] = v
	}

	return func() tea.Msg {
		slept, err := sleepFn(tmuxSess, cockpit.IdleSleepOptions{
			IdleMins:         idleMins,
			Now:              now,
			ActiveSessionID:  activeSID,
			ActiveMemberName: activeMem,
			WorkingMembers:   working,
			LastActivity:     lastAct,
		})
		if err != nil || len(slept) == 0 {
			return nil
		}
		return idlePanesSleptMsg{slept: slept, at: now}
	}
}

func formatMiBCompact(mb int64) string {
	if mb >= 1024 {
		return fmt.Sprintf("%.1fG", float64(mb)/1024.0)
	}
	return fmt.Sprintf("%dM", mb)
}

// renderCompactStatusBarLine renders a single high-density status bar showing:
// session / branch / active members / slept panes / memory & swap / disk health / settings shortcut.
func (m *BoardModel) renderCompactStatusBarLine(width int) string {
	sessName := strings.TrimSpace(m.status.Session.Name)
	if sessName == "" {
		sessName = "就绪"
	}
	working, activeTotal := activeMemberCounts(m.status.Members)

	var leftParts []string
	leftParts = append(leftParts, styleHeaderMeta.Render(truncateANSI(sessName, maxInt(8, width/4))))
	if m.gitCtx.IsGit && strings.TrimSpace(m.gitCtx.Branch) != "" {
		brStyle := lipgloss.NewStyle().Foreground(colorPrimary)
		leftParts = append(leftParts, brStyle.Render("⎇ "+truncateANSI(m.gitCtx.Branch, 16)))
	}
	if working > 0 {
		leftParts = append(leftParts, styleOK.Render(fmt.Sprintf("● %d/%d", working, activeTotal)))
	} else {
		leftParts = append(leftParts, styleMuted.Render(fmt.Sprintf("○ %d/%d", working, activeTotal)))
	}
	if len(m.sleptPanes) > 0 {
		leftParts = append(leftParts, styleMuted.Render(fmt.Sprintf("💤%d", len(m.sleptPanes))))
	}

	var rightParts []string
	if !m.hostRes.SampledAt.IsZero() {
		if m.hostRes.TurnsFootprintMB > 0 {
			memStr := "Mem " + formatMiBCompact(m.hostRes.TurnsFootprintMB)
			if m.limitsCfg.MaxTotalTurnsFootprintMB > 0 && m.hostRes.TurnsFootprintMB >= int64(m.limitsCfg.MaxTotalTurnsFootprintMB)*80/100 {
				rightParts = append(rightParts, styleWarn.Render(memStr))
			} else {
				rightParts = append(rightParts, styleMuted.Render(memStr))
			}
		}
		swapStr := "Swap " + formatMiBCompact(m.hostRes.SwapMB)
		if m.limitsCfg.MaxSystemSwapMB > 0 && m.hostRes.SwapMB >= int64(m.limitsCfg.MaxSystemSwapMB) {
			rightParts = append(rightParts, styleError.Render(swapStr))
		} else if m.limitsCfg.MaxSystemSwapMB > 0 && m.hostRes.SwapMB >= int64(m.limitsCfg.MaxSystemSwapMB)*75/100 {
			rightParts = append(rightParts, styleWarn.Render(swapStr))
		} else {
			rightParts = append(rightParts, styleMuted.Render(swapStr))
		}
		if m.hostRes.FreeDiskGB >= 0 {
			diskStr := fmt.Sprintf("Disk %.0fG", m.hostRes.FreeDiskGB)
			if m.limitsCfg.MinFreeDiskGB > 0 && m.hostRes.FreeDiskGB < float64(m.limitsCfg.MinFreeDiskGB) {
				rightParts = append(rightParts, styleError.Render(diskStr))
			} else if m.limitsCfg.MinFreeDiskGB > 0 && m.hostRes.FreeDiskGB < float64(m.limitsCfg.MinFreeDiskGB)*2 {
				rightParts = append(rightParts, styleWarn.Render(diskStr))
			} else {
				rightParts = append(rightParts, styleMuted.Render(diskStr))
			}
		}
	}
	if width >= 54 {
		rightParts = append(rightParts, styleFooterKey.Render("[^,]")+styleMuted.Render("设置"))
	}

	sep := styleDivider.Render(" │ ")
	left := strings.Join(leftParts, sep)
	right := strings.Join(rightParts, styleMuted.Render(" · "))
	if right == "" {
		return padRightANSI(left, width)
	}
	lw := visWidth(left)
	rw := visWidth(right)
	if lw+rw+2 <= width {
		return padRightANSI(left+strings.Repeat(" ", width-lw-rw)+right, width)
	}
	return padRightANSI(left+sep+right, width)
}

func (m *BoardModel) openSettingsModal() {
	cfg, err := config.LoadRepoConfig(m.effectiveRepoRoot())
	if err != nil || cfg == nil {
		cfg = config.DefaultConfig()
	}
	m.limitsCfg = cfg.Limits
	m.modal = modalSettings
	m.settingsFocus = 0
	m.settingsErr = ""
	m.themePrevID = m.themeID

	themes := AllThemes()
	m.settingsThemeIdx = 0
	for i, th := range themes {
		if th.ID == m.themeID {
			m.settingsThemeIdx = i
			break
		}
	}

	vals := [5]int{
		cfg.Limits.EffectiveMaxTurnFootprintMB(),
		cfg.Limits.MaxTotalTurnsFootprintMB,
		cfg.Limits.MaxSystemSwapMB,
		cfg.Limits.MinFreeDiskGB,
		cfg.Limits.IdleTerminalSleepMins,
	}
	for i := 0; i < 5; i++ {
		ti := newTextInput("0=关闭")
		ti.CharLimit = 8
		ti.Width = 10
		ti.SetValue(strconv.Itoa(vals[i]))
		ti.CursorEnd()
		ti.Blur()
		m.settingsInputs[i] = ti
	}
	m.syncSettingsFocus()
}

func (m *BoardModel) syncSettingsFocus() {
	for i := 0; i < 5; i++ {
		if m.settingsFocus == i+1 {
			m.settingsInputs[i].Focus()
		} else {
			m.settingsInputs[i].Blur()
		}
	}
}

func (m *BoardModel) adjustSettingsNumericField(fieldIdx, delta int) {
	if fieldIdx < 0 || fieldIdx >= 5 {
		return
	}
	cur, err := strconv.Atoi(strings.TrimSpace(m.settingsInputs[fieldIdx].Value()))
	if err != nil {
		cur = 0
	}
	next := cur + delta
	if next < 0 {
		next = 0
	}
	m.settingsInputs[fieldIdx].SetValue(strconv.Itoa(next))
	m.settingsInputs[fieldIdx].CursorEnd()
}

func (m *BoardModel) updateSettingsModal(msg tea.KeyMsg) tea.Cmd {
	key := msg.String()
	themes := AllThemes()
	const totalRows = 6 // 0=theme, 1..5=numeric limits

	switch key {
	case "up", "shift+tab":
		m.settingsFocus = (m.settingsFocus + totalRows - 1) % totalRows
		m.syncSettingsFocus()
		return nil
	case "down", "tab":
		m.settingsFocus = (m.settingsFocus + 1) % totalRows
		m.syncSettingsFocus()
		return nil
	case "left":
		if m.settingsFocus == 0 {
			m.settingsThemeIdx = (m.settingsThemeIdx + len(themes) - 1) % len(themes)
			m.themeID = ApplyTheme(themes[m.settingsThemeIdx].ID).ID
			return nil
		}
		idx := m.settingsFocus - 1
		m.adjustSettingsNumericField(idx, -settingsNumericSpecs[idx].step)
		return nil
	case "right", " ":
		if m.settingsFocus == 0 {
			m.settingsThemeIdx = (m.settingsThemeIdx + 1) % len(themes)
			m.themeID = ApplyTheme(themes[m.settingsThemeIdx].ID).ID
			return nil
		}
		if key == "right" {
			idx := m.settingsFocus - 1
			m.adjustSettingsNumericField(idx, settingsNumericSpecs[idx].step)
			return nil
		}
	case "enter":
		var parsed [5]int
		for i := 0; i < 5; i++ {
			raw := strings.TrimSpace(m.settingsInputs[i].Value())
			if raw == "" {
				parsed[i] = 0
				continue
			}
			v, err := strconv.Atoi(raw)
			if err != nil || v < 0 {
				m.settingsErr = fmt.Sprintf("%s 必须为非负整数", settingsNumericSpecs[i].label)
				return nil
			}
			parsed[i] = v
		}
		chosenTheme := themes[m.settingsThemeIdx].ID
		nextLimits := m.limitsCfg
		nextLimits.MaxTurnFootprintMB = parsed[0]
		nextLimits.MaxTurnRSSMB = parsed[0]
		nextLimits.MaxTotalTurnsFootprintMB = parsed[1]
		nextLimits.MaxSystemSwapMB = parsed[2]
		nextLimits.MinFreeDiskGB = parsed[3]
		nextLimits.IdleTerminalSleepMins = parsed[4]

		m.settingsErr = ""
		if !m.isPopupMode() {
			m.modal = modalNone
		}
		m.limitsCfg = nextLimits
		m.themeID = ApplyTheme(chosenTheme).ID
		return m.saveSettingsCmd(chosenTheme, nextLimits)
	}

	if m.settingsFocus >= 1 && m.settingsFocus <= 5 {
		idx := m.settingsFocus - 1
		var cmd tea.Cmd
		m.settingsInputs[idx], cmd = m.settingsInputs[idx].Update(msg)
		return cmd
	}
	return nil
}

func (m *BoardModel) saveSettingsCmd(themeID string, limits config.LimitsConfig) tea.Cmd {
	th := ThemeByID(themeID)
	wsMode := m.opts.WorkspaceMode
	st := m.buildCurrentFocusState()
	st.ThemeID = th.ID
	if m.isPopupMode() {
		st.SourceRole = "popup"
	}
	inCockpit := m.isCockpitLeft() || m.isCockpitRight() || m.isCockpitCenter()
	tmuxSess := m.cockpitTmuxSession()
	pal := CockpitPaletteForTheme(th)

	return func() tea.Msg {
		if err := config.SaveGlobalResourceLimits(limits); err != nil {
			return settingsSavedMsg{themeID: th.ID, limits: limits, err: err}
		}
		if err := SaveThemePreference(th.ID); err != nil {
			return settingsSavedMsg{themeID: th.ID, limits: limits, err: err}
		}
		_ = SaveIdleSleepPreference(limits.IdleTerminalSleepMins)
		if inCockpit || m.isPopupMode() {
			if wsMode {
				_ = cockpit.WriteWorkspaceFocus(st)
			} else if st.SessionID != "" {
				_ = cockpit.WriteFocusState(st)
			}
			_ = cockpit.ApplyCockpitThemePalette(tmuxSess, pal)
		}
		return settingsSavedMsg{themeID: th.ID, limits: limits}
	}
}

func (m *BoardModel) renderSettingsModal(width, height int) string {
	boxW := minInt(78, maxInt(42, width-6))
	if m.isPopupMode() {
		boxW = maxInt(42, width)
	}
	themes := AllThemes()
	curTheme := themes[0]
	if m.settingsThemeIdx >= 0 && m.settingsThemeIdx < len(themes) {
		curTheme = themes[m.settingsThemeIdx]
	}
	swatch := lipgloss.NewStyle().Foreground(lipgloss.Color(curTheme.Primary)).Render("●") +
		lipgloss.NewStyle().Foreground(lipgloss.Color(curTheme.Accent)).Render("●") +
		lipgloss.NewStyle().Foreground(lipgloss.Color(curTheme.Success)).Render("●") +
		lipgloss.NewStyle().Foreground(lipgloss.Color(curTheme.Warn)).Render("●")

	pfx := func(row int) string {
		if m.settingsFocus == row {
			return "▸ "
		}
		return "  "
	}

	lines := []string{
		pfx(0) + styleHeaderMeta.Render("配色主题:          ") + swatch + " " + styleFooterKey.Render("◀ "+curTheme.Name+" ▶") + styleMuted.Render(" ("+curTheme.ID+")"),
		"",
		styleSectionTitle.Render("L0 安全气囊与空闲回收阈值（写入 ~/.hive/config.toml）"),
	}

	for i := 0; i < 5; i++ {
		spec := settingsNumericSpecs[i]
		valNum, _ := strconv.Atoi(strings.TrimSpace(m.settingsInputs[i].Value()))
		extra := ""
		if spec.unit == "MiB" && valNum > 0 {
			extra = fmt.Sprintf(" (%.1f GiB)", float64(valNum)/1024.0)
		} else if valNum == 0 {
			extra = " (已关闭)"
		}
		lines = append(lines, fmt.Sprintf("%s%-18s %s %s%s",
			pfx(i+1),
			styleHeaderMeta.Render(spec.label+":"),
			renderSafeTextInput(m.settingsInputs[i]),
			styleMuted.Render(spec.unit),
			styleMuted.Render(extra),
		))
	}

	// Detected local Agent CLIs summary
	lines = append(lines, "", styleSectionTitle.Render("本机已检出 Agent CLI"))
	for _, cli := range m.ensureDetectedCLIs() {
		if !cli.Supported && !cli.Installed {
			continue
		}
		if cli.Installed {
			tag := styleOK.Render("✓ " + cli.ID)
			modelPart := ""
			if cli.DefaultModel != "" {
				modelPart = " " + styleFooterKey.Render("["+cli.DefaultModel+"]")
			}
			lines = append(lines, fmt.Sprintf("  %s%s  %s", tag, modelPart, styleMuted.Render(cli.Path)))
		} else {
			lines = append(lines, fmt.Sprintf("  %s  %s", styleMuted.Render("○ "+cli.ID), styleMuted.Render("未在 PATH 检出")))
		}
	}

	if m.settingsErr != "" {
		lines = append(lines, "", styleError.Render("✗ "+m.settingsErr))
	}
	lines = append(lines,
		"",
		styleMuted.Render("↑/↓ 切换项  │  ←/→ 调整步进或直接输入数字  │  Enter 保存落盘  │  Esc 取消"),
	)
	return m.renderModalFrame("设置中心 (Ctrl+, / /settings)", lines, width, height, boxW)
}
