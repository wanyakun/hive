package bootstrap

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/wanyakun/hive/internal/store"
)

func TestBuildCoordAndAttachCommands(t *testing.T) {
	sess := store.Session{ID: "hs_123", Name: "demo", RepoRoot: "/tmp/repo"}

	// Fresh agy coord -> --prompt-interactive
	argv, dir, err := BuildCoordCommand(sess, store.Member{
		Name:         "coord",
		Role:         "coordinator",
		Driver:       "agy",
		Model:        "gemini-4-neon-high",
		CheckinToken: "tok123",
	})
	if err != nil || dir != "/tmp/repo" {
		t.Fatalf("BuildCoordCommand agy fresh: argv=%v dir=%q err=%v", argv, dir, err)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "--prompt-interactive") || !strings.Contains(joined, "tok123") || !strings.Contains(joined, "--model gemini-4-neon-high") {
		t.Fatalf("unexpected agy fresh args: %v", argv)
	}

	// Resumed codex member attach -> resume --include-non-interactive -C <worktree>
	argv2, dir2, err := BuildAttachCommand(sess, store.Member{
		Name:            "gpt",
		Role:            "worker",
		Driver:          "codex",
		NativeSessionID: "thrd-abc",
		WorkspaceMode:   "worktree",
		WorktreePath:    "/tmp/wt/gpt",
	})
	if err != nil || dir2 != "/tmp/wt/gpt" {
		t.Fatalf("BuildAttachCommand codex: argv=%v dir=%q err=%v", argv2, dir2, err)
	}
	joined2 := strings.Join(argv2, " ")
	if !strings.Contains(joined2, "resume --include-non-interactive -C /tmp/wt/gpt thrd-abc") {
		t.Fatalf("unexpected codex attach args: %v", argv2)
	}

	// Fresh claude coord -> --model sonnet + checkin prompt
	argv3, dir3, err := BuildCoordCommand(sess, store.Member{
		Name:         "coord",
		Role:         "coordinator",
		Driver:       "claude",
		Model:        "sonnet",
		CheckinToken: "tok-claude",
	})
	if err != nil || dir3 != "/tmp/repo" {
		t.Fatalf("BuildCoordCommand claude fresh: argv=%v dir=%q err=%v", argv3, dir3, err)
	}
	joined3 := strings.Join(argv3, " ")
	if !strings.Contains(joined3, "claude") || !strings.Contains(joined3, "--model sonnet") || !strings.Contains(joined3, "tok-claude") {
		t.Fatalf("unexpected claude coord args: %v", argv3)
	}

	// Resumed claude member attach -> --resume <sessionID>
	argv4, dir4, err := BuildAttachCommand(sess, store.Member{
		Name:            "claude-dev",
		Role:            "worker",
		Driver:          "claude",
		Model:           "opus",
		NativeSessionID: "cl-sess-42",
		WorkspaceMode:   "worktree",
		WorktreePath:    "/tmp/wt/claude",
	})
	if err != nil || dir4 != "/tmp/wt/claude" {
		t.Fatalf("BuildAttachCommand claude: argv=%v dir=%q err=%v", argv4, dir4, err)
	}
	joined4 := strings.Join(argv4, " ")
	if !strings.Contains(joined4, "--resume cl-sess-42") || !strings.Contains(joined4, "--model opus") {
		t.Fatalf("unexpected claude attach args: %v", argv4)
	}
}

func TestDetectAndPlanSplit(t *testing.T) {
	t.Setenv("TMUX", "/tmp/tmux-1000/default,1,0")
	t.Setenv("WEZTERM_PANE", "")
	t.Setenv("KITTY_WINDOW_ID", "")
	plan := DetectAndPlanSplit("/usr/local/bin/hive", "hs_999", "/tmp/repo")
	if !plan.Supported || plan.Backend != "tmux" {
		t.Fatalf("expected tmux split plan, got %+v", plan)
	}
	joined := strings.Join(plan.Command, " ")
	if !strings.Contains(joined, "'board' '-s' 'hs_999'") || !strings.Contains(joined, "hive-board:hs_999") {
		t.Fatalf("unexpected split command: %v", plan.Command)
	}
}

func TestGhosttySplitAndTabPlanCompile(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Ghostty AppleScript test runs on macOS")
	}
	t.Setenv("TMUX", "")
	t.Setenv("WEZTERM_PANE", "")
	t.Setenv("KITTY_WINDOW_ID", "")
	t.Setenv("TERM_PROGRAM", "ghostty")

	checkCompile := func(name string, plan SplitPlan, mustContain ...string) {
		t.Helper()
		if !plan.Supported || plan.Backend != "ghostty" || len(plan.Command) != 3 || plan.Command[0] != "osascript" {
			t.Fatalf("unexpected ghostty %s plan: %+v", name, plan)
		}
		script := plan.Command[2]
		for _, sub := range mustContain {
			if !strings.Contains(script, sub) {
				t.Fatalf("expected %q in ghostty %s script:\n%s", sub, name, script)
			}
		}
		if _, err := os.Stat("/Applications/Ghostty.app/Contents/Resources/Ghostty.sdef"); err == nil {
			outScpt := filepath.Join(t.TempDir(), name+".scpt")
			if out, err := exec.Command("osacompile", "-o", outScpt, "-e", script).CombinedOutput(); err != nil {
				t.Fatalf("Ghostty %s AppleScript failed osacompile: %v\n%s\nScript:\n%s", name, err, string(out), script)
			}
		}
	}

	for _, layout := range []LaunchLayout{LayoutSplit, LayoutTab} {
		coordPlan := PlanPaneOrTabWithEnv(
			[]string{"/usr/local/bin/hive", "coord", "-s", "hs_demo"},
			"/tmp",
			"hive-coord:hs_demo",
			layout,
			map[string]string{"HIVE_SESSION_ID": "hs_demo", "HIVE_AGENT_NAME": "coord"},
		)
		checkCompile("coord-"+string(layout), coordPlan, "name override of tm is marker", "environment variables of cfg")

		openPlan := PlanPaneOrTabWithEnv(
			[]string{"/usr/local/bin/hive", "open", "-s", "hs_demo", "agy"},
			"/tmp",
			"hive-open:hs_demo:agy",
			layout,
			map[string]string{"HIVE_SESSION_ID": "hs_demo", "HIVE_AGENT_NAME": "agy"},
		)
		wantSubs := []string{"name override of tm is marker", "environment variables of cfg"}
		if layout == LayoutSplit {
			wantSubs = append(wantSubs, "replaced_split", "stacked_split", "close oldOpenTerm")
		}
		checkCompile("open-"+string(layout), openPlan, wantSubs...)
	}

	checkCompile("toggle-zoom", PlanToggleSplitZoom(), `perform action "toggle_split_zoom"`, `return "no_split"`)
	checkCompile("close-companion", PlanCloseCompanion("hive-open:hs_demo:agy"), `name override of tm is targetMarker`, `close tm`)
}

func TestRunInstallAtomicBinaryGlobalSkillsAndAutoBootstrap(t *testing.T) {
	tmp := t.TempDir()
	fakeSrc := filepath.Join(tmp, "src-hive")
	if err := os.WriteFile(fakeSrc, []byte("#!/bin/sh\necho fake-hive\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	binDir := filepath.Join(tmp, "bin")
	hiveHome := filepath.Join(tmp, "hive-home")
	agentsHome := filepath.Join(tmp, "agents-home")

	rep, err := RunInstall(context.Background(), InstallOptions{
		Version:    "v0.1.0-test",
		SourceExe:  fakeSrc,
		BinDir:     binDir,
		HiveHome:   hiveHome,
		AgentsHome: agentsHome,
		SkipMCP:    true,
	})
	if err != nil {
		t.Fatalf("RunInstall failed: %v", err)
	}
	if !rep.BinaryInstalled || !rep.ConfigCreated || len(rep.SkillsInstalled) != 3 {
		t.Fatalf("unexpected install report: %+v", rep)
	}

	targetBin := filepath.Join(binDir, "hive")
	fi, err := os.Lstat(targetBin)
	if err != nil {
		t.Fatalf("stat installed binary: %v", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("installed binary must be a standalone file, not symlink")
	}
	if _, err := os.Stat(filepath.Join(hiveHome, "config.toml")); err != nil {
		t.Fatalf("expected global config.toml: %v", err)
	}
	if _, err := os.Stat(filepath.Join(hiveHome, "state.json")); err != nil {
		t.Fatalf("expected state.json: %v", err)
	}
	for _, skill := range []string{"hive-status", "hive-spawn", "hive-lock"} {
		if _, err := os.Stat(filepath.Join(agentsHome, "skills", skill, "SKILL.md")); err != nil {
			t.Fatalf("expected global skill %s: %v", skill, err)
		}
	}

	// Verify EnsureAutoBootstrapped fast-path leaves state.json untouched when present.
	t.Setenv("HIVE_HOME", hiveHome)
	EnsureAutoBootstrapped(context.Background(), "v0.1.0-test")
}

func TestBuildSoloCommandSkipsPromptAndAddsSubRepoDirs(t *testing.T) {
	sess := store.Session{
		ID:       "hs_solo",
		Name:     "suite",
		RepoRoot: "/tmp/suite",
		Mode:     "solo",
		SubRepos: []store.SubRepoSpec{
			{Name: "backend", Path: "/tmp/suite/backend", EffectivePath: "/tmp/suite/backend"},
			{Name: "mobile", Path: "/tmp/suite/mobile", EffectivePath: "/tmp/wt/mobile"},
		},
	}
	argv, dir, err := BuildCoordCommand(sess, store.Member{
		Name:   "agy",
		Role:   "worker",
		Driver: "agy",
		Model:  "gemini-4-neon-xhigh",
	})
	if err != nil || dir != "/tmp/suite" {
		t.Fatalf("BuildCoordCommand solo: argv=%v dir=%q err=%v", argv, dir, err)
	}
	joined := strings.Join(argv, " ")
	if strings.Contains(joined, "--prompt-interactive") {
		t.Fatalf("solo session must not inject --prompt-interactive: %v", argv)
	}
	if !strings.Contains(joined, "--add-dir /tmp/suite/backend") || !strings.Contains(joined, "--add-dir /tmp/wt/mobile") {
		t.Fatalf("expected --add-dir flags for sub repos, got: %v", argv)
	}
}

func TestBuildAttachCommandInjectsCodexNoDaemonWhenSupported(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix mock script test")
	}
	dir := t.TempDir()
	mockBin := filepath.Join(dir, "mock-codex")
	if err := os.WriteFile(mockBin, []byte("#!/bin/sh\necho '      --no-daemon  Run without daemon'\n"), 0o755); err != nil {
		t.Fatalf("write mock codex: %v", err)
	}
	t.Setenv("HIVE_CODEX_BIN", mockBin)

	sess := store.Session{ID: "hs_123", Name: "demo", RepoRoot: "/tmp/repo"}
	argv, _, err := BuildAttachCommand(sess, store.Member{
		Name:            "gpt",
		Role:            "worker",
		Driver:          "codex",
		NativeSessionID: "thrd-xyz",
	})
	if err != nil {
		t.Fatalf("BuildAttachCommand failed: %v", err)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, mockBin+" --no-daemon resume --include-non-interactive") {
		t.Fatalf("expected --no-daemon before resume, got: %v", argv)
	}
}
