package driver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/wanyakun/hive/internal/sysproc"
)

// ClaudeDriver runs headless turns using Anthropic Claude Code CLI (`claude -p --output-format stream-json --verbose`).
type ClaudeDriver struct {
	BinPath string
}

func NewClaudeDriver() *ClaudeDriver {
	return &ClaudeDriver{}
}

func (d *ClaudeDriver) Name() string {
	return "claude"
}

func (d *ClaudeDriver) resolveBin() string {
	if strings.TrimSpace(d.BinPath) != "" {
		return d.BinPath
	}
	return ResolveDriverBinary("claude", "HIVE_CLAUDE_BIN")
}

// BuildArgs builds the verified headless invocation flags for `claude`.
// Prompt content is fed via stdin so large prompts never hit OS ARG_MAX limits.
func (d *ClaudeDriver) BuildArgs(req TurnRequest) []string {
	args := []string{
		"-p",
		"--output-format", "stream-json",
		"--verbose",
	}
	if req.Member.WorkspaceMode == "readonly" {
		args = append(args, "--permission-mode", "plan")
	} else {
		args = append(args, "--dangerously-skip-permissions")
	}
	if nativeID := strings.TrimSpace(req.Member.NativeSessionID); nativeID != "" {
		args = append(args, "--resume", nativeID)
	}
	if model := strings.TrimSpace(req.Member.Model); model != "" {
		args = append(args, "--model", model)
	}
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
	return args
}

func (d *ClaudeDriver) RunTurn(ctx context.Context, req TurnRequest, hooks TurnHooks) (*TurnResult, error) {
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
		return nil, fmt.Errorf("claude stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("claude stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start claude (%s): %w", bin, err)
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

func (d *ClaudeDriver) handleLine(line string, res *TurnResult, hooks TurnHooks) {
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

	if sid := strField(raw, "session_id", "sessionId"); sid != "" && sid != res.NativeSessionID {
		res.NativeSessionID = sid
		if hooks.OnNativeSessionID != nil {
			hooks.OnNativeSessionID(sid)
		}
	}
	extractUsage(raw, res)

	evType := strings.ToLower(strField(raw, "type"))
	switch evType {
	case "system":
		return
	case "assistant":
		msg, ok := raw["message"].(map[string]any)
		if !ok {
			return
		}
		extractUsage(msg, res)
		parts, ok := msg["content"].([]any)
		if !ok {
			if txt := strField(msg, "content", "text"); txt != "" && hooks.OnEvent != nil {
				hooks.OnEvent(NormalizedEvent{Kind: "text", Summary: truncateSummary(txt, 120), Detail: txt})
			}
			return
		}
		for _, p := range parts {
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			switch strings.ToLower(strField(pm, "type")) {
			case "thinking":
				if txt := strField(pm, "thinking", "text"); txt != "" && hooks.OnEvent != nil {
					hooks.OnEvent(NormalizedEvent{Kind: "thinking", Summary: "💭 " + truncateSummary(txt, 100), Detail: txt})
				}
			case "tool_use":
				name := strField(pm, "name")
				if name == "" {
					name = "tool"
				}
				detail := extractToolInput(pm)
				summary := "🔧 " + name
				if detail != "" {
					summary += ": " + truncateSummary(detail, 80)
				}
				if hooks.OnEvent != nil {
					hooks.OnEvent(NormalizedEvent{Kind: "tool_call", Summary: summary, Detail: detail})
				}
			case "text":
				if txt := strField(pm, "text"); txt != "" && hooks.OnEvent != nil {
					hooks.OnEvent(NormalizedEvent{Kind: "text", Summary: truncateSummary(txt, 120), Detail: txt})
				}
			}
		}
	case "user":
		msg, ok := raw["message"].(map[string]any)
		if !ok {
			return
		}
		parts, ok := msg["content"].([]any)
		if !ok {
			return
		}
		for _, p := range parts {
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			if strings.ToLower(strField(pm, "type")) == "tool_result" {
				out := extractTextPayload(pm)
				summary := "✓ tool_result"
				if out != "" {
					summary += ": " + truncateSummary(out, 80)
				}
				if hooks.OnEvent != nil {
					hooks.OnEvent(NormalizedEvent{Kind: "tool_result", Summary: summary, Detail: out})
				}
			}
		}
	case "result":
		if isErr, ok := raw["is_error"].(bool); ok && isErr {
			msg := extractTextPayload(raw)
			if isQuota, reason := DetectQuotaError(msg); isQuota {
				res.QuotaHalted = true
				res.QuotaReason = reason
				if hooks.OnEvent != nil {
					hooks.OnEvent(NormalizedEvent{Kind: "quota_halt", Summary: "⚠ 配额耗尽: " + reason, Detail: msg})
				}
				return
			}
			if hooks.OnEvent != nil && msg != "" {
				hooks.OnEvent(NormalizedEvent{Kind: "error", Summary: "✗ " + truncateSummary(msg, 100), Detail: msg})
			}
			return
		}
		if txt := extractTextPayload(raw); txt != "" && hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:      "text",
				Summary:   truncateSummary(txt, 120),
				Detail:    txt,
				TokensIn:  res.TokensIn,
				TokensOut: res.TokensOut,
			})
		}
	case "error":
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
	}
}
