package cockpit

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/ptyhost"
)

func TestFocusStateRoundTripAndLaunchScript(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())

	in := FocusState{
		SessionID:  "hs_cockpit_1",
		MemberName: "agy",
		IsPlan:     false,
	}
	if err := WriteFocusState(in); err != nil {
		t.Fatalf("WriteFocusState failed: %v", err)
	}
	got, mt, err := ReadFocusState("hs_cockpit_1")
	if err != nil {
		t.Fatalf("ReadFocusState failed: %v", err)
	}
	if got.MemberName != "agy" || got.SessionID != "hs_cockpit_1" || mt.IsZero() {
		t.Fatalf("unexpected FocusState: %+v mt=%v", got, mt)
	}

	if err := WriteExitIntent("hs_cockpit_1", "home"); err != nil {
		t.Fatalf("WriteExitIntent: %v", err)
	}
	if intent := ConsumeExitIntent("hs_cockpit_1"); intent != "home" {
		t.Fatalf("expected home intent, got %q", intent)
	}
	if intent := ConsumeExitIntent("hs_cockpit_1"); intent != "quit" {
		t.Fatalf("expected default quit intent after consume, got %q", intent)
	}

	script := BuildLaunchScript("/usr/local/bin/hive", "hs_cockpit_1", "/tmp/demo", true)
	for _, want := range []string{
		"tmux -L hive new-session",
		"'status' 'off'",
		"'mouse' 'on'",
		"'extended-keys' 'on'",
		"'allow-passthrough' 'all'",
		"'pane-border-lines' 'single'",
		"'pane-border-indicators' 'off'",
		"'pane-border-style' 'fg=#2A2A2E,bg=#18181A'",
		"'pane-active-border-style' 'fg=#3F3F46,bg=#18181A'",
		"select-pane -t \"$LEFT_PANE\" -P 'bg=#18181A,fg=#F0F0F0'",
		"select-pane -t \"$CENTER_PANE\" -P 'bg=#0F0F10,fg=#F0F0F0'",
		"select-pane -t \"$RIGHT_PANE\" -P 'bg=#18181A,fg=#F0F0F0'",
		"bind-key -n S-Left select-pane -L",
		"bind-key -n S-Right select-pane -R",
		"bind-key -n M-Left select-pane -L",
		"bind-key -n F1 run-shell",
		"bind-key -n F2 run-shell",
		"bind-key -n F3 run-shell",
		"_cockpit-left",
		"_cockpit-center",
		"_cockpit-right",
		"@hive_slot",
		"@hive_role",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("expected %q in cockpit launch script:\n%s", want, script)
		}
	}
	if runtime.GOOS != "windows" {
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("launch script failed sh -n syntax check: %v\n%s\nScript:\n%s", err, string(out), script)
		}
	}
}

func TestUnifiedWorkspaceFocusAndScript(t *testing.T) {
	t.Setenv("HIVE_HOME", t.TempDir())

	in := FocusState{
		SessionID:   "hs_ws_1",
		RepoRoot:    "/tmp/repo-a",
		MemberName:  "agy",
		CenterMode:  "diff",
		PreviewRoot: "/tmp/repo-a-wt",
		PreviewPath: "internal/tui/app.go",
		PreviewMode: "diff",
		ThemeID:     "tokyo-night",
	}
	if err := WriteWorkspaceFocus(in); err != nil {
		t.Fatalf("WriteWorkspaceFocus failed: %v", err)
	}
	got, mt, err := ReadWorkspaceFocus()
	if err != nil {
		t.Fatalf("ReadWorkspaceFocus failed: %v", err)
	}
	if mt.IsZero() || got.SessionID != "hs_ws_1" || got.PreviewPath != "internal/tui/app.go" || got.ThemeID != "tokyo-night" || got.CenterMode != "diff" {
		t.Fatalf("unexpected unified WorkspaceFocus: %+v", got)
	}

	if r := AgentPaneRole("hs_ws_1", "agy"); r != "agent:hs_ws_1:agy" {
		t.Fatalf("unexpected AgentPaneRole: %q", r)
	}
	if r := ShellPaneRole("hs_ws_1", "agy"); r != "shell:hs_ws_1:agy" {
		t.Fatalf("unexpected ShellPaneRole: %q", r)
	}

	// Zero-session unified workspace script must still be valid shell syntax and use hive_workspace.
	zeroScript := BuildWorkspaceLaunchScript("/usr/local/bin/hive", "", "/tmp/demo", false)
	for _, want := range []string{
		"tmux -L hive new-session -d -s 'hive_workspace'",
		"HIVE_COCKPIT_WORKSPACE=1",
		"_cockpit-left --workspace",
		"_cockpit-center --workspace",
		"_cockpit-right --workspace",
	} {
		if !strings.Contains(zeroScript, want) {
			t.Fatalf("expected %q in unified workspace script:\n%s", want, zeroScript)
		}
	}

	// With initial session + startCoordLive=true.
	liveScript := BuildWorkspaceLaunchScript("/usr/local/bin/hive", "hs_ws_1", "/tmp/demo", true)
	if !strings.Contains(liveScript, "agent:hs_ws_1:coord") || !strings.Contains(liveScript, "__placeholder__") {
		t.Fatalf("expected live coord role and bg placeholder in script:\n%s", liveScript)
	}

	if runtime.GOOS != "windows" {
		for _, sc := range []string{zeroScript, liveScript} {
			cmd := exec.Command("sh", "-n")
			cmd.Stdin = strings.NewReader(sc)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("unified workspace script failed sh -n: %v\n%s\nScript:\n%s", err, string(out), sc)
			}
		}
	}

	shellCmd := BuildShellCommand("/tmp/my-wt", "@agy")
	if !strings.Contains(shellCmd, "HIVE Shell") || !strings.Contains(shellCmd, "exec ") {
		t.Fatalf("unexpected shell command: %q", shellCmd)
	}
}

func TestSleepIdleCenterPanesGuardsAndReclaims(t *testing.T) {
	if sid, mem, ok := ParseAgentPaneRole("agent:hs_1:coder"); !ok || sid != "hs_1" || mem != "coder" {
		t.Fatalf("ParseAgentPaneRole unexpected: sid=%q mem=%q ok=%v", sid, mem, ok)
	}
	if _, _, ok := ParseAgentPaneRole(PlaceholderRoleID); ok {
		t.Fatal("placeholder role must not parse as agent pane")
	}

	now := time.Unix(1_800_000_000, 0)
	staleTS := now.Add(-45 * time.Minute).Unix()
	freshTS := now.Add(-10 * time.Minute).Unix()

	panes := []ManagedPane{
		// 1. Main visible window: MUST NEVER be slept even if old.
		{ID: "%1", Window: "main", Slot: "center", Role: AgentPaneRole("hs_1", "coord"), WindowActive: true, LastActivityUnix: staleTS},
		// 2. Background pane for currently focused member: MUST NEVER be slept.
		{ID: "%2", Window: "bg_ag_focused", Slot: "center", Role: AgentPaneRole("hs_1", "focused"), LastActivityUnix: staleTS},
		// 3. Background pane for working member: MUST NEVER be slept.
		{ID: "%3", Window: "bg_ag_worker", Slot: "center", Role: AgentPaneRole("hs_1", "busy"), LastActivityUnix: staleTS},
		// 4. Background pane that is still fresh (10m < 30m): MUST NOT be slept.
		{ID: "%4", Window: "bg_ag_fresh", Slot: "center", Role: AgentPaneRole("hs_1", "fresh"), LastActivityUnix: freshTS},
		// 5. Background pane that has been idle 45m >= 30m, not working, not focused: MUST BE SLEPT!
		{ID: "%5", Window: "bg_ag_idle", Slot: "center", Role: AgentPaneRole("hs_1", "idle_agent"), LastActivityUnix: staleTS},
		// 6. Background placeholder viewer: MUST NEVER be slept.
		{ID: "%6", Window: "bg_center", Slot: "center", Role: PlaceholderRoleID, LastActivityUnix: staleTS},
		// 7. Background pane whose tmux window_activity is old, but TUI LastActivity override is fresh: MUST NOT be slept.
		{ID: "%7", Window: "bg_ag_recent_tui", Slot: "center", Role: AgentPaneRole("hs_1", "recent_tui"), LastActivityUnix: staleTS},
		// 8. Background pane with special chars ('.', '/') in session/member name that is working: MUST NOT be slept.
		{ID: "%8", Window: "bg_ag_special_work", Slot: "center", Role: AgentPaneRole("hs.1/a", "dev.1"), LastActivityUnix: staleTS},
		// 9. Background pane with special chars whose TUI LastActivity override is fresh: MUST NOT be slept.
		{ID: "%9", Window: "bg_ag_special_fresh", Slot: "center", Role: AgentPaneRole("hs.1/a", "qa/2"), LastActivityUnix: staleTS},
	}

	var killed []string
	slept, err := SleepIdleCenterPanes(WorkspaceTmuxSession, IdleSleepOptions{
		IdleMins:         30,
		Now:              now,
		ActiveSessionID:  "hs_1",
		ActiveMemberName: "focused",
		WorkingMembers: map[string]bool{
			"hs_1:busy":     true,
			"hs.1/a:dev.1": true,
		},
		LastActivity: map[string]time.Time{
			"hs_1:recent_tui": now.Add(-5 * time.Minute),
			"hs.1/a:qa/2":     now.Add(-3 * time.Minute),
		},
		ListPanesFn: func(string) ([]ManagedPane, error) {
			return panes, nil
		},
		KillPaneFn: func(paneID string) error {
			killed = append(killed, paneID)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("SleepIdleCenterPanes error: %v", err)
	}
	if len(slept) != 1 || slept[0].PaneID != "%5" || slept[0].MemberName != "idle_agent" {
		t.Fatalf("expected only %%5 (idle_agent) slept, got %+v", slept)
	}
	if len(killed) != 1 || killed[0] != "%5" {
		t.Fatalf("expected killed=[%%5], got %v", killed)
	}

	// Disabled when IdleMins == 0.
	killed = nil
	sleptZero, err := SleepIdleCenterPanes(WorkspaceTmuxSession, IdleSleepOptions{
		IdleMins: 0,
		Now:      now,
		ListPanesFn: func(string) ([]ManagedPane, error) {
			return panes, nil
		},
		KillPaneFn: func(paneID string) error {
			killed = append(killed, paneID)
			return nil
		},
	})
	if err != nil || len(sleptZero) != 0 || len(killed) != 0 {
		t.Fatalf("expected 0 panes slept when IdleMins=0, got slept=%+v killed=%v err=%v", sleptZero, killed, err)
	}
}

func TestCenterSelfHealOnMissingCenterAndDeadPaneReplacement(t *testing.T) {
	if !IsSupported() {
		t.Skip("tmux not supported on this platform")
	}

	origExec := tmuxExecFn
	defer func() { tmuxExecFn = origExec }()

	// Scenario 1: main lost center column (%0=left, %2=right), %4 (coord) is alive in bg_ag_coord.
	// ActivateMemberInWorkspace MUST join-pane %4 into main next to %0, lock widths 38/46, and focus main + %4!
	var calls [][]string
	tmuxExecFn = func(args ...string) (string, error) {
		cp := append([]string{}, args...)
		calls = append(calls, cp)
		if len(args) > 0 && args[0] == "list-panes" {
			return strings.Join([]string{
				"%0\tmain\tleft\t\t0",
				"%2\tmain\tright\t\t0",
				"%1\tbg_center\tcenter\t__placeholder__\t0",
				"%4\tbg_ag_coord\tcenter\tagent:hs_demo:coord\t0",
			}, "\n"), nil
		}
		return "", nil
	}

	res, err := ActivateMemberInWorkspace("/usr/local/bin/hive", WorkspaceTmuxSession, "hs_demo", "/tmp/repo", "coord", true)
	if err != nil || res != "activated" {
		t.Fatalf("ActivateMemberInWorkspace failed: res=%q err=%v", res, err)
	}

	hasCall := func(wantSubstr string) bool {
		for _, c := range calls {
			if strings.Contains(strings.Join(c, " "), wantSubstr) {
				return true
			}
		}
		return false
	}
	for _, want := range []string{
		"join-pane -d -h -s %4 -t %0",
		"set-option -p -t %4 @hive_slot center",
		"resize-pane -t %0 -x 38",
		"resize-pane -t %2 -x 46",
		"select-window -t hive_workspace:main",
		"select-pane -t %4",
	} {
		if !hasCall(want) {
			t.Fatalf("expected tmux command containing %q, got calls=%v", want, calls)
		}
	}

	// Scenario 2: dead target pane (%4 dead=1) MUST be killed and respawned with trailing _cockpit-heal!
	calls = nil
	tmuxExecFn = func(args ...string) (string, error) {
		cp := append([]string{}, args...)
		calls = append(calls, cp)
		if len(args) > 0 && args[0] == "list-panes" {
			return strings.Join([]string{
				"%0\tmain\tleft\t\t0",
				"%2\tmain\tright\t\t0",
				"%4\tbg_ag_coord\tcenter\tagent:hs_demo:coord\t1",
			}, "\n"), nil
		}
		if len(args) > 0 && args[0] == "new-window" {
			return "%9", nil
		}
		return "", nil
	}
	if _, err := ActivateMemberInWorkspace("/usr/local/bin/hive", WorkspaceTmuxSession, "hs_demo", "/tmp/repo", "coord", true); err != nil {
		t.Fatalf("ActivateMemberInWorkspace (dead pane) failed: %v", err)
	}
	for _, want := range []string{
		"kill-pane -t %4",
		"_cockpit-heal --tmux-session",
		"join-pane -d -h -s %9 -t %0",
		"select-pane -t %9",
	} {
		if !hasCall(want) {
			t.Fatalf("expected dead-pane recovery command %q, got calls=%v", want, calls)
		}
	}

	// Scenario 3: HealWorkspaceLayout joins __placeholder__ back between %0 and %2 when center is missing.
	calls = nil
	tmuxExecFn = func(args ...string) (string, error) {
		cp := append([]string{}, args...)
		calls = append(calls, cp)
		if len(args) > 0 && args[0] == "list-panes" {
			return strings.Join([]string{
				"%0\tmain\tleft\t\t0",
				"%2\tmain\tright\t\t0",
				"%1\tbg_center\tcenter\t__placeholder__\t0",
			}, "\n"), nil
		}
		return "", nil
	}
	healRes, err := HealWorkspaceLayout("/usr/local/bin/hive", WorkspaceTmuxSession, "")
	if err != nil || healRes != "healed" {
		t.Fatalf("HealWorkspaceLayout = (%q, %v), want (healed, nil)", healRes, err)
	}
	if !hasCall("join-pane -d -h -s %1 -t %0") || !hasCall("resize-pane -t %0 -x 38") || !hasCall("resize-pane -t %2 -x 46") {
		t.Fatalf("expected join-pane + resize 38/46 in HealWorkspaceLayout, got calls=%v", calls)
	}
}

func TestSyncCenterPreservesCurrentPreviewWhenNavigatingNonLiveNodes(t *testing.T) {
	if !IsSupported() {
		t.Skip("tmux not supported on this platform")
	}

	origExec := tmuxExecFn
	defer func() { tmuxExecFn = origExec }()

	var calls [][]string
	tmuxExecFn = func(args ...string) (string, error) {
		cp := append([]string{}, args...)
		calls = append(calls, cp)
		if len(args) > 0 && args[0] == "list-panes" {
			return strings.Join([]string{
				"%0\tmain\tleft\t\t0",
				"%4\tmain\tcenter\tagent:hs_demo:coord\t0",
				"%2\tmain\tright\t\t0",
				"%1\tbg_center\tcenter\t__placeholder__\t0",
			}, "\n"), nil
		}
		return "", nil
	}

	// Navigating sidebar onto @gpt (no live pane yet) MUST keep %4 untouched ("kept_current") without swapping to placeholder!
	status, err := SyncCenterOnWorkspaceSelect(WorkspaceTmuxSession, "hs_demo", "gpt", "agent")
	if err != nil || status != "kept_current" {
		t.Fatalf("SyncCenterOnWorkspaceSelect(idle member) = (%q, %v), want (kept_current, nil)", status, err)
	}
	for _, c := range calls {
		if len(c) > 0 && (c[0] == "swap-pane" || c[0] == "join-pane") {
			t.Fatalf("must NOT swap/join when target has no live pane, got call=%v", c)
		}
	}

	// In file/diff mode, SyncCenterOnWorkspaceSelect ensures placeholder viewer (%1) is shown.
	calls = nil
	status, err = SyncCenterOnWorkspaceSelect(WorkspaceTmuxSession, "hs_demo", "gpt", "diff")
	if err != nil || status != "swapped_placeholder" {
		t.Fatalf("SyncCenterOnWorkspaceSelect(diff) = (%q, %v), want (swapped_placeholder, nil)", status, err)
	}
}

func TestFocusPaneSlotResizeAndPreservedDraggedWidths(t *testing.T) {
	if !IsSupported() {
		t.Skip("tmux not supported on this platform")
	}

	origExec := tmuxExecFn
	defer func() { tmuxExecFn = origExec }()

	var calls [][]string
	tmuxExecFn = func(args ...string) (string, error) {
		cp := append([]string{}, args...)
		calls = append(calls, cp)
		if len(args) > 0 && args[0] == "list-panes" {
			// User manually dragged left pane to 52 cols and right pane to 64 cols!
			return strings.Join([]string{
				"%0\tmain\tleft\t\t0\t52",
				"%1\tmain\tcenter\t__placeholder__\t0\t100",
				"%2\tmain\tright\t\t0\t64",
				"%4\tbg_ag_coord\tcenter\tagent:hs_demo:coord\t0\t100",
			}, "\n"), nil
		}
		return "", nil
	}
	hasCall := func(wantSubstr string) bool {
		for _, c := range calls {
			if strings.Contains(strings.Join(c, " "), wantSubstr) {
				return true
			}
		}
		return false
	}

	// 1. FocusPaneSlot moves cleanly to left/center/right.
	if err := FocusPaneSlot(WorkspaceTmuxSession, "center"); err != nil {
		t.Fatalf("FocusPaneSlot(center): %v", err)
	}
	if !hasCall("select-window -t hive_workspace:main") || !hasCall("select-pane -t %1") {
		t.Fatalf("expected FocusPaneSlot to select main + %%1, got %v", calls)
	}

	// 2. ResizeColumnWidth clamps left (24..76) and right (30..96).
	calls = nil
	wL, err := ResizeColumnWidth(WorkspaceTmuxSession, "left", 999)
	if err != nil || wL != MaxLeftWidthCols {
		t.Fatalf("ResizeColumnWidth(left, 999) = (%d, %v), want (%d, nil)", wL, err, MaxLeftWidthCols)
	}
	if !hasCall("resize-pane -t %0 -x 76") {
		t.Fatalf("expected clamped left resize to 76, got %v", calls)
	}
	calls = nil
	wR, err := ResizeColumnWidth(WorkspaceTmuxSession, "right", 10)
	if err != nil || wR != MinRightWidthCols {
		t.Fatalf("ResizeColumnWidth(right, 10) = (%d, %v), want (%d, nil)", wR, err, MinRightWidthCols)
	}
	if !hasCall("resize-pane -t %2 -x 30") {
		t.Fatalf("expected clamped right resize to 30, got %v", calls)
	}

	// 3. Normal center swap MUST preserve user's dragged widths (52 / 64), NEVER resetting back to 38 / 46!
	calls = nil
	if _, err := ActivateMemberInWorkspace("/usr/local/bin/hive", WorkspaceTmuxSession, "hs_demo", "/tmp/repo", "coord", true); err != nil {
		t.Fatalf("ActivateMemberInWorkspace: %v", err)
	}
	if !hasCall("resize-pane -t %0 -x 52") || !hasCall("resize-pane -t %2 -x 64") {
		t.Fatalf("expected dragged widths 52 and 64 preserved across swap, got calls=%v", calls)
	}
	if hasCall("resize-pane -t %0 -x 38") || hasCall("resize-pane -t %2 -x 46") {
		t.Fatalf("must NOT reset dragged widths to 38/46 during normal 3-col swap, got calls=%v", calls)
	}
}

func TestOpenGlobalPopupArgs(t *testing.T) {
	if !IsSupported() {
		t.Skip("tmux not supported on this platform")
	}
	t.Setenv("HIVE_HOME", t.TempDir())
	origExec := tmuxExecFn
	defer func() {
		tmuxExecFn = origExec
	}()

	var gotArgs []string
	tmuxExecFn = func(args ...string) (string, error) {
		gotArgs = append([]string{}, args...)
		return "", nil
	}

	if err := OpenGlobalPopup("/usr/local/bin/hive", WorkspaceTmuxSession, "添加项目目录", 78, 74, "--kind", "add-project", "-s", "hs_1"); err != nil {
		t.Fatalf("OpenGlobalPopup error: %v", err)
	}
	joined := strings.Join(gotArgs, " ")
	for _, want := range []string{
		"display-popup",
		"-E",
		"-b rounded",
		"-s fg=#F0F0F0,bg=#1C1C1F",
		"-S fg=#3F3F46,bg=#1C1C1F",
		"-T  添加项目目录 ",
		"-w 78%",
		"-h 74%",
		"-t hive_workspace",
		"_cockpit-modal",
		"'--kind' 'add-project'",
		"'-s' 'hs_1'",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in OpenGlobalPopup args: %v", want, gotArgs)
		}
	}
}

func TestApplyCockpitThemePaletteLayeredSurfaces(t *testing.T) {
	if !IsSupported() {
		t.Skip("tmux not supported on this platform")
	}
	origExec := tmuxExecFn
	defer func() {
		tmuxExecFn = origExec
	}()

	var calls []string
	tmuxExecFn = func(args ...string) (string, error) {
		joined := strings.Join(args, " ")
		calls = append(calls, joined)
		if len(args) > 0 && args[0] == "list-panes" {
			return strings.Join([]string{
				"%0\tmain\tleft\t\t0\t38",
				"%1\tmain\tcenter\t__placeholder__\t0\t90",
				"%2\tmain\tright\t\t0\t46",
			}, "\n"), nil
		}
		return "", nil
	}

	pal := PaletteForThemeID("hive-dark")
	if err := ApplyCockpitThemePalette(WorkspaceTmuxSession, pal); err != nil {
		t.Fatalf("ApplyCockpitThemePalette failed: %v", err)
	}
	hasCall := func(sub string) bool {
		for _, c := range calls {
			if strings.Contains(c, sub) {
				return true
			}
		}
		return false
	}
	for _, want := range []string{
		"pane-border-lines single",
		"pane-border-style fg=#2A2A2E,bg=#18181A",
		"pane-active-border-style fg=#3F3F46,bg=#18181A",
		"set-option -p -t %0 window-style bg=#18181A,fg=#F0F0F0",
		"set-option -p -t %0 window-active-style bg=#18181A,fg=#F0F0F0",
		"set-option -p -t %1 window-style bg=#0F0F10,fg=#F0F0F0",
		"set-option -p -t %1 window-active-style bg=#0F0F10,fg=#F0F0F0",
		"set-option -p -t %2 window-style bg=#18181A,fg=#F0F0F0",
		"set-option -p -t %2 window-active-style bg=#18181A,fg=#F0F0F0",
	} {
		if !hasCall(want) {
			t.Fatalf("expected call containing %q, got calls=%v", want, calls)
		}
	}
	if hasCall("select-pane") {
		t.Fatalf("ApplyCockpitThemePalette must never call select-pane and steal focus, calls=%v", calls)
	}
}

func TestToggleLeftAndRightSidebarsAndDoubleCollapsedRestoreBar(t *testing.T) {
	if !IsSupported() {
		t.Skip("tmux not supported on this platform")
	}
	t.Setenv("HIVE_HOME", t.TempDir())
	origExec := tmuxExecFn
	defer func() {
		tmuxExecFn = origExec
	}()

	leftInMain := true
	rightInMain := true
	savedLeftW := "42"
	savedRightW := "50"
	var calls []string

	tmuxExecFn = func(args ...string) (string, error) {
		joined := strings.Join(args, " ")
		calls = append(calls, joined)
		if len(args) == 0 {
			return "", nil
		}
		switch args[0] {
		case "list-panes":
			leftWin := "main"
			if !leftInMain {
				leftWin = "bg_left"
			}
			rightWin := "main"
			if !rightInMain {
				rightWin = "bg_right"
			}
			return strings.Join([]string{
				"%0\t" + leftWin + "\tleft\t\t0\t42",
				"%1\tmain\tcenter\t__placeholder__\t0\t90",
				"%2\t" + rightWin + "\tright\t\t0\t50",
			}, "\n"), nil
		case "show-option":
			if strings.Contains(joined, "@hive_left_width") {
				return savedLeftW, nil
			}
			if strings.Contains(joined, "@hive_right_width") {
				return savedRightW, nil
			}
			return "", nil
		case "break-pane":
			if strings.Contains(joined, "bg_left") {
				leftInMain = false
			}
			if strings.Contains(joined, "bg_right") {
				rightInMain = false
			}
			return "", nil
		case "join-pane":
			if strings.Contains(joined, "-s %0") {
				leftInMain = true
			}
			if strings.Contains(joined, "-s %2") {
				rightInMain = true
			}
			return "", nil
		}
		return "", nil
	}

	hasCall := func(sub string) bool {
		for _, c := range calls {
			if strings.Contains(c, sub) {
				return true
			}
		}
		return false
	}

	// 1. Collapse left sidebar -> saves width 42, breaks to bg_left, keeps status off while right is visible.
	res, err := ToggleLeftSidebarInSession(WorkspaceTmuxSession)
	if err != nil || res != "hidden" {
		t.Fatalf("collapse left: res=%q err=%v", res, err)
	}
	if !hasCall("set-option -t hive_workspace @hive_left_width 42") || !hasCall("break-pane -d -s %0 -n bg_left") {
		t.Fatalf("expected left width persist and break-pane, calls=%v", calls)
	}
	if hasCall("status on") {
		t.Fatalf("status bar must stay off when right sidebar is still visible, calls=%v", calls)
	}

	// 2. Collapse right sidebar too -> both collapsed enables 1-row top restore bar!
	calls = nil
	res, err = ToggleRightInspectorInSession(WorkspaceTmuxSession)
	if err != nil || res != "hidden" {
		t.Fatalf("collapse right: res=%q err=%v", res, err)
	}
	if !hasCall("status on") || !hasCall("status-position top") || !hasCall("[◧ 展开左栏]") || !hasCall("[展开右栏 ◨]") {
		t.Fatalf("expected 1-row clickable top restore bar when both sidebars collapsed, calls=%v", calls)
	}

	// 3. Restore left sidebar -> joins back with saved width 42 and immediately disables status bar!
	calls = nil
	res, err = ToggleLeftSidebarInSession(WorkspaceTmuxSession)
	if err != nil || res != "shown" {
		t.Fatalf("restore left: res=%q err=%v", res, err)
	}
	if !hasCall("join-pane -d -h -b -l 42 -s %0 -t %1") || !hasCall("status off") {
		t.Fatalf("expected left join-pane with width 42 and status off, calls=%v", calls)
	}
}

func TestSyncCenterOnWorkspaceSelectNeverStealsFocus(t *testing.T) {
	if !IsSupported() {
		t.Skip("tmux not supported on this platform")
	}
	t.Setenv("HIVE_HOME", t.TempDir())
	origExec := tmuxExecFn
	defer func() {
		tmuxExecFn = origExec
	}()

	var calls []string
	tmuxExecFn = func(args ...string) (string, error) {
		joined := strings.Join(args, " ")
		calls = append(calls, joined)
		if len(args) > 0 && args[0] == "list-panes" {
			return strings.Join([]string{
				"%0\tmain\tleft\t\t0\t38",
				"%1\tmain\tcenter\tagent:hs_demo:coord\t0\t90",
				"%2\tmain\tright\t\t0\t46",
				"%4\tbg_ag_agy\tcenter\tagent:hs_demo:agy\t0\t90",
			}, "\n"), nil
		}
		return "", nil
	}

	res, err := SyncCenterOnWorkspaceSelect(WorkspaceTmuxSession, "hs_demo", "agy", "agent")
	if err != nil {
		t.Fatalf("SyncCenterOnWorkspaceSelect failed: %v", err)
	}
	if res != "swapped_live" {
		t.Fatalf("expected swapped_live, got %q", res)
	}
	hasSwapDetached := false
	for _, c := range calls {
		if strings.HasPrefix(c, "select-pane") {
			t.Fatalf("SyncCenterOnWorkspaceSelect MUST NOT steal keyboard focus via select-pane, got call %q (all=%v)", c, calls)
		}
		if strings.Contains(c, "swap-pane -d -s %1 -t %4") {
			hasSwapDetached = true
		}
	}
	if !hasSwapDetached {
		t.Fatalf("expected detached swap-pane -d, calls=%v", calls)
	}
}

func TestSyncCenterAutoMountsSharedPTYWithoutStealingFocus(t *testing.T) {
	if !IsSupported() {
		t.Skip("tmux not supported on this platform")
	}
	hiveHome := t.TempDir()
	t.Setenv("HIVE_HOME", hiveHome)
	ptyhost.UpsertSharedRegistryEntry(hiveHome, ptyhost.SharedPtyRegistryEntry{
		LogicalKey: ptyhost.AgentLogicalKey("hs_sync", "coord"),
		PtyID:      "pty_shared_1",
		SessionID:  "hs_sync",
		MemberName: "coord",
		Driver:     "agy",
		Title:      "@coord",
		WorkDir:    hiveHome,
		ChildPID:   uint32(os.Getpid()),
		UpdatedAt:  time.Now().Unix(),
	})

	origExec := tmuxExecFn
	defer func() {
		tmuxExecFn = origExec
	}()

	var calls []string
	tmuxExecFn = func(args ...string) (string, error) {
		joined := strings.Join(args, " ")
		calls = append(calls, joined)
		if len(args) == 0 {
			return "", nil
		}
		switch args[0] {
		case "list-panes":
			return strings.Join([]string{
				"%0\tmain\tleft\t\t0\t38\t0\t",
				"%1\tmain\tcenter\t__placeholder__\t0\t90\t0\t",
				"%2\tmain\tright\t\t0\t46\t0\t",
			}, "\n"), nil
		case "new-window":
			return "%9", nil
		}
		return "", nil
	}

	res, err := SyncCenterOnWorkspaceSelect(WorkspaceTmuxSession, "hs_sync", "coord", "agent")
	if err != nil {
		t.Fatalf("SyncCenterOnWorkspaceSelect failed: %v", err)
	}
	if res != "rebound_shared" {
		t.Fatalf("expected rebound_shared, got %q (calls=%v)", res, calls)
	}

	var hasNewWindow, hasPtyIDOpt, hasDetachedSwap bool
	for _, c := range calls {
		if strings.HasPrefix(c, "select-pane") {
			t.Fatalf("SyncCenterOnWorkspaceSelect MUST NOT steal focus via select-pane: %q", c)
		}
		if strings.HasPrefix(c, "new-window -d") && strings.Contains(c, "_pty-attach --pty-id 'pty_shared_1'") {
			hasNewWindow = true
		}
		if strings.Contains(c, "set-option -p -t %9 @hive_pty_id pty_shared_1") {
			hasPtyIDOpt = true
		}
		if strings.Contains(c, "swap-pane -d -s %1 -t %9") {
			hasDetachedSwap = true
		}
	}
	if !hasNewWindow || !hasPtyIDOpt || !hasDetachedSwap {
		t.Fatalf("expected detached mount + @hive_pty_id + swap-pane -d, got newWin=%v ptyOpt=%v swap=%v calls=%v",
			hasNewWindow, hasPtyIDOpt, hasDetachedSwap, calls)
	}
}

func TestSyncCenterHotRebindsLegacyPaneToSharedPTY(t *testing.T) {
	if !IsSupported() {
		t.Skip("tmux not supported on this platform")
	}
	hiveHome := t.TempDir()
	t.Setenv("HIVE_HOME", hiveHome)
	ptyhost.UpsertSharedRegistryEntry(hiveHome, ptyhost.SharedPtyRegistryEntry{
		LogicalKey: ptyhost.AgentLogicalKey("hs_sync", "coord"),
		PtyID:      "pty_shared_2",
		SessionID:  "hs_sync",
		MemberName: "coord",
		Driver:     "agy",
		Title:      "@coord",
		WorkDir:    hiveHome,
		ChildPID:   uint32(os.Getpid()),
		UpdatedAt:  time.Now().Unix(),
	})

	origExec := tmuxExecFn
	defer func() {
		tmuxExecFn = origExec
	}()

	var calls []string
	tmuxExecFn = func(args ...string) (string, error) {
		joined := strings.Join(args, " ")
		calls = append(calls, joined)
		if len(args) > 0 && args[0] == "list-panes" {
			return strings.Join([]string{
				"%0\tmain\tleft\t\t0\t38\t0\t",
				"%4\tmain\tcenter\tagent:hs_sync:coord\t0\t90\t0\t",
				"%2\tmain\tright\t\t0\t46\t0\t",
			}, "\n"), nil
		}
		return "", nil
	}

	res, err := SyncCenterOnWorkspaceSelect(WorkspaceTmuxSession, "hs_sync", "coord", "agent")
	if err != nil {
		t.Fatalf("SyncCenterOnWorkspaceSelect failed: %v", err)
	}
	if res != "rebound_shared" {
		t.Fatalf("expected rebound_shared, got %q (calls=%v)", res, calls)
	}

	var hasRespawn, hasPtyIDOpt bool
	for _, c := range calls {
		if strings.HasPrefix(c, "select-pane") {
			t.Fatalf("SyncCenterOnWorkspaceSelect MUST NOT steal focus via select-pane: %q", c)
		}
		if strings.HasPrefix(c, "respawn-pane -k -t %4") && strings.Contains(c, "_pty-attach --pty-id 'pty_shared_2'") {
			hasRespawn = true
		}
		if strings.Contains(c, "set-option -p -t %4 @hive_pty_id pty_shared_2") {
			hasPtyIDOpt = true
		}
	}
	if !hasRespawn || !hasPtyIDOpt {
		t.Fatalf("expected respawn-pane -k hot-rebind + @hive_pty_id update, got respawn=%v ptyOpt=%v calls=%v",
			hasRespawn, hasPtyIDOpt, calls)
	}
}
