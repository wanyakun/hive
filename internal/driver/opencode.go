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

// OpenCodeDriver runs headless turns using the OpenCode CLI (`opencode run --format json`),
// feeding prompt content over stdin so oversized prompts never hit OS ARG_MAX limits.
type OpenCodeDriver struct {
	BinPath string
}

func NewOpenCodeDriver() *OpenCodeDriver {
	return &OpenCodeDriver{}
}

func (d *OpenCodeDriver) Name() string {
	return "opencode"
}

func (d *OpenCodeDriver) resolveBin() string {
	if strings.TrimSpace(d.BinPath) != "" {
		return strings.TrimSpace(d.BinPath)
	}
	return ResolveDriverBinary("opencode", "HIVE_OPENCODE_BIN")
}

// BuildArgs builds the headless invocation flags for `opencode`.
// Prompt content is piped via stdin so large prompts never exceed ARG_MAX.
func (d *OpenCodeDriver) BuildArgs(req TurnRequest) []string {
	args := []string{
		"run",
		"--format", "json",
	}
	if model := strings.TrimSpace(req.Member.Model); model != "" {
		args = append(args, "--model", model)
	}
	if nativeID := strings.TrimSpace(req.Member.NativeSessionID); nativeID != "" {
		args = append(args, "--session", nativeID)
	}
	return args
}

func (d *OpenCodeDriver) RunTurn(ctx context.Context, req TurnRequest, hooks TurnHooks) (*TurnResult, error) {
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
		return nil, fmt.Errorf("opencode stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("opencode stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start opencode (%s): %w", bin, err)
	}
	if hooks.OnPID != nil && cmd.Process != nil {
		hooks.OnPID(cmd.Process.Pid)
	}

	stdinDone := make(chan struct{})
	go func() {
		defer close(stdinDone)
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
	<-stdinDone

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

func (d *OpenCodeDriver) handleLine(line string, res *TurnResult, hooks TurnHooks) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		if isQuota, reason := DetectQuotaError(line); isQuota && !res.QuotaHalted {
			res.QuotaHalted = true
			res.QuotaReason = reason
			if hooks.OnEvent != nil {
				hooks.OnEvent(NormalizedEvent{Kind: "quota_halt", Summary: "⚠ 配额耗尽: " + reason, Detail: line})
			}
			return
		}
		if hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{Kind: "text", Summary: truncateSummary(line, 120), Detail: line})
		}
		return
	}

	part, _ := raw["part"].(map[string]any)

	if sid := extractOpenCodeSessionID(raw, part); sid != "" && sid != res.NativeSessionID {
		res.NativeSessionID = sid
		if hooks.OnNativeSessionID != nil {
			hooks.OnNativeSessionID(sid)
		}
	}

	evType := strings.ToLower(strField(raw, "type", "event"))
	switch evType {
	case "step_start", "step-start", "session.created", "init":
		return
	case "step_finish", "step-finish":
		extractOpenCodeUsage(raw, part, res, true)
		return
	case "reasoning", "thinking", "thought":
		txt := extractOpenCodeText(raw, part)
		if txt != "" && hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "thinking",
				Summary: "💭 " + truncateSummary(txt, 100),
				Detail:  txt,
			})
		}
	case "text", "message":
		txt := extractOpenCodeText(raw, part)
		if txt != "" && hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "text",
				Summary: truncateSummary(txt, 120),
				Detail:  txt,
			})
		}
	case "tool_use", "tool_call", "tool":
		d.handleToolUse(raw, part, hooks)
	case "tool_result":
		toolName := strField(raw, "tool", "name", "tool_name")
		if toolName == "" && part != nil {
			toolName = strField(part, "tool", "name")
		}
		out := extractOpenCodeToolOutput(raw, part)
		summary := "✓ tool_result"
		if toolName != "" {
			summary = "✓ " + toolName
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
	case "result":
		extractOpenCodeUsage(raw, part, res, false)
		if isErr, ok := raw["is_error"].(bool); ok && isErr {
			d.handleErrorPayload(raw, line, res, hooks)
			return
		}
		if txt := extractOpenCodeText(raw, part); txt != "" && hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:      "text",
				Summary:   truncateSummary(txt, 120),
				Detail:    txt,
				TokensIn:  res.TokensIn,
				TokensOut: res.TokensOut,
			})
		}
	case "error":
		d.handleErrorPayload(raw, line, res, hooks)
	default:
		extractOpenCodeUsage(raw, part, res, false)
		if txt := extractOpenCodeText(raw, part); txt != "" && hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "text",
				Summary: truncateSummary(txt, 120),
				Detail:  txt,
			})
		}
	}
}

func (d *OpenCodeDriver) handleToolUse(raw, part map[string]any, hooks TurnHooks) {
	if hooks.OnEvent == nil {
		return
	}
	toolName := ""
	if part != nil {
		toolName = strField(part, "tool", "name", "tool_name")
	}
	if toolName == "" {
		toolName = strField(raw, "tool", "name", "tool_name")
	}
	if toolName == "" {
		toolName = "tool"
	}

	var state map[string]any
	if part != nil {
		state, _ = part["state"].(map[string]any)
	}
	if state == nil {
		state, _ = raw["state"].(map[string]any)
	}

	input := ""
	if state != nil {
		input = extractGeminiToolInput(state)
	}
	if input == "" && part != nil {
		input = extractGeminiToolInput(part)
	}
	if input == "" {
		input = extractGeminiToolInput(raw)
	}

	status := ""
	output := ""
	if state != nil {
		status = strings.ToLower(strField(state, "status"))
		output = strField(state, "output", "result", "error")
	}

	callSummary := "🔧 " + toolName
	if input != "" {
		callSummary += ": " + truncateSummary(input, 80)
	}

	// OpenCode emits a single `tool_use` frame once a tool completes carrying both input and output.
	if status == "completed" || status == "error" || output != "" {
		if input != "" {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "tool_call",
				Summary: callSummary,
				Detail:  input,
			})
		}
		prefix := "✓ "
		if status == "error" {
			prefix = "✗ "
		}
		resSummary := prefix + toolName
		if output != "" {
			resSummary += ": " + truncateSummary(output, 80)
		}
		hooks.OnEvent(NormalizedEvent{
			Kind:    "tool_result",
			Summary: resSummary,
			Detail:  output,
		})
		return
	}

	hooks.OnEvent(NormalizedEvent{
		Kind:    "tool_call",
		Summary: callSummary,
		Detail:  input,
	})
}

func (d *OpenCodeDriver) handleErrorPayload(raw map[string]any, fallbackLine string, res *TurnResult, hooks TurnHooks) {
	msg, statusCode := extractOpenCodeError(raw)
	if msg == "" {
		msg = fallbackLine
	}
	isQuota, reason := DetectQuotaError(msg)
	if !isQuota && statusCode == 429 {
		isQuota = true
		reason = truncateSummary("HTTP 429 "+msg, 240)
	}
	if isQuota {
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
}

func extractOpenCodeSessionID(raw, part map[string]any) string {
	if s := strField(raw, "sessionID", "session_id", "sessionId"); s != "" {
		return s
	}
	if part != nil {
		if s := strField(part, "sessionID", "session_id", "sessionId"); s != "" {
			return s
		}
	}
	if sess, ok := raw["session"].(map[string]any); ok {
		if s := strField(sess, "id", "sessionID", "session_id"); s != "" {
			return s
		}
	}
	return ""
}

func extractOpenCodeText(raw, part map[string]any) string {
	if part != nil {
		if s := strField(part, "text", "content", "reasoning", "thinking"); s != "" {
			return s
		}
	}
	return extractTextPayload(raw)
}

func extractOpenCodeToolOutput(raw, part map[string]any) string {
	if part != nil {
		if state, ok := part["state"].(map[string]any); ok {
			if s := strField(state, "output", "result", "error"); s != "" {
				return s
			}
		}
		if s := strField(part, "output", "result", "text", "content"); s != "" {
			return s
		}
	}
	return extractTextPayload(raw)
}

func extractOpenCodeError(raw map[string]any) (string, int) {
	statusCode := intField(raw, "statusCode", "status_code", "code")
	if errObj, ok := raw["error"].(map[string]any); ok {
		if sc := intField(errObj, "statusCode", "status_code", "code"); sc > 0 {
			statusCode = sc
		}
		if data, ok := errObj["data"].(map[string]any); ok {
			if sc := intField(data, "statusCode", "status_code", "code"); sc > 0 {
				statusCode = sc
			}
			if s := strField(data, "message", "error", "detail"); s != "" {
				return s, statusCode
			}
		}
		if s := strField(errObj, "message", "detail", "error", "name"); s != "" {
			return s, statusCode
		}
	}
	return extractTextPayload(raw), statusCode
}

func extractOpenCodeUsage(raw, part map[string]any, res *TurnResult, accumulate bool) {
	apply := func(in, out int) {
		if in <= 0 && out <= 0 {
			return
		}
		if accumulate {
			res.TokensIn += in
			res.TokensOut += out
		} else {
			if in > 0 {
				res.TokensIn = in
			}
			if out > 0 {
				res.TokensOut = out
			}
		}
	}

	readTokenObj := func(m map[string]any) (int, int) {
		in := intField(m, "input", "input_tokens", "inputTokens", "prompt_tokens", "promptTokens")
		out := intField(m, "output", "output_tokens", "outputTokens", "completion_tokens", "completionTokens")
		if reasoning := intField(m, "reasoning", "reasoning_tokens"); reasoning > 0 {
			out += reasoning
		}
		return in, out
	}

	if part != nil {
		if t, ok := part["tokens"].(map[string]any); ok {
			in, out := readTokenObj(t)
			apply(in, out)
			return
		}
		if u, ok := part["usage"].(map[string]any); ok {
			in, out := readTokenObj(u)
			apply(in, out)
			return
		}
	}
	if t, ok := raw["tokens"].(map[string]any); ok {
		in, out := readTokenObj(t)
		apply(in, out)
		return
	}
	if u, ok := raw["usage"].(map[string]any); ok {
		in, out := readTokenObj(u)
		apply(in, out)
	}
}
