package trigger

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/wanyakun/hive/internal/store"
)

const (
	defaultTickInterval   = time.Second
	defaultCommandTimeout = 30 * time.Second
	defaultMaxOutputBytes = 2048
)

// FireEvent carries context for a condition or cron trigger firing.
type FireEvent struct {
	Trigger store.Trigger
	Session *store.Session
	Now     time.Time
	RunNum  int
	Output  string
}

// ExpireEvent carries context for a trigger reaching its expiration deadline without satisfying its condition.
type ExpireEvent struct {
	Trigger    store.Trigger
	Session    *store.Session
	Now        time.Time
	LastOutput string
}

// CommandRunner executes a condition trigger probe command in workDir and returns its exit code and captured output.
type CommandRunner func(ctx context.Context, workDir, expr string) (exitCode int, output string, err error)

// Callbacks decouples the trigger engine from daemon board/scheduler delivery.
type Callbacks struct {
	OnFired   func(ctx context.Context, ev FireEvent) error
	OnExpired func(ctx context.Context, ev ExpireEvent) error
}

// Options configures the lightweight trigger engine.
type Options struct {
	TickInterval   time.Duration
	CommandTimeout time.Duration
	MaxOutputBytes int
	Runner         CommandRunner
	Now            func() time.Time
}

// Engine periodically evaluates due condition and cron triggers persisted in store.Store.
type Engine struct {
	store *store.Store
	cb    Callbacks
	opts  Options

	mu       sync.Mutex
	inFlight map[string]bool
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	running  bool
}

// NewEngine constructs a trigger evaluation engine with cross-platform defaults.
func NewEngine(st *store.Store, cb Callbacks, opts Options) *Engine {
	if opts.TickInterval <= 0 {
		opts.TickInterval = defaultTickInterval
	}
	if opts.CommandTimeout <= 0 {
		opts.CommandTimeout = defaultCommandTimeout
	}
	if opts.MaxOutputBytes <= 0 {
		opts.MaxOutputBytes = defaultMaxOutputBytes
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	e := &Engine{
		store:    st,
		cb:       cb,
		opts:     opts,
		inFlight: make(map[string]bool),
	}
	if e.opts.Runner == nil {
		e.opts.Runner = func(ctx context.Context, workDir, expr string) (int, string, error) {
			return runCrossPlatformShellCommand(ctx, workDir, expr, e.opts.MaxOutputBytes)
		}
	}
	return e
}

// Start launches the background ticker loop. Calling Start on an already-running engine is a no-op.
func (e *Engine) Start(ctx context.Context) {
	e.mu.Lock()
	if e.running {
		e.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	e.cancel = cancel
	e.running = true
	interval := e.opts.TickInterval
	e.wg.Add(1)
	e.mu.Unlock()

	go func() {
		defer e.wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				_ = e.Tick(runCtx, e.opts.Now())
			}
		}
	}()
}

// Stop cancels the background ticker loop and waits for any active tick to finish.
func (e *Engine) Stop() {
	e.mu.Lock()
	cancel := e.cancel
	e.cancel = nil
	e.running = false
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	e.wg.Wait()
}

// Tick evaluates all due triggers at instant `now` deterministically.
// Safe to invoke directly from unit tests without starting the background goroutine.
func (e *Engine) Tick(ctx context.Context, now time.Time) error {
	if e.store == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	due, err := e.store.ListDueTriggers(ctx, now.Unix())
	if err != nil {
		return err
	}
	var firstErr error
	for _, trg := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !e.markInFlight(trg.ID) {
			continue
		}
		evalErr := e.evaluateOne(ctx, trg, now)
		e.unmarkInFlight(trg.ID)
		if evalErr != nil && firstErr == nil {
			firstErr = evalErr
		}
	}
	return firstErr
}

func (e *Engine) markInFlight(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.inFlight[id] {
		return false
	}
	e.inFlight[id] = true
	return true
}

func (e *Engine) unmarkInFlight(id string) {
	e.mu.Lock()
	delete(e.inFlight, id)
	e.mu.Unlock()
}

func (e *Engine) evaluateOne(ctx context.Context, trg store.Trigger, now time.Time) error {
	sess, err := e.store.GetSession(ctx, trg.SessionID)
	if err != nil {
		if errors.Is(err, store.ErrSessionNotFound) {
			return nil
		}
		return err
	}
	if sess.Status != "active" {
		return nil
	}

	switch strings.ToLower(strings.TrimSpace(trg.Kind)) {
	case "condition":
		return e.evaluateCondition(ctx, sess, trg, now)
	case "cron":
		return e.evaluateCron(ctx, sess, trg, now)
	default:
		return nil
	}
}

func (e *Engine) evaluateCondition(ctx context.Context, sess *store.Session, trg store.Trigger, now time.Time) error {
	nowUnix := now.Unix()
	cmdCtx, cancel := context.WithTimeout(ctx, e.opts.CommandTimeout)
	defer cancel()

	exitCode, output, runErr := e.opts.Runner(cmdCtx, sess.RepoRoot, trg.Expr)
	lastResult := formatProbeResult(exitCode, output, runErr)

	if exitCode == 0 && runErr == nil {
		nextRun := trg.RunCount + 1
		nextStatus := "fired"
		var nextCheckAt int64
		if trg.MaxRuns == 0 || nextRun < trg.MaxRuns {
			if trg.ExpiresAt > 0 && nowUnix >= trg.ExpiresAt {
				nextStatus = "expired"
				nextCheckAt = 0
			} else {
				interval := trg.IntervalSecs
				if interval < 1 {
					interval = 1
				}
				nextCheck := nowUnix + int64(interval)
				if trg.ExpiresAt > 0 && nextCheck > trg.ExpiresAt {
					nextCheck = trg.ExpiresAt
				}
				nextStatus = "active"
				nextCheckAt = nextCheck
			}
		}
		updated, err := e.store.UpdateTriggerState(ctx, trg.ID, nextStatus, nextRun, nowUnix, nextCheckAt, lastResult)
		if err != nil {
			return err
		}
		if updated.Status == "cancelled" || updated.RunCount != nextRun {
			return nil
		}
		if e.cb.OnFired != nil {
			return e.cb.OnFired(ctx, FireEvent{
				Trigger: *updated,
				Session: sess,
				Now:     now,
				RunNum:  nextRun,
				Output:  strings.TrimSpace(output),
			})
		}
		return nil
	}

	if trg.ExpiresAt > 0 && nowUnix >= trg.ExpiresAt {
		updated, err := e.store.UpdateTriggerState(ctx, trg.ID, "expired", trg.RunCount, nowUnix, 0, lastResult)
		if err != nil {
			return err
		}
		if updated.Status != "expired" {
			return nil
		}
		if e.cb.OnExpired != nil {
			return e.cb.OnExpired(ctx, ExpireEvent{
				Trigger:    *updated,
				Session:    sess,
				Now:        now,
				LastOutput: lastResult,
			})
		}
		return nil
	}

	interval := trg.IntervalSecs
	if interval < 1 {
		interval = 1
	}
	nextCheck := nowUnix + int64(interval)
	if trg.ExpiresAt > 0 && nextCheck > trg.ExpiresAt {
		nextCheck = trg.ExpiresAt
	}
	_, err := e.store.UpdateTriggerState(ctx, trg.ID, "active", trg.RunCount, nowUnix, nextCheck, lastResult)
	return err
}

func (e *Engine) evaluateCron(ctx context.Context, sess *store.Session, trg store.Trigger, now time.Time) error {
	nowUnix := now.Unix()

	if trg.ExpiresAt > 0 && nowUnix >= trg.ExpiresAt {
		updated, err := e.store.UpdateTriggerState(ctx, trg.ID, "expired", trg.RunCount, nowUnix, 0, "cron expired")
		if err != nil {
			return err
		}
		if updated.Status != "expired" {
			return nil
		}
		if e.cb.OnExpired != nil {
			return e.cb.OnExpired(ctx, ExpireEvent{
				Trigger:    *updated,
				Session:    sess,
				Now:        now,
				LastOutput: "cron expired",
			})
		}
		return nil
	}

	nextRun := trg.RunCount + 1
	nextStatus := "active"
	var nextCheckAt int64
	lastResult := fmt.Sprintf("cron run #%d at %s", nextRun, now.UTC().Format(time.RFC3339))

	if trg.MaxRuns > 0 && nextRun >= trg.MaxRuns {
		nextStatus = "fired"
		nextCheckAt = 0
	} else {
		nextTime, cronErr := NextCronTime(trg.Expr, now)
		if cronErr != nil {
			nextStatus = "expired"
			nextCheckAt = 0
			lastResult = fmt.Sprintf("cron parse error: %v", cronErr)
		} else {
			nextUnix := nextTime.Unix()
			if nextUnix <= nowUnix {
				nextUnix = nowUnix + 1
			}
			nextCheckAt = nextUnix
		}
	}

	updated, err := e.store.UpdateTriggerState(ctx, trg.ID, nextStatus, nextRun, nowUnix, nextCheckAt, lastResult)
	if err != nil {
		return err
	}
	if updated.Status == "cancelled" || updated.RunCount != nextRun {
		return nil
	}
	if e.cb.OnFired != nil {
		return e.cb.OnFired(ctx, FireEvent{
			Trigger: *updated,
			Session: sess,
			Now:     now,
			RunNum:  nextRun,
		})
	}
	return nil
}

func runCrossPlatformShellCommand(ctx context.Context, workDir, expr string, maxBytes int) (int, string, error) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/C", expr)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", expr)
	}
	if strings.TrimSpace(workDir) != "" {
		cmd.Dir = workDir
	}

	buf := &limitedBuffer{limit: maxBytes}
	cmd.Stdout = buf
	cmd.Stderr = buf

	err := cmd.Run()
	output := buf.String()
	if err == nil {
		return 0, output, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), output, nil
	}
	return -1, output, err
}

func formatProbeResult(exitCode int, output string, err error) string {
	trimmed := strings.TrimSpace(output)
	if err != nil {
		if trimmed != "" {
			return fmt.Sprintf("error=%v | %s", err, trimmed)
		}
		return fmt.Sprintf("error=%v", err)
	}
	if trimmed == "" {
		return fmt.Sprintf("exit=%d", exitCode)
	}
	return fmt.Sprintf("exit=%d | %s", exitCode, trimmed)
}

type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit <= 0 {
		return len(p), nil
	}
	rem := b.limit - b.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			b.buf.Write(p)
		} else {
			b.buf.Write(p[:rem])
			b.truncated = true
		}
	} else {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.buf.String()
	if b.truncated {
		return s + "...[truncated]"
	}
	return s
}
