package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/gate"
	"github.com/wanyakun/hive/internal/mcphub"
	"github.com/wanyakun/hive/internal/memory"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/sysproc"
	"github.com/wanyakun/hive/internal/worktree"
)

var (
	coordMilestoneTypes = map[string]bool{
		"REVIEW":       true,
		"TELEMETRY":    true,
		"DECISION":     true,
		"SYSTEM_ALERT": true,
		"HUMAN_STEER":  true,
		"REPORT":       true,
	}
	coordMilestoneVerdicts = map[string]bool{
		"READY_FOR_HUMAN_GATE":          true,
		"ESCALATE_TO_HUMAN":             true,
		"APPROVED_FOR_ISOLATED_DRY_RUN": true,
		"CHANGES_REQUESTED":             true,
		"TRAFFIC_GATE_BLOCKED":          true,
		"READY_FOR_COORD_APPROVAL":      true,
	}
)

type eventHub struct {
	mu   sync.RWMutex
	subs map[string]map[chan StreamEvent]struct{}
}

func newEventHub() *eventHub {
	return &eventHub{subs: make(map[string]map[chan StreamEvent]struct{})}
}

func (h *eventHub) Subscribe(sessionID string) (chan StreamEvent, func()) {
	ch := make(chan StreamEvent, 32)
	h.mu.Lock()
	if h.subs[sessionID] == nil {
		h.subs[sessionID] = make(map[chan StreamEvent]struct{})
	}
	h.subs[sessionID][ch] = struct{}{}
	h.mu.Unlock()

	cancel := func() {
		h.mu.Lock()
		if m := h.subs[sessionID]; m != nil {
			delete(m, ch)
			if len(m) == 0 {
				delete(h.subs, sessionID)
			}
		}
		h.mu.Unlock()
	}
	return ch, cancel
}

func (h *eventHub) Publish(ev StreamEvent) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subs[ev.SessionID] {
		select {
		case ch <- ev:
		default:
			// Drop oldest if slow consumer overflows buffer, then enqueue latest.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- ev:
			default:
			}
		}
	}
}

// Server is the local global hived microkernel daemon listening on Unix Domain Socket.
type Server struct {
	paths      config.HomePaths
	store      *store.Store
	hub        *eventHub
	scheduler  *Scheduler
	termBridge *TerminalBridge
	waker      *CoordWaker
	mcpHub     *mcphub.Hub
	startedAt  int64

	ln       net.Listener
	runCtx   context.Context
	cancel   context.CancelFunc
	doneCh   chan struct{}
	wg       sync.WaitGroup
	stopOnce sync.Once

	guardMu            sync.RWMutex
	footprintInspector func(pid int) int64
	swapInspector      func() int64
	diskInspector      func(path string) float64
	lowDiskAlertedAt   map[string]int64

	atlasMu       sync.Mutex
	atlasBuilding map[string]bool

	waitersMu     sync.Mutex
	activeWaiters map[string]int
}

func NewServer(paths config.HomePaths, st *store.Store) *Server {
	s := &Server{
		paths:            paths,
		store:            st,
		hub:              newEventHub(),
		termBridge:       newTerminalBridge(),
		waker:            NewCoordWaker(),
		mcpHub:           mcphub.NewHub(paths.Root, ""),
		startedAt:        time.Now().Unix(),
		doneCh:           make(chan struct{}),
		lowDiskAlertedAt: make(map[string]int64),
	}
	s.scheduler = newScheduler(s)
	return s
}

// SetResourceInspectors overrides the L0 footprint / free-disk probes (for deterministic offline tests).
func (s *Server) SetResourceInspectors(footprintFn func(pid int) int64, diskFn func(path string) float64) {
	s.guardMu.Lock()
	s.footprintInspector = footprintFn
	s.diskInspector = diskFn
	s.guardMu.Unlock()
}

// SetFullResourceInspectors overrides all three L0 probes (footprint, system swap, free disk) for deterministic offline tests.
func (s *Server) SetFullResourceInspectors(
	footprintFn func(pid int) int64,
	swapFn func() int64,
	diskFn func(path string) float64,
) {
	s.guardMu.Lock()
	s.footprintInspector = footprintFn
	s.swapInspector = swapFn
	s.diskInspector = diskFn
	s.guardMu.Unlock()
}

func (s *Server) inspectProcessTreeFootprintMB(pid int) int64 {
	s.guardMu.RLock()
	fn := s.footprintInspector
	s.guardMu.RUnlock()
	if fn != nil {
		return fn(pid)
	}
	return sysproc.InspectProcessTreeFootprintMB(pid)
}

func (s *Server) inspectSystemSwapMB() int64 {
	s.guardMu.RLock()
	fn := s.swapInspector
	s.guardMu.RUnlock()
	if fn != nil {
		return fn()
	}
	return sysproc.InspectSystemSwapMB()
}

func (s *Server) inspectFreeDiskGB(path string) float64 {
	s.guardMu.RLock()
	fn := s.diskInspector
	s.guardMu.RUnlock()
	if fn != nil {
		return fn(path)
	}
	return sysproc.InspectFreeDiskGB(path)
}

func (s *Server) shouldEmitLowDiskAlert(sessionID string, nowUnix int64) bool {
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	if s.lowDiskAlertedAt == nil {
		s.lowDiskAlertedAt = make(map[string]int64)
	}
	if prev, ok := s.lowDiskAlertedAt[sessionID]; ok && nowUnix-prev < 60 {
		return false
	}
	s.lowDiskAlertedAt[sessionID] = nowUnix
	return true
}

// SetAutoDispatch enables or disables automatic headless turn dispatch (useful in protocol-only tests).
func (s *Server) SetAutoDispatch(enabled bool) {
	s.scheduler.SetEnabled(enabled)
}

// SetDrivers overrides the headless driver implementations (e.g. injecting test fakes).
func (s *Server) SetDrivers(drivers map[string]driver.Driver) {
	s.scheduler.SetDrivers(drivers)
}

// SetCoordWaker overrides the native @coord waker (e.g. capturing codex queue invocations in tests).
func (s *Server) SetCoordWaker(w *CoordWaker) {
	s.waker = w
}

func (s *Server) baseCtx() context.Context {
	if s.runCtx != nil {
		return s.runCtx
	}
	return context.Background()
}

// Done returns a channel that is closed after Stop completes.
func (s *Server) Done() <-chan struct{} {
	return s.doneCh
}

// Start binds the local IPC listener (Unix Socket on macOS/Linux, loopback endpoint on Windows) and begins accepting connections.
func (s *Server) Start(ctx context.Context) error {
	ln, _, err := listenDaemon(s.paths)
	if err != nil {
		return err
	}
	_ = os.WriteFile(s.paths.PIDPath, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)

	runCtx, cancel := context.WithCancel(ctx)
	s.ln = ln
	s.runCtx = runCtx
	s.cancel = cancel

	// Self-heal any legacy persisted `attached` rows so human terminal inspection never blocks future task wakeups.
	_, _ = s.store.MigrateLegacyAttachedStates(runCtx)

	// Start lightweight kernel trigger engine (condition/cron) and optional authenticated inbound webhook bridge.
	s.startTriggerAndBridge(runCtx)

	// Start local loopback authenticated HTTP proxy for shared MCP processes and secret-isolated remote MCPs.
	if s.mcpHub != nil {
		_ = s.mcpHub.Start()
	}

	// Start L0 deterministic watchdog loop (0 tokens, 2s cadence for fast OOM & disk circuit breaking).
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case now := <-ticker.C:
				s.RunWatchdogTick(runCtx, now)
			}
		}
	}()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				select {
				case <-runCtx.Done():
					return
				default:
					if errors.Is(err, net.ErrClosed) {
						return
					}
					continue
				}
			}
			s.wg.Add(1)
			go func(c net.Conn) {
				defer s.wg.Done()
				s.handleConn(runCtx, c)
			}(conn)
		}
	}()
	return nil
}

// Stop gracefully closes the Unix listener, cancels active headless turns, waits for handlers, and cleans socket/PID files.
func (s *Server) Stop() {
	s.stopOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		s.stopTriggerAndBridge()
		if s.scheduler != nil {
			s.scheduler.CancelAllAndWait()
		}
		if s.mcpHub != nil {
			s.mcpHub.Stop()
		}
		if s.ln != nil {
			_ = s.ln.Close()
		}
		s.wg.Wait()
		cleanupDaemonEndpoint(s.paths)
		_ = os.Remove(s.paths.PIDPath)
		close(s.doneCh)
	})
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	scanner := bufio.NewScanner(conn)
	// Allow up to 16 MiB per JSON RPC frame (supports large historical board imports/reads).
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	enc := json.NewEncoder(conn)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req RPCRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(RPCResponse{
				OK:    false,
				Error: &RPCError{Code: "INVALID_JSON", Message: err.Error()},
			})
			continue
		}
		if req.Method == "events.subscribe" {
			s.handleSubscribe(ctx, req, enc)
			return
		}
		if req.Method == "worker.terminal_bridge" {
			s.handleTerminalBridge(ctx, conn, req, enc)
			return
		}
		if req.Method == "daemon.stop" {
			_ = enc.Encode(RPCResponse{ID: req.ID, OK: true})
			go func() {
				time.Sleep(20 * time.Millisecond)
				s.Stop()
			}()
			return
		}
		resp := s.dispatch(ctx, req)
		if err := enc.Encode(resp); err != nil {
			return
		}
	}
}

func (s *Server) handleSubscribe(ctx context.Context, req RPCRequest, enc *json.Encoder) {
	var p SubscribeParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		_ = enc.Encode(RPCResponse{ID: req.ID, OK: false, Error: &RPCError{Code: "BAD_PARAMS", Message: err.Error()}})
		return
	}
	if _, err := s.store.GetSession(ctx, p.SessionID); err != nil {
		_ = enc.Encode(errResp(req.ID, err))
		return
	}
	ch, cancel := s.hub.Subscribe(p.SessionID)
	defer cancel()

	// Send initial OK ack frame before streaming StreamEvent frames.
	if err := enc.Encode(RPCResponse{ID: req.ID, OK: true}); err != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-ch:
			if err := enc.Encode(ev); err != nil {
				return
			}
		}
	}
}

func (s *Server) handleTerminalBridge(ctx context.Context, conn net.Conn, req RPCRequest, enc *json.Encoder) {
	var p TerminalBridgeParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		_ = enc.Encode(RPCResponse{ID: req.ID, OK: false, Error: &RPCError{Code: "BAD_PARAMS", Message: err.Error()}})
		return
	}
	p.SessionID = strings.TrimSpace(p.SessionID)
	p.MemberName = strings.TrimPrefix(strings.TrimSpace(p.MemberName), "@")
	if p.SessionID == "" || p.MemberName == "" {
		_ = enc.Encode(RPCResponse{ID: req.ID, OK: false, Error: &RPCError{Code: "BAD_PARAMS", Message: "session_id and member_name are required"}})
		return
	}
	mem, err := s.store.GetMember(ctx, p.SessionID, p.MemberName)
	if err != nil {
		_ = enc.Encode(errResp(req.ID, err))
		return
	}

	_, wakeCh, unregister := s.termBridge.Register(p.SessionID, mem.Name, p.Source, p.PID)
	publishPresence := func(summary string) {
		if latest, lerr := s.store.GetMember(context.Background(), p.SessionID, mem.Name); lerr == nil {
			latest.LiveTerminals = s.termBridge.Count(p.SessionID, mem.Name)
			s.hub.Publish(StreamEvent{
				SessionID:  p.SessionID,
				Kind:       "member",
				TS:         time.Now().Unix(),
				Summary:    summary,
				MemberName: latest.Name,
				Member:     latest,
			})
		}
	}
	defer func() {
		unregister()
		publishPresence(fmt.Sprintf("@%s 交互终端已关闭（后台托管继续待命）", mem.Name))
	}()

	if err := enc.Encode(RPCResponse{ID: req.ID, OK: true}); err != nil {
		return
	}
	publishPresence(fmt.Sprintf("@%s 交互终端已上线（共驾模式，不打断自动唤醒）", mem.Name))

	// Detect remote EOF / process exit in <1ms so LiveTerminals cleans up immediately.
	clientGone := make(chan struct{})
	go func() {
		defer close(clientGone)
		var buf [1]byte
		for {
			if _, rerr := conn.Read(buf[:]); rerr != nil {
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-clientGone:
			return
		case ev, ok := <-wakeCh:
			if !ok {
				return
			}
			if err := enc.Encode(ev); err != nil {
				return
			}
		}
	}
}

func (s *Server) dispatch(ctx context.Context, req RPCRequest) RPCResponse {
	switch req.Method {
	case "daemon.ping":
		return okResp(req.ID, PingResult{
			PID:        os.Getpid(),
			SocketPath: s.paths.SocketPath,
			DBPath:     s.paths.DBPath,
			StartedAt:  s.startedAt,
		})

	case "session.create":
		var p CreateSessionParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		repoRoot, err := worktree.ResolveRepoRoot(p.RepoRoot)
		if err != nil {
			return errResp(req.ID, err)
		}
		cfg, err := config.LoadRepoConfig(repoRoot)
		if err != nil {
			return errResp(req.ID, err)
		}
		coordDriver := p.CoordDriver
		if coordDriver == "" {
			coordDriver = cfg.Coordinator.Driver
		}
		coordModel := p.CoordModel
		if coordModel == "" {
			coordModel = cfg.Coordinator.Model
		}
		phase := p.Phase
		if phase == "" {
			phase = cfg.Swarm.DefaultPhase
		}
		createIn := store.CreateSessionInput{
			Name:        p.Name,
			RepoRoot:    repoRoot,
			Mode:        p.Mode,
			Governance:  p.Governance,
			SubRepos:    p.SubRepos,
			Phase:       phase,
			CoordDriver: coordDriver,
			CoordModel:  coordModel,
			Templates:   cfg.RosterTemplate,
			Empty:       p.Empty,
		}
		if strings.TrimSpace(p.Template) != "" {
			if _, terr := s.applyTemplateToCreateSession(ctx, repoRoot, p.Template, &createIn); terr != nil {
				return memoryErrResp(req.ID, terr)
			}
		}
		if p.HasRoster && !strings.EqualFold(strings.TrimSpace(createIn.Mode), "solo") {
			if len(p.Members) == 0 {
				createIn.Templates = nil
				createIn.Empty = true
			} else {
				presetByName := make(map[string]config.MemberTemplate, len(createIn.Templates))
				for _, pt := range createIn.Templates {
					presetByName[strings.ToLower(strings.TrimSpace(pt.Name))] = pt
				}
				seenNames := map[string]bool{"coord": true, "human": true, "system": true}
				roster := make([]config.MemberTemplate, 0, len(p.Members))
				for _, rm := range p.Members {
					name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rm.Name), "@"))
					if name == "" {
						return badParams(req.ID, fmt.Errorf("自定义团队角色名称不能为空"))
					}
					lower := strings.ToLower(name)
					if seenNames[lower] {
						return badParams(req.ID, fmt.Errorf("角色名称 %q 重复或为系统保留名", name))
					}
					seenNames[lower] = true

					base := presetByName[lower]
					role := strings.ToLower(strings.TrimSpace(rm.Role))
					if role == "" {
						role = strings.ToLower(strings.TrimSpace(base.Role))
					}
					if role == "" {
						role = "worker"
					}
					drv := strings.ToLower(strings.TrimSpace(rm.Driver))
					if drv == "" {
						drv = strings.ToLower(strings.TrimSpace(base.Driver))
					}
					if drv == "" {
						drv = coordDriver
					}
					ws := strings.ToLower(strings.TrimSpace(rm.Workspace))
					if ws == "" {
						ws = strings.ToLower(strings.TrimSpace(base.Workspace))
					}
					if ws == "" {
						if role == "monitor" {
							ws = "readonly"
						} else {
							ws = "inherit"
						}
					}
					priRepo := strings.TrimSpace(rm.PrimaryRepo)
					if priRepo == "" {
						priRepo = strings.TrimSpace(base.PrimaryRepo)
					}
					scopePath := strings.TrimSpace(rm.ScopePath)
					if scopePath == "" {
						scopePath = strings.TrimSpace(base.ScopePath)
					}
					lifecycle := strings.ToLower(strings.TrimSpace(rm.Lifecycle))
					if lifecycle == "" {
						lifecycle = strings.ToLower(strings.TrimSpace(base.Lifecycle))
					}
					roster = append(roster, config.MemberTemplate{
						Name:        name,
						Role:        role,
						Driver:      drv,
						Model:       strings.TrimSpace(rm.Model),
						Workspace:   ws,
						PrimaryRepo: priRepo,
						ScopePath:   scopePath,
						Lifecycle:   lifecycle,
					})
				}
				createIn.Templates = roster
				createIn.Empty = false
			}
		}
		res, err := s.store.CreateSession(ctx, createIn)
		if err != nil {
			return errResp(req.ID, err)
		}
		// Prepare optional sub-repository branch/worktree isolation when multi-repo children are attached.
		if len(p.SubRepos) > 0 {
			prepared, prepErr := worktree.PrepareSubRepos(s.paths.Root, res.Session.ID, res.Session.Name, p.SubRepos)
			if prepErr != nil {
				_ = s.store.DeleteSession(ctx, res.Session.ID)
				return errResp(req.ID, prepErr)
			}
			if uerr := s.store.UpdateSessionSubRepos(ctx, res.Session.ID, prepared); uerr != nil {
				_ = s.store.DeleteSession(ctx, res.Session.ID)
				return errResp(req.ID, uerr)
			}
			res.Session.SubRepos = prepared
		}
		// Provision real git worktrees or scoped subdirectories for initial template members.
		for i := range res.Members {
			m := &res.Members[i]
			if m.WorkspaceMode == "scoped_dir" {
				scopeDir := gate.ResolveMemberRepoWorkDir(&res.Session, m, "")
				if scopeDir != "" {
					_ = os.MkdirAll(scopeDir, 0o755)
				}
				continue
			}
			if m.WorkspaceMode == "worktree" && worktree.IsGitRepo(repoRoot) {
				wtPath, br, wtErr := s.createWorktreeWithSharedDirs(repoRoot, res.Session.ID, res.Session.Name, m.Name, cfg.Worktree.SharedDirs)
				if wtErr != nil {
					// Roll back created worktrees & session to avoid partial orphan state.
					for j := 0; j < i; j++ {
						if res.Members[j].WorktreePath != "" {
							_ = worktree.Remove(repoRoot, res.Members[j].WorktreePath, res.Members[j].BranchName, true)
						}
					}
					for _, sr := range res.Session.SubRepos {
						if sr.EffectivePath != "" && worktree.IsManagedWorktreePath(s.paths.Root, sr.EffectivePath) {
							_ = worktree.Remove(sr.Path, sr.EffectivePath, sr.TargetBranch, true)
						}
					}
					_ = s.store.DeleteSession(ctx, res.Session.ID)
					return errResp(req.ID, wtErr)
				}
				if err := s.store.SetMemberWorktree(ctx, res.Session.ID, m.Name, wtPath, br); err != nil {
					return errResp(req.ID, err)
				}
				m.WorktreePath = wtPath
				m.BranchName = br
			}
		}
		// Ensure existing/legacy projects and derived worktrees automatically inherit shared caches
		// (.venv, venv, node_modules, .env*), outer AGENTS.md/CLAUDE.md entry, and an L0 ATLAS.md
		// before the Solo/Team CLI opens its first turn (< 150ms, zero tokens, zero git pollution).
		_, _ = worktree.BackfillExistingWorkspaceHeritage(repoRoot, res.Session.SubRepos, cfg.Worktree.SharedDirs)
		if _, serr := os.Stat(memory.AtlasPath(repoRoot)); os.IsNotExist(serr) {
			_, _ = memory.BuildL0Atlas(repoRoot, res.Session.SubRepos)
		}
		return okResp(req.ID, res)

	case "worktree.scan_children":
		var p ScanChildrenParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		children, err := worktree.ScanChildRepos(p.Dir)
		if err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, children)

	case "worktree.inspect_branches":
		var p InspectRepoBranchesParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		infos, err := worktree.InspectRepoBranches(p.Dirs, p.FetchRemote)
		if err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, infos)

	case "worktree.create_project":
		var p CreateWorktreeProjectParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		plans := make([]worktree.RepoWorktreePlan, 0, len(p.Repos))
		for _, r := range p.Repos {
			plans = append(plans, worktree.RepoWorktreePlan{
				Name:         r.Name,
				SourcePath:   r.SourcePath,
				Action:       r.Action,
				BaseRef:      r.BaseRef,
				TargetBranch: r.TargetBranch,
			})
		}
		sharedDirs := p.SharedDirs
		if len(sharedDirs) == 0 && p.LinkShared {
			cfgRoot := p.ParentDir
			if len(plans) > 0 && plans[0].SourcePath != "" {
				cfgRoot = plans[0].SourcePath
			}
			if cfg, cerr := config.LoadRepoConfig(cfgRoot); cerr == nil && len(cfg.Worktree.SharedDirs) > 0 {
				sharedDirs = cfg.Worktree.SharedDirs
			}
		}
		res, err := worktree.CreateWorktreeProject(worktree.CreateWorktreeProjectInput{
			ProjectName:    p.ProjectName,
			ParentDir:      p.ParentDir,
			Repos:          plans,
			InitSubmodules: p.InitSubmodules,
			LinkShared:     p.LinkShared,
			SharedDirs:     sharedDirs,
		})
		if err != nil {
			return errResp(req.ID, err)
		}
		if res.BackfilledSourceAtlas && strings.TrimSpace(res.SourceProjectRoot) != "" {
			s.triggerBackgroundAtlasEnrich(res.SourceProjectRoot, "", nil)
		}
		return okResp(req.ID, res)

	case "session.list":
		var p ListSessionsParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		repoRoot := p.RepoRoot
		if !p.IncludeAll && strings.TrimSpace(repoRoot) != "" {
			if norm, err := worktree.ResolveRepoRoot(repoRoot); err == nil {
				repoRoot = norm
			}
		}
		list, err := s.store.ListSessions(ctx, repoRoot, p.IncludeAll)
		if err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, list)

	case "session.resolve":
		var p ResolveSessionParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		repoRoot := p.RepoRoot
		if strings.TrimSpace(repoRoot) != "" {
			if norm, err := worktree.ResolveWorktreeRoot(repoRoot); err == nil {
				repoRoot = norm
			}
		}
		sess, err := s.store.ResolveSession(ctx, p.Selector, repoRoot)
		if err != nil && errors.Is(err, store.ErrNoActiveSession) && strings.TrimSpace(p.RepoRoot) != "" {
			if mainRoot, merr := worktree.ResolveMainRepoRoot(p.RepoRoot); merr == nil && mainRoot != "" && mainRoot != repoRoot {
				if fallbackSess, ferr := s.store.ResolveSession(ctx, p.Selector, mainRoot); ferr == nil {
					return okResp(req.ID, fallbackSess)
				}
			}
		}
		if err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, sess)

	case "session.status":
		var p SessionIDParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		st, err := s.store.GetSessionStatus(ctx, p.SessionID)
		if err != nil {
			return errResp(req.ID, err)
		}
		for i := range st.Members {
			st.Members[i].LiveTerminals = s.termBridge.Count(p.SessionID, st.Members[i].Name)
		}
		return okResp(req.ID, st)

	case "session.rename":
		var p RenameSessionParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		updated, err := s.store.RenameSession(ctx, p.SessionID, p.Name)
		if err != nil {
			return errResp(req.ID, err)
		}
		s.hub.Publish(StreamEvent{
			SessionID: updated.ID,
			Kind:      "session",
			TS:        time.Now().Unix(),
			Summary:   fmt.Sprintf("会话已重命名为 %s", updated.Name),
		})
		return okResp(req.ID, updated)

	case "session.archive":
		var p SessionIDParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		if members, merr := s.store.ListMembers(ctx, p.SessionID); merr == nil {
			for _, m := range members {
				if m.ActiveTurnPID > 0 {
					_ = sysproc.KillProcessTree(m.ActiveTurnPID)
				}
			}
		}
		s.scheduler.CancelSessionTurns(p.SessionID)
		if err := s.store.ArchiveSession(ctx, p.SessionID); err != nil {
			return errResp(req.ID, err)
		}
		respPayload := map[string]any{"archived": p.SessionID}
		hasMemoryNoteKey := false
		if len(req.Params) > 0 {
			var rawMap map[string]json.RawMessage
			if json.Unmarshal(req.Params, &rawMap) == nil {
				_, hasMemoryNoteKey = rawMap["memory_note"]
			}
		}
		if strings.TrimSpace(p.MemoryNote) != "" || hasMemoryNoteKey {
			memDoc, merr := s.appendArchiveMemory(ctx, p.SessionID, p.MemoryNote)
			if merr != nil {
				return errResp(req.ID, merr)
			}
			if memDoc != nil {
				respPayload["memory_version"] = memDoc.Version
				respPayload["memory_path"] = memDoc.Path
			}
		}
		_ = ExportBoardMarkdown(ctx, s.paths.ArchivesDir, s.store, p.SessionID)
		return okResp(req.ID, respPayload)

	case "session.delete":
		var p SessionIDParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		if existingMembers, merr := s.store.ListMembers(ctx, p.SessionID); merr == nil {
			for _, m := range existingMembers {
				if m.ActiveTurnPID > 0 {
					_ = sysproc.KillProcessTree(m.ActiveTurnPID)
				}
			}
		}
		s.scheduler.CancelSessionTurns(p.SessionID)
		sess, err := s.store.GetSession(ctx, p.SessionID)
		if err != nil {
			return errResp(req.ID, err)
		}
		members, err := s.store.ListMembers(ctx, p.SessionID)
		if err != nil {
			return errResp(req.ID, err)
		}
		// Pre-check only hive-managed worktrees before deleting anything unless --force.
		// External user-owned worktrees (outside ~/.hive/worktrees) are never inspected or deleted.
		if !p.Force {
			for _, m := range members {
				if m.WorktreePath != "" && worktree.IsManagedWorktreePath(s.paths.Root, m.WorktreePath) {
					dirty, unmerged, inspErr := worktree.InspectStatus(sess.RepoRoot, m.WorktreePath, m.BranchName)
					if inspErr != nil {
						return errResp(req.ID, inspErr)
					}
					if dirty {
						return errResp(req.ID, fmt.Errorf("%w: 成员 @%s 工作树 %s 有未提交改动", worktree.ErrDirtyWorktree, m.Name, m.WorktreePath))
					}
					if unmerged > 0 {
						return errResp(req.ID, fmt.Errorf("%w: 成员 @%s 分支 %s 有 %d 个未合并提交", worktree.ErrUnmergedCommits, m.Name, m.BranchName, unmerged))
					}
				}
			}
		}
		for _, m := range members {
			if m.WorktreePath != "" && worktree.IsManagedWorktreePath(s.paths.Root, m.WorktreePath) {
				if err := worktree.Remove(sess.RepoRoot, m.WorktreePath, m.BranchName, true); err != nil {
					return errResp(req.ID, err)
				}
			}
		}
		for _, sr := range sess.SubRepos {
			if sr.EffectivePath != "" && worktree.IsManagedWorktreePath(s.paths.Root, sr.EffectivePath) {
				_ = worktree.Remove(sr.Path, sr.EffectivePath, sr.TargetBranch, true)
			}
		}
		if err := s.store.DeleteSession(ctx, p.SessionID); err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, map[string]any{"deleted": p.SessionID})

	case "worker.add":
		var p AddWorkerParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		sess, err := s.store.GetSession(ctx, p.SessionID)
		if err != nil {
			return errResp(req.ID, err)
		}
		cfg, err := config.LoadRepoConfig(sess.RepoRoot)
		if err != nil {
			return errResp(req.ID, err)
		}
		var ttl *int64
		if strings.EqualFold(strings.TrimSpace(p.Lifecycle), "ephemeral") && p.TTLSeconds > 0 {
			exp := time.Now().Unix() + p.TTLSeconds
			ttl = &exp
		}
		storageWS := p.WorkspaceMode
		scopePath := strings.TrimSpace(p.ScopePath)
		extPath := strings.TrimSpace(p.WorktreePath)
		if storageWS == "external" {
			if extPath == "" {
				return errResp(req.ID, fmt.Errorf("workspace_mode=external 必须指定已有的目录路径 worktree_path"))
			}
			// Store as workspace_mode="worktree" with non-managed external path to remain 100% compatible with existing SQLite CHECK constraint.
			storageWS = "worktree"
		}
		if extPath != "" {
			normExt, nerr := worktree.NormalizePath(extPath)
			if nerr != nil {
				return errResp(req.ID, fmt.Errorf("无效的外部目录路径 %q: %w", extPath, nerr))
			}
			if fi, serr := os.Stat(normExt); serr != nil || !fi.IsDir() {
				return errResp(req.ID, fmt.Errorf("外部目录不存在: %s", normExt))
			}
			extPath = normExt
			if storageWS == "" || storageWS == "inherit" {
				storageWS = "worktree"
			}
		}
		// Graceful fallback on non-Git projects: workspace_mode=worktree automatically becomes scoped_dir isolation.
		if extPath == "" && storageWS == "worktree" {
			checkRoot := sess.RepoRoot
			if strings.TrimSpace(p.PrimaryRepo) != "" {
				if cand := gate.ResolveMemberRepoWorkDir(sess, &store.Member{PrimaryRepo: p.PrimaryRepo}, ""); cand != "" {
					checkRoot = cand
				}
			}
			if !worktree.IsGitRepo(checkRoot) {
				storageWS = "scoped_dir"
			}
		}
		m, err := s.store.AddMember(ctx, store.AddMemberInput{
			SessionID:       p.SessionID,
			Name:            p.Name,
			Role:            p.Role,
			Driver:          p.Driver,
			Model:           p.Model,
			WorkspaceMode:   storageWS,
			CreatedBy:       p.CreatedBy,
			MaxTotalMembers: cfg.Limits.MaxTotalMembers,
			TTLExpiresAt:    ttl,
			PrimaryRepo:     p.PrimaryRepo,
			RemotePeer:      p.RemotePeer,
			Lifecycle:       p.Lifecycle,
			ScopePath:       scopePath,
		})
		if err != nil {
			return errResp(req.ID, err)
		}
		if m.WorkspaceMode == "scoped_dir" {
			scopeDir := gate.ResolveMemberRepoWorkDir(sess, m, "")
			if scopeDir != "" {
				if mkErr := os.MkdirAll(scopeDir, 0o755); mkErr != nil {
					_ = s.store.RemoveMember(ctx, p.SessionID, m.Name)
					return errResp(req.ID, fmt.Errorf("创建隔离目录 %s 失败: %w", scopeDir, mkErr))
				}
			}
		} else if extPath != "" {
			br := strings.TrimSpace(p.BranchName)
			if br == "" && worktree.IsGitRepo(extPath) {
				br = worktree.CurrentBranch(extPath)
			}
			if err := s.store.SetMemberWorktree(ctx, p.SessionID, m.Name, extPath, br); err != nil {
				_ = s.store.RemoveMember(ctx, p.SessionID, m.Name)
				return errResp(req.ID, err)
			}
			m.WorktreePath = extPath
			m.BranchName = br
		} else if m.WorkspaceMode == "worktree" {
			wtRepo := sess.RepoRoot
			if strings.TrimSpace(m.PrimaryRepo) != "" {
				if cand := gate.ResolveMemberRepoWorkDir(sess, m, ""); cand != "" && worktree.IsGitRepo(cand) {
					wtRepo = cand
				}
			}
			if worktree.IsGitRepo(wtRepo) {
				wtPath, br, wtErr := s.createWorktreeWithSharedDirs(wtRepo, sess.ID, sess.Name, m.Name, cfg.Worktree.SharedDirs)
				if wtErr != nil {
					_ = s.store.RemoveMember(ctx, p.SessionID, m.Name)
					return errResp(req.ID, wtErr)
				}
				if err := s.store.SetMemberWorktree(ctx, p.SessionID, m.Name, wtPath, br); err != nil {
					return errResp(req.ID, err)
				}
				m.WorktreePath = wtPath
				m.BranchName = br
			}
		}
		s.hub.Publish(StreamEvent{
			SessionID: p.SessionID,
			Kind:      "member",
			TS:        time.Now().Unix(),
			Summary:   fmt.Sprintf("added @%s (%s/%s, %s)", m.Name, m.Role, m.Driver, m.WorkspaceMode),
			Member:    m,
		})
		return okResp(req.ID, m)

	case "git.context":
		var p GitContextParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		targetDir := strings.TrimSpace(p.Dir)
		var extraDirs []string
		if strings.TrimSpace(p.SessionID) != "" {
			if sess, serr := s.store.GetSession(ctx, p.SessionID); serr == nil {
				if targetDir == "" {
					targetDir = sess.RepoRoot
					if mn := strings.TrimPrefix(strings.TrimSpace(p.MemberName), "@"); mn != "" {
						if mem, merr := s.store.GetMember(ctx, p.SessionID, mn); merr == nil && strings.TrimSpace(mem.WorktreePath) != "" {
							targetDir = mem.WorktreePath
						}
					}
				}
				normTarget, _ := worktree.NormalizePath(targetDir)
				normRoot, _ := worktree.NormalizePath(sess.RepoRoot)
				if normTarget == normRoot || !worktree.HasGitDir(targetDir) {
					for _, sr := range sess.SubRepos {
						ep := strings.TrimSpace(sr.EffectivePath)
						if ep == "" {
							ep = strings.TrimSpace(sr.Path)
						}
						if ep != "" {
							extraDirs = append(extraDirs, ep)
						}
					}
				}
			} else if targetDir == "" {
				return errResp(req.ID, serr)
			}
		}
		return okResp(req.ID, worktree.InspectMultiGitContext(targetDir, extraDirs, p.IncludeDiff))

	case "ui.focus":
		var p UIFocusParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		if strings.TrimSpace(p.SessionID) != "" {
			s.hub.Publish(StreamEvent{
				SessionID:  p.SessionID,
				Kind:       "ui_focus",
				TS:         time.Now().Unix(),
				MemberName: strings.TrimPrefix(strings.TrimSpace(p.MemberName), "@"),
				IsPlan:     p.IsPlan,
				Summary:    fmt.Sprintf("focus -> %s", p.MemberName),
			})
		}
		return okResp(req.ID, map[string]any{"ok": true})

	case "worker.list":
		var p SessionIDParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		list, err := s.store.ListMembers(ctx, p.SessionID)
		if err != nil {
			return errResp(req.ID, err)
		}
		for i := range list {
			list[i].LiveTerminals = s.termBridge.Count(p.SessionID, list[i].Name)
		}
		return okResp(req.ID, list)

	case "worker.state":
		var p WorkerStateParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		switch strings.ToLower(strings.TrimSpace(p.State)) {
		case "paused":
			p.State = "hibernated"
			if strings.TrimSpace(p.Reason) == "" {
				p.Reason = "manual_pause"
			}
		case "idle":
			p.State = "waiting"
		}
		if p.State == "hibernated" || p.State == "killed" {
			if prev, perr := s.store.GetMember(ctx, p.SessionID, p.Name); perr == nil && prev.ActiveTurnPID > 0 {
				_ = sysproc.KillProcessTree(prev.ActiveTurnPID)
			}
			s.scheduler.CancelMemberTurn(p.SessionID, p.Name)
		}
		m, err := s.store.SetMemberState(ctx, p.SessionID, p.Name, p.State, p.Reason)
		if err != nil {
			return errResp(req.ID, err)
		}
		m.LiveTerminals = s.termBridge.Count(p.SessionID, m.Name)
		s.hub.Publish(StreamEvent{
			SessionID:  p.SessionID,
			Kind:       "member",
			TS:         time.Now().Unix(),
			Summary:    fmt.Sprintf("@%s state -> %s (%s)", m.Name, m.State, m.StateReason),
			MemberName: m.Name,
			Member:     m,
		})
		if m.State == "waiting" && m.Role != "coordinator" {
			if unread, uerr := s.store.ReadPosts(ctx, store.ReadPostsInput{
				SessionID: p.SessionID,
				Agent:     m.Name,
				SinceSeq:  m.LastReadSeq,
			}); uerr == nil && matchPostsForWake(m, unread, false) != "" {
				s.scheduler.EnqueueMembers(p.SessionID, m.Name)
			}
		}
		return okResp(req.ID, m)

	case "worker.model":
		var p WorkerModelParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		m, err := s.store.SetMemberModel(ctx, p.SessionID, p.Name, p.Model)
		if err != nil {
			return errResp(req.ID, err)
		}
		s.hub.Publish(StreamEvent{
			SessionID: p.SessionID,
			Kind:      "member",
			TS:        time.Now().Unix(),
			Summary:   fmt.Sprintf("@%s model -> %s", m.Name, m.Model),
			Member:    m,
		})
		return okResp(req.ID, m)

	case "worker.remove":
		var p RemoveWorkerParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		if prev, perr := s.store.GetMember(ctx, p.SessionID, p.Name); perr == nil && prev.ActiveTurnPID > 0 {
			_ = sysproc.KillProcessTree(prev.ActiveTurnPID)
		}
		s.scheduler.CancelMemberTurn(p.SessionID, p.Name)
		sess, err := s.store.GetSession(ctx, p.SessionID)
		if err != nil {
			return errResp(req.ID, err)
		}
		m, err := s.store.GetMember(ctx, p.SessionID, p.Name)
		if err != nil {
			return errResp(req.ID, err)
		}
		if m.Role == "coordinator" {
			return errResp(req.ID, fmt.Errorf("cannot remove coordinator @%s", m.Name))
		}
		if m.WorktreePath != "" && worktree.IsManagedWorktreePath(s.paths.Root, m.WorktreePath) {
			if err := worktree.Remove(sess.RepoRoot, m.WorktreePath, m.BranchName, p.Force); err != nil {
				return errResp(req.ID, err)
			}
		}
		if err := s.store.RemoveMember(ctx, p.SessionID, p.Name); err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, map[string]any{"removed": p.Name})

	case "worker.checkin":
		var p CheckinParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		if err := s.store.CheckinNativeSession(ctx, p.SessionID, p.Agent, p.CheckinToken, p.NativeSessionID); err != nil {
			return errResp(req.ID, err)
		}
		agentName := strings.TrimPrefix(strings.TrimSpace(p.Agent), "@")
		if agentName != "" {
			if m, merr := s.store.GetMember(ctx, p.SessionID, agentName); merr == nil && m != nil {
				m.LiveTerminals = s.termBridge.Count(p.SessionID, m.Name)
				s.hub.Publish(StreamEvent{
					SessionID:  p.SessionID,
					Kind:       "member",
					TS:         time.Now().Unix(),
					Summary:    fmt.Sprintf("@%s checked in", m.Name),
					MemberName: m.Name,
					Member:     m,
				})
			}
		}
		return okResp(req.ID, map[string]any{"bound": true, "session_id": p.SessionID, "agent": p.Agent})

	case "board.post":
		var p PostParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		sess, err := s.store.GetSession(ctx, p.SessionID)
		if err != nil {
			return errResp(req.ID, err)
		}
		cfg, err := config.LoadRepoConfig(sess.RepoRoot)
		if err != nil {
			return errResp(req.ID, err)
		}

		postType := strings.ToUpper(strings.TrimSpace(p.Type))
		silent := p.Silent
		if postType == "PROGRESS" {
			silent = true
		}

		completeThreadID := strings.TrimSpace(p.CompleteThreadID)
		var threadDeliverable string
		if completeThreadID != "" {
			var curPlan store.PlanSpec
			if strings.TrimSpace(sess.PlanJSON) != "" {
				_ = json.Unmarshal([]byte(sess.PlanJSON), &curPlan)
			}
			foundThread := false
			for _, t := range curPlan.Threads {
				if strings.TrimSpace(t.ID) == completeThreadID {
					foundThread = true
					threadDeliverable = strings.TrimSpace(t.Deliverable)
					break
				}
			}
			if !foundThread {
				return errResp(req.ID, fmt.Errorf("%w: thread %q not found in session plan", store.ErrInvalidPlanDAG, completeThreadID))
			}
		}

		commitSHA := p.CommitSHA
		commitsMap := p.Commits
		if postType == "PATCH" {
			authorName := strings.TrimSpace(strings.TrimPrefix(p.Author, "@"))
			authorMember, _ := s.store.GetMember(ctx, p.SessionID, authorName)
			memberForGate := authorMember
			if !sess.IsWritingOrResearch() && strings.TrimSpace(p.LockRepo) != "" && len(p.Commits) == 0 {
				var copied store.Member
				if authorMember != nil {
					copied = *authorMember
				}
				copied.PrimaryRepo = strings.TrimSpace(p.LockRepo)
				memberForGate = &copied
			}
			bodyOrFiles := p.Body
			if sess.IsWritingOrResearch() && threadDeliverable != "" && strings.TrimSpace(commitSHA) == "" && len(commitsMap) == 0 {
				bodyOrFiles = threadDeliverable
			}
			validatedSHA, validatedCommits, gateErr := gate.ValidateMultiRepoPatchSubmission(
				ctx, sess, memberForGate, cfg.Gates, commitSHA, commitsMap, bodyOrFiles,
			)
			if gateErr != nil {
				return errResp(req.ID, gateErr)
			}
			commitSHA = validatedSHA
			if len(validatedCommits) > 0 {
				commitsMap = validatedCommits
			}
		}
		post, lease, err := s.store.CreatePost(ctx, store.CreatePostInput{
			SessionID:          p.SessionID,
			Author:             p.Author,
			Mentions:           p.Mentions,
			Type:               postType,
			Title:              p.Title,
			Body:               p.Body,
			LockTo:             p.LockTo,
			LockRepo:           p.LockRepo,
			Phase:              p.Phase,
			Verdict:            p.Verdict,
			CommitSHA:          commitSHA,
			Commits:            commitsMap,
			Silent:             silent,
			Ask:                p.Ask,
			Options:            p.Options,
			UntrustedSource:    p.UntrustedSource,
			EnforceLockHandoff: cfg.Gates.EnforceLockHandoff,
		})
		if err != nil {
			return errResp(req.ID, err)
		}
		s.hub.Publish(StreamEvent{
			SessionID: p.SessionID,
			Kind:      "post",
			TS:        post.CreatedAt,
			Summary:   fmt.Sprintf("#%d [%s] @%s: %s", post.Seq, post.Type, post.Author, post.Title),
			Post:      post,
			Lease:     lease,
		})
		if cfg.Swarm.ExportMarkdown {
			go func(sid string) {
				_ = ExportBoardMarkdown(context.Background(), s.paths.ArchivesDir, s.store, sid)
			}(p.SessionID)
		}
		if !post.Silent {
			s.notifyExternalBridgeIfNeeded(ctx, sess, cfg, post)
			s.notifySessionLeadIfReady(ctx, sess, post)
			effGov := sess.EffectiveGovernance(cfg.Gates.EnforceLockHandoff)
			enforceEscalation := effGov == "" || effGov == "adversarial"
			if enforceEscalation && gate.ShouldEscalateToHuman(cfg.Gates, post) {
				s.postSystemAlert(
					ctx,
					p.SessionID,
					fmt.Sprintf("连续打回已达第 %d 轮，触发 5 轮熔断（HUMAN_GATE）", post.ReviewRound),
					fmt.Sprintf("帖子 `#%d` 触发 `escalate_after_rounds=%d` 熔断护栏，内核已暂停自动乒乓派单，请 `@coord` 与 `@human` 裁决方向。",
						post.Seq, cfg.Gates.EscalateAfterRounds),
					"ESCALATE_TO_HUMAN",
				)
			} else {
				s.scheduler.NotifyPost(p.SessionID, post, lease)
			}
		}
		if completeThreadID != "" {
			if _, dagErr := s.completeAndAdvancePlanDAG(ctx, p.SessionID, completeThreadID, post.CommitSHA, post.Seq); dagErr != nil {
				return errResp(req.ID, dagErr)
			}
		}
		return okResp(req.ID, PostResult{Post: *post, Lease: *lease})

	case "board.answer":
		var p AnswerDecisionParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		sess, err := s.store.GetSession(ctx, p.SessionID)
		if err != nil {
			return errResp(req.ID, err)
		}
		cfg, err := config.LoadRepoConfig(sess.RepoRoot)
		if err != nil {
			cfg = config.DefaultConfig()
		}
		qPost, ansPost, lease, err := s.store.AnswerDecisionPost(ctx, p.SessionID, p.PostSeq, p.Actor, p.Choice, p.Comment)
		if err != nil {
			return errResp(req.ID, err)
		}
		s.hub.Publish(StreamEvent{
			SessionID: p.SessionID,
			Kind:      "post",
			TS:        ansPost.CreatedAt,
			Summary:   fmt.Sprintf("#%d [HUMAN_STEER] @%s: %s", ansPost.Seq, ansPost.Author, ansPost.Title),
			Post:      ansPost,
			Lease:     lease,
		})
		if cfg.Swarm.ExportMarkdown {
			go func(sid string) {
				_ = ExportBoardMarkdown(context.Background(), s.paths.ArchivesDir, s.store, sid)
			}(p.SessionID)
		}
		if lead := s.findSessionLead(ctx, sess); lead != nil {
			s.dispatchLeadWake(sess, lead, ansPost, "")
		}
		s.scheduler.NotifyPost(p.SessionID, ansPost, lease)
		return okResp(req.ID, AnswerDecisionResult{
			QuestionPost: *qPost,
			AnswerPost:   *ansPost,
			Lease:        *lease,
		})

	case "board.read":
		var p ReadParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		posts, err := s.store.ReadPosts(ctx, store.ReadPostsInput{
			SessionID: p.SessionID,
			Agent:     p.Agent,
			SinceSeq:  p.SinceSeq,
			Limit:     p.Limit,
			MarkRead:  p.MarkRead,
			FullBody:  p.FullBody,
		})
		if err != nil {
			return errResp(req.ID, err)
		}
		agentName := strings.TrimPrefix(strings.TrimSpace(p.Agent), "@")
		if p.MarkRead && agentName != "" && agentName != "human" {
			if m, merr := s.store.GetMember(ctx, p.SessionID, agentName); merr == nil && m != nil {
				m.LiveTerminals = s.termBridge.Count(p.SessionID, m.Name)
				s.hub.Publish(StreamEvent{
					SessionID:  p.SessionID,
					Kind:       "member",
					TS:         time.Now().Unix(),
					Summary:    fmt.Sprintf("@%s read -> #%d", m.Name, m.LastReadSeq),
					MemberName: m.Name,
					Member:     m,
				})
			}
		}
		return okResp(req.ID, posts)

	case "lock.list":
		var p SessionIDParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		leases, err := s.store.ListLeases(ctx, p.SessionID)
		if err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, leases)

	case "lock.transfer":
		var p TransferLockParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		lease, err := s.store.TransferRepoLock(ctx, p.SessionID, p.RepoRoot, p.Actor, p.ToMember, p.Reason)
		if err != nil {
			return errResp(req.ID, err)
		}
		s.hub.Publish(StreamEvent{
			SessionID: p.SessionID,
			Kind:      "lock",
			TS:        lease.UpdatedAt,
			Summary:   fmt.Sprintf("lock (%s) -> @%s (by @%s: %s)", lease.RepoRoot, lease.OwnerMember, p.Actor, p.Reason),
			Lease:     lease,
		})
		if lease.OwnerMember != "" && lease.OwnerMember != p.Actor {
			s.scheduler.EnqueueMembers(p.SessionID, lease.OwnerMember)
		}
		return okResp(req.ID, lease)

	case "session.lookup_native":
		var p LookupNativeParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		m, err := s.store.LookupByNativeSession(ctx, p.NativeSessionID)
		if err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, m)

	case "agent_session.claim":
		var p ClaimAgentSessionParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		b, err := s.store.ClaimAgentSessionBinding(ctx, store.ClaimAgentSessionInput{
			Driver:          p.Driver,
			NativeSessionID: p.NativeSessionID,
			ProjectID:       p.ProjectID,
			RepoRoot:        p.RepoRoot,
			HiveSessionID:   p.HiveSessionID,
			OwnerKind:       p.OwnerKind,
			OwnerID:         p.OwnerID,
			WorkDir:         p.WorkDir,
		})
		if err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, b)

	case "agent_session.release":
		var p ReleaseAgentSessionParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		key := strings.TrimSpace(p.AgentSessionKey)
		if key == "" {
			key = strings.TrimSpace(p.NativeSessionID)
		}
		if err := s.store.ReleaseAgentSessionBinding(ctx, key, p.HiveSessionID, p.OwnerKind, p.OwnerID); err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, map[string]any{"released": key})

	case "agent_session.lookup":
		var p LookupAgentSessionParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		key := strings.TrimSpace(p.AgentSessionKey)
		if key == "" {
			key = strings.TrimSpace(p.NativeSessionID)
		}
		b, err := s.store.LookupAgentSessionBinding(ctx, p.Driver, key)
		if err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, b)

	case "agent_session.list":
		var p ListAgentSessionBindingsParams
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &p); err != nil {
				return badParams(req.ID, err)
			}
		}
		list, err := s.store.ListAgentSessionBindings(ctx, p.HiveSessionID, p.ProjectID)
		if err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, list)

	case "session.plan_update":
		var p PlanUpdateParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		if err := s.requireLeadOrCoordinatorOrHuman(ctx, p.SessionID, p.Actor); err != nil {
			return errResp(req.ID, err)
		}
		if err := store.ValidatePlanDAG(p.Threads); err != nil {
			return errResp(req.ID, err)
		}
		spec := store.PlanSpec{
			GoalTitle: strings.TrimSpace(p.GoalTitle),
			GoalLine:  strings.TrimSpace(p.GoalLine),
			Tasks:     p.Tasks,
			Threads:   p.Threads,
		}
		sess, err := s.persistPlanAndUnlockDownstream(ctx, p.SessionID, spec)
		if err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, sess)

	case "worker.spawn":
		var p SpawnWorkerParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		res, err := s.handleSpawnWorker(ctx, p)
		if err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, res)

	case "worker.retire":
		var p RetireWorkerParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		m, err := s.handleRetireWorker(ctx, p)
		if err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, m)

	case "worker.rename":
		var p RenameWorkerParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		oldClean := strings.TrimPrefix(strings.TrimSpace(p.OldName), "@")
		if s.termBridge.Count(p.SessionID, oldClean) > 0 {
			return errResp(req.ID, fmt.Errorf("成员 @%s 当前有已打开的交互终端窗口，请先关闭该终端后再重命名", oldClean))
		}
		m, err := s.store.RenameMember(ctx, p.SessionID, p.OldName, p.NewName)
		if err != nil {
			return errResp(req.ID, err)
		}
		lease, _ := s.store.GetLease(ctx, p.SessionID)
		s.hub.Publish(StreamEvent{
			SessionID:     p.SessionID,
			Kind:          "member",
			TS:            time.Now().Unix(),
			Summary:       fmt.Sprintf("renamed @%s -> @%s", oldClean, m.Name),
			MemberName:    m.Name,
			OldMemberName: oldClean,
			Member:        m,
			Lease:         lease,
		})
		return okResp(req.ID, m)

	case "worker.adopt":
		var p AdoptWorkerParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		sess, err := s.store.GetSession(ctx, p.SessionID)
		if err != nil {
			return errResp(req.ID, err)
		}
		cfg, err := config.LoadRepoConfig(sess.RepoRoot)
		if err != nil {
			return errResp(req.ID, err)
		}
		m, err := s.store.UpsertAdoptedMember(ctx, store.AdoptMemberInput{
			SessionID:       p.SessionID,
			Name:            p.Name,
			Role:            p.Role,
			Driver:          p.Driver,
			Model:           p.Model,
			NativeSessionID: p.NativeSessionID,
			WorkspaceMode:   p.WorkspaceMode,
			State:           p.State,
			StateReason:     p.StateReason,
			LastReadSeq:     p.LastReadSeq,
			MaxTotalMembers: cfg.Limits.MaxTotalMembers,
		})
		if err != nil {
			return errResp(req.ID, err)
		}
		if m.WorkspaceMode == "worktree" {
			if wtRaw := strings.TrimSpace(p.WorktreePath); wtRaw != "" {
				normWT, nerr := worktree.NormalizePath(wtRaw)
				if nerr != nil {
					return errResp(req.ID, fmt.Errorf("无效的外部 worktree 路径 %q: %w", wtRaw, nerr))
				}
				if fi, serr := os.Stat(normWT); serr != nil || !fi.IsDir() {
					return errResp(req.ID, fmt.Errorf("外部 worktree 目录不存在: %s", normWT))
				}
				br := strings.TrimSpace(p.BranchName)
				if br == "" && worktree.IsGitRepo(normWT) {
					br = worktree.CurrentBranch(normWT)
				}
				if err := s.store.SetMemberWorktree(ctx, p.SessionID, m.Name, normWT, br); err != nil {
					return errResp(req.ID, err)
				}
				m.WorktreePath = normWT
				m.BranchName = br
			} else if m.WorktreePath == "" && worktree.IsGitRepo(sess.RepoRoot) {
				wtPath, br, wtErr := s.createWorktreeWithSharedDirs(sess.RepoRoot, sess.ID, sess.Name, m.Name, cfg.Worktree.SharedDirs)
				if wtErr != nil {
					_ = s.store.RemoveMember(ctx, p.SessionID, m.Name)
					return errResp(req.ID, wtErr)
				}
				_ = s.store.SetMemberWorktree(ctx, p.SessionID, m.Name, wtPath, br)
				m.WorktreePath = wtPath
				m.BranchName = br
			}
		}
		s.hub.Publish(StreamEvent{
			SessionID:  p.SessionID,
			Kind:       "member",
			TS:         time.Now().Unix(),
			Summary:    fmt.Sprintf("adopted @%s (%s/%s, native=%s)", m.Name, m.Role, m.Driver, m.NativeSessionID),
			MemberName: m.Name,
			Member:     m,
		})
		return okResp(req.ID, m)

	case "session.import_collab":
		var p ImportCollabParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		res, err := s.store.ImportSessionSnapshot(ctx, store.ImportSnapshotInput{
			SessionID:     p.SessionID,
			Rename:        p.Rename,
			Phase:         p.Phase,
			Verdict:       p.Verdict,
			LockOwner:     p.LockOwner,
			Plan:          p.Plan,
			Posts:         p.Posts,
			MemberCursors: p.MemberCursors,
		})
		if err != nil {
			return errResp(req.ID, err)
		}
		// Silent historical import: export BOARD.md archive & notify TUI viewers, NEVER wake headless workers.
		go func(sid string) {
			_ = ExportBoardMarkdown(context.Background(), s.paths.ArchivesDir, s.store, sid)
		}(p.SessionID)
		s.hub.Publish(StreamEvent{
			SessionID: p.SessionID,
			Kind:      "lock",
			TS:        time.Now().Unix(),
			Summary:   fmt.Sprintf("imported %d posts (latest #%d, lock=@%s)", res.ImportedPosts, res.LatestSeq, res.Lease.OwnerMember),
			Lease:     &res.Lease,
		})
		return okResp(req.ID, ImportCollabResult{
			Session:       res.Session,
			Lease:         res.Lease,
			ImportedPosts: res.ImportedPosts,
			LatestSeq:     res.LatestSeq,
		})

	case "worker.attach_begin":
		// Legacy RPC retained for backwards compatibility: opening a terminal is co-pilot mode
		// and MUST NOT block automatic task wakeups (only explicit pause/hibernated pauses dispatch).
		var p AttachWorkerParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		cur, err := s.store.GetMember(ctx, p.SessionID, p.Name)
		if err != nil {
			return errResp(req.ID, err)
		}
		if cur.State == "killed" {
			return errResp(req.ID, fmt.Errorf("成员 @%s 已退役（killed），无法接管", cur.Name))
		}
		cur.LiveTerminals = s.termBridge.Count(p.SessionID, cur.Name)
		return okResp(req.ID, cur)

	case "worker.attach_end":
		var p AttachWorkerParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		cur, err := s.store.GetMember(ctx, p.SessionID, p.Name)
		if err != nil {
			return errResp(req.ID, err)
		}
		// Self-heal if row was previously stuck in legacy attached state.
		if cur.State == "attached" {
			nextState, nextReason := "waiting", ""
			if strings.HasPrefix(cur.StateReason, "prev_hibernated:") {
				nextState = "hibernated"
				nextReason = strings.TrimPrefix(cur.StateReason, "prev_hibernated:")
			}
			if updated, uerr := s.store.SetMemberState(ctx, p.SessionID, p.Name, nextState, nextReason); uerr == nil {
				cur = updated
			}
		}
		cur.LiveTerminals = s.termBridge.Count(p.SessionID, cur.Name)
		if cur.State == "waiting" && cur.Role != "coordinator" {
			if unread, uerr := s.store.ReadPosts(ctx, store.ReadPostsInput{
				SessionID: p.SessionID,
				Agent:     cur.Name,
				SinceSeq:  cur.LastReadSeq,
			}); uerr == nil && matchPostsForWake(cur, unread, false) != "" {
				s.scheduler.EnqueueMembers(p.SessionID, cur.Name)
			}
		}
		return okResp(req.ID, cur)

	case "turn.events":
		var p ListTurnEventsParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		evs, err := s.store.ListTurnEvents(ctx, p.SessionID, p.MemberName, p.SinceID, p.Limit)
		if err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, evs)

	case "turn.trigger":
		var p TriggerTurnParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		m, err := s.store.GetMember(ctx, p.SessionID, p.MemberName)
		if err != nil {
			return errResp(req.ID, err)
		}
		if m.Role == "coordinator" {
			return errResp(req.ID, fmt.Errorf("%w: @coord 为原生交互会话，禁止后台无头触发", store.ErrPermissionDenied))
		}
		if m.State == "failed" {
			_, _ = s.store.SetMemberState(ctx, p.SessionID, p.MemberName, "waiting", "")
		}
		s.scheduler.EnqueueMembers(p.SessionID, p.MemberName)
		return okResp(req.ID, map[string]any{"triggered": p.MemberName})

	case "board.wait":
		var p WaitParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
		res, err := s.handleWait(ctx, p)
		if err != nil {
			return errResp(req.ID, err)
		}
		return okResp(req.ID, res)

	case "memory.read", "memory.write", "template.list", "soul.list", "soul.read", "soul.write":
		resp, _ := s.HandleMemoryRPC(ctx, req)
		return resp

	case "atlas.read", "atlas.write", "atlas.build":
		resp, _ := s.HandleAtlasRPC(ctx, req)
		return resp

	case "notify.get_config":
		return s.handleNotifyGetConfig(ctx, req)

	case "notify.save_config":
		return s.handleNotifySaveConfig(ctx, req)

	case "notify.test":
		return s.handleNotifyTest(ctx, req)

	case "trigger.add":
		return s.handleTriggerAdd(ctx, req)

	case "trigger.list":
		return s.handleTriggerList(ctx, req)

	case "trigger.cancel":
		return s.handleTriggerCancel(ctx, req)

	case "peer.add", "peer.list", "peer.ping", "peer.remove":
		resp, _ := s.DispatchPeerRPC(ctx, req)
		return resp

	default:
		if resp, handled := s.DispatchMCPRPC(ctx, req); handled {
			return resp
		}
		return RPCResponse{
			ID:    req.ID,
			OK:    false,
			Error: &RPCError{Code: "UNKNOWN_METHOD", Message: fmt.Sprintf("unknown method %q", req.Method)},
		}
	}
}

func (s *Server) handleWait(ctx context.Context, p WaitParams) (*WaitResult, error) {
	m, err := s.store.GetMember(ctx, p.SessionID, p.Agent)
	if err != nil {
		return nil, err
	}
	// Subscribe BEFORE checking unread posts so no event is missed in the gap.
	ch, cancel := s.hub.Subscribe(p.SessionID)
	defer cancel()
	s.incActiveWaiter(p.SessionID, m.Name)
	defer s.decActiveWaiter(p.SessionID, m.Name)

	// Immediate check for offline unread posts.
	unread, err := s.store.ReadPosts(ctx, store.ReadPostsInput{
		SessionID: p.SessionID,
		Agent:     p.Agent,
		SinceSeq:  m.LastReadSeq,
		FullBody:  false,
	})
	if err != nil {
		return nil, err
	}
	if reason := matchPostsForWake(m, unread, p.WakeAll); reason != "" {
		lease, _ := s.store.GetLease(ctx, p.SessionID)
		latestSeq := m.LastReadSeq
		if len(unread) > 0 {
			latestSeq = unread[len(unread)-1].Seq
		}
		return &WaitResult{
			Immediate: true,
			Reason:    "immediate:" + reason,
			SessionID: p.SessionID,
			LatestSeq: latestSeq,
			Lease:     derefLease(lease),
			Posts:     unread,
		}, nil
	}

	var timerC <-chan time.Time
	if p.TimeoutSecs > 0 {
		t := time.NewTimer(time.Duration(p.TimeoutSecs) * time.Second)
		defer t.Stop()
		timerC = t.C
	}

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timerC:
			lease, _ := s.store.GetLease(ctx, p.SessionID)
			sess, _ := s.store.GetSession(ctx, p.SessionID)
			latestSeq := 0
			if sess != nil {
				latestSeq = sess.LatestSeq
			}
			return &WaitResult{
				TimedOut:  true,
				Reason:    "timeout",
				SessionID: p.SessionID,
				LatestSeq: latestSeq,
				Lease:     derefLease(lease),
			}, nil
		case ev := <-ch:
			if ev.Kind == "lock" && ev.Lease != nil && ev.Lease.OwnerMember == m.Name {
				fresh, _ := s.store.ReadPosts(ctx, store.ReadPostsInput{
					SessionID: p.SessionID,
					Agent:     p.Agent,
					SinceSeq:  m.LastReadSeq,
				})
				return &WaitResult{
					Reason:    "lock_transferred",
					SessionID: p.SessionID,
					LatestSeq: latestSeqOf(fresh, m.LastReadSeq),
					Lease:     *ev.Lease,
					Posts:     fresh,
				}, nil
			}
			if ev.Kind != "post" || ev.Post == nil {
				continue
			}
			if reason := matchSinglePostForWake(m, *ev.Post, p.WakeAll); reason != "" {
				fresh, _ := s.store.ReadPosts(ctx, store.ReadPostsInput{
					SessionID: p.SessionID,
					Agent:     p.Agent,
					SinceSeq:  m.LastReadSeq,
				})
				lease := derefLease(ev.Lease)
				return &WaitResult{
					Reason:    reason,
					SessionID: p.SessionID,
					LatestSeq: ev.Post.Seq,
					Lease:     lease,
					Posts:     fresh,
				}, nil
			}
		}
	}
}

func matchPostsForWake(m *store.Member, posts []store.BoardPost, wakeAll bool) string {
	for _, p := range posts {
		if r := matchSinglePostForWake(m, p, wakeAll); r != "" {
			return r
		}
	}
	return ""
}

func matchSinglePostForWake(m *store.Member, p store.BoardPost, wakeAll bool) string {
	if p.Author == m.Name {
		return ""
	}
	if p.Silent && !wakeAll {
		return ""
	}
	if m.Role == "coordinator" {
		if strings.EqualFold(p.Author, "human") && (len(p.Mentions) == 0 || hasMention(p.Mentions, m.Name)) {
			return "human_direct"
		}
		if hasMention(p.Mentions, "human") {
			return "human_gate"
		}
		if hasMention(p.Mentions, m.Name) {
			return "coord_mention"
		}
		if coordMilestoneTypes[p.Type] {
			return "milestone_post"
		}
		if coordMilestoneVerdicts[strings.ToUpper(p.Verdict)] {
			return "milestone_verdict"
		}
		if wakeAll {
			return "new_post"
		}
		return ""
	}
	if hasMention(p.Mentions, m.Name) {
		return "mentioned"
	}
	if p.LockAfter == m.Name {
		return "lock_owned"
	}
	if len(p.Mentions) == 0 || wakeAll {
		return "broadcast_or_all"
	}
	return ""
}

func hasMention(list []string, name string) bool {
	for _, v := range list {
		if v == name {
			return true
		}
	}
	return false
}

func latestSeqOf(posts []store.BoardPost, fallback int) int {
	if len(posts) == 0 {
		return fallback
	}
	return posts[len(posts)-1].Seq
}

func derefLease(l *store.WriteLease) store.WriteLease {
	if l == nil {
		return store.WriteLease{}
	}
	return *l
}

func okResp(id string, v any) RPCResponse {
	b, _ := json.Marshal(v)
	return RPCResponse{ID: id, OK: true, Result: b}
}

func badParams(id string, err error) RPCResponse {
	return RPCResponse{ID: id, OK: false, Error: &RPCError{Code: "BAD_PARAMS", Message: err.Error()}}
}

func errResp(id string, err error) RPCResponse {
	var amb *store.AmbiguousSessionError
	if errors.As(err, &amb) {
		return RPCResponse{
			ID: id,
			OK: false,
			Error: &RPCError{
				Code:       "AMBIGUOUS_SESSION",
				Message:    amb.Error(),
				Candidates: amb.Candidates,
			},
		}
	}
	code := "INTERNAL_ERROR"
	switch {
	case errors.Is(err, store.ErrSessionNotFound), errors.Is(err, store.ErrNoActiveSession):
		code = "SESSION_NOT_FOUND"
	case errors.Is(err, store.ErrMainTreeOccupied):
		code = "MAIN_TREE_OCCUPIED"
	case errors.Is(err, store.ErrMemberNotFound):
		code = "MEMBER_NOT_FOUND"
	case errors.Is(err, store.ErrMemberExists):
		code = "MEMBER_EXISTS"
	case errors.Is(err, store.ErrLockViolation):
		code = "LOCK_VIOLATION"
	case errors.Is(err, store.ErrLimitExceeded):
		code = "LIMIT_EXCEEDED"
	case errors.Is(err, store.ErrPermissionDenied):
		code = "PERMISSION_DENIED"
	case errors.Is(err, store.ErrPatchGateFailed):
		code = "PATCH_GATE_FAILED"
	case errors.Is(err, store.ErrInvalidPlanDAG):
		code = "INVALID_DAG"
	case errors.Is(err, store.ErrTriggerNotFound):
		code = "TRIGGER_NOT_FOUND"
	case errors.Is(err, store.ErrInvalidCheckin):
		code = "INVALID_CHECKIN"
	case errors.Is(err, store.ErrSessionBindingConflict):
		code = "SESSION_BINDING_CONFLICT"
	case errors.Is(err, worktree.ErrDirtyWorktree), errors.Is(err, worktree.ErrUnmergedCommits):
		code = "WORKTREE_NOT_CLEAN"
	}
	return RPCResponse{ID: id, OK: false, Error: &RPCError{Code: code, Message: err.Error()}}
}

func (s *Server) incActiveWaiter(sessionID, agent string) {
	key := sessionID + ":" + strings.TrimPrefix(strings.TrimSpace(agent), "@")
	s.waitersMu.Lock()
	if s.activeWaiters == nil {
		s.activeWaiters = make(map[string]int)
	}
	s.activeWaiters[key]++
	s.waitersMu.Unlock()
}

func (s *Server) decActiveWaiter(sessionID, agent string) {
	key := sessionID + ":" + strings.TrimPrefix(strings.TrimSpace(agent), "@")
	s.waitersMu.Lock()
	if s.activeWaiters != nil {
		s.activeWaiters[key]--
		if s.activeWaiters[key] <= 0 {
			delete(s.activeWaiters, key)
		}
	}
	s.waitersMu.Unlock()
}

func (s *Server) hasActiveWaiter(sessionID, agent string) bool {
	key := sessionID + ":" + strings.TrimPrefix(strings.TrimSpace(agent), "@")
	s.waitersMu.Lock()
	defer s.waitersMu.Unlock()
	return s.activeWaiters[key] > 0
}

func (s *Server) findSessionLead(ctx context.Context, sess *store.Session) *store.Member {
	if sess == nil {
		return nil
	}
	if !sess.IsSolo() {
		if coord, err := s.store.GetMember(ctx, sess.ID, "coord"); err == nil && coord != nil {
			return coord
		}
	}
	members, err := s.store.ListMembers(ctx, sess.ID)
	if err != nil {
		return nil
	}
	for i := range members {
		if sess.IsLeadMember(&members[i]) {
			cp := members[i]
			return &cp
		}
	}
	return nil
}

// notifySessionLeadIfReady implements the Batch Wake Bridge for both Team @coord and Elastic Solo Lead.
// When multiple ephemeral burst workers are still running/pending in the session, non-urgent completion posts
// are coalesced until the last ephemeral worker settles so the interactive Lead wakes once with all reports.
func (s *Server) notifySessionLeadIfReady(ctx context.Context, sess *store.Session, post *store.BoardPost) {
	if sess == nil || post == nil || post.Silent {
		return
	}
	lead := s.findSessionLead(ctx, sess)
	if lead == nil || post.Author == lead.Name {
		return
	}

	isUrgent := post.Type == "QUESTION" ||
		post.Type == "SYSTEM_ALERT" ||
		post.Type == "HUMAN_STEER" ||
		strings.EqualFold(post.Author, "human") ||
		hasMention(post.Mentions, "human")
	// Check if post matches wake criteria for this Lead.
	matched := false
	if lead.Role == "coordinator" {
		matched = matchSinglePostForWake(lead, *post, false) != ""
	} else {
		matched = isUrgent || hasMention(post.Mentions, lead.Name) || coordMilestoneTypes[post.Type] || post.Type == "PATCH"
	}
	if !matched {
		return
	}

	// Fan-out batch barrier: non-urgent posts from ephemeral workers are always coalesced into the
	// post-settle wake (`notifySessionLeadAfterEphemeralSettle`) so each fan-out burst wakes the Lead
	// exactly once after all ephemeral workers finish and auto-retire.
	if !isUrgent {
		if authorM, aerr := s.store.GetMember(ctx, sess.ID, post.Author); aerr == nil && authorM != nil && authorM.IsEphemeral() {
			return
		}
		if s.scheduler != nil && s.scheduler.HasActiveEphemeralWorkers(ctx, sess.ID, post.Author) {
			return
		}
	}

	s.dispatchLeadWake(sess, lead, post, "")
}

// notifySessionLeadAfterEphemeralSettle releases the batch wake barrier once the last active ephemeral
// worker in sessionID finishes or retires, waking the interactive Lead with one aggregated notification.
func (s *Server) notifySessionLeadAfterEphemeralSettle(ctx context.Context, sess *store.Session, settledMember string) {
	if sess == nil || s.scheduler == nil {
		return
	}
	if s.scheduler.HasActiveEphemeralWorkers(ctx, sess.ID, settledMember) {
		return
	}
	lead := s.findSessionLead(ctx, sess)
	if lead == nil {
		return
	}
	unread, err := s.store.ReadPosts(ctx, store.ReadPostsInput{
		SessionID: sess.ID,
		Agent:     lead.Name,
		SinceSeq:  lead.LastReadSeq,
		FullBody:  false,
	})
	if err != nil || len(unread) == 0 {
		return
	}
	var reportAuthors []string
	seen := map[string]bool{}
	latest := unread[len(unread)-1]
	for _, p := range unread {
		if p.Silent || p.Author == lead.Name {
			continue
		}
		if !seen[p.Author] {
			seen[p.Author] = true
			reportAuthors = append(reportAuthors, "@"+p.Author)
		}
	}
	if len(reportAuthors) == 0 {
		return
	}
	customPrompt := fmt.Sprintf(
		"[HIVE 批次任务汇聚 #%d] 派出的临时 Worker（%s）已全部完成并自动退役，请调用 MCP hive_read(session_id=%q, agent=%q, mark_read=true) 一次性读取全部汇总报告并继续。",
		latest.Seq, strings.Join(reportAuthors, ", "), sess.ID, lead.Name,
	)
	s.dispatchLeadWake(sess, lead, &latest, customPrompt)
}

func (s *Server) dispatchLeadWake(sess *store.Session, lead *store.Member, post *store.BoardPost, customPrompt string) {
	if sess == nil || lead == nil || post == nil {
		return
	}
	// Channel 2: live interactive terminal bridge (Solo Lead or interactive @coord).
	// Skip terminal injection when the Lead is actively blocking in `board.wait` (Channel 1) to avoid double-wake.
	if !s.hasActiveWaiter(sess.ID, lead.Name) && s.termBridge != nil && s.termBridge.HasLiveTerminal(sess.ID, lead.Name) {
		prompt := customPrompt
		if prompt == "" {
			if strings.EqualFold(post.Author, "human") {
				prompt = fmt.Sprintf(
					"[HIVE 人类指令 #%d] 收到 @human 在看板发送的新指令 (%s)，请立即调用 MCP hive_read(session_id=%q, agent=%q, mark_read=true) 读取并响应。",
					post.Seq, post.Type, sess.ID, lead.Name,
				)
			} else {
				prompt = fmt.Sprintf(
					"[HIVE 协作唤醒 #%d] 收到 @%s 的 %s 汇报，请调用 MCP hive_read(session_id=%q, agent=%q, mark_read=true) 审阅并汇总。",
					post.Seq, post.Author, post.Type, sess.ID, lead.Name,
				)
			}
		}
		ev := TerminalWakeEvent{
			SessionID:  sess.ID,
			MemberName: lead.Name,
			TriggerSeq: post.Seq,
			PostType:   post.Type,
			Author:     post.Author,
			Prompt:     prompt,
			TS:         time.Now().Unix(),
		}
		if s.termBridge.DispatchWake(ev) {
			return
		}
	}
	// Channel 3: Codex reverse-wake queue for bound interactive codex leads.
	if s.waker != nil {
		s.waker.WakeIfNeeded(context.Background(), sess, lead, post)
	}
}

func (s *Server) requireLeadOrCoordinatorOrHuman(ctx context.Context, sessionID, actor string) error {
	actor = strings.TrimSpace(strings.TrimPrefix(actor, "@"))
	if actor == "" || actor == "human" {
		return nil
	}
	sess, err := s.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	m, err := s.store.GetMember(ctx, sessionID, actor)
	if err != nil {
		return fmt.Errorf("%w: unknown actor %q", store.ErrPermissionDenied, actor)
	}
	if !sess.IsLeadMember(m) {
		return fmt.Errorf("%w: 仅会话主控（@coord / Solo 主智能体）或 @human 可执行该操作，@%s (%s) 无权调用", store.ErrPermissionDenied, m.Name, m.Role)
	}
	return nil
}

func (s *Server) handleSpawnWorker(ctx context.Context, p SpawnWorkerParams) (*SpawnWorkerResult, error) {
	sess, err := s.store.GetSession(ctx, p.SessionID)
	if err != nil {
		return nil, err
	}
	actor := strings.TrimSpace(strings.TrimPrefix(p.Actor, "@"))
	if actor == "" {
		if lead := s.findSessionLead(ctx, sess); lead != nil {
			actor = lead.Name
		} else {
			actor = "coord"
		}
	}
	if err := s.requireLeadOrCoordinatorOrHuman(ctx, p.SessionID, actor); err != nil {
		return nil, err
	}
	cfg, err := config.LoadRepoConfig(sess.RepoRoot)
	if err != nil {
		return nil, err
	}

	lifecycle := strings.ToLower(strings.TrimSpace(p.Lifecycle))
	if err := config.ValidateLifecycle(lifecycle); err != nil {
		return nil, err
	}
	if lifecycle == "" {
		if sess.IsSolo() {
			lifecycle = "ephemeral"
		} else {
			lifecycle = "persistent"
		}
	}

	ws := strings.TrimSpace(p.WorkspaceMode)
	scopePath := strings.TrimSpace(p.ScopePath)
	if ws == "" {
		if scopePath != "" {
			ws = "scoped_dir"
		} else {
			ws = "worktree"
		}
	}
	// If spawning with workspace="inherit" when this session already has an active inherit member,
	// gracefully downgrade to isolated "worktree" (or "scoped_dir" for non-Git repos).
	if ws == "inherit" {
		if existingMembers, merr := s.store.ListMembers(ctx, p.SessionID); merr == nil {
			for _, em := range existingMembers {
				if em.State != "killed" && em.State != "retired" && em.WorkspaceMode == "inherit" {
					ws = "worktree"
					break
				}
			}
		}
	}
	// Non-Git fallback: workspace="worktree" becomes scoped_dir isolation instead of falling back to unisolated root.
	if ws == "worktree" {
		checkRoot := sess.RepoRoot
		if strings.TrimSpace(p.PrimaryRepo) != "" {
			if cand := gate.ResolveMemberRepoWorkDir(sess, &store.Member{PrimaryRepo: p.PrimaryRepo}, ""); cand != "" {
				checkRoot = cand
			}
		}
		if !worktree.IsGitRepo(checkRoot) {
			ws = "scoped_dir"
		}
	}

	// Hard guardrail: TTL applies strictly to ephemeral burst workers.
	// Persistent members never expire automatically (even if an LLM passes a ttl hint)
	// and remain alive across Hive.app restarts until explicitly retired by @coord or @human.
	var ttlExpPtr *int64
	ttlLabel := "none"
	if lifecycle == "ephemeral" {
		ttlStr := strings.TrimSpace(p.TTL)
		if ttlStr != "" {
			ttlDur, err := time.ParseDuration(ttlStr)
			if err != nil || ttlDur <= 0 {
				return nil, fmt.Errorf("无效的 TTL 参数 %q", ttlStr)
			}
			v := time.Now().Unix() + int64(ttlDur.Seconds())
			ttlExpPtr = &v
			ttlLabel = ttlStr
		} else {
			ttlDur := 20 * time.Minute
			v := time.Now().Unix() + int64(ttlDur.Seconds())
			ttlExpPtr = &v
			ttlLabel = "20m"
		}
	}

	createdBy := "coord"
	if actor == "human" {
		createdBy = "human"
	} else if sess.IsSolo() {
		createdBy = "lead"
	}
	name := strings.TrimSpace(strings.TrimPrefix(p.Name, "@"))
	addIn := store.AddMemberInput{
		SessionID:       p.SessionID,
		Name:            name,
		Role:            p.Role,
		Driver:          p.Driver,
		Model:           p.Model,
		WorkspaceMode:   ws,
		CreatedBy:       createdBy,
		MaxTotalMembers: cfg.Limits.MaxTotalMembers,
		TTLExpiresAt:    ttlExpPtr,
		PrimaryRepo:     p.PrimaryRepo,
		RemotePeer:      p.RemotePeer,
		Lifecycle:       lifecycle,
		ScopePath:       scopePath,
	}
	m, err := s.store.AddMember(ctx, addIn)
	if err != nil && ws == "inherit" && errors.Is(err, store.ErrMainTreeOccupied) {
		// Another active Hive Session occupies this repo's main tree: auto-downgrade to isolated worktree/scoped_dir.
		if worktree.IsGitRepo(sess.RepoRoot) {
			addIn.WorkspaceMode = "worktree"
		} else {
			addIn.WorkspaceMode = "scoped_dir"
		}
		m, err = s.store.AddMember(ctx, addIn)
	}
	if err != nil {
		return nil, err
	}
	if m.WorkspaceMode == "scoped_dir" {
		scopeDir := gate.ResolveMemberRepoWorkDir(sess, m, "")
		if scopeDir != "" {
			if mkErr := os.MkdirAll(scopeDir, 0o755); mkErr != nil {
				_ = s.store.RemoveMember(ctx, p.SessionID, m.Name)
				return nil, fmt.Errorf("创建隔离目录 %s 失败: %w", scopeDir, mkErr)
			}
		}
	} else if m.WorkspaceMode == "worktree" {
		wtRepo := sess.RepoRoot
		if strings.TrimSpace(m.PrimaryRepo) != "" {
			if cand := gate.ResolveMemberRepoWorkDir(sess, m, ""); cand != "" && worktree.IsGitRepo(cand) {
				wtRepo = cand
			}
		}
		if worktree.IsGitRepo(wtRepo) {
			wtPath, br, wtErr := s.createWorktreeWithSharedDirs(wtRepo, sess.ID, sess.Name, m.Name, cfg.Worktree.SharedDirs)
			if wtErr != nil {
				_ = s.store.RemoveMember(ctx, p.SessionID, m.Name)
				return nil, wtErr
			}
			if err := s.store.SetMemberWorktree(ctx, p.SessionID, m.Name, wtPath, br); err != nil {
				return nil, err
			}
			m.WorktreePath = wtPath
			m.BranchName = br
		}
	}

	s.hub.Publish(StreamEvent{
		SessionID:  p.SessionID,
		Kind:       "member",
		TS:         time.Now().Unix(),
		Summary:    fmt.Sprintf("spawned @%s (%s/%s, %s/%s, ttl=%s)", m.Name, m.Role, m.Driver, m.WorkspaceMode, m.Lifecycle, ttlLabel),
		MemberName: m.Name,
		Member:     m,
	})

	briefBody := strings.TrimSpace(p.Brief)
	if briefBody == "" {
		briefBody = fmt.Sprintf("你已加入 Hive Session %s (%s)，请先查看态势并开始执行任务。", sess.ID, sess.Name)
	}
	lockRepo := m.PrimaryRepo
	if m.WorkspaceMode == "scoped_dir" {
		lockRepo = gate.ResolveMemberRepoWorkDir(sess, m, "")
	}
	post, lease, err := s.store.CreatePost(ctx, store.CreatePostInput{
		SessionID:          p.SessionID,
		Author:             actor,
		Mentions:           []string{m.Name},
		Type:               "BRIEF",
		Title:              fmt.Sprintf("动态派单：@%s (%s)", m.Name, m.Role),
		Body:               briefBody,
		LockTo:             "keep",
		LockRepo:           lockRepo,
		EnforceLockHandoff: cfg.Gates.EnforceLockHandoff,
	})
	if err != nil {
		return nil, err
	}
	s.hub.Publish(StreamEvent{
		SessionID: p.SessionID,
		Kind:      "post",
		TS:        post.CreatedAt,
		Summary:   fmt.Sprintf("#%d [BRIEF] @%s -> @%s: %s", post.Seq, post.Author, m.Name, post.Title),
		Post:      post,
		Lease:     lease,
	})
	if !p.Wait {
		s.scheduler.EnqueueMembers(p.SessionID, m.Name)
		return &SpawnWorkerResult{Member: *m, Post: *post, Lease: *lease}, nil
	}

	// Synchronous barrier wait mode (`wait=true`): subscribe & mark actor as an active waiter
	// BEFORE enqueuing so no event is missed and interactive PTY Bridge won't double-wake.
	ch, cancel := s.hub.Subscribe(p.SessionID)
	defer cancel()
	if actor != "" && actor != "human" {
		s.incActiveWaiter(p.SessionID, actor)
		defer s.decActiveWaiter(p.SessionID, actor)
	}

	s.scheduler.EnqueueMembers(p.SessionID, m.Name)

	timeoutSecs := p.WaitTimeoutSecs
	if timeoutSecs <= 0 {
		timeoutSecs = 300
	} else if timeoutSecs > 1800 {
		timeoutSecs = 1800
	}
	timer := time.NewTimer(time.Duration(timeoutSecs) * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	timedOut := false
	for s.scheduler.IsMemberPendingOrActive(ctx, p.SessionID, m.Name) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			timedOut = true
		case <-ch:
		case <-ticker.C:
		}
		if timedOut {
			break
		}
	}

	freshMember := *m
	if latestM, merr := s.store.GetMember(ctx, p.SessionID, m.Name); merr == nil && latestM != nil {
		freshMember = *latestM
	}
	freshLease := *lease
	if latestL, lerr := s.store.GetLease(ctx, p.SessionID); lerr == nil && latestL != nil {
		freshLease = *latestL
	}
	var deliverables []store.BoardPost
	if posts, rerr := s.store.ReadPosts(ctx, store.ReadPostsInput{
		SessionID: p.SessionID,
		Agent:     actor,
		SinceSeq:  post.Seq,
		FullBody:  true,
	}); rerr == nil {
		for _, bp := range posts {
			if bp.Author == m.Name {
				deliverables = append(deliverables, bp)
			}
		}
	}
	return &SpawnWorkerResult{
		Member:       freshMember,
		Post:         *post,
		Lease:        freshLease,
		Waited:       true,
		TimedOut:     timedOut,
		Deliverables: deliverables,
	}, nil
}

func (s *Server) handleRetireWorker(ctx context.Context, p RetireWorkerParams) (*store.Member, error) {
	sess, err := s.store.GetSession(ctx, p.SessionID)
	if err != nil {
		return nil, err
	}
	actor := strings.TrimSpace(strings.TrimPrefix(p.Actor, "@"))
	if actor == "" {
		if lead := s.findSessionLead(ctx, sess); lead != nil {
			actor = lead.Name
		} else {
			actor = "coord"
		}
	}
	if err := s.requireLeadOrCoordinatorOrHuman(ctx, p.SessionID, actor); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(strings.TrimPrefix(p.Name, "@"))
	if name == "coord" {
		return nil, fmt.Errorf("%w: 禁止销毁总协调官 @coord", store.ErrPermissionDenied)
	}
	m, err := s.store.GetMember(ctx, p.SessionID, name)
	if err != nil {
		return nil, err
	}
	if sess.IsLeadMember(m) {
		return nil, fmt.Errorf("%w: 禁止销毁会话主控 @%s", store.ErrPermissionDenied, m.Name)
	}

	if m.ActiveTurnPID > 0 {
		_ = sysproc.KillProcessTree(m.ActiveTurnPID)
	}
	s.scheduler.CancelMemberTurn(p.SessionID, name)

	if p.CleanWorktree && m.WorktreePath != "" && worktree.IsManagedWorktreePath(s.paths.Root, m.WorktreePath) {
		if err := worktree.Remove(sess.RepoRoot, m.WorktreePath, m.BranchName, p.Force); err != nil {
			return nil, err
		}
	}
	retired, err := s.store.RetireMember(ctx, p.SessionID, name, "retired_by_"+actor)
	if err != nil {
		return nil, err
	}
	s.hub.Publish(StreamEvent{
		SessionID:  p.SessionID,
		Kind:       "member",
		TS:         time.Now().Unix(),
		Summary:    fmt.Sprintf("retired @%s", retired.Name),
		MemberName: retired.Name,
		Member:     retired,
	})
	return retired, nil
}

func (s *Server) postSystemAlert(ctx context.Context, sessionID, title, body, verdict string) {
	sess, err := s.store.GetSession(ctx, sessionID)
	if err != nil {
		return
	}
	post, lease, err := s.store.CreatePost(ctx, store.CreatePostInput{
		SessionID:          sessionID,
		Author:             "system",
		Mentions:           []string{"coord", "human"},
		Type:               "SYSTEM_ALERT",
		Title:              title,
		Body:               body,
		Verdict:            verdict,
		LockTo:             "keep",
		EnforceLockHandoff: false,
	})
	if err != nil {
		return
	}
	s.hub.Publish(StreamEvent{
		SessionID: sessionID,
		Kind:      "post",
		TS:        post.CreatedAt,
		Summary:   fmt.Sprintf("#%d [SYSTEM_ALERT] %s", post.Seq, post.Title),
		Post:      post,
		Lease:     lease,
	})
	if lead := s.findSessionLead(ctx, sess); lead != nil {
		s.dispatchLeadWake(sess, lead, post, "")
	}
	s.notifyExternalBridgeIfNeeded(ctx, sess, nil, post)
}

func (s *Server) completeAndAdvancePlanDAG(ctx context.Context, sessionID, completeThreadID, commitSHA string, postSeq int) (*store.Session, error) {
	sess, err := s.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	var spec store.PlanSpec
	if strings.TrimSpace(sess.PlanJSON) != "" {
		if err := json.Unmarshal([]byte(sess.PlanJSON), &spec); err != nil {
			return nil, fmt.Errorf("parse session plan_json: %w", err)
		}
	}
	found := false
	for i := range spec.Threads {
		if strings.TrimSpace(spec.Threads[i].ID) == completeThreadID {
			spec.Threads[i].Status = "done"
			if strings.TrimSpace(commitSHA) != "" {
				spec.Threads[i].CommitSHA = strings.TrimSpace(commitSHA)
			}
			if postSeq > 0 {
				spec.Threads[i].PostSeq = postSeq
			}
			found = true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("%w: thread %q not found in session plan", store.ErrInvalidPlanDAG, completeThreadID)
	}
	if err := store.ValidatePlanDAG(spec.Threads); err != nil {
		return nil, err
	}
	return s.persistPlanAndUnlockDownstream(ctx, sessionID, spec)
}

func (s *Server) persistPlanAndUnlockDownstream(ctx context.Context, sessionID string, spec store.PlanSpec) (*store.Session, error) {
	ready := store.ComputeReadyThreads(spec.Threads)
	readyIDs := make(map[string]bool, len(ready))
	for _, rt := range ready {
		// Only auto-promote downstream threads that declare explicit DAG dependencies.
		if len(rt.Deps) > 0 && strings.TrimSpace(rt.ID) != "" {
			readyIDs[strings.TrimSpace(rt.ID)] = true
		}
	}

	var unlocked []store.PlanThread
	var unlockedOwners []string
	seenOwners := map[string]bool{}
	for i := range spec.Threads {
		id := strings.TrimSpace(spec.Threads[i].ID)
		if !readyIDs[id] {
			continue
		}
		spec.Threads[i].Status = "in_progress"
		unlocked = append(unlocked, spec.Threads[i])
		owner := strings.TrimPrefix(strings.TrimSpace(spec.Threads[i].Owner), "@")
		if owner != "" && owner != "coord" && owner != "human" && owner != "system" && !seenOwners[owner] {
			seenOwners[owner] = true
			unlockedOwners = append(unlockedOwners, owner)
		}
	}

	planBytes, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	sess, err := s.store.UpdateSessionPlan(ctx, sessionID, string(planBytes))
	if err != nil {
		return nil, err
	}
	s.hub.Publish(StreamEvent{
		SessionID: sessionID,
		Kind:      "plan",
		TS:        sess.UpdatedAt,
		Summary:   fmt.Sprintf("plan updated: %s", spec.GoalTitle),
		PlanJSON:  sess.PlanJSON,
	})

	if len(unlocked) > 0 {
		// Validate that unlocked owners actually exist in session before mentioning them.
		memberSet := map[string]bool{}
		if members, merr := s.store.ListMembers(ctx, sessionID); merr == nil {
			for _, m := range members {
				memberSet[m.Name] = true
			}
		}
		var validMentions []string
		for _, o := range unlockedOwners {
			if memberSet[o] {
				validMentions = append(validMentions, o)
			}
		}

		var descParts []string
		var idList []string
		for _, t := range unlocked {
			idList = append(idList, t.ID)
			ownerStr := t.Owner
			if ownerStr == "" {
				ownerStr = "未指派"
			} else {
				ownerStr = "@" + strings.TrimPrefix(ownerStr, "@")
			}
			descParts = append(descParts, fmt.Sprintf("- `%s` %s（Owner: %s，前置 `%s` 已全部完成）",
				t.ID, t.Name, ownerStr, strings.Join(t.Deps, ",")))
		}
		post, lease, perr := s.store.CreatePost(ctx, store.CreatePostInput{
			SessionID:          sessionID,
			Author:             "system",
			Mentions:           validMentions,
			Type:               "BRIEF",
			Title:              fmt.Sprintf("DAG 解锁：下游线程 %s 已自动推进为 in_progress", strings.Join(idList, ", ")),
			Body:               strings.Join(descParts, "\n"),
			LockTo:             "keep",
			EnforceLockHandoff: false,
		})
		if perr == nil && post != nil {
			s.hub.Publish(StreamEvent{
				SessionID: sessionID,
				Kind:      "post",
				TS:        post.CreatedAt,
				Summary:   fmt.Sprintf("#%d [BRIEF] DAG unlocked %s", post.Seq, strings.Join(idList, ",")),
				Post:      post,
				Lease:     lease,
			})
		}
		if len(validMentions) > 0 {
			s.scheduler.EnqueueMembers(sessionID, validMentions...)
		}
	}
	return sess, nil
}

func (s *Server) createWorktreeWithSharedDirs(repoRoot, sessionID, sessionName, memberName string, sharedDirs []string) (string, string, error) {
	wtPath, br, err := worktree.Create(s.paths.Root, repoRoot, sessionID, sessionName, memberName)
	if err != nil {
		return "", "", err
	}
	_, _ = worktree.LinkSharedDirs(repoRoot, wtPath, sharedDirs)
	return wtPath, br, nil
}
