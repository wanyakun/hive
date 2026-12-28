package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/bootstrap"
	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/store"
)

type fakeFollowRPC struct {
	mu              sync.Mutex
	session         store.Session
	member          store.Member
	turnEvents      []store.TurnEvent
	streamEvents    chan daemon.StreamEvent
	subReady        chan struct{}
	subReadyOnce    sync.Once
	stateCalls      []daemon.WorkerStateParams
	statusCallCount int
	onStatusCall    func(st *fakeFollowRPC)
	onWorkerState   func(st *fakeFollowRPC, p daemon.WorkerStateParams)
}

func newFakeFollowRPC(sess store.Session, mem store.Member, initialEvents []store.TurnEvent) *fakeFollowRPC {
	return &fakeFollowRPC{
		session:      sess,
		member:       mem,
		turnEvents:   initialEvents,
		streamEvents: make(chan daemon.StreamEvent, 64),
		subReady:     make(chan struct{}),
	}
}

func (f *fakeFollowRPC) Call(_ context.Context, method string, params any, out any) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	var src any
	switch method {
	case "turn.events":
		cp := make([]store.TurnEvent, len(f.turnEvents))
		copy(cp, f.turnEvents)
		src = cp
	case "session.status":
		f.statusCallCount++
		if f.onStatusCall != nil {
			f.onStatusCall(f)
		}
		src = store.SessionStatus{
			Session: f.session,
			Members: []store.Member{f.member},
		}
	case "worker.state":
		if p, ok := params.(daemon.WorkerStateParams); ok {
			f.stateCalls = append(f.stateCalls, p)
			f.member.State = p.State
			f.member.StateReason = p.Reason
			if f.onWorkerState != nil {
				f.onWorkerState(f, p)
			}
			src = f.member
		}
	default:
		return nil
	}
	if out == nil || src == nil {
		return nil
	}
	b, err := json.Marshal(src)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (f *fakeFollowRPC) Subscribe(ctx context.Context, _ string, onEvent func(daemon.StreamEvent)) error {
	f.subReadyOnce.Do(func() { close(f.subReady) })
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev := <-f.streamEvents:
			if onEvent != nil {
				onEvent(ev)
			}
		}
	}
}

func TestFollowWorkingTurnStreamsEventsDedupsAndAutoAttachesWithFreshNativeSessionID(t *testing.T) {
	now := time.Now().Unix()
	sess := store.Session{ID: "hs_follow_1", Name: "follow-demo", RepoRoot: t.TempDir(), Status: "active"}
	mem := store.Member{
		SessionID:    sess.ID,
		Name:         "gpt",
		Role:         "worker",
		Driver:       "codex",
		State:        "working",
		ActiveTurnID: "turn_001",
	}
	initial := []store.TurnEvent{
		{ID: 10, SessionID: sess.ID, TurnID: "turn_001", MemberName: "gpt", Kind: "thinking", Summary: "检查任务上下文", CreatedAt: now - 2},
		{ID: 11, SessionID: sess.ID, TurnID: "turn_001", MemberName: "gpt", Kind: "tool_call", Summary: "read_file app.go", CreatedAt: now - 1},
	}

	rpc := newFakeFollowRPC(sess, mem, initial)
	var out bytes.Buffer

	// Emit a duplicate of ID 11, a fresh tool_result, a text output, and then transition working -> waiting
	// with newly bound NativeSessionID persisted on session.status.
	go func() {
		<-rpc.subReady
		time.Sleep(25 * time.Millisecond)
		// Duplicate of replayed tool_call (must be deduplicated)
		rpc.streamEvents <- daemon.StreamEvent{
			SessionID:  sess.ID,
			Kind:       "turn_event",
			TS:         now - 1,
			TurnID:     "turn_001",
			MemberName: "gpt",
			EventKind:  "tool_call",
			Summary:    "read_file app.go",
		}
		rpc.streamEvents <- daemon.StreamEvent{
			SessionID:  sess.ID,
			Kind:       "turn_event",
			TS:         now,
			TurnID:     "turn_001",
			MemberName: "gpt",
			EventKind:  "tool_result",
			Summary:    "读取完成 120 行",
		}
		rpc.streamEvents <- daemon.StreamEvent{
			SessionID:  sess.ID,
			Kind:       "turn_event",
			TS:         now + 1,
			TurnID:     "turn_001",
			MemberName: "gpt",
			EventKind:  "text",
			Summary:    "已完成修改并验证通过",
		}
		// Persist newly bound NativeSessionID in status and publish member waiting event!
		rpc.mu.Lock()
		rpc.member.State = "waiting"
		rpc.member.ActiveTurnID = ""
		rpc.member.NativeSessionID = "codex-native-sess-42"
		doneMem := rpc.member
		rpc.mu.Unlock()

		rpc.streamEvents <- daemon.StreamEvent{
			SessionID:  sess.ID,
			Kind:       "member",
			TS:         now + 2,
			MemberName: "gpt",
			Member:     &doneMem,
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	res, err := followWorkingTurnBeforeAttach(ctx, rpc, sess, mem, followWorkingOptions{
		In:           bytes.NewBuffer(nil),
		Out:          &out,
		PollInterval: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("followWorkingTurnBeforeAttach error: %v", err)
	}
	if res.Outcome != followOutcomeCompleted {
		t.Fatalf("expected outcome=%q, got %q", followOutcomeCompleted, res.Outcome)
	}
	if res.NeedRestoreWaiting {
		t.Fatalf("natural completion should not set NeedRestoreWaiting")
	}
	if res.Member.NativeSessionID != "codex-native-sess-42" {
		t.Fatalf("expected refreshed NativeSessionID=codex-native-sess-42, got %q", res.Member.NativeSessionID)
	}

	// Verify BuildAttachCommand uses the newly refreshed NativeSessionID!
	argv, _, err := bootstrap.BuildAttachCommand(res.Session, res.Member)
	if err != nil {
		t.Fatalf("BuildAttachCommand error: %v", err)
	}
	joinedArgv := strings.Join(argv, " ")
	if !strings.Contains(joinedArgv, "resume") || !strings.Contains(joinedArgv, "codex-native-sess-42") {
		t.Fatalf("expected codex resume with fresh NativeSessionID, got argv=%v", argv)
	}

	rendered := out.String()
	for _, want := range []string{
		"@gpt 正在执行后台无头轮次",
		"turn_001",
		"[Enter / Ctrl+O]",
		"[Ctrl+X]",
		"[q / Ctrl+C]",
		"[F1 / Alt+←]",
		"💭 THINK",
		"检查任务上下文",
		"🔧 TOOL",
		"read_file app.go",
		"✓ RESULT",
		"读取完成 120 行",
		"📝 TEXT",
		"已完成修改并验证通过",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("expected %q in follow output:\n%s", want, rendered)
		}
	}
	if gotCount := strings.Count(rendered, "read_file app.go"); gotCount != 1 {
		t.Fatalf("expected deduplicated 'read_file app.go' count=1, got %d:\n%s", gotCount, rendered)
	}
	rpc.mu.Lock()
	defer rpc.mu.Unlock()
	if len(rpc.stateCalls) != 0 {
		t.Fatalf("natural completion must not call worker.state, got %+v", rpc.stateCalls)
	}
}

func TestFollowWorkingTurnEnterAndCtrlOAttachNowWithoutInterrupting(t *testing.T) {
	cases := []struct {
		name  string
		input string
	}{
		{name: "Enter", input: "\r"},
		{name: "Ctrl+O", input: "\x0f"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := store.Session{ID: "hs_direct_1", Name: "direct-demo", RepoRoot: t.TempDir(), Status: "active"}
			mem := store.Member{
				SessionID:    sess.ID,
				Name:         "gpt",
				Role:         "worker",
				Driver:       "agy",
				State:        "working",
				ActiveTurnID: "turn_direct",
			}
			rpc := newFakeFollowRPC(sess, mem, nil)
			rpc.onStatusCall = func(st *fakeFollowRPC) {
				// Simulate NativeSessionID bound while turn is still working
				st.member.NativeSessionID = "agy-live-session-88"
			}

			pr, pw := io.Pipe()
			defer pr.Close()
			go func() {
				<-rpc.subReady
				time.Sleep(20 * time.Millisecond)
				// Send an escape sequence (F1 / Alt+Left) first to confirm it is ignored!
				_, _ = pw.Write([]byte("\x1bOP"))
				time.Sleep(15 * time.Millisecond)
				_, _ = pw.Write([]byte("\x1b[1;3D"))
				time.Sleep(15 * time.Millisecond)
				_, _ = pw.Write([]byte(tc.input))
				_ = pw.Close()
			}()

			var out bytes.Buffer
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			res, err := followWorkingTurnBeforeAttach(ctx, rpc, sess, mem, followWorkingOptions{
				In:           pr,
				Out:          &out,
				PollInterval: 500 * time.Millisecond,
			})
			if err != nil {
				t.Fatalf("followWorkingTurnBeforeAttach error: %v", err)
			}
			if res.Outcome != followOutcomeAttachNow {
				t.Fatalf("expected outcome=%q, got %q", followOutcomeAttachNow, res.Outcome)
			}
			if res.NeedRestoreWaiting {
				t.Fatalf("direct attach must not set NeedRestoreWaiting")
			}
			if res.Member.NativeSessionID != "agy-live-session-88" {
				t.Fatalf("expected refreshed NativeSessionID=agy-live-session-88, got %q", res.Member.NativeSessionID)
			}

			rpc.mu.Lock()
			defer rpc.mu.Unlock()
			if len(rpc.stateCalls) != 0 {
				t.Fatalf("Enter/Ctrl+O direct attach must NOT interrupt via worker.state, got %+v", rpc.stateCalls)
			}
		})
	}
}

func TestFollowWorkingTurnCtrlXInterruptTakeoverAndRestoreAfterBridge(t *testing.T) {
	sess := store.Session{ID: "hs_ctrlx_1", Name: "ctrlx-demo", RepoRoot: t.TempDir(), Status: "active"}
	mem := store.Member{
		SessionID:    sess.ID,
		Name:         "gpt",
		Role:         "worker",
		Driver:       "codex",
		State:        "working",
		ActiveTurnID: "turn_interrupt_me",
	}

	rpc := newFakeFollowRPC(sess, mem, nil)
	hibernatePolls := 0
	rpc.onStatusCall = func(st *fakeFollowRPC) {
		if st.member.State == "hibernated" {
			hibernatePolls++
			if hibernatePolls >= 2 {
				st.member.ActiveTurnID = ""
				st.member.NativeSessionID = "codex-interrupted-fresh-99"
			}
		}
	}

	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		<-rpc.subReady
		time.Sleep(20 * time.Millisecond)
		_, _ = pw.Write([]byte{0x18}) // Ctrl+X
		_ = pw.Close()
	}()

	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	res, err := followWorkingTurnBeforeAttach(ctx, rpc, sess, mem, followWorkingOptions{
		In:               pr,
		Out:              &out,
		PollInterval:     500 * time.Millisecond,
		InterruptTimeout: 1 * time.Second,
		InterruptPoll:    15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("followWorkingTurnBeforeAttach Ctrl+X error: %v", err)
	}
	if res.Outcome != followOutcomeInterruptTakeover {
		t.Fatalf("expected outcome=%q, got %q", followOutcomeInterruptTakeover, res.Outcome)
	}
	if !res.NeedRestoreWaiting {
		t.Fatal("expected NeedRestoreWaiting=true on Ctrl+X interrupt takeover")
	}
	if res.Member.State != "hibernated" || res.Member.StateReason != humanTakeoverReason {
		t.Fatalf("expected hibernated/human_takeover member, got %+v", res.Member)
	}
	if res.Member.NativeSessionID != "codex-interrupted-fresh-99" {
		t.Fatalf("expected refreshed NativeSessionID=codex-interrupted-fresh-99, got %q", res.Member.NativeSessionID)
	}

	// Now verify restoreWorkerWaitingAfterBridge waits until LiveTerminals registers before restoring waiting!
	bridgePolls := 0
	rpc.mu.Lock()
	rpc.onStatusCall = func(st *fakeFollowRPC) {
		bridgePolls++
		if bridgePolls >= 3 {
			st.member.LiveTerminals = 1
		}
	}
	rpc.mu.Unlock()

	restored := restoreWorkerWaitingAfterBridge(
		ctx,
		rpc,
		sess.ID,
		"gpt",
		res.Member.LiveTerminals,
		1*time.Second,
		15*time.Millisecond,
	)
	if !restored {
		t.Fatal("expected restoreWorkerWaitingAfterBridge to restore waiting once LiveTerminals > base")
	}

	rpc.mu.Lock()
	defer rpc.mu.Unlock()
	if len(rpc.stateCalls) != 2 {
		t.Fatalf("expected 2 worker.state calls (hibernated then waiting), got %+v", rpc.stateCalls)
	}
	if rpc.stateCalls[0].State != "hibernated" || rpc.stateCalls[0].Reason != humanTakeoverReason {
		t.Fatalf("unexpected first worker.state call: %+v", rpc.stateCalls[0])
	}
	if rpc.stateCalls[1].State != "waiting" || rpc.stateCalls[1].Reason != "" {
		t.Fatalf("unexpected second worker.state call: %+v", rpc.stateCalls[1])
	}
}

func TestFollowWorkingTurnQuitAndCtrlCLeaveHeadlessTurnUntouched(t *testing.T) {
	cases := []struct {
		name  string
		input byte
	}{
		{name: "q", input: 'q'},
		{name: "Ctrl+C", input: 0x03},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := store.Session{ID: "hs_quit_1", Name: "quit-demo", RepoRoot: t.TempDir(), Status: "active"}
			mem := store.Member{
				SessionID:    sess.ID,
				Name:         "gpt",
				Role:         "worker",
				Driver:       "codex",
				State:        "working",
				ActiveTurnID: "turn_keep_alive",
			}
			rpc := newFakeFollowRPC(sess, mem, nil)
			pr, pw := io.Pipe()
			defer pr.Close()
			go func() {
				<-rpc.subReady
				time.Sleep(20 * time.Millisecond)
				_, _ = pw.Write([]byte{tc.input})
				_ = pw.Close()
			}()

			var out bytes.Buffer
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			res, err := followWorkingTurnBeforeAttach(ctx, rpc, sess, mem, followWorkingOptions{
				In:           pr,
				Out:          &out,
				PollInterval: 500 * time.Millisecond,
			})
			if err != nil {
				t.Fatalf("followWorkingTurnBeforeAttach quit error: %v", err)
			}
			if res.Outcome != followOutcomeQuit {
				t.Fatalf("expected outcome=%q, got %q", followOutcomeQuit, res.Outcome)
			}
			if res.NeedRestoreWaiting {
				t.Fatal("quit must not set NeedRestoreWaiting")
			}
			if !strings.Contains(out.String(), "后台无头任务继续运行") {
				t.Fatalf("expected safe exit message in output:\n%s", out.String())
			}

			rpc.mu.Lock()
			defer rpc.mu.Unlock()
			if len(rpc.stateCalls) != 0 {
				t.Fatalf("q/Ctrl+C must NEVER call worker.state, got %+v", rpc.stateCalls)
			}
		})
	}
}

func TestRestoreWorkerWaitingAfterBridgeSkipsManualPause(t *testing.T) {
	sess := store.Session{ID: "hs_guard_1", Name: "guard-demo", RepoRoot: t.TempDir(), Status: "active"}
	mem := store.Member{
		SessionID:     sess.ID,
		Name:          "gpt",
		Role:          "worker",
		Driver:        "codex",
		State:         "hibernated",
		StateReason:   "manual_pause_tui",
		LiveTerminals: 1,
	}
	rpc := newFakeFollowRPC(sess, mem, nil)

	restored := restoreWorkerWaitingAfterBridge(
		context.Background(),
		rpc,
		sess.ID,
		"gpt",
		0,
		200*time.Millisecond,
		15*time.Millisecond,
	)
	if restored {
		t.Fatal("expected restoreWorkerWaitingAfterBridge NOT to override manual_pause_tui")
	}
	rpc.mu.Lock()
	defer rpc.mu.Unlock()
	if len(rpc.stateCalls) != 0 {
		t.Fatalf("expected 0 worker.state calls when state reason != human_takeover, got %+v", rpc.stateCalls)
	}
}

func TestFollowWorkingTurnPollFallbackDetectsCompletion(t *testing.T) {
	sess := store.Session{ID: "hs_poll_1", Name: "poll-demo", RepoRoot: t.TempDir(), Status: "active"}
	mem := store.Member{
		SessionID:    sess.ID,
		Name:         "gpt",
		Role:         "worker",
		Driver:       "codex",
		State:        "working",
		ActiveTurnID: "turn_poll_01",
	}
	rpc := newFakeFollowRPC(sess, mem, nil)
	rpc.onStatusCall = func(st *fakeFollowRPC) {
		if st.statusCallCount >= 2 {
			st.member.State = "waiting"
			st.member.ActiveTurnID = ""
			st.member.NativeSessionID = "codex-polled-id-55"
		}
	}

	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	res, err := followWorkingTurnBeforeAttach(ctx, rpc, sess, mem, followWorkingOptions{
		In:           bytes.NewBuffer(nil),
		Out:          &out,
		PollInterval: 30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("poll fallback error: %v", err)
	}
	if res.Outcome != followOutcomeCompleted {
		t.Fatalf("expected outcome=%q, got %q", followOutcomeCompleted, res.Outcome)
	}
	if res.Member.NativeSessionID != "codex-polled-id-55" {
		t.Fatalf("expected NativeSessionID=codex-polled-id-55, got %q", res.Member.NativeSessionID)
	}
}

func TestHumanTakeoverGuardRestoresOnFailureAndFastExitButPreservesManualPause(t *testing.T) {
	sess := store.Session{ID: "hs_guard_exit", Name: "guard-exit", RepoRoot: t.TempDir(), Status: "active"}

	t.Run("AttachOrLaunchErrorRestoresWaiting", func(t *testing.T) {
		mem := store.Member{
			SessionID:   sess.ID,
			Name:        "gpt",
			Role:        "worker",
			Driver:      "codex",
			State:       "hibernated",
			StateReason: humanTakeoverReason,
		}
		rpc := newFakeFollowRPC(sess, mem, nil)
		boom := errors.New("mock launch error")
		err := withHumanTakeoverGuard(rpc, sess.ID, "gpt", true, func() error {
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("expected error %v propagated, got %v", boom, err)
		}
		rpc.mu.Lock()
		defer rpc.mu.Unlock()
		if rpc.member.State != "waiting" || len(rpc.stateCalls) != 1 || rpc.stateCalls[0].State != "waiting" {
			t.Fatalf("expected fallback restore to waiting on error, member=%+v calls=%+v", rpc.member, rpc.stateCalls)
		}
	})

	t.Run("FastExitBeforeBridgeRegisteredRestoresWaiting", func(t *testing.T) {
		mem := store.Member{
			SessionID:     sess.ID,
			Name:          "gpt",
			Role:          "worker",
			Driver:        "codex",
			State:         "hibernated",
			StateReason:   humanTakeoverReason,
			LiveTerminals: 0,
		}
		rpc := newFakeFollowRPC(sess, mem, nil)
		err := withHumanTakeoverGuard(rpc, sess.ID, "gpt", true, func() error {
			// Simulate PTY fast exit canceling bridgeCtx before LiveTerminals ever becomes > 0.
			bridgeCtx, bridgeCancel := context.WithCancel(context.Background())
			done := make(chan bool, 1)
			go func() {
				done <- restoreWorkerWaitingAfterBridge(bridgeCtx, rpc, sess.ID, "gpt", 0, 2*time.Second, 20*time.Millisecond)
			}()
			time.Sleep(25 * time.Millisecond)
			bridgeCancel()
			if <-done {
				t.Error("expected restoreWorkerWaitingAfterBridge to return false when canceled before bridge registered")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		rpc.mu.Lock()
		defer rpc.mu.Unlock()
		if rpc.member.State != "waiting" {
			t.Fatalf("expected withHumanTakeoverGuard fallback to restore waiting after fast exit, got %+v", rpc.member)
		}
	})

	t.Run("NeverOverridesManualPause", func(t *testing.T) {
		mem := store.Member{
			SessionID:   sess.ID,
			Name:        "gpt",
			Role:        "worker",
			Driver:      "codex",
			State:       "hibernated",
			StateReason: "manual_pause",
		}
		rpc := newFakeFollowRPC(sess, mem, nil)
		_ = withHumanTakeoverGuard(rpc, sess.ID, "gpt", true, func() error {
			return errors.New("launch failed")
		})
		rpc.mu.Lock()
		defer rpc.mu.Unlock()
		if rpc.member.State != "hibernated" || len(rpc.stateCalls) != 0 {
			t.Fatalf("fallback guard must NEVER clobber manual_pause, member=%+v calls=%+v", rpc.member, rpc.stateCalls)
		}
	})
}
