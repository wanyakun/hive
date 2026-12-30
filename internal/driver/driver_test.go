package driver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/store"
)

func writeFakeScript(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("#!/usr/bin/env bash\nset -euo pipefail\n"+body), 0o755); err != nil {
		t.Fatalf("write fake script %s: %v", name, err)
	}
	return p
}

func TestDetectQuotaError(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"HTTP 429 Too Many Requests: rate_limit_exceeded", true},
		{"googleapi: Error 429: RESOURCE_EXHAUSTED", true},
		{"You have reached your weekly limit", true},
		{"syntax error near unexpected token", false},
	}
	for _, tc := range cases {
		got, _ := DetectQuotaError(tc.in)
		if got != tc.want {
			t.Fatalf("DetectQuotaError(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestAgyDriverArgsEnvAndStreamParsing(t *testing.T) {
	argsOut := filepath.Join(t.TempDir(), "args.txt")
	fakeBin := writeFakeScript(t, "fake-agy", `
printf '%s\n' "$@" > "`+argsOut+`"
printf 'ENV:%s:%s:%s\n' "$HIVE_SESSION_ID" "$HIVE_AGENT_NAME" "$HIVE_TURN_ID" >> "`+argsOut+`"
echo '{"type":"system","conversation_id":"conv-agy-123"}'
echo '{"type":"thinking","text":"检查补丁 diff"}'
echo '{"type":"tool_call","name":"Bash","input":{"cmd":"go test"}}'
echo '{"type":"tool_result","name":"Bash","output":"PASS"}'
echo '{"type":"result","text":"复审通过","usage":{"input_tokens":1200,"output_tokens":340}}'
`)

	d := &AgyDriver{BinPath: fakeBin}
	var gotPID int
	var gotNativeID string
	var events []NormalizedEvent

	res, err := d.RunTurn(context.Background(), TurnRequest{
		SessionID: "hs_test_1",
		WorkDir:   t.TempDir(),
		TurnID:    "trn_1",
		Member: store.Member{
			Name:          "verifier",
			Role:          "verifier",
			Driver:        "agy",
			Model:         "gemini-4-neon-high",
			WorkspaceMode: "worktree",
		},
		Prompt: "hello verifier",
	}, TurnHooks{
		OnPID:             func(pid int) { gotPID = pid },
		OnNativeSessionID: func(id string) { gotNativeID = id },
		OnEvent:           func(ev NormalizedEvent) { events = append(events, ev) },
	})
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if gotPID <= 0 || gotNativeID != "conv-agy-123" || res.NativeSessionID != "conv-agy-123" {
		t.Fatalf("unexpected pid/nativeID: pid=%d native=%q res=%+v", gotPID, gotNativeID, res)
	}
	if res.TokensIn != 1200 || res.TokensOut != 340 {
		t.Fatalf("unexpected token usage: %+v", res)
	}
	if len(events) != 4 || events[0].Kind != "thinking" || events[1].Kind != "tool_call" || events[2].Kind != "tool_result" || events[3].Kind != "text" {
		t.Fatalf("unexpected normalized events: %+v", events)
	}

	rawArgs, _ := os.ReadFile(argsOut)
	argsText := string(rawArgs)
	lines := strings.Split(strings.TrimSpace(argsText), "\n")
	if len(lines) < 3 || lines[0] != "--no-server" {
		t.Fatalf("expected --no-server as first flag before --print=..., got:\n%s", argsText)
	}
	for _, want := range []string{"--no-server", "--output-format", "stream-json", "--dangerously-skip-permissions", "--model", "gemini-4-neon-high", "--print=hello verifier", "ENV:hs_test_1:verifier:trn_1"} {
		if !strings.Contains(argsText, want) {
			t.Fatalf("expected %q in agy invocation, got:\n%s", want, argsText)
		}
	}
}

func TestCodexDriverResumeAndQuotaDetection(t *testing.T) {
	fakeBin := writeFakeScript(t, "fake-codex", `
cat > /dev/null
echo '{"type":"thread.started","thread_id":"thrd-codex-999"}'
echo '{"type":"item.completed","item":{"type":"reasoning","text":"准备修改代码"}}'
echo '{"type":"item.started","item":{"type":"command_execution","command":"pytest -q"}}'
echo '{"type":"item.completed","item":{"type":"command_execution","command":"pytest -q","aggregated_output":"5 passed"}}'
echo '{"type":"turn.failed","error":{"message":"HTTP 429 rate_limit_exceeded"}}'
exit 1
`)

	d := &CodexDriver{BinPath: fakeBin}
	var events []NormalizedEvent
	res, err := d.RunTurn(context.Background(), TurnRequest{
		SessionID: "hs_test_2",
		WorkDir:   t.TempDir(),
		TurnID:    "trn_2",
		Member: store.Member{
			Name:          "gpt",
			Role:          "worker",
			Driver:        "codex",
			WorkspaceMode: "inherit",
		},
		Prompt: "do work",
	}, TurnHooks{
		OnEvent: func(ev NormalizedEvent) { events = append(events, ev) },
	})
	if err == nil {
		t.Fatal("expected non-zero exit error on failed turn")
	}
	if !res.QuotaHalted || res.NativeSessionID != "thrd-codex-999" {
		t.Fatalf("expected QuotaHalted=true and thread_id captured, got %+v", res)
	}
	if len(events) < 4 || events[len(events)-1].Kind != "quota_halt" {
		t.Fatalf("expected final event quota_halt, got %+v", events)
	}
}

func TestBuildTurnPromptFixOnReview(t *testing.T) {
	prompt := BuildTurnPrompt(PromptInput{
		Session: store.Session{ID: "hs_1", Name: "s1", Phase: "DEV", Verdict: "CHANGES_REQUESTED"},
		Member:  store.Member{Name: "verifier", Role: "verifier", Driver: "agy", WorkspaceMode: "worktree"},
		Lease:   store.WriteLease{OwnerMember: "verifier"},
		WorkDir: "/tmp/wt",
		CharterRules: []string{
			"全程简体中文",
		},
		ReviewRound:      2,
		Gates:            config.DefaultConfig().Gates,
		ForceFixOnReview: true,
	})
	for _, want := range []string{"[MANDATORY FIX-ON-REVIEW]", "全程简体中文", "你当前是否持锁: `true`"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected %q in prompt, got:\n%s", want, prompt)
		}
	}
}

func TestHeadlessDriversPropagateExtraDirs(t *testing.T) {
	req := TurnRequest{
		WorkDir:   "/tmp/ws",
		ExtraDirs: []string{"/tmp/ws/perf-ios", "/tmp/ws/polygenix", "/tmp/ws/perf-ios", "/tmp/ws"},
		Member:    store.Member{Name: "scout", Role: "worker", WorkspaceMode: "readonly"},
		Prompt:    "check repos",
	}

	agyArgs := strings.Join(NewAgyDriver().BuildArgs(req), " ")
	if strings.Count(agyArgs, "--add-dir") != 2 || !strings.Contains(agyArgs, "--add-dir /tmp/ws/perf-ios") || !strings.Contains(agyArgs, "--add-dir /tmp/ws/polygenix") {
		t.Fatalf("unexpected agy extra dirs args: %s", agyArgs)
	}
	if strings.Index(agyArgs, "--add-dir") > strings.Index(agyArgs, "--print=") {
		t.Fatalf("agy --add-dir must appear before --print=: %s", agyArgs)
	}

	codexArgs := strings.Join(NewCodexDriver().BuildArgs(req), " ")
	if strings.Count(codexArgs, "--add-dir") != 2 || !strings.HasSuffix(codexArgs, " -") {
		t.Fatalf("unexpected codex extra dirs args: %s", codexArgs)
	}

	claudeArgs := strings.Join(NewClaudeDriver().BuildArgs(req), " ")
	if strings.Count(claudeArgs, "--add-dir") != 2 || !strings.Contains(claudeArgs, "--add-dir /tmp/ws/polygenix") {
		t.Fatalf("unexpected claude extra dirs args: %s", claudeArgs)
	}
}
