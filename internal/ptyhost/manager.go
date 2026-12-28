package ptyhost

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Info summarizes a live persistent PTY hosted inside hived / desktop gateway.
type Info struct {
	Key        string `json:"key"`
	SessionID  string `json:"session_id"`
	MemberName string `json:"member_name"`
	PID        int    `json:"pid"`
	Cols       int    `json:"cols"`
	Rows       int    `json:"rows"`
	Alive      bool   `json:"alive"`
	StartedAt  int64  `json:"started_at"`
}

// SpawnOptions configures spawning a persistent native CLI PTY session.
type SpawnOptions struct {
	SessionID  string
	MemberName string
	Argv       []string
	WorkDir    string
	ExtraEnv   map[string]string
	Cols       int
	Rows       int
	OnExit     func(sessionID, memberName string, exitErr error)
}

// Session represents one persistent PTY backed by a 64KB ReplayBuffer and live fan-out subscribers.
type Session struct {
	key        string
	sessionID  string
	memberName string
	startedAt  int64

	pty    *nativePTY
	replay *RingBuffer
	doneCh chan struct{}

	lastUserInput atomic.Int64 // UnixNano of most recent human keystroke
	injectMu      sync.Mutex

	mu     sync.Mutex
	cols   int
	rows   int
	alive  bool
	subs   map[chan []byte]struct{}
	closed bool
}

func (s *Session) Info() Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Info{
		Key:        s.key,
		SessionID:  s.sessionID,
		MemberName: s.memberName,
		PID:        s.pty.PID(),
		Cols:       s.cols,
		Rows:       s.rows,
		Alive:      s.alive,
		StartedAt:  s.startedAt,
	}
}

// Subscribe returns the 64KB ring-buffer replay snapshot + a live output channel + unsubscribe func.
func (s *Session) Subscribe() ([]byte, <-chan []byte, func()) {
	ch := make(chan []byte, 128)
	s.mu.Lock()
	replay := s.replay.Snapshot()
	if !s.closed {
		s.subs[ch] = struct{}{}
	} else {
		close(ch)
	}
	s.mu.Unlock()

	unsub := func() {
		s.mu.Lock()
		if _, ok := s.subs[ch]; ok {
			delete(s.subs, ch)
			close(ch)
		}
		s.mu.Unlock()
	}
	return replay, ch, unsub
}

func (s *Session) Write(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	_, err := s.pty.Write(data)
	return err
}

// WriteUserInput writes human keystrokes to the PTY and records the timestamp for typing-guard protection.
func (s *Session) WriteUserInput(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	s.lastUserInput.Store(time.Now().UnixNano())
	return s.Write(data)
}

// LastUserInputAt returns the timestamp of the last recorded human keyboard input (zero if none).
func (s *Session) LastUserInputAt() time.Time {
	ns := s.lastUserInput.Load()
	if ns <= 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

// Done returns a channel that closes when the underlying PTY process exits.
func (s *Session) Done() <-chan struct{} {
	return s.doneCh
}

// InjectWakePrompt waits until the user has not typed for typingGuard, then injects a single-line prompt
// using a two-phase write (text -> 120ms pause -> CR) so modern TUIs (agy / codex) submit instead of pasting.
func (s *Session) InjectWakePrompt(ctx context.Context, prompt string, typingGuard time.Duration) error {
	clean := strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(prompt))
	if clean == "" {
		return nil
	}

	if typingGuard > 0 {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			if !s.Info().Alive {
				return fmt.Errorf("pty session already exited")
			}
			last := s.LastUserInputAt()
			if last.IsZero() || time.Since(last) >= typingGuard {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-s.doneCh:
				return fmt.Errorf("pty session exited while waiting for typing guard")
			case <-ticker.C:
			}
		}
	}

	s.injectMu.Lock()
	defer s.injectMu.Unlock()

	if !s.Info().Alive {
		return fmt.Errorf("pty session already exited")
	}
	if err := s.Write([]byte(clean)); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.doneCh:
		return fmt.Errorf("pty session exited before submit")
	case <-time.After(120 * time.Millisecond):
	}
	return s.Write([]byte("\r"))
}

func (s *Session) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return nil
	}
	s.mu.Lock()
	s.cols = cols
	s.rows = rows
	s.mu.Unlock()
	return s.pty.Resize(cols, rows)
}

func (s *Session) broadcast(chunk []byte) {
	cp := make([]byte, len(chunk))
	copy(cp, chunk)
	s.replay.Write(cp)

	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.subs {
		select {
		case ch <- cp:
		default:
			// Drop oldest frame if a slow viewer stalls so PTY I/O never blocks.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- cp:
			default:
			}
		}
	}
}

func (s *Session) finish() {
	s.mu.Lock()
	alreadyClosed := s.closed
	s.alive = false
	s.closed = true
	for ch := range s.subs {
		delete(s.subs, ch)
		close(ch)
	}
	s.mu.Unlock()
	if !alreadyClosed && s.doneCh != nil {
		close(s.doneCh)
	}
}

// Manager hosts all persistent PTY sessions across Hive Sessions (replaces external terminal-host sidecar).
type Manager struct {
	mu       sync.RWMutex
	sessions map[string]*Session
}

func NewManager() *Manager {
	return &Manager{
		sessions: make(map[string]*Session),
	}
}

func makeKey(sessionID, memberName string) string {
	return strings.TrimSpace(sessionID) + ":" + strings.TrimPrefix(strings.TrimSpace(memberName), "@")
}

// OpenOrGet returns an existing live PTY for (sessionID, memberName) or spawns a new one.
func (m *Manager) OpenOrGet(opts SpawnOptions) (*Session, bool, error) {
	key := makeKey(opts.SessionID, opts.MemberName)
	m.mu.Lock()
	if existing, ok := m.sessions[key]; ok {
		if existing.Info().Alive {
			m.mu.Unlock()
			return existing, false, nil
		}
		delete(m.sessions, key)
	}
	m.mu.Unlock()

	cols := opts.Cols
	rows := opts.Rows
	if cols <= 0 {
		cols = 100
	}
	if rows <= 0 {
		rows = 30
	}
	env := mergePTYEnv(os.Environ(), opts.ExtraEnv)
	npty, err := startNativePTY(opts.Argv, opts.WorkDir, env, cols, rows)
	if err != nil {
		return nil, false, err
	}

	sess := &Session{
		key:        key,
		sessionID:  opts.SessionID,
		memberName: opts.MemberName,
		startedAt:  time.Now().Unix(),
		pty:        npty,
		replay:     NewRingBuffer(DefaultReplayBytes),
		doneCh:     make(chan struct{}),
		cols:       cols,
		rows:       rows,
		alive:      true,
		subs:       make(map[chan []byte]struct{}),
	}

	m.mu.Lock()
	m.sessions[key] = sess
	m.mu.Unlock()

	go m.pumpSession(sess, opts.OnExit)
	return sess, true, nil
}

func (m *Manager) pumpSession(sess *Session, onExit func(string, string, error)) {
	buf := make([]byte, 8192)
	for {
		n, err := sess.pty.Read(buf)
		if n > 0 {
			sess.broadcast(buf[:n])
		}
		if err != nil {
			break
		}
	}
	waitErr := sess.pty.Wait()
	sess.finish()

	m.mu.Lock()
	if cur, ok := m.sessions[sess.key]; ok && cur == sess {
		delete(m.sessions, sess.key)
	}
	m.mu.Unlock()

	if onExit != nil {
		onExit(sess.sessionID, sess.memberName, waitErr)
	}
}

func (m *Manager) Get(sessionID, memberName string) (*Session, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[makeKey(sessionID, memberName)]
	if !ok || !s.Info().Alive {
		return nil, false
	}
	return s, true
}

func (m *Manager) List(sessionID string) []Info {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Info
	for _, s := range m.sessions {
		info := s.Info()
		if !info.Alive {
			continue
		}
		if sessionID != "" && info.SessionID != sessionID {
			continue
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func (m *Manager) Close(sessionID, memberName string) bool {
	key := makeKey(sessionID, memberName)
	m.mu.Lock()
	s, ok := m.sessions[key]
	if ok {
		delete(m.sessions, key)
	}
	m.mu.Unlock()
	if !ok {
		return false
	}
	_ = s.pty.Close()
	return true
}

func (m *Manager) CloseAll() {
	m.mu.Lock()
	all := make([]*Session, 0, len(m.sessions))
	for k, s := range m.sessions {
		all = append(all, s)
		delete(m.sessions, k)
	}
	m.mu.Unlock()
	for _, s := range all {
		_ = s.pty.Close()
	}
}

func mergePTYEnv(base []string, extra map[string]string) []string {
	merged := map[string]string{
		"TERM":      "xterm-256color",
		"COLORTERM": "truecolor",
	}
	for _, kv := range base {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			merged[kv[:idx]] = kv[idx+1:]
		}
	}
	merged["TERM"] = "xterm-256color"
	merged["COLORTERM"] = "truecolor"
	for k, v := range extra {
		if strings.TrimSpace(k) != "" {
			merged[k] = v
		}
	}
	out := make([]string, 0, len(merged))
	for k, v := range merged {
		out = append(out, fmt.Sprintf("%s=%s", k, v))
	}
	return out
}
