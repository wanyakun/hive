package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/bridge"
	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/trigger"
)

func mustMarshalParams(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	return b
}

func TestDaemonTriggerHandlersAndEngineWakeAndExpire(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)
	repo := initGitRepoForDaemon(t)

	// Capture outbound notifications triggered on timeout alerts.
	var (
		mu       sync.Mutex
		outbound []bridge.NotificationEvent
		woken    []string
	)
	webhookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var ev bridge.NotificationEvent
		if err := json.NewDecoder(r.Body).Decode(&ev); err == nil {
			mu.Lock()
			outbound = append(outbound, ev)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer webhookSrv.Close()

	// Configure generic webhook in repo .hive.toml so timeout alerts push externally.
	notifyTOML := "\n[notify]\ngeneric_webhook_url = \"" + webhookSrv.URL + "\"\nevents = [\"human_gate\", \"circuit_breaker\", \"milestone\", \"decision_card\"]\n"
	existingCfg, _ := os.ReadFile(filepath.Join(repo, ".hive.toml"))
	if err := os.WriteFile(filepath.Join(repo, ".hive.toml"), append(existingCfg, []byte(notifyTOML)...), 0o644); err != nil {
		t.Fatal(err)
	}

	srv.SetBridgeNotifier(bridge.NewNotifier(bridge.NotifierOptions{HTTPClient: webhookSrv.Client()}))
	srv.SetBridgeSyncNotify(true)
	srv.SetDrivers(map[string]driver.Driver{
		"codex": &funcDriver{
			name: "codex",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				mu.Lock()
				woken = append(woken, req.Member.Name)
				mu.Unlock()
				return &driver.TurnResult{TokensIn: 5, TokensOut: 5}, nil
			},
		},
	})
	srv.SetAutoDispatch(true)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:     "trg-daemon",
		RepoRoot: repo,
		Empty:    true,
	}, &created); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	sid := created.Session.ID

	if err := cli.Call(ctx, "worker.add", AddWorkerParams{
		SessionID:     sid,
		Name:          "worker1",
		Role:          "worker",
		Driver:        "codex",
		WorkspaceMode: "readonly",
	}, nil); err != nil {
		t.Fatalf("worker.add: %v", err)
	}

	// Reject invalid cron expression in handleTriggerAdd.
	badResp := srv.handleTriggerAdd(ctx, RPCRequest{
		ID:     "bad-cron",
		Method: "trigger.add",
		Params: mustMarshalParams(t, TriggerAddParams{
			SessionID: sid,
			Kind:      "cron",
			Expr:      "invalid-cron-expr",
		}),
	})
	if badResp.OK {
		t.Fatalf("expected invalid cron expression to fail")
	}

	probeCmd := "test -f ready.flag"
	failCmd := "exit 1"
	if runtime.GOOS == "windows" {
		probeCmd = "if exist ready.flag (exit /b 0) else (exit /b 1)"
		failCmd = "exit /b 1"
	}

	// Add condition trigger (will fire once ready.flag is created).
	addCondResp := srv.handleTriggerAdd(ctx, RPCRequest{
		ID:     "add-cond",
		Method: "trigger.add",
		Params: mustMarshalParams(t, TriggerAddParams{
			SessionID:    sid,
			Kind:         "condition",
			Name:         "wait-ready",
			Expr:         probeCmd,
			IntervalSecs: 5,
			TimeoutSecs:  60,
			WakeMember:   "worker1",
			WakePrompt:   "请开始部署验证",
		}),
	})
	if !addCondResp.OK {
		t.Fatalf("handleTriggerAdd condition failed: %+v", addCondResp.Error)
	}
	var condTrg store.Trigger
	if err := json.Unmarshal(addCondResp.Result, &condTrg); err != nil {
		t.Fatal(err)
	}

	// Add expiring condition trigger.
	addExpResp := srv.handleTriggerAdd(ctx, RPCRequest{
		ID:     "add-exp",
		Method: "trigger.add",
		Params: mustMarshalParams(t, TriggerAddParams{
			SessionID:    sid,
			Kind:         "condition",
			Name:         "expiring-probe",
			Expr:         failCmd,
			IntervalSecs: 5,
			TimeoutSecs:  10,
			WakeMember:   "coord",
		}),
	})
	if !addExpResp.OK {
		t.Fatalf("handleTriggerAdd expiring failed: %+v", addExpResp.Error)
	}
	var expTrg store.Trigger
	if err := json.Unmarshal(addExpResp.Result, &expTrg); err != nil {
		t.Fatal(err)
	}

	// Add cron trigger and verify list + cancel.
	addCronResp := srv.handleTriggerAdd(ctx, RPCRequest{
		ID:     "add-cron",
		Method: "trigger.add",
		Params: mustMarshalParams(t, TriggerAddParams{
			SessionID:  sid,
			Kind:       "cron",
			Name:       "hourly-check",
			Expr:       "@hourly",
			WakeMember: "coord",
			MaxRuns:    3,
		}),
	})
	if !addCronResp.OK {
		t.Fatalf("handleTriggerAdd cron failed: %+v", addCronResp.Error)
	}
	var cronTrg store.Trigger
	if err := json.Unmarshal(addCronResp.Result, &cronTrg); err != nil {
		t.Fatal(err)
	}

	listResp := srv.handleTriggerList(ctx, RPCRequest{
		ID:     "list-1",
		Method: "trigger.list",
		Params: mustMarshalParams(t, TriggerListParams{SessionID: sid, Status: "active"}),
	})
	if !listResp.OK {
		t.Fatalf("handleTriggerList failed: %+v", listResp.Error)
	}
	var listed []store.Trigger
	if err := json.Unmarshal(listResp.Result, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 3 {
		t.Fatalf("expected 3 active triggers, got %d", len(listed))
	}

	cancelResp := srv.handleTriggerCancel(ctx, RPCRequest{
		ID:     "cancel-1",
		Method: "trigger.cancel",
		Params: mustMarshalParams(t, TriggerCancelParams{SessionID: sid, TriggerID: cronTrg.ID}),
	})
	if !cancelResp.OK {
		t.Fatalf("handleTriggerCancel failed: %+v", cancelResp.Error)
	}
	var cancelled store.Trigger
	_ = json.Unmarshal(cancelResp.Result, &cancelled)
	if cancelled.Status != "cancelled" {
		t.Fatalf("expected cancelled status, got %s", cancelled.Status)
	}

	// Start trigger engine with long background interval and drive deterministically via Tick.
	srv.SetTriggerEngineOptions(trigger.Options{TickInterval: time.Hour})
	srv.startTriggerAndBridge(ctx)
	defer srv.stopTriggerAndBridge()

	eng := srv.TriggerEngine()
	if eng == nil {
		t.Fatalf("expected non-nil TriggerEngine after startTriggerAndBridge")
	}

	baseNow := time.Unix(condTrg.CreatedAt, 0)
	// First tick: ready.flag absent -> condTrg stays active.
	if err := eng.Tick(ctx, baseNow); err != nil {
		t.Fatalf("Tick 1: %v", err)
	}
	// Create ready.flag and tick at +6s -> condTrg fires and wakes worker1.
	if err := os.WriteFile(filepath.Join(repo, "ready.flag"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := eng.Tick(ctx, baseNow.Add(6*time.Second)); err != nil {
		t.Fatalf("Tick 2: %v", err)
	}
	// Tick at +15s -> expTrg expires and posts SYSTEM_ALERT + outbound notification.
	if err := eng.Tick(ctx, baseNow.Add(15*time.Second)); err != nil {
		t.Fatalf("Tick 3: %v", err)
	}

	// Wait briefly for scheduler to invoke fake driver for worker1.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(woken)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	if len(woken) == 0 || woken[0] != "worker1" {
		mu.Unlock()
		t.Fatalf("expected worker1 to be woken by condition trigger, got %+v", woken)
	}
	if len(outbound) == 0 || outbound[0].Kind != bridge.EventCircuitBreaker {
		mu.Unlock()
		t.Fatalf("expected expired trigger alert to dispatch outbound circuit_breaker event, got %+v", outbound)
	}
	mu.Unlock()

	posts, err := srv.store.ReadPosts(ctx, store.ReadPostsInput{SessionID: sid, SinceSeq: 0, FullBody: true})
	if err != nil {
		t.Fatal(err)
	}
	foundWakePost, foundAlertPost := false, false
	for _, p := range posts {
		if p.Type == "BRIEF" && strings.Contains(p.Title, "wait-ready") {
			foundWakePost = true
		}
		if p.Type == "SYSTEM_ALERT" && p.Verdict == "ESCALATE_TO_HUMAN" && strings.Contains(p.Title, "expiring-probe") {
			foundAlertPost = true
		}
	}
	if !foundWakePost || !foundAlertPost {
		t.Fatalf("expected both wake BRIEF and timeout SYSTEM_ALERT posts, got %+v", posts)
	}
}

func TestDaemonBridgeInboundDecisionAndUntrustedEventAndOutboundNotify(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)
	repo := initGitRepoForDaemon(t)

	var (
		mu          sync.Mutex
		woken       []string
		feishuCalls int
	)
	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		feishuCalls++
		mu.Unlock()
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer feishuSrv.Close()

	srv.SetBridgeNotifier(bridge.NewNotifier(bridge.NotifierOptions{HTTPClient: feishuSrv.Client()}))
	srv.SetBridgeSyncNotify(true)
	srv.SetBridgeInboundToken("bridge-secret-123")
	srv.SetDrivers(map[string]driver.Driver{
		"codex": &funcDriver{
			name: "codex",
			fn: func(ctx context.Context, req driver.TurnRequest, hooks driver.TurnHooks) (*driver.TurnResult, error) {
				mu.Lock()
				woken = append(woken, req.Member.Name)
				mu.Unlock()
				return &driver.TurnResult{TokensIn: 5, TokensOut: 5}, nil
			},
		},
	})
	srv.SetAutoDispatch(true)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:     "bridge-e2e",
		RepoRoot: repo,
		Empty:    true,
	}, &created); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	sid := created.Session.ID

	if err := cli.Call(ctx, "worker.add", AddWorkerParams{
		SessionID:     sid,
		Name:          "worker1",
		Role:          "worker",
		Driver:        "codex",
		WorkspaceMode: "readonly",
	}, nil); err != nil {
		t.Fatalf("worker.add: %v", err)
	}

	// Create a structured decision card post authored by worker1.
	var qRes PostResult
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "worker1",
		Mentions:  []string{"human"},
		Type:      "QUESTION",
		Title:     "选择缓存方案",
		Ask:       "请选择缓存存储后端",
		Options: []store.DecisionOption{
			{ID: "redis", Label: "Redis", Recommended: true},
			{ID: "memory", Label: "进程内缓存"},
		},
	}, &qRes); err != nil {
		t.Fatalf("post decision card: %v", err)
	}

	// Verify notifyExternalBridgeIfNeeded dispatches decision_card and skips silent PROGRESS.
	cfg := config.DefaultConfig()
	cfg.Notify.FeishuWebhookURL = feishuSrv.URL
	srv.notifyExternalBridgeIfNeeded(ctx, &created.Session, cfg, &qRes.Post)
	srv.notifyExternalBridgeIfNeeded(ctx, &created.Session, cfg, &store.BoardPost{
		SessionID: sid,
		Seq:       99,
		Type:      "PROGRESS",
		Title:     "静默进度",
		Silent:    true,
	})
	mu.Lock()
	if feishuCalls != 1 {
		mu.Unlock()
		t.Fatalf("expected exactly 1 outbound notification (decision card only, not silent progress), got %d", feishuCalls)
	}
	mu.Unlock()

	// Mount Server.BridgeHandler() on local httptest.Server.
	bridgeSrv := httptest.NewServer(srv.BridgeHandler())
	defer bridgeSrv.Close()

	// 1. Unauthorized call -> 401.
	resp, err := bridgeSrv.Client().Post(bridgeSrv.URL, "application/json", bytes.NewBufferString(`{"action":"decide","session_id":"`+sid+`","post_seq":1,"choice":"1"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// 2. Authorized remote /decide text command -> answers decision card and wakes worker1.
	req, _ := http.NewRequest(http.MethodPost, bridgeSrv.URL, bytes.NewBufferString(`{"text":"/decide `+sid+` #1 1 同意使用Redis"}`))
	req.Header.Set("Authorization", "Bearer bridge-secret-123")
	req.Header.Set("Content-Type", "application/json")
	resp, err = bridgeSrv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on remote decide, got %d", resp.StatusCode)
	}

	updatedQ, err := srv.store.GetPost(ctx, sid, qRes.Post.Seq)
	if err != nil {
		t.Fatal(err)
	}
	if updatedQ.AnsweredOption != "redis" || updatedQ.AnsweredBySeq == 0 {
		t.Fatalf("expected decision card answered as redis, got %+v", updatedQ)
	}

	// 3. Authorized inbound webhook event -> persisted with UntrustedSource and wakes worker1.
	evReq, _ := http.NewRequest(http.MethodPost, bridgeSrv.URL, bytes.NewBufferString(`{"action":"event","session_id":"`+sid+`","source":"webhook:github","mention":"worker1","title":"CI 构建失败","body":"error in test_auth.go"}`))
	evReq.Header.Set("X-Hive-Token", "bridge-secret-123")
	evReq.Header.Set("Content-Type", "application/json")
	evResp, err := bridgeSrv.Client().Do(evReq)
	if err != nil {
		t.Fatal(err)
	}
	evResp.Body.Close()
	if evResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on inbound untrusted event, got %d", evResp.StatusCode)
	}

	posts, err := srv.store.ReadPosts(ctx, store.ReadPostsInput{SessionID: sid, SinceSeq: 0, FullBody: true})
	if err != nil {
		t.Fatal(err)
	}
	foundUntrusted := false
	for _, p := range posts {
		if p.UntrustedSource == "webhook:github" && p.Title == "CI 构建失败" {
			foundUntrusted = true
		}
	}
	if !foundUntrusted {
		t.Fatalf("expected persisted post with UntrustedSource=webhook:github, got %+v", posts)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(woken)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(woken) == 0 {
		t.Fatalf("expected worker1 to be woken after remote decide / untrusted event")
	}
}

func TestNotifyConfigGetSaveHotReloadInboundAndTestRPC(t *testing.T) {
	ctx := context.Background()
	paths, srv, cli := startTestDaemon(t)
	repo := initGitRepoForDaemon(t)

	// Create a session with a pending decision card so we can verify live inbound HTTP /decide after hot-reload.
	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:     "notify-hotreload",
		RepoRoot: repo,
		Empty:    true,
	}, &created); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	sid := created.Session.ID

	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "coord",
		Mentions:  []string{"human"},
		Type:      "QUESTION",
		Title:     "热重载拍板测试",
		Ask:       "确认方案？",
		Options: []store.DecisionOption{
			{ID: "opt_a", Label: "方案A", Recommended: true},
			{ID: "opt_b", Label: "方案B"},
		},
	}, nil); err != nil {
		t.Fatalf("post decision card: %v", err)
	}

	// 1. notify.get_config returns defaults & config_path.
	var getRes NotifyConfigResult
	if err := cli.Call(ctx, "notify.get_config", nil, &getRes); err != nil {
		t.Fatalf("notify.get_config: %v", err)
	}
	if getRes.ConfigPath != paths.GlobalConfigPath {
		t.Fatalf("expected config_path=%q, got %q", paths.GlobalConfigPath, getRes.ConfigPath)
	}
	if getRes.InboundListeningAddr != "" {
		t.Fatalf("expected empty initial inbound_listening_addr, got %q", getRes.InboundListeningAddr)
	}
	if len(getRes.Notify.Events) != len(config.DefaultNotifyEvents()) {
		t.Fatalf("unexpected default events: %+v", getRes.Notify.Events)
	}

	// 2. notify.test fails with clear Chinese error when no outbound channel is configured.
	if err := cli.Call(ctx, "notify.test", nil, nil); err == nil || !strings.Contains(err.Error(), "尚未配置任何出站通知渠道") {
		t.Fatalf("expected Chinese error when no outbound channel configured, got %v", err)
	}

	// 3. Start httptest receivers for Feishu and Generic Webhook.
	var (
		mu             sync.Mutex
		feishuPayloads []string
		genericEvents  []bridge.NotificationEvent
	)
	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		mu.Lock()
		feishuPayloads = append(feishuPayloads, buf.String())
		mu.Unlock()
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer feishuSrv.Close()

	genericSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var ev bridge.NotificationEvent
		if err := json.NewDecoder(r.Body).Decode(&ev); err == nil {
			mu.Lock()
			genericEvents = append(genericEvents, ev)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer genericSrv.Close()

	srv.SetBridgeNotifier(bridge.NewNotifier(bridge.NotifierOptions{HTTPClient: feishuSrv.Client()}))

	// 4. notify.save_config (direct object) saves global config and hot-starts inbound HTTP listener on port 1.
	var saveRes1 NotifyConfigResult
	if err := cli.Call(ctx, "notify.save_config", config.NotifyConfig{
		FeishuWebhookURL:  feishuSrv.URL,
		FeishuSecret:      "feishu-sec-1",
		InboundListenAddr: "127.0.0.1:0",
		InboundToken:      "tok-v1",
		Events:            []string{"human_gate"},
	}, &saveRes1); err != nil {
		t.Fatalf("notify.save_config(v1): %v", err)
	}
	addr1 := saveRes1.InboundListeningAddr
	if addr1 == "" {
		t.Fatalf("expected non-empty inbound_listening_addr after save_config(v1)")
	}

	httpCli := &http.Client{Timeout: 3 * time.Second}
	// Verify unauthorized call gets 401.
	unauthReq, _ := http.NewRequest(http.MethodPost, "http://"+addr1, bytes.NewBufferString(`{"action":"event","session_id":"`+sid+`","title":"unauth"}`))
	unauthResp, err := httpCli.Do(unauthReq)
	if err != nil {
		t.Fatalf("call inbound v1 (unauth): %v", err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 from inbound v1 without token, got %d", unauthResp.StatusCode)
	}

	// Verify authorized call with tok-v1 succeeds.
	okReq1, _ := http.NewRequest(http.MethodPost, "http://"+addr1, bytes.NewBufferString(`{"action":"event","session_id":"`+sid+`","source":"webhook:v1","title":"热重载v1事件","body":"ok"}`))
	okReq1.Header.Set("Authorization", "Bearer tok-v1")
	okResp1, err := httpCli.Do(okReq1)
	if err != nil {
		t.Fatalf("call inbound v1 (auth): %v", err)
	}
	okResp1.Body.Close()
	if okResp1.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from inbound v1 with tok-v1, got %d", okResp1.StatusCode)
	}

	// 5a. Hot-reload on the EXACT SAME fixed listening address with a new token (must cleanly release old socket before rebinding).
	var saveSamePort NotifyConfigResult
	if err := cli.Call(ctx, "notify.save_config", config.NotifyConfig{
		FeishuWebhookURL:  feishuSrv.URL,
		FeishuSecret:      "feishu-sec-1",
		InboundListenAddr: addr1,
		InboundToken:      "tok-v1b",
		Events:            []string{"human_gate"},
	}, &saveSamePort); err != nil {
		t.Fatalf("notify.save_config(same port hot-reload): %v", err)
	}
	if saveSamePort.InboundListeningAddr != addr1 {
		t.Fatalf("expected same port %s after in-place hot-reload, got %s", addr1, saveSamePort.InboundListeningAddr)
	}
	samePortReq, _ := http.NewRequest(http.MethodPost, "http://"+addr1, bytes.NewBufferString(`{"action":"event","session_id":"`+sid+`","source":"webhook:v1b","title":"同端口热切换事件","body":"ok"}`))
	samePortReq.Header.Set("Authorization", "Bearer tok-v1b")
	samePortResp, err := httpCli.Do(samePortReq)
	if err != nil {
		t.Fatalf("call inbound same port with tok-v1b: %v", err)
	}
	samePortResp.Body.Close()
	if samePortResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on same-port hot-reloaded listener with tok-v1b, got %d", samePortResp.StatusCode)
	}

	// 5b. notify.save_config (wrapped {"notify": ...} object) hot-reloads to a new listener & token tok-v2.
	var saveRes2 NotifyConfigResult
	if err := cli.Call(ctx, "notify.save_config", map[string]any{
		"notify": config.NotifyConfig{
			FeishuWebhookURL:  feishuSrv.URL,
			FeishuSecret:      "feishu-sec-1",
			InboundListenAddr: "127.0.0.1:0",
			InboundToken:      "tok-v2",
			Events:            []string{"human_gate"},
		},
	}, &saveRes2); err != nil {
		t.Fatalf("notify.save_config(v2): %v", err)
	}
	addr2 := saveRes2.InboundListeningAddr
	if addr2 == "" {
		t.Fatalf("expected non-empty inbound_listening_addr after hot-reload v2")
	}

	// Old listener addr1 should now be closed; new listener addr2 rejects tok-v1 and accepts tok-v2.
	if addr2 != addr1 {
		if _, dialErr := net.DialTimeout("tcp", addr1, 300*time.Millisecond); dialErr == nil {
			t.Fatalf("expected old inbound listener %s to be shut down after hot-reload", addr1)
		}
	}
	oldTokReq, _ := http.NewRequest(http.MethodPost, "http://"+addr2, bytes.NewBufferString(`{"text":"/decide `+sid+` #1 1"}`))
	oldTokReq.Header.Set("Authorization", "Bearer tok-v1")
	oldTokResp, err := httpCli.Do(oldTokReq)
	if err != nil {
		t.Fatalf("call inbound v2 with old token: %v", err)
	}
	oldTokResp.Body.Close()
	if oldTokResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 when using stale tok-v1 on hot-reloaded listener, got %d", oldTokResp.StatusCode)
	}

	newTokReq, _ := http.NewRequest(http.MethodPost, "http://"+addr2, bytes.NewBufferString(`{"text":"/decide `+sid+` #1 1 同意方案A"}`))
	newTokReq.Header.Set("Authorization", "Bearer tok-v2")
	newTokResp, err := httpCli.Do(newTokReq)
	if err != nil {
		t.Fatalf("call inbound v2 with tok-v2: %v", err)
	}
	newTokResp.Body.Close()
	if newTokResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on hot-reloaded inbound v2 with tok-v2, got %d", newTokResp.StatusCode)
	}

	// 6. notify.test without params falls back to saved Feishu config (even when Events only enables human_gate).
	var testRes1 NotifyTestResult
	if err := cli.Call(ctx, "notify.test", nil, &testRes1); err != nil {
		t.Fatalf("notify.test (saved fallback): %v", err)
	}
	if !testRes1.Sent || len(testRes1.Channels) != 1 || testRes1.Channels[0] != "feishu" {
		t.Fatalf("unexpected notify.test(1) result: %+v", testRes1)
	}

	// 7. notify.test with temporary generic_webhook_url merges over saved Feishu and pushes to both channels.
	var testRes2 NotifyTestResult
	if err := cli.Call(ctx, "notify.test", config.NotifyConfig{
		GenericWebhookURL: genericSrv.URL,
	}, &testRes2); err != nil {
		t.Fatalf("notify.test (merged temp): %v", err)
	}
	if !testRes2.Sent || len(testRes2.Channels) != 2 || testRes2.Channels[0] != "feishu" || testRes2.Channels[1] != "generic_webhook" {
		t.Fatalf("unexpected notify.test(2) result: %+v", testRes2)
	}

	mu.Lock()
	if len(feishuPayloads) != 2 || !strings.Contains(feishuPayloads[0], "Hive 通知通道连通性测试") {
		mu.Unlock()
		t.Fatalf("expected 2 feishu test deliveries with Chinese title, got %d (%+v)", len(feishuPayloads), feishuPayloads)
	}
	if len(genericEvents) != 1 || !strings.Contains(genericEvents[0].Title, "Hive 通知通道连通性测试") {
		mu.Unlock()
		t.Fatalf("expected 1 generic webhook test event, got %+v", genericEvents)
	}
	mu.Unlock()

	// 8. Port conflict on notify.save_config returns a clear bind error.
	occupiedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy test port: %v", err)
	}
	defer occupiedLn.Close()
	if err := cli.Call(ctx, "notify.save_config", config.NotifyConfig{
		FeishuWebhookURL:  feishuSrv.URL,
		InboundListenAddr: occupiedLn.Addr().String(),
		InboundToken:      "tok-conflict",
	}, nil); err == nil || !strings.Contains(err.Error(), "绑定失败") {
		t.Fatalf("expected bind failure error on occupied port, got %v", err)
	}

	// 9. Clearing inbound_listen_addr stops listener cleanly and notify.get_config reflects latest state.
	var saveRes3 NotifyConfigResult
	if err := cli.Call(ctx, "notify.save_config", config.NotifyConfig{
		FeishuWebhookURL:  feishuSrv.URL,
		InboundListenAddr: "",
		InboundToken:      "",
		Events:            []string{"decision_card", "milestone"},
	}, &saveRes3); err != nil {
		t.Fatalf("notify.save_config(disable inbound): %v", err)
	}
	if saveRes3.InboundListeningAddr != "" {
		t.Fatalf("expected inbound_listening_addr empty after disabling, got %q", saveRes3.InboundListeningAddr)
	}
	var getAfter NotifyConfigResult
	if err := cli.Call(ctx, "notify.get_config", nil, &getAfter); err != nil {
		t.Fatalf("notify.get_config(after): %v", err)
	}
	if getAfter.Notify.FeishuWebhookURL != feishuSrv.URL || getAfter.InboundListeningAddr != "" || len(getAfter.Notify.Events) != 2 {
		t.Fatalf("unexpected notify.get_config after save: %+v", getAfter)
	}
}

func TestTriggersAndAlertsWakeLiveAgyCoordViaTerminalBridge(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)
	repo := initGitRepoForDaemon(t)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "coord-wake-triggers",
		RepoRoot:    repo,
		CoordDriver: "agy",
		Empty:       true,
	}, &created); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	sid := created.Session.ID

	// Register a live TerminalBridge for @coord (simulating Hive Desktop / interactive agy PTY).
	_, wakeCh, unregister := srv.termBridge.Register(sid, "coord", "desktop-pty", 4242)
	defer unregister()

	drainWake := func(t *testing.T, label string) TerminalWakeEvent {
		t.Helper()
		select {
		case ev := <-wakeCh:
			return ev
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for @coord TerminalBridge wake (%s)", label)
			return TerminalWakeEvent{}
		}
	}

	// Register a continuous condition trigger (Repeat=true => MaxRuns=0).
	condResp := srv.handleTriggerAdd(ctx, RPCRequest{
		ID:     "cond-repeat",
		Method: "trigger.add",
		Params: mustMarshalParams(t, TriggerAddParams{
			SessionID:    sid,
			Kind:         "condition",
			Name:         "feishu-bug-watcher",
			Expr:         "probe-feishu",
			IntervalSecs: 60,
			WakeMember:   "coord",
			WakePrompt:   "检测到新 BUG，请安排修复",
			Repeat:       true,
		}),
	})
	if !condResp.OK {
		t.Fatalf("add continuous condition trigger failed: %+v", condResp.Error)
	}
	var condTrg store.Trigger
	if err := json.Unmarshal(condResp.Result, &condTrg); err != nil {
		t.Fatal(err)
	}
	if condTrg.MaxRuns != 0 {
		t.Fatalf("expected Repeat=true to persist MaxRuns=0, got %d", condTrg.MaxRuns)
	}

	// Register an expiring trigger and a cron trigger targeting @coord.
	expResp := srv.handleTriggerAdd(ctx, RPCRequest{
		ID:     "exp-coord",
		Method: "trigger.add",
		Params: mustMarshalParams(t, TriggerAddParams{
			SessionID:    sid,
			Kind:         "condition",
			Name:         "expiring-check",
			Expr:         "probe-fail",
			IntervalSecs: 10,
			TimeoutSecs:  15,
			WakeMember:   "coord",
		}),
	})
	if !expResp.OK {
		t.Fatalf("add expiring trigger failed: %+v", expResp.Error)
	}

	cronResp := srv.handleTriggerAdd(ctx, RPCRequest{
		ID:     "cron-coord",
		Method: "trigger.add",
		Params: mustMarshalParams(t, TriggerAddParams{
			SessionID:  sid,
			Kind:       "cron",
			Name:       "minute-patrol",
			Expr:       "@every 30s",
			WakeMember: "coord",
			MaxRuns:    1,
		}),
	})
	if !cronResp.OK {
		t.Fatalf("add cron trigger failed: %+v", cronResp.Error)
	}

	srv.SetTriggerEngineOptions(trigger.Options{
		TickInterval: time.Hour,
		Runner: func(ctx context.Context, workDir, expr string) (int, string, error) {
			if expr == "probe-feishu" {
				return 0, "NEW_BUG: NB1026", nil
			}
			return 1, "", nil
		},
	})
	srv.startTriggerAndBridge(ctx)
	defer srv.stopTriggerAndBridge()
	eng := srv.TriggerEngine()

	baseNow := time.Unix(condTrg.CreatedAt, 0)

	// 1. First tick: continuous condition trigger fires -> must wake agy @coord via TerminalBridge and stay active!
	if err := eng.Tick(ctx, baseNow); err != nil {
		t.Fatalf("Tick 1: %v", err)
	}
	ev1 := drainWake(t, "condition fire #1")
	if ev1.MemberName != "coord" || !strings.Contains(ev1.Prompt, "feishu-bug-watcher") || !strings.Contains(ev1.Prompt, "hive_read") {
		t.Fatalf("unexpected condition wake #1 event: %+v", ev1)
	}
	after1, _ := srv.store.GetTrigger(ctx, sid, condTrg.ID)
	if after1.Status != "active" || after1.RunCount != 1 {
		t.Fatalf("expected continuous condition trigger to remain active with run_count=1, got %+v", after1)
	}

	// 2. Tick at +20s: expiring trigger times out -> must wake agy @coord via TerminalBridge!
	if err := eng.Tick(ctx, baseNow.Add(20*time.Second)); err != nil {
		t.Fatalf("Tick 2: %v", err)
	}
	evExp := drainWake(t, "trigger expired")
	if evExp.MemberName != "coord" || !strings.Contains(evExp.Prompt, "超时告警") || !strings.Contains(evExp.Prompt, "expiring-check") {
		t.Fatalf("unexpected expired wake event: %+v", evExp)
	}

	// 3. Tick at +35s: cron trigger fires -> must wake agy @coord via TerminalBridge!
	if err := eng.Tick(ctx, baseNow.Add(35*time.Second)); err != nil {
		t.Fatalf("Tick 3: %v", err)
	}
	evCron := drainWake(t, "cron fire")
	if evCron.MemberName != "coord" || !strings.Contains(evCron.Prompt, "定时触发器唤醒") || !strings.Contains(evCron.Prompt, "minute-patrol") {
		t.Fatalf("unexpected cron wake event: %+v", evCron)
	}

	// 4. Tick at +65s: continuous condition trigger fires a SECOND time -> must wake agy @coord again!
	if err := eng.Tick(ctx, baseNow.Add(65*time.Second)); err != nil {
		t.Fatalf("Tick 4: %v", err)
	}
	ev2 := drainWake(t, "condition fire #2")
	if ev2.MemberName != "coord" || !strings.Contains(ev2.Prompt, "第 2 次") {
		t.Fatalf("unexpected condition wake #2 event: %+v", ev2)
	}
	after2, _ := srv.store.GetTrigger(ctx, sid, condTrg.ID)
	if after2.Status != "active" || after2.RunCount != 2 {
		t.Fatalf("expected continuous condition trigger run_count=2 and active, got %+v", after2)
	}

	// 5. Verify board.answer also wakes live agy @coord via TerminalBridge.
	var qRes PostResult
	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "coord",
		Mentions:  []string{"human"},
		Type:      "QUESTION",
		Title:     "确认发布策略",
		Ask:       "是否立即发版？",
		Options: []store.DecisionOption{
			{ID: "yes", Label: "立即发版", Recommended: true},
			{ID: "no", Label: "暂缓"},
		},
	}, &qRes); err != nil {
		t.Fatalf("board.post QUESTION: %v", err)
	}
	if err := cli.Call(ctx, "board.answer", AnswerDecisionParams{
		SessionID: sid,
		PostSeq:   qRes.Post.Seq,
		Actor:     "human",
		Choice:    "yes",
		Comment:   "批准发版",
	}, nil); err != nil {
		t.Fatalf("board.answer: %v", err)
	}
	evAns := drainWake(t, "board.answer")
	if evAns.MemberName != "coord" || !strings.Contains(evAns.Prompt, "人类指令") {
		t.Fatalf("unexpected board.answer wake event: %+v", evAns)
	}
}
