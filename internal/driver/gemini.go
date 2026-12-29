package driver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/wanyakun/hive/internal/sysproc"
)

// GeminiDriver runs headless turns using the official Google Gemini CLI
// (`gemini -p "" --output-format stream-json`), feeding prompt content over stdin
// so oversized prompts never hit OS ARG_MAX limits.
type GeminiDriver struct {
	BinPath     string
	IncludeDirs []string
}

func NewGeminiDriver() *GeminiDriver {
	return &GeminiDriver{}
}

func (d *GeminiDriver) Name() string {
	return "gemini"
}

func (d *GeminiDriver) resolveBin() string {
	if strings.TrimSpace(d.BinPath) != "" {
		return strings.TrimSpace(d.BinPath)
	}
	return ResolveDriverBinary("gemini", "HIVE_GEMINI_BIN")
}

// BuildArgs builds the headless invocation flags for `gemini`.
// Prompt content is fed through stdin (`-p ""` triggers non-interactive mode while reading stdin).
func (d *GeminiDriver) BuildArgs(req TurnRequest) []string {
	return d.BuildArgsWithDirs(req, nil)
}

// BuildArgsWithDirs builds headless invocation flags for `gemini` with explicit extra multi-repo directories.
func (d *GeminiDriver) BuildArgsWithDirs(req TurnRequest, extraDirs []string) []string {
	args := []string{
		"-p", "",
		"--output-format", "stream-json",
	}
	if req.Member.WorkspaceMode == "readonly" {
		args = append(args, "--approval-mode", "plan")
	} else {
		args = append(args, "--yolo")
	}
	if model := strings.TrimSpace(req.Member.Model); model != "" {
		args = append(args, "--model", model)
	}
	if nativeID := strings.TrimSpace(req.Member.NativeSessionID); nativeID != "" {
		args = append(args, "--resume", nativeID)
	}

	dirs := d.collectIncludeDirs(req, extraDirs)
	for _, dir := range dirs {
		args = append(args, "--include-directories", dir)
	}
	return args
}

func (d *GeminiDriver) collectIncludeDirs(req TurnRequest, extraDirs []string) []string {
	cleanWorkDir := cleanDirPath(req.WorkDir)
	seen := make(map[string]bool)
	var out []string

	addDir := func(raw string) {
		p := cleanDirPath(raw)
		if p == "" || p == cleanWorkDir || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}

	for _, dir := range d.IncludeDirs {
		addDir(dir)
	}
	for _, dir := range extraDirs {
		addDir(dir)
	}
	if req.RepoRoot != "" && cleanWorkDir != "" && cleanDirPath(req.RepoRoot) != cleanWorkDir {
		addDir(req.RepoRoot)
	}
	if pr := strings.TrimSpace(req.Member.PrimaryRepo); pr != "" && filepath.IsAbs(pr) {
		addDir(pr)
	}
	return out
}

func cleanDirPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	return filepath.Clean(s)
}

func (d *GeminiDriver) RunTurn(ctx context.Context, req TurnRequest, hooks TurnHooks) (*TurnResult, error) {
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
		return nil, fmt.Errorf("gemini stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("gemini stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start gemini (%s): %w", bin, err)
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

func (d *GeminiDriver) handleLine(line string, res *TurnResult, hooks TurnHooks) {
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

	if sid := extractGeminiSessionID(raw); sid != "" && sid != res.NativeSessionID {
		res.NativeSessionID = sid
		if hooks.OnNativeSessionID != nil {
			hooks.OnNativeSessionID(sid)
		}
	}
	extractGeminiUsage(raw, res)

	evType := strings.ToLower(strField(raw, "type", "event"))
	switch evType {
	case "init", "system":
		return
	case "thinking", "thought", "reasoning":
		txt := extractTextPayload(raw)
		if txt != "" && hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "thinking",
				Summary: "💭 " + truncateSummary(txt, 100),
				Detail:  txt,
			})
		}
	case "message", "assistant", "text":
		role := strings.ToLower(strField(raw, "role"))
		if role == "user" {
			return
		}
		if thought := strField(raw, "thought", "thinking"); thought != "" && hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "thinking",
				Summary: "💭 " + truncateSummary(thought, 100),
				Detail:  thought,
			})
		}
		if parts, ok := raw["content"].([]any); ok {
			d.emitContentParts(parts, hooks)
			return
		}
		if txt := extractTextPayload(raw); txt != "" && hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "text",
				Summary: truncateSummary(txt, 120),
				Detail:  txt,
			})
		}
	case "tool_use", "tool_call":
		name := strField(raw, "tool_name", "name", "tool")
		if name == "" {
			if m, ok := raw["tool_call"].(map[string]any); ok {
				name = strField(m, "tool_name", "name", "tool")
			}
		}
		if name == "" {
			name = "tool"
		}
		detail := extractGeminiToolInput(raw)
		summary := "🔧 " + name
		if detail != "" {
			summary += ": " + truncateSummary(detail, 80)
		}
		if hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "tool_call",
				Summary: summary,
				Detail:  detail,
			})
		}
	case "tool_result":
		name := strField(raw, "tool_name", "name", "tool", "tool_id")
		out := extractTextPayload(raw)
		prefix := "✓ "
		if strings.EqualFold(strField(raw, "status"), "error") {
			prefix = "✗ "
		}
		summary := prefix + "tool_result"
		if name != "" {
			summary = prefix + name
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
		isErr := strings.EqualFold(strField(raw, "status"), "error")
		if b, ok := raw["is_error"].(bool); ok && b {
			isErr = true
		}
		if isErr {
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
		}
		if txt := strField(raw, "response", "text", "result", "content"); txt != "" && hooks.OnEvent != nil {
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
	default:
		if txt := extractTextPayload(raw); txt != "" {
			if isQuota, reason := DetectQuotaError(txt); isQuota && strings.Contains(evType, "err") {
				res.QuotaHalted = true
				res.QuotaReason = reason
				if hooks.OnEvent != nil {
					hooks.OnEvent(NormalizedEvent{Kind: "quota_halt", Summary: "⚠ 配额耗尽: " + reason, Detail: txt})
				}
				return
			}
			if hooks.OnEvent != nil {
				hooks.OnEvent(NormalizedEvent{Kind: "text", Summary: truncateSummary(txt, 120), Detail: txt})
			}
		}
	}
}

func (d *GeminiDriver) emitContentParts(parts []any, hooks TurnHooks) {
	if hooks.OnEvent == nil {
		return
	}
	for _, p := range parts {
		pm, ok := p.(map[string]any)
		if !ok {
			continue
		}
		switch strings.ToLower(strField(pm, "type")) {
		case "thinking", "thought":
			if txt := strField(pm, "thinking", "thought", "text"); txt != "" {
				hooks.OnEvent(NormalizedEvent{Kind: "thinking", Summary: "💭 " + truncateSummary(txt, 100), Detail: txt})
			}
		case "tool_use", "tool_call":
			name := strField(pm, "tool_name", "name", "tool")
			if name == "" {
				name = "tool"
			}
			detail := extractGeminiToolInput(pm)
			summary := "🔧 " + name
			if detail != "" {
				summary += ": " + truncateSummary(detail, 80)
			}
			hooks.OnEvent(NormalizedEvent{Kind: "tool_call", Summary: summary, Detail: detail})
		case "text", "":
			if txt := strField(pm, "text", "content"); txt != "" {
				hooks.OnEvent(NormalizedEvent{Kind: "text", Summary: truncateSummary(txt, 120), Detail: txt})
			}
		}
	}
}

func extractGeminiSessionID(raw map[string]any) string {
	if s := strField(raw, "session_id", "sessionId", "sessionID"); s != "" {
		return s
	}
	for _, k := range []string{"init", "session", "metadata"} {
		if m, ok := raw[k].(map[string]any); ok {
			if s := strField(m, "session_id", "sessionId", "sessionID", "id"); s != "" {
				return s
			}
		}
	}
	return ""
}

func extractGeminiUsage(raw map[string]any, res *TurnResult) {
	extractUsage(raw, res)
	if u, ok := raw["usage"].(map[string]any); ok {
		if in := intField(u, "inputTokens", "promptTokens", "prompt_token_count", "input"); in > 0 {
			res.TokensIn = in
		}
		if out := intField(u, "outputTokens", "completionTokens", "candidates_token_count", "output"); out > 0 {
			res.TokensOut = out
		}
	}
	if stats, ok := raw["stats"].(map[string]any); ok {
		if in := intField(stats, "input_tokens", "prompt_tokens", "inputTokens", "input"); in > 0 {
			res.TokensIn = in
		}
		if out := intField(stats, "output_tokens", "completion_tokens", "outputTokens", "output"); out > 0 {
			res.TokensOut = out
		}
		if tokens, ok := stats["tokens"].(map[string]any); ok {
			if in := intField(tokens, "input", "input_tokens", "prompt", "inputTokens"); in > 0 {
				res.TokensIn = in
			}
			if out := intField(tokens, "output", "output_tokens", "candidates", "outputTokens"); out > 0 {
				res.TokensOut = out
			}
		}
		if usage, ok := stats["usage"].(map[string]any); ok {
			if in := intField(usage, "input_tokens", "prompt_tokens", "inputTokens", "input"); in > 0 {
				res.TokensIn = in
			}
			if out := intField(usage, "output_tokens", "completion_tokens", "outputTokens", "output"); out > 0 {
				res.TokensOut = out
			}
		}
	}
}

func extractGeminiToolInput(raw map[string]any) string {
	for _, k := range []string{"parameters", "input", "arguments", "args", "command"} {
		if v, ok := raw[k]; ok {
			switch tv := v.(type) {
			case string:
				if strings.TrimSpace(tv) != "" {
					return tv
				}
			default:
				if b, err := json.Marshal(tv); err == nil && len(b) > 0 && string(b) != "null" {
					return string(b)
				}
			}
		}
	}
	return ""
}
