package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/gate"
	"github.com/wanyakun/hive/internal/memory"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/sysproc"
	"github.com/wanyakun/hive/internal/worktree"
)

type activeTurnEntry struct {
	turnID string
	pid    int
	cancel context.CancelFunc
}

// Scheduler drives event-triggered, on-demand headless worker turns strictly isolated per session_id.
type Scheduler struct {
	srv *Server

	mu            sync.Mutex
	enabled       bool
	drivers       map[string]driver.Driver
	activeTurns   map[string]activeTurnEntry // key: sessionID + ":" + memberName
	circuitBroken map[string]string          // key: sessionID + ":" + memberName -> breaker reason
	sessionCount  map[string]int             // sessionID -> active running turns
	pending       map[string]map[string]bool // sessionID -> set of member names awaiting a turn slot
	wg            sync.WaitGroup
}

func newScheduler(srv *Server) *Scheduler {
	return &Scheduler{
		srv:           srv,
		enabled:       true,
		drivers:       driver.NewDefaultDrivers(),
		activeTurns:   make(map[string]activeTurnEntry),
		circuitBroken: make(map[string]string),
		sessionCount:  make(map[string]int),
		pending:       make(map[string]map[string]bool),
	}
}

func (sc *Scheduler) SetEnabled(enabled bool) {
	sc.mu.Lock()
	sc.enabled = enabled
	sc.mu.Unlock()
}

func (sc *Scheduler) SetDrivers(drivers map[string]driver.Driver) {
	sc.mu.Lock()
	sc.drivers = make(map[string]driver.Driver, len(drivers))
	for k, v := range drivers {
		sc.drivers[k] = v
	}
	sc.mu.Unlock()
}

func turnKey(sessionID, memberName string) string {
	return sessionID + ":" + memberName
}

func (sc *Scheduler) HasActiveTurn(sessionID, memberName string) bool {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	_, ok := sc.activeTurns[turnKey(sessionID, memberName)]
	return ok
}

func (sc *Scheduler) CancelMemberTurn(sessionID, memberName string) {
	sc.mu.Lock()
	entry, ok := sc.activeTurns[turnKey(sessionID, memberName)]
	if p := sc.pending[sessionID]; p != nil {
		delete(p, memberName)
	}
	sc.mu.Unlock()
	if ok && entry.cancel != nil {
		entry.cancel()
	}
	if ok && entry.pid > 0 {
		_ = sysproc.KillProcessTree(entry.pid)
	}
}

// TripCircuitBreaker records an L0 resource guard reason so runMemberTurn preserves the exact
// circuit-breaker reason instead of overwriting it with context.Canceled or generic turn_error,
// removes any queued pending wake, cancels the active turn context, and kills the full process tree.
func (sc *Scheduler) TripCircuitBreaker(sessionID, memberName, reason string) {
	key := turnKey(sessionID, memberName)
	sc.mu.Lock()
	if strings.TrimSpace(reason) != "" {
		sc.circuitBroken[key] = strings.TrimSpace(reason)
	}
	entry, ok := sc.activeTurns[key]
	if p := sc.pending[sessionID]; p != nil {
		delete(p, memberName)
	}
	sc.mu.Unlock()
	if ok && entry.cancel != nil {
		entry.cancel()
	}
	if ok && entry.pid > 0 {
		_ = sysproc.KillProcessTree(entry.pid)
	}
}

func (sc *Scheduler) consumeCircuitBreaker(sessionID, memberName string) string {
	key := turnKey(sessionID, memberName)
	sc.mu.Lock()
	defer sc.mu.Unlock()
	reason := sc.circuitBroken[key]
	delete(sc.circuitBroken, key)
	return reason
}

func (sc *Scheduler) CancelSessionTurns(sessionID string) {
	sc.mu.Lock()
	var cancels []context.CancelFunc
	var pids []int
	prefix := sessionID + ":"
	for k, entry := range sc.activeTurns {
		if len(k) > len(prefix) && k[:len(prefix)] == prefix {
			if entry.cancel != nil {
				cancels = append(cancels, entry.cancel)
			}
			if entry.pid > 0 {
				pids = append(pids, entry.pid)
			}
		}
	}
	delete(sc.pending, sessionID)
	sc.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	for _, pid := range pids {
		_ = sysproc.KillProcessTree(pid)
	}
}

func (sc *Scheduler) CancelAllAndWait() {
	sc.mu.Lock()
	var cancels []context.CancelFunc
	var pids []int
	for _, entry := range sc.activeTurns {
		if entry.cancel != nil {
			cancels = append(cancels, entry.cancel)
		}
		if entry.pid > 0 {
			pids = append(pids, entry.pid)
		}
	}
	sc.pending = make(map[string]map[string]bool)
	sc.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	for _, pid := range pids {
		_ = sysproc.KillProcessTree(pid)
	}
	sc.wg.Wait()
}

// EnqueueMembers marks candidate members in sessionID as needing a turn and drains available concurrency slots.
func (sc *Scheduler) EnqueueMembers(sessionID string, memberNames ...string) {
	sc.mu.Lock()
	if !sc.enabled {
		sc.mu.Unlock()
		return
	}
	if sc.pending[sessionID] == nil {
		sc.pending[sessionID] = make(map[string]bool)
	}
	for _, name := range memberNames {
		if name != "" && name != "coord" && name != "human" && name != "system" {
			sc.pending[sessionID][name] = true
		}
	}
	sc.mu.Unlock()
	sc.drainSession(sessionID)
}

// NotifyPost routes newly created board posts to mentioned non-coordinator members and new lock holders.
// Silent status posts (e.g. PROGRESS or Silent=true) never wake downstream workers.
func (sc *Scheduler) NotifyPost(sessionID string, post *store.BoardPost, lease *store.WriteLease) {
	if post == nil || post.Silent {
		return
	}
	var targets []string
	seen := map[string]bool{}
	for _, m := range post.Mentions {
		if m != post.Author && m != "coord" && m != "human" && !seen[m] {
			seen[m] = true
			targets = append(targets, m)
		}
	}
	if lease != nil && lease.OwnerMember != "" && lease.OwnerMember != post.Author && lease.OwnerMember != "coord" {
		verdictUpper := strings.ToUpper(strings.TrimSpace(post.Verdict))
		shouldWakeLockOwner := post.Type == "PATCH" ||
			(post.Type == "REVIEW" && verdictUpper == "CHANGES_REQUESTED")
		if !seen[lease.OwnerMember] && shouldWakeLockOwner {
			seen[lease.OwnerMember] = true
			targets = append(targets, lease.OwnerMember)
		}
	}
	if len(targets) > 0 {
		sc.EnqueueMembers(sessionID, targets...)
	}
}

// HasActiveEphemeralWorkers reports whether sessionID has any other ephemeral worker currently
// running a turn or queued in pending (used by Batch Wake Bridge to coalesce fan-out wakes).
func (sc *Scheduler) HasActiveEphemeralWorkers(ctx context.Context, sessionID, excludeMember string) bool {
	exclude := strings.TrimPrefix(strings.TrimSpace(excludeMember), "@")
	members, err := sc.srv.store.ListMembers(ctx, sessionID)
	if err != nil {
		return false
	}
	sc.mu.Lock()
	pendSet := sc.pending[sessionID]
	activeSnapshot := make(map[string]bool, len(sc.activeTurns))
	prefix := sessionID + ":"
	for k := range sc.activeTurns {
		if strings.HasPrefix(k, prefix) {
			activeSnapshot[strings.TrimPrefix(k, prefix)] = true
		}
	}
	pendingSnapshot := make(map[string]bool, len(pendSet))
	for k := range pendSet {
		pendingSnapshot[k] = true
	}
	sc.mu.Unlock()

	for _, m := range members {
		if m.Name == exclude || !m.IsEphemeral() {
			continue
		}
		if m.State == "killed" || m.State == "retired" || m.State == "failed" || m.State == "hibernated" {
			continue
		}
		if m.State == "working" || activeSnapshot[m.Name] || pendingSnapshot[m.Name] {
			return true
		}
	}
	return false
}

// IsMemberPendingOrActive reports whether memberName in sessionID is still queued, running an active
// headless turn, or marked working in the store. Used by synchronous `worker.spawn(wait=true)` callers.
func (sc *Scheduler) IsMemberPendingOrActive(ctx context.Context, sessionID, memberName string) bool {
	name := strings.TrimPrefix(strings.TrimSpace(memberName), "@")
	if name == "" {
		return false
	}
	sc.mu.Lock()
	_, isActive := sc.activeTurns[turnKey(sessionID, name)]
	isPending := sc.pending[sessionID] != nil && sc.pending[sessionID][name]
	sc.mu.Unlock()
	if isActive || isPending {
		return true
	}
	m, err := sc.srv.store.GetMember(ctx, sessionID, name)
	if err != nil || m == nil {
		return false
	}
	return m.State == "working"
}

func (sc *Scheduler) drainSession(sessionID string) {
	ctx := context.Background()
	sess, err := sc.srv.store.GetSession(ctx, sessionID)
	if err != nil || sess.Status != "active" {
		return
	}
	cfg, err := config.LoadRepoConfig(sess.RepoRoot)
	if err != nil {
		cfg = config.DefaultConfig()
	}
	maxConc := cfg.Limits.MaxConcurrentTurns
	if maxConc < 1 {
		maxConc = 1
	}

	sc.mu.Lock()
	if !sc.enabled {
		sc.mu.Unlock()
		return
	}
	pendSet := sc.pending[sessionID]
	if len(pendSet) == 0 {
		sc.mu.Unlock()
		return
	}
	var candidates []string
	for name := range pendSet {
		candidates = append(candidates, name)
	}
	sc.mu.Unlock()

	for _, name := range candidates {
		m, err := sc.srv.store.GetMember(ctx, sessionID, name)
		if err != nil {
			sc.removePending(sessionID, name)
			continue
		}
		if m.Role == "coordinator" || sess.IsLeadMember(m) || m.State == "hibernated" || m.State == "killed" || m.State == "retired" {
			sc.removePending(sessionID, name)
			continue
		}

		// Channel A (Co-Pilot Live Terminal): if the user has an interactive CLI open for this member,
		// wake the live terminal directly (zero split-brain, visible in place) instead of blocking or spawning a conflicting process.
		if sc.srv.termBridge != nil && sc.srv.termBridge.HasLiveTerminal(sessionID, name) {
			unread, uerr := sc.srv.store.ReadPosts(ctx, store.ReadPostsInput{
				SessionID: sessionID,
				Agent:     m.Name,
				SinceSeq:  m.LastReadSeq,
				FullBody:  false,
			})
			if uerr == nil {
				triggerSeq := m.LastReadSeq
				postType := "TASK"
				author := "coord"
				if len(unread) > 0 {
					latest := unread[len(unread)-1]
					triggerSeq = latest.Seq
					postType = latest.Type
					author = latest.Author
				}
				prompt := fmt.Sprintf(
					"[HIVE 自动任务 #%d] 收到 @%s 的新协作消息 (%s)，请立即调用 MCP hive_read(session_id=%q, agent=%q, mark_read=true) 读取未读任务并执行，完成后调用 hive_post 回报。",
					triggerSeq, author, postType, sessionID, m.Name,
				)
				ev := TerminalWakeEvent{
					SessionID:  sessionID,
					MemberName: m.Name,
					TriggerSeq: triggerSeq,
					PostType:   postType,
					Author:     author,
					Prompt:     prompt,
					TS:         time.Now().Unix(),
				}
				if sc.srv.termBridge.DispatchWake(ev) {
					sc.removePending(sessionID, name)
					sc.emitTurnEvent(ctx, sessionID, "co-pilot", m.Name, "terminal_wake",
						fmt.Sprintf("⚡ 已向 @%s 的在线终端自动推送新任务唤醒 (#%d)", m.Name, triggerSeq),
						prompt, 0, 0)
					continue
				}
			}
		}

		// L0 Low-Disk Swap Guard: pause dispatching new headless turns when system volume free space
		// drops below min_free_disk_gb so runaway swap cannot wedge the host.
		if cfg.Limits.MinFreeDiskGB > 0 {
			if freeGB := sc.srv.inspectFreeDiskGB(os.TempDir()); freeGB >= 0 && freeGB < float64(cfg.Limits.MinFreeDiskGB) {
				nowUnix := time.Now().Unix()
				if sc.srv.shouldEmitLowDiskAlert(sessionID, nowUnix) {
					sc.srv.postSystemAlert(
						ctx,
						sessionID,
						fmt.Sprintf("L0 磁盘熔断：系统盘剩余 %.2f GiB < %d GiB，已暂停派发新无头任务", freeGB, cfg.Limits.MinFreeDiskGB),
						fmt.Sprintf("检测到系统盘（`%s`）可用空间仅 `%.2f GiB`，低于安全下限 `%d GiB`（`min_free_disk_gb`）。为防止 macOS Swap 膨胀拖垮宿主机，内核已暂停派发新的无头 Turn，请清理系统盘空间后恢复。", os.TempDir(), freeGB, cfg.Limits.MinFreeDiskGB),
						"",
					)
				}
				return
			}
		}

		sc.mu.Lock()
		if !sc.enabled {
			sc.mu.Unlock()
			return
		}
		if _, running := sc.activeTurns[turnKey(sessionID, name)]; running {
			// Leave pending so it will re-check once the active turn finishes.
			sc.mu.Unlock()
			continue
		}
		if sc.sessionCount[sessionID] >= maxConc {
			sc.mu.Unlock()
			return
		}
		var drv driver.Driver
		if strings.TrimSpace(m.RemotePeer) == "" {
			var ok bool
			drv, ok = sc.drivers[m.Driver]
			if !ok {
				delete(sc.pending[sessionID], name)
				sc.mu.Unlock()
				continue
			}
		}

		timeoutMins := cfg.Limits.TurnTimeoutMins
		if timeoutMins <= 0 {
			timeoutMins = 45
		}
		parentCtx := sc.srv.baseCtx()
		turnCtx, cancel := context.WithTimeout(parentCtx, time.Duration(timeoutMins)*time.Minute)
		delete(sc.circuitBroken, turnKey(sessionID, name))
		sc.activeTurns[turnKey(sessionID, name)] = activeTurnEntry{cancel: cancel}
		sc.sessionCount[sessionID]++
		delete(sc.pending[sessionID], name)
		sc.wg.Add(1)
		sc.mu.Unlock()

		go sc.runMemberTurn(turnCtx, cancel, sess, cfg, *m, drv)
	}
}

func (sc *Scheduler) removePending(sessionID, name string) {
	sc.mu.Lock()
	if p := sc.pending[sessionID]; p != nil {
		delete(p, name)
	}
	sc.mu.Unlock()
}

func (sc *Scheduler) runMemberTurn(
	turnCtx context.Context,
	cancel context.CancelFunc,
	sess *store.Session,
	cfg *config.Config,
	member store.Member,
	drv driver.Driver,
) {
	defer sc.wg.Done()
	defer cancel()
	defer func() {
		sc.mu.Lock()
		delete(sc.activeTurns, turnKey(sess.ID, member.Name))
		sc.sessionCount[sess.ID]--
		if sc.sessionCount[sess.ID] <= 0 {
			delete(sc.sessionCount, sess.ID)
		}
		sc.mu.Unlock()
		// Drain next queued member in this session if any slot freed up.
		sc.drainSession(sess.ID)
	}()

	bgCtx := context.Background()
	unread, err := sc.srv.store.ReadPosts(bgCtx, store.ReadPostsInput{
		SessionID: sess.ID,
		Agent:     member.Name,
		SinceSeq:  member.LastReadSeq,
		FullBody:  false,
	})
	if err != nil {
		return
	}
	triggerSeq := member.LastReadSeq
	reviewRound := 1
	if len(unread) > 0 {
		triggerSeq = unread[len(unread)-1].Seq
		reviewRound = unread[len(unread)-1].ReviewRound
	}
	lease, err := sc.srv.store.GetRepoLease(bgCtx, sess.ID, member.PrimaryRepo)
	if err != nil {
		lease, err = sc.srv.store.GetLease(bgCtx, sess.ID)
		if err != nil {
			return
		}
	}

	turn, err := sc.srv.store.StartTurn(bgCtx, store.StartTurnInput{
		SessionID:  sess.ID,
		MemberName: member.Name,
		TriggerSeq: triggerSeq,
		Driver:     member.Driver,
		Model:      member.Model,
	})
	if err != nil {
		return
	}
	sc.mu.Lock()
	if e, ok := sc.activeTurns[turnKey(sess.ID, member.Name)]; ok {
		e.turnID = turn.ID
		sc.activeTurns[turnKey(sess.ID, member.Name)] = e
	}
	sc.mu.Unlock()

	if updated, err := sc.srv.store.GetMember(bgCtx, sess.ID, member.Name); err == nil {
		sc.srv.hub.Publish(StreamEvent{
			SessionID:  sess.ID,
			Kind:       "member",
			TS:         time.Now().Unix(),
			Summary:    fmt.Sprintf("@%s state -> working (turn %s)", member.Name, turn.ID),
			MemberName: member.Name,
			TurnID:     turn.ID,
			Member:     updated,
		})
	}
	sc.emitTurnEvent(bgCtx, sess.ID, turn.ID, member.Name, "turn_start",
		fmt.Sprintf("开始无头执行 (%s / trigger #%d)", member.Driver, triggerSeq), "", 0, 0)

	workDir := gate.ResolveMemberRepoWorkDir(sess, &member, "")
	soulContent := memory.LoadMemberSoul(sess.RepoRoot, member.Name, member.Role)
	var atlasContent string
	if atlasDoc, aerr := memory.ReadAtlas(sess.RepoRoot); aerr == nil && atlasDoc != nil && atlasDoc.Exists {
		atlasContent = memory.PromptAtlasExcerpt(atlasDoc.Content)
	}
	var memoryContent string
	if memDoc, merr := memory.ReadMemory(sess.RepoRoot); merr == nil && memDoc != nil {
		memoryContent = memory.PromptExcerpt(memDoc.Content)
	}
	effGov := sess.EffectiveGovernance(cfg.Gates.EnforceLockHandoff)
	forceFixOnReview := (effGov == "" || effGov == "adversarial") && gate.ShouldForceFixOnReview(cfg.Gates, reviewRound)
	prompt := driver.BuildTurnPrompt(driver.PromptInput{
		Session:          *sess,
		Member:           member,
		Lease:            *lease,
		WorkDir:          workDir,
		CharterRules:     cfg.Charter.Rules,
		SoulContent:      soulContent,
		AtlasContent:     atlasContent,
		MemoryContent:    memoryContent,
		UnreadPosts:      unread,
		ReviewRound:      reviewRound,
		Gates:            cfg.Gates,
		ForceFixOnReview: forceFixOnReview,
	})

	var acpMCP []map[string]any
	if sc.srv.mcpHub != nil {
		acpMCP = sc.srv.mcpHub.BuildACPMCPServers(member.Driver, workDir)
	}
	req := driver.TurnRequest{
		SessionID:   sess.ID,
		SessionName: sess.Name,
		RepoRoot:    sess.RepoRoot,
		WorkDir:     workDir,
		ExtraDirs:   sess.EffectiveExtraDirs(workDir),
		SocketPath:  sc.srv.paths.SocketPath,
		HiveHome:    sc.srv.paths.Root,
		TurnID:      turn.ID,
		Member:      member,
		Prompt:      prompt,
		MCPServers:  acpMCP,
	}

	var boundPID int
	var res *driver.TurnResult
	var runErr error
	if peerName := strings.TrimSpace(member.RemotePeer); peerName != "" {
		rdrv, rerr := sc.srv.ResolveRemoteDriver(peerName, member.Driver)
		if rerr != nil {
			runErr = fmt.Errorf("resolve remote peer %q: %w", peerName, rerr)
		} else {
			drv = rdrv
		}
	}
	if runErr == nil {
		if drv == nil {
			runErr = fmt.Errorf("no driver available for %q", member.Driver)
		} else {
			res, runErr = drv.RunTurn(turnCtx, req, driver.TurnHooks{
				OnPID: func(pid int) {
					boundPID = pid
					sc.mu.Lock()
					if e, ok := sc.activeTurns[turnKey(sess.ID, member.Name)]; ok {
						e.pid = pid
						sc.activeTurns[turnKey(sess.ID, member.Name)] = e
					}
					sc.mu.Unlock()
					_ = sc.srv.store.BindTurnPID(bgCtx, sess.ID, turn.ID, member.Name, pid)
				},
				OnNativeSessionID: func(nativeID string) {
					_ = sc.srv.store.BindNativeSessionID(bgCtx, sess.ID, member.Name, nativeID)
				},
				OnEvent: func(ev driver.NormalizedEvent) {
					sc.emitTurnEvent(bgCtx, sess.ID, turn.ID, member.Name, ev.Kind, ev.Summary, ev.Detail, ev.TokensIn, ev.TokensOut)
				},
			})
		}
	}

	var tokensIn, tokensOut int
	if res != nil {
		tokensIn = res.TokensIn
		tokensOut = res.TokensOut
		if res.NativeSessionID != "" {
			_ = sc.srv.store.BindNativeSessionID(bgCtx, sess.ID, member.Name, res.NativeSessionID)
		}
	}

	finishIn := store.FinishTurnInput{
		SessionID:       sess.ID,
		TurnID:          turn.ID,
		MemberName:      member.Name,
		Status:          "ok",
		TokensIn:        tokensIn,
		TokensOut:       tokensOut,
		NextMemberState: "waiting",
		AdvanceReadSeq:  triggerSeq,
	}

	var alertTitle, alertBody string
	markStale := false

	breakerReason := sc.consumeCircuitBreaker(sess.ID, member.Name)
	if breakerReason == "" {
		// Secondary DB guard so FinishTurn never clobbers a breaker reason already persisted by watchdog
		// (covering oom_circuit_breaker, swap_pressure_guard, and low_disk_swap_guard uniformly).
		if curMem, merr := sc.srv.store.GetMember(bgCtx, sess.ID, member.Name); merr == nil && curMem != nil {
			if curMem.State == "failed" && isResourceBreakerReason(curMem.StateReason) {
				breakerReason = curMem.StateReason
			}
		}
	}

	switch {
	case breakerReason != "":
		if boundPID > 0 {
			_ = sysproc.KillProcessTree(boundPID)
		}
		finishIn.Status = "error"
		finishIn.NextMemberState = "failed"
		finishIn.StateReason = breakerReason
		finishIn.ErrorMsg = "terminated by L0 resource guard: " + breakerReason
		finishIn.AdvanceReadSeq = 0
		markStale = true
	case res != nil && res.QuotaHalted:
		finishIn.Status = "quota_halted"
		finishIn.NextMemberState = "hibernated"
		finishIn.StateReason = "quota_exhausted"
		finishIn.ErrorMsg = res.QuotaReason
		finishIn.AdvanceReadSeq = 0
		alertTitle = fmt.Sprintf("成员 @%s 触发配额限制已自动休眠", member.Name)
		alertBody = fmt.Sprintf("无头 Turn `%s` 检测到 429 / Quota Exhausted（%s），内核已秒级将 `@%s` 切为 `hibernated`。请 `@coord` 决定是否调拨写锁或切换模型/单核推进。",
			turn.ID, res.QuotaReason, member.Name)
	case errors.Is(turnCtx.Err(), context.DeadlineExceeded):
		if boundPID > 0 {
			_ = sysproc.KillProcessTree(boundPID)
		}
		finishIn.Status = "timeout"
		finishIn.NextMemberState = "failed"
		finishIn.StateReason = "turn_timeout"
		finishIn.ErrorMsg = "turn execution timed out"
		finishIn.AdvanceReadSeq = 0
		markStale = true
		alertTitle = fmt.Sprintf("成员 @%s 单轮执行超时熔断", member.Name)
		alertBody = fmt.Sprintf("无头 Turn `%s` 超过 `turn_timeout_mins` 上限已强行整树终止，请 `@coord` 检查状态。", turn.ID)
	case errors.Is(turnCtx.Err(), context.Canceled):
		if boundPID > 0 {
			_ = sysproc.KillProcessTree(boundPID)
		}
		finishIn.Status = "cancelled"
		finishIn.NextMemberState = "waiting"
		finishIn.ErrorMsg = "turn cancelled"
		finishIn.AdvanceReadSeq = 0
	case runErr != nil:
		finishIn.Status = "error"
		finishIn.NextMemberState = "failed"
		finishIn.StateReason = "turn_error"
		finishIn.ErrorMsg = runErr.Error()
		finishIn.AdvanceReadSeq = 0
		markStale = true
		alertTitle = fmt.Sprintf("成员 @%s 无头执行异常退出", member.Name)
		alertBody = fmt.Sprintf("无头 Turn `%s` 异常退出：`%s`。若其持有写锁已标为 `stale_alert`，请 `@coord` 介入处理。", turn.ID, runErr.Error())
	}

	_, updatedMember, _ := sc.srv.store.FinishTurn(bgCtx, finishIn)
	sc.emitTurnEvent(bgCtx, sess.ID, turn.ID, member.Name, "turn_end",
		fmt.Sprintf("Turn 结束 (%s, in=%d out=%d)", finishIn.Status, tokensIn, tokensOut),
		finishIn.ErrorMsg, tokensIn, tokensOut)

	if updatedMember != nil {
		sc.srv.hub.Publish(StreamEvent{
			SessionID:  sess.ID,
			Kind:       "member",
			TS:         time.Now().Unix(),
			Summary:    fmt.Sprintf("@%s state -> %s (%s)", updatedMember.Name, updatedMember.State, updatedMember.StateReason),
			MemberName: updatedMember.Name,
			TurnID:     turn.ID,
			Member:     updatedMember,
		})
	}

	if markStale {
		if stales, err := sc.srv.store.MarkMemberLeasesStale(bgCtx, sess.ID, member.Name); err == nil {
			for i := range stales {
				stale := stales[i]
				sc.srv.hub.Publish(StreamEvent{
					SessionID: sess.ID,
					Kind:      "lock",
					TS:        stale.UpdatedAt,
					Summary:   fmt.Sprintf("写锁 @%s (%s) 标记为 stale_alert", stale.OwnerMember, stale.RepoRoot),
					Lease:     &stale,
				})
			}
		}
	}

	if alertTitle != "" {
		sc.srv.postSystemAlert(bgCtx, sess.ID, alertTitle, alertBody, "")
	}

	// Ephemeral burst-worker auto-retire state machine:
	// When an ephemeral worker finishes cleanly after posting a deliverable/report (and no pending QUESTION),
	// automatically retire it, release its path lease & quota slot, clean up any clean managed worktree,
	// and trigger the Lead Batch Wake Bridge once the whole burst settles.
	if member.IsEphemeral() {
		if finishIn.Status == "ok" && updatedMember != nil && updatedMember.State == "waiting" {
			sc.maybeAutoRetireEphemeral(bgCtx, sess, updatedMember, triggerSeq)
		}
		sc.srv.notifySessionLeadAfterEphemeralSettle(bgCtx, sess, member.Name)
		return
	}

	// If turn succeeded, check whether new unread posts mentioning this member arrived while running.
	if finishIn.Status == "ok" && updatedMember != nil && updatedMember.State == "waiting" {
		if freshUnread, err := sc.srv.store.ReadPosts(bgCtx, store.ReadPostsInput{
			SessionID: sess.ID,
			Agent:     member.Name,
			SinceSeq:  updatedMember.LastReadSeq,
		}); err == nil && matchPostsForWake(updatedMember, freshUnread, false) != "" {
			sc.mu.Lock()
			if sc.pending[sess.ID] == nil {
				sc.pending[sess.ID] = make(map[string]bool)
			}
			sc.pending[sess.ID][member.Name] = true
			sc.mu.Unlock()
		}
	}
}

func (sc *Scheduler) maybeAutoRetireEphemeral(ctx context.Context, sess *store.Session, m *store.Member, sinceSeq int) {
	if sess == nil || m == nil || !m.IsEphemeral() {
		return
	}
	posts, err := sc.srv.store.ReadPosts(ctx, store.ReadPostsInput{
		SessionID: sess.ID,
		SinceSeq:  sinceSeq,
		Limit:     50,
		FullBody:  false,
	})
	if err != nil {
		return
	}
	hasDeliverable := false
	hasPendingQuestion := false
	for _, p := range posts {
		if p.Author != m.Name || p.Silent {
			continue
		}
		switch p.Type {
		case "REPORT", "PATCH", "DECISION", "TELEMETRY", "REVIEW":
			hasDeliverable = true
		case "QUESTION":
			if strings.TrimSpace(p.AnsweredOption) == "" {
				hasPendingQuestion = true
			}
		}
	}
	if !hasDeliverable || hasPendingQuestion {
		return
	}

	// Protect any unmerged work in a managed Git worktree before retiring.
	if m.WorktreePath != "" && worktree.IsManagedWorktreePath(sc.srv.paths.Root, m.WorktreePath) {
		wtRepo := sess.RepoRoot
		if strings.TrimSpace(m.PrimaryRepo) != "" {
			if cand := gate.ResolveMemberRepoWorkDir(sess, m, ""); cand != "" && worktree.IsGitRepo(cand) {
				wtRepo = cand
			}
		}
		dirty, unmerged, inspErr := worktree.InspectStatus(wtRepo, m.WorktreePath, m.BranchName)
		if inspErr == nil && (dirty || unmerged > 0) {
			if hib, herr := sc.srv.store.SetMemberState(ctx, sess.ID, m.Name, "hibernated", "ephemeral_pending_merge"); herr == nil && hib != nil {
				sc.srv.hub.Publish(StreamEvent{
					SessionID:  sess.ID,
					Kind:       "member",
					TS:         time.Now().Unix(),
					Summary:    fmt.Sprintf("⚡ @%s 临时工作树存在待合并产出，已保留目录等待主控合并", m.Name),
					MemberName: m.Name,
					Member:     hib,
				})
			}
			return
		}
		_ = worktree.Remove(wtRepo, m.WorktreePath, m.BranchName, false)
	}

	if retired, rerr := sc.srv.store.RetireMember(ctx, sess.ID, m.Name, "auto_retired"); rerr == nil && retired != nil {
		sc.srv.hub.Publish(StreamEvent{
			SessionID:  sess.ID,
			Kind:       "member",
			TS:         time.Now().Unix(),
			Summary:    fmt.Sprintf("⚡ @%s 临时任务完成已自动退役并释放配额", retired.Name),
			MemberName: retired.Name,
			Member:     retired,
		})
	}
}

func (sc *Scheduler) emitTurnEvent(ctx context.Context, sessionID, turnID, memberName, kind, summary, detail string, tokensIn, tokensOut int) {
	ev, err := sc.srv.store.AppendTurnEvent(ctx, store.TurnEvent{
		SessionID:  sessionID,
		TurnID:     turnID,
		MemberName: memberName,
		Kind:       kind,
		Summary:    summary,
		Detail:     detail,
		CreatedAt:  time.Now().Unix(),
	})
	ts := time.Now().Unix()
	if err == nil && ev != nil {
		ts = ev.CreatedAt
	}
	sc.srv.hub.Publish(StreamEvent{
		SessionID:  sessionID,
		Kind:       "turn_event",
		TS:         ts,
		Summary:    summary,
		TurnID:     turnID,
		MemberName: memberName,
		EventKind:  kind,
		Detail:     detail,
		TokensIn:   tokensIn,
		TokensOut:  tokensOut,
	})
}
