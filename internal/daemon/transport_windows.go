//go:build windows

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/wanyakun/hive/internal/config"
)

type windowsEndpoint struct {
	Addr string `json:"addr"`
	PID  int    `json:"pid"`
}

func endpointFilePath(paths config.HomePaths) string {
	return filepath.Join(paths.Root, "hive.endpoint")
}

func readWindowsEndpoint(paths config.HomePaths) (windowsEndpoint, error) {
	raw, err := os.ReadFile(endpointFilePath(paths))
	if err != nil {
		return windowsEndpoint{}, err
	}
	var ep windowsEndpoint
	if err := json.Unmarshal(raw, &ep); err != nil {
		return windowsEndpoint{}, err
	}
	if ep.Addr == "" {
		return windowsEndpoint{}, fmt.Errorf("empty windows endpoint addr")
	}
	return ep, nil
}

func listenDaemon(paths config.HomePaths) (net.Listener, string, error) {
	if err := os.MkdirAll(paths.Root, 0o755); err != nil {
		return nil, "", fmt.Errorf("mkdir HIVE_HOME: %w", err)
	}
	if ep, err := readWindowsEndpoint(paths); err == nil {
		if conn, derr := net.DialTimeout("tcp", ep.Addr, 300*time.Millisecond); derr == nil {
			_ = conn.Close()
			return nil, "", fmt.Errorf("hived is already running at %s", ep.Addr)
		}
		_ = os.Remove(endpointFilePath(paths))
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", fmt.Errorf("listen loopback tcp: %w", err)
	}
	ep := windowsEndpoint{Addr: ln.Addr().String(), PID: os.Getpid()}
	raw, _ := json.Marshal(ep)
	if err := os.WriteFile(endpointFilePath(paths), raw, 0o600); err != nil {
		_ = ln.Close()
		return nil, "", err
	}
	return ln, ep.Addr, nil
}

func cleanupDaemonEndpoint(paths config.HomePaths) {
	_ = os.Remove(endpointFilePath(paths))
}

func dialDaemon(ctx context.Context, paths config.HomePaths) (net.Conn, error) {
	ep, err := readWindowsEndpoint(paths)
	if err != nil {
		return nil, err
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", ep.Addr)
}

func dialDaemonQuick(paths config.HomePaths, timeout time.Duration) (net.Conn, error) {
	ep, err := readWindowsEndpoint(paths)
	if err != nil {
		return nil, err
	}
	return net.DialTimeout("tcp", ep.Addr, timeout)
}
