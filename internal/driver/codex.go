package driver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/wanyakun/hive/internal/sysproc"
)

// CodexDriver runs headless turns using the official OpenAI Codex CLI (`codex exec --json`).
type CodexDriver struct {
	BinPath string
}

func NewCodexDriver() *CodexDriver {
	return &CodexDriver{}
}

func (d *CodexDriver) Name() string {
	return "codex"
}

func (d *CodexDriver) resolveBin() string {
	if strings.TrimSpace(d.BinPath) != "" {
		return d.BinPath
	}
	if envBin := strings.TrimSpace(os.Getenv("HIVE_CODEX_BIN")); envBin != "" {
		return envBin
	}
	return "codex"
}

// BuildArgs constructs the exact verified `codex exec` / `codex exec resume` flags.
func (d *CodexDriver) BuildArgs(req TurnRequest) []string {
	nativeID := strings.TrimSpace(req.Member.NativeSessionID)
	model := strings.TrimSpace(req.Member.Model)

	if nativeID != "" {
		args := []string{"exec", "resume", "--json"}
		if model != "" {
			args = append(args, "-m", model)
		}
		args = append(args, nativeID, "-")
		return args
	}

	sandbox := "workspace-write"
	if req.Member.WorkspaceMode == "readonly" {
		sandbox = "read-only"
	}
	args := []string{"exec", "--json"}
	if req.WorkDir != "" {
		args = append(args, "-C", req.WorkDir)
	}
	args = append(args, "-s", sandbox)
	wdNorm := strings.TrimRight(strings.TrimSpace(req.WorkDir), "/")
	seenDirs := map[string]bool{}
	for _, d := range req.ExtraDirs {
		dt := strings.TrimRight(strings.TrimSpace(d), "/")
		if dt == "" || dt == wdNorm || seenDirs[dt] {
			continue
		}
		seenDirs[dt] = true
		args = append(args, "--add-dir", dt)
	}
	if model != "" {
		args = append(args, "-m", model)
	}
	args = append(args, "-")
	return args
}

func (d *CodexDriver) RunTurn(ctx context.Context, req TurnRequest, hooks TurnHooks) (*TurnResult, error) {
	bin := d.resolveBin()
	args := d.BuildArgs(req)

	cmd := exec.CommandContext(ctx, bin, args...)
	sysproc.SetHeadlessTurnProcessGroup(cmd)
	if req.WorkDir != "" {
		cmd.Dir = req.WorkDir
	}
	cmd.Env = buildIsolatedEnv(req)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("codex stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("codex stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start codex (%s): %w", bin, err)
	}
	if hooks.OnPID != nil && cmd.Process != nil {
		hooks.OnPID(cmd.Process.Pid)
	}

	go func() {
		_, _ = io.WriteString(stdin, req.Prompt)
		_ = stdin.Close()
	}()

	res := &TurnResult{NativeSessionID: req.Member.NativeSessionID}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		d.handleLine(line, res, hooks)
	}
	scanErr := scanner.Err()
	waitErr := cmd.Wait()

	stderrText := strings.TrimSpace(stderrBuf.String())
	if stderrText != "" {
		if isQuota, reason := DetectQuotaError(stderrText); isQuota && !res.QuotaHalted {
			res.QuotaHalted = true
			res.QuotaReason = reason
			if hooks.OnEvent != nil {
				hooks.OnEvent(NormalizedEvent{
					Kind:    "quota_halt",
					Summary: "⚠ 触发配额限制: " + reason,
					Detail:  stderrText,
				})
			}
		} else if waitErr != nil && hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "error",
				Summary: truncateSummary(stderrText, 120),
				Detail:  stderrText,
			})
		}
	}

	if scanErr != nil && waitErr == nil {
		return res, scanErr
	}
	if waitErr != nil {
		if stderrText != "" {
			return res, fmt.Errorf("%w: %s", waitErr, truncateSummary(stderrText, 240))
		}
		return res, waitErr
	}
	return res, nil
}

func (d *CodexDriver) handleLine(line string, res *TurnResult, hooks TurnHooks) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		if isQuota, reason := DetectQuotaError(line); isQuota && !res.QuotaHalted {
			res.QuotaHalted = true
			res.QuotaReason = reason
			if hooks.OnEvent != nil {
				hooks.OnEvent(NormalizedEvent{Kind: "quota_halt", Summary: reason, Detail: line})
			}
			return
		}
		if hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{Kind: "text", Summary: truncateSummary(line, 120), Detail: line})
		}
		return
	}

	// Capture thread_id from thread.started or any frame carrying thread_id.
	if tid := strField(raw, "thread_id", "session_id"); tid != "" && tid != res.NativeSessionID {
		res.NativeSessionID = tid
		if hooks.OnNativeSessionID != nil {
			hooks.OnNativeSessionID(tid)
		}
	}

	evType := strings.ToLower(strField(raw, "type"))
	switch evType {
	case "thread.started":
		return
	case "turn.completed":
		extractUsage(raw, res)
		return
	case "turn.failed", "error":
		msg := extractTextPayload(raw)
		if msg == "" {
			msg = line
		}
		if isQuota, reason := DetectQuotaError(msg); isQuota {
			res.QuotaHalted = true
			res.QuotaReason = reason
			if hooks.OnEvent != nil {
				hooks.OnEvent(NormalizedEvent{Kind: "quota_halt", Summary: "⚠ 配额耗尽: " + reason, Detail: msg})
			}
			return
		}
		if hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{Kind: "error", Summary: "✗ " + truncateSummary(msg, 100), Detail: msg})
		}
		return
	case "item.started", "item.updated", "item.completed":
		item, ok := raw["item"].(map[string]any)
		if !ok {
			return
		}
		d.handleItem(evType, item, hooks)
	default:
		txt := extractTextPayload(raw)
		if txt != "" && hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{Kind: "text", Summary: truncateSummary(txt, 120), Detail: txt})
		}
	}
}

func (d *CodexDriver) handleItem(evType string, item map[string]any, hooks TurnHooks) {
	if hooks.OnEvent == nil {
		return
	}
	itemType := strings.ToLower(strField(item, "type"))
	switch itemType {
	case "reasoning":
		txt := strField(item, "text", "summary")
		if txt != "" {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "thinking",
				Summary: "💭 " + truncateSummary(txt, 100),
				Detail:  txt,
			})
		}
	case "agent_message", "message":
		txt := strField(item, "text", "content")
		if txt != "" && evType == "item.completed" {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "text",
				Summary: truncateSummary(txt, 120),
				Detail:  txt,
			})
		}
	case "command_execution":
		cmdStr := strField(item, "command")
		outStr := strField(item, "aggregated_output", "output")
		if evType == "item.started" {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "tool_call",
				Summary: "🔧 Bash: " + truncateSummary(cmdStr, 90),
				Detail:  cmdStr,
			})
		} else if evType == "item.completed" {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "tool_result",
				Summary: "✓ Bash: " + truncateSummary(cmdStr, 70),
				Detail:  outStr,
			})
		}
	case "mcp_tool_call":
		toolName := strField(item, "tool", "name")
		serverName := strField(item, "server")
		label := toolName
		if serverName != "" {
			label = serverName + "." + toolName
		}
		if evType == "item.started" {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "tool_call",
				Summary: "🔧 MCP: " + label,
				Detail:  extractToolInput(item),
			})
		} else if evType == "item.completed" {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "tool_result",
				Summary: "✓ MCP: " + label,
				Detail:  extractTextPayload(item),
			})
		}
	case "file_change":
		if evType == "item.completed" {
			b, _ := json.Marshal(item["changes"])
			hooks.OnEvent(NormalizedEvent{
				Kind:    "tool_result",
				Summary: "✓ Edit: " + truncateSummary(string(b), 80),
				Detail:  string(b),
			})
		}
	}
}
