package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/muesli/cancelreader"

	"github.com/wanyakun/hive/internal/daemon"
	"github.com/wanyakun/hive/internal/store"
)

const humanTakeoverReason = "human_takeover"

type openFollowClient interface {
	Call(ctx context.Context, method string, params any, out any) error
	Subscribe(ctx context.Context, sessionID string, onEvent func(daemon.StreamEvent)) error
}

type followOutcomeKind string

const (
	followOutcomeCompleted         followOutcomeKind = "completed"
	followOutcomeAttachNow         followOutcomeKind = "attach_now"
	followOutcomeInterruptTakeover followOutcomeKind = "interrupt_takeover"
	followOutcomeQuit              followOutcomeKind = "quit"
)

type followWorkingOptions struct {
	In               io.Reader
	Out              io.Writer
	PollInterval     time.Duration
	InterruptTimeout time.Duration
	InterruptPoll    time.Duration
}

type followWorkingResult struct {
	Outcome            followOutcomeKind
	Session            store.Session
	Member             store.Member
	NeedRestoreWaiting bool
}

type followKeyAction int

const (
	followKeyNone followKeyAction = iota
	followKeyAttachNow
	followKeyInterruptTakeover
	followKeyQuit
)

func parseFollowKeyBytes(data []byte) followKeyAction {
	if len(data) == 0 {
		return followKeyNone
	}
	// Ignore ANSI/VT escape sequences (arrows, F1, Alt+Left, mouse scroll reports, etc.)
	// so escape payload bytes never trigger accidental single-key actions.
	if data[0] == 0x1b {
		return followKeyNone
	}
	for _, b := range data {
		switch b {
		case 0x1b:
			return followKeyNone
		case '\r', '\n', 0x0f: // Enter or Ctrl+O
			return followKeyAttachNow
		case 0x18: // Ctrl+X
			return followKeyInterruptTakeover
		case 'q', 'Q', 0x03: // q or Ctrl+C
			return followKeyQuit
		}
	}
	return followKeyNone
}

func eventDedupKey(turnID string, ts int64, kind, summary, detail string) string {
	return fmt.Sprintf("%s|%d|%s|%s|%s",
		strings.TrimSpace(turnID),
		ts,
		strings.ToLower(strings.TrimSpace(kind)),
		strings.TrimSpace(summary),
		strings.TrimSpace(detail),
	)
}

func formatFollowTurnEvent(ts int64, kind, summary, detail string) []string {
	tsStr := "--:--:--"
	if ts > 0 {
		tsStr = time.Unix(ts, 0).Format("15:04:05")
	}
	k := strings.ToLower(strings.TrimSpace(kind))
	var badge string
	switch k {
	case "thinking":
		badge = "\033[2m💭 THINK \033[0m"
	case "tool_call", "tool":
		badge = "\033[34m🔧 TOOL  \033[0m"
	case "tool_result":
		badge = "\033[32m✓ RESULT\033[0m"
	case "text":
		badge = "\033[37m📝 TEXT  \033[0m"
	case "error", "failed":
		badge = "\033[31m✗ ERROR \033[0m"
	case "quota_halt":
		badge = "\033[33m⚠ QUOTA \033[0m"
	case "turn_start":
		badge = "\033[36m▶ START \033[0m"
	case "turn_end":
		badge = "\033[2m■ END   \033[0m"
	default:
		label := strings.ToUpper(k)
		if label == "" {
			label = "EVENT"
		}
		badge = fmt.Sprintf("\033[36m· %-6s\033[0m", label)
	}

	cleanSummary := strings.TrimSpace(summary)
	cleanDetail := strings.TrimSpace(detail)
	if cleanSummary == "" && cleanDetail != "" {
		firstLine := strings.SplitN(strings.ReplaceAll(cleanDetail, "\r\n", "\n"), "\n", 2)[0]
		cleanSummary = strings.TrimSpace(firstLine)
		cleanDetail = ""
	}
	lines := []string{fmt.Sprintf("\033[2m%s\033[0m %s %s", tsStr, badge, cleanSummary)}

	if cleanDetail != "" && (k == "error" || k == "failed" || k == "quota_halt" || k == "tool_result") {
		rawLines := strings.Split(strings.ReplaceAll(cleanDetail, "\r\n", "\n"), "\n")
		for i, dl := range rawLines {
			if i >= 3 {
				lines = append(lines, "    \033[2m│ ...\033[0m")
				break
			}
			dl = strings.TrimSpace(dl)
			if dl == "" {
				continue
			}
			lines = append(lines, "    \033[2m│ "+dl+"\033[0m")
		}
	}
	return lines
}

func fetchLatestSessionMember(ctx context.Context, client openFollowClient, sessionID, memberName string) (store.Session, store.Member, bool, error) {
	callCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var st store.SessionStatus
	if err := client.Call(callCtx, "session.status", daemon.SessionIDParams{SessionID: sessionID}, &st); err != nil {
		return store.Session{}, store.Member{}, false, err
	}
	for _, mem := range st.Members {
		if mem.Name == memberName {
			return st.Session, mem, true, nil
		}
	}
	return st.Session, store.Member{}, false, nil
}

// followWorkingTurnBeforeAttach streams live turn events while a non-coordinator member is executing
// a headless turn, supporting 0-second automatic transition into the native CLI on completion as well
// as single-key direct attach (Enter/Ctrl+O), interrupt+takeover (Ctrl+X), and safe quit (q/Ctrl+C).
func followWorkingTurnBeforeAttach(
	ctx context.Context,
	client openFollowClient,
	sess store.Session,
	target store.Member,
	opts followWorkingOptions,
) (followWorkingResult, error) {
	out := opts.Out
	if out == nil {
		out = os.Stderr
	}
	in := opts.In
	if in == nil {
		in = os.Stdin
	}
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = 1 * time.Second
	}
	interruptTimeout := opts.InterruptTimeout
	if interruptTimeout <= 0 {
		interruptTimeout = 1500 * time.Millisecond
	}
	interruptPoll := opts.InterruptPoll
	if interruptPoll <= 0 {
		interruptPoll = 80 * time.Millisecond
	}

	var (
		rawMode     bool
		rawFd       uintptr
		savedTermSt *term.State
		restoreOnce sync.Once
	)
	restoreTerminal := func() {
		restoreOnce.Do(func() {
			if rawMode && savedTermSt != nil {
				_ = term.Restore(rawFd, savedTermSt)
				rawMode = false
			}
		})
	}
	defer restoreTerminal()

	if f, ok := in.(*os.File); ok && term.IsTerminal(f.Fd()) {
		if st, err := term.MakeRaw(f.Fd()); err == nil {
			rawMode = true
			rawFd = f.Fd()
			savedTermSt = st
		}
	}

	writeLine := func(s string) {
		norm := strings.ReplaceAll(s, "\r\n", "\n")
		if rawMode {
			norm = strings.ReplaceAll(norm, "\n", "\r\n")
			_, _ = io.WriteString(out, norm+"\r\n")
		} else {
			_, _ = io.WriteString(out, norm+"\n")
		}
	}

	turnLabel := strings.TrimSpace(target.ActiveTurnID)
	if turnLabel == "" {
		turnLabel = "active"
	}
	driverLabel := strings.TrimSpace(target.Driver)
	if driverLabel == "" {
		driverLabel = "agent"
	}

	// Render live follow banner.
	writeLine(fmt.Sprintf("\033[1;33m━━ ⚡ HIVE @%s 正在执行后台无头轮次（Turn: %s │ 驱动: %s）━━\033[0m",
		target.Name, turnLabel, driverLabel))
	writeLine(fmt.Sprintf("\033[36m下方正在同步实时输出 · 本轮一结束将 0 秒自动无缝进入 100%% 原生 %s CLI（并开启共驾自动唤醒）\033[0m",
		driverLabel))
	writeLine(fmt.Sprintf("  \033[1;32m[Enter / Ctrl+O]\033[0m 立即直接打开原生 %s CLI（不中断后台正在跑的无头轮次，适合立刻查看历史对话）", driverLabel))
	writeLine(fmt.Sprintf("  \033[1;33m[Ctrl+X]\033[0m         立即中断当前无头轮次并接管原生 %s CLI（自动保留最新会话上下文并恢复共驾）", driverLabel))
	writeLine("  \033[2m[q / Ctrl+C]\033[0m     仅退出当前跟随视图（绝不误杀后台正在执行的无头任务）")
	writeLine("  \033[2m[F1 / Alt+←]\033[0m     切回左栏（中列在后台继续静默等待，本轮结束瞬间自动变成就绪原生 CLI）")
	writeLine("\033[2m──────────────────────────────────────────────────────────────────────────────\033[0m")

	followCtx, followCancel := context.WithCancel(ctx)
	defer followCancel()

	// Subscribe BEFORE replaying turn.events so no event is ever lost in the gap.
	streamCh := make(chan daemon.StreamEvent, 128)
	go func() {
		_ = client.Subscribe(followCtx, sess.ID, func(ev daemon.StreamEvent) {
			select {
			case streamCh <- ev:
			case <-followCtx.Done():
			}
		})
	}()

	seenIDs := make(map[int64]bool)
	seenKeys := make(map[string]bool)
	activeTurnID := strings.TrimSpace(target.ActiveTurnID)

	emitEvent := func(id int64, turnID string, ts int64, kind, summary, detail string) {
		if activeTurnID != "" && turnID != "" && turnID != activeTurnID {
			return
		}
		if id > 0 {
			if seenIDs[id] {
				return
			}
			seenIDs[id] = true
		}
		key := eventDedupKey(turnID, ts, kind, summary, detail)
		if seenKeys[key] {
			return
		}
		seenKeys[key] = true
		for _, line := range formatFollowTurnEvent(ts, kind, summary, detail) {
			writeLine(line)
		}
	}

	replayTurnEvents := func() {
		callCtx, cancel := context.WithTimeout(followCtx, 3*time.Second)
		defer cancel()
		var events []store.TurnEvent
		if err := client.Call(callCtx, "turn.events", daemon.ListTurnEventsParams{
			SessionID:  sess.ID,
			MemberName: target.Name,
			Limit:      120,
		}, &events); err != nil {
			return
		}
		// When ActiveTurnID is not yet populated, cap replay to the most recent 15 events
		// so ancient history never pushes the top follow banner off screen.
		if activeTurnID == "" && len(events) > 15 {
			events = events[len(events)-15:]
		}
		for _, ev := range events {
			if ev.MemberName != "" && ev.MemberName != target.Name {
				continue
			}
			emitEvent(ev.ID, ev.TurnID, ev.CreatedAt, ev.Kind, ev.Summary, ev.Detail)
		}
	}

	replayTurnEvents()

	// Cancellable single-key listener so we NEVER leak a blocked os.Stdin.Read goroutine
	// into the subsequent native CLI PTY host.
	keyCh := make(chan followKeyAction, 4)
	var (
		cr            cancelreader.CancelReader
		keyReaderDone chan struct{}
		stopKeysOnce  sync.Once
	)
	stopKeyReader := func() {
		stopKeysOnce.Do(func() {
			if cr != nil {
				canceled := cr.Cancel()
				if canceled && keyReaderDone != nil {
					<-keyReaderDone
				}
				_ = cr.Close()
			}
		})
	}
	defer func() {
		stopKeyReader()
		restoreTerminal()
	}()

	if in != nil {
		if r, crErr := cancelreader.NewReader(in); crErr == nil {
			cr = r
			keyReaderDone = make(chan struct{})
			go func() {
				defer close(keyReaderDone)
				buf := make([]byte, 32)
				for {
					n, rerr := cr.Read(buf)
					if n > 0 {
						if act := parseFollowKeyBytes(buf[:n]); act != followKeyNone {
							select {
							case keyCh <- act:
							default:
							}
							return
						}
					}
					if rerr != nil {
						return
					}
				}
			}()
		}
	}

	latestSession := sess
	latestMember := target
	outcome := followOutcomeQuit

	pollTicker := time.NewTicker(pollInterval)
	defer pollTicker.Stop()

loop:
	for {
		select {
		case <-ctx.Done():
			outcome = followOutcomeQuit
			break loop

		case act := <-keyCh:
			switch act {
			case followKeyAttachNow:
				outcome = followOutcomeAttachNow
				break loop
			case followKeyInterruptTakeover:
				outcome = followOutcomeInterruptTakeover
				break loop
			case followKeyQuit:
				outcome = followOutcomeQuit
				break loop
			}

		case ev := <-streamCh:
			switch ev.Kind {
			case "turn_event":
				if ev.MemberName != "" && ev.MemberName != target.Name {
					continue
				}
				if activeTurnID == "" && ev.TurnID != "" {
					activeTurnID = ev.TurnID
				}
				emitEvent(0, ev.TurnID, ev.TS, ev.EventKind, ev.Summary, ev.Detail)

			case "member":
				if ev.Member != nil && ev.Member.Name == target.Name {
					latestMember = *ev.Member
					if strings.TrimSpace(ev.Member.ActiveTurnID) != "" {
						activeTurnID = strings.TrimSpace(ev.Member.ActiveTurnID)
					}
					if !strings.EqualFold(strings.TrimSpace(ev.Member.State), "working") {
						outcome = followOutcomeCompleted
						break loop
					}
				}

			case "resync":
				replayTurnEvents()
				if freshSess, freshMem, found, err := fetchLatestSessionMember(followCtx, client, sess.ID, target.Name); err == nil && found {
					latestSession = freshSess
					latestMember = freshMem
					if !strings.EqualFold(strings.TrimSpace(freshMem.State), "working") {
						outcome = followOutcomeCompleted
						break loop
					}
				}
			}

		case <-pollTicker.C:
			if freshSess, freshMem, found, err := fetchLatestSessionMember(followCtx, client, sess.ID, target.Name); err == nil && found {
				latestSession = freshSess
				latestMember = freshMem
				if !strings.EqualFold(strings.TrimSpace(freshMem.State), "working") {
					outcome = followOutcomeCompleted
					break loop
				}
			}
		}
	}

	// Stop stream, cancel key reader cleanly, and restore TTY raw mode BEFORE returning or running next RPCs.
	followCancel()
	stopKeyReader()
	restoreTerminal()

	switch outcome {
	case followOutcomeQuit:
		writeLine(fmt.Sprintf("\033[2m── 已退出 @%s 跟随视图（后台无头任务继续运行，未被中断）──\033[0m", target.Name))
		return followWorkingResult{
			Outcome: followOutcomeQuit,
			Session: latestSession,
			Member:  latestMember,
		}, nil

	case followOutcomeInterruptTakeover:
		writeLine(fmt.Sprintf("\033[33m⚡ 正在中断 @%s 当前无头轮次并拉取最新会话接管原生 %s CLI...\033[0m", target.Name, driverLabel))
		rpcCtx, cancelRPC := context.WithTimeout(ctx, 5*time.Second)
		err := client.Call(rpcCtx, "worker.state", daemon.WorkerStateParams{
			SessionID: sess.ID,
			Name:      target.Name,
			State:     "hibernated",
			Reason:    humanTakeoverReason,
		}, nil)
		cancelRPC()
		if err != nil {
			return followWorkingResult{}, fmt.Errorf("中断 @%s 无头轮次失败: %w", target.Name, err)
		}

		// Wait briefly for the cancelled headless turn to finalize ActiveTurnID and persist latest NativeSessionID.
		deadline := time.Now().Add(interruptTimeout)
		for {
			if freshSess, freshMem, found, ferr := fetchLatestSessionMember(ctx, client, sess.ID, target.Name); ferr == nil && found {
				latestSession = freshSess
				latestMember = freshMem
				if !strings.EqualFold(strings.TrimSpace(freshMem.State), "working") && strings.TrimSpace(freshMem.ActiveTurnID) == "" {
					break
				}
			}
			if time.Now().After(deadline) || ctx.Err() != nil {
				break
			}
			timer := time.NewTimer(interruptPoll)
			select {
			case <-ctx.Done():
				timer.Stop()
			case <-timer.C:
			}
		}

		writeLine(fmt.Sprintf("\033[32m✓ 已中断无头轮次，正在切入 @%s 原生 %s CLI（共驾自动唤醒将在终端就绪后恢复）...\033[0m", target.Name, driverLabel))
		return followWorkingResult{
			Outcome:            followOutcomeInterruptTakeover,
			Session:            latestSession,
			Member:             latestMember,
			NeedRestoreWaiting: true,
		}, nil

	case followOutcomeAttachNow:
		if freshSess, freshMem, found, err := fetchLatestSessionMember(ctx, client, sess.ID, target.Name); err == nil && found {
			latestSession = freshSess
			latestMember = freshMem
		}
		writeLine(fmt.Sprintf("\033[36m▶ 正在直接打开 @%s 原生 %s CLI（后台无头轮次继续运行）...\033[0m", target.Name, driverLabel))
		return followWorkingResult{
			Outcome: followOutcomeAttachNow,
			Session: latestSession,
			Member:  latestMember,
		}, nil

	default: // followOutcomeCompleted
		if freshSess, freshMem, found, err := fetchLatestSessionMember(ctx, client, sess.ID, target.Name); err == nil && found {
			latestSession = freshSess
			latestMember = freshMem
		}
		writeLine(fmt.Sprintf("\033[32m✓ @%s 后台无头轮次已结束（状态: %s），正在 0 秒无缝进入原生 %s CLI...\033[0m",
			target.Name, latestMember.State, driverLabel))
		return followWorkingResult{
			Outcome: followOutcomeCompleted,
			Session: latestSession,
			Member:  latestMember,
		}, nil
	}
}

func shouldRestoreHumanTakeoverState(mem store.Member) bool {
	return strings.EqualFold(strings.TrimSpace(mem.State), "hibernated") &&
		strings.TrimSpace(mem.StateReason) == humanTakeoverReason
}

// restoreWorkerWaitingAfterBridge waits until hived confirms the newly opened interactive terminal's
// worker.terminal_bridge is registered (LiveTerminals > baseLiveTerminals), then restores worker.state
// from hibernated(human_takeover) back to waiting so co-pilot wake resumes without spawning duplicate headless turns.
func restoreWorkerWaitingAfterBridge(
	ctx context.Context,
	client openFollowClient,
	sessionID string,
	memberName string,
	baseLiveTerminals int,
	timeout time.Duration,
	pollInterval time.Duration,
) bool {
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	if pollInterval <= 0 {
		pollInterval = 40 * time.Millisecond
	}
	start := time.Now()
	deadline := start.Add(timeout)

	for ctx.Err() == nil {
		_, mem, found, err := fetchLatestSessionMember(ctx, client, sessionID, memberName)
		if err == nil && found {
			if !shouldRestoreHumanTakeoverState(mem) {
				// User manually changed state (e.g., manual pause or already waiting); do not override.
				return false
			}
			bridgeReady := mem.LiveTerminals > baseLiveTerminals ||
				(mem.LiveTerminals > 0 && time.Since(start) >= 300*time.Millisecond)
			if bridgeReady {
				callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				werr := client.Call(callCtx, "worker.state", daemon.WorkerStateParams{
					SessionID: sessionID,
					Name:      memberName,
					State:     "waiting",
					Reason:    "",
				}, nil)
				cancel()
				return werr == nil
			}
		}
		if time.Now().After(deadline) {
			return false
		}
		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
	return false
}

func restoreWorkerWaitingIfHumanTakeover(ctx context.Context, client openFollowClient, sessionID, memberName string) bool {
	_, mem, found, err := fetchLatestSessionMember(ctx, client, sessionID, memberName)
	if err != nil || !found || !shouldRestoreHumanTakeoverState(mem) {
		return false
	}
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return client.Call(callCtx, "worker.state", daemon.WorkerStateParams{
		SessionID: sessionID,
		Name:      memberName,
		State:     "waiting",
		Reason:    "",
	}, nil) == nil
}

// withHumanTakeoverGuard executes run and guarantees that whenever a Ctrl+X interrupt takeover
// placed memberName into hibernated(human_takeover), any attach build failure, launch failure,
// or early terminal exit before bridge registration falls back to restoring `waiting`
// (strictly guarded by state_reason == "human_takeover" so manual pauses are never clobbered).
func withHumanTakeoverGuard(
	client openFollowClient,
	sessionID string,
	memberName string,
	needRestoreWaiting bool,
	run func() error,
) error {
	defer func() {
		if needRestoreWaiting {
			restoreWorkerWaitingIfHumanTakeover(context.Background(), client, sessionID, memberName)
		}
	}()
	return run()
}
