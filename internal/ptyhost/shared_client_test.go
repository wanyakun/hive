package ptyhost

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockPTY struct {
	ptyID      string
	logicalKey string
	childPID   uint32
	mu         sync.Mutex
	subs       []net.Conn
}

func startMockPtyHost(t *testing.T, hiveHome string, v1Only bool) func() {
	t.Helper()
	sock := SharedHostSocketPath(hiveHome)
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen mock unix sock: %v", err)
	}

	var (
		mu      sync.Mutex
		byID    = map[string]*mockPTY{}
		byKey   = map[string]*mockPTY{}
		nextSeq = 1
	)

	sendResp := func(c net.Conn, resp hostResponse, replay []byte) {
		raw, _ := json.Marshal(resp)
		_, _ = c.Write(append(raw, '\n'))
		if len(replay) > 0 {
			_, _ = c.Write(replay)
		}
	}

	pump := func(c net.Conn, br *bufio.Reader, entry *mockPTY) {
		defer func() {
			entry.mu.Lock()
			next := entry.subs[:0]
			for _, sub := range entry.subs {
				if sub != c {
					next = append(next, sub)
				}
			}
			entry.subs = next
			entry.mu.Unlock()
			_ = c.Close()
		}()
		for {
			tag, payload, err := readHostFrame(br)
			if err != nil {
				return
			}
			if tag == frameTagStdin {
				entry.mu.Lock()
				for _, sub := range entry.subs {
					_ = writeHostFrame(sub, frameTagStdout, payload)
				}
				entry.mu.Unlock()
			}
		}
	}

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				br := bufio.NewReader(conn)
				line, err := br.ReadString('\n')
				if err != nil {
					_ = conn.Close()
					return
				}
				var req hostRequest
				if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &req); err != nil {
					sendResp(conn, hostResponse{OK: false, Error: "invalid request"}, nil)
					_ = conn.Close()
					return
				}
				switch req.Op {
				case "ping":
					mu.Lock()
					cnt := len(byID)
					mu.Unlock()
					sendResp(conn, hostResponse{OK: true, Alive: true, Count: cnt}, nil)
					_ = conn.Close()
				case "list":
					if v1Only {
						sendResp(conn, hostResponse{OK: false, Error: "invalid request: unknown variant `list`"}, nil)
						_ = conn.Close()
						return
					}
					mu.Lock()
					entries := make([]SharedPtyRegistryEntry, 0, len(byID))
					for _, e := range byID {
						entries = append(entries, SharedPtyRegistryEntry{
							LogicalKey: e.logicalKey,
							PtyID:      e.ptyID,
							ChildPID:   e.childPID,
							UpdatedAt:  time.Now().Unix(),
						})
					}
					mu.Unlock()
					sendResp(conn, hostResponse{OK: true, Alive: true, Entries: entries}, nil)
					_ = conn.Close()
				case "spawn_or_attach":
					if v1Only {
						sendResp(conn, hostResponse{OK: false, Error: "invalid request: unknown variant `spawn_or_attach`"}, nil)
						_ = conn.Close()
						return
					}
					mu.Lock()
					entry, existed := byKey[req.LogicalKey]
					if !existed {
						pid := uint32(os.Getpid())
						id := "pty_v2_" + string(rune('0'+nextSeq))
						nextSeq++
						entry = &mockPTY{ptyID: id, logicalKey: req.LogicalKey, childPID: pid}
						byID[id] = entry
						byKey[req.LogicalKey] = entry
					}
					mu.Unlock()
					entry.mu.Lock()
					entry.subs = append(entry.subs, conn)
					entry.mu.Unlock()
					sendResp(conn, hostResponse{
						OK:               true,
						ProtocolVersion:  2,
						PtyID:            entry.ptyID,
						LogicalKey:       entry.logicalKey,
						ChildPID:         entry.childPID,
						Alive:            true,
						AttachedExisting: existed,
					}, nil)
					pump(conn, br, entry)
				case "spawn":
					mu.Lock()
					id := "pty_v1_" + string(rune('0'+nextSeq))
					nextSeq++
					entry := &mockPTY{ptyID: id, childPID: uint32(os.Getpid())}
					byID[id] = entry
					mu.Unlock()
					entry.mu.Lock()
					entry.subs = append(entry.subs, conn)
					entry.mu.Unlock()
					sendResp(conn, hostResponse{
						OK:       true,
						PtyID:    entry.ptyID,
						ChildPID: entry.childPID,
						Alive:    true,
					}, nil)
					pump(conn, br, entry)
				case "attach":
					mu.Lock()
					entry := byID[req.PtyID]
					mu.Unlock()
					if entry == nil {
						sendResp(conn, hostResponse{OK: false, Error: "not_found"}, nil)
						_ = conn.Close()
						return
					}
					entry.mu.Lock()
					entry.subs = append(entry.subs, conn)
					entry.mu.Unlock()
					sendResp(conn, hostResponse{
						OK:               true,
						PtyID:            entry.ptyID,
						ChildPID:         entry.childPID,
						Alive:            true,
						AttachedExisting: true,
					}, nil)
					pump(conn, br, entry)
				default:
					sendResp(conn, hostResponse{OK: false, Error: "invalid request: unknown variant"}, nil)
					_ = conn.Close()
				}
			}(c)
		}
	}()

	return func() {
		_ = ln.Close()
		_ = os.Remove(sock)
	}
}

func TestSharedClientV2AndV1RegistryFallback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		v1Only bool
	}{
		{name: "v2_native_spawn_or_attach", v1Only: false},
		{name: "v1_registry_fallback_attach", v1Only: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, err := os.MkdirTemp("/tmp", "hive-spty-*")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(home) })
			stop := startMockPtyHost(t, home, tc.v1Only)
			defer stop()

			opts := SpawnOrAttachOptions{
				HiveHome:   home,
				LogicalKey: AgentLogicalKey("sess_1", "coord"),
				SessionID:  "sess_1",
				MemberName: "coord",
				Driver:     "agy",
				Title:      "@coord",
				WorkDir:    home,
				Argv:       []string{"/bin/sh"},
				Cols:       100,
				Rows:       30,
			}

			c1, err := SpawnOrAttachShared(opts)
			if err != nil {
				t.Fatalf("client 1 spawn failed: %v", err)
			}
			defer c1.Close()
			if c1.AttachedExisting {
				t.Fatalf("expected client 1 to spawn fresh PTY")
			}

			c2, err := SpawnOrAttachShared(opts)
			if err != nil {
				t.Fatalf("client 2 attach failed: %v", err)
			}
			defer c2.Close()
			if !c2.AttachedExisting {
				t.Fatalf("expected client 2 to attach existing PTY")
			}
			if c2.PtyID != c1.PtyID {
				t.Fatalf("expected identical pty_id, got %s vs %s", c1.PtyID, c2.PtyID)
			}

			if err := c1.ClaimFocus(120, 36); err != nil {
				t.Fatalf("claim focus failed: %v", err)
			}
			if err := c1.WriteStdin([]byte("hello_both_clients")); err != nil {
				t.Fatalf("write stdin failed: %v", err)
			}

			tag1, out1, err := c1.ReadFrame()
			if err != nil || tag1 != frameTagStdout || string(out1) != "hello_both_clients" {
				t.Fatalf("client 1 broadcast mismatch: tag=%d out=%q err=%v", tag1, string(out1), err)
			}
			tag2, out2, err := c2.ReadFrame()
			if err != nil || tag2 != frameTagStdout || string(out2) != "hello_both_clients" {
				t.Fatalf("client 2 broadcast mismatch: tag=%d out=%q err=%v", tag2, string(out2), err)
			}

			listed := ListSharedPTYSessions(home)
			if len(listed) == 0 || listed[0].PtyID != c1.PtyID {
				t.Fatalf("expected listed shared PTY %s, got %+v", c1.PtyID, listed)
			}
		})
	}
}

func TestSharedViewportMinGeometryAndUnregisterRestore(t *testing.T) {
	home := t.TempDir()
	pid := uint32(os.Getpid())

	// Desktop scaled down (76x39) registers first
	ec, er := SyncSharedViewportClient(home, "pty_vp_1", "desktop:1", pid, 76, 39, nil, false)
	if ec != 76 || er != 39 {
		t.Fatalf("expected 76x39 for single desktop client, got %dx%d", ec, er)
	}

	// Active Terminal (129x59) joins -> Terminal dictates full 129 cols (never shrunk to 76!), rows clamp to 39
	claimTrue := true
	ec, er = SyncSharedViewportClient(home, "pty_vp_1", "terminal:2", pid, 129, 59, &claimTrue, false)
	if ec != 129 || er != 39 {
		t.Fatalf("expected terminal-authoritative 129x39 when terminal 129x59 joins desktop 76x39, got %dx%d", ec, er)
	}

	// Stale dead PID terminal (40x12) must be pruned automatically
	_, _ = SyncSharedViewportClient(home, "pty_vp_1", "terminal:dead", 999999, 40, 12, nil, false)
	ec, er = SyncSharedViewportClient(home, "pty_vp_1", "terminal:2", pid, 129, 59, nil, false)
	if ec != 129 || er != 39 {
		t.Fatalf("dead PID should be pruned and leave 129x39, got %dx%d", ec, er)
	}

	// Terminal becomes inactive (switched pane / detached tmux) -> Desktop immediately gets back 76x39
	ec, er = SyncSharedViewportClient(home, "pty_vp_1", "terminal:2", pid, 129, 59, nil, true)
	if ec != 76 || er != 39 {
		t.Fatalf("expected desktop native 76x39 when terminal is inactive, got %dx%d", ec, er)
	}

	// Terminal becomes active again and Desktop detaches -> Terminal gets full 129x59!
	UnregisterSharedViewportClient(home, "pty_vp_1", "desktop:1")
	ec, er = SyncSharedViewportClient(home, "pty_vp_1", "terminal:2", pid, 129, 59, nil, false)
	if ec != 129 || er != 59 {
		t.Fatalf("expected full 129x59 after desktop detaches, got %dx%d", ec, er)
	}
}
