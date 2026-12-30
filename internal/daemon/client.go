package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/wanyakun/hive/internal/config"
	"github.com/wanyakun/hive/internal/sysproc"
)

// Client talks to hived over Unix Domain Socket.
type Client struct {
	paths config.HomePaths
}

func NewClient(paths config.HomePaths) *Client {
	return &Client{paths: paths}
}

// EnsureRunning verifies hived is reachable and spawns `hive daemon run` detached if not.
func (c *Client) EnsureRunning(ctx context.Context) error {
	if c.IsRunning() {
		return nil
	}
	if err := os.MkdirAll(c.paths.Root, 0o755); err != nil {
		return fmt.Errorf("mkdir HIVE_HOME: %w", err)
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate hive executable: %w", err)
	}
	logFile, err := os.OpenFile(filepath.Join(c.paths.Root, "hived.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("open hived.log: %w", err)
	}

	enrichedPath := sysproc.EnsureEnrichedProcessPath()
	cmd := exec.Command(exe, "daemon", "run")
	baseEnv := os.Environ()
	env := make([]string, 0, len(baseEnv)+2)
	for _, kv := range baseEnv {
		if len(kv) >= 5 && kv[:5] == "PATH=" {
			continue
		}
		env = append(env, kv)
	}
	if enrichedPath != "" {
		env = append(env, "PATH="+enrichedPath)
	}
	env = append(env, "HIVE_HOME="+c.paths.Root)
	cmd.Env = env
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	sysproc.SetDetachedDaemonAttr(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return fmt.Errorf("start hived: %w", err)
	}
	_ = logFile.Close()
	_ = cmd.Process.Release()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if c.IsRunning() {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for hived socket at %s", c.paths.SocketPath)
}

// IsRunning reports whether hived is listening on its local IPC endpoint.
func (c *Client) IsRunning() bool {
	conn, err := dialDaemonQuick(c.paths, 1500*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// Call sends a single request and decodes the response payload into out (if non-nil).
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}

	conn, err := dialDaemon(ctx, c.paths)
	if err != nil {
		return fmt.Errorf("dial hived %s: %w", c.paths.SocketPath, err)
	}
	defer conn.Close()

	// Unblock read if ctx is cancelled.
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.SetDeadline(time.Now())
		case <-done:
		}
	}()
	defer close(done)

	req := RPCRequest{
		ID:     fmt.Sprintf("%d", time.Now().UnixNano()),
		Method: method,
		Params: rawParams,
	}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return fmt.Errorf("write rpc request: %w", err)
	}

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return fmt.Errorf("read rpc response: %w", err)
		}
		return fmt.Errorf("hived closed connection unexpectedly")
	}

	var resp RPCResponse
	if err := json.Unmarshal(scanner.Bytes(), &resp); err != nil {
		return fmt.Errorf("decode rpc response: %w", err)
	}
	if !resp.OK {
		if resp.Error != nil {
			return fmt.Errorf("[%s] %s", resp.Error.Code, resp.Error.Message)
		}
		return fmt.Errorf("rpc %s failed", method)
	}
	if out != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("decode rpc result: %w", err)
		}
	}
	return nil
}

// Subscribe streams live StreamEvent frames for sessionID until ctx is cancelled,
// automatically reconnecting with 400ms backoff if hived restarts or the connection drops.
func (c *Client) Subscribe(ctx context.Context, sessionID string, onEvent func(StreamEvent)) error {
	attempt := 0
	for {
		if ctx.Err() != nil {
			return nil
		}
		_ = c.subscribeOnce(ctx, sessionID, attempt > 0, onEvent)
		if ctx.Err() != nil {
			return nil
		}
		attempt++
		timer := time.NewTimer(400 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func (c *Client) subscribeOnce(ctx context.Context, sessionID string, isReconnect bool, onEvent func(StreamEvent)) error {
	rawParams, _ := json.Marshal(SubscribeParams{SessionID: sessionID})
	conn, err := dialDaemon(ctx, c.paths)
	if err != nil {
		return fmt.Errorf("dial hived %s: %w", c.paths.SocketPath, err)
	}
	defer conn.Close()

	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.SetDeadline(time.Now())
		case <-done:
		}
	}()
	defer close(done)

	if err := json.NewEncoder(conn).Encode(RPCRequest{
		ID:     "sub",
		Method: "events.subscribe",
		Params: rawParams,
	}); err != nil {
		return err
	}

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return fmt.Errorf("subscribe ack failed: %w", err)
		}
		return io.EOF
	}
	var ack RPCResponse
	if err := json.Unmarshal(scanner.Bytes(), &ack); err != nil {
		return err
	}
	if !ack.OK {
		if ack.Error != nil {
			return fmt.Errorf("[%s] %s", ack.Error.Code, ack.Error.Message)
		}
		return fmt.Errorf("subscribe rejected")
	}

	if isReconnect && onEvent != nil {
		onEvent(StreamEvent{
			SessionID: sessionID,
			Kind:      "resync",
			TS:        time.Now().Unix(),
			Summary:   "reconnected",
		})
	}

	for scanner.Scan() {
		var ev StreamEvent
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			continue
		}
		if onEvent != nil {
			onEvent(ev)
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return io.EOF
}
