package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wanyakun/hive/internal/config"
)

type terminalConn struct {
	id         string
	sessionID  string
	memberName string
	source     string
	pid        int
	wakeCh     chan TerminalWakeEvent
}

// TerminalBridge tracks live, connection-bound interactive PTY hosts per (session_id, member_name).
// Connections unregister automatically on socket EOF, eliminating stale static `attached` locks forever.
type TerminalBridge struct {
	mu      sync.RWMutex
	seq     atomic.Uint64
	clients map[string][]*terminalConn // key: sessionID + ":" + memberName
}

func newTerminalBridge() *TerminalBridge {
	return &TerminalBridge{
		clients: make(map[string][]*terminalConn),
	}
}

func bridgeKey(sessionID, memberName string) string {
	return strings.TrimSpace(sessionID) + ":" + strings.TrimPrefix(strings.TrimSpace(memberName), "@")
}

func (b *TerminalBridge) Register(sessionID, memberName, source string, pid int) (string, <-chan TerminalWakeEvent, func()) {
	cleanMember := strings.TrimPrefix(strings.TrimSpace(memberName), "@")
	key := bridgeKey(sessionID, cleanMember)
	id := fmt.Sprintf("tb_%d", b.seq.Add(1))
	tc := &terminalConn{
		id:         id,
		sessionID:  strings.TrimSpace(sessionID),
		memberName: cleanMember,
		source:     strings.TrimSpace(source),
		pid:        pid,
		wakeCh:     make(chan TerminalWakeEvent, 16),
	}

	b.mu.Lock()
	b.clients[key] = append(b.clients[key], tc)
	b.mu.Unlock()

	var once sync.Once
	unregister := func() {
		once.Do(func() {
			b.mu.Lock()
			list := b.clients[key]
			next := list[:0]
			for _, item := range list {
				if item.id != id {
					next = append(next, item)
				}
			}
			if len(next) == 0 {
				delete(b.clients, key)
			} else {
				b.clients[key] = next
			}
			close(tc.wakeCh)
			b.mu.Unlock()
		})
	}
	return id, tc.wakeCh, unregister
}

func (b *TerminalBridge) Count(sessionID, memberName string) int {
	if b == nil {
		return 0
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.clients[bridgeKey(sessionID, memberName)])
}

func (b *TerminalBridge) HasLiveTerminal(sessionID, memberName string) bool {
	return b.Count(sessionID, memberName) > 0
}

// DispatchWake delivers ev to the most recently attached live interactive terminal host for (sessionID, memberName).
// Returns true if queued into an active terminal host, false if no live terminal is connected (caller falls back to headless).
func (b *TerminalBridge) DispatchWake(ev TerminalWakeEvent) bool {
	if b == nil {
		return false
	}
	key := bridgeKey(ev.SessionID, ev.MemberName)
	b.mu.RLock()
	defer b.mu.RUnlock()

	list := b.clients[key]
	if len(list) == 0 {
		return false
	}
	// Deliver to the newest live terminal host (reverse order) to avoid duplicate injection.
	for i := len(list) - 1; i >= 0; i-- {
		tc := list[i]
		select {
		case tc.wakeCh <- ev:
			return true
		default:
			// Drop stale queued wake event and enqueue the latest one.
			select {
			case <-tc.wakeCh:
			default:
			}
			select {
			case tc.wakeCh <- ev:
				return true
			default:
			}
		}
	}
	return false
}

// RunTerminalWakeBridge maintains a resilient connection to hived `worker.terminal_bridge`
// (auto-reconnecting every 400ms across hived restarts) and invokes onWake for every dispatched task.
func RunTerminalWakeBridge(ctx context.Context, paths config.HomePaths, params TerminalBridgeParams, onWake func(TerminalWakeEvent)) {
	for ctx.Err() == nil {
		_ = runSingleTerminalBridge(ctx, paths, params, onWake)
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(400 * time.Millisecond):
		}
	}
}

func runSingleTerminalBridge(ctx context.Context, paths config.HomePaths, params TerminalBridgeParams, onWake func(TerminalWakeEvent)) error {
	conn, err := dialDaemon(ctx, paths)
	if err != nil {
		return err
	}
	defer conn.Close()

	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	defer close(done)

	rawParams, _ := json.Marshal(params)
	if err := json.NewEncoder(conn).Encode(RPCRequest{
		ID:     fmt.Sprintf("tb-%d", time.Now().UnixNano()),
		Method: "worker.terminal_bridge",
		Params: rawParams,
	}); err != nil {
		return err
	}

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 32*1024), 4*1024*1024)
	if !scanner.Scan() {
		return fmt.Errorf("terminal bridge ack failed: %v", scanner.Err())
	}
	var ack RPCResponse
	if err := json.Unmarshal(scanner.Bytes(), &ack); err != nil {
		return err
	}
	if !ack.OK {
		if ack.Error != nil {
			return fmt.Errorf("[%s] %s", ack.Error.Code, ack.Error.Message)
		}
		return fmt.Errorf("terminal bridge rejected")
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev TerminalWakeEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if onWake != nil {
			onWake(ev)
		}
	}
	return scanner.Err()
}
