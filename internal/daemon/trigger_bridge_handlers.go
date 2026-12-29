package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wanyakun/hive/internal/bridge"
	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/trigger"
)

// TriggerAddParams is the RPC payload for `trigger.add`.
type TriggerAddParams struct {
	SessionID    string `json:"session_id"`
	Kind         string `json:"kind"` // "condition" | "cron"
	Name         string `json:"name,omitempty"`
	Expr         string `json:"expr"`
	IntervalSecs int    `json:"interval_secs,omitempty"`
	TimeoutSecs  int    `json:"timeout_secs,omitempty"`
	WakeMember   string `json:"wake_member,omitempty"`
	WakePrompt   string `json:"wake_prompt,omitempty"`
	MaxRuns      int    `json:"max_runs,omitempty"`
}

// TriggerListParams is the RPC payload for `trigger.list`.
type TriggerListParams struct {
	SessionID string `json:"session_id,omitempty"`
	Status    string `json:"status,omitempty"`
}

// TriggerCancelParams is the RPC payload for `trigger.cancel`.
type TriggerCancelParams struct {
	SessionID string `json:"session_id,omitempty"`
	TriggerID string `json:"trigger_id"`
}

type triggerBridgeRuntime struct {
	mu                 sync.Mutex
	engine             *trigger.Engine
	engineOpts         trigger.Options
	notifier           *bridge.Notifier
	syncNotifyForTests bool
	inboundToken       string
	inboundTokenSet    bool
	inboundSrv         *http.Server
	inboundLn          net.Listener
	wg                 sync.WaitGroup
}

var (
	triggerBridgeMu       sync.Mutex
	triggerBridgeRuntimes = make(map[*Server]*triggerBridgeRuntime)
)

func (s *Server) getTriggerBridgeRuntime() *triggerBridgeRuntime {
	triggerBridgeMu.Lock()
	defer triggerBridgeMu.Unlock()
	rt, ok := triggerBridgeRuntimes[s]
	if !ok {
		rt = &triggerBridgeRuntime{}
		triggerBridgeRuntimes[s] = rt
	}
	return rt
}

func (s *Server) deleteTriggerBridgeRuntime() *triggerBridgeRuntime {
	triggerBridgeMu.Lock()
	defer triggerBridgeMu.Unlock()
	rt := triggerBridgeRuntimes[s]
	delete(triggerBridgeRuntimes, s)
	return rt
}

// SetBridgeNotifier overrides the outbound bridge notifier (e.g. injecting httptest.Server clients in tests).
func (s *Server) SetBridgeNotifier(n *bridge.Notifier) {
	rt := s.getTriggerBridgeRuntime()
	rt.mu.Lock()
	rt.notifier = n
	rt.mu.Unlock()
}

// SetBridgeSyncNotify toggles synchronous outbound dispatch in notifyExternalBridgeIfNeeded (for deterministic tests).
func (s *Server) SetBridgeSyncNotify(syncMode bool) {
	rt := s.getTriggerBridgeRuntime()
	rt.mu.Lock()
	rt.syncNotifyForTests = syncMode
	rt.mu.Unlock()
}

// SetBridgeInboundToken overrides the inbound webhook bearer token for BridgeHandler() (useful in tests).
func (s *Server) SetBridgeInboundToken(token string) {
	rt := s.getTriggerBridgeRuntime()
	rt.mu.Lock()
	rt.inboundToken = strings.TrimSpace(token)
	rt.inboundTokenSet = true
	rt.mu.Unlock()
}

// SetTriggerEngineOptions overrides trigger.Engine options before startTriggerAndBridge is called.
// If an engine is already running (e.g. started by Server.Start), it is stopped and cleared so the
// next startTriggerAndBridge call constructs a fresh engine with the overridden options.
func (s *Server) SetTriggerEngineOptions(opts trigger.Options) {
	rt := s.getTriggerBridgeRuntime()
	rt.mu.Lock()
	oldEng := rt.engine
	rt.engine = nil
	rt.engineOpts = opts
	rt.mu.Unlock()
	if oldEng != nil {
		oldEng.Stop()
	}
}

// TriggerEngine returns the active trigger.Engine associated with this Server (nil if not started).
func (s *Server) TriggerEngine() *trigger.Engine {
	rt := s.getTriggerBridgeRuntime()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.engine
}

// BridgeListenAddr returns the bound address of the inbound webhook bridge listener ("" if not listening).
func (s *Server) BridgeListenAddr() string {
	rt := s.getTriggerBridgeRuntime()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.inboundLn == nil {
		return ""
	}
	return rt.inboundLn.Addr().String()
}

// startTriggerAndBridge launches the lightweight trigger engine and optional authenticated inbound webhook server.
func (s *Server) startTriggerAndBridge(ctx context.Context) {
	rt := s.getTriggerBridgeRuntime()
	rt.mu.Lock()
	if rt.notifier == nil {
		rt.notifier = bridge.NewNotifier(bridge.NotifierOptions{})
	}
	if rt.engine == nil {
		rt.engine = trigger.NewEngine(s.store, trigger.Callbacks{
			OnFired:   s.onTriggerFired,
			OnExpired: s.onTriggerExpired,
		}, rt.engineOpts)
	}
	eng := rt.engine
	alreadyListening := rt.inboundSrv != nil
	rt.mu.Unlock()

	eng.Start(ctx)

	if alreadyListening {
		return
	}

	// Start optional inbound webhook HTTP bridge when configured globally (~/.hive/config.toml).
	cfg, err := config.LoadRepoConfig("")
	if err != nil || cfg == nil {
		return
	}
	listenAddr := strings.TrimSpace(cfg.Notify.InboundListenAddr)
	token := strings.TrimSpace(cfg.Notify.InboundToken)
	if listenAddr == "" || token == "" {
		return
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hive bridge: failed to listen on %s: %v\n", listenAddr, err)
		return
	}
	httpSrv := &http.Server{
		Handler:           s.BridgeHandlerWithToken(token),
		ReadHeaderTimeout: 5 * time.Second,
	}

	rt.mu.Lock()
	rt.inboundLn = ln
	rt.inboundSrv = httpSrv
	rt.wg.Add(1)
	rt.mu.Unlock()

	go func() {
		defer rt.wg.Done()
		if serveErr := httpSrv.Serve(ln); serveErr != nil && serveErr != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "hive bridge: inbound server stopped: %v\n", serveErr)
		}
	}()
}

// stopTriggerAndBridge gracefully shuts down the trigger engine and inbound webhook server.
func (s *Server) stopTriggerAndBridge() {
	rt := s.deleteTriggerBridgeRuntime()
	if rt == nil {
		return
	}
	rt.mu.Lock()
	eng := rt.engine
	httpSrv := rt.inboundSrv
	rt.engine = nil
	rt.inboundSrv = nil
	rt.inboundLn = nil
	rt.mu.Unlock()

	if eng != nil {
		eng.Stop()
	}
	if httpSrv != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = httpSrv.Shutdown(shutdownCtx)
		cancel()
	}
	rt.wg.Wait()
}

// handleTriggerAdd handles the `trigger.add` RPC request.
func (s *Server) handleTriggerAdd(ctx context.Context, req RPCRequest) RPCResponse {
	var p TriggerAddParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return badParams(req.ID, err)
	}
	trg, err := s.createTriggerFromParams(ctx, p)
	if err != nil {
		return errResp(req.ID, err)
	}
	return okResp(req.ID, trg)
}

func (s *Server) createTriggerFromParams(ctx context.Context, p TriggerAddParams) (*store.Trigger, error) {
	p.SessionID = strings.TrimSpace(p.SessionID)
	if p.SessionID == "" {
		return nil, fmt.Errorf("session_id is required")
	}
	p.Kind = strings.ToLower(strings.TrimSpace(p.Kind))
	if p.Kind != "condition" && p.Kind != "cron" {
		return nil, fmt.Errorf("invalid trigger kind %q (allowed: condition, cron)", p.Kind)
	}
	p.Expr = strings.TrimSpace(p.Expr)
	if p.Expr == "" {
		return nil, fmt.Errorf("trigger expr is required")
	}

	if _, err := s.store.GetSession(ctx, p.SessionID); err != nil {
		return nil, err
	}

	wakeMember := strings.TrimPrefix(strings.TrimSpace(p.WakeMember), "@")
	if wakeMember == "" {
		wakeMember = "coord"
	}
	if wakeMember != "coord" && wakeMember != "human" {
		if _, err := s.store.GetMember(ctx, p.SessionID, wakeMember); err != nil {
			return nil, err
		}
	}

	now := time.Now()
	nowUnix := now.Unix()
	nextCheckAt := nowUnix
	intervalSecs := p.IntervalSecs

	switch p.Kind {
	case "cron":
		nextTime, err := trigger.NextCronTime(p.Expr, now)
		if err != nil {
			return nil, fmt.Errorf("invalid cron expression %q: %w", p.Expr, err)
		}
		nextCheckAt = nextTime.Unix()
		if nextCheckAt <= nowUnix {
			nextCheckAt = nowUnix + 1
		}
		if intervalSecs <= 0 {
			intervalSecs = 60
		}
	case "condition":
		if intervalSecs <= 0 {
			intervalSecs = 15
		}
		nextCheckAt = nowUnix
	}

	var expiresAt int64
	if p.TimeoutSecs > 0 {
		expiresAt = nowUnix + int64(p.TimeoutSecs)
	}

	return s.store.CreateTrigger(ctx, store.Trigger{
		SessionID:    p.SessionID,
		Kind:         p.Kind,
		Name:         strings.TrimSpace(p.Name),
		Expr:         p.Expr,
		IntervalSecs: intervalSecs,
		TimeoutSecs:  p.TimeoutSecs,
		WakeMember:   wakeMember,
		WakePrompt:   strings.TrimSpace(p.WakePrompt),
		MaxRuns:      p.MaxRuns,
		Status:       "active",
		NextCheckAt:  nextCheckAt,
		ExpiresAt:    expiresAt,
		CreatedAt:    nowUnix,
	})
}

// handleTriggerList handles the `trigger.list` RPC request.
func (s *Server) handleTriggerList(ctx context.Context, req RPCRequest) RPCResponse {
	var p TriggerListParams
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return badParams(req.ID, err)
		}
	}
	list, err := s.store.ListTriggers(ctx, p.SessionID, p.Status)
	if err != nil {
		return errResp(req.ID, err)
	}
	if list == nil {
		list = []store.Trigger{}
	}
	return okResp(req.ID, list)
}

// handleTriggerCancel handles the `trigger.cancel` RPC request.
func (s *Server) handleTriggerCancel(ctx context.Context, req RPCRequest) RPCResponse {
	var p TriggerCancelParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return badParams(req.ID, err)
	}
	p.TriggerID = strings.TrimSpace(p.TriggerID)
	if p.TriggerID == "" {
		return badParams(req.ID, fmt.Errorf("trigger_id is required"))
	}
	trg, err := s.store.CancelTrigger(ctx, p.SessionID, p.TriggerID)
	if err != nil {
		return errResp(req.ID, err)
	}
	return okResp(req.ID, trg)
}

// BridgeHandler returns an authenticated standard http.Handler for the inbound decision & webhook bridge.
// Token resolution prefers SetBridgeInboundToken override, falling back to ~/.hive/config.toml notify.inbound_token.
func (s *Server) BridgeHandler() http.Handler {
	rt := s.getTriggerBridgeRuntime()
	rt.mu.Lock()
	token := rt.inboundToken
	tokenSet := rt.inboundTokenSet
	rt.mu.Unlock()

	if !tokenSet {
		if cfg, err := config.LoadRepoConfig(""); err == nil && cfg != nil {
			token = strings.TrimSpace(cfg.Notify.InboundToken)
		}
	}
	return s.BridgeHandlerWithToken(token)
}

// BridgeHandlerWithToken returns an authenticated http.Handler bound to the supplied shared secret token.
func (s *Server) BridgeHandlerWithToken(token string) http.Handler {
	return bridge.NewInboundHandler(token, bridge.InboundCallbacks{
		AnswerDecision:     s.handleInboundDecision,
		PostUntrustedEvent: s.handleInboundUntrustedEvent,
	})
}

func (s *Server) resolveInboundSession(ctx context.Context, selector string) (*store.Session, error) {
	sel := strings.TrimSpace(selector)
	if sel == "" {
		return nil, store.ErrSessionNotFound
	}
	if sess, err := s.store.GetSession(ctx, sel); err == nil {
		return sess, nil
	}
	return s.store.ResolveSession(ctx, sel, "")
}

func (s *Server) handleInboundDecision(ctx context.Context, act bridge.DecideAction) (any, error) {
	sess, err := s.resolveInboundSession(ctx, act.SessionID)
	if err != nil {
		return nil, err
	}
	sid := sess.ID
	cfg, err := config.LoadRepoConfig(sess.RepoRoot)
	if err != nil || cfg == nil {
		cfg = config.DefaultConfig()
	}
	qPost, ansPost, lease, err := s.store.AnswerDecisionPost(ctx, sid, act.PostSeq, act.Actor, act.Choice, act.Comment)
	if err != nil {
		return nil, err
	}
	s.hub.Publish(StreamEvent{
		SessionID: sid,
		Kind:      "post",
		TS:        ansPost.CreatedAt,
		Summary:   fmt.Sprintf("#%d [HUMAN_STEER] @%s: %s", ansPost.Seq, ansPost.Author, ansPost.Title),
		Post:      ansPost,
		Lease:     lease,
	})
	if cfg.Swarm.ExportMarkdown {
		go func(sessionID string) {
			_ = ExportBoardMarkdown(context.Background(), s.paths.ArchivesDir, s.store, sessionID)
		}(sid)
	}
	if coordMember, cerr := s.store.GetMember(ctx, sid, "coord"); cerr == nil {
		s.waker.WakeIfNeeded(ctx, sess, coordMember, ansPost)
	}
	s.scheduler.NotifyPost(sid, ansPost, lease)
	return AnswerDecisionResult{
		QuestionPost: *qPost,
		AnswerPost:   *ansPost,
		Lease:        *lease,
	}, nil
}

func (s *Server) handleInboundUntrustedEvent(ctx context.Context, act bridge.UntrustedEventAction) (any, error) {
	sess, err := s.resolveInboundSession(ctx, act.SessionID)
	if err != nil {
		return nil, err
	}
	sid := sess.ID
	cfg, err := config.LoadRepoConfig(sess.RepoRoot)
	if err != nil || cfg == nil {
		cfg = config.DefaultConfig()
	}

	untrusted := strings.TrimSpace(act.UntrustedSource)
	if untrusted == "" {
		untrusted = strings.TrimSpace(act.Source)
	}
	if untrusted == "" {
		untrusted = "webhook:external"
	}

	// Keep only valid registered members (or "human") to avoid failing post creation on stale mention names.
	memberSet := map[string]bool{}
	if members, merr := s.store.ListMembers(ctx, sid); merr == nil {
		for _, m := range members {
			memberSet[m.Name] = true
		}
	}
	var validMentions []string
	seen := map[string]bool{}
	for _, m := range act.Mentions {
		name := strings.TrimPrefix(strings.TrimSpace(m), "@")
		if name == "" || seen[name] {
			continue
		}
		if name == "human" || memberSet[name] {
			seen[name] = true
			validMentions = append(validMentions, name)
		}
	}
	if len(validMentions) == 0 && memberSet["coord"] {
		validMentions = []string{"coord"}
	}

	title := strings.TrimSpace(act.Title)
	if title == "" {
		title = fmt.Sprintf("外部事件 (%s)", untrusted)
	}
	post, lease, err := s.store.CreatePost(ctx, store.CreatePostInput{
		SessionID:          sid,
		Author:             "system",
		Mentions:           validMentions,
		Type:               "TELEMETRY",
		Title:              title,
		Body:               act.Body,
		LockTo:             "keep",
		UntrustedSource:    untrusted,
		EnforceLockHandoff: false,
	})
	if err != nil {
		return nil, err
	}
	s.hub.Publish(StreamEvent{
		SessionID: sid,
		Kind:      "post",
		TS:        post.CreatedAt,
		Summary:   fmt.Sprintf("#%d [TELEMETRY] [%s] %s", post.Seq, untrusted, post.Title),
		Post:      post,
		Lease:     lease,
	})
	if cfg.Swarm.ExportMarkdown {
		go func(sessionID string) {
			_ = ExportBoardMarkdown(context.Background(), s.paths.ArchivesDir, s.store, sessionID)
		}(sid)
	}
	if coordMember, cerr := s.store.GetMember(ctx, sid, "coord"); cerr == nil {
		s.waker.WakeIfNeeded(ctx, sess, coordMember, post)
	}
	s.scheduler.NotifyPost(sid, post, lease)
	return PostResult{Post: *post, Lease: *lease}, nil
}

// notifyExternalBridgeIfNeeded dispatches important posts (decision cards, human gates, circuit breakers, milestones)
// to configured external notification channels (Feishu / Telegram / generic webhook).
func (s *Server) notifyExternalBridgeIfNeeded(ctx context.Context, sess *store.Session, cfg *config.Config, post *store.BoardPost) {
	if sess == nil || post == nil || post.Silent {
		return
	}
	if cfg == nil {
		loaded, err := config.LoadRepoConfig(sess.RepoRoot)
		if err != nil || loaded == nil {
			return
		}
		cfg = loaded
	}
	if !cfg.Notify.HasOutbound() {
		return
	}
	evKind := bridge.ClassifyPostEvent(post)
	if evKind == "" || !cfg.Notify.AllowsEvent(evKind) {
		return
	}

	ev := bridge.BuildPostEvent(sess, post, evKind)
	notifyCfg := cfg.Notify

	rt := s.getTriggerBridgeRuntime()
	rt.mu.Lock()
	notifier := rt.notifier
	if notifier == nil {
		notifier = bridge.NewNotifier(bridge.NotifierOptions{})
		rt.notifier = notifier
	}
	syncMode := rt.syncNotifyForTests
	rt.mu.Unlock()

	if syncMode {
		dispatchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_ = notifier.DispatchEvent(dispatchCtx, notifyCfg, ev)
		return
	}

	go func() {
		dispatchCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := notifier.DispatchEvent(dispatchCtx, notifyCfg, ev); err != nil {
			fmt.Fprintf(os.Stderr, "hive bridge: outbound notify failed (session=%s seq=#%d): %v\n", sess.ID, post.Seq, err)
		}
	}()
}

func (s *Server) onTriggerFired(ctx context.Context, ev trigger.FireEvent) error {
	if ev.Session == nil {
		return nil
	}
	wakeMember := strings.TrimPrefix(strings.TrimSpace(ev.Trigger.WakeMember), "@")
	if wakeMember == "" {
		wakeMember = "coord"
	}

	// Ensure mention target exists in session; fallback to coord if member was retired.
	var mentions []string
	if wakeMember == "human" {
		mentions = []string{"human"}
	} else if _, err := s.store.GetMember(ctx, ev.Session.ID, wakeMember); err == nil {
		mentions = []string{wakeMember}
	} else if _, cerr := s.store.GetMember(ctx, ev.Session.ID, "coord"); cerr == nil {
		wakeMember = "coord"
		mentions = []string{"coord"}
	}

	label := strings.TrimSpace(ev.Trigger.Name)
	if label == "" {
		label = ev.Trigger.Expr
	}
	var title string
	var bodyLines []string
	if ev.Trigger.Kind == "condition" {
		title = fmt.Sprintf("触发器满足（%s）", label)
		bodyLines = append(bodyLines,
			fmt.Sprintf("- 触发器 ID: `%s`", ev.Trigger.ID),
			fmt.Sprintf("- 探测命令: `%s`（退出码 0）", ev.Trigger.Expr),
		)
		if strings.TrimSpace(ev.Output) != "" {
			bodyLines = append(bodyLines, fmt.Sprintf("- 探测输出: `%s`", strings.TrimSpace(ev.Output)))
		}
	} else {
		title = fmt.Sprintf("定时巡检触发 #%d（%s）", ev.RunNum, label)
		runInfo := fmt.Sprintf("第 %d 次", ev.RunNum)
		if ev.Trigger.MaxRuns > 0 {
			runInfo = fmt.Sprintf("第 %d/%d 次", ev.RunNum, ev.Trigger.MaxRuns)
		}
		bodyLines = append(bodyLines,
			fmt.Sprintf("- 触发器 ID: `%s`", ev.Trigger.ID),
			fmt.Sprintf("- Cron 表达式: `%s`（%s）", ev.Trigger.Expr, runInfo),
		)
	}
	if strings.TrimSpace(ev.Trigger.WakePrompt) != "" {
		bodyLines = append(bodyLines, "", ev.Trigger.WakePrompt)
	}

	post, lease, err := s.store.CreatePost(ctx, store.CreatePostInput{
		SessionID:          ev.Session.ID,
		Author:             "system",
		Mentions:           mentions,
		Type:               "BRIEF",
		Title:              title,
		Body:               strings.Join(bodyLines, "\n"),
		LockTo:             "keep",
		EnforceLockHandoff: false,
	})
	if err != nil {
		return err
	}
	s.hub.Publish(StreamEvent{
		SessionID: ev.Session.ID,
		Kind:      "post",
		TS:        post.CreatedAt,
		Summary:   fmt.Sprintf("#%d [BRIEF] trigger %s -> @%s", post.Seq, ev.Trigger.ID, wakeMember),
		Post:      post,
		Lease:     lease,
	})

	if wakeMember == "coord" {
		if coordMember, cerr := s.store.GetMember(ctx, ev.Session.ID, "coord"); cerr == nil {
			s.waker.WakeIfNeeded(ctx, ev.Session, coordMember, post)
		}
	} else {
		s.scheduler.NotifyPost(ev.Session.ID, post, lease)
	}
	return nil
}

func (s *Server) onTriggerExpired(ctx context.Context, ev trigger.ExpireEvent) error {
	if ev.Session == nil {
		return nil
	}
	label := strings.TrimSpace(ev.Trigger.Name)
	if label == "" {
		label = ev.Trigger.ID
	}
	title := fmt.Sprintf("触发器超时回查告警（%s）", label)
	body := fmt.Sprintf(
		"触发器 `%s`（kind=`%s`，expr=`%s`）已到达超时上限（%ds）仍未满足条件，内核已将其置为 `expired` 防止任务永久挂死。\n最后一次探测结果：`%s`\n请 `@coord` 与 `@human` 及时回查处理。",
		ev.Trigger.ID, ev.Trigger.Kind, ev.Trigger.Expr, ev.Trigger.TimeoutSecs, ev.LastOutput,
	)

	post, lease, err := s.store.CreatePost(ctx, store.CreatePostInput{
		SessionID:          ev.Session.ID,
		Author:             "system",
		Mentions:           []string{"coord", "human"},
		Type:               "SYSTEM_ALERT",
		Title:              title,
		Body:               body,
		Verdict:            "ESCALATE_TO_HUMAN",
		LockTo:             "keep",
		EnforceLockHandoff: false,
	})
	if err != nil {
		return err
	}
	s.hub.Publish(StreamEvent{
		SessionID: ev.Session.ID,
		Kind:      "post",
		TS:        post.CreatedAt,
		Summary:   fmt.Sprintf("#%d [SYSTEM_ALERT] %s", post.Seq, post.Title),
		Post:      post,
		Lease:     lease,
	})
	if coordMember, cerr := s.store.GetMember(ctx, ev.Session.ID, "coord"); cerr == nil {
		s.waker.WakeIfNeeded(ctx, ev.Session, coordMember, post)
	}
	s.notifyExternalBridgeIfNeeded(ctx, ev.Session, nil, post)
	return nil
}
