package driver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/wanyakun/hive/internal/sysproc"
)

const (
	acpProtocolVersion = 1
	acpClientName      = "hive"
	acpClientVersion   = "0.2.0"
)

// ACPDriver implements the Agent Client Protocol (ACP) JSON-RPC 2.0 client state machine
// over stdio NDJSON (`initialize` -> `session/new` or `session/load` -> `session/prompt`),
// streaming `session/update` notifications into normalized Hive events.
type ACPDriver struct {
	BinPath string
	Args    []string
}

func NewACPDriver() *ACPDriver {
	return &ACPDriver{}
}

func (d *ACPDriver) Name() string {
	return "acp"
}

func (d *ACPDriver) resolveBin() string {
	if strings.TrimSpace(d.BinPath) != "" {
		return strings.TrimSpace(d.BinPath)
	}
	return ResolveDriverBinary("acp-agent", "HIVE_ACP_BIN")
}

type acpRPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type acpRPCResponseOut struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *acpRPCError    `json:"error,omitempty"`
}

type acpRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type acpWireMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *acpRPCError    `json:"error,omitempty"`
}

func (m acpWireMessage) hasID() bool {
	trimmed := bytes.TrimSpace(m.ID)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func (m acpWireMessage) intID() (int, bool) {
	trimmed := bytes.TrimSpace(m.ID)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, false
	}
	var n int
	if err := json.Unmarshal(trimmed, &n); err == nil {
		return n, true
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		if parsed, perr := strconv.Atoi(strings.TrimSpace(s)); perr == nil {
			return parsed, true
		}
	}
	return 0, false
}

func (d *ACPDriver) RunTurn(ctx context.Context, req TurnRequest, hooks TurnHooks) (*TurnResult, error) {
	bin := d.resolveBin()

	cmd := exec.CommandContext(ctx, bin, d.Args...)
	sysproc.SetHeadlessTurnProcessGroup(cmd)
	workDir := strings.TrimSpace(req.WorkDir)
	if workDir == "" {
		workDir = strings.TrimSpace(req.RepoRoot)
	}
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Env = buildIsolatedEnv(req)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("acp stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start acp agent (%s): %w", bin, err)
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
		if hooks.OnPID != nil {
			hooks.OnPID(pid)
		}
	}

	stopCancelWatch := make(chan struct{})
	cancelWatchDone := make(chan struct{})
	go func() {
		defer close(cancelWatchDone)
		select {
		case <-ctx.Done():
			_ = stdin.Close()
			if pid > 0 {
				_ = sysproc.KillProcessTree(pid)
			}
		case <-stopCancelWatch:
		}
	}()

	type readItem struct {
		line string
		err  error
		eof  bool
	}
	lineCh := make(chan readItem, 64)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer close(lineCh)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
		for scanner.Scan() {
			lineCh <- readItem{line: strings.TrimSpace(scanner.Text())}
		}
		if err := scanner.Err(); err != nil {
			lineCh <- readItem{err: err}
		} else {
			lineCh <- readItem{eof: true}
		}
	}()

	res := &TurnResult{NativeSessionID: strings.TrimSpace(req.Member.NativeSessionID)}
	enc := json.NewEncoder(stdin)

	sendReq := func(id int, method string, params any) error {
		if err := enc.Encode(acpRPCRequest{
			JSONRPC: "2.0",
			ID:      id,
			Method:  method,
			Params:  params,
		}); err != nil {
			return fmt.Errorf("acp write %s: %w", method, err)
		}
		return nil
	}

	handleServerRequest := func(msg acpWireMessage) {
		switch msg.Method {
		case "session/request_permission":
			var p struct {
				Options []struct {
					OptionID string `json:"optionId"`
					Kind     string `json:"kind"`
				} `json:"options"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			if req.Member.WorkspaceMode == "readonly" {
				_ = enc.Encode(acpRPCResponseOut{
					JSONRPC: "2.0",
					ID:      msg.ID,
					Result: map[string]any{
						"outcome": map[string]any{"outcome": "cancelled"},
					},
				})
				return
			}
			chosen := "allow"
			for _, opt := range p.Options {
				k := strings.ToLower(strings.TrimSpace(opt.Kind))
				if k == "allow_once" || k == "allow_always" || strings.HasPrefix(k, "allow") {
					if opt.OptionID != "" {
						chosen = opt.OptionID
						break
					}
				}
			}
			if chosen == "allow" && len(p.Options) > 0 && p.Options[0].OptionID != "" {
				chosen = p.Options[0].OptionID
			}
			_ = enc.Encode(acpRPCResponseOut{
				JSONRPC: "2.0",
				ID:      msg.ID,
				Result: map[string]any{
					"outcome": map[string]any{
						"outcome":  "selected",
						"optionId": chosen,
					},
				},
			})
		default:
			_ = enc.Encode(acpRPCResponseOut{
				JSONRPC: "2.0",
				ID:      msg.ID,
				Error: &acpRPCError{
					Code:    -32601,
					Message: "method not supported by headless client: " + msg.Method,
				},
			})
		}
	}

	waitResponse := func(expectedID int, streamUpdates bool) (*acpWireMessage, error) {
		for {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case item, ok := <-lineCh:
				if !ok || item.eof {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					return nil, io.ErrUnexpectedEOF
				}
				if item.err != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					return nil, item.err
				}
				if item.line == "" {
					continue
				}
				var msg acpWireMessage
				if err := json.Unmarshal([]byte(item.line), &msg); err != nil {
					// Ignore non-JSON diagnostic noise on stdout unless it carries a quota error signal.
					if isQuota, reason := DetectQuotaError(item.line); isQuota && !res.QuotaHalted {
						res.QuotaHalted = true
						res.QuotaReason = reason
						if hooks.OnEvent != nil {
							hooks.OnEvent(NormalizedEvent{Kind: "quota_halt", Summary: "⚠ 配额耗尽: " + reason, Detail: item.line})
						}
					}
					continue
				}
				// Server-initiated notification or request.
				if msg.Method != "" {
					if msg.hasID() {
						handleServerRequest(msg)
						continue
					}
					if streamUpdates && msg.Method == "session/update" {
						d.handleSessionUpdate(msg.Params, res, hooks)
					}
					continue
				}
				// Response to our request.
				if id, ok := msg.intID(); ok && id == expectedID {
					return &msg, nil
				}
			}
		}
	}

	cleanupProcess := func() (error, bool) {
		close(stopCancelWatch)
		<-cancelWatchDone
		_ = stdin.Close()

		waitDone := make(chan error, 1)
		go func() {
			waitDone <- cmd.Wait()
		}()

		var waitErr error
		forced := false
		select {
		case waitErr = <-waitDone:
		case <-time.After(1 * time.Second):
			forced = true
			if pid > 0 {
				_ = sysproc.KillProcessTree(pid)
			}
			waitErr = <-waitDone
		}
		<-readerDone
		return waitErr, forced
	}

	// Step 1: initialize
	var protoErr error
	if err := sendReq(1, "initialize", map[string]any{
		"protocolVersion": acpProtocolVersion,
		"clientInfo": map[string]any{
			"name":    acpClientName,
			"version": acpClientVersion,
		},
		"clientCapabilities": map[string]any{},
	}); err != nil {
		protoErr = err
	}

	if protoErr == nil {
		resp, err := waitResponse(1, false)
		if err != nil {
			protoErr = fmt.Errorf("acp initialize: %w", err)
		} else if resp.Error != nil {
			protoErr = d.handleRPCError("initialize", resp.Error, res, hooks)
		}
	}

	// Step 2: session/new or session/load
	sessionID := strings.TrimSpace(req.Member.NativeSessionID)
	cwdParam := workDir
	if cwdParam == "" {
		cwdParam = "."
	}
	acpMCPServers := any([]any{})
	if len(req.MCPServers) > 0 {
		acpMCPServers = req.MCPServers
	}
	if protoErr == nil {
		if sessionID == "" {
			if err := sendReq(2, "session/new", map[string]any{
				"cwd":        cwdParam,
				"mcpServers": acpMCPServers,
			}); err != nil {
				protoErr = err
			} else {
				resp, err := waitResponse(2, false)
				if err != nil {
					protoErr = fmt.Errorf("acp session/new: %w", err)
				} else if resp.Error != nil {
					protoErr = d.handleRPCError("session/new", resp.Error, res, hooks)
				} else {
					var newRes map[string]any
					if len(resp.Result) > 0 {
						_ = json.Unmarshal(resp.Result, &newRes)
					}
					sessionID = strField(newRes, "sessionId", "session_id", "sessionID")
					if sessionID == "" {
						protoErr = fmt.Errorf("acp session/new returned empty sessionId")
					} else {
						res.NativeSessionID = sessionID
						if hooks.OnNativeSessionID != nil {
							hooks.OnNativeSessionID(sessionID)
						}
					}
				}
			}
		} else {
			if err := sendReq(2, "session/load", map[string]any{
				"sessionId":  sessionID,
				"cwd":        cwdParam,
				"mcpServers": acpMCPServers,
			}); err != nil {
				protoErr = err
			} else {
				resp, err := waitResponse(2, false)
				if err != nil {
					protoErr = fmt.Errorf("acp session/load: %w", err)
				} else if resp.Error != nil {
					protoErr = d.handleRPCError("session/load", resp.Error, res, hooks)
				} else if len(resp.Result) > 0 {
					var loadRes map[string]any
					if err := json.Unmarshal(resp.Result, &loadRes); err == nil {
						if returnedSID := strField(loadRes, "sessionId", "session_id", "sessionID"); returnedSID != "" && returnedSID != res.NativeSessionID {
							sessionID = returnedSID
							res.NativeSessionID = returnedSID
							if hooks.OnNativeSessionID != nil {
								hooks.OnNativeSessionID(returnedSID)
							}
						}
					}
				}
			}
		}
	}

	// Step 3 & 4: session/prompt + real-time streaming of session/update notifications
	if protoErr == nil {
		if err := sendReq(3, "session/prompt", map[string]any{
			"sessionId": sessionID,
			"prompt": []map[string]any{
				{
					"type": "text",
					"text": req.Prompt,
				},
			},
		}); err != nil {
			protoErr = err
		} else {
			resp, err := waitResponse(3, true)
			if err != nil {
				protoErr = fmt.Errorf("acp session/prompt: %w", err)
			} else if resp.Error != nil {
				protoErr = d.handleRPCError("session/prompt", resp.Error, res, hooks)
			} else if len(resp.Result) > 0 {
				var promptRes map[string]any
				if err := json.Unmarshal(resp.Result, &promptRes); err == nil {
					extractACPUsage(promptRes, res)
				}
			}
		}
	}

	waitErr, forcedTerminate := cleanupProcess()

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
		} else if (protoErr != nil || (waitErr != nil && !forcedTerminate)) && hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "error",
				Summary: truncateSummary(stderrText, 120),
				Detail:  stderrText,
			})
		}
	}

	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if protoErr != nil {
		if stderrText != "" && !strings.Contains(protoErr.Error(), stderrText) {
			return res, fmt.Errorf("%w: %s", protoErr, truncateSummary(stderrText, 240))
		}
		return res, protoErr
	}
	if waitErr != nil && !forcedTerminate {
		if stderrText != "" {
			return res, fmt.Errorf("%w: %s", waitErr, truncateSummary(stderrText, 240))
		}
	}
	return res, nil
}

func (d *ACPDriver) handleRPCError(method string, rpcErr *acpRPCError, res *TurnResult, hooks TurnHooks) error {
	if rpcErr == nil {
		return nil
	}
	detail := rpcErr.Message
	if len(rpcErr.Data) > 0 && !bytes.Equal(bytes.TrimSpace(rpcErr.Data), []byte("null")) {
		detail = fmt.Sprintf("%s (%s)", detail, strings.TrimSpace(string(rpcErr.Data)))
	}
	isQuota, reason := DetectQuotaError(detail)
	if !isQuota && rpcErr.Code == 429 {
		isQuota = true
		reason = truncateSummary("HTTP 429 "+detail, 240)
	}
	if isQuota {
		res.QuotaHalted = true
		res.QuotaReason = reason
		if hooks.OnEvent != nil {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "quota_halt",
				Summary: "⚠ 配额耗尽: " + reason,
				Detail:  detail,
			})
		}
	} else if hooks.OnEvent != nil {
		hooks.OnEvent(NormalizedEvent{
			Kind:    "error",
			Summary: "✗ " + truncateSummary(detail, 100),
			Detail:  detail,
		})
	}
	return fmt.Errorf("acp %s error %d: %s", method, rpcErr.Code, rpcErr.Message)
}

func (d *ACPDriver) handleSessionUpdate(rawParams json.RawMessage, res *TurnResult, hooks TurnHooks) {
	if len(rawParams) == 0 {
		return
	}
	var params map[string]any
	if err := json.Unmarshal(rawParams, &params); err != nil {
		return
	}
	extractACPUsage(params, res)

	upd := params
	if nested, ok := params["update"].(map[string]any); ok {
		upd = nested
		extractACPUsage(upd, res)
	}

	if hooks.OnEvent == nil {
		return
	}

	kind := strings.ToLower(strField(upd, "sessionUpdate", "type", "kind"))
	switch kind {
	case "agent_thought_chunk", "thinking", "thought":
		txt := extractACPContentText(upd)
		if txt != "" {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "thinking",
				Summary: "💭 " + truncateSummary(txt, 100),
				Detail:  txt,
			})
		}
	case "agent_message_chunk", "message", "text":
		txt := extractACPContentText(upd)
		if txt != "" {
			hooks.OnEvent(NormalizedEvent{
				Kind:    "text",
				Summary: truncateSummary(txt, 120),
				Detail:  txt,
			})
		}
	case "tool_call":
		name := strField(upd, "title", "name", "toolName", "tool", "toolCallId")
		if name == "" {
			name = "tool"
		}
		detail := extractACPToolInput(upd)
		summary := "🔧 " + name
		if detail != "" {
			summary += ": " + truncateSummary(detail, 80)
		}
		hooks.OnEvent(NormalizedEvent{
			Kind:    "tool_call",
			Summary: summary,
			Detail:  detail,
		})
	case "tool_call_update":
		name := strField(upd, "title", "name", "toolName", "tool", "toolCallId")
		out := extractACPToolOutput(upd)
		prefix := "✓ "
		if strings.EqualFold(strField(upd, "status"), "failed") || strings.EqualFold(strField(upd, "status"), "error") {
			prefix = "✗ "
		}
		summary := prefix + "tool_result"
		if name != "" {
			summary = prefix + name
		}
		if out != "" {
			summary += ": " + truncateSummary(out, 80)
		}
		hooks.OnEvent(NormalizedEvent{
			Kind:    "tool_result",
			Summary: summary,
			Detail:  out,
		})
	}
}

func extractACPContentText(upd map[string]any) string {
	if s := strField(upd, "text", "delta", "thought", "thinking"); s != "" {
		return s
	}
	if c, ok := upd["content"]; ok {
		return flattenACPContent(c)
	}
	return ""
}

func flattenACPContent(v any) string {
	switch tv := v.(type) {
	case string:
		return strings.TrimSpace(tv)
	case map[string]any:
		if s := strField(tv, "text", "thinking", "thought", "output", "result"); s != "" {
			return s
		}
		if inner, ok := tv["content"]; ok {
			return flattenACPContent(inner)
		}
	case []any:
		var parts []string
		for _, item := range tv {
			if s := flattenACPContent(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func extractACPToolInput(upd map[string]any) string {
	for _, k := range []string{"rawInput", "input", "arguments", "args", "command", "parameters"} {
		if v, ok := upd[k]; ok {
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
	return strField(upd, "kind")
}

func extractACPToolOutput(upd map[string]any) string {
	for _, k := range []string{"rawOutput", "output", "result", "error"} {
		if v, ok := upd[k]; ok {
			switch tv := v.(type) {
			case string:
				if strings.TrimSpace(tv) != "" {
					return tv
				}
			default:
				if s := flattenACPContent(tv); s != "" {
					return s
				}
				if b, err := json.Marshal(tv); err == nil && len(b) > 0 && string(b) != "null" {
					return string(b)
				}
			}
		}
	}
	if c, ok := upd["content"]; ok {
		if s := flattenACPContent(c); s != "" {
			return s
		}
	}
	return strField(upd, "status")
}

func extractACPUsage(m map[string]any, res *TurnResult) {
	if u, ok := m["usage"].(map[string]any); ok {
		if in := intField(u, "inputTokens", "input_tokens", "promptTokens", "prompt_tokens"); in > 0 {
			res.TokensIn = in
		}
		if out := intField(u, "outputTokens", "output_tokens", "completionTokens", "completion_tokens"); out > 0 {
			res.TokensOut = out
		}
	}
	if in := intField(m, "inputTokens", "input_tokens"); in > 0 {
		res.TokensIn = in
	}
	if out := intField(m, "outputTokens", "output_tokens"); out > 0 {
		res.TokensOut = out
	}
}
