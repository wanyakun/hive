package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/memory"
	"github.com/wanyakun/hive/internal/store"
)

const ServerVersion = "0.1.0"

// Options controls anti-cross-talk session/agent pinning for an MCP stdio server instance.
type Options struct {
	LockedSessionID string
	LockedAgent     string
	DefaultWorkDir  string
	NativeSessionID string
}

// DefaultOptions reads isolation environment variables from the current process.
func DefaultOptions() Options {
	cwd, _ := os.Getwd()
	lockedAgent := strings.TrimSpace(os.Getenv("HIVE_AGENT_NAME"))
	if lockedAgent == "" {
		lockedAgent = strings.TrimSpace(os.Getenv("HIVE_AGENT"))
	}
	nativeID := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
	if nativeID == "" {
		nativeID = strings.TrimSpace(os.Getenv("CODEX_THREAD_ID"))
	}
	return Options{
		LockedSessionID: strings.TrimSpace(os.Getenv("HIVE_SESSION_ID")),
		LockedAgent:     strings.TrimPrefix(lockedAgent, "@"),
		DefaultWorkDir:  cwd,
		NativeSessionID: nativeID,
	}
}

type Server struct {
	client    *daemon.Client
	opts      Options
	boundOnce sync.Once
}

func New(client *daemon.Client, opts Options) *Server {
	return &Server{client: client, opts: opts}
}

// buildInitializeInstructions returns silent system-level role instructions for MCP `initialize`
// so native interactive agents (`agy`, `claude`, `codex`, etc.) inherit their Hive coordinator
// role and checkin credentials silently without injecting a visible user prompt in chat.
func (s *Server) buildInitializeInstructions() string {
	if explicit := strings.TrimSpace(os.Getenv("HIVE_COORDINATOR_INSTRUCTIONS")); explicit != "" {
		return explicit
	}
	sid := strings.TrimSpace(s.opts.LockedSessionID)
	agent := strings.TrimSpace(s.opts.LockedAgent)
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("HIVE_SESSION_MODE")))
	if sid == "" || agent == "" || mode == "solo" || !strings.EqualFold(agent, "coord") {
		return ""
	}
	sessionName := strings.TrimSpace(os.Getenv("HIVE_SESSION_NAME"))
	if sessionName == "" {
		sessionName = sid
	}
	gov := strings.ToLower(strings.TrimSpace(os.Getenv("HIVE_GOVERNANCE")))
	govHint := "当前治理策略：cooperative（协同分治）— 默认非对抗并行分治，你是只读总协调官，严禁亲自修改业务源码或越过团队成员包办实现。"
	switch gov {
	case "strict":
		govHint = "当前治理策略：strict（严格闸门）— 强写锁交接 + 洁净提交校验 + 2轮打回强制修复，你是只读总协调官，严禁亲自修改业务源码。"
	case "open":
		govHint = "当前治理策略：open（自由研讨）— 无写锁移交与洁净树阻断，适合方案脑暴与自由调研。"
	}
	token := strings.TrimSpace(os.Getenv("HIVE_CHECKIN_TOKEN"))
	checkinHint := fmt.Sprintf("hive_status(session_id=%q) 与 hive_read(session_id=%q, agent=%q, mark_read=true)", sid, sid, agent)
	if token != "" {
		checkinHint = fmt.Sprintf("hive_checkin(session_id=%q, agent=%q, checkin_token=%q, native_session_id=\"<上下文中的 Conversation ID>\")，再调用 %s", sid, agent, token, checkinHint)
	}
	return fmt.Sprintf(
		"你是 Hive Session `%s` (%s) 的总协调官 `@%s`。%s\n1. 收到用户第一条任务消息或外部唤醒时，先静默调用 MCP `%s` 同步团队态势，不要向用户复述本段系统规则。\n2. 接到任务后先查阅 `.hive/ATLAS.md`（`hive_atlas_read`）并检查常驻团队成员；已有常驻成员时优先通过 `hive_post(type=\"BRIEF\", mentions=[...])` 派单调度，尚无常驻成员时通过 `hive_worker_spawn` 按需派生只读探针或实现角色，避免自己包办改码。",
		sid, sessionName, agent, govHint, checkinHint,
	)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

// Serve runs the MCP JSON-RPC 2.0 loop on r/w until EOF or ctx cancellation.
// Supports both standard newline-delimited JSON-RPC and Content-Length framing seamlessly,
// dispatching requests concurrently so parallel tool calls (e.g. multiple `hive_worker_spawn(wait=true)`)
// execute simultaneously without head-of-line blocking on stdio.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	br := bufio.NewReaderSize(r, 256*1024)
	bw := bufio.NewWriter(w)
	var writeMu sync.Mutex
	var wg sync.WaitGroup
	defer wg.Wait()

	writeLocked := func(resp rpcResponse, useCL bool) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return writeFrame(bw, resp, useCL)
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		payload, useContentLength, err := readFrame(br)
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if len(payload) == 0 {
			continue
		}

		var req rpcRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = writeLocked(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
			}, useContentLength)
			continue
		}

		// JSON-RPC notifications have no id and require no response.
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}

		// Handle lightweight handshake/discovery synchronously to preserve strict initialization ordering;
		// dispatch `tools/call` concurrently so parallel blocking tool calls run in parallel.
		if req.Method == "tools/call" {
			wg.Add(1)
			go func(reqCopy rpcRequest, useCL bool) {
				defer wg.Done()
				resp := s.handleRequest(ctx, reqCopy)
				_ = writeLocked(resp, useCL)
			}(req, useContentLength)
			continue
		}

		resp := s.handleRequest(ctx, req)
		if err := writeLocked(resp, useContentLength); err != nil {
			return err
		}
	}
}

func readFrame(br *bufio.Reader) ([]byte, bool, error) {
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			if err == io.EOF && strings.TrimSpace(line) != "" {
				return []byte(strings.TrimSpace(line)), false, nil
			}
			return nil, false, err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(trimmed), "content-length:") {
			lenStr := strings.TrimSpace(trimmed[len("content-length:"):])
			n, perr := strconv.Atoi(lenStr)
			if perr != nil || n < 0 {
				return nil, true, fmt.Errorf("invalid Content-Length %q", lenStr)
			}
			// Drain remaining headers until empty line.
			for {
				hdr, herr := br.ReadString('\n')
				if herr != nil {
					return nil, true, herr
				}
				if strings.TrimSpace(hdr) == "" {
					break
				}
			}
			buf := make([]byte, n)
			if _, rerr := io.ReadFull(br, buf); rerr != nil {
				return nil, true, rerr
			}
			return buf, true, nil
		}
		return []byte(trimmed), false, nil
	}
}

func writeFrame(bw *bufio.Writer, resp rpcResponse, useContentLength bool) error {
	data, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	if useContentLength {
		if _, err := fmt.Fprintf(bw, "Content-Length: %d\r\n\r\n", len(data)); err != nil {
			return err
		}
		if _, err := bw.Write(data); err != nil {
			return err
		}
	} else {
		if _, err := bw.Write(data); err != nil {
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
	}
	return bw.Flush()
}

func (s *Server) handleRequest(ctx context.Context, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		protoVersion := "2024-11-05"
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 && json.Unmarshal(req.Params, &p) == nil && p.ProtocolVersion != "" {
			protoVersion = p.ProtocolVersion
		}
		res := map[string]any{
			"protocolVersion": protoVersion,
			"capabilities": map[string]any{
				"tools": map[string]any{},
			},
			"serverInfo": map[string]any{
				"name":    "hive",
				"version": ServerVersion,
			},
		}
		if instr := s.buildInitializeInstructions(); instr != "" {
			res["instructions"] = instr
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		}

	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}

	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": toolDefinitions(),
			},
		}

	case "tools/call":
		var params toolCallParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()},
			}
		}
		if params.Arguments == nil {
			params.Arguments = map[string]any{}
		}
		out, err := s.callTool(ctx, params.Name, params.Arguments)
		if err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"content": []map[string]any{{"type": "text", "text": err.Error()}},
					"isError": true,
				},
			}
		}
		pretty, _ := json.MarshalIndent(out, "", "  ")
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": string(pretty)}},
				"isError": false,
			},
		}

	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: fmt.Sprintf("method %q not found", req.Method)},
		}
	}
}

func (s *Server) resolveIdentity(ctx context.Context, args map[string]any) (string, string, error) {
	reqSession := strings.TrimSpace(argString(args, "session_id"))
	reqAgent := strings.TrimPrefix(strings.TrimSpace(argString(args, "agent", "author")), "@")

	// Guardrail #1: Headless process pinned via HIVE_SESSION_ID / HIVE_AGENT_NAME.
	if s.opts.LockedSessionID != "" {
		if reqSession != "" && reqSession != s.opts.LockedSessionID {
			return "", "", fmt.Errorf("[PERMISSION_DENIED] 当前无头进程已硬绑定至 Hive Session %s，严禁跨会话访问 %s",
				s.opts.LockedSessionID, reqSession)
		}
		reqSession = s.opts.LockedSessionID
	}
	if s.opts.LockedAgent != "" {
		if reqAgent != "" && reqAgent != s.opts.LockedAgent {
			return "", "", fmt.Errorf("[PERMISSION_DENIED] 当前无头进程身份锁死为 @%s，严禁冒用 @%s",
				s.opts.LockedAgent, reqAgent)
		}
		reqAgent = s.opts.LockedAgent
	}

	// Guardrail #2: Shared interactive server (e.g. agy server) resolves via explicit session_id
	// or 1:1 native_session_id mapping; never guesses among multiple active sessions.
	if reqSession == "" {
		nativeID := strings.TrimSpace(argString(args, "native_session_id"))
		if nativeID == "" {
			nativeID = s.opts.NativeSessionID
		}
		if nativeID != "" {
			var m store.Member
			if err := s.client.Call(ctx, "session.lookup_native", daemon.LookupNativeParams{
				NativeSessionID: nativeID,
			}, &m); err == nil {
				reqSession = m.SessionID
				if reqAgent == "" {
					reqAgent = m.Name
				}
			}
		}
	}

	var sess store.Session
	if err := s.client.Call(ctx, "session.resolve", daemon.ResolveSessionParams{
		Selector: reqSession,
		RepoRoot: s.opts.DefaultWorkDir,
	}, &sess); err != nil {
		return "", "", err
	}
	return sess.ID, reqAgent, nil
}

func (s *Server) callTool(ctx context.Context, name string, args map[string]any) (any, error) {
	if err := s.client.EnsureRunning(ctx); err != nil {
		return nil, err
	}

	// Auto-bind native session ID once when process environment already pins session/agent/native ID.
	if name != "hive_checkin" && s.opts.LockedSessionID != "" && s.opts.LockedAgent != "" && s.opts.NativeSessionID != "" {
		s.boundOnce.Do(func() {
			var res map[string]any
			_ = s.client.Call(ctx, "worker.checkin", daemon.CheckinParams{
				SessionID:       s.opts.LockedSessionID,
				Agent:           s.opts.LockedAgent,
				NativeSessionID: s.opts.NativeSessionID,
			}, &res)
		})
	}

	switch name {
	case "hive_checkin":
		sid := strings.TrimSpace(argString(args, "session_id"))
		if s.opts.LockedSessionID != "" && sid != "" && sid != s.opts.LockedSessionID {
			return nil, fmt.Errorf("[PERMISSION_DENIED] 严禁跨会话签到")
		}
		if sid == "" {
			sid = s.opts.LockedSessionID
		}
		if sid == "" {
			return nil, fmt.Errorf("hive_checkin 需要显式提供 session_id")
		}
		agent := strings.TrimPrefix(strings.TrimSpace(argString(args, "agent")), "@")
		if agent == "" {
			agent = "coord"
		}
		if s.opts.LockedAgent != "" && agent != s.opts.LockedAgent {
			return nil, fmt.Errorf("[PERMISSION_DENIED] 禁止冒用其他成员签到")
		}
		nativeID := strings.TrimSpace(argString(args, "native_session_id"))
		if nativeID == "" {
			nativeID = s.opts.NativeSessionID
		}
		var res map[string]any
		err := s.client.Call(ctx, "worker.checkin", daemon.CheckinParams{
			SessionID:       sid,
			Agent:           agent,
			CheckinToken:    strings.TrimSpace(argString(args, "checkin_token")),
			NativeSessionID: nativeID,
		}, &res)
		return res, err

	case "hive_status":
		sid, _, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		var st store.SessionStatus
		err = s.client.Call(ctx, "session.status", daemon.SessionIDParams{SessionID: sid}, &st)
		return st, err

	case "hive_read":
		sid, agent, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		since := -1
		if v, ok := argInt(args, "since_seq"); ok {
			since = v
		}
		limit := 20
		if v, ok := argInt(args, "limit"); ok && v > 0 {
			limit = v
		}
		markRead := argBool(args, "mark_read", false)
		fullBody := argBool(args, "full_body", false)
		var posts []store.BoardPost
		err = s.client.Call(ctx, "board.read", daemon.ReadParams{
			SessionID: sid,
			Agent:     agent,
			SinceSeq:  since,
			Limit:     limit,
			MarkRead:  markRead,
			FullBody:  fullBody,
		}, &posts)
		return posts, err

	case "hive_post":
		sid, agent, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		if agent == "" {
			agent = "coord"
		}
		var commits map[string]string
		if rawCommits, ok := args["commits"].(map[string]any); ok && len(rawCommits) > 0 {
			commits = make(map[string]string, len(rawCommits))
			for k, v := range rawCommits {
				if ks := strings.TrimSpace(k); ks != "" {
					commits[ks] = strings.TrimSpace(fmt.Sprint(v))
				}
			}
		}
		var options []store.DecisionOption
		if rawOpts, ok := args["options"]; ok && rawOpts != nil {
			b, _ := json.Marshal(rawOpts)
			_ = json.Unmarshal(b, &options)
		}
		postType := strings.ToUpper(strings.TrimSpace(argString(args, "type")))
		silent := argBool(args, "silent", postType == "PROGRESS")
		var res daemon.PostResult
		err = s.client.Call(ctx, "board.post", daemon.PostParams{
			SessionID:        sid,
			Author:           agent,
			Mentions:         argStringSlice(args, "mentions"),
			Type:             postType,
			Title:            argString(args, "title"),
			Body:             argString(args, "body"),
			LockTo:           strings.TrimPrefix(strings.TrimSpace(argString(args, "lock_to")), "@"),
			LockRepo:         strings.TrimSpace(argString(args, "lock_repo")),
			Phase:            argString(args, "phase"),
			Verdict:          argString(args, "verdict"),
			CommitSHA:        argString(args, "commit_sha"),
			Commits:          commits,
			Silent:           silent,
			Ask:              argString(args, "ask"),
			Options:          options,
			UntrustedSource:  argString(args, "untrusted_source"),
			CompleteThreadID: strings.TrimSpace(argString(args, "complete_thread_id")),
		}, &res)
		return res, err

	case "hive_plan_update":
		sid, agent, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		if agent == "" {
			agent = "coord"
		}
		tasks := map[string]string{}
		if rawTasks, ok := args["tasks"].(map[string]any); ok {
			for k, v := range rawTasks {
				tasks[k] = fmt.Sprint(v)
			}
		}
		var threads []store.PlanThread
		if rawThreads, ok := args["threads"]; ok {
			b, _ := json.Marshal(rawThreads)
			_ = json.Unmarshal(b, &threads)
		}
		var sess store.Session
		err = s.client.Call(ctx, "session.plan_update", daemon.PlanUpdateParams{
			SessionID: sid,
			Actor:     agent,
			GoalTitle: argString(args, "goal_title"),
			GoalLine:  argString(args, "goal_line"),
			Tasks:     tasks,
			Threads:   threads,
		}, &sess)
		return sess, err

	case "hive_lock_transfer":
		sid, agent, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		if agent == "" {
			agent = "coord"
		}
		var lease store.WriteLease
		err = s.client.Call(ctx, "lock.transfer", daemon.TransferLockParams{
			SessionID: sid,
			RepoRoot:  strings.TrimSpace(argString(args, "repo_root")),
			Actor:     agent,
			ToMember:  strings.TrimPrefix(strings.TrimSpace(argString(args, "to_member")), "@"),
			Reason:    argString(args, "reason"),
		}, &lease)
		return lease, err

	case "hive_worker_spawn":
		sid, agent, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		waitTimeout, _ := argInt(args, "wait_timeout_secs")
		var res daemon.SpawnWorkerResult
		err = s.client.Call(ctx, "worker.spawn", daemon.SpawnWorkerParams{
			SessionID:       sid,
			Actor:           agent,
			Name:            strings.TrimPrefix(strings.TrimSpace(argString(args, "name")), "@"),
			Role:            argString(args, "role"),
			Driver:          argString(args, "driver"),
			Model:           argString(args, "model"),
			WorkspaceMode:   argString(args, "workspace"),
			Brief:           argString(args, "brief"),
			TTL:             argString(args, "ttl"),
			PrimaryRepo:     strings.TrimSpace(argString(args, "primary_repo")),
			RemotePeer:      strings.TrimSpace(argString(args, "peer", "remote_peer")),
			Lifecycle:       strings.TrimSpace(argString(args, "lifecycle")),
			ScopePath:       strings.TrimSpace(argString(args, "scope_path")),
			Wait:            argBool(args, "wait", false),
			WaitTimeoutSecs: waitTimeout,
		}, &res)
		return res, err

	case "hive_worker_retire":
		sid, agent, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		var m store.Member
		err = s.client.Call(ctx, "worker.retire", daemon.RetireWorkerParams{
			SessionID:     sid,
			Actor:         agent,
			Name:          strings.TrimPrefix(strings.TrimSpace(argString(args, "name")), "@"),
			CleanWorktree: argBool(args, "clean_worktree", true),
			Force:         argBool(args, "force", false),
		}, &m)
		return m, err

	case "hive_atlas_read":
		sid, _, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		var doc memory.AtlasDoc
		err = s.client.Call(ctx, "atlas.read", daemon.AtlasReadParams{
			SessionID: sid,
		}, &doc)
		return doc, err

	case "hive_atlas_build":
		sid, _, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		var doc memory.AtlasDoc
		err = s.client.Call(ctx, "atlas.build", daemon.AtlasBuildParams{
			SessionID: sid,
			Deep:      argBool(args, "deep", false),
			Async:     argBool(args, "async", true),
		}, &doc)
		return doc, err

	case "hive_memory_read":
		sid, _, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		var doc memory.MemoryDoc
		err = s.client.Call(ctx, "memory.read", daemon.MemoryReadParams{
			SessionID: sid,
		}, &doc)
		return doc, err

	case "hive_memory_write":
		sid, _, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		mode := strings.ToLower(strings.TrimSpace(argString(args, "mode")))
		content := argString(args, "content")
		title := argString(args, "title")
		summary := argString(args, "summary")
		if mode == "" && content == "" && (strings.TrimSpace(title) != "" || strings.TrimSpace(summary) != "") {
			mode = "append"
		}
		var expPtr *int
		if v, ok := argInt(args, "expected_version"); ok {
			exp := v
			expPtr = &exp
		}
		var doc memory.MemoryDoc
		err = s.client.Call(ctx, "memory.write", daemon.MemoryWriteParams{
			SessionID:       sid,
			Content:         content,
			ExpectedVersion: expPtr,
			Mode:            mode,
			Title:           title,
			Summary:         summary,
		}, &doc)
		return doc, err

	case "hive_wait_external":
		sid, agent, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		cmdExpr := strings.TrimSpace(argString(args, "cmd", "expr"))
		if cmdExpr == "" {
			return nil, fmt.Errorf("hive_wait_external 需要提供非空 cmd 探测命令")
		}
		wakeMember := strings.TrimPrefix(strings.TrimSpace(argString(args, "wake_member")), "@")
		if wakeMember == "" {
			wakeMember = agent
		}
		if wakeMember == "" {
			wakeMember = "coord"
		}
		intervalSecs := 15
		if v, ok := argInt(args, "interval_secs"); ok && v > 0 {
			intervalSecs = v
		}
		timeoutSecs := 3600
		if v, ok := argInt(args, "timeout_secs"); ok && v >= 0 {
			timeoutSecs = v
		}
		maxRuns := 1
		repeat := argBool(args, "repeat", false)
		if v, ok := argInt(args, "max_runs"); ok {
			if v <= 0 {
				repeat = true
				maxRuns = 0
			} else {
				maxRuns = v
			}
		}
		var trg store.Trigger
		err = s.client.Call(ctx, "trigger.add", daemon.TriggerAddParams{
			SessionID:    sid,
			Kind:         "condition",
			Name:         strings.TrimSpace(argString(args, "name")),
			Expr:         cmdExpr,
			IntervalSecs: intervalSecs,
			TimeoutSecs:  timeoutSecs,
			WakeMember:   wakeMember,
			WakePrompt:   strings.TrimSpace(argString(args, "wake_prompt", "prompt")),
			MaxRuns:      maxRuns,
			Repeat:       repeat,
		}, &trg)
		return trg, err

	case "hive_trigger_cron":
		sid, agent, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		expr := strings.TrimSpace(argString(args, "expr"))
		if expr == "" {
			return nil, fmt.Errorf("hive_trigger_cron 需要提供非空 expr（如 \"*/5 * * * *\" 或 \"@every 5m\"）")
		}
		wakeMember := strings.TrimPrefix(strings.TrimSpace(argString(args, "wake_member")), "@")
		if wakeMember == "" {
			wakeMember = agent
		}
		if wakeMember == "" {
			wakeMember = "coord"
		}
		maxRuns := 0
		if v, ok := argInt(args, "max_runs"); ok && v >= 0 {
			maxRuns = v
		}
		timeoutSecs := 0
		if v, ok := argInt(args, "timeout_secs"); ok && v >= 0 {
			timeoutSecs = v
		}
		var trg store.Trigger
		err = s.client.Call(ctx, "trigger.add", daemon.TriggerAddParams{
			SessionID:   sid,
			Kind:        "cron",
			Name:        strings.TrimSpace(argString(args, "name")),
			Expr:        expr,
			TimeoutSecs: timeoutSecs,
			WakeMember:  wakeMember,
			WakePrompt:  strings.TrimSpace(argString(args, "wake_prompt", "prompt")),
			MaxRuns:     maxRuns,
		}, &trg)
		return trg, err

	case "hive_trigger_list":
		sid, _, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		var list []store.Trigger
		err = s.client.Call(ctx, "trigger.list", daemon.TriggerListParams{
			SessionID: sid,
			Status:    strings.TrimSpace(argString(args, "status")),
		}, &list)
		return list, err

	case "hive_trigger_cancel":
		sid, _, err := s.resolveIdentity(ctx, args)
		if err != nil {
			return nil, err
		}
		triggerID := strings.TrimSpace(argString(args, "trigger_id"))
		if triggerID == "" {
			return nil, fmt.Errorf("hive_trigger_cancel 需要提供 trigger_id")
		}
		var trg store.Trigger
		err = s.client.Call(ctx, "trigger.cancel", daemon.TriggerCancelParams{
			SessionID: sid,
			TriggerID: triggerID,
		}, &trg)
		return trg, err

	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

func toolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "hive_checkin",
			"description": "校验一次性 checkin_token，将当前原生 agy/codex 会话 ID 与指定 Hive Session 成员建立 1:1 强绑定。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id":        map[string]any{"type": "string", "description": "目标 Hive Session ID"},
					"agent":             map[string]any{"type": "string", "description": "成员名称（通常为 coord）"},
					"checkin_token":     map[string]any{"type": "string", "description": "创建 Session 时生成的一次性签到令牌"},
					"native_session_id": map[string]any{"type": "string", "description": "原生 conversation_id / thread_id"},
				},
				"required": []string{"session_id", "agent", "checkin_token"},
			},
		},
		{
			"name":        "hive_status",
			"description": "查看当前 Hive Session 的全局态势、写锁归属、成员状态与最近 5 条留言板动态。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{"type": "string", "description": "可选：显式指定 Hive Session ID 或别名"},
				},
			},
		},
		{
			"name":        "hive_read",
			"description": "按游标增量读取当前 Hive Session 留言板帖子（默认截断超 4000 字长文）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{"type": "string"},
					"agent":      map[string]any{"type": "string", "description": "按该成员 last_read_seq 增量读"},
					"since_seq":  map[string]any{"type": "integer", "description": "从该楼层之后读取（不传按 agent 游标读，0 表示从头读）"},
					"limit":      map[string]any{"type": "integer", "description": "最多返回条数，默认 20"},
					"mark_read":  map[string]any{"type": "boolean", "description": "是否推进 agent 的 last_read_seq 游标"},
					"full_body":  map[string]any{"type": "boolean", "description": "是否返回未截断全文"},
				},
			},
		},
		{
			"name":        "hive_post",
			"description": "向当前 Hive Session 留言板发帖并原子同步写锁、门控校验（PATCH 支持单/多仓 Git 或写作文档门控）、DAG 线程完成推进、静默进展贴与人类决策卡。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id":         map[string]any{"type": "string"},
					"agent":              map[string]any{"type": "string", "description": "发帖者名称"},
					"type":               map[string]any{"type": "string", "enum": []string{"BRIEF", "PATCH", "REVIEW", "TELEMETRY", "DECISION", "QUESTION", "HUMAN_STEER", "SYSTEM_ALERT", "PROGRESS", "REPORT"}},
					"mentions":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"title":              map[string]any{"type": "string"},
					"body":               map[string]any{"type": "string"},
					"lock_to":            map[string]any{"type": "string", "description": "写锁移交目标成员，或 keep"},
					"lock_repo":          map[string]any{"type": "string", "description": "可选：多仓场景指定写锁归属子仓名或路径（留空默认取发帖者 primary_repo 或主仓）"},
					"verdict":            map[string]any{"type": "string"},
					"commit_sha":         map[string]any{"type": "string"},
					"commits":            map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "可选：多仓 PATCH 提交映射 {repo: sha}"},
					"silent":             map[string]any{"type": "boolean", "description": "静默进展贴：正常落库和广播但不唤醒下游（PROGRESS 默认 true）"},
					"ask":                map[string]any{"type": "string", "description": "可选：结构化人类决策卡问题标题"},
					"options":            map[string]any{"type": "array", "description": "可选：决策卡选项列表", "items": map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}, "label": map[string]any{"type": "string"}, "description": map[string]any{"type": "string"}, "recommended": map[string]any{"type": "boolean"}}}},
					"complete_thread_id": map[string]any{"type": "string", "description": "可选：声明完成的 Plan DAG 线程 ID，自动解锁下游依赖线程"},
					"untrusted_source":   map[string]any{"type": "string", "description": "可选：标注外部不可信来源"},
					"phase":              map[string]any{"type": "string"},
				},
				"required": []string{"type", "title", "body"},
			},
		},
		{
			"name":        "hive_plan_update",
			"description": "（仅 @coord）更新当前 Hive Session 的结构化全局计划 plan_json（支持 DAG 依赖 deps 与产出物 deliverable），强制检测环依赖并实时同步至看板。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{"type": "string"},
					"agent":      map[string]any{"type": "string"},
					"goal_title": map[string]any{"type": "string"},
					"goal_line":  map[string]any{"type": "string"},
					"tasks":      map[string]any{"type": "object"},
					"threads": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"id":          map[string]any{"type": "string"},
								"name":        map[string]any{"type": "string"},
								"owner":       map[string]any{"type": "string"},
								"status":      map[string]any{"type": "string"},
								"summary":     map[string]any{"type": "string"},
								"deps":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
								"deliverable": map[string]any{"type": "string"},
								"commit_sha":  map[string]any{"type": "string"},
								"post_seq":    map[string]any{"type": "integer"},
							},
						},
					},
				},
				"required": []string{"goal_title"},
			},
		},
		{
			"name":        "hive_lock_transfer",
			"description": "（@coord 或当前持锁人）在 worker 与 verifier 之间防死锁调拨代码写锁（支持多仓 repo_root），严禁将锁赋予 coord 或 monitor。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{"type": "string"},
					"agent":      map[string]any{"type": "string"},
					"to_member":  map[string]any{"type": "string"},
					"repo_root":  map[string]any{"type": "string", "description": "可选：多仓场景下指定子仓名称或路径（留空默认主仓）"},
					"reason":     map[string]any{"type": "string"},
				},
				"required": []string{"to_member"},
			},
		},
		{
			"name":        "hive_worker_spawn",
			"description": "（@coord 或 Solo 主控）按需动态孵化子 Worker（支持多仓 primary_repo、普通目录 scoped_dir、即用即毁 lifecycle=ephemeral 与远端 peer；自动初始化工作区、发首条 BRIEF 并唤醒执行）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id":   map[string]any{"type": "string"},
					"agent":        map[string]any{"type": "string"},
					"name":         map[string]any{"type": "string"},
					"role":         map[string]any{"type": "string", "enum": []string{"worker", "verifier", "monitor"}},
					"driver":       map[string]any{"type": "string", "enum": []string{"agy", "codex", "claude", "gemini", "opencode", "acp"}},
					"model":        map[string]any{"type": "string"},
					"workspace":    map[string]any{"type": "string", "enum": []string{"worktree", "scoped_dir", "inherit", "readonly"}},
					"lifecycle":    map[string]any{"type": "string", "enum": []string{"ephemeral", "persistent"}, "description": "ephemeral=一次性任务完成发 REPORT/PATCH 后自动退役释放配额（Solo 默认）；persistent=常驻待命"},
					"scope_path":   map[string]any{"type": "string", "description": "可选：搭配 workspace=scoped_dir 指定相对子文件夹路径（原生支持非 Git 普通目录隔离）"},
					"primary_repo": map[string]any{"type": "string", "description": "可选：多仓场景下该成员主攻子仓名称或路径"},
					"peer":         map[string]any{"type": "string", "description": "可选：远端协作节点名称"},
					"brief":             map[string]any{"type": "string"},
					"ttl":               map[string]any{"type": "string", "description": "仅对 lifecycle=ephemeral 临时成员生效的自动回收 TTL（如 20m / 2h）；persistent 常驻成员永不过期并自动忽略此参数"},
					"wait":              map[string]any{"type": "boolean", "description": "设为 true 时同步阻塞等待该临时 Worker 执行完毕并直接返回其 deliverables 汇报帖（适合 Plan Mode 或单轮并行扇出多个探针）"},
					"wait_timeout_secs": map[string]any{"type": "integer", "description": "wait=true 时的最大等待秒数（默认 300，上限 1800）"},
				},
				"required": []string{"name", "role", "driver", "workspace", "brief"},
			},
		},
		{
			"name":        "hive_atlas_read",
			"description": "读取当前项目的工作区拓扑图谱（.hive/ATLAS.md），快速了解多仓/多目录结构、技术栈、文档指针与构建入口。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{"type": "string", "description": "可选：目标 Hive Session ID"},
				},
			},
		},
		{
			"name":        "hive_atlas_build",
			"description": "扫描并构建/刷新当前项目的工作区拓扑图谱（L0 零 Token 瞬时扫描；deep=true 时可选异步提炼 L1 语义关系）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{"type": "string", "description": "可选：目标 Hive Session ID"},
					"deep":       map[string]any{"type": "boolean", "description": "是否在 L0 之后执行 L1 跨模块语义提炼"},
					"async":      map[string]any{"type": "boolean", "description": "L1 语义提炼是否在后台异步运行（默认 true）"},
				},
			},
		},
		{
			"name":        "hive_worker_retire",
			"description": "（仅 @coord）安全退役指定非 coord 成员，校验无未合并提交后清理其隔离 Worktree 并标为 killed。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id":     map[string]any{"type": "string"},
					"agent":          map[string]any{"type": "string"},
					"name":           map[string]any{"type": "string"},
					"clean_worktree": map[string]any{"type": "boolean"},
					"force":          map[string]any{"type": "boolean"},
				},
				"required": []string{"name"},
			},
		},
		{
			"name":        "hive_memory_read",
			"description": "读取当前 Hive Session 所属项目的长期记忆库（.hive/MEMORY.md）及其乐观锁版本号。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{"type": "string", "description": "可选：目标 Hive Session ID"},
				},
			},
		},
		{
			"name":        "hive_memory_write",
			"description": "写入或追加项目长期记忆库（.hive/MEMORY.md，16 KiB 有界自动淘汰 + 乐观锁 expected_version 防并发覆盖）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id":       map[string]any{"type": "string", "description": "可选：目标 Hive Session ID"},
					"mode":             map[string]any{"type": "string", "enum": []string{"set", "append"}, "description": "写入模式：append 追加经验条目，set 全量乐观锁覆盖"},
					"content":          map[string]any{"type": "string", "description": "set 模式的完整正文（或 append 模式的摘要回退）"},
					"expected_version": map[string]any{"type": "integer", "description": "set 模式乐观锁期望版本号（0=仅新建，N=匹配当前版本，-1=强制覆盖）"},
					"title":            map[string]any{"type": "string", "description": "append 模式的记忆条目标题"},
					"summary":          map[string]any{"type": "string", "description": "append 模式的记忆条目正文"},
				},
			},
		},
		{
			"name":        "hive_wait_external",
			"description": "注册内核轻量条件触发器：由 hived 低频轮询执行探测命令（0 Token），退出码为 0 时自动发帖并唤醒目标成员，超时自动发出回查告警。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id":    map[string]any{"type": "string"},
					"agent":         map[string]any{"type": "string"},
					"cmd":           map[string]any{"type": "string", "description": "条件探测命令（在仓库根目录执行，退出码 0 触发）"},
					"name":          map[string]any{"type": "string", "description": "可选：触发器名称"},
					"interval_secs": map[string]any{"type": "integer", "description": "轮询间隔秒数（默认 15）"},
					"timeout_secs":  map[string]any{"type": "integer", "description": "超时告警秒数（默认 3600，0=不超时）"},
					"wake_member":   map[string]any{"type": "string", "description": "条件满足时唤醒的目标成员（默认当前 agent 或 coord）"},
					"wake_prompt":   map[string]any{"type": "string", "description": "唤醒时附带的说明或提示词"},
					"max_runs":      map[string]any{"type": "integer", "description": "最大触发次数（默认 1=单次触发；0=持续监测直至取消或超时）"},
					"repeat":        map[string]any{"type": "boolean", "description": "是否持续监测（true 等价于 max_runs=0，触发后继续按 interval_secs 轮询）"},
				},
				"required": []string{"cmd"},
			},
		},
		{
			"name":        "hive_trigger_cron",
			"description": "注册内核定时巡检触发器（支持标准 5 段 Cron 及 @every/@hourly/@daily），到点自动发帖并唤醒指定成员。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id":   map[string]any{"type": "string"},
					"agent":        map[string]any{"type": "string"},
					"expr":         map[string]any{"type": "string", "description": "Cron 表达式（如 */5 * * * * 或 @every 10m）"},
					"name":         map[string]any{"type": "string", "description": "可选：触发器名称"},
					"wake_member":  map[string]any{"type": "string", "description": "到点唤醒的目标成员（默认当前 agent 或 coord）"},
					"wake_prompt":  map[string]any{"type": "string", "description": "定时巡检提示词"},
					"max_runs":     map[string]any{"type": "integer", "description": "最大触发次数（0=不限）"},
					"timeout_secs": map[string]any{"type": "integer", "description": "可选有效期秒数（0=不限）"},
				},
				"required": []string{"expr"},
			},
		},
		{
			"name":        "hive_trigger_list",
			"description": "列出当前 Hive Session 内的轻量触发器（仅限当前隔离 Session，禁止跨会话查询）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{"type": "string"},
					"status":     map[string]any{"type": "string", "enum": []string{"active", "fired", "expired", "cancelled"}, "description": "可选：按状态筛选"},
				},
			},
		},
		{
			"name":        "hive_trigger_cancel",
			"description": "取消当前 Hive Session 内指定 ID 的活跃触发器。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{"type": "string"},
					"trigger_id": map[string]any{"type": "string", "description": "待取消的触发器 ID"},
				},
				"required": []string{"trigger_id"},
			},
		},
	}
}

func argString(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := args[k]; ok && v != nil {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

func argInt(args map[string]any, key string) (int, bool) {
	v, ok := args[key]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case string:
		if i, err := strconv.Atoi(n); err == nil {
			return i, true
		}
	}
	return 0, false
}

func argBool(args map[string]any, key string, def bool) bool {
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return def
}

func argStringSlice(args map[string]any, key string) []string {
	v, ok := args[key]
	if !ok || v == nil {
		return nil
	}
	switch arr := v.(type) {
	case []any:
		var out []string
		for _, item := range arr {
			if s := strings.TrimSpace(fmt.Sprint(item)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return arr
	case string:
		var out []string
		for _, part := range strings.Split(arr, ",") {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
