//go:build windows

package ptyhost

import (
	"context"
	"time"
)

func watchTerminalResize(ctx context.Context, onResize func()) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			onResize()
		}
	}
}
