package ptyhost

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRingBufferWrapAroundOrder(t *testing.T) {
	rb := NewRingBuffer(8)
	rb.Write([]byte("abcd"))
	if got := string(rb.Snapshot()); got != "abcd" {
		t.Fatalf("expected abcd, got %q", got)
	}
	rb.Write([]byte("efghij"))
	if got := string(rb.Snapshot()); got != "cdefghij" {
		t.Fatalf("expected wrapped cdefghij, got %q", got)
	}
	rb.Write([]byte("0123456789"))
	if got := string(rb.Snapshot()); got != "23456789" {
		t.Fatalf("expected truncated 23456789, got %q", got)
	}
}

func TestManagerLivePTYWriteResizeAndReconnectReplay(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell PTY test runs on Unix")
	}
	mgr := NewManager()
	defer mgr.CloseAll()

	sess, created, err := mgr.OpenOrGet(SpawnOptions{
		SessionID:  "hs_pty_1",
		MemberName: "demo",
		Argv:       []string{"/bin/sh"},
		WorkDir:    t.TempDir(),
		Cols:       90,
		Rows:       28,
	})
	if err != nil {
		t.Fatalf("OpenOrGet failed: %v", err)
	}
	if !created {
		t.Fatal("expected created=true")
	}

	if err := sess.Resize(112, 34); err != nil {
		t.Fatalf("Resize failed: %v", err)
	}
	if info := sess.Info(); info.Cols != 112 || info.Rows != 34 || !info.Alive {
		t.Fatalf("unexpected PTY info after resize: %+v", info)
	}

	_, ch1, unsub1 := sess.Subscribe()
	if err := sess.Write([]byte("echo HIVE_PTY_MARKER_OK\n")); err != nil {
		t.Fatalf("Write failed: %v", err)
	}

	var acc strings.Builder
	deadline := time.After(3 * time.Second)
	for !strings.Contains(acc.String(), "HIVE_PTY_MARKER_OK") {
		select {
		case chunk, ok := <-ch1:
			if !ok {
				t.Fatalf("stream closed before marker arrived, acc=%q", acc.String())
			}
			acc.Write(chunk)
		case <-deadline:
			t.Fatalf("timed out waiting for PTY echo, acc=%q", acc.String())
		}
	}
	unsub1()

	// Simulate reconnect: new subscriber immediately receives replay buffer containing HIVE_PTY_MARKER_OK!
	replay, _, unsub2 := sess.Subscribe()
	defer unsub2()
	if !strings.Contains(string(replay), "HIVE_PTY_MARKER_OK") {
		t.Fatalf("expected reconnect replay buffer to contain marker, got %q", string(replay))
	}

	if list := mgr.List("hs_pty_1"); len(list) != 1 || list[0].MemberName != "demo" {
		t.Fatalf("unexpected mgr.List: %+v", list)
	}
	if !mgr.Close("hs_pty_1", "demo") {
		t.Fatal("expected mgr.Close to return true")
	}
}
