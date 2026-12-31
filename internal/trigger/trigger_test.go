package trigger

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/store"
)

func openTriggerTestStore(t *testing.T) (*store.Store, *store.Session) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "hive.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	repoDir := filepath.Join(dir, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := st.CreateSession(context.Background(), store.CreateSessionInput{
		Name:        "trg-sess",
		RepoRoot:    repoDir,
		Phase:       "DEV",
		CoordDriver: "agy",
		Empty:       true,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, err := st.AddMember(context.Background(), store.AddMemberInput{
		SessionID:       res.Session.ID,
		Name:            "worker1",
		Role:            "worker",
		Driver:          "codex",
		WorkspaceMode:   "readonly",
		MaxTotalMembers: 6,
	}); err != nil {
		t.Fatalf("add worker1: %v", err)
	}
	return st, &res.Session
}

// T-11: Cron 5-field expressions, @every/@hourly/@daily precision, and max_runs auto-stop.
func TestNextCronTimeExpressionsAndPrecision(t *testing.T) {
	base := time.Date(2026, 3, 15, 10, 12, 30, 0, time.UTC) // Sunday

	cases := []struct {
		name string
		expr string
		from time.Time
		want time.Time
	}{
		{
			name: "@every seconds",
			expr: "@every 10s",
			from: base,
			want: base.Add(10 * time.Second),
		},
		{
			name: "@every minutes",
			expr: "@every 5m",
			from: base,
			want: base.Add(5 * time.Minute),
		},
		{
			name: "@hourly",
			expr: "@hourly",
			from: base,
			want: time.Date(2026, 3, 15, 11, 0, 0, 0, time.UTC),
		},
		{
			name: "@hourly on exact hour boundary advances next hour",
			expr: "@hourly",
			from: time.Date(2026, 3, 15, 11, 0, 0, 0, time.UTC),
			want: time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC),
		},
		{
			name: "@daily",
			expr: "@daily",
			from: base,
			want: time.Date(2026, 3, 16, 0, 0, 0, 0, time.UTC),
		},
		{
			name: "every 5 minutes step",
			expr: "*/5 * * * *",
			from: base,
			want: time.Date(2026, 3, 15, 10, 15, 0, 0, time.UTC),
		},
		{
			name: "range and list",
			expr: "0,30 9-11 * * *",
			from: time.Date(2026, 3, 15, 10, 30, 0, 0, time.UTC),
			want: time.Date(2026, 3, 15, 11, 0, 0, 0, time.UTC),
		},
		{
			name: "range wraps to next day",
			expr: "15 9-10 * * *",
			from: time.Date(2026, 3, 15, 10, 20, 0, 0, time.UTC),
			want: time.Date(2026, 3, 16, 9, 15, 0, 0, time.UTC),
		},
		{
			name: "weekday monday (1)",
			expr: "0 8 * * 1",
			from: base, // Sunday 2026-03-15
			want: time.Date(2026, 3, 16, 8, 0, 0, 0, time.UTC),
		},
		{
			name: "weekday 7 maps to sunday",
			expr: "30 10 * * 7",
			from: base, // Sunday 2026-03-15 10:12:30
			want: time.Date(2026, 3, 15, 10, 30, 0, 0, time.UTC),
		},
		{
			name: "specific month and dom",
			expr: "45 23 31 12 *",
			from: base,
			want: time.Date(2026, 12, 31, 23, 45, 0, 0, time.UTC),
		},
		{
			name: "leap year feb 29",
			expr: "0 0 29 2 *",
			from: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC),
			want: time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC),
		},
		{
			name: "dom and dow both restricted use OR semantics",
			expr: "0 9 20 * 1", // 20th of month OR Monday
			from: base,         // Sunday 2026-03-15 -> Monday 2026-03-16 matches first
			want: time.Date(2026, 3, 16, 9, 0, 0, 0, time.UTC),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NextCronTime(tc.expr, tc.from)
			if err != nil {
				t.Fatalf("NextCronTime(%q) error: %v", tc.expr, err)
			}
			if !got.Equal(tc.want) {
				t.Fatalf("NextCronTime(%q, %s) = %s, want %s", tc.expr, tc.from.Format(time.RFC3339), got.Format(time.RFC3339), tc.want.Format(time.RFC3339))
			}
		})
	}

	invalidExprs := []string{
		"",
		"@every",
		"@every -5s",
		"@every 0s",
		"@every notaduration",
		"@unknown",
		"* * *",
		"60 * * * *",
		"* 24 * * *",
		"* * 0 * *",
		"* * * 13 *",
		"* * * * 8",
		"*/0 * * * *",
		"10-5 * * * *",
		"0 0 31 2 *",
	}
	for _, bad := range invalidExprs {
		if _, err := NextCronTime(bad, base); err == nil {
			t.Fatalf("expected error for invalid cron expression %q", bad)
		}
	}
}

// T-11 (engine): Cron trigger increments run_count, advances next_check_at accurately, and stops at max_runs.
func TestCronTriggerMaxRunsAutoStop(t *testing.T) {
	ctx := context.Background()
	st, sess := openTriggerTestStore(t)

	t0 := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	trg, err := st.CreateTrigger(ctx, store.Trigger{
		SessionID:   sess.ID,
		Kind:        "cron",
		Name:        "five-min-patrol",
		Expr:        "*/5 * * * *",
		WakeMember:  "coord",
		WakePrompt:  "定期巡检",
		MaxRuns:     2,
		CreatedAt:   t0.Unix(),
		NextCheckAt: t0.Unix(),
	})
	if err != nil {
		t.Fatalf("CreateTrigger: %v", err)
	}

	var mu sync.Mutex
	var fired []FireEvent
	eng := NewEngine(st, Callbacks{
		OnFired: func(ctx context.Context, ev FireEvent) error {
			mu.Lock()
			fired = append(fired, ev)
			mu.Unlock()
			return nil
		},
	}, Options{})

	// First due tick at 10:00:00 -> run 1, next_check_at = 10:05:00, status still active.
	if err := eng.Tick(ctx, t0); err != nil {
		t.Fatalf("Tick 1: %v", err)
	}
	got1, err := st.GetTrigger(ctx, sess.ID, trg.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantNext := t0.Add(5 * time.Minute).Unix()
	if got1.Status != "active" || got1.RunCount != 1 || got1.NextCheckAt != wantNext {
		t.Fatalf("after run 1: status=%s run=%d next=%d (want active, 1, %d)", got1.Status, got1.RunCount, got1.NextCheckAt, wantNext)
	}

	// Intermediate tick at 10:03:00 -> not due yet, no additional fire.
	if err := eng.Tick(ctx, t0.Add(3*time.Minute)); err != nil {
		t.Fatalf("Tick mid: %v", err)
	}
	mu.Lock()
	if len(fired) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 fire before 10:05, got %d", len(fired))
	}
	mu.Unlock()

	// Second due tick at 10:05:00 -> run 2 reaches max_runs=2 -> status=fired, next_check_at=0.
	if err := eng.Tick(ctx, t0.Add(5*time.Minute)); err != nil {
		t.Fatalf("Tick 2: %v", err)
	}
	got2, err := st.GetTrigger(ctx, sess.ID, trg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got2.Status != "fired" || got2.RunCount != 2 || got2.NextCheckAt != 0 {
		t.Fatalf("after run 2: status=%s run=%d next=%d (want fired, 2, 0)", got2.Status, got2.RunCount, got2.NextCheckAt)
	}

	// Third tick at 10:10:00 -> already fired, MUST NOT fire again.
	if err := eng.Tick(ctx, t0.Add(10*time.Minute)); err != nil {
		t.Fatalf("Tick 3: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(fired) != 2 {
		t.Fatalf("expected exactly 2 total fires (max_runs=2), got %d", len(fired))
	}
}

// T-12: Condition trigger sleeps while failing, wakes when exit code == 0, and emits timeout alert when expired.
func TestConditionTriggerWaitFireAndTimeoutExpire(t *testing.T) {
	ctx := context.Background()
	st, sess := openTriggerTestStore(t)

	sentinelFile := filepath.Join(sess.RepoRoot, "build.ready")
	t0 := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)

	probeCmd := "test -f build.ready && echo ready-ok"
	failCmd := "exit 1"
	if runtime.GOOS == "windows" {
		probeCmd = "if exist build.ready (echo ready-ok) else (exit /b 1)"
		failCmd = "exit /b 1"
	}

	condA, err := st.CreateTrigger(ctx, store.Trigger{
		SessionID:    sess.ID,
		Kind:         "condition",
		Name:         "wait-sentinel",
		Expr:         probeCmd,
		IntervalSecs: 15,
		TimeoutSecs:  120,
		WakeMember:   "worker1",
		WakePrompt:   "构建产物已就绪，请继续集成",
		CreatedAt:    t0.Unix(),
		NextCheckAt:  t0.Unix(),
		ExpiresAt:    t0.Unix() + 120,
	})
	if err != nil {
		t.Fatalf("CreateTrigger A: %v", err)
	}

	// Trigger B: always fails, short timeout=30s -> must expire and invoke OnExpired.
	condB, err := st.CreateTrigger(ctx, store.Trigger{
		SessionID:    sess.ID,
		Kind:         "condition",
		Name:         "will-timeout",
		Expr:         failCmd,
		IntervalSecs: 10,
		TimeoutSecs:  30,
		WakeMember:   "coord",
		CreatedAt:    t0.Unix(),
		NextCheckAt:  t0.Unix(),
		ExpiresAt:    t0.Unix() + 30,
	})
	if err != nil {
		t.Fatalf("CreateTrigger B: %v", err)
	}

	var (
		mu      sync.Mutex
		fired   []FireEvent
		expired []ExpireEvent
	)
	eng := NewEngine(st, Callbacks{
		OnFired: func(ctx context.Context, ev FireEvent) error {
			mu.Lock()
			fired = append(fired, ev)
			mu.Unlock()
			return nil
		},
		OnExpired: func(ctx context.Context, ev ExpireEvent) error {
			mu.Lock()
			expired = append(expired, ev)
			mu.Unlock()
			return nil
		},
	}, Options{CommandTimeout: 5 * time.Second})

	// Tick 1 at t0: both fail -> stay active and advance next_check_at by interval.
	if err := eng.Tick(ctx, t0); err != nil {
		t.Fatalf("Tick t0: %v", err)
	}
	gotA1, _ := st.GetTrigger(ctx, sess.ID, condA.ID)
	gotB1, _ := st.GetTrigger(ctx, sess.ID, condB.ID)
	if gotA1.Status != "active" || gotA1.NextCheckAt != t0.Unix()+15 {
		t.Fatalf("expected condA active with next=%d, got status=%s next=%d", t0.Unix()+15, gotA1.Status, gotA1.NextCheckAt)
	}
	if gotB1.Status != "active" || gotB1.NextCheckAt != t0.Unix()+10 {
		t.Fatalf("expected condB active with next=%d, got status=%s next=%d", t0.Unix()+10, gotB1.Status, gotB1.NextCheckAt)
	}

	// Create sentinel file before condA's next check at t0+15s.
	if err := os.WriteFile(sentinelFile, []byte("done"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Tick 2 at t0+15s: condA succeeds -> fired; condB still failing -> rescheduled to t0+25s.
	if err := eng.Tick(ctx, t0.Add(15*time.Second)); err != nil {
		t.Fatalf("Tick t0+15s: %v", err)
	}
	gotA2, _ := st.GetTrigger(ctx, sess.ID, condA.ID)
	if gotA2.Status != "fired" || gotA2.RunCount != 1 {
		t.Fatalf("expected condA fired after sentinel created, got %+v", gotA2)
	}
	mu.Lock()
	if len(fired) != 1 || fired[0].Trigger.ID != condA.ID || fired[0].Trigger.WakeMember != "worker1" || !strings.Contains(fired[0].Output, "ready-ok") {
		mu.Unlock()
		t.Fatalf("unexpected fired events: %+v", fired)
	}
	if len(expired) != 0 {
		mu.Unlock()
		t.Fatalf("expected no expired events yet, got %+v", expired)
	}
	mu.Unlock()

	// Tick 3 at t0+30s: condB hits expires_at while failing -> expired + OnExpired invoked.
	if err := eng.Tick(ctx, t0.Add(30*time.Second)); err != nil {
		t.Fatalf("Tick t0+30s: %v", err)
	}
	gotB3, _ := st.GetTrigger(ctx, sess.ID, condB.ID)
	if gotB3.Status != "expired" {
		t.Fatalf("expected condB expired at deadline, got %+v", gotB3)
	}
	mu.Lock()
	if len(expired) != 1 || expired[0].Trigger.ID != condB.ID {
		mu.Unlock()
		t.Fatalf("expected 1 expired event for condB, got %+v", expired)
	}
	mu.Unlock()
}

func TestEngineBackgroundStartStopWithFastTick(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, sess := openTriggerTestStore(t)

	now := time.Now()
	_, err := st.CreateTrigger(ctx, store.Trigger{
		SessionID:   sess.ID,
		Kind:        "cron",
		Name:        "bg-fast",
		Expr:        "@every 1s",
		WakeMember:  "worker1",
		MaxRuns:     1,
		CreatedAt:   now.Unix() - 2,
		NextCheckAt: now.Unix() - 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	firedCh := make(chan FireEvent, 2)
	eng := NewEngine(st, Callbacks{
		OnFired: func(ctx context.Context, ev FireEvent) error {
			firedCh <- ev
			return nil
		},
	}, Options{TickInterval: 25 * time.Millisecond})

	eng.Start(ctx)
	defer eng.Stop()

	select {
	case ev := <-firedCh:
		if ev.Trigger.Name != "bg-fast" || ev.RunNum != 1 {
			t.Fatalf("unexpected background fire event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for background trigger engine tick")
	}
}

func TestConditionTriggerContinuousAndMultiRun(t *testing.T) {
	ctx := context.Background()
	st, sess := openTriggerTestStore(t)
	t0 := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)

	// 1. Continuous condition trigger (MaxRuns = -1 -> stored as 0 = unlimited).
	contTrg, err := st.CreateTrigger(ctx, store.Trigger{
		SessionID:    sess.ID,
		Kind:         "condition",
		Name:         "continuous-watcher",
		Expr:         "probe-cont",
		IntervalSecs: 60,
		WakeMember:   "coord",
		MaxRuns:      -1,
		CreatedAt:    t0.Unix(),
		NextCheckAt:  t0.Unix(),
	})
	if err != nil {
		t.Fatalf("CreateTrigger continuous: %v", err)
	}
	if contTrg.MaxRuns != 0 {
		t.Fatalf("expected continuous condition trigger MaxRuns=0, got %d", contTrg.MaxRuns)
	}

	// 2. Finite multi-run condition trigger (MaxRuns = 2).
	multiTrg, err := st.CreateTrigger(ctx, store.Trigger{
		SessionID:    sess.ID,
		Kind:         "condition",
		Name:         "two-shot-watcher",
		Expr:         "probe-two",
		IntervalSecs: 30,
		WakeMember:   "coord",
		MaxRuns:      2,
		CreatedAt:    t0.Unix(),
		NextCheckAt:  t0.Unix(),
	})
	if err != nil {
		t.Fatalf("CreateTrigger multi: %v", err)
	}

	var (
		mu         sync.Mutex
		contShould = true
		fired      []FireEvent
	)
	eng := NewEngine(st, Callbacks{
		OnFired: func(ctx context.Context, ev FireEvent) error {
			mu.Lock()
			fired = append(fired, ev)
			mu.Unlock()
			return nil
		},
	}, Options{
		Runner: func(ctx context.Context, workDir, expr string) (int, string, error) {
			mu.Lock()
			ok := contShould
			mu.Unlock()
			if expr == "probe-cont" {
				if ok {
					return 0, "NEW_ITEM", nil
				}
				return 1, "", nil
			}
			return 0, "TWO_OK", nil
		},
	})

	// Tick 1 at t0: both fire; both stay active and schedule next_check_at.
	if err := eng.Tick(ctx, t0); err != nil {
		t.Fatalf("Tick 1: %v", err)
	}
	c1, _ := st.GetTrigger(ctx, sess.ID, contTrg.ID)
	m1, _ := st.GetTrigger(ctx, sess.ID, multiTrg.ID)
	if c1.Status != "active" || c1.RunCount != 1 || c1.NextCheckAt != t0.Unix()+60 {
		t.Fatalf("continuous after run 1: status=%s run=%d next=%d", c1.Status, c1.RunCount, c1.NextCheckAt)
	}
	if m1.Status != "active" || m1.RunCount != 1 || m1.NextCheckAt != t0.Unix()+30 {
		t.Fatalf("multi after run 1: status=%s run=%d next=%d", m1.Status, m1.RunCount, m1.NextCheckAt)
	}

	// Tick 2 at t0+30s: multiTrg fires 2nd time -> reaches max_runs=2 -> status="fired".
	if err := eng.Tick(ctx, t0.Add(30*time.Second)); err != nil {
		t.Fatalf("Tick 2: %v", err)
	}
	m2, _ := st.GetTrigger(ctx, sess.ID, multiTrg.ID)
	if m2.Status != "fired" || m2.RunCount != 2 || m2.NextCheckAt != 0 {
		t.Fatalf("multi after run 2: status=%s run=%d next=%d", m2.Status, m2.RunCount, m2.NextCheckAt)
	}

	// Tick 3 at t0+60s: contTrg probes false -> stays active, run_count stays 1, next_check_at=t0+120s.
	mu.Lock()
	contShould = false
	mu.Unlock()
	if err := eng.Tick(ctx, t0.Add(60*time.Second)); err != nil {
		t.Fatalf("Tick 3: %v", err)
	}
	c3, _ := st.GetTrigger(ctx, sess.ID, contTrg.ID)
	if c3.Status != "active" || c3.RunCount != 1 || c3.NextCheckAt != t0.Unix()+120 {
		t.Fatalf("continuous after miss: status=%s run=%d next=%d", c3.Status, c3.RunCount, c3.NextCheckAt)
	}

	// Tick 4 at t0+120s: contTrg probes true again -> run_count=2 and STILL active!
	mu.Lock()
	contShould = true
	mu.Unlock()
	if err := eng.Tick(ctx, t0.Add(120*time.Second)); err != nil {
		t.Fatalf("Tick 4: %v", err)
	}
	c4, _ := st.GetTrigger(ctx, sess.ID, contTrg.ID)
	if c4.Status != "active" || c4.RunCount != 2 || c4.NextCheckAt != t0.Unix()+180 {
		t.Fatalf("continuous after run 2: status=%s run=%d next=%d", c4.Status, c4.RunCount, c4.NextCheckAt)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(fired) != 4 {
		t.Fatalf("expected 4 total fire callbacks (2 continuous + 2 multi), got %d", len(fired))
	}
}
