package driver

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wanyakun/hive/internal/store"
)

func TestScanInstalledAgentCLIsAndCodexConfigDefaultModel(t *testing.T) {
	home := t.TempDir()
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"agy", "claude"} {
		p := filepath.Join(binDir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte("model = \"gpt-5.4-pro\"\n[profiles]\nmodel = \"ignored\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HIVE_AGY_BIN", "")
	t.Setenv("HIVE_CODEX_BIN", "")
	t.Setenv("HIVE_CLAUDE_BIN", "")

	fakeLookup := func(bin string) (string, error) {
		if bin == "codex" {
			return "/opt/homebrew/bin/codex", nil
		}
		return "", errors.New("not found")
	}

	detected := ScanInstalledAgentCLIsInDirs([]string{binDir}, fakeLookup, home)
	byID := make(map[string]DetectedAgentCLI, len(detected))
	for _, d := range detected {
		byID[d.ID] = d
	}

	if !byID["agy"].Installed || !strings.HasSuffix(byID["agy"].Path, "/agy") {
		t.Fatalf("expected agy detected from extra binDir, got %+v", byID["agy"])
	}
	if !byID["claude"].Installed || !byID["claude"].Supported || len(byID["claude"].Models) < 3 {
		t.Fatalf("expected claude detected & supported with presets, got %+v", byID["claude"])
	}
	if !byID["codex"].Installed || byID["codex"].DefaultModel != "gpt-5.4-pro" {
		t.Fatalf("expected codex default model from ~/.codex/config.toml, got %+v", byID["codex"])
	}
	if len(byID["codex"].Models) == 0 || byID["codex"].Models[0] != "gpt-5.4-pro" {
		t.Fatalf("expected codex default model prepended to presets, got %v", byID["codex"].Models)
	}
}

func TestClaudeDriverBuildArgsAndStreamParsing(t *testing.T) {
	drv := NewClaudeDriver()
	args := drv.BuildArgs(TurnRequest{
		Member: store.Member{
			Name:            "reviewer",
			Driver:          "claude",
			Model:           "opus",
			NativeSessionID: "claude-sess-77",
			WorkspaceMode:   "worktree",
		},
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{"-p", "--output-format stream-json", "--verbose", "--dangerously-skip-permissions", "--resume claude-sess-77", "--model opus"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in claude args: %v", want, args)
		}
	}

	roArgs := drv.BuildArgs(TurnRequest{
		Member: store.Member{
			Name:          "auditor",
			Driver:        "claude",
			WorkspaceMode: "readonly",
		},
	})
	if !strings.Contains(strings.Join(roArgs, " "), "--permission-mode plan") {
		t.Fatalf("expected --permission-mode plan for readonly claude member: %v", roArgs)
	}

	// Verify stream-json session_id capture, thinking/tool/text extraction and usage parsing.
	res := &TurnResult{}
	var capturedSID string
	var events []NormalizedEvent
	hooks := TurnHooks{
		OnNativeSessionID: func(id string) { capturedSID = id },
		OnEvent:           func(ev NormalizedEvent) { events = append(events, ev) },
	}
	drv.handleLine(`{"type":"system","session_id":"claude-live-99"}`, res, hooks)
	drv.handleLine(`{"type":"assistant","session_id":"claude-live-99","message":{"content":[{"type":"thinking","thinking":"Inspecting code"},{"type":"tool_use","name":"Bash","input":{"command":"go test"}},{"type":"text","text":"All green!"}],"usage":{"input_tokens":120,"output_tokens":45}}}`, res, hooks)
	if capturedSID != "claude-live-99" || res.NativeSessionID != "claude-live-99" {
		t.Fatalf("expected captured session_id=claude-live-99, got %q / %q", capturedSID, res.NativeSessionID)
	}
	if res.TokensIn != 120 || res.TokensOut != 45 {
		t.Fatalf("expected usage 120/45, got %d/%d", res.TokensIn, res.TokensOut)
	}
	if len(events) != 3 || events[0].Kind != "thinking" || events[1].Kind != "tool_call" || events[2].Kind != "text" {
		t.Fatalf("unexpected parsed claude events: %+v", events)
	}
}
