//go:build !windows

package daemon

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/wanyakun/hive/internal/config"
)

var (
	daemonLockMu sync.Mutex
	daemonLocks  = map[string]*os.File{}
)

func acquireDaemonLock(paths config.HomePaths) error {
	lockPath := filepath.Join(paths.Root, "hived.lock")
	if err := os.MkdirAll(paths.Root, 0o755); err != nil {
		return fmt.Errorf("mkdir lock dir: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open hived.lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return fmt.Errorf("hived is already running (lock held on %s)", lockPath)
	}
	daemonLockMu.Lock()
	if prev, ok := daemonLocks[paths.SocketPath]; ok && prev != nil {
		_ = syscall.Flock(int(prev.Fd()), syscall.LOCK_UN)
		_ = prev.Close()
	}
	daemonLocks[paths.SocketPath] = f
	daemonLockMu.Unlock()
	return nil
}

func releaseDaemonLock(paths config.HomePaths) {
	daemonLockMu.Lock()
	f, ok := daemonLocks[paths.SocketPath]
	if ok {
		delete(daemonLocks, paths.SocketPath)
	}
	daemonLockMu.Unlock()
	if f != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
}

func listenDaemon(paths config.HomePaths) (net.Listener, string, error) {
	if err := os.MkdirAll(filepath.Dir(paths.SocketPath), 0o755); err != nil {
		return nil, "", fmt.Errorf("mkdir socket dir: %w", err)
	}
	if err := acquireDaemonLock(paths); err != nil {
		return nil, "", err
	}
	if _, err := os.Stat(paths.SocketPath); err == nil {
		if conn, dialErr := net.DialTimeout("unix", paths.SocketPath, 500*time.Millisecond); dialErr == nil {
			_ = conn.Close()
			releaseDaemonLock(paths)
			return nil, "", fmt.Errorf("hived is already running at %s", paths.SocketPath)
		}
		_ = os.Remove(paths.SocketPath)
	}
	ln, err := net.Listen("unix", paths.SocketPath)
	if err != nil {
		releaseDaemonLock(paths)
		return nil, "", fmt.Errorf("listen unix %s: %w", paths.SocketPath, err)
	}
	_ = os.Chmod(paths.SocketPath, 0o600)
	return ln, paths.SocketPath, nil
}

func cleanupDaemonEndpoint(paths config.HomePaths) {
	_ = os.Remove(paths.SocketPath)
	releaseDaemonLock(paths)
}

func dialDaemon(ctx context.Context, paths config.HomePaths) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", paths.SocketPath)
}

func dialDaemonQuick(paths config.HomePaths, timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("unix", paths.SocketPath, timeout)
}
