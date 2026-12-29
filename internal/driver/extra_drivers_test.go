package driver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/sysproc"
)

// fakeCLISource is a tiny stdlib-only Go binary compiled into t.TempDir() so all
// Gemini / OpenCode / ACP driver tests run deterministically on macOS, Linux, and Windows
// without requiring bash/jq/python.
const fakeCLISource = `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

func main() {
	mode := os.Getenv("HIVE_FAKE_MODE")
	switch mode {
	case "gemini":
		runGemini()
	case "gemini_quota":
		runGeminiQuota()
	case "opencode":
		runOpenCode()
	case "opencode_quota":
		runOpenCodeQuota()
	case "acp":
		runACP(false, false)
	case "acp_quota":
		runACP(true, false)
	case "acp_hang":
		runACP(false, true)
	default:
		fmt.Fprintf(os.Stderr, "unknown HIVE_FAKE_MODE=%q\n", mode)
		os.Exit(2)
	}
}

func recordInvocation(prompt []byte) {
	if p := os.Getenv("HIVE_FAKE_ARGS_FILE"); p != "" {
		_ = os.WriteFile(p, []byte(strings.Join(os.Args[1:], "\n")), 0o600)
	}
	if p := os.Getenv("HIVE_FAKE_STDIN_FILE"); p != "" {
		_ = os.WriteFile(p, prompt, 0o600)
	}
	if p := os.Getenv("HIVE_FAKE_ENV_FILE"); p != "" {
		line := fmt.Sprintf("%s|%s|%s", os.Getenv("HIVE_SESSION_ID"), os.Getenv("HIVE_AGENT_NAME"), os.Getenv("HIVE_TURN_ID"))
		_ = os.WriteFile(p, []byte(line), 0o600)
	}
}

func runGemini() {
	prompt, _ := io.ReadAll(os.Stdin)
	recordInvocation(prompt)
	fmt.Println(` + "`" + `{"type":"init","session_id":"gem-sess-42","model":"gemini-2.5-pro"}` + "`" + `)
	fmt.Println(` + "`" + `{"type":"message","role":"user","content":"should be ignored"}` + "`" + `)
	fmt.Println(` + "`" + `{"type":"thinking","content":"正在分析多仓代码结构"}` + "`" + `)
	fmt.Println(` + "`" + `{"type":"tool_use","tool_name":"run_shell_command","tool_id":"t1","parameters":{"command":"go test ./..."}}` + "`" + `)
	fmt.Println(` + "`" + `{"type":"tool_result","tool_name":"run_shell_command","tool_id":"t1","status":"success","output":"PASS ok"}` + "`" + `)
	fmt.Println(` + "`" + `{"type":"message","role":"assistant","content":"已完成全部验证"}` + "`" + `)
	fmt.Println(` + "`" + `{"type":"result","status":"success","stats":{"input_tokens":1450,"output_tokens":320}}` + "`" + `)
}

func runGeminiQuota() {
	_, _ = io.ReadAll(os.Stdin)
	fmt.Println(` + "`" + `{"type":"init","session_id":"gem-sess-429"}` + "`" + `)
	fmt.Println(` + "`" + `{"type":"error","severity":"error","message":"HTTP 429 Too Many Requests: RESOURCE_EXHAUSTED"}` + "`" + `)
	os.Exit(1)
}

func runOpenCode() {
	prompt, _ := io.ReadAll(os.Stdin)
	recordInvocation(prompt)
	fmt.Println(` + "`" + `{"type":"step_start","sessionID":"ses_oc_99","part":{"type":"step-start"}}` + "`" + `)
	fmt.Println(` + "`" + `{"type":"reasoning","sessionID":"ses_oc_99","part":{"type":"reasoning","text":"梳理模块接口定义"}}` + "`" + `)
	fmt.Println(` + "`" + `{"type":"tool_use","sessionID":"ses_oc_99","part":{"type":"tool","tool":"bash","state":{"status":"completed","input":{"command":"go vet ./..."},"output":"clean"}}}` + "`" + `)
	fmt.Println(` + "`" + `{"type":"text","sessionID":"ses_oc_99","part":{"type":"text","text":"OpenCode 执行完成"}}` + "`" + `)
	fmt.Println(` + "`" + `{"type":"step_finish","sessionID":"ses_oc_99","part":{"type":"step-finish","reason":"stop","tokens":{"input":980,"output":240,"reasoning":20}}}` + "`" + `)
}

func runOpenCodeQuota() {
	_, _ = io.ReadAll(os.Stdin)
	fmt.Println(` + "`" + `{"type":"step_start","sessionID":"ses_oc_429"}` + "`" + `)
	fmt.Println(` + "`" + `{"type":"error","sessionID":"ses_oc_429","error":{"name":"APIError","data":{"message":"rate_limit_exceeded on provider","statusCode":429}}}` + "`" + `)
	os.Exit(1)
}

type rpcReq struct {
	JSONRPC string          ` + "`json:\"jsonrpc\"`" + `
	ID      json.RawMessage ` + "`json:\"id\"`" + `
	Method  string          ` + "`json:\"method\"`" + `
	Params  json.RawMessage ` + "`json:\"params\"`" + `
}

func runACP(quotaErr bool, hang bool) {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	enc := json.NewEncoder(os.Stdout)
	var trace []string

	recordTrace := func() {
		if p := os.Getenv("HIVE_FAKE_ACP_TRACE"); p != "" {
			b, _ := json.Marshal(trace)
			_ = os.WriteFile(p, b, 0o600)
		}
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcReq
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		if req.Method == "" {
			// Response to server-initiated request (e.g. session/request_permission).
			trace = append(trace, "client_resp:"+string(req.ID))
			recordTrace()
			continue
		}
		trace = append(trace, req.Method)
		recordTrace()

		switch req.Method {
		case "initialize":
			var p map[string]any
			_ = json.Unmarshal(req.Params, &p)
			if p["protocolVersion"] != float64(1) {
				_ = enc.Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error":   map[string]any{"code": -32602, "message": "bad protocolVersion"},
				})
				return
			}
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": "fake-acp", "version": "1.0.0"},
				},
			})

		case "session/new":
			var p map[string]any
			_ = json.Unmarshal(req.Params, &p)
			if p["cwd"] == nil || p["cwd"] == "" {
				_ = enc.Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error":   map[string]any{"code": -32602, "message": "missing cwd"},
				})
				return
			}
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"sessionId": "acp-sess-101"},
			})

		case "session/load":
			var p map[string]any
			_ = json.Unmarshal(req.Params, &p)
			sid, _ := p["sessionId"].(string)
			cwd, _ := p["cwd"].(string)
			if sid == "" || cwd == "" {
				_ = enc.Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error":   map[string]any{"code": -32602, "message": "missing sessionId or cwd"},
				})
				return
			}
			trace = append(trace, "loaded:"+sid)
			recordTrace()
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{},
			})

		case "session/prompt":
			var p struct {
				SessionID string ` + "`json:\"sessionId\"`" + `
				Prompt    []struct {
					Type string ` + "`json:\"type\"`" + `
					Text string ` + "`json:\"text\"`" + `
				} ` + "`json:\"prompt\"`" + `
			}
			_ = json.Unmarshal(req.Params, &p)
			if len(p.Prompt) > 0 {
				if out := os.Getenv("HIVE_FAKE_STDIN_FILE"); out != "" {
					_ = os.WriteFile(out, []byte(p.Prompt[0].Text), 0o600)
				}
			}

			if quotaErr {
				_ = enc.Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error": map[string]any{
						"code":    429,
						"message": "HTTP 429 Too Many Requests: quota exceeded",
					},
				})
				return
			}

			// Emit streaming session/update notifications.
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_thought_chunk",
						"content":       map[string]any{"type": "text", "text": "先分析 ACP 协议任务"},
					},
				},
			})

			if hang {
				time.Sleep(30 * time.Second)
				return
			}

			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "tool_call",
						"toolCallId":    "tc_1",
						"title":         "Bash",
						"rawInput":      map[string]any{"command": "go test"},
					},
				},
			})

			// Test server->client permission request does not deadlock client loop.
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      99,
				"method":  "session/request_permission",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"options": []map[string]any{
						{"optionId": "allow_once", "kind": "allow_once"},
					},
				},
			})
			if scanner.Scan() {
				// Consume client permission response.
				trace = append(trace, "perm_ack")
				recordTrace()
			}

			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "tool_call_update",
						"toolCallId":    "tc_1",
						"title":         "Bash",
						"status":        "completed",
						"rawOutput":     "all tests passed",
					},
				},
			})

			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "ACP 任务执行完毕"},
					},
				},
			})

			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"stopReason": "end_turn",
					"usage": map[string]any{
						"inputTokens":  2048,
						"outputTokens": 512,
					},
				},
			})
		}
	}
}
`

func buildFakeCLIBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "main.go")
	if err := os.WriteFile(srcPath, []byte(fakeCLISource), 0o600); err != nil {
		t.Fatalf("write fake cli source: %v", err)
	}
	binName := "fake-driver-cli"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(dir, binName)
	cmd := exec.Command("go", "build", "-o", binPath, srcPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build fake cli binary: %v\n%s", err, string(out))
	}
	return binPath
}

func TestDiscoverySupportsGeminiOpenCodeACPAndEnvOverrides(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HIVE_GEMINI_BIN", "/custom/bin/gemini-cli")
	t.Setenv("HIVE_OPENCODE_BIN", "/custom/bin/opencode-cli")
	t.Setenv("HIVE_ACP_BIN", "/custom/bin/my-acp-agent")

	detected := ScanInstalledAgentCLIsInDirs(nil, func(string) (string, error) {
		return "", errors.New("not found")
	}, home)

	byID := make(map[string]DetectedAgentCLI, len(detected))
	for _, d := range detected {
		byID[d.ID] = d
	}

	checks := []struct {
		id       string
		wantPath string
		wantBin  string
	}{
		{"gemini", "/custom/bin/gemini-cli", "gemini"},
		{"opencode", "/custom/bin/opencode-cli", "opencode"},
		{"acp", "/custom/bin/my-acp-agent", "acp-agent"},
	}
	for _, tc := range checks {
		got, ok := byID[tc.id]
		if !ok {
			t.Fatalf("expected %q in discovered CLIs", tc.id)
		}
		if !got.Supported || !got.Installed || got.Path != tc.wantPath || got.Binary != tc.wantBin {
			t.Fatalf("unexpected discovery entry for %s: %+v", tc.id, got)
		}
		if len(got.Models) == 0 {
			t.Fatalf("expected non-empty model presets for %s", tc.id)
		}
	}

	if got := ResolveDriverBinary("acp", "HIVE_ACP_BIN"); got != "/custom/bin/my-acp-agent" {
		t.Fatalf("ResolveDriverBinary env override mismatch: got %q", got)
	}
	t.Setenv("HIVE_ACP_BIN", "")
	if got := ResolveDriverBinary("acp", "HIVE_ACP_BIN"); got != "acp-agent" && !strings.HasSuffix(got, "acp-agent") {
		t.Fatalf("expected ResolveDriverBinary(acp) to default to acp-agent, got %q", got)
	}

	defaults := NewDefaultDrivers()
	for _, id := range []string{"agy", "codex", "claude", "gemini", "opencode", "acp"} {
		drv, ok := defaults[id]
		if !ok || drv == nil || drv.Name() != id {
			t.Fatalf("expected default driver %q, got %#v", id, drv)
		}
	}
}

func TestT14_GeminiAndOpenCodeDrivers(t *testing.T) {
	fakeBin := buildFakeCLIBinary(t)

	// Build a > 64 KiB prompt (128 KiB) with UTF-8 multibyte sentinels to verify stdin transport avoids ARG_MAX.
	const promptSize = 128 * 1024
	prefix := "PROMPT_START_多字节中文🚀\n"
	suffix := "\nPROMPT_END_SENTINEL_OK"
	largePrompt := prefix + strings.Repeat("A", promptSize-len(prefix)-len(suffix)) + suffix
	if len(largePrompt) != promptSize {
		t.Fatalf("unexpected large prompt length: %d", len(largePrompt))
	}

	t.Run("GeminiBuildArgsReadonlyAndMultiRepo", func(t *testing.T) {
		workDir := filepath.Join(t.TempDir(), "wt-api")
		repoRoot := filepath.Join(t.TempDir(), "main-repo")
		subRepo := filepath.Join(t.TempDir(), "sub-ios")

		d := &GeminiDriver{IncludeDirs: []string{subRepo, workDir}}
		args := d.BuildArgs(TurnRequest{
			RepoRoot: repoRoot,
			WorkDir:  workDir,
			Member: store.Member{
				Name:            "gem-dev",
				Driver:          "gemini",
				Model:           "gemini-2.5-pro",
				NativeSessionID: "gem-prev-7",
				WorkspaceMode:   "worktree",
			},
			Prompt: largePrompt,
		})
		joined := strings.Join(args, " ")
		for _, want := range []string{
			"-p ",
			"--output-format stream-json",
			"--yolo",
			"--model gemini-2.5-pro",
			"--resume gem-prev-7",
			"--include-directories " + filepath.Clean(subRepo),
			"--include-directories " + filepath.Clean(repoRoot),
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("expected %q in gemini args: %v", want, args)
			}
		}
		if strings.Contains(joined, "PROMPT_START_") {
			t.Fatalf("prompt must never be embedded in CLI args (ARG_MAX risk)")
		}

		roArgs := d.BuildArgs(TurnRequest{
			WorkDir: workDir,
			Member:  store.Member{Name: "gem-ro", Driver: "gemini", WorkspaceMode: "readonly"},
		})
		roJoined := strings.Join(roArgs, " ")
		if !strings.Contains(roJoined, "--approval-mode plan") || strings.Contains(roJoined, "--yolo") {
			t.Fatalf("expected --approval-mode plan without --yolo for readonly gemini, got: %v", roArgs)
		}
	})

	t.Run("GeminiStreamLargePromptViaStdin", func(t *testing.T) {
		tmp := t.TempDir()
		argsFile := filepath.Join(tmp, "args.txt")
		stdinFile := filepath.Join(tmp, "stdin.txt")
		envFile := filepath.Join(tmp, "env.txt")

		t.Setenv("HIVE_GEMINI_BIN", fakeBin)
		t.Setenv("HIVE_FAKE_MODE", "gemini")
		t.Setenv("HIVE_FAKE_ARGS_FILE", argsFile)
		t.Setenv("HIVE_FAKE_STDIN_FILE", stdinFile)
		t.Setenv("HIVE_FAKE_ENV_FILE", envFile)

		d := NewGeminiDriver()
		if d.Name() != "gemini" {
			t.Fatalf("Name() = %q, want gemini", d.Name())
		}

		var gotPID int
		var gotSID string
		var events []NormalizedEvent

		res, err := d.RunTurn(context.Background(), TurnRequest{
			SessionID: "hs_gem_1",
			WorkDir:   tmp,
			TurnID:    "trn_gem_1",
			Member: store.Member{
				Name:          "gem",
				Role:          "worker",
				Driver:        "gemini",
				Model:         "gemini-2.5-pro",
				WorkspaceMode: "worktree",
			},
			Prompt: largePrompt,
		}, TurnHooks{
			OnPID:             func(pid int) { gotPID = pid },
			OnNativeSessionID: func(id string) { gotSID = id },
			OnEvent:           func(ev NormalizedEvent) { events = append(events, ev) },
		})
		if err != nil {
			t.Fatalf("GeminiDriver.RunTurn failed: %v", err)
		}
		if gotPID <= 0 || gotSID != "gem-sess-42" || res.NativeSessionID != "gem-sess-42" {
			t.Fatalf("unexpected pid/sid: pid=%d sid=%q res=%+v", gotPID, gotSID, res)
		}
		if res.TokensIn != 1450 || res.TokensOut != 320 {
			t.Fatalf("unexpected usage: %+v", res)
		}
		wantKinds := []string{"thinking", "tool_call", "tool_result", "text"}
		if len(events) != len(wantKinds) {
			t.Fatalf("expected %d events %v, got %d: %+v", len(wantKinds), wantKinds, len(events), events)
		}
		for i, wk := range wantKinds {
			if events[i].Kind != wk {
				t.Fatalf("event[%d].Kind = %q, want %q (events=%+v)", i, events[i].Kind, wk, events)
			}
		}

		gotStdin, err := os.ReadFile(stdinFile)
		if err != nil {
			t.Fatalf("read captured stdin: %v", err)
		}
		if string(gotStdin) != largePrompt {
			t.Fatalf("stdin mismatch: got %d bytes, want %d bytes", len(gotStdin), len(largePrompt))
		}
		gotEnv, _ := os.ReadFile(envFile)
		if string(gotEnv) != "hs_gem_1|gem|trn_gem_1" {
			t.Fatalf("isolated env mismatch: got %q", string(gotEnv))
		}
	})

	t.Run("GeminiQuota429", func(t *testing.T) {
		t.Setenv("HIVE_FAKE_MODE", "gemini_quota")
		d := &GeminiDriver{BinPath: fakeBin}
		var events []NormalizedEvent
		res, err := d.RunTurn(context.Background(), TurnRequest{
			SessionID: "hs_gem_q",
			WorkDir:   t.TempDir(),
			Member:    store.Member{Name: "gem", Driver: "gemini"},
			Prompt:    "hello",
		}, TurnHooks{
			OnEvent: func(ev NormalizedEvent) { events = append(events, ev) },
		})
		if err == nil {
			t.Fatal("expected error on non-zero exit")
		}
		if !res.QuotaHalted || res.QuotaReason == "" || res.NativeSessionID != "gem-sess-429" {
			t.Fatalf("expected QuotaHalted=true and session_id captured, got %+v", res)
		}
		if len(events) == 0 || events[len(events)-1].Kind != "quota_halt" {
			t.Fatalf("expected quota_halt event, got %+v", events)
		}
	})

	t.Run("OpenCodeBuildArgsStreamLargePromptAndQuota", func(t *testing.T) {
		tmp := t.TempDir()
		argsFile := filepath.Join(tmp, "args.txt")
		stdinFile := filepath.Join(tmp, "stdin.txt")

		t.Setenv("HIVE_OPENCODE_BIN", fakeBin)
		t.Setenv("HIVE_FAKE_MODE", "opencode")
		t.Setenv("HIVE_FAKE_ARGS_FILE", argsFile)
		t.Setenv("HIVE_FAKE_STDIN_FILE", stdinFile)

		d := NewOpenCodeDriver()
		if d.Name() != "opencode" {
			t.Fatalf("Name() = %q, want opencode", d.Name())
		}

		var gotSID string
		var events []NormalizedEvent
		res, err := d.RunTurn(context.Background(), TurnRequest{
			SessionID: "hs_oc_1",
			WorkDir:   tmp,
			TurnID:    "trn_oc_1",
			Member: store.Member{
				Name:            "oc-dev",
				Role:            "worker",
				Driver:          "opencode",
				Model:           "anthropic/claude-sonnet-4-5",
				NativeSessionID: "ses_prev_1",
			},
			Prompt: largePrompt,
		}, TurnHooks{
			OnNativeSessionID: func(id string) { gotSID = id },
			OnEvent:           func(ev NormalizedEvent) { events = append(events, ev) },
		})
		if err != nil {
			t.Fatalf("OpenCodeDriver.RunTurn failed: %v", err)
		}
		if gotSID != "ses_oc_99" || res.NativeSessionID != "ses_oc_99" {
			t.Fatalf("unexpected sessionID: gotSID=%q res=%+v", gotSID, res)
		}
		if res.TokensIn != 980 || res.TokensOut != 260 {
			t.Fatalf("unexpected usage: %+v (want 980/260)", res)
		}

		wantKinds := []string{"thinking", "tool_call", "tool_result", "text"}
		if len(events) != len(wantKinds) {
			t.Fatalf("expected %d events %v, got %d: %+v", len(wantKinds), wantKinds, len(events), events)
		}
		for i, wk := range wantKinds {
			if events[i].Kind != wk {
				t.Fatalf("event[%d].Kind = %q, want %q", i, events[i].Kind, wk)
			}
		}

		rawArgs, _ := os.ReadFile(argsFile)
		argsJoined := strings.ReplaceAll(string(rawArgs), "\n", " ")
		for _, want := range []string{"run", "--format json", "--model anthropic/claude-sonnet-4-5", "--session ses_prev_1"} {
			if !strings.Contains(argsJoined, want) {
				t.Fatalf("expected %q in opencode args: %q", want, argsJoined)
			}
		}
		gotStdin, _ := os.ReadFile(stdinFile)
		if string(gotStdin) != largePrompt {
			t.Fatalf("opencode stdin mismatch: got %d bytes, want %d bytes", len(gotStdin), len(largePrompt))
		}

		// Quota 429 test
		t.Setenv("HIVE_FAKE_MODE", "opencode_quota")
		var qEvents []NormalizedEvent
		qRes, qErr := d.RunTurn(context.Background(), TurnRequest{
			SessionID: "hs_oc_q",
			WorkDir:   tmp,
			Member:    store.Member{Name: "oc-dev", Driver: "opencode"},
			Prompt:    "check quota",
		}, TurnHooks{
			OnEvent: func(ev NormalizedEvent) { qEvents = append(qEvents, ev) },
		})
		if qErr == nil {
			t.Fatal("expected error on opencode quota exit")
		}
		if !qRes.QuotaHalted || qRes.QuotaReason == "" {
			t.Fatalf("expected QuotaHalted=true on opencode 429, got %+v", qRes)
		}
		if len(qEvents) == 0 || qEvents[len(qEvents)-1].Kind != "quota_halt" {
			t.Fatalf("expected quota_halt event on opencode 429, got %+v", qEvents)
		}
	})
}

func TestT15_ACPDriverProtocolStateMachineAndCancellation(t *testing.T) {
	fakeBin := buildFakeCLIBinary(t)

	t.Run("InitializeSessionNewStreamUpdatesAndUsage", func(t *testing.T) {
		tmp := t.TempDir()
		traceFile := filepath.Join(tmp, "acp_trace.json")
		promptFile := filepath.Join(tmp, "acp_prompt.txt")

		t.Setenv("HIVE_ACP_BIN", fakeBin)
		t.Setenv("HIVE_FAKE_MODE", "acp")
		t.Setenv("HIVE_FAKE_ACP_TRACE", traceFile)
		t.Setenv("HIVE_FAKE_STDIN_FILE", promptFile)

		d := NewACPDriver()
		if d.Name() != "acp" {
			t.Fatalf("Name() = %q, want acp", d.Name())
		}

		var gotPID int
		var gotSID string
		var events []NormalizedEvent

		res, err := d.RunTurn(context.Background(), TurnRequest{
			SessionID: "hs_acp_1",
			WorkDir:   tmp,
			TurnID:    "trn_acp_1",
			Member: store.Member{
				Name:          "acp-worker",
				Role:          "worker",
				Driver:        "acp",
				WorkspaceMode: "worktree",
			},
			Prompt: "请使用 ACP 执行任务",
		}, TurnHooks{
			OnPID:             func(pid int) { gotPID = pid },
			OnNativeSessionID: func(id string) { gotSID = id },
			OnEvent:           func(ev NormalizedEvent) { events = append(events, ev) },
		})
		if err != nil {
			t.Fatalf("ACPDriver.RunTurn failed: %v", err)
		}
		if gotPID <= 0 || gotSID != "acp-sess-101" || res.NativeSessionID != "acp-sess-101" {
			t.Fatalf("unexpected pid/sid: pid=%d sid=%q res=%+v", gotPID, gotSID, res)
		}
		if res.TokensIn != 2048 || res.TokensOut != 512 {
			t.Fatalf("unexpected ACP usage: %+v", res)
		}

		wantKinds := []string{"thinking", "tool_call", "tool_result", "text"}
		if len(events) != len(wantKinds) {
			t.Fatalf("expected %d events %v, got %d: %+v", len(wantKinds), wantKinds, len(events), events)
		}
		for i, wk := range wantKinds {
			if events[i].Kind != wk {
				t.Fatalf("event[%d].Kind = %q, want %q (events=%+v)", i, events[i].Kind, wk, events)
			}
		}

		var trace []string
		rawTrace, err := os.ReadFile(traceFile)
		if err != nil {
			t.Fatalf("read trace: %v", err)
		}
		if err := json.Unmarshal(rawTrace, &trace); err != nil {
			t.Fatalf("unmarshal trace: %v", err)
		}
		wantOrder := []string{"initialize", "session/new", "session/prompt", "perm_ack"}
		if len(trace) != len(wantOrder) {
			t.Fatalf("unexpected ACP call sequence: got %v, want %v", trace, wantOrder)
		}
		for i, w := range wantOrder {
			if trace[i] != w {
				t.Fatalf("trace[%d] = %q, want %q (all=%v)", i, trace[i], w, trace)
			}
		}

		gotPrompt, _ := os.ReadFile(promptFile)
		if string(gotPrompt) != "请使用 ACP 执行任务" {
			t.Fatalf("prompt mismatch: got %q", string(gotPrompt))
		}
	})

	t.Run("SecondTurnUsesSessionLoad", func(t *testing.T) {
		tmp := t.TempDir()
		traceFile := filepath.Join(tmp, "acp_load_trace.json")

		t.Setenv("HIVE_FAKE_MODE", "acp")
		t.Setenv("HIVE_FAKE_ACP_TRACE", traceFile)

		d := &ACPDriver{BinPath: fakeBin}
		res, err := d.RunTurn(context.Background(), TurnRequest{
			SessionID: "hs_acp_2",
			WorkDir:   tmp,
			TurnID:    "trn_acp_2",
			Member: store.Member{
				Name:            "acp-worker",
				Driver:          "acp",
				NativeSessionID: "acp-sess-101",
			},
			Prompt: "继续第二轮任务",
		}, TurnHooks{})
		if err != nil {
			t.Fatalf("ACPDriver second turn failed: %v", err)
		}
		if res.NativeSessionID != "acp-sess-101" {
			t.Fatalf("expected preserved native session id acp-sess-101, got %q", res.NativeSessionID)
		}
		var trace []string
		rawTrace, _ := os.ReadFile(traceFile)
		_ = json.Unmarshal(rawTrace, &trace)
		wantOrder := []string{"initialize", "session/load", "loaded:acp-sess-101", "session/prompt", "perm_ack"}
		if len(trace) != len(wantOrder) {
			t.Fatalf("unexpected second-turn ACP sequence: got %v, want %v", trace, wantOrder)
		}
		for i, w := range wantOrder {
			if trace[i] != w {
				t.Fatalf("trace[%d] = %q, want %q (all=%v)", i, trace[i], w, trace)
			}
		}
	})

	t.Run("JSONRPCError429QuotaDetection", func(t *testing.T) {
		t.Setenv("HIVE_FAKE_MODE", "acp_quota")
		d := &ACPDriver{BinPath: fakeBin}
		var events []NormalizedEvent
		res, err := d.RunTurn(context.Background(), TurnRequest{
			SessionID: "hs_acp_q",
			WorkDir:   t.TempDir(),
			Member:    store.Member{Name: "acp-worker", Driver: "acp"},
			Prompt:    "quota check",
		}, TurnHooks{
			OnEvent: func(ev NormalizedEvent) { events = append(events, ev) },
		})
		if err == nil {
			t.Fatal("expected error on ACP 429 RPC error")
		}
		if !res.QuotaHalted || res.QuotaReason == "" {
			t.Fatalf("expected QuotaHalted=true, got %+v", res)
		}
		if len(events) == 0 || events[len(events)-1].Kind != "quota_halt" {
			t.Fatalf("expected quota_halt event, got %+v", events)
		}
	})

	t.Run("ContextCancelTerminatesProcessTree", func(t *testing.T) {
		t.Setenv("HIVE_FAKE_MODE", "acp_hang")
		d := &ACPDriver{BinPath: fakeBin}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var pid int
		firstEventCh := make(chan NormalizedEvent, 1)
		errCh := make(chan error, 1)
		go func() {
			_, err := d.RunTurn(ctx, TurnRequest{
				SessionID: "hs_acp_cancel",
				WorkDir:   t.TempDir(),
				Member:    store.Member{Name: "acp-worker", Driver: "acp"},
				Prompt:    "long task",
			}, TurnHooks{
				OnPID: func(p int) { pid = p },
				OnEvent: func(ev NormalizedEvent) {
					select {
					case firstEventCh <- ev:
					default:
					}
				},
			})
			errCh <- err
		}()

		select {
		case ev := <-firstEventCh:
			if ev.Kind != "thinking" {
				t.Fatalf("expected initial thinking event before cancel, got %+v", ev)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for initial streamed ACP event")
		}

		cancel()

		select {
		case err := <-errCh:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("ACPDriver.RunTurn did not exit promptly after context cancel")
		}

		if pid > 0 {
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) && sysproc.IsPIDAlive(pid) {
				time.Sleep(30 * time.Millisecond)
			}
			if sysproc.IsPIDAlive(pid) {
				t.Fatalf("expected ACP subprocess pid %d to be terminated after ctx cancel", pid)
			}
		}
	})
}
