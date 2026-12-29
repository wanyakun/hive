package daemon

import (
	"bytes"
	"context"
	"encoding/json"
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
