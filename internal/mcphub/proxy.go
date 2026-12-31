package mcphub

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wanyakun/hive/internal/sysproc"
)

const (
	defaultInspectTimeout = 10 * time.Second
	defaultProxyCallWait  = 90 * time.Second
)

// sharedStdioProcess hosts one long-lived stdio MCP child process shared across multiple agents.
type sharedStdioProcess struct {
	server ManagedServer

	startMu    sync.Mutex
	mu         sync.Mutex
	cmd        *exec.Cmd
	cmdCancel  context.CancelFunc
	stdin      io.WriteCloser
	writeMu    sync.Mutex
	initResult json.RawMessage
	serverInfo string
	startedAt  int64
	pid        int
	running    bool
	ready      bool
	lastErr    string
	closed     bool

	reqSeq    atomic.Int64
	reqCount  atomic.Int64
	pendingMu sync.Mutex
	pending   map[int64]chan []byte
}

func newSharedStdioProcess(srv ManagedServer) *sharedStdioProcess {
	return &sharedStdioProcess{
		server:  srv,
		pending: make(map[int64]chan []byte),
	}
}

func (p *sharedStdioProcess) Status() SharedProcessStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	return SharedProcessStatus{
		ServerID:     p.server.ID,
		ServerName:   p.server.Name,
		Running:      p.running,
		PID:          p.pid,
		StartedAt:    p.startedAt,
		RequestCount: p.reqCount.Load(),
		LastError:    p.lastErr,
	}
}

func (p *sharedStdioProcess) ensureStarted(ctx context.Context) error {
	p.mu.Lock()
	if p.running && p.ready && p.cmd != nil {
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()

	p.startMu.Lock()
	defer p.startMu.Unlock()

	p.mu.Lock()
	if p.running && p.ready && p.cmd != nil {
		p.mu.Unlock()
		return nil
	}
	if p.closed {
		p.mu.Unlock()
		return errors.New("shared MCP process is closed")
	}

	enrichedPath := sysproc.EnsureEnrichedProcessPath()
	procCtx, procCancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(procCtx, p.server.Command, p.server.Args...)
	cmd.Env = buildMergedChildEnv(enrichedPath, p.server.Env)
	sysproc.SetHeadlessTurnProcessGroup(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		procCancel()
		p.lastErr = err.Error()
		p.mu.Unlock()
		return fmt.Errorf("open stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		procCancel()
		_ = stdin.Close()
		p.lastErr = err.Error()
		p.mu.Unlock()
		return fmt.Errorf("open stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &limitedBuffer{buf: &stderrBuf, max: 4096}

	if err := cmd.Start(); err != nil {
		procCancel()
		_ = stdin.Close()
		p.lastErr = err.Error()
		p.mu.Unlock()
		return fmt.Errorf("start shared MCP %q: %w", p.server.Name, err)
	}

	p.cmd = cmd
	p.cmdCancel = procCancel
	p.stdin = stdin
	p.pid = cmd.Process.Pid
	p.startedAt = nowUnix()
	p.running = true
	p.ready = false
	p.lastErr = ""
	p.initResult = nil

	go p.readLoop(stdout, cmd, &stderrBuf)
	p.mu.Unlock()

	// Perform one MCP initialize handshake and cache its result for all future callers.
	initCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	initReq := map[string]any{
		"jsonrpc": "2.0",
		"id":      0,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{},
			"clientInfo": map[string]any{
				"name":    "hive-mcp-hub",
				"version": "0.3.0",
			},
		},
	}
	rawInit, _ := json.Marshal(initReq)
	rawResp, err := p.forwardRaw(initCtx, rawInit, true)
	if err != nil {
		p.resetFailedStart(fmt.Sprintf("initialize 失败: %v", err))
		return fmt.Errorf("initialize shared MCP %q: %w", p.server.Name, err)
	}

	var parsed struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		p.resetFailedStart(err.Error())
		return fmt.Errorf("parse initialize response: %w", err)
	}
	if parsed.Error != nil {
		p.resetFailedStart(parsed.Error.Message)
		return fmt.Errorf("shared MCP initialize error: %s", parsed.Error.Message)
	}

	// Send notifications/initialized once.
	notif := []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	_ = p.writeLine(notif)

	p.mu.Lock()
	p.initResult = parsed.Result
	p.serverInfo = extractServerInfoString(parsed.Result)
	p.ready = true
	p.mu.Unlock()
	return nil
}

func (p *sharedStdioProcess) resetFailedStart(errMsg string) {
	p.mu.Lock()
	cmd := p.cmd
	cancel := p.cmdCancel
	stdin := p.stdin
	pid := p.pid
	p.running = false
	p.ready = false
	p.cmd = nil
	p.cmdCancel = nil
	p.stdin = nil
	p.pid = 0
	p.lastErr = errMsg
	p.mu.Unlock()
	if stdin != nil {
		_ = stdin.Close()
	}
	if cancel != nil {
		cancel()
	}
	if pid > 0 {
		_ = sysproc.KillProcessGroup(pid)
	} else if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func (p *sharedStdioProcess) readLoop(stdout io.Reader, cmd *exec.Cmd, stderrBuf *bytes.Buffer) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var env struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal(line, &env); err != nil || len(env.ID) == 0 {
			continue
		}
		var idNum int64
		if err := json.Unmarshal(env.ID, &idNum); err != nil {
			continue
		}
		p.pendingMu.Lock()
		ch, ok := p.pending[idNum]
		if ok {
			delete(p.pending, idNum)
		}
		p.pendingMu.Unlock()
		if ok {
			cp := make([]byte, len(line))
			copy(cp, line)
			ch <- cp
		}
	}

	waitErr := cmd.Wait()
	p.mu.Lock()
	if p.cmd == cmd {
		p.running = false
		p.ready = false
		p.cmd = nil
		p.stdin = nil
		p.pid = 0
		if waitErr != nil && !p.closed {
			msg := strings.TrimSpace(stderrBuf.String())
			if msg != "" {
				p.lastErr = fmt.Sprintf("%v: %s", waitErr, msg)
			} else {
				p.lastErr = waitErr.Error()
			}
		}
	}
	p.mu.Unlock()

	// Unblock all pending callers so nobody hangs when a child exits unexpectedly.
	p.pendingMu.Lock()
	for id, ch := range p.pending {
		delete(p.pending, id)
		close(ch)
	}
	p.pendingMu.Unlock()
}

func (p *sharedStdioProcess) writeLine(payload []byte) error {
	p.mu.Lock()
	stdin := p.stdin
	p.mu.Unlock()
	if stdin == nil {
		return errors.New("shared MCP stdin is closed")
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	line := append(append([]byte(nil), payload...), '\n')
	_, err := stdin.Write(line)
	return err
}

// Call executes one JSON-RPC 2.0 request against the shared stdio child process.
func (p *sharedStdioProcess) Call(ctx context.Context, rawReq []byte) ([]byte, bool, error) {
	if err := p.ensureStarted(ctx); err != nil {
		return nil, false, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(rawReq, &obj); err != nil {
		return nil, false, fmt.Errorf("invalid JSON-RPC request: %w", err)
	}
	var method string
	_ = json.Unmarshal(obj["method"], &method)
	origID, hasID := obj["id"]

	// Serve cached initialize response immediately so multiple concurrent clients can initialize
	// against the same shared child process without re-initializing it.
	if method == "initialize" && hasID {
		p.mu.Lock()
		cached := p.initResult
		p.mu.Unlock()
		if len(cached) > 0 {
			p.reqCount.Add(1)
			resp := map[string]json.RawMessage{
				"jsonrpc": json.RawMessage(`"2.0"`),
				"id":      origID,
				"result":  cached,
			}
			out, _ := json.Marshal(resp)
			return out, true, nil
		}
	}

	// JSON-RPC notifications (no id): swallow notifications/initialized (already sent once).
	if !hasID || bytes.Equal(bytes.TrimSpace(origID), []byte("null")) {
		if method != "notifications/initialized" {
			_ = p.writeLine(rawReq)
		}
		return nil, false, nil
	}

	p.reqCount.Add(1)
	resp, err := p.forwardRaw(ctx, rawReq, false)
	return resp, true, err
}

func (p *sharedStdioProcess) forwardRaw(ctx context.Context, rawReq []byte, isInternalInit bool) ([]byte, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(rawReq, &obj); err != nil {
		return nil, err
	}
	origID := obj["id"]
	internalID := p.reqSeq.Add(1)
	obj["id"] = json.RawMessage(fmt.Sprintf("%d", internalID))
	rewritten, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}

	ch := make(chan []byte, 1)
	p.pendingMu.Lock()
	p.pending[internalID] = ch
	p.pendingMu.Unlock()

	if err := p.writeLine(rewritten); err != nil {
		p.pendingMu.Lock()
		delete(p.pending, internalID)
		p.pendingMu.Unlock()
		return nil, err
	}

	select {
	case resp, ok := <-ch:
		if !ok || len(resp) == 0 {
			return nil, errors.New("shared MCP process exited before replying")
		}
		if isInternalInit {
			return resp, nil
		}
		var respObj map[string]json.RawMessage
		if err := json.Unmarshal(resp, &respObj); err == nil {
			respObj["id"] = origID
			if patched, mErr := json.Marshal(respObj); mErr == nil {
				return patched, nil
			}
		}
		return resp, nil
	case <-ctx.Done():
		p.pendingMu.Lock()
		delete(p.pending, internalID)
		p.pendingMu.Unlock()
		return nil, ctx.Err()
	}
}

func (p *sharedStdioProcess) Stop() {
	p.mu.Lock()
	p.closed = true
	cmd := p.cmd
	cancel := p.cmdCancel
	stdin := p.stdin
	pid := p.pid
	p.running = false
	p.ready = false
	p.cmd = nil
	p.cmdCancel = nil
	p.stdin = nil
	p.pid = 0
	p.mu.Unlock()

	if stdin != nil {
		_ = stdin.Close()
	}
	if cancel != nil {
		cancel()
	}
	if pid > 0 {
		_ = sysproc.KillProcessGroup(pid)
	} else if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

type limitedBuffer struct {
	mu  sync.Mutex
	buf *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buf.Len() < l.max {
		rem := l.max - l.buf.Len()
		if len(p) > rem {
			l.buf.Write(p[:rem])
		} else {
			l.buf.Write(p)
		}
	}
	return len(p), nil
}

func buildMergedChildEnv(enrichedPath string, overrides map[string]string) []string {
	envMap := make(map[string]string)
	for _, kv := range os.Environ() {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			envMap[kv[:idx]] = kv[idx+1:]
		}
	}
	if enrichedPath != "" {
		envMap["PATH"] = enrichedPath
	}
	for k, v := range overrides {
		if strings.TrimSpace(k) != "" {
			envMap[k] = v
		}
	}
	out := make([]string, 0, len(envMap))
	for k, v := range envMap {
		out = append(out, k+"="+v)
	}
	return out
}

func extractServerInfoString(initResult json.RawMessage) string {
	var parsed struct {
		ServerInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(initResult, &parsed); err != nil {
		return ""
	}
	if parsed.ServerInfo.Name == "" {
		return ""
	}
	if parsed.ServerInfo.Version != "" {
		return parsed.ServerInfo.Name + " " + parsed.ServerInfo.Version
	}
	return parsed.ServerInfo.Name
}

// NormalizeJSONRPCResponseForAgy patches `tools/list` JSON-RPC responses so every schema
// object with `type: "array"` explicitly defines `items` (required by Antigravity / Gemini
// strict schema validators).
func NormalizeJSONRPCResponseForAgy(raw []byte) []byte {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return raw
	}
	resMap, ok := root["result"].(map[string]any)
	if !ok {
		return raw
	}
	tools, ok := resMap["tools"].([]any)
	if !ok || len(tools) == 0 {
		return raw
	}
	changed := false
	for _, t := range tools {
		tobj, ok := t.(map[string]any)
		if !ok {
			continue
		}
		if schema, ok := tobj["inputSchema"].(map[string]any); ok {
			if normalizeSchemaNode(schema) {
				changed = true
			}
		}
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(root)
	if err != nil {
		return raw
	}
	return out
}

func normalizeSchemaNode(node map[string]any) bool {
	changed := false
	if t, ok := node["type"].(string); ok && t == "array" {
		if _, hasItems := node["items"]; !hasItems {
			node["items"] = map[string]any{"type": "string"}
			changed = true
		}
	}
	if props, ok := node["properties"].(map[string]any); ok {
		for _, v := range props {
			if child, ok := v.(map[string]any); ok && normalizeSchemaNode(child) {
				changed = true
			}
		}
	}
	if items, ok := node["items"].(map[string]any); ok {
		if normalizeSchemaNode(items) {
			changed = true
		}
	}
	for _, key := range []string{"anyOf", "oneOf", "allOf"} {
		if arr, ok := node[key].([]any); ok {
			for _, elem := range arr {
				if child, ok := elem.(map[string]any); ok && normalizeSchemaNode(child) {
					changed = true
				}
			}
		}
	}
	return changed
}

// handleProxyHTTP serves authenticated local loopback MCP proxy endpoints:
//   - POST /mcp/shared/<id> : multiplexes requests onto a shared stdio child process
//   - POST /mcp/remote/<id> : injects secret headers and relays to an upstream HTTP MCP server
func (h *Hub) handleProxyHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.authorizeProxyRequest(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	normalizeAgy := r.URL.Query().Get("normalize") == "agy"
	path := strings.TrimPrefix(r.URL.Path, "/")
	parts := strings.Split(path, "/")
	if len(parts) != 3 || parts[0] != "mcp" {
		http.NotFound(w, r)
		return
	}
	kind, id := parts[1], parts[2]
	srv, ok := h.GetByID(id)
	if !ok || !srv.Enabled {
		http.Error(w, "mcp server unavailable or disabled", http.StatusNotFound)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 16*1024*1024))
	if err != nil {
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), defaultProxyCallWait)
	defer cancel()

	switch kind {
	case "shared":
		if srv.Transport != TransportStdio {
			http.Error(w, "not a stdio server", http.StatusBadRequest)
			return
		}
		proc := h.getOrCreateSharedProcess(srv)
		resp, hasResp, err := proc.Call(ctx, body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if !hasResp {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if normalizeAgy {
			resp = NormalizeJSONRPCResponseForAgy(resp)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(resp)

	case "remote":
		if srv.Transport != TransportHTTP || strings.TrimSpace(srv.URL) == "" {
			http.Error(w, "not an http server", http.StatusBadRequest)
			return
		}
		h.relayRemoteHTTP(ctx, w, r, srv, body, normalizeAgy)

	default:
		http.NotFound(w, r)
	}
}

func (h *Hub) authorizeProxyRequest(r *http.Request) bool {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(auth, "Bearer ") {
		return false
	}
	got := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	expected := h.proxyToken
	if expected == "" || len(got) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func (h *Hub) relayRemoteHTTP(ctx context.Context, w http.ResponseWriter, origReq *http.Request, srv ManagedServer, body []byte, normalizeAgy bool) {
	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	if accept := origReq.Header.Get("Accept"); accept != "" {
		upReq.Header.Set("Accept", accept)
	} else {
		upReq.Header.Set("Accept", "application/json, text/event-stream")
	}
	if sid := origReq.Header.Get("Mcp-Session-Id"); sid != "" {
		upReq.Header.Set("Mcp-Session-Id", sid)
	}
	// Inject protected headers stored inside HIVE_HOME.
	for k, v := range srv.Headers {
		if strings.TrimSpace(k) != "" {
			upReq.Header.Set(k, v)
		}
	}

	httpClient := &http.Client{Timeout: defaultProxyCallWait}
	upResp, err := httpClient.Do(upReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer upResp.Body.Close()

	if sid := upResp.Header.Get("Mcp-Session-Id"); sid != "" {
		w.Header().Set("Mcp-Session-Id", sid)
	}
	ct := upResp.Header.Get("Content-Type")
	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}

	if strings.Contains(strings.ToLower(ct), "text/event-stream") {
		w.WriteHeader(upResp.StatusCode)
		flusher, _ := w.(http.Flusher)
		buf := make([]byte, 4096)
		for {
			n, rErr := upResp.Body.Read(buf)
			if n > 0 {
				_, _ = w.Write(buf[:n])
				if flusher != nil {
					flusher.Flush()
				}
			}
			if rErr != nil {
				break
			}
		}
		return
	}

	respBytes, err := io.ReadAll(io.LimitReader(upResp.Body, 16*1024*1024))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if normalizeAgy && upResp.StatusCode >= 200 && upResp.StatusCode < 300 {
		respBytes = NormalizeJSONRPCResponseForAgy(respBytes)
	}
	w.WriteHeader(upResp.StatusCode)
	_, _ = w.Write(respBytes)
}

// InspectServer performs a real MCP `initialize` + `tools/list` probe with a strict timeout.
func (h *Hub) InspectServer(ctx context.Context, srv ManagedServer) InspectResult {
	start := time.Now()
	res := InspectResult{
		Name:      srv.Name,
		Transport: srv.Transport,
	}
	probeCtx, cancel := context.WithTimeout(ctx, defaultInspectTimeout)
	defer cancel()

	if srv.Transport == TransportHTTP {
		tools, info, err := inspectHTTPServer(probeCtx, srv.URL, srv.Headers)
		res.LatencyMs = time.Since(start).Milliseconds()
		res.ServerInfo = info
		if err != nil {
			res.Error = err.Error()
			return res
		}
		res.OK = true
		res.Tools = tools
		return res
	}

	// If already managed as a running shared process, reuse it directly instead of spawning a second copy.
	if srv.SharedProcess && srv.ID != "" {
		proc := h.getOrCreateSharedProcess(srv)
		req := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
		raw, _, err := proc.Call(probeCtx, req)
		res.LatencyMs = time.Since(start).Milliseconds()
		if err != nil {
			res.Error = err.Error()
			return res
		}
		tools, err := parseToolsListResponse(raw)
		if err != nil {
			res.Error = err.Error()
			return res
		}
		proc.mu.Lock()
		res.ServerInfo = proc.serverInfo
		proc.mu.Unlock()
		res.OK = true
		res.Tools = tools
		return res
	}

	// Ephemeral stdio probe (spawn -> initialize -> tools/list -> kill process group).
	ephemeral := newSharedStdioProcess(srv)
	defer ephemeral.Stop()
	if err := ephemeral.ensureStarted(probeCtx); err != nil {
		res.LatencyMs = time.Since(start).Milliseconds()
		res.Error = err.Error()
		return res
	}
	raw, _, err := ephemeral.Call(probeCtx, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	res.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		res.Error = err.Error()
		return res
	}
	tools, err := parseToolsListResponse(raw)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	ephemeral.mu.Lock()
	res.ServerInfo = ephemeral.serverInfo
	ephemeral.mu.Unlock()
	res.OK = true
	res.Tools = tools
	return res
}

func inspectHTTPServer(ctx context.Context, rawURL string, headers map[string]string) ([]ToolSummary, string, error) {
	httpClient := &http.Client{Timeout: defaultInspectTimeout}
	doCall := func(payload any, sessionID string) ([]byte, string, error) {
		body, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
		if err != nil {
			return nil, "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		for k, v := range headers {
			if strings.TrimSpace(k) != "" {
				req.Header.Set(k, v)
			}
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		if err != nil {
			return nil, "", err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
		}
		sid := resp.Header.Get("Mcp-Session-Id")
		if sid == "" {
			sid = sessionID
		}
		return extractJSONFromMaybeSSE(b), sid, nil
	}

	initRaw, sid, err := doCall(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "hive-mcp-hub", "version": "0.3.0"},
		},
	}, "")
	if err != nil {
		return nil, "", err
	}
	var initEnv struct {
		Result json.RawMessage `json:"result"`
	}
	_ = json.Unmarshal(initRaw, &initEnv)
	info := extractServerInfoString(initEnv.Result)

	toolsRaw, _, err := doCall(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/list",
		"params":  map[string]any{},
	}, sid)
	if err != nil {
		return nil, info, err
	}
	tools, err := parseToolsListResponse(toolsRaw)
	return tools, info, err
}

func extractJSONFromMaybeSSE(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if bytes.HasPrefix(trimmed, []byte("{")) {
		return trimmed
	}
	scanner := bufio.NewScanner(bytes.NewReader(trimmed))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "data:") {
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if strings.HasPrefix(payload, "{") {
				return []byte(payload)
			}
		}
	}
	return trimmed
}

func parseToolsListResponse(raw []byte) ([]ToolSummary, error) {
	var parsed struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"tools"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析 tools/list 响应失败: %w", err)
	}
	if parsed.Error != nil {
		return nil, errors.New(parsed.Error.Message)
	}
	out := make([]ToolSummary, 0, len(parsed.Result.Tools))
	for _, t := range parsed.Result.Tools {
		out = append(out, ToolSummary{
			Name:        t.Name,
			Description: strings.TrimSpace(t.Description),
		})
	}
	return out, nil
}
