package cockpit

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/ptyhost"
)

const (
	TmuxSocketName       = "hive"
	WorkspaceTmuxSession = "hive_workspace"
	LeftWidthCols        = 38
	RightWidthCols       = 46
	MinLeftWidthCols     = 24
	MaxLeftWidthCols     = 76
	MinRightWidthCols    = 30
	MaxRightWidthCols    = 96
	PlaceholderRoleID    = "__placeholder__"
)

// FocusState is persisted atomically under ~/.hive/run/workspace_focus.json (or legacy focus-<sid>.json)
// so Left / Center / Right cockpit panes stay synchronized in <50ms across Projects, Sessions, Members,
// Center Tabs (Agent / Shell / Code / Diff), and active Theme without daemon restarts.
type FocusState struct {
	SessionID     string `json:"session_id"`
	RepoRoot      string `json:"repo_root,omitempty"`
	MemberName    string `json:"member_name,omitempty"`
	IsPlan        bool   `json:"is_plan,omitempty"`
	IsAddMember   bool   `json:"is_add_member,omitempty"`
	IsProjectNode bool   `json:"is_project_node,omitempty"`
	CenterMode    string `json:"center_mode,omitempty"`  // "" | "agent" | "shell" | "file" | "diff"
	PreviewRoot   string `json:"preview_root,omitempty"` // real worktree directory for file/diff preview
	PreviewPath   string `json:"preview_path,omitempty"` // relative slash path inside PreviewRoot
	PreviewMode   string `json:"preview_mode,omitempty"` // "file" | "diff"
	ThemeID        string `json:"theme_id,omitempty"`
	SourceRole     string `json:"source_role,omitempty"` // "left" | "center" | "right" | "popup" | "toggle"
	TreeKey        string `json:"tree_key,omitempty"`    // exact sidebar tree node stableKey
	LeftCollapsed  bool   `json:"left_collapsed,omitempty"`
	RightCollapsed bool   `json:"right_collapsed,omitempty"`
	UpdatedAt      int64  `json:"updated_at"`
}

// CockpitPalette describes the layered surface and subtle border colors for tmux panes & popups.
type CockpitPalette struct {
	SidebarBg      string
	CanvasBg       string
	PopupBg        string
	TextFg         string
	BorderFg       string
	ActiveBorderFg string
}

// PaletteForThemeID maps a Hive theme_id (or legacy alias) to its layered tmux surface palette (defaults to Hive Dark).
func PaletteForThemeID(themeID string) CockpitPalette {
	switch strings.ToLower(strings.TrimSpace(themeID)) {
	case "hive-light", "light":
		return CockpitPalette{
			SidebarBg:      "#F4F4F5",
			CanvasBg:       "#FFFFFF",
			PopupBg:        "#FFFFFF",
			TextFg:         "#0A0A0A",
			BorderFg:       "#E4E4E7",
			ActiveBorderFg: "#D4D4D8",
		}
	case "tokyo-night":
		return CockpitPalette{
			SidebarBg:      "#16161E",
			CanvasBg:       "#1A1B26",
			PopupBg:        "#1F2335",
			TextFg:         "#C0CAF5",
			BorderFg:       "#292E42",
			ActiveBorderFg: "#3B4261",
		}
	case "catppuccin-mocha", "catppuccin", "mocha":
		return CockpitPalette{
			SidebarBg:      "#181825",
			CanvasBg:       "#1E1E2E",
			PopupBg:        "#24273A",
			TextFg:         "#CDD6F4",
			BorderFg:       "#313244",
			ActiveBorderFg: "#45475A",
		}
	case "catppuccin-latte", "latte":
		return CockpitPalette{
			SidebarBg:      "#E6E9EF",
			CanvasBg:       "#EFF1F5",
			PopupBg:        "#FFFFFF",
			TextFg:         "#4C4F69",
			BorderFg:       "#CCD0DA",
			ActiveBorderFg: "#BCC0CC",
		}
	case "nord":
		return CockpitPalette{
			SidebarBg:      "#242933",
			CanvasBg:       "#2E3440",
			PopupBg:        "#3B4252",
			TextFg:         "#D8DEE9",
			BorderFg:       "#3B4252",
			ActiveBorderFg: "#4C566A",
		}
	case "gruvbox-dark", "gruvbox":
		return CockpitPalette{
			SidebarBg:      "#1D2021",
			CanvasBg:       "#282828",
			PopupBg:        "#32302F",
			TextFg:         "#EBDBB2",
			BorderFg:       "#3C3836",
			ActiveBorderFg: "#504945",
		}
	case "gruvbox-light":
		return CockpitPalette{
			SidebarBg:      "#F2E5BC",
			CanvasBg:       "#FBF1C7",
			PopupBg:        "#FBF1C7",
			TextFg:         "#3C3836",
			BorderFg:       "#D5C4A1",
			ActiveBorderFg: "#BDAE93",
		}
	default:
		return CockpitPalette{
			SidebarBg:      "#18181A",
			CanvasBg:       "#0F0F10",
			PopupBg:        "#1C1C1F",
			TextFg:         "#F0F0F0",
			BorderFg:       "#2A2A2E",
			ActiveBorderFg: "#3F3F46",
		}
	}
}

// ResolveActiveCockpitPalette reads <HIVE_HOME>/ui-prefs.json to resolve the active theme's cockpit palette.
func ResolveActiveCockpitPalette() CockpitPalette {
	paths, err := config.ResolveHomePaths()
	if err != nil {
		return PaletteForThemeID("hive-dark")
	}
	raw, err := os.ReadFile(filepath.Join(paths.Root, "ui-prefs.json"))
	if err != nil {
		return PaletteForThemeID("hive-dark")
	}
	var prefs map[string]any
	if err := json.Unmarshal(raw, &prefs); err != nil {
		return PaletteForThemeID("hive-dark")
	}
	if id, ok := prefs["theme_id"].(string); ok && strings.TrimSpace(id) != "" {
		return PaletteForThemeID(id)
	}
	return PaletteForThemeID("hive-dark")
}

func normalizeCockpitPalette(pal CockpitPalette) CockpitPalette {
	def := ResolveActiveCockpitPalette()
	if strings.TrimSpace(pal.SidebarBg) == "" {
		pal.SidebarBg = def.SidebarBg
	}
	if strings.TrimSpace(pal.CanvasBg) == "" {
		pal.CanvasBg = def.CanvasBg
	}
	if strings.TrimSpace(pal.PopupBg) == "" {
		pal.PopupBg = def.PopupBg
	}
	if strings.TrimSpace(pal.TextFg) == "" {
		pal.TextFg = def.TextFg
	}
	if strings.TrimSpace(pal.BorderFg) == "" {
		pal.BorderFg = def.BorderFg
	}
	if strings.TrimSpace(pal.ActiveBorderFg) == "" {
		pal.ActiveBorderFg = def.ActiveBorderFg
	}
	return pal
}

func setPaneSurfaceStyle(paneID, style string) {
	if strings.TrimSpace(paneID) == "" || strings.TrimSpace(style) == "" {
		return
	}
	// Use pane-level window-style / window-active-style options instead of `select-pane -P`,
	// because `select-pane -t <pane> -P` steals active keyboard focus into <pane>!
	_, _ = runTmux("set-option", "-p", "-t", paneID, "window-style", style)
	_, _ = runTmux("set-option", "-p", "-t", paneID, "window-active-style", style)
}

func applyCenterPaneSurface(paneID string) {
	if strings.TrimSpace(paneID) == "" {
		return
	}
	pal := ResolveActiveCockpitPalette()
	setPaneSurfaceStyle(paneID, fmt.Sprintf("bg=%s,fg=%s", pal.CanvasBg, pal.TextFg))
}

// WorkspaceFocusPath returns ~/.hive/run/workspace_focus.json for the unified 3-column workspace.
func WorkspaceFocusPath() (string, error) {
	paths, err := config.ResolveHomePaths()
	if err != nil {
		return "", err
	}
	return filepath.Join(paths.Root, "run", "workspace_focus.json"), nil
}

// FocusStatePath returns ~/.hive/run/focus-<sid>.json (or workspace_focus.json when sessionID is empty).
func FocusStatePath(sessionID string) (string, error) {
	if strings.TrimSpace(sessionID) == "" || sessionID == WorkspaceTmuxSession {
		return WorkspaceFocusPath()
	}
	paths, err := config.ResolveHomePaths()
	if err != nil {
		return "", err
	}
	return filepath.Join(paths.Root, "run", "focus-"+sanitizeID(sessionID)+".json"), nil
}

func writeJSONAtomic(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readFocusFile(path string) (FocusState, time.Time, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return FocusState{}, time.Time{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return FocusState{}, fi.ModTime(), err
	}
	var st FocusState
	if err := json.Unmarshal(raw, &st); err != nil {
		return FocusState{}, fi.ModTime(), err
	}
	return st, fi.ModTime(), nil
}

// WriteWorkspaceFocus atomically publishes unified workspace selection, center viewer request, and theme.
func WriteWorkspaceFocus(st FocusState) error {
	p, err := WorkspaceFocusPath()
	if err != nil {
		return err
	}
	if st.UpdatedAt == 0 {
		st.UpdatedAt = time.Now().UnixNano()
	}
	return writeJSONAtomic(p, st)
}

// ReadWorkspaceFocus reads the latest unified workspace FocusState.
func ReadWorkspaceFocus() (FocusState, time.Time, error) {
	p, err := WorkspaceFocusPath()
	if err != nil {
		return FocusState{}, time.Time{}, err
	}
	return readFocusFile(p)
}

// WriteFocusState atomically publishes the selected member/plan for per-session cross-pane sync.
func WriteFocusState(st FocusState) error {
	if strings.TrimSpace(st.SessionID) == "" {
		return WriteWorkspaceFocus(st)
	}
	p, err := FocusStatePath(st.SessionID)
	if err != nil {
		return err
	}
	if st.UpdatedAt == 0 {
		st.UpdatedAt = time.Now().UnixNano()
	}
	return writeJSONAtomic(p, st)
}

// ReadFocusState reads the latest FocusState written by the left roster pane.
func ReadFocusState(sessionID string) (FocusState, time.Time, error) {
	p, err := FocusStatePath(sessionID)
	if err != nil {
		return FocusState{}, time.Time{}, err
	}
	return readFocusFile(p)
}

// TmuxSessionName returns the isolated tmux session name for a legacy per-session cockpit.
func TmuxSessionName(sessionID string) string {
	if strings.TrimSpace(sessionID) == "" || sessionID == WorkspaceTmuxSession {
		return WorkspaceTmuxSession
	}
	return "hive_" + sanitizeID(sessionID)
}

// AgentPaneRole returns the globally unique @hive_role identifier for a member's native CLI pane in hive_workspace.
func AgentPaneRole(sessionID, memberName string) string {
	return "agent:" + sanitizeID(sessionID) + ":" + sanitizeID(memberName)
}

// ParseAgentPaneRole parses an @hive_role string formatted as "agent:<sessionID>:<memberName>".
func ParseAgentPaneRole(role string) (sessionID, memberName string, ok bool) {
	if !strings.HasPrefix(role, "agent:") {
		return "", "", false
	}
	parts := strings.SplitN(role, ":", 3)
	if len(parts) != 3 || strings.TrimSpace(parts[1]) == "" || strings.TrimSpace(parts[2]) == "" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// ShellPaneRole returns the globally unique @hive_role identifier for a member/project interactive shell pane.
func ShellPaneRole(sessionID, memberName string) string {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		sid = "project"
	}
	mem := strings.TrimSpace(memberName)
	if mem == "" {
		mem = "shell"
	}
	return "shell:" + sanitizeID(sid) + ":" + sanitizeID(mem)
}

// StandalonePaneRole returns the unique @hive_role identifier for a shared standalone Agent PTY pane.
func StandalonePaneRole(ptyID string) string {
	return "sharedpty:" + sanitizeID(strings.TrimSpace(ptyID))
}

// ParseShellPaneRole parses an @hive_role string formatted as "shell:<sessionID>:<memberName>".
func ParseShellPaneRole(role string) (sessionID, memberName string, ok bool) {
	if !strings.HasPrefix(role, "shell:") {
		return "", "", false
	}
	parts := strings.SplitN(role, ":", 3)
	if len(parts) != 3 || strings.TrimSpace(parts[1]) == "" || strings.TrimSpace(parts[2]) == "" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// IsSupported reports whether the zero-nesting private tmux 3-column cockpit is available on this host.
func IsSupported() bool {
	if runtime.GOOS == "windows" {
		return false
	}
	_, err := exec.LookPath("tmux")
	return err == nil
}

func sanitizeID(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "default"
	}
	return b.String()
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func cleanEnvWithoutOuterTmux() []string {
	env := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

var tmuxExecFn = runTmuxDirect

func runTmux(args ...string) (string, error) {
	return tmuxExecFn(args...)
}

func runTmuxDirect(args ...string) (string, error) {
	full := append([]string{"-L", TmuxSocketName}, args...)
	cmd := exec.Command("tmux", full...)
	cmd.Env = cleanEnvWithoutOuterTmux()
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func resolveHiveBin(hiveBin string) string {
	if strings.TrimSpace(hiveBin) != "" {
		return hiveBin
	}
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		return exe
	}
	return "hive"
}

func buildHealShellSnippet(hiveBin, sess string) string {
	return fmt.Sprintf("%s _cockpit-heal --tmux-session %s >/dev/null 2>&1 || true",
		shellQuote(resolveHiveBin(hiveBin)), shellQuote(resolveTmuxSession(sess)))
}

func resolveTmuxSession(tmuxSess string) string {
	if strings.TrimSpace(tmuxSess) == "" {
		return WorkspaceTmuxSession
	}
	return tmuxSess
}

// BuildShellCommand constructs the interactive shell launch command rooted at workDir.
func BuildShellCommand(workDir, label string) string {
	sh := strings.TrimSpace(os.Getenv("SHELL"))
	if sh == "" {
		sh = "/bin/zsh"
		if _, err := os.Stat(sh); err != nil {
			sh = "/bin/sh"
		}
	}
	banner := fmt.Sprintf("HIVE Shell · %s · %s", label, workDir)
	return fmt.Sprintf("printf '\\033[36m── %s ──\\033[0m\\n'; exec %s -l",
		strings.ReplaceAll(banner, "'", ""), shellQuote(sh))
}

func writeCommonTmuxSetup(sb *strings.Builder, sess, hiveBin string) {
	pal := ResolveActiveCockpitPalette()
	borderStyle := fmt.Sprintf("fg=%s,bg=%s", pal.BorderFg, pal.SidebarBg)
	activeBorderStyle := fmt.Sprintf("fg=%s,bg=%s", pal.ActiveBorderFg, pal.SidebarBg)
	opts := [][]string{
		{"set-option", "-t", sess, "status", "off"},
		{"set-option", "-t", sess, "mouse", "on"},
		{"set-option", "-t", sess, "default-terminal", "tmux-256color"},
		{"set-option", "-t", sess, "set-clipboard", "on"},
		{"set-option", "-t", sess, "extended-keys", "on"},
		{"set-option", "-t", sess, "allow-passthrough", "all"},
		{"set-option", "-t", sess, "pane-border-lines", "single"},
		{"set-option", "-t", sess, "pane-border-indicators", "off"},
		{"set-option", "-t", sess, "pane-border-style", borderStyle},
		{"set-option", "-t", sess, "pane-active-border-style", activeBorderStyle},
		{"set-option", "-t", sess, "focus-events", "on"},
		{"set-option", "-t", sess, "history-limit", "50000"},
	}
	for _, o := range opts {
		sb.WriteString("tmux -L " + TmuxSocketName)
		for _, tok := range o {
			sb.WriteByte(' ')
			sb.WriteString(shellQuote(tok))
		}
		sb.WriteByte('\n')
	}
	// Auto-heal center column whenever any center CLI/Shell pane exits.
	healHook := fmt.Sprintf("run-shell %s", shellQuote(buildHealShellSnippet(hiveBin, sess)))
	fmt.Fprintf(sb, "tmux -L %s set-hook -t %s pane-exited %s\n", TmuxSocketName, shellQuote(sess), shellQuote(healHook))
	// Enable OSC-8 hyperlinks tracking so `#{mouse_hyperlink}` resolves terminal links natively.
	fmt.Fprintf(sb, "tmux -L %s set-option -as terminal-features %s\n", TmuxSocketName, shellQuote(",*:hyperlinks"))
	for _, args := range centerLinkMouseBindings(hiveBin) {
		sb.WriteString("tmux -L " + TmuxSocketName)
		for _, tok := range args {
			sb.WriteByte(' ')
			sb.WriteString(shellQuote(tok))
		}
		sb.WriteByte('\n')
	}
	// Seamless prefix-free pane focus switching across all 3 columns (including native Agent CLIs):
	// Shift+Left/Right, Alt+Arrows & F1/F2/F3.
	fmt.Fprintf(sb, "tmux -L %s bind-key -n S-Left select-pane -L\n", TmuxSocketName)
	fmt.Fprintf(sb, "tmux -L %s bind-key -n S-Right select-pane -R\n", TmuxSocketName)
	fmt.Fprintf(sb, "tmux -L %s bind-key -n M-Left select-pane -L\n", TmuxSocketName)
	fmt.Fprintf(sb, "tmux -L %s bind-key -n M-Right select-pane -R\n", TmuxSocketName)
	fmt.Fprintf(sb, "tmux -L %s bind-key -n M-Up select-pane -U\n", TmuxSocketName)
	fmt.Fprintf(sb, "tmux -L %s bind-key -n M-Down select-pane -D\n", TmuxSocketName)
	bindSlot := func(key, slot string) {
		inner := fmt.Sprintf(
			`S=$(tmux -L %s display-message -p '#{session_name}'); P=$(tmux -L %s list-panes -t "${S}:main" -F '#{pane_id} #{@hive_slot}' | awk '$2=="%s"{print $1;exit}'); [ -n "$P" ] && tmux -L %s select-pane -t "$P"`,
			TmuxSocketName, TmuxSocketName, slot, TmuxSocketName,
		)
		fmt.Fprintf(sb, "tmux -L %s bind-key -n %s run-shell %s\n", TmuxSocketName, key, shellQuote(inner))
	}
	bindSlot("F1", "left")
	bindSlot("F2", "center")
	bindSlot("F3", "right")
	bindToggleSide := func(key, side string) {
		inner := fmt.Sprintf(
			`S=$(tmux -L %s display-message -p '#{session_name}'); %s _cockpit-toggle-side --tmux-session "$S" --side %s >/dev/null 2>&1 || true`,
			TmuxSocketName, shellQuote(resolveHiveBin(hiveBin)), side,
		)
		fmt.Fprintf(sb, "tmux -L %s bind-key -n %s run-shell %s\n", TmuxSocketName, key, shellQuote(inner))
	}
	bindToggleSide("M-[", "left")
	bindToggleSide("M-]", "right")
	bindToggleSide("MouseDown1StatusLeft", "left")
	bindToggleSide("MouseDown1StatusRight", "right")
}

// ApplyCockpitThemePalette applies subtle single-line dividers and layered per-slot pane
// background/foreground colors (left/right sidebars vs center canvas) to a live tmux session.
func ApplyCockpitThemePalette(tmuxSess string, pal CockpitPalette) error {
	if !IsSupported() {
		return nil
	}
	sess := resolveTmuxSession(tmuxSess)
	pal = normalizeCockpitPalette(pal)
	borderStyle := fmt.Sprintf("fg=%s,bg=%s", pal.BorderFg, pal.SidebarBg)
	activeBorderStyle := fmt.Sprintf("fg=%s,bg=%s", pal.ActiveBorderFg, pal.SidebarBg)
	opts := [][]string{
		{"set-option", "-t", sess, "allow-passthrough", "all"},
		{"set-option", "-t", sess, "pane-border-lines", "single"},
		{"set-option", "-t", sess, "pane-border-indicators", "off"},
		{"set-option", "-t", sess, "pane-border-style", borderStyle},
		{"set-option", "-t", sess, "pane-active-border-style", activeBorderStyle},
	}
	var firstErr error
	for _, args := range opts {
		if _, err := runTmux(args...); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if panes, err := listTmuxSessionPanes(sess); err == nil {
		sideStyle := fmt.Sprintf("bg=%s,fg=%s", pal.SidebarBg, pal.TextFg)
		centerStyle := fmt.Sprintf("bg=%s,fg=%s", pal.CanvasBg, pal.TextFg)
		for _, p := range panes {
			if p.Dead || p.ID == "" {
				continue
			}
			switch p.Slot {
			case "left", "right":
				setPaneSurfaceStyle(p.ID, sideStyle)
			case "center", "preview":
				setPaneSurfaceStyle(p.ID, centerStyle)
			}
		}
	}
	return firstErr
}

// ApplyLiveStyleAndBindings applies subtle single-line tmux dividers, layered pane backgrounds,
// OSC passthrough, Shift+Arrow / Alt+Arrow / F1-F3 / Alt+[ ] sidebar toggle bindings, and the
// pane-exited auto-heal hook onto an already running tmux workspace session without restarting panes.
func ApplyLiveStyleAndBindings(tmuxSess, hiveBin string) error {
	if !IsSupported() {
		return nil
	}
	sess := resolveTmuxSession(tmuxSess)
	resolvedBin := resolveHiveBin(hiveBin)
	toggleCmd := func(side string) string {
		return fmt.Sprintf(
			`S=$(tmux -L %s display-message -p '#{session_name}'); %s _cockpit-toggle-side --tmux-session "$S" --side %s >/dev/null 2>&1 || true`,
			TmuxSocketName, shellQuote(resolvedBin), side,
		)
	}
	opts := [][]string{
		{"set-option", "-t", sess, "focus-events", "on"},
		{"set-option", "-t", sess, "mouse", "on"},
		{"set-option", "-as", "terminal-features", ",*:hyperlinks"},
		{"bind-key", "-n", "S-Left", "select-pane", "-L"},
		{"bind-key", "-n", "S-Right", "select-pane", "-R"},
		{"bind-key", "-n", "M-Left", "select-pane", "-L"},
		{"bind-key", "-n", "M-Right", "select-pane", "-R"},
		{"bind-key", "-n", "M-Up", "select-pane", "-U"},
		{"bind-key", "-n", "M-Down", "select-pane", "-D"},
		{"bind-key", "-n", "M-[", "run-shell", toggleCmd("left")},
		{"bind-key", "-n", "M-]", "run-shell", toggleCmd("right")},
		{"bind-key", "-n", "MouseDown1StatusLeft", "run-shell", toggleCmd("left")},
		{"bind-key", "-n", "MouseDown1StatusRight", "run-shell", toggleCmd("right")},
	}
	opts = append(opts, centerLinkMouseBindings(hiveBin)...)
	var firstErr error
	for _, args := range opts {
		if _, err := runTmux(args...); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if err := ApplyCockpitThemePalette(sess, ResolveActiveCockpitPalette()); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := InstallPaneExitedHealHook(hiveBin, sess); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// InstallPaneExitedHealHook registers a tmux pane-exited hook on tmuxSess so closing any center CLI/Shell
// automatically heals the 3-column layout in <50ms.
func InstallPaneExitedHealHook(hiveBin, tmuxSess string) error {
	if !IsSupported() {
		return nil
	}
	sess := resolveTmuxSession(tmuxSess)
	healHook := fmt.Sprintf("run-shell %s", shellQuote(buildHealShellSnippet(hiveBin, sess)))
	_, err := runTmux("set-hook", "-t", sess, "pane-exited", healHook)
	return err
}

// FocusPaneSlot moves tmux keyboard focus inside `tmuxSess:main` to the live pane matching @hive_slot ("left"|"center"|"right").
func FocusPaneSlot(tmuxSess, slot string) error {
	if !IsSupported() {
		return nil
	}
	slot = strings.TrimSpace(slot)
	if slot != "left" && slot != "center" && slot != "right" {
		return fmt.Errorf("invalid cockpit slot %q", slot)
	}
	sess := resolveTmuxSession(tmuxSess)
	panes, err := listTmuxSessionPanes(sess)
	if err != nil {
		return err
	}
	for _, p := range panes {
		if p.Window == "main" && p.Slot == slot && !p.Dead {
			_, _ = runTmux("select-window", "-t", sess+":main")
			_, err := runTmux("select-pane", "-t", p.ID)
			return err
		}
	}
	return fmt.Errorf("slot %q not found in %s:main", slot, sess)
}

// ResizeColumnWidth smoothly resizes the "left" (clamped 24..76) or "right" (clamped 30..96) pane in `tmuxSess:main`.
func ResizeColumnWidth(tmuxSess, slot string, targetCols int) (int, error) {
	if !IsSupported() {
		return 0, nil
	}
	switch slot {
	case "left":
		if targetCols < MinLeftWidthCols {
			targetCols = MinLeftWidthCols
		}
		if targetCols > MaxLeftWidthCols {
			targetCols = MaxLeftWidthCols
		}
	case "right":
		if targetCols < MinRightWidthCols {
			targetCols = MinRightWidthCols
		}
		if targetCols > MaxRightWidthCols {
			targetCols = MaxRightWidthCols
		}
	default:
		return 0, fmt.Errorf("unsupported resizable slot %q", slot)
	}
	sess := resolveTmuxSession(tmuxSess)
	panes, err := listTmuxSessionPanes(sess)
	if err != nil {
		return 0, err
	}
	for _, p := range panes {
		if p.Window == "main" && p.Slot == slot && !p.Dead {
			if _, err := runTmux("resize-pane", "-t", p.ID, "-x", strconv.Itoa(targetCols)); err != nil {
				return 0, err
			}
			return targetCols, nil
		}
	}
	return 0, fmt.Errorf("slot %q not found in %s:main", slot, sess)
}

// OpenGlobalPopup opens a centered, cross-column `tmux display-popup` hosting `hive _cockpit-modal`
// so dialogs (add project, new session, add worker, switch model, settings, help, command palette)
// span comfortably across all 3 columns instead of being cramped inside the narrow 38-col sidebar.
func OpenGlobalPopup(hiveBin, tmuxSess, title string, widthPct, heightPct int, extraArgs ...string) error {
	if !IsSupported() {
		return fmt.Errorf("当前环境未检测到 tmux")
	}
	if widthPct <= 0 || widthPct > 98 {
		widthPct = 78
	}
	if heightPct <= 0 || heightPct > 98 {
		heightPct = 74
	}
	sess := resolveTmuxSession(tmuxSess)
	var parts []string
	parts = append(parts, shellQuote(resolveHiveBin(hiveBin)), "_cockpit-modal")
	for _, a := range extraArgs {
		parts = append(parts, shellQuote(a))
	}
	cmdStr := strings.Join(parts, " ")
	pal := ResolveActiveCockpitPalette()
	popupStyle := fmt.Sprintf("fg=%s,bg=%s", pal.TextFg, pal.PopupBg)
	popupBorderStyle := fmt.Sprintf("fg=%s,bg=%s", pal.ActiveBorderFg, pal.PopupBg)
	args := []string{
		"display-popup",
		"-E",
		"-b", "rounded",
		"-s", popupStyle,
		"-S", popupBorderStyle,
		"-T", " " + strings.TrimSpace(title) + " ",
		"-w", fmt.Sprintf("%d%%", widthPct),
		"-h", fmt.Sprintf("%d%%", heightPct),
		"-t", sess,
		cmdStr,
	}
	_, err := runTmux(args...)
	return err
}

// BuildWorkspaceLaunchScript builds the bootstrap commands for the unified zero-jump 3-column workspace (`hive_workspace`).
// Switching across Projects and Sessions happens in-place in 0ms without ever leaving or restarting tmux.
func BuildWorkspaceLaunchScript(hiveBin, initialSessionID, workDir string, startCoordLive bool) string {
	sess := WorkspaceTmuxSession
	if strings.TrimSpace(workDir) == "" {
		if cwd, err := os.Getwd(); err == nil {
			workDir = cwd
		} else {
			workDir = "."
		}
	}
	sidArg := ""
	if strings.TrimSpace(initialSessionID) != "" {
		sidArg = " -s " + shellQuote(initialSessionID)
	}
	leftCmd := fmt.Sprintf("HIVE_COCKPIT_WORKSPACE=1 HIVE_COCKPIT_SESSION=%s %s _cockpit-left --workspace%s",
		shellQuote(initialSessionID), shellQuote(hiveBin), sidArg)
	centerViewerCmd := fmt.Sprintf("HIVE_COCKPIT_WORKSPACE=1 HIVE_COCKPIT_SESSION=%s %s _cockpit-center --workspace%s",
		shellQuote(initialSessionID), shellQuote(hiveBin), sidArg)
	rightCmd := fmt.Sprintf("HIVE_COCKPIT_WORKSPACE=1 HIVE_COCKPIT_SESSION=%s %s _cockpit-right --workspace%s",
		shellQuote(initialSessionID), shellQuote(hiveBin), sidArg)

	centerInitCmd := centerViewerCmd
	centerRole := PlaceholderRoleID
	if startCoordLive && strings.TrimSpace(initialSessionID) != "" {
		centerInitCmd = fmt.Sprintf("HIVE_COCKPIT_PANE=1 HIVE_SESSION_ID=%s HIVE_AGENT_NAME=coord HIVE_AGENT=coord %s coord -s %s; %s",
			shellQuote(initialSessionID), shellQuote(hiveBin), shellQuote(initialSessionID), buildHealShellSnippet(hiveBin, sess))
		centerRole = AgentPaneRole(initialSessionID, "coord")
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "tmux -L %s new-session -d -s %s -n main -c %s %s\n",
		TmuxSocketName, shellQuote(sess), shellQuote(workDir), shellQuote(leftCmd))
	writeCommonTmuxSetup(&sb, sess, hiveBin)

	pal := ResolveActiveCockpitPalette()
	sideStyle := fmt.Sprintf("bg=%s,fg=%s", pal.SidebarBg, pal.TextFg)
	centerStyle := fmt.Sprintf("bg=%s,fg=%s", pal.CanvasBg, pal.TextFg)

	fmt.Fprintf(&sb, "LEFT_PANE=$(tmux -L %s list-panes -t %s:main -F '#{pane_id}' | head -n 1)\n", TmuxSocketName, shellQuote(sess))
	fmt.Fprintf(&sb, "tmux -L %s set-option -p -t \"$LEFT_PANE\" @hive_slot left\n", TmuxSocketName)
	fmt.Fprintf(&sb, "tmux -L %s select-pane -t \"$LEFT_PANE\" -P %s\n", TmuxSocketName, shellQuote(sideStyle))
	fmt.Fprintf(&sb, "CENTER_PANE=$(tmux -L %s split-window -h -t \"$LEFT_PANE\" -P -F '#{pane_id}' -c %s %s)\n",
		TmuxSocketName, shellQuote(workDir), shellQuote(centerInitCmd))
	fmt.Fprintf(&sb, "tmux -L %s set-option -p -t \"$CENTER_PANE\" @hive_slot center\n", TmuxSocketName)
	fmt.Fprintf(&sb, "tmux -L %s set-option -p -t \"$CENTER_PANE\" @hive_role %s\n", TmuxSocketName, shellQuote(centerRole))
	fmt.Fprintf(&sb, "tmux -L %s select-pane -t \"$CENTER_PANE\" -P %s\n", TmuxSocketName, shellQuote(centerStyle))

	fmt.Fprintf(&sb, "RIGHT_PANE=$(tmux -L %s split-window -h -t \"$CENTER_PANE\" -l %d -P -F '#{pane_id}' -c %s %s)\n",
		TmuxSocketName, RightWidthCols, shellQuote(workDir), shellQuote(rightCmd))
	fmt.Fprintf(&sb, "tmux -L %s set-option -p -t \"$RIGHT_PANE\" @hive_slot right\n", TmuxSocketName)
	fmt.Fprintf(&sb, "tmux -L %s select-pane -t \"$RIGHT_PANE\" -P %s\n", TmuxSocketName, shellQuote(sideStyle))
	fmt.Fprintf(&sb, "tmux -L %s resize-pane -t \"$LEFT_PANE\" -x %d\n", TmuxSocketName, LeftWidthCols)

	if startCoordLive && strings.TrimSpace(initialSessionID) != "" {
		fmt.Fprintf(&sb, "BG_PANE=$(tmux -L %s new-window -d -t %s -n bg_center -P -F '#{pane_id}' -c %s %s)\n",
			TmuxSocketName, shellQuote(sess), shellQuote(workDir), shellQuote(centerViewerCmd))
		fmt.Fprintf(&sb, "tmux -L %s set-option -p -t \"$BG_PANE\" @hive_slot center\n", TmuxSocketName)
		fmt.Fprintf(&sb, "tmux -L %s set-option -p -t \"$BG_PANE\" @hive_role %s\n", TmuxSocketName, shellQuote(PlaceholderRoleID))
		fmt.Fprintf(&sb, "tmux -L %s select-pane -t \"$BG_PANE\" -P %s\n", TmuxSocketName, shellQuote(centerStyle))
	}
	fmt.Fprintf(&sb, "tmux -L %s select-window -t %s:main\n", TmuxSocketName, shellQuote(sess))
	fmt.Fprintf(&sb, "tmux -L %s select-pane -t \"$LEFT_PANE\"\n", TmuxSocketName)
	return sb.String()
}

// EnsureWorkspaceAndAttach launches or re-attaches the unified 3-column workspace (`hive_workspace`).
// If already running and initialSessionID is provided, it updates workspace_focus.json in-place without restarting tmux.
func EnsureWorkspaceAndAttach(hiveBin, initialSessionID, workDir string, startCoordLive bool) error {
	if !IsSupported() {
		return fmt.Errorf("当前环境未检测到 tmux（macOS 可运行 `brew install tmux`，或使用 `hive desktop` 体验跨平台桌面端）")
	}
	sess := WorkspaceTmuxSession
	if _, err := runTmux("has-session", "-t", sess); err != nil {
		if strings.TrimSpace(initialSessionID) != "" || strings.TrimSpace(workDir) != "" {
			_ = WriteWorkspaceFocus(FocusState{
				SessionID:  initialSessionID,
				RepoRoot:   workDir,
				MemberName: "coord",
			})
		}
		script := BuildWorkspaceLaunchScript(hiveBin, initialSessionID, workDir, startCoordLive)
		cmd := exec.Command("sh", "-e", "-c", script)
		cmd.Env = cleanEnvWithoutOuterTmux()
		if out, runErr := cmd.CombinedOutput(); runErr != nil {
			return fmt.Errorf("初始化统一三列工作台失败: %v (%s)", runErr, strings.TrimSpace(string(out)))
		}
		if sig := binarySignature(resolveHiveBin(hiveBin)); sig != "" {
			_, _ = runTmux("set-option", "-t", sess, "@hive_ui_bin_sig", sig)
		}
	} else {
		_ = ApplyLiveStyleAndBindings(sess, hiveBin)
		_ = CleanupCrashedAgentPanes(sess)
		_ = RefreshStaleCockpitUIPanes(hiveBin, sess, initialSessionID, workDir)
		_, _ = HealWorkspaceLayout(hiveBin, sess, "")
		if strings.TrimSpace(initialSessionID) != "" {
			prev, _, _ := ReadWorkspaceFocus()
			prev.SessionID = initialSessionID
			if strings.TrimSpace(workDir) != "" {
				prev.RepoRoot = workDir
			}
			if prev.MemberName == "" {
				prev.MemberName = "coord"
			}
			prev.UpdatedAt = time.Now().UnixNano()
			_ = WriteWorkspaceFocus(prev)
		}
	}

	attach := exec.Command("tmux", "-L", TmuxSocketName, "attach-session", "-t", sess)
	attach.Stdin = os.Stdin
	attach.Stdout = os.Stdout
	attach.Stderr = os.Stderr
	attach.Env = cleanEnvWithoutOuterTmux()
	return attach.Run()
}

// BuildLaunchScript builds the legacy per-session shell bootstrap commands for initializing a 3-column cockpit.
func BuildLaunchScript(hiveBin, sessionID, workDir string, startCoordLive bool) string {
	sess := TmuxSessionName(sessionID)
	leftCmd := fmt.Sprintf("HIVE_COCKPIT_SESSION=%s %s _cockpit-left -s %s",
		shellQuote(sessionID), shellQuote(hiveBin), shellQuote(sessionID))
	centerPlaceholderCmd := fmt.Sprintf("HIVE_COCKPIT_SESSION=%s %s _cockpit-center -s %s",
		shellQuote(sessionID), shellQuote(hiveBin), shellQuote(sessionID))
	rightCmd := fmt.Sprintf("HIVE_COCKPIT_SESSION=%s %s _cockpit-right -s %s",
		shellQuote(sessionID), shellQuote(hiveBin), shellQuote(sessionID))

	centerInitCmd := centerPlaceholderCmd
	centerRole := PlaceholderRoleID
	if startCoordLive {
		centerInitCmd = fmt.Sprintf("HIVE_COCKPIT_PANE=1 HIVE_SESSION_ID=%s HIVE_AGENT_NAME=coord HIVE_AGENT=coord %s coord -s %s; %s",
			shellQuote(sessionID), shellQuote(hiveBin), shellQuote(sessionID), buildHealShellSnippet(hiveBin, sess))
		centerRole = "coord"
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "tmux -L %s new-session -d -s %s -n main -c %s %s\n",
		TmuxSocketName, shellQuote(sess), shellQuote(workDir), shellQuote(leftCmd))
	writeCommonTmuxSetup(&sb, sess, hiveBin)

	// Mark left pane, create center pane, create right inspector pane.
	pal := ResolveActiveCockpitPalette()
	sideStyle := fmt.Sprintf("bg=%s,fg=%s", pal.SidebarBg, pal.TextFg)
	centerStyle := fmt.Sprintf("bg=%s,fg=%s", pal.CanvasBg, pal.TextFg)
	fmt.Fprintf(&sb, "LEFT_PANE=$(tmux -L %s list-panes -t %s:main -F '#{pane_id}' | head -n 1)\n", TmuxSocketName, shellQuote(sess))
	fmt.Fprintf(&sb, "tmux -L %s set-option -p -t \"$LEFT_PANE\" @hive_slot left\n", TmuxSocketName)
	fmt.Fprintf(&sb, "tmux -L %s select-pane -t \"$LEFT_PANE\" -P %s\n", TmuxSocketName, shellQuote(sideStyle))
	fmt.Fprintf(&sb, "CENTER_PANE=$(tmux -L %s split-window -h -t \"$LEFT_PANE\" -P -F '#{pane_id}' -c %s %s)\n",
		TmuxSocketName, shellQuote(workDir), shellQuote(centerInitCmd))
	fmt.Fprintf(&sb, "tmux -L %s set-option -p -t \"$CENTER_PANE\" @hive_slot center\n", TmuxSocketName)
	fmt.Fprintf(&sb, "tmux -L %s set-option -p -t \"$CENTER_PANE\" @hive_role %s\n", TmuxSocketName, shellQuote(centerRole))
	fmt.Fprintf(&sb, "tmux -L %s select-pane -t \"$CENTER_PANE\" -P %s\n", TmuxSocketName, shellQuote(centerStyle))

	fmt.Fprintf(&sb, "RIGHT_PANE=$(tmux -L %s split-window -h -t \"$CENTER_PANE\" -l %d -P -F '#{pane_id}' -c %s %s)\n",
		TmuxSocketName, RightWidthCols, shellQuote(workDir), shellQuote(rightCmd))
	fmt.Fprintf(&sb, "tmux -L %s set-option -p -t \"$RIGHT_PANE\" @hive_slot right\n", TmuxSocketName)
	fmt.Fprintf(&sb, "tmux -L %s select-pane -t \"$RIGHT_PANE\" -P %s\n", TmuxSocketName, shellQuote(sideStyle))
	fmt.Fprintf(&sb, "tmux -L %s resize-pane -t \"$LEFT_PANE\" -x %d\n", TmuxSocketName, LeftWidthCols)

	// Create hidden background window holding the placeholder pane (if coord started live) so swapping to non-attached members is <5ms.
	if startCoordLive {
		fmt.Fprintf(&sb, "BG_PANE=$(tmux -L %s new-window -d -t %s -n bg_center -P -F '#{pane_id}' -c %s %s)\n",
			TmuxSocketName, shellQuote(sess), shellQuote(workDir), shellQuote(centerPlaceholderCmd))
		fmt.Fprintf(&sb, "tmux -L %s set-option -p -t \"$BG_PANE\" @hive_slot center\n", TmuxSocketName)
		fmt.Fprintf(&sb, "tmux -L %s set-option -p -t \"$BG_PANE\" @hive_role %s\n", TmuxSocketName, shellQuote(PlaceholderRoleID))
		fmt.Fprintf(&sb, "tmux -L %s select-pane -t \"$BG_PANE\" -P %s\n", TmuxSocketName, shellQuote(centerStyle))
	}
	fmt.Fprintf(&sb, "tmux -L %s select-window -t %s:main\n", TmuxSocketName, shellQuote(sess))
	fmt.Fprintf(&sb, "tmux -L %s select-pane -t \"$LEFT_PANE\"\n", TmuxSocketName)
	return sb.String()
}

// EnsureAndAttach launches or re-attaches the private 3-column tmux cockpit for sessionID.
func EnsureAndAttach(hiveBin, sessionID, workDir string, startCoordLive bool) error {
	if !IsSupported() {
		return fmt.Errorf("当前环境未检测到 tmux（macOS 可运行 `brew install tmux`，或使用 `hive desktop` 体验跨平台桌面端）")
	}
	sess := TmuxSessionName(sessionID)
	if _, err := runTmux("has-session", "-t", sess); err != nil {
		_ = WriteFocusState(FocusState{SessionID: sessionID, MemberName: "coord"})
		script := BuildLaunchScript(hiveBin, sessionID, workDir, startCoordLive)
		cmd := exec.Command("sh", "-e", "-c", script)
		cmd.Env = cleanEnvWithoutOuterTmux()
		if out, runErr := cmd.CombinedOutput(); runErr != nil {
			return fmt.Errorf("初始化三列工作台失败: %v (%s)", runErr, strings.TrimSpace(string(out)))
		}
	}

	attach := exec.Command("tmux", "-L", TmuxSocketName, "attach-session", "-t", sess)
	attach.Stdin = os.Stdin
	attach.Stdout = os.Stdout
	attach.Stderr = os.Stderr
	attach.Env = cleanEnvWithoutOuterTmux()
	return attach.Run()
}

type paneInfo struct {
	ID      string
	Window  string
	Slot    string
	Role    string
	Dead    bool
	Width   int
	Crashed bool
	PtyID   string
}

func listTmuxSessionPanes(tmuxSess string) ([]paneInfo, error) {
	sess := resolveTmuxSession(tmuxSess)
	out, err := runTmux("list-panes", "-s", "-t", sess, "-F", "#{pane_id}\t#{window_name}\t#{@hive_slot}\t#{@hive_role}\t#{pane_dead}\t#{pane_width}\t#{@hive_crashed}\t#{@hive_pty_id}")
	if err != nil {
		return nil, err
	}
	var res []paneInfo
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		for len(parts) < 8 {
			parts = append(parts, "")
		}
		w, _ := strconv.Atoi(strings.TrimSpace(parts[5]))
		res = append(res, paneInfo{
			ID:      strings.TrimSpace(parts[0]),
			Window:  strings.TrimSpace(parts[1]),
			Slot:    strings.TrimSpace(parts[2]),
			Role:    strings.TrimSpace(parts[3]),
			Dead:    strings.TrimSpace(parts[4]) == "1",
			Width:   w,
			Crashed: strings.TrimSpace(parts[6]) == "1",
			PtyID:   strings.TrimSpace(parts[7]),
		})
	}
	return res, nil
}

func binarySignature(binPath string) string {
	fi, err := os.Stat(binPath)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", fi.Size(), fi.ModTime().UnixNano())
}

// CleanupCrashedAgentPanes kills any dead or crashed (@hive_crashed == 1) agent/shell center panes
// so re-attaching or restarting `hive` immediately clears frozen crash overlays.
func CleanupCrashedAgentPanes(tmuxSess string) error {
	if !IsSupported() {
		return nil
	}
	sess := resolveTmuxSession(tmuxSess)
	panes, err := listTmuxSessionPanes(sess)
	if err != nil {
		return err
	}
	for _, p := range panes {
		if p.Slot == "center" && p.Role != PlaceholderRoleID && (p.Dead || p.Crashed) {
			_, _ = runTmux("kill-pane", "-t", p.ID)
		}
	}
	return nil
}

// RefreshStaleCockpitUIPanes hot-restarts ONLY the stateless left/right/placeholder TUI panes when
// the installed `hive` binary has changed, leaving all live native Agent CLI & Shell panes untouched.
func RefreshStaleCockpitUIPanes(hiveBin, tmuxSess, initialSessionID, workDir string) error {
	if !IsSupported() {
		return nil
	}
	sess := resolveTmuxSession(tmuxSess)
	resolvedBin := resolveHiveBin(hiveBin)
	wantSig := binarySignature(resolvedBin)
	if wantSig == "" {
		return nil
	}
	curSig, _ := runTmux("show-option", "-qv", "-t", sess, "@hive_ui_bin_sig")
	if strings.TrimSpace(curSig) == wantSig {
		return nil
	}
	panes, err := listTmuxSessionPanes(sess)
	if err != nil {
		return err
	}
	sidArg := ""
	if strings.TrimSpace(initialSessionID) != "" {
		sidArg = " -s " + shellQuote(initialSessionID)
	}
	pal := ResolveActiveCockpitPalette()
	sideStyle := fmt.Sprintf("bg=%s,fg=%s", pal.SidebarBg, pal.TextFg)
	centerStyle := fmt.Sprintf("bg=%s,fg=%s", pal.CanvasBg, pal.TextFg)
	for _, p := range panes {
		var cmdStr string
		var surface string
		switch {
		case p.Slot == "left":
			cmdStr = fmt.Sprintf("HIVE_COCKPIT_WORKSPACE=1 HIVE_COCKPIT_SESSION=%s %s _cockpit-left --workspace%s",
				shellQuote(initialSessionID), shellQuote(resolvedBin), sidArg)
			surface = sideStyle
		case p.Slot == "right":
			cmdStr = fmt.Sprintf("HIVE_COCKPIT_WORKSPACE=1 HIVE_COCKPIT_SESSION=%s %s _cockpit-right --workspace%s",
				shellQuote(initialSessionID), shellQuote(resolvedBin), sidArg)
			surface = sideStyle
		case p.Role == PlaceholderRoleID:
			cmdStr = fmt.Sprintf("HIVE_COCKPIT_WORKSPACE=1 HIVE_COCKPIT_SESSION=%s %s _cockpit-center --workspace%s",
				shellQuote(initialSessionID), shellQuote(resolvedBin), sidArg)
			surface = centerStyle
		default:
			continue
		}
		args := []string{"respawn-pane", "-k", "-t", p.ID}
		if strings.TrimSpace(workDir) != "" {
			args = append(args, "-c", workDir)
		}
		args = append(args, cmdStr)
		if _, rerr := runTmux(args...); rerr == nil {
			setPaneSurfaceStyle(p.ID, surface)
		}
	}
	_, _ = runTmux("set-option", "-t", sess, "@hive_ui_bin_sig", wantSig)
	if foc, _, ferr := ReadWorkspaceFocus(); ferr == nil && strings.TrimSpace(foc.SessionID) != "" {
		_, _ = SyncCenterOnWorkspaceSelect(sess, foc.SessionID, foc.MemberName, foc.CenterMode)
	}
	return nil
}

func resolvePreservedSideWidth(curWidth, defaultWidth, minW, maxW int, healingFromTwoCol bool) int {
	if healingFromTwoCol || curWidth < 20 {
		return defaultWidth
	}
	if curWidth < minW {
		return minW
	}
	if curWidth > maxW {
		return maxW
	}
	return curWidth
}

func lockSideColumnWidths(leftPane string, leftW int, rightPane string, rightW int, healingFromTwoCol bool) {
	if leftPane != "" {
		w := resolvePreservedSideWidth(leftW, LeftWidthCols, MinLeftWidthCols, MaxLeftWidthCols, healingFromTwoCol)
		_, _ = runTmux("resize-pane", "-t", leftPane, "-x", strconv.Itoa(w))
	}
	if rightPane != "" {
		w := resolvePreservedSideWidth(rightW, RightWidthCols, MinRightWidthCols, MaxRightWidthCols, healingFromTwoCol)
		_, _ = runTmux("resize-pane", "-t", rightPane, "-x", strconv.Itoa(w))
	}
}

// placeIntoCenterSlot places targetPane into the center slot of `sess:main`, self-healing
// automatically via `join-pane` whenever the center slot previously collapsed (curCenter == ""),
// while preserving the user's dragged left/right column widths across normal swaps (only falling back
// to default 38/46 widths when recovering from a collapsed 2-column layout or degenerate <20 widths).
func placeIntoCenterSlot(sess, leftPane string, leftW int, curCenter, rightPane string, rightW int, targetPane string) error {
	if targetPane == "" {
		return fmt.Errorf("无法置入中列：目标窗格为空")
	}
	nowStr := strconv.FormatInt(time.Now().Unix(), 10)
	if curCenter != "" {
		if curCenter != targetPane {
			_, _ = runTmux("set-option", "-p", "-t", curCenter, "@hive_last_active", nowStr)
			if _, err := runTmux("swap-pane", "-d", "-s", curCenter, "-t", targetPane); err != nil {
				return err
			}
		}
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_slot", "center")
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_last_active", nowStr)
		applyCenterPaneSurface(targetPane)
		lockSideColumnWidths(leftPane, leftW, rightPane, rightW, false)
		return nil
	}

	// Self-heal missing center column: join targetPane back between left and right in `main`.
	switch {
	case leftPane != "":
		if _, err := runTmux("join-pane", "-d", "-h", "-s", targetPane, "-t", leftPane); err != nil {
			return fmt.Errorf("中列自愈 join-pane 失败（左锚点 %s）: %w", leftPane, err)
		}
	case rightPane != "":
		if _, err := runTmux("join-pane", "-d", "-h", "-b", "-s", targetPane, "-t", rightPane); err != nil {
			return fmt.Errorf("中列自愈 join-pane 失败（右锚点 %s）: %w", rightPane, err)
		}
	default:
		return fmt.Errorf("中列自愈失败：会话 %s 的 main 窗口缺少左/右锚点窗格", resolveTmuxSession(sess))
	}
	_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_slot", "center")
	_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_last_active", nowStr)
	applyCenterPaneSurface(targetPane)
	lockSideColumnWidths(leftPane, leftW, rightPane, rightW, true)
	return nil
}

// HealWorkspaceLayout restores a missing center column in `tmuxSess:main` by joining preferredRole
// or the built-in `__placeholder__` viewer (recreating `_cockpit-center` if missing/dead) back
// between the left and right columns and restoring safe widths.
func HealWorkspaceLayout(hiveBin, tmuxSess, preferredRole string) (string, error) {
	if !IsSupported() {
		return "not_supported", nil
	}
	sess := resolveTmuxSession(tmuxSess)
	panes, err := listTmuxSessionPanes(sess)
	if err != nil {
		return "", err
	}

	var leftPane, curCenter, rightPane, preferredPane, placeholderPane, deadPlaceholder string
	var leftW, rightW int
	for _, p := range panes {
		if p.Window == "main" {
			switch p.Slot {
			case "left":
				if !p.Dead {
					leftPane = p.ID
					leftW = p.Width
				}
			case "center":
				if !p.Dead {
					curCenter = p.ID
				}
			case "right":
				if !p.Dead {
					rightPane = p.ID
					rightW = p.Width
				}
			}
		}
		if preferredRole != "" && p.Role == preferredRole && !p.Dead {
			preferredPane = p.ID
		}
		if p.Role == PlaceholderRoleID {
			if p.Dead {
				deadPlaceholder = p.ID
			} else {
				placeholderPane = p.ID
			}
		}
	}

	if curCenter != "" {
		lockSideColumnWidths(leftPane, leftW, rightPane, rightW, false)
		return "healthy", nil
	}

	targetPane := preferredPane
	if targetPane == "" {
		targetPane = placeholderPane
	}
	if targetPane == "" {
		if deadPlaceholder != "" {
			_, _ = runTmux("kill-pane", "-t", deadPlaceholder)
		}
		workDir := "."
		sid := ""
		if foc, _, ferr := ReadWorkspaceFocus(); ferr == nil {
			if strings.TrimSpace(foc.RepoRoot) != "" {
				workDir = foc.RepoRoot
			}
			sid = strings.TrimSpace(foc.SessionID)
		}
		sidArg := ""
		if sid != "" {
			sidArg = " -s " + shellQuote(sid)
		}
		var viewerCmd string
		if sess == WorkspaceTmuxSession {
			viewerCmd = fmt.Sprintf("HIVE_COCKPIT_WORKSPACE=1 HIVE_COCKPIT_SESSION=%s %s _cockpit-center --workspace%s",
				shellQuote(sid), shellQuote(resolveHiveBin(hiveBin)), sidArg)
		} else {
			viewerCmd = fmt.Sprintf("HIVE_COCKPIT_SESSION=%s %s _cockpit-center%s",
				shellQuote(sid), shellQuote(resolveHiveBin(hiveBin)), sidArg)
		}
		newID, cerr := runTmux("new-window", "-d", "-t", sess, "-n", "bg_center", "-P", "-F", "#{pane_id}", "-c", workDir, viewerCmd)
		if cerr != nil {
			return "", fmt.Errorf("中列自愈重建 _cockpit-center 失败: %v (%s)", cerr, newID)
		}
		targetPane = strings.TrimSpace(newID)
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_slot", "center")
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_role", PlaceholderRoleID)
	}

	if err := placeIntoCenterSlot(sess, leftPane, leftW, "", rightPane, rightW, targetPane); err != nil {
		return "", err
	}
	return "healed", nil
}

func matchAgentPane(p paneInfo, sessionID, memberName string) bool {
	if memberName == "" {
		return false
	}
	if sessionID != "" && p.Role == AgentPaneRole(sessionID, memberName) {
		return true
	}
	return p.Role == memberName
}

func lookupLiveSharedAgentPTY(sessionID, memberName string) (ptyhost.SharedPtyRegistryEntry, bool) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(memberName) == "" {
		return ptyhost.SharedPtyRegistryEntry{}, false
	}
	paths, err := config.ResolveHomePaths()
	if err != nil {
		return ptyhost.SharedPtyRegistryEntry{}, false
	}
	wantKey := ptyhost.AgentLogicalKey(sessionID, memberName)
	for _, e := range ptyhost.LoadLiveSharedRegistry(paths.Root) {
		if e.LogicalKey == wantKey && strings.TrimSpace(e.PtyID) != "" {
			return e, true
		}
	}
	return ptyhost.SharedPtyRegistryEntry{}, false
}

func resolveSharedPaneWorkDir(workDir string) string {
	wd := strings.TrimSpace(workDir)
	if wd == "" {
		return "."
	}
	if fi, err := os.Stat(wd); err == nil && fi.IsDir() {
		return wd
	}
	return "."
}

// ensureSharedAgentPaneMounted guarantees a tmux pane bound to the exact authoritative `entry.PtyID`
// inside `hive-pty-host` without stealing keyboard focus:
// - If no pane exists yet, spawns a detached background window running `hive _pty-attach --pty-id`.
// - If an existing pane is stale/legacy (`existing.PtyID != entry.PtyID`), hot-rebinds it via `respawn-pane -k`.
// - If already bound to `entry.PtyID`, returns unchanged in <1ms.
func ensureSharedAgentPaneMounted(
	hiveBin, sess, sessionID, memberName string,
	entry ptyhost.SharedPtyRegistryEntry,
	existing paneInfo,
	hasExisting bool,
) (paneID string, changed bool, err error) {
	wantPtyID := strings.TrimSpace(entry.PtyID)
	if wantPtyID == "" {
		return existing.ID, false, nil
	}
	if hasExisting && strings.TrimSpace(existing.PtyID) == wantPtyID {
		return existing.ID, false, nil
	}

	resolvedBin := resolveHiveBin(hiveBin)
	healSuffix := buildHealShellSnippet(resolvedBin, sess)
	title := strings.TrimSpace(entry.Title)
	if title == "" {
		title = "@" + memberName
	}
	workDir := resolveSharedPaneWorkDir(entry.WorkDir)
	launchCmd := fmt.Sprintf("HIVE_COCKPIT_PANE=1 %s _pty-attach --pty-id %s --title %s; %s",
		shellQuote(resolvedBin), shellQuote(wantPtyID), shellQuote(title), healSuffix)
	nowStr := strconv.FormatInt(time.Now().Unix(), 10)

	if hasExisting && strings.TrimSpace(existing.ID) != "" {
		args := []string{"respawn-pane", "-k", "-t", existing.ID}
		if workDir != "" && workDir != "." {
			args = append(args, "-c", workDir)
		}
		args = append(args, launchCmd)
		if out, rerr := runTmux(args...); rerr != nil {
			return "", false, fmt.Errorf("热重绑 @%s 共享终端失败: %v (%s)", memberName, rerr, out)
		}
		_, _ = runTmux("set-option", "-p", "-t", existing.ID, "@hive_pty_id", wantPtyID)
		_, _ = runTmux("set-option", "-p", "-t", existing.ID, "@hive_last_active", nowStr)
		applyCenterPaneSurface(existing.ID)
		return existing.ID, true, nil
	}

	roleID := AgentPaneRole(sessionID, memberName)
	if sess != WorkspaceTmuxSession {
		roleID = memberName
	}
	winName := "bg_ag_" + sanitizeID(memberName)
	newID, cerr := runTmux("new-window", "-d", "-t", sess, "-n", winName, "-P", "-F", "#{pane_id}", "-c", workDir, launchCmd)
	if cerr != nil {
		return "", false, fmt.Errorf("后台挂载 @%s 共享终端失败: %v (%s)", memberName, cerr, newID)
	}
	pid := strings.TrimSpace(newID)
	_, _ = runTmux("set-option", "-p", "-t", pid, "@hive_slot", "center")
	_, _ = runTmux("set-option", "-p", "-t", pid, "@hive_role", roleID)
	_, _ = runTmux("set-option", "-p", "-t", pid, "@hive_pty_id", wantPtyID)
	_, _ = runTmux("set-option", "-p", "-t", pid, "@hive_last_active", nowStr)
	applyCenterPaneSurface(pid)
	return pid, true, nil
}

// SyncCenterOnWorkspaceSelect keeps the center column stable on sidebar navigation:
// - If `main` lost its center column, it self-heals immediately into 3 columns.
// - In "file" / "diff" mode, it keeps the built-in preview viewer (`__placeholder__`) in center.
// - If the highlighted member has a live shared PTY in `~/.hive/pty-registry.json`, it automatically
//   mounts or hot-rebinds the center pane to that exact shared `pty_id` without stealing left focus.
// - Otherwise, it ONLY swaps when the newly highlighted member ALREADY has a live CLI/Shell pane;
//   if not (e.g., idle member, +Add, PLAN, Session, Project), it keeps the current center pane
//   untouched ("kept_current") so previews and live CLIs are never disrupted while browsing.
func SyncCenterOnWorkspaceSelect(tmuxSess, sessionID, memberName, centerMode string) (string, error) {
	if !IsSupported() {
		return "", nil
	}
	sess := resolveTmuxSession(tmuxSess)
	panes, err := listTmuxSessionPanes(sess)
	if err != nil {
		return "", err
	}
	var leftPane, curCenter, rightPane, targetPane, placeholderPane string
	var targetPaneInfo paneInfo
	var hasTargetPane bool
	var leftW, rightW int
	wantShellRole := ShellPaneRole(sessionID, memberName)
	for _, p := range panes {
		if p.Window == "main" {
			switch p.Slot {
			case "left":
				if !p.Dead {
					leftPane = p.ID
					leftW = p.Width
				}
			case "center":
				if !p.Dead {
					curCenter = p.ID
				}
			case "right":
				if !p.Dead {
					rightPane = p.ID
					rightW = p.Width
				}
			}
		}
		if p.Role == PlaceholderRoleID && !p.Dead {
			placeholderPane = p.ID
		}
		if p.Dead || p.Crashed {
			continue
		}
		switch centerMode {
		case "shell":
			if p.Role == wantShellRole {
				targetPane = p.ID
				targetPaneInfo = p
				hasTargetPane = true
			}
		case "file", "diff":
			// File/Diff viewer lives inside the _cockpit-center TUI pane (__placeholder__).
		default:
			if matchAgentPane(p, sessionID, memberName) {
				targetPane = p.ID
				targetPaneInfo = p
				hasTargetPane = true
			}
		}
	}

	reboundShared := false
	if centerMode != "shell" && centerMode != "file" && centerMode != "diff" &&
		strings.TrimSpace(sessionID) != "" && strings.TrimSpace(memberName) != "" {
		if liveEntry, hasShared := lookupLiveSharedAgentPTY(sessionID, memberName); hasShared {
			if mountedID, changed, merr := ensureSharedAgentPaneMounted(
				"", sess, sessionID, memberName, liveEntry, targetPaneInfo, hasTargetPane,
			); merr == nil && mountedID != "" {
				targetPane = mountedID
				reboundShared = changed
			}
		}
	}

	// Self-heal if center column collapsed earlier.
	if curCenter == "" {
		want := targetPane
		if centerMode == "file" || centerMode == "diff" || want == "" {
			want = placeholderPane
		}
		if want == "" {
			return HealWorkspaceLayout("", sess, "")
		}
		if err := placeIntoCenterSlot(sess, leftPane, leftW, "", rightPane, rightW, want); err != nil {
			return "", err
		}
		return "healed", nil
	}

	if centerMode == "file" || centerMode == "diff" {
		if placeholderPane == "" || curCenter == placeholderPane {
			return "unchanged", nil
		}
		if err := placeIntoCenterSlot(sess, leftPane, leftW, curCenter, rightPane, rightW, placeholderPane); err != nil {
			return "", err
		}
		return "swapped_placeholder", nil
	}

	// Navigating to a node without a live pane MUST preserve the current center preview/CLI!
	if targetPane == "" {
		return "kept_current", nil
	}
	if curCenter == targetPane {
		if reboundShared {
			return "rebound_shared", nil
		}
		return "unchanged", nil
	}
	if err := placeIntoCenterSlot(sess, leftPane, leftW, curCenter, rightPane, rightW, targetPane); err != nil {
		return "", err
	}
	if reboundShared {
		return "rebound_shared", nil
	}
	return "swapped_live", nil
}

// ShowCenterViewerInWorkspace swaps/joins the built-in _cockpit-center TUI (Code/Diff/Plan viewer)
// into the center slot, optionally moving keyboard focus into it.
func ShowCenterViewerInWorkspace(tmuxSess string, focusCenter bool) (string, error) {
	if !IsSupported() {
		return "not_supported", nil
	}
	sess := resolveTmuxSession(tmuxSess)
	panes, err := listTmuxSessionPanes(sess)
	if err != nil {
		return "", err
	}
	var leftPane, curCenter, rightPane, placeholderPane string
	var leftW, rightW int
	for _, p := range panes {
		if p.Window == "main" {
			switch p.Slot {
			case "left":
				if !p.Dead {
					leftPane = p.ID
					leftW = p.Width
				}
			case "center":
				if !p.Dead {
					curCenter = p.ID
				}
			case "right":
				if !p.Dead {
					rightPane = p.ID
					rightW = p.Width
				}
			}
		}
		if p.Role == PlaceholderRoleID && !p.Dead {
			placeholderPane = p.ID
		}
	}
	if placeholderPane == "" {
		if curCenter == "" {
			if _, herr := HealWorkspaceLayout("", sess, PlaceholderRoleID); herr != nil {
				return "", herr
			}
			return "shown_viewer", nil
		}
		return "not_found", nil
	}
	if curCenter != placeholderPane {
		if err := placeIntoCenterSlot(sess, leftPane, leftW, curCenter, rightPane, rightW, placeholderPane); err != nil {
			return "", err
		}
	}
	if focusCenter {
		_, _ = runTmux("select-window", "-t", sess+":main")
		_, _ = runTmux("select-pane", "-t", placeholderPane)
	}
	return "shown_viewer", nil
}

// ActivateMemberInWorkspace ensures a live native Agent CLI pane exists for (sessionID, memberName)
// inside tmuxSess, places (swaps or self-heal joins) it into `main`'s center column, and moves focus into it.
func ActivateMemberInWorkspace(hiveBin, tmuxSess, sessionID, workDir, memberName string, isCoord bool) (string, error) {
	if !IsSupported() {
		return "", fmt.Errorf("未检测到 tmux")
	}
	sess := resolveTmuxSession(tmuxSess)
	panes, err := listTmuxSessionPanes(sess)
	if err != nil {
		return "", err
	}
	var leftPane, curCenter, rightPane, targetPane, deadTarget string
	var targetPaneInfo paneInfo
	var leftW, rightW int
	for _, p := range panes {
		if p.Window == "main" {
			switch p.Slot {
			case "left":
				if !p.Dead {
					leftPane = p.ID
					leftW = p.Width
				}
			case "center":
				if !p.Dead {
					curCenter = p.ID
				}
			case "right":
				if !p.Dead {
					rightPane = p.ID
					rightW = p.Width
				}
			}
		}
		if matchAgentPane(p, sessionID, memberName) {
			if p.Dead || p.Crashed {
				deadTarget = p.ID
			} else {
				targetPane = p.ID
				targetPaneInfo = p
			}
		}
	}

	if targetPane == "" && deadTarget != "" {
		_, _ = runTmux("kill-pane", "-t", deadTarget)
	}

	if liveEntry, hasShared := lookupLiveSharedAgentPTY(sessionID, memberName); hasShared {
		if strings.TrimSpace(liveEntry.WorkDir) == "" {
			liveEntry.WorkDir = workDir
		}
		if mountedID, _, merr := ensureSharedAgentPaneMounted(
			hiveBin, sess, sessionID, memberName, liveEntry, targetPaneInfo, targetPane != "",
		); merr == nil && mountedID != "" {
			targetPane = mountedID
		}
	}

	if targetPane == "" {
		resolvedBin := resolveHiveBin(hiveBin)
		healSuffix := buildHealShellSnippet(resolvedBin, sess)
		var launchCmd string
		if isCoord {
			launchCmd = fmt.Sprintf("HIVE_COCKPIT_PANE=1 HIVE_SESSION_ID=%s HIVE_AGENT_NAME=coord HIVE_AGENT=coord %s coord -s %s; %s",
				shellQuote(sessionID), shellQuote(resolvedBin), shellQuote(sessionID), healSuffix)
		} else {
			launchCmd = fmt.Sprintf("HIVE_COCKPIT_PANE=1 HIVE_SESSION_ID=%s HIVE_AGENT_NAME=%s HIVE_AGENT=%s %s open -s %s %s; %s",
				shellQuote(sessionID), shellQuote(memberName), shellQuote(memberName),
				shellQuote(resolvedBin), shellQuote(sessionID), shellQuote(memberName), healSuffix)
		}
		roleID := AgentPaneRole(sessionID, memberName)
		if sess != WorkspaceTmuxSession {
			roleID = memberName
		}
		winName := "bg_ag_" + sanitizeID(memberName)
		newID, err := runTmux("new-window", "-d", "-t", sess, "-n", winName, "-P", "-F", "#{pane_id}", "-c", workDir, launchCmd)
		if err != nil {
			return "", fmt.Errorf("启动 @%s 原生 CLI 失败: %v (%s)", memberName, err, newID)
		}
		targetPane = strings.TrimSpace(newID)
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_slot", "center")
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_role", roleID)
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_last_active", strconv.FormatInt(time.Now().Unix(), 10))
	}

	if err := placeIntoCenterSlot(sess, leftPane, leftW, curCenter, rightPane, rightW, targetPane); err != nil {
		return "", err
	}
	_, _ = runTmux("select-window", "-t", sess+":main")
	_, _ = runTmux("select-pane", "-t", targetPane)
	return "activated", nil
}

func mountStandalonePTYInWorkspace(hiveBin, tmuxSess, ptyID, workDir, title string, focusCenter bool) (string, error) {
	if !IsSupported() {
		return "", fmt.Errorf("未检测到 tmux")
	}
	pid := strings.TrimSpace(ptyID)
	if pid == "" {
		return "", fmt.Errorf("缺少共享终端 pty_id")
	}
	sess := resolveTmuxSession(tmuxSess)
	panes, err := listTmuxSessionPanes(sess)
	if err != nil {
		return "", err
	}
	roleID := StandalonePaneRole(pid)
	var leftPane, curCenter, rightPane, targetPane, deadTarget string
	var targetPaneInfo paneInfo
	var leftW, rightW int
	for _, p := range panes {
		if p.Window == "main" {
			switch p.Slot {
			case "left":
				if !p.Dead {
					leftPane = p.ID
					leftW = p.Width
				}
			case "center":
				if !p.Dead {
					curCenter = p.ID
				}
			case "right":
				if !p.Dead {
					rightPane = p.ID
					rightW = p.Width
				}
			}
		}
		if p.Role == roleID {
			if p.Dead || p.Crashed {
				deadTarget = p.ID
			} else {
				targetPane = p.ID
				targetPaneInfo = p
			}
		}
	}
	if targetPane == "" && deadTarget != "" {
		_, _ = runTmux("kill-pane", "-t", deadTarget)
	}

	resolvedBin := resolveHiveBin(hiveBin)
	healSuffix := buildHealShellSnippet(resolvedBin, sess)
	launchCmd := fmt.Sprintf("HIVE_COCKPIT_PANE=1 %s _pty-attach --pty-id %s --title %s; %s",
		shellQuote(resolvedBin), shellQuote(pid), shellQuote(title), healSuffix)
	wd := resolveSharedPaneWorkDir(workDir)
	nowStr := strconv.FormatInt(time.Now().Unix(), 10)

	if targetPane == "" {
		winName := "bg_sp_" + sanitizeID(pid)
		newID, cerr := runTmux("new-window", "-d", "-t", sess, "-n", winName, "-P", "-F", "#{pane_id}", "-c", wd, launchCmd)
		if cerr != nil {
			return "", fmt.Errorf("挂载共享智能体会话失败: %v (%s)", cerr, newID)
		}
		targetPane = strings.TrimSpace(newID)
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_slot", "center")
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_role", roleID)
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_pty_id", pid)
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_last_active", nowStr)
	} else if strings.TrimSpace(targetPaneInfo.PtyID) != pid {
		args := []string{"respawn-pane", "-k", "-t", targetPane}
		if wd != "" && wd != "." {
			args = append(args, "-c", wd)
		}
		args = append(args, launchCmd)
		if out, rerr := runTmux(args...); rerr != nil {
			return "", fmt.Errorf("热重绑共享智能体会话失败: %v (%s)", rerr, out)
		}
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_pty_id", pid)
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_last_active", nowStr)
	}

	if err := placeIntoCenterSlot(sess, leftPane, leftW, curCenter, rightPane, rightW, targetPane); err != nil {
		return "", err
	}
	if focusCenter {
		_, _ = runTmux("select-window", "-t", sess+":main")
		_, _ = runTmux("select-pane", "-t", targetPane)
		return "standalone_activated", nil
	}
	return "standalone_synced", nil
}

// ActivateStandalonePTYInWorkspace mounts a Desktop-created shared standalone Agent PTY
// (`pty_id` hosted inside `hive-pty-host`) directly into the center column via `hive _pty-attach`
// and moves keyboard focus into it.
func ActivateStandalonePTYInWorkspace(hiveBin, tmuxSess, ptyID, workDir, title string) (string, error) {
	return mountStandalonePTYInWorkspace(hiveBin, tmuxSess, ptyID, workDir, title, true)
}

// SyncStandalonePTYInWorkspace mounts a Desktop-created shared standalone Agent PTY into the
// center column without stealing keyboard focus from the left sidebar.
func SyncStandalonePTYInWorkspace(hiveBin, tmuxSess, ptyID, workDir, title string) (string, error) {
	return mountStandalonePTYInWorkspace(hiveBin, tmuxSess, ptyID, workDir, title, false)
}

// ActivateShellInWorkspace ensures a persistent interactive Shell terminal exists in workDir for (sessionID, memberName),
// places (swaps or self-heal joins) it into `main`'s center column, and moves keyboard focus into it.
func ActivateShellInWorkspace(tmuxSess, sessionID, workDir, memberName string) (string, error) {
	if !IsSupported() {
		return "", fmt.Errorf("未检测到 tmux")
	}
	sess := resolveTmuxSession(tmuxSess)
	panes, err := listTmuxSessionPanes(sess)
	if err != nil {
		return "", err
	}
	roleID := ShellPaneRole(sessionID, memberName)
	var leftPane, curCenter, rightPane, targetPane, deadTarget string
	var leftW, rightW int
	for _, p := range panes {
		if p.Window == "main" {
			switch p.Slot {
			case "left":
				if !p.Dead {
					leftPane = p.ID
					leftW = p.Width
				}
			case "center":
				if !p.Dead {
					curCenter = p.ID
				}
			case "right":
				if !p.Dead {
					rightPane = p.ID
					rightW = p.Width
				}
			}
		}
		if p.Role == roleID {
			if p.Dead {
				deadTarget = p.ID
			} else {
				targetPane = p.ID
			}
		}
	}

	if targetPane == "" && deadTarget != "" {
		_, _ = runTmux("kill-pane", "-t", deadTarget)
	}

	if targetPane == "" {
		label := "project"
		if strings.TrimSpace(memberName) != "" {
			label = "@" + memberName
		}
		// Run BuildShellCommand inside a subshell so `exec $SHELL -l` still returns to our trailing heal command on exit.
		launchCmd := fmt.Sprintf("(%s); %s", BuildShellCommand(workDir, label), buildHealShellSnippet("", sess))
		winName := "bg_sh_" + sanitizeID(memberName)
		newID, err := runTmux("new-window", "-d", "-t", sess, "-n", winName, "-P", "-F", "#{pane_id}", "-c", workDir, launchCmd)
		if err != nil {
			return "", fmt.Errorf("启动交互 Shell 失败: %v (%s)", err, newID)
		}
		targetPane = strings.TrimSpace(newID)
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_slot", "center")
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_role", roleID)
		_, _ = runTmux("set-option", "-p", "-t", targetPane, "@hive_last_active", strconv.FormatInt(time.Now().Unix(), 10))
	}

	if err := placeIntoCenterSlot(sess, leftPane, leftW, curCenter, rightPane, rightW, targetPane); err != nil {
		return "", err
	}
	_, _ = runTmux("select-window", "-t", sess+":main")
	_, _ = runTmux("select-pane", "-t", targetPane)
	return "shell_activated", nil
}

// CloseCenterPaneInWorkspace closes either an "agent" or "shell" pane in tmuxSess, swapping/healing placeholder back first.
func CloseCenterPaneInWorkspace(tmuxSess, sessionID, memberName, kind string) (string, error) {
	if !IsSupported() {
		return "not_supported", nil
	}
	sess := resolveTmuxSession(tmuxSess)
	panes, err := listTmuxSessionPanes(sess)
	if err != nil {
		return "", err
	}
	var targetPane, placeholderPane, leftPane, rightPane string
	var leftW, rightW int
	targetInMain := false
	shellRole := ShellPaneRole(sessionID, memberName)
	for _, p := range panes {
		if p.Window == "main" {
			if p.Slot == "left" && !p.Dead {
				leftPane = p.ID
				leftW = p.Width
			}
			if p.Slot == "right" && !p.Dead {
				rightPane = p.ID
				rightW = p.Width
			}
		}
		if p.Role == PlaceholderRoleID && !p.Dead {
			placeholderPane = p.ID
		}
		matched := false
		if kind == "shell" {
			matched = p.Role == shellRole
		} else {
			matched = matchAgentPane(p, sessionID, memberName)
		}
		if matched {
			targetPane = p.ID
			targetInMain = p.Window == "main"
		}
	}
	if targetPane == "" {
		return "not_found", nil
	}
	if targetInMain && placeholderPane != "" {
		_ = placeIntoCenterSlot(sess, leftPane, leftW, targetPane, rightPane, rightW, placeholderPane)
	}
	if _, err := runTmux("kill-pane", "-t", targetPane); err != nil {
		return "", err
	}
	if targetInMain && placeholderPane == "" {
		_, _ = HealWorkspaceLayout("", sess, PlaceholderRoleID)
	}
	if leftPane != "" {
		_, _ = runTmux("select-pane", "-t", leftPane)
	}
	return "closed", nil
}

// SidebarVisibility reports whether the left/right sidebars exist and are currently visible in `main`.
type SidebarVisibility struct {
	LeftVisible  bool
	RightVisible bool
	LeftExists   bool
	RightExists  bool
}

// InspectSidebarVisibility inspects which sidebars are currently shown in `tmuxSess:main`.
func InspectSidebarVisibility(tmuxSess string) (SidebarVisibility, error) {
	if !IsSupported() {
		return SidebarVisibility{}, nil
	}
	panes, err := listTmuxSessionPanes(tmuxSess)
	if err != nil {
		return SidebarVisibility{}, err
	}
	var vis SidebarVisibility
	for _, p := range panes {
		if p.Dead {
			continue
		}
		switch p.Slot {
		case "left":
			vis.LeftExists = true
			if p.Window == "main" {
				vis.LeftVisible = true
			}
		case "right":
			vis.RightExists = true
			if p.Window == "main" {
				vis.RightVisible = true
			}
		}
	}
	return vis, nil
}

func readSavedSideWidth(sess, optName string, fallback, minW, maxW int) int {
	raw, err := runTmux("show-option", "-t", sess, "-v", optName)
	if err != nil {
		return fallback
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return fallback
	}
	if n < minW {
		return minW
	}
	if n > maxW {
		return maxW
	}
	return n
}

func persistSidebarVisibilityToFocus(sess string, leftVisible, rightVisible bool) {
	var (
		st  FocusState
		err error
	)
	if sess == WorkspaceTmuxSession {
		st, _, err = ReadWorkspaceFocus()
	} else {
		st, _, err = ReadFocusState(strings.TrimPrefix(sess, "hive_"))
	}
	if err != nil {
		st = FocusState{}
	}
	st.LeftCollapsed = !leftVisible
	st.RightCollapsed = !rightVisible
	st.SourceRole = "toggle"
	st.UpdatedAt = time.Now().UnixNano()
	if sess == WorkspaceTmuxSession {
		_ = WriteWorkspaceFocus(st)
	} else if st.SessionID != "" {
		_ = WriteFocusState(st)
	}
}

func syncCollapsedRestoreBar(sess string, leftVisible, rightVisible bool) {
	if leftVisible || rightVisible {
		_, _ = runTmux("set-option", "-t", sess, "status", "off")
		return
	}
	pal := ResolveActiveCockpitPalette()
	statusStyle := fmt.Sprintf("bg=%s,fg=%s", pal.SidebarBg, pal.TextFg)
	_, _ = runTmux("set-option", "-t", sess, "status", "on")
	_, _ = runTmux("set-option", "-t", sess, "status-position", "top")
	_, _ = runTmux("set-option", "-t", sess, "status-style", statusStyle)
	_, _ = runTmux("set-option", "-t", sess, "status-justify", "centre")
	_, _ = runTmux("set-option", "-t", sess, "status-left-length", "24")
	_, _ = runTmux("set-option", "-t", sess, "status-right-length", "24")
	_, _ = runTmux("set-option", "-t", sess, "status-left", " [◧ 展开左栏] ")
	_, _ = runTmux("set-option", "-t", sess, "status-right", " [展开右栏 ◨] ")
	_, _ = runTmux("set-option", "-t", sess, "window-status-format", "")
	_, _ = runTmux("set-option", "-t", sess, "window-status-current-format", " Option+[ 展开左栏 · Option+] 展开右栏 ")
}

// ToggleLeftSidebarInSession collapses or restores the left navigation sidebar inside tmuxSess.
func ToggleLeftSidebarInSession(tmuxSess string) (string, error) {
	if !IsSupported() {
		return "not_supported", nil
	}
	sess := resolveTmuxSession(tmuxSess)
	panes, err := listTmuxSessionPanes(sess)
	if err != nil {
		return "", err
	}
	var mainLeft, bgLeft, mainCenter, mainRight string
	var leftW, rightW int
	for _, p := range panes {
		if p.Dead {
			continue
		}
		switch p.Slot {
		case "left":
			if p.Window == "main" {
				mainLeft = p.ID
				leftW = p.Width
			} else {
				bgLeft = p.ID
			}
		case "center":
			if p.Window == "main" {
				mainCenter = p.ID
			}
		case "right":
			if p.Window == "main" {
				mainRight = p.ID
				rightW = p.Width
			}
		}
	}
	if mainLeft != "" {
		if leftW >= MinLeftWidthCols && leftW <= MaxLeftWidthCols {
			_, _ = runTmux("set-option", "-t", sess, "@hive_left_width", strconv.Itoa(leftW))
		}
		if _, err := runTmux("break-pane", "-d", "-s", mainLeft, "-n", "bg_left"); err != nil {
			return "", err
		}
		if mainRight != "" {
			w := resolvePreservedSideWidth(rightW, RightWidthCols, MinRightWidthCols, MaxRightWidthCols, false)
			_, _ = runTmux("resize-pane", "-t", mainRight, "-x", strconv.Itoa(w))
		}
		if mainCenter != "" {
			_, _ = runTmux("select-pane", "-t", mainCenter)
		}
		syncCollapsedRestoreBar(sess, false, mainRight != "")
		persistSidebarVisibilityToFocus(sess, false, mainRight != "")
		return "hidden", nil
	}
	anchor := mainCenter
	if anchor == "" {
		anchor = mainRight
	}
	if bgLeft != "" && anchor != "" {
		wantW := readSavedSideWidth(sess, "@hive_left_width", LeftWidthCols, MinLeftWidthCols, MaxLeftWidthCols)
		if _, err := runTmux("join-pane", "-d", "-h", "-b", "-l", strconv.Itoa(wantW), "-s", bgLeft, "-t", anchor); err != nil {
			return "", err
		}
		pal := ResolveActiveCockpitPalette()
		setPaneSurfaceStyle(bgLeft, fmt.Sprintf("bg=%s,fg=%s", pal.SidebarBg, pal.TextFg))
		if mainRight != "" {
			w := resolvePreservedSideWidth(rightW, RightWidthCols, MinRightWidthCols, MaxRightWidthCols, false)
			_, _ = runTmux("resize-pane", "-t", mainRight, "-x", strconv.Itoa(w))
		}
		syncCollapsedRestoreBar(sess, true, mainRight != "")
		persistSidebarVisibilityToFocus(sess, true, mainRight != "")
		return "shown", nil
	}
	return "not_found", nil
}

// ToggleRightInspectorInSession collapses or restores the right inspector pane inside tmuxSess.
func ToggleRightInspectorInSession(tmuxSess string) (string, error) {
	if !IsSupported() {
		return "not_supported", nil
	}
	sess := resolveTmuxSession(tmuxSess)
	panes, err := listTmuxSessionPanes(sess)
	if err != nil {
		return "", err
	}
	var mainRight, bgRight, mainCenter, mainLeft string
	var leftW, rightW int
	for _, p := range panes {
		if p.Dead {
			continue
		}
		switch p.Slot {
		case "right":
			if p.Window == "main" {
				mainRight = p.ID
				rightW = p.Width
			} else {
				bgRight = p.ID
			}
		case "center":
			if p.Window == "main" {
				mainCenter = p.ID
			}
		case "left":
			if p.Window == "main" {
				mainLeft = p.ID
				leftW = p.Width
			}
		}
	}
	if mainRight != "" {
		if rightW >= MinRightWidthCols && rightW <= MaxRightWidthCols {
			_, _ = runTmux("set-option", "-t", sess, "@hive_right_width", strconv.Itoa(rightW))
		}
		if _, err := runTmux("break-pane", "-d", "-s", mainRight, "-n", "bg_right"); err != nil {
			return "", err
		}
		if mainLeft != "" {
			w := resolvePreservedSideWidth(leftW, LeftWidthCols, MinLeftWidthCols, MaxLeftWidthCols, false)
			_, _ = runTmux("resize-pane", "-t", mainLeft, "-x", strconv.Itoa(w))
		}
		if mainCenter != "" {
			_, _ = runTmux("select-pane", "-t", mainCenter)
		}
		syncCollapsedRestoreBar(sess, mainLeft != "", false)
		persistSidebarVisibilityToFocus(sess, mainLeft != "", false)
		return "hidden", nil
	}
	anchor := mainCenter
	if anchor == "" {
		anchor = mainLeft
	}
	if bgRight != "" && anchor != "" {
		wantW := readSavedSideWidth(sess, "@hive_right_width", RightWidthCols, MinRightWidthCols, MaxRightWidthCols)
		if _, err := runTmux("join-pane", "-d", "-h", "-l", strconv.Itoa(wantW), "-s", bgRight, "-t", anchor); err != nil {
			return "", err
		}
		pal := ResolveActiveCockpitPalette()
		setPaneSurfaceStyle(bgRight, fmt.Sprintf("bg=%s,fg=%s", pal.SidebarBg, pal.TextFg))
		if mainLeft != "" {
			w := resolvePreservedSideWidth(leftW, LeftWidthCols, MinLeftWidthCols, MaxLeftWidthCols, false)
			_, _ = runTmux("resize-pane", "-t", mainLeft, "-x", strconv.Itoa(w))
		}
		syncCollapsedRestoreBar(sess, mainLeft != "", true)
		persistSidebarVisibilityToFocus(sess, mainLeft != "", true)
		return "shown", nil
	}
	return "not_found", nil
}

// UpdateTmuxThemeColors applies subtle pane borders and layered sidebar/canvas backgrounds.
func UpdateTmuxThemeColors(tmuxSess, borderFg, activeBorderFg string) error {
	pal := ResolveActiveCockpitPalette()
	if strings.TrimSpace(borderFg) != "" {
		pal.BorderFg = strings.TrimSpace(borderFg)
	}
	if strings.TrimSpace(activeBorderFg) != "" {
		pal.ActiveBorderFg = strings.TrimSpace(activeBorderFg)
	}
	return ApplyCockpitThemePalette(tmuxSess, pal)
}

// DetachWorkspace detaches the current client from tmuxSess without killing any live CLI/Shell panes.
func DetachWorkspace(tmuxSess string) error {
	_, err := runTmux("detach-client", "-s", resolveTmuxSession(tmuxSess))
	return err
}

// StopWorkspace kills tmuxSess and all interactive terminal/agent panes inside it without stopping hived.
func StopWorkspace(tmuxSess string) error {
	_, err := runTmux("kill-session", "-t", resolveTmuxSession(tmuxSess))
	return err
}

// ManagedPane describes a tmux pane managed inside a Hive workspace session.
type ManagedPane struct {
	ID               string
	Window           string
	Slot             string
	Role             string
	PaneActive       bool
	WindowActive     bool
	LastActivityUnix int64
}

// IdleSleepOptions configures automatic idle sleep for background tmux agent CLI panes.
type IdleSleepOptions struct {
	IdleMins         int
	Now              time.Time
	ActiveSessionID  string
	ActiveMemberName string
	WorkingMembers   map[string]bool      // key: sessionID + ":" + memberName
	LastActivity     map[string]time.Time // optional per-member activity overrides (key: sessionID+":"+memberName)
	ListPanesFn      func(tmuxSess string) ([]ManagedPane, error)
	KillPaneFn       func(paneID string) error
}

// SleptPane records a background member CLI pane that was reclaimed to free underlying CLI memory.
type SleptPane struct {
	PaneID     string
	SessionID  string
	MemberName string
	Role       string
	IdleSecs   int64
}

// ListManagedCenterPanes lists all panes in tmuxSess with activity metadata for idle-sleep inspection.
func ListManagedCenterPanes(tmuxSess string) ([]ManagedPane, error) {
	if !IsSupported() {
		return nil, nil
	}
	sess := resolveTmuxSession(tmuxSess)
	out, err := runTmux(
		"list-panes", "-s", "-t", sess,
		"-F", "#{pane_id}\t#{window_name}\t#{@hive_slot}\t#{@hive_role}\t#{pane_active}\t#{window_active}\t#{window_activity}\t#{@hive_last_active}",
	)
	if err != nil {
		return nil, err
	}
	var res []ManagedPane
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		for len(parts) < 8 {
			parts = append(parts, "")
		}
		winAct, _ := strconv.ParseInt(strings.TrimSpace(parts[6]), 10, 64)
		customAct, _ := strconv.ParseInt(strings.TrimSpace(parts[7]), 10, 64)
		lastAct := winAct
		if customAct > lastAct {
			lastAct = customAct
		}
		res = append(res, ManagedPane{
			ID:               strings.TrimSpace(parts[0]),
			Window:           strings.TrimSpace(parts[1]),
			Slot:             strings.TrimSpace(parts[2]),
			Role:             strings.TrimSpace(parts[3]),
			PaneActive:       strings.TrimSpace(parts[4]) == "1",
			WindowActive:     strings.TrimSpace(parts[5]) == "1",
			LastActivityUnix: lastAct,
		})
	}
	return res, nil
}

// SleepIdleCenterPanes automatically reclaims background member CLI tmux panes that have been idle
// longer than opts.IdleMins, strictly sparing:
// 1. Any pane currently shown in the visible `main` window;
// 2. The currently focused (ActiveSessionID, ActiveMemberName);
// 3. Any member whose state is currently `working`;
// 4. The built-in placeholder viewer pane or any non-agent pane.
// When the user later presses Enter on a slept member, ActivateMemberInWorkspace launches `hive open`
// / `hive coord` which automatically resumes the persisted NativeSessionID (`--resume`) losslessly.
func SleepIdleCenterPanes(tmuxSess string, opts IdleSleepOptions) ([]SleptPane, error) {
	if opts.IdleMins <= 0 {
		return nil, nil
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	nowUnix := now.Unix()
	thresholdSecs := int64(opts.IdleMins) * 60

	listFn := opts.ListPanesFn
	if listFn == nil {
		listFn = ListManagedCenterPanes
	}
	killFn := opts.KillPaneFn
	if killFn == nil {
		killFn = func(paneID string) error {
			_, err := runTmux("kill-pane", "-t", paneID)
			return err
		}
	}

	panes, err := listFn(tmuxSess)
	if err != nil {
		return nil, err
	}

	activeSidSanitized := sanitizeID(opts.ActiveSessionID)
	activeMemSanitized := sanitizeID(opts.ActiveMemberName)

	// Build normalized lookup maps so keys containing non-alphanumeric chars (e.g. '.', '/')
	// match sanitized @hive_role tokens reliably.
	normalizeMemberKey := func(raw string) string {
		parts := strings.SplitN(raw, ":", 2)
		if len(parts) != 2 {
			return raw
		}
		return sanitizeID(parts[0]) + ":" + sanitizeID(parts[1])
	}
	workingNorm := make(map[string]bool, len(opts.WorkingMembers)*2)
	for k, v := range opts.WorkingMembers {
		if !v {
			continue
		}
		workingNorm[k] = true
		workingNorm[normalizeMemberKey(k)] = true
	}
	lastActNorm := make(map[string]time.Time, len(opts.LastActivity)*2)
	for k, ts := range opts.LastActivity {
		if prev, ok := lastActNorm[k]; !ok || ts.After(prev) {
			lastActNorm[k] = ts
		}
		nk := normalizeMemberKey(k)
		if prev, ok := lastActNorm[nk]; !ok || ts.After(prev) {
			lastActNorm[nk] = ts
		}
	}

	var slept []SleptPane
	for _, p := range panes {
		if p.Window == "main" || p.WindowActive || p.Slot != "center" || p.Role == PlaceholderRoleID {
			continue
		}
		sid, member, ok := ParseAgentPaneRole(p.Role)
		if !ok {
			continue
		}
		// Never sleep the currently focused member.
		if opts.ActiveSessionID != "" && opts.ActiveMemberName != "" &&
			((sid == opts.ActiveSessionID && member == opts.ActiveMemberName) ||
				(sid == activeSidSanitized && member == activeMemSanitized)) {
			continue
		}
		// Never sleep any member currently executing a working turn.
		key := sid + ":" + member
		if workingNorm[key] {
			continue
		}

		lastAct := p.LastActivityUnix
		if ts, exists := lastActNorm[key]; exists && ts.Unix() > lastAct {
			lastAct = ts.Unix()
		}
		if lastAct <= 0 {
			continue
		}
		idleSecs := nowUnix - lastAct
		if idleSecs < thresholdSecs {
			continue
		}

		if err := killFn(p.ID); err != nil {
			continue
		}
		slept = append(slept, SleptPane{
			PaneID:     p.ID,
			SessionID:  sid,
			MemberName: member,
			Role:       p.Role,
			IdleSecs:   idleSecs,
		})
	}
	return slept, nil
}

// Legacy per-session wrappers preserved for full backward compatibility.

func SyncCenterOnSelect(sessionID, memberName string) (string, error) {
	return SyncCenterOnWorkspaceSelect(TmuxSessionName(sessionID), sessionID, memberName, "agent")
}

func ActivateMemberInCenter(hiveBin, sessionID, workDir, memberName string, isCoord bool) (string, error) {
	return ActivateMemberInWorkspace(hiveBin, TmuxSessionName(sessionID), sessionID, workDir, memberName, isCoord)
}

func CloseMemberInCenter(sessionID, memberName string) (string, error) {
	return CloseCenterPaneInWorkspace(TmuxSessionName(sessionID), sessionID, memberName, "agent")
}

func ToggleRightInspector(sessionID string) (string, error) {
	return ToggleRightInspectorInSession(TmuxSessionName(sessionID))
}

func DetachClient(sessionID string) error {
	return DetachWorkspace(TmuxSessionName(sessionID))
}

func exitIntentPath(sessionID string) (string, error) {
	paths, err := config.ResolveHomePaths()
	if err != nil {
		return "", err
	}
	return filepath.Join(paths.Root, "cockpit_exit_"+sanitizeID(sessionID)), nil
}

// WriteExitIntent records whether detaching from the 3-column cockpit should return to the Home Lobby ("home") or quit ("quit").
func WriteExitIntent(sessionID, intent string) error {
	p, err := exitIntentPath(sessionID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(strings.TrimSpace(intent)), 0o600)
}

// ConsumeExitIntent reads and deletes the recorded exit intent for sessionID (defaults to "quit").
func ConsumeExitIntent(sessionID string) string {
	p, err := exitIntentPath(sessionID)
	if err != nil {
		return "quit"
	}
	raw, err := os.ReadFile(p)
	_ = os.Remove(p)
	if err != nil {
		return "quit"
	}
	intent := strings.TrimSpace(string(raw))
	if intent == "" {
		return "quit"
	}
	return intent
}

func centerLinkMouseBindings(hiveBin string) [][]string {
	bin := shellQuote(resolveHiveBin(hiveBin))
	cond := "#{&&:#{==:#{@hive_slot},center},#{!=:#{@hive_role},__placeholder__}}"
	clickCmd := fmt.Sprintf(
		`%s _cockpit-click-link --tmux-session "#{session_name}" --pane "#{pane_id}" --x "#{mouse_x}" --y "#{mouse_y}" --hyperlink "#{q:mouse_hyperlink}" --cwd "#{q:pane_current_path}" >/dev/null 2>&1 || true`,
		bin,
	)
	directCmd := fmt.Sprintf(
		`%s _cockpit-click-link --direct --tmux-session "#{session_name}" --pane "#{pane_id}" --x "#{mouse_x}" --y "#{mouse_y}" --hyperlink "#{q:mouse_hyperlink}" --cwd "#{q:pane_current_path}" >/dev/null 2>&1 || true`,
		bin,
	)
	onUpCenter := fmt.Sprintf(`if-shell -F "#{mouse_any_flag}" "send-keys -M" "" ; run-shell -b %s`, shellQuote(clickCmd))
	onDirectCenter := fmt.Sprintf(`select-pane -t = ; run-shell -b %s`, shellQuote(directCmd))
	return [][]string{
		{"bind-key", "-T", "root", "MouseUp1Pane", "if-shell", "-F", cond, onUpCenter, "send-keys -M"},
		{"bind-key", "-T", "root", "C-MouseDown1Pane", "if-shell", "-F", cond, onDirectCenter, "select-pane -t = ; send-keys -M"},
		{"bind-key", "-T", "root", "M-MouseDown1Pane", "if-shell", "-F", cond, onDirectCenter, "select-pane -t = ; send-keys -M"},
	}
}

// ShowLinkActionMenu opens a native tmux context menu anchored at the clicked mouse cell (`-x M -y M`)
// mirroring the desktop link popover (Right-Split Preview / Popup Preview / QuickLook / Default App / Finder / Copy).
func ShowLinkActionMenu(hiveBin, tmuxSess, paneID string, link *DetectedClickLink) error {
	if !IsSupported() || link == nil {
		return nil
	}
	sess := resolveTmuxSession(tmuxSess)
	bin := shellQuote(resolveHiveBin(hiveBin))
	title := link.Display
	if len([]rune(title)) > 48 {
		rs := []rune(title)
		title = "…" + string(rs[len(rs)-47:])
	}

	args := []string{"display-menu", "-O", "-t", paneID, "-x", "M", "-y", "M", "-T", " " + title + " "}
	if link.Kind == LinkKindURL {
		openCmd := fmt.Sprintf("/usr/bin/open %s >/dev/null 2>&1 &", shellQuote(link.URL))
		copyCmd := fmt.Sprintf("printf %%s %s | /usr/bin/pbcopy; tmux -L %s set-buffer -- %s",
			shellQuote(link.URL), TmuxSocketName, shellQuote(link.URL))
		args = append(args,
			"🌐 在默认浏览器打开", "o", fmt.Sprintf("run-shell -b %s", shellQuote(openCmd)),
			"📋 复制链接地址", "c", fmt.Sprintf("run-shell -b %s", shellQuote(copyCmd)),
		)
	} else if link.IsDir {
		finderCmd := fmt.Sprintf("/usr/bin/open %s >/dev/null 2>&1 &", shellQuote(link.AbsPath))
		copyCmd := fmt.Sprintf("printf %%s %s | /usr/bin/pbcopy; tmux -L %s set-buffer -- %s",
			shellQuote(link.AbsPath), TmuxSocketName, shellQuote(link.AbsPath))
		args = append(args,
			"📁 在 Finder 中打开目录", "f", fmt.Sprintf("run-shell -b %s", shellQuote(finderCmd)),
			"📋 复制目录路径", "c", fmt.Sprintf("run-shell -b %s", shellQuote(copyCmd)),
		)
	} else {
		splitCmd := fmt.Sprintf("%s _cockpit-open-preview --tmux-session %s --file %s --line %d >/dev/null 2>&1 || true",
			bin, shellQuote(sess), shellQuote(link.AbsPath), link.Line)
		popupCmd := fmt.Sprintf("%s _cockpit-open-preview --popup --tmux-session %s --file %s --line %d >/dev/null 2>&1 || true",
			bin, shellQuote(sess), shellQuote(link.AbsPath), link.Line)
		qlCmd := fmt.Sprintf("/usr/bin/qlmanage -p %s >/dev/null 2>&1 &", shellQuote(link.AbsPath))
		openCmd := fmt.Sprintf("/usr/bin/open %s >/dev/null 2>&1 &", shellQuote(link.AbsPath))
		finderCmd := fmt.Sprintf("/usr/bin/open -R %s >/dev/null 2>&1 &", shellQuote(link.AbsPath))
		copyTarget := link.AbsPath
		if link.Line > 0 {
			copyTarget = fmt.Sprintf("%s:%d", link.AbsPath, link.Line)
		}
		copyCmd := fmt.Sprintf("printf %%s %s | /usr/bin/pbcopy; tmux -L %s set-buffer -- %s",
			shellQuote(copyTarget), TmuxSocketName, shellQuote(copyTarget))
		args = append(args,
			"⤢ 右侧分屏预览", "p", fmt.Sprintf("run-shell -b %s", shellQuote(splitCmd)),
			"🪟 居中大窗预览", "m", fmt.Sprintf("run-shell -b %s", shellQuote(popupCmd)),
			"", "", "",
			"🔍 Quick Look 系统预览", "v", fmt.Sprintf("run-shell -b %s", shellQuote(qlCmd)),
			"🚀 使用默认应用打开", "o", fmt.Sprintf("run-shell -b %s", shellQuote(openCmd)),
			"📁 在 Finder 中显示", "f", fmt.Sprintf("run-shell -b %s", shellQuote(finderCmd)),
			"📋 复制完整路径", "c", fmt.Sprintf("run-shell -b %s", shellQuote(copyCmd)),
		)
	}

	_, err := runTmux(args...)
	return err
}

// OpenSplitPreviewInWorkspace opens `hive _cockpit-preview` for `absFile` right beside the live center
// Agent CLI / Shell pane (reusing an existing `@hive_slot=preview` split pane if already open, or
// automatically falling back to a centered 86% display-popup when the center pane is too narrow).
func OpenSplitPreviewInWorkspace(hiveBin, tmuxSess, absFile string, line int, forcePopup bool) error {
	if !IsSupported() || strings.TrimSpace(absFile) == "" {
		return nil
	}
	sess := resolveTmuxSession(tmuxSess)
	resolvedBin := resolveHiveBin(hiveBin)
	previewCmd := fmt.Sprintf("%s _cockpit-preview --file %s --line %d",
		shellQuote(resolvedBin), shellQuote(absFile), line)

	panes, err := listTmuxSessionPanes(sess)
	if err != nil {
		return err
	}
	var leftPane, curCenter, rightPane, previewPane string
	var leftW, centerW, rightW int
	for _, p := range panes {
		if p.Window != "main" || p.Dead {
			continue
		}
		switch p.Slot {
		case "left":
			leftPane = p.ID
			leftW = p.Width
		case "center":
			curCenter = p.ID
			centerW = p.Width
		case "right":
			rightPane = p.ID
			rightW = p.Width
		case "preview":
			previewPane = p.ID
		}
	}

	if forcePopup || curCenter == "" || (previewPane == "" && centerW > 0 && centerW < 72) {
		title := " 预览 · " + filepath.Base(absFile) + " "
		_, perr := runTmux("display-popup", "-t", sess+":main", "-E", "-w", "86%", "-h", "86%", "-T", title, previewCmd)
		return perr
	}

	if previewPane != "" {
		if _, rerr := runTmux("respawn-pane", "-k", "-t", previewPane, previewCmd); rerr != nil {
			return rerr
		}
		applyCenterPaneSurface(previewPane)
		_, _ = runTmux("select-pane", "-t", previewPane)
		return nil
	}

	newID, serr := runTmux("split-window", "-h", "-t", curCenter, "-p", "48", "-P", "-F", "#{pane_id}", previewCmd)
	if serr != nil {
		return serr
	}
	newPane := strings.TrimSpace(newID)
	_, _ = runTmux("set-option", "-p", "-t", newPane, "@hive_slot", "preview")
	_, _ = runTmux("set-option", "-p", "-t", newPane, "@hive_role", "preview:split")
	applyCenterPaneSurface(newPane)
	lockSideColumnWidths(leftPane, leftW, rightPane, rightW, false)
	_, _ = runTmux("select-pane", "-t", newPane)
	return nil
}
