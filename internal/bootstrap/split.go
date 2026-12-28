package bootstrap

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
)

// LaunchLayout specifies whether to open a companion pane side-by-side or in a dedicated tab.
type LaunchLayout string

const (
	LayoutSplit LaunchLayout = "split"
	LayoutTab   LaunchLayout = "tab"
)

// SplitPlan describes how to open a companion pane/tab in the user's native terminal (never PTY scraping).
type SplitPlan struct {
	Backend     string       `json:"backend"` // ghostty | tmux | wezterm | kitty | iterm2 | terminal_app | manual
	Layout      LaunchLayout `json:"layout"`
	Supported   bool         `json:"supported"`
	Command     []string     `json:"command,omitempty"`
	BoardCmd    string       `json:"board_cmd"`
	ManualGuide string       `json:"manual_guide,omitempty"`
}

// DetectAndPlanSplit plans opening `hive board -s <sessionID>` in a right split pane (used by `hive up`).
func DetectAndPlanSplit(hiveBin, sessionID, repoRoot string) SplitPlan {
	if strings.TrimSpace(hiveBin) == "" {
		if exe, err := os.Executable(); err == nil {
			hiveBin = exe
		} else {
			hiveBin = "hive"
		}
	}
	return PlanPaneOrTab([]string{hiveBin, "board", "-s", sessionID}, repoRoot, "hive-board:"+sessionID, LayoutSplit)
}

// PlanSideSplit plans opening argv in a native side split pane.
func PlanSideSplit(argv []string, workDir string) SplitPlan {
	return PlanPaneOrTab(argv, workDir, "", LayoutSplit)
}

// PlanPaneOrTab plans an idempotent focus-or-create native Split or Tab across Ghostty 1.4+, tmux, WezTerm, Kitty, and iTerm2.
func PlanPaneOrTab(argv []string, workDir string, marker string, layout LaunchLayout) SplitPlan {
	return PlanPaneOrTabWithEnv(argv, workDir, marker, layout, nil)
}

// PlanPaneOrTabWithEnv plans an idempotent native Split or Tab while injecting extra environment variables (e.g. HIVE_SESSION_ID).
func PlanPaneOrTabWithEnv(argv []string, workDir string, marker string, layout LaunchLayout, extraEnv map[string]string) SplitPlan {
	if layout == "" {
		layout = LayoutSplit
	}
	var quotedParts []string
	for _, a := range argv {
		quotedParts = append(quotedParts, shellQuote(a))
	}
	cmdStr := strings.Join(quotedParts, " ")

	envPairs := sortedEnvPairs(extraEnv)
	envExportPrefix := buildShellExports(extraEnv)
	tmuxCmd := cmdStr
	if envExportPrefix != "" {
		tmuxCmd = "sh -c " + shellQuote(envExportPrefix+"exec "+cmdStr)
	}

	if os.Getenv("TMUX") != "" {
		if layout == LayoutTab {
			winName := marker
			if winName == "" {
				winName = "hive-coord"
			}
			// Idempotent: select existing window with matching name or create a new window.
			shCmd := fmt.Sprintf(
				`if tmux list-windows -F '#{window_name}' | grep -Fxq %s; then tmux select-window -t %s; else tmux new-window -n %s -c %s %s; fi`,
				shellQuote(winName), shellQuote(winName), shellQuote(winName), shellQuote(workDir), tmuxCmd,
			)
			return SplitPlan{
				Backend:   "tmux",
				Layout:    layout,
				Supported: true,
				Command:   []string{"sh", "-c", shCmd},
				BoardCmd:  cmdStr,
			}
		}
		if marker != "" {
			coordMarker, openPrefix, isCoord, isOpen := parseHiveMarker(marker)
			var shCmd string
			switch {
			case isOpen:
				shCmd = fmt.Sprintf(
					`EXISTING=$(tmux list-panes -F '#{pane_id} #{pane_title}' | awk -v m=%s '$2==m {print $1; exit}'); if [ -n "$EXISTING" ]; then tmux select-pane -t "$EXISTING" && echo focused; else OLD_OPEN=$(tmux list-panes -F '#{pane_id} #{pane_title}' | awk -v cur="$TMUX_PANE" -v p=%s '$1!=cur && index($2, p)==1 {print $1; exit}'); COORD_PANE=$(tmux list-panes -F '#{pane_id} #{pane_title}' | awk -v cur="$TMUX_PANE" -v c=%s '$1!=cur && $2==c {print $1; exit}'); if [ -n "$OLD_OPEN" ]; then PANE=$(tmux split-window -v -t "$OLD_OPEN" -P -F '#{pane_id}' -c %s %s); tmux select-pane -t "$PANE" -T %s; tmux kill-pane -t "$OLD_OPEN" 2>/dev/null || true; echo replaced_split; elif [ -n "$COORD_PANE" ]; then PANE=$(tmux split-window -v -t "$COORD_PANE" -P -F '#{pane_id}' -c %s %s); tmux select-pane -t "$PANE" -T %s; echo stacked_split; else PANE=$(tmux split-window -h -P -F '#{pane_id}' -c %s %s); tmux select-pane -t "$PANE" -T %s; echo created_split; fi; fi`,
					shellQuote(marker), shellQuote(openPrefix), shellQuote(coordMarker),
					shellQuote(workDir), tmuxCmd, shellQuote(marker),
					shellQuote(workDir), tmuxCmd, shellQuote(marker),
					shellQuote(workDir), tmuxCmd, shellQuote(marker),
				)
			case isCoord:
				shCmd = fmt.Sprintf(
					`EXISTING=$(tmux list-panes -F '#{pane_id} #{pane_title}' | awk -v m=%s '$2==m {print $1; exit}'); if [ -n "$EXISTING" ]; then tmux select-pane -t "$EXISTING" && echo focused; else OLD_OPEN=$(tmux list-panes -F '#{pane_id} #{pane_title}' | awk -v cur="$TMUX_PANE" -v p=%s '$1!=cur && index($2, p)==1 {print $1; exit}'); if [ -n "$OLD_OPEN" ]; then PANE=$(tmux split-window -vb -t "$OLD_OPEN" -P -F '#{pane_id}' -c %s %s); tmux select-pane -t "$PANE" -T %s; echo stacked_split; else PANE=$(tmux split-window -h -P -F '#{pane_id}' -c %s %s); tmux select-pane -t "$PANE" -T %s; echo created_split; fi; fi`,
					shellQuote(marker), shellQuote(openPrefix),
					shellQuote(workDir), tmuxCmd, shellQuote(marker),
					shellQuote(workDir), tmuxCmd, shellQuote(marker),
				)
			default:
				shCmd = fmt.Sprintf(
					`EXISTING=$(tmux list-panes -F '#{pane_id} #{pane_title}' | awk -v m=%s '$2==m {print $1; exit}'); if [ -n "$EXISTING" ]; then tmux select-pane -t "$EXISTING" && echo focused; else PANE=$(tmux split-window -h -P -F '#{pane_id}' -c %s %s); tmux select-pane -t "$PANE" -T %s; echo created_split; fi`,
					shellQuote(marker), shellQuote(workDir), tmuxCmd, shellQuote(marker),
				)
			}
			return SplitPlan{
				Backend:   "tmux",
				Layout:    layout,
				Supported: true,
				Command:   []string{"sh", "-c", shCmd},
				BoardCmd:  cmdStr,
			}
		}
		var cmd []string
		if envExportPrefix != "" {
			cmd = []string{"tmux", "split-window", "-h", "-c", workDir, "sh", "-c", envExportPrefix + "exec " + cmdStr}
		} else {
			cmd = append([]string{"tmux", "split-window", "-h", "-c", workDir}, argv...)
		}
		return SplitPlan{
			Backend:   "tmux",
			Layout:    layout,
			Supported: true,
			Command:   cmd,
			BoardCmd:  cmdStr,
		}
	}

	if os.Getenv("WEZTERM_PANE") != "" {
		var cmd []string
		if layout == LayoutTab {
			cmd = []string{"wezterm", "cli", "spawn", "--cwd", workDir, "--"}
		} else {
			cmd = []string{"wezterm", "cli", "split-pane", "--right", "--cwd", workDir, "--"}
		}
		if envExportPrefix != "" {
			cmd = append(cmd, "sh", "-c", envExportPrefix+"exec "+cmdStr)
		} else {
			cmd = append(cmd, argv...)
		}
		return SplitPlan{
			Backend:   "wezterm",
			Layout:    layout,
			Supported: true,
			Command:   cmd,
			BoardCmd:  cmdStr,
		}
	}

	if os.Getenv("KITTY_WINDOW_ID") != "" {
		var cmd []string
		if layout == LayoutTab {
			cmd = []string{"kitty", "@", "launch", "--type=tab", "--cwd", workDir}
		} else {
			cmd = []string{"kitty", "@", "launch", "--location=vsplit", "--cwd", workDir}
		}
		if marker != "" {
			cmd = append(cmd, "--tab-title", marker)
		}
		for _, kv := range envPairs {
			cmd = append(cmd, "--env", kv)
		}
		cmd = append(cmd, argv...)
		return SplitPlan{
			Backend:   "kitty",
			Layout:    layout,
			Supported: true,
			Command:   cmd,
			BoardCmd:  cmdStr,
		}
	}

	termProg := strings.ToLower(os.Getenv("TERM_PROGRAM"))
	if runtime.GOOS == "darwin" {
		switch {
		case strings.Contains(termProg, "ghostty"):
			script := buildGhosttyAppleScript(cmdStr, workDir, marker, layout, envPairs, envExportPrefix)
			return SplitPlan{
				Backend:   "ghostty",
				Layout:    layout,
				Supported: true,
				Command:   []string{"osascript", "-e", script},
				BoardCmd:  cmdStr,
			}

		case strings.Contains(termProg, "iterm"):
			fullShell := fmt.Sprintf("cd %s && %s%s", shellQuote(workDir), envExportPrefix, cmdStr)
			var script string
			if layout == LayoutTab {
				script = fmt.Sprintf(`tell application "iTerm2" to tell current window to create tab with default profile command %s`, appleScriptString(fullShell))
			} else {
				script = fmt.Sprintf(`tell application "iTerm2" to tell current session of current window to split vertically with default profile command %s`, appleScriptString(fullShell))
			}
			return SplitPlan{
				Backend:   "iterm2",
				Layout:    layout,
				Supported: true,
				Command:   []string{"osascript", "-e", script},
				BoardCmd:  cmdStr,
			}

		case strings.Contains(termProg, "apple_terminal"):
			fullShell := fmt.Sprintf("cd %s && %s%s", shellQuote(workDir), envExportPrefix, cmdStr)
			script := fmt.Sprintf(`tell application "Terminal" to do script %s`, appleScriptString(fullShell))
			return SplitPlan{
				Backend:   "terminal_app",
				Layout:    layout,
				Supported: true,
				Command:   []string{"osascript", "-e", script},
				BoardCmd:  cmdStr,
			}
		}
	}

	return SplitPlan{
		Backend:     "manual",
		Layout:      layout,
		Supported:   false,
		BoardCmd:    cmdStr,
		ManualGuide: fmt.Sprintf("当前终端未检测到原生分屏 API，请在旁侧窗口/分屏运行：%s", cmdStr),
	}
}

// buildGhosttyAppleScript builds an idempotent Ghostty 1.4+ AppleScript that focuses an existing
// pane/tab matching `marker` (via name override) or opens a new right split / tab with full PATH & env preserved.
func buildGhosttyAppleScript(cmdStr, workDir, marker string, layout LaunchLayout, envPairs []string, envExportPrefix string) string {
	pathVal := os.Getenv("PATH")
	var innerBuilder strings.Builder
	if pathVal != "" {
		fmt.Fprintf(&innerBuilder, "export PATH=%s; ", shellQuote(pathVal))
	}
	if envExportPrefix != "" {
		innerBuilder.WriteString(envExportPrefix)
	}
	innerBuilder.WriteString("exec ")
	innerBuilder.WriteString(cmdStr)
	shellLaunch := "/bin/zsh -lc " + shellQuote(innerBuilder.String())

	var sb strings.Builder
	sb.WriteString("tell application \"Ghostty\"\n")
	sb.WriteString("    if (count of windows) is 0 then error \"未检测到打开的 Ghostty 窗口\"\n")
	if marker != "" {
		fmt.Fprintf(&sb, "    set marker to %s\n", appleScriptString(marker))
		sb.WriteString("    repeat with tb in tabs of front window\n")
		sb.WriteString("        repeat with tm in terminals of tb\n")
		sb.WriteString("            try\n")
		sb.WriteString("                if name override of tm is marker then\n")
		sb.WriteString("                    select tab tb\n")
		sb.WriteString("                    focus tm\n")
		sb.WriteString("                    return \"focused\"\n")
		sb.WriteString("                end if\n")
		sb.WriteString("            end try\n")
		sb.WriteString("        end repeat\n")
		sb.WriteString("    end repeat\n")
	}
	sb.WriteString("    set cfg to new surface configuration\n")
	if workDir != "" {
		fmt.Fprintf(&sb, "    set initial working directory of cfg to %s\n", appleScriptString(workDir))
	}
	fmt.Fprintf(&sb, "    set command of cfg to %s\n", appleScriptString(shellLaunch))
	if len(envPairs) > 0 {
		quotedEnv := make([]string, 0, len(envPairs))
		for _, kv := range envPairs {
			quotedEnv = append(quotedEnv, appleScriptString(kv))
		}
		fmt.Fprintf(&sb, "    set environment variables of cfg to {%s}\n", strings.Join(quotedEnv, ", "))
	}

	if layout == LayoutTab {
		sb.WriteString("    set newTab to new tab in front window with configuration cfg\n")
		sb.WriteString("    set newTerm to focused terminal of newTab\n")
		if marker != "" {
			sb.WriteString("    set name override of newTab to marker\n")
			sb.WriteString("    set name override of newTerm to marker\n")
		}
		sb.WriteString("    select tab newTab\n")
		sb.WriteString("    focus newTerm\n")
		sb.WriteString("    return \"created_tab\"\n")
	} else {
		coordMarker, openPrefix, isCoord, isOpen := parseHiveMarker(marker)
		sb.WriteString("    set curTab to selected tab of front window\n")
		sb.WriteString("    set curTerm to focused terminal of curTab\n")
		if isOpen || isCoord {
			fmt.Fprintf(&sb, "    set coordMarker to %s\n", appleScriptString(coordMarker))
			fmt.Fprintf(&sb, "    set openPrefix to %s\n", appleScriptString(openPrefix))
			sb.WriteString("    set oldOpenTerm to missing value\n")
			sb.WriteString("    set coordTerm to missing value\n")
			sb.WriteString("    repeat with tm in terminals of curTab\n")
			sb.WriteString("        try\n")
			sb.WriteString("            set nm to name override of tm\n")
			sb.WriteString("            if (id of tm is not id of curTerm) then\n")
			sb.WriteString("                if (openPrefix is not \"\") and (nm starts with openPrefix) then\n")
			sb.WriteString("                    set oldOpenTerm to tm\n")
			sb.WriteString("                else if (coordMarker is not \"\") and (nm is coordMarker) then\n")
			sb.WriteString("                    set coordTerm to tm\n")
			sb.WriteString("                end if\n")
			sb.WriteString("            end if\n")
			sb.WriteString("        end try\n")
			sb.WriteString("    end repeat\n")
		}
		if isOpen {
			sb.WriteString("    if oldOpenTerm is not missing value then\n")
			sb.WriteString("        set newTerm to split oldOpenTerm direction down with configuration cfg\n")
			sb.WriteString("        set name override of newTerm to marker\n")
			sb.WriteString("        try\n")
			sb.WriteString("            close oldOpenTerm\n")
			sb.WriteString("        end try\n")
			sb.WriteString("        focus newTerm\n")
			sb.WriteString("        return \"replaced_split\"\n")
			sb.WriteString("    else if coordTerm is not missing value then\n")
			sb.WriteString("        set newTerm to split coordTerm direction down with configuration cfg\n")
			sb.WriteString("        set name override of newTerm to marker\n")
			sb.WriteString("        focus newTerm\n")
			sb.WriteString("        return \"stacked_split\"\n")
			sb.WriteString("    else\n")
			sb.WriteString("        set newTerm to split curTerm direction right with configuration cfg\n")
			sb.WriteString("        set name override of newTerm to marker\n")
			sb.WriteString("        focus newTerm\n")
			sb.WriteString("        return \"created_split\"\n")
			sb.WriteString("    end if\n")
		} else if isCoord {
			sb.WriteString("    if oldOpenTerm is not missing value then\n")
			sb.WriteString("        set newTerm to split oldOpenTerm direction up with configuration cfg\n")
			sb.WriteString("        set name override of newTerm to marker\n")
			sb.WriteString("        focus newTerm\n")
			sb.WriteString("        return \"stacked_split\"\n")
			sb.WriteString("    else\n")
			sb.WriteString("        set newTerm to split curTerm direction right with configuration cfg\n")
			sb.WriteString("        set name override of newTerm to marker\n")
			sb.WriteString("        focus newTerm\n")
			sb.WriteString("        return \"created_split\"\n")
			sb.WriteString("    end if\n")
		} else {
			sb.WriteString("    set newTerm to split curTerm direction right with configuration cfg\n")
			if marker != "" {
				sb.WriteString("    set name override of newTerm to marker\n")
			}
			sb.WriteString("    focus newTerm\n")
			sb.WriteString("    return \"created_split\"\n")
		}
	}
	sb.WriteString("end tell")
	return sb.String()
}

func parseHiveMarker(marker string) (coordMarker string, openPrefix string, isCoord bool, isOpen bool) {
	if strings.HasPrefix(marker, "hive-coord:") {
		sid := strings.TrimPrefix(marker, "hive-coord:")
		if sid != "" {
			return marker, "hive-open:" + sid + ":", true, false
		}
		return marker, "", true, false
	}
	if strings.HasPrefix(marker, "hive-open:") {
		rest := strings.TrimPrefix(marker, "hive-open:")
		if idx := strings.IndexByte(rest, ':'); idx > 0 {
			sid := rest[:idx]
			return "hive-coord:" + sid, "hive-open:" + sid + ":", false, true
		}
	}
	return "", "", false, false
}

// PlanToggleSplitZoom plans toggling native split zoom so the board temporarily hides/restores right companion panes while keeping processes alive.
func PlanToggleSplitZoom() SplitPlan {
	if os.Getenv("TMUX") != "" {
		return SplitPlan{
			Backend:   "tmux",
			Layout:    LayoutSplit,
			Supported: true,
			Command: []string{
				"sh", "-c",
				`if [ "$(tmux list-panes | wc -l | tr -d ' ')" -le 1 ]; then echo no_split; else tmux resize-pane -Z && echo toggled; fi`,
			},
		}
	}
	termProg := strings.ToLower(os.Getenv("TERM_PROGRAM"))
	if runtime.GOOS == "darwin" && strings.Contains(termProg, "ghostty") {
		script := strings.Join([]string{
			`tell application "Ghostty"`,
			`    if (count of windows) is 0 then error "未检测到打开的 Ghostty 窗口"`,
			`    set curTab to selected tab of front window`,
			`    if (count of terminals of curTab) <= 1 then`,
			`        return "no_split"`,
			`    end if`,
			`    perform action "toggle_split_zoom" on (focused terminal of curTab)`,
			`    return "toggled"`,
			`end tell`,
		}, "\n")
		return SplitPlan{
			Backend:   "ghostty",
			Layout:    LayoutSplit,
			Supported: true,
			Command:   []string{"osascript", "-e", script},
		}
	}
	return SplitPlan{
		Backend:     "manual",
		Layout:      LayoutSplit,
		Supported:   false,
		ManualGuide: "当前终端不支持自动收起分屏（Ghostty 可按 ⌘⇧Enter，tmux 可按 Ctrl-b z）",
	}
}

// ToggleSplitZoom toggles split zoom in the current native terminal.
func ToggleSplitZoom() (string, error) {
	plan := PlanToggleSplitZoom()
	if !plan.Supported {
		return "", nil
	}
	return LaunchPaneOrTab(plan)
}

// PlanCloseCompanion plans closing a companion split/tab identified by marker without touching the focused hive board pane.
func PlanCloseCompanion(marker string) SplitPlan {
	marker = strings.TrimSpace(marker)
	if marker == "" {
		return SplitPlan{
			Backend:     "manual",
			Layout:      LayoutSplit,
			Supported:   false,
			ManualGuide: "未指定需要关闭的伴生分屏标识",
		}
	}
	if os.Getenv("TMUX") != "" {
		shCmd := fmt.Sprintf(
			`CLOSED=0; for P in $(tmux list-panes -F '#{pane_id} #{pane_title}' | awk -v cur="$TMUX_PANE" -v m=%s '$1!=cur && $2==m {print $1}'); do tmux kill-pane -t "$P" && CLOSED=1; done; if [ "$CLOSED" -eq 0 ]; then for W in $(tmux list-windows -F '#{window_id} #{window_name}' | awk -v m=%s '$2==m {print $1}'); do tmux kill-window -t "$W" && CLOSED=1; done; fi; if [ "$CLOSED" -gt 0 ]; then echo closed; else echo not_found; fi`,
			shellQuote(marker), shellQuote(marker),
		)
		return SplitPlan{
			Backend:   "tmux",
			Layout:    LayoutSplit,
			Supported: true,
			Command:   []string{"sh", "-c", shCmd},
		}
	}
	termProg := strings.ToLower(os.Getenv("TERM_PROGRAM"))
	if runtime.GOOS == "darwin" && strings.Contains(termProg, "ghostty") {
		script := strings.Join([]string{
			`tell application "Ghostty"`,
			`    if (count of windows) is 0 then return "no_window"`,
			fmt.Sprintf(`    set targetMarker to %s`, appleScriptString(marker)),
			`    set curTerm to focused terminal of selected tab of front window`,
			`    set closedCount to 0`,
			`    repeat with tb in tabs of front window`,
			`        repeat with tm in terminals of tb`,
			`            try`,
			`                if (name override of tm is targetMarker) and (id of tm is not id of curTerm) then`,
			`                    close tm`,
			`                    set closedCount to closedCount + 1`,
			`                end if`,
			`            end try`,
			`        end repeat`,
			`    end repeat`,
			`    if closedCount > 0 then return "closed"`,
			`    return "not_found"`,
			`end tell`,
		}, "\n")
		return SplitPlan{
			Backend:   "ghostty",
			Layout:    LayoutSplit,
			Supported: true,
			Command:   []string{"osascript", "-e", script},
		}
	}
	return SplitPlan{
		Backend:     "manual",
		Layout:      LayoutSplit,
		Supported:   false,
		ManualGuide: "请切换到对应分屏/Tab 手动关闭窗口",
	}
}

// CloseCompanionPane closes the companion pane/tab matching marker.
func CloseCompanionPane(marker string) (string, error) {
	plan := PlanCloseCompanion(marker)
	if !plan.Supported {
		return "", nil
	}
	return LaunchPaneOrTab(plan)
}

func sortedEnvPairs(extraEnv map[string]string) []string {
	if len(extraEnv) == 0 {
		return nil
	}
	keys := make([]string, 0, len(extraEnv))
	for k, v := range extraEnv {
		if strings.TrimSpace(k) != "" && v != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+extraEnv[k])
	}
	return out
}

func buildShellExports(extraEnv map[string]string) string {
	if len(extraEnv) == 0 {
		return ""
	}
	keys := make([]string, 0, len(extraEnv))
	for k, v := range extraEnv {
		if strings.TrimSpace(k) != "" && v != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&sb, "export %s=%s; ", k, shellQuote(extraEnv[k]))
	}
	return sb.String()
}

// LaunchRightBoardSplit executes the detected native split/tab command and returns stdout status (e.g. "focused" / "created_split").
func LaunchRightBoardSplit(plan SplitPlan) error {
	_, err := LaunchPaneOrTab(plan)
	return err
}

// LaunchPaneOrTab executes plan and returns trimmed stdout for caller feedback.
func LaunchPaneOrTab(plan SplitPlan) (string, error) {
	if !plan.Supported || len(plan.Command) == 0 {
		return "", nil
	}
	cmd := exec.Command(plan.Command[0], plan.Command[1:]...)
	out, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(out))
	if err != nil {
		return trimmed, fmt.Errorf("原生分屏/标签（%s）启动失败: %v (%s)", plan.Backend, err, trimmed)
	}
	return trimmed, nil
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func appleScriptString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}
