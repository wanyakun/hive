package ptyhost

import (
	"context"
	"io"
	"os"
	"sync"

	"github.com/charmbracelet/x/term"
)

// IsInteractiveTerminal reports whether stdin is attached to a real terminal.
func IsInteractiveTerminal() bool {
	return term.IsTerminal(os.Stdin.Fd())
}

// RunTransparentInteractive hosts an interactive CLI inside a transparent local PTY proxy so the user
// gets 100% native terminal fidelity while background co-pilot wake prompts can still be safely injected.
func RunTransparentInteractive(ctx context.Context, opts SpawnOptions, onReady func(*Session)) error {
	inFd := os.Stdin.Fd()
	outFd := os.Stdout.Fd()

	cols, rows := opts.Cols, opts.Rows
	if w, h, err := term.GetSize(outFd); err == nil && w > 0 && h > 0 {
		cols, rows = w, h
	}
	if cols <= 0 {
		cols = 110
	}
	if rows <= 0 {
		rows = 32
	}
	opts.Cols = cols
	opts.Rows = rows

	oldState, rawErr := term.MakeRaw(inFd)
	if rawErr == nil {
		defer func() { _ = term.Restore(inFd, oldState) }()
	}

	var (
		exitMu  sync.Mutex
		exitErr error
	)
	origOnExit := opts.OnExit
	opts.OnExit = func(sid, member string, err error) {
		exitMu.Lock()
		exitErr = err
		exitMu.Unlock()
		if origOnExit != nil {
			origOnExit(sid, member, err)
		}
	}

	mgr := NewManager()
	defer mgr.CloseAll()

	sess, _, err := mgr.OpenOrGet(opts)
	if err != nil {
		return err
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Stream PTY output transparently to stdout.
	replay, outCh, unsub := sess.Subscribe()
	defer unsub()

	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		if len(replay) > 0 {
			_, _ = os.Stdout.Write(replay)
		}
		for chunk := range outCh {
			_, _ = os.Stdout.Write(chunk)
		}
	}()

	// Stream human stdin transparently to PTY while recording last-keystroke timestamp.
	go func() {
		buf := make([]byte, 4096)
		for {
			n, rerr := os.Stdin.Read(buf)
			if n > 0 {
				if werr := sess.WriteUserInput(buf[:n]); werr != nil {
					return
				}
			}
			if rerr != nil {
				if rerr != io.EOF {
					return
				}
				return
			}
		}
	}()

	// Sync terminal resize events transparently to the child PTY.
	var lastCols, lastRows = cols, rows
	go watchTerminalResize(runCtx, func() {
		if w, h, serr := term.GetSize(outFd); serr == nil && w > 0 && h > 0 {
			if w != lastCols || h != lastRows {
				lastCols, lastRows = w, h
				_ = sess.Resize(w, h)
			}
		}
	})

	if onReady != nil {
		onReady(sess)
	}

	select {
	case <-sess.Done():
	case <-ctx.Done():
		mgr.CloseAll()
		<-sess.Done()
	}
	cancel()
	unsub()
	<-outDone

	exitMu.Lock()
	defer exitMu.Unlock()
	return exitErr
}
