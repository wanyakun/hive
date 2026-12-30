package driver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/wanyakun/hive/internal/sysproc"
)

// MaxAgyInlinePromptBytes caps the prompt passed inline via `--print=<prompt>`
// so execve never trips macOS/Linux ARG_MAX (`argument list too long`).
const MaxAgyInlinePromptBytes = 48 * 1024

// AgyDriver runs headless turns using the official Antigravity CLI (`agy`).
type AgyDriver struct {
	BinPath string
}

func NewAgyDriver() *AgyDriver {
	return &AgyDriver{}
}

func (d *AgyDriver) Name() string {
	return "agy"
}

func (d *AgyDriver) resolveBin() string {
	if strings.TrimSpace(d.BinPath) != "" {
		return d.BinPath
	}
	if envBin := strings.TrimSpace(os.Getenv("HIVE_AGY_BIN")); envBin != "" {
		return envBin
	}
	return "agy"
}

// BuildArgs builds the exact verified headless invocation flags for `agy`.
// Note: `--print` in `agy` is a string flag requiring its prompt value via `--print=<prompt>`
// (never placed before boolean flags like `--no-server`, otherwise `--no-server` is consumed as the prompt!).
func (d *AgyDriver) BuildArgs(req TurnRequest) []string {
	args := []string{
		"--no-server",
		"--output-format", "stream-json",
		"--mode", "auto",
	}
	if req.Member.WorkspaceMode == "readonly" {
		args = append(args, "--sandbox")
	} else {
		args = append(args, "--dangerously-skip-permissions")
	}
	if strings.TrimSpace(req.Member.NativeSessionID) != "" {
		args = append(args, "--resume", strings.TrimSpace(req.Member.NativeSessionID))
	}
	if strings.TrimSpace(req.Member.Model) != "" {
		args = append(args, "--model", strings.TrimSpace(req.Member.Model))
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
	prompt := req.Prompt
	if strings.TrimSpace(prompt) == "" {
		prompt = " "
	}
	args = append(args, "--print="+prompt)
	return args
}

func (d *AgyDriver) RunTurn(ctx context.Context, req TurnRequest, hooks TurnHooks) (*TurnResult, error) {
	bin := d.resolveBin()

	effectiveReq := req
	if len(req.Prompt) > MaxAgyInlinePromptBytes {
		tmpFile, err := os.CreateTemp(os.TempDir(), "hive-agy-prompt-*.md")
		if err != nil {
			return nil, fmt.Errorf("create temp agy prompt file: %w", err)
		}
		tmpPath := tmpFile.Name()
		if err := os.Chmod(tmpPath, 0o600); err != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
			return nil, fmt.Errorf("chmod temp agy prompt file: %w", err)
		}
		if _, err := tmpFile.WriteString(req.Prompt); err != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
			return nil, fmt.Errorf("write temp agy prompt file: %w", err)
		}
		if err := tmpFile.Close(); err != nil {
			_ = os.Remove(tmpPath)
			return nil, fmt.Errorf("close temp agy prompt file: %w", err)
		}
		defer func() { _ = os.Remove(tmpPath) }()

		effectiveReq.Prompt = fmt.Sprintf(
			"本轮完整任务指令因内容较长（%d 字节），已安全落盘至临时文件 `%s`。请立即读取该绝对路径文件中的全部任务指令并严格按要求执行，完成后通过 `hive_post` 向团队汇报。",
			len(req.Prompt), tmpPath,
		)
	}

	args := d.BuildArgs(effectiveReq)

	cmd := exec.CommandContext(ctx, bin, args...)
	sysproc.SetHeadlessTurnProcessGroup(cmd)
	if req.WorkDir != "" {
		cmd.Dir = req.WorkDir
	}
	cmd.Env = buildIsolatedEnv(req)
	cmd.Stdin = nil

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("agy stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start agy (%s): %w", bin, err)
	}
	if hooks.OnPID != nil && cmd.Process != nil {
		hooks.OnPID(cmd.Process.Pid)
	}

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
					Summary: "触发配额限制（429 / Quota Exhausted）",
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

func (d *AgyDriver) handleLine(line string, res *TurnResult, hooks TurnHooks) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		// Graceful fallback for plain text lines.
		if isQuota, reason := DetectQuotaError(line); isQuota && !res.QuotaHalted {
			res.QuotaHalted = true
			res.QuotaReason = reason
			if hooks.OnEvent != nil {
				hooks.OnEvent(NormalizedEvent{Kind: "quota_halt", Summary: reason, Detail: line})
			}
			return
		}
		if hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "text",
				Summary: truncateSummary(line, 120),
				Detail:  line,
			})
		}
		return
	}

	// Capture conversation/session ID from top-level or nested payload.
	if cid := extractAgySessionID(raw); cid != "" && cid != res.NativeSessionID {
		res.NativeSessionID = cid
		if hooks.OnNativeSessionID != nil {
			hooks.OnNativeSessionID(cid)
		}
	}

	// Extract token usage when present.
	extractUsage(raw, res)

	evType := strings.ToLower(strField(raw, "type", "event", "kind"))
	switch evType {
	case "thinking", "thought", "reasoning":
		txt := extractTextPayload(raw)
		if txt != "" && hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "thinking",
				Summary: "💭 " + truncateSummary(txt, 100),
				Detail:  txt,
			})
		}
	case "tool_use", "tool_call":
		toolName := strField(raw, "name", "tool", "tool_name")
		if toolName == "" {
			if m, ok := raw["tool_call"].(map[string]any); ok {
				toolName = strField(m, "name", "tool")
			}
		}
		if toolName == "" {
			toolName = "tool"
		}
		detail := extractToolInput(raw)
		summary := fmt.Sprintf("🔧 %s", toolName)
		if detail != "" {
			summary = fmt.Sprintf("🔧 %s: %s", toolName, truncateSummary(detail, 80))
		}
		if hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "tool_call",
				Summary: summary,
				Detail:  detail,
			})
		}
	case "tool_result":
		toolName := strField(raw, "name", "tool", "tool_name")
		out := extractTextPayload(raw)
		summary := "✓ tool_result"
		if toolName != "" {
			summary = fmt.Sprintf("✓ %s", toolName)
		}
		if out != "" {
			summary += ": " + truncateSummary(out, 80)
		}
		if hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "tool_result",
				Summary: summary,
				Detail:  out,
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
				hooks.OnEvent(NormalizedEvent{
					Kind:    "quota_halt",
					Summary: "⚠ 配额耗尽: " + reason,
					Detail:  msg,
				})
			}
			return
		}
		if hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "error",
				Summary: "✗ " + truncateSummary(msg, 100),
				Detail:  msg,
			})
		}
	case "result":
		if isErr, ok := raw["is_error"].(bool); ok && isErr {
			msg := extractTextPayload(raw)
			if isQuota, reason := DetectQuotaError(msg); isQuota {
				res.QuotaHalted = true
				res.QuotaReason = reason
				if hooks.OnEvent != nil {
					hooks.OnEvent(NormalizedEvent{Kind: "quota_halt", Summary: reason, Detail: msg})
				}
				return
			}
		}
		txt := extractTextPayload(raw)
		if txt != "" && hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:      "text",
				Summary:   truncateSummary(txt, 120),
				Detail:    txt,
				TokensIn:  res.TokensIn,
				TokensOut: res.TokensOut,
			})
		}
	default:
		// Handle assistant/message/content_block_delta or generic text frames.
		txt := extractTextPayload(raw)
		if txt != "" {
			if isQuota, reason := DetectQuotaError(txt); isQuota && strings.Contains(evType, "err") {
				res.QuotaHalted = true
				res.QuotaReason = reason
				if hooks.OnEvent != nil {
					hooks.OnEvent(NormalizedEvent{Kind: "quota_halt", Summary: reason, Detail: txt})
				}
				return
			}
			if hooks.OnEvent != nil {
				hooks.OnEvent(NormalizedEvent{
					Kind:    "text",
					Summary: truncateSummary(txt, 120),
					Detail:  txt,
				})
			}
		}
	}
}

func extractAgySessionID(raw map[string]any) string {
	if s := strField(raw, "conversation_id", "conversationId", "session_id", "sessionId"); s != "" {
		return s
	}
	for _, nestedKey := range []string{"metadata", "session", "data"} {
		if m, ok := raw[nestedKey].(map[string]any); ok {
			if s := strField(m, "conversation_id", "conversationId", "session_id", "id"); s != "" {
				return s
			}
		}
	}
	return ""
}

func extractUsage(raw map[string]any, res *TurnResult) {
	u, ok := raw["usage"].(map[string]any)
	if !ok {
		return
	}
	if in := intField(u, "input_tokens", "prompt_tokens"); in > 0 {
		res.TokensIn = in
	}
	if out := intField(u, "output_tokens", "completion_tokens"); out > 0 {
		res.TokensOut = out
	}
}

func extractTextPayload(raw map[string]any) string {
	if s := strField(raw, "text", "content", "delta", "message", "error", "output", "result", "thinking", "thought"); s != "" {
		return s
	}
	if msg, ok := raw["message"].(map[string]any); ok {
		if s := strField(msg, "text", "content"); s != "" {
			return s
		}
		if parts, ok := msg["content"].([]any); ok {
			var sb strings.Builder
			for _, p := range parts {
				if pm, ok := p.(map[string]any); ok {
					if t := strField(pm, "text", "thinking"); t != "" {
						if sb.Len() > 0 {
							sb.WriteString("\n")
						}
						sb.WriteString(t)
					}
				}
			}
			if sb.Len() > 0 {
				return sb.String()
			}
		}
	}
	if errObj, ok := raw["error"].(map[string]any); ok {
		if s := strField(errObj, "message", "detail", "error"); s != "" {
			return s
		}
	}
	if deltaObj, ok := raw["delta"].(map[string]any); ok {
		if s := strField(deltaObj, "text", "thinking"); s != "" {
			return s
		}
	}
	return ""
}

func extractToolInput(raw map[string]any) string {
	for _, k := range []string{"input", "arguments", "args", "command"} {
		if v, ok := raw[k]; ok {
			switch tv := v.(type) {
			case string:
				return tv
			default:
				b, err := json.Marshal(tv)
				if err == nil {
					return string(b)
				}
			}
		}
	}
	return ""
}
