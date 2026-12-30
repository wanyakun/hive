package ptyhost

import (
	"bufio"
	"bytes"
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

func TestSharedViewportActiveOwnerAuthorityAndUnregisterRestore(t *testing.T) {
	home := t.TempDir()
	pid := uint32(os.Getpid())

	claimTrue := true
	winTrue := true
	winFalse := false

	// 1. Desktop (140x42) foreground claims ownership -> full 140x42
	s1 := SyncSharedViewportClientEx(home, "pty_vp_1", "desktop:1", pid, 140, 42, &claimTrue, &winTrue, false)
	if s1.EffCols != 140 || s1.EffRows != 42 || !s1.IsOwner || s1.OwnerClientID != "desktop:1" {
		t.Fatalf("expected desktop owner 140x42, got %+v", s1)
	}

	// 2. Background Terminal (103x28) attaches passively -> Desktop stays Owner at 140x42!
	s2 := SyncSharedViewportClientEx(home, "pty_vp_1", "terminal:2", pid, 103, 28, nil, &winFalse, false)
	if s2.EffCols != 140 || s2.EffRows != 42 || s2.IsOwner || s2.OwnerClientID != "desktop:1" || !s2.AnyDesktopWindowActive {
		t.Fatalf("passive terminal must not steal ownership from active desktop, got %+v", s2)
	}

	// 3. Desktop resizes wider (156x46) -> Desktop keeps 156x46 and stamps OwnerResizeMs
	s3 := SyncSharedViewportClientEx(home, "pty_vp_1", "desktop:1", pid, 156, 46, &claimTrue, &winTrue, false)
	if s3.EffCols != 156 || s3.EffRows != 46 || !s3.IsOwner || s3.OwnerResizeMs <= 0 {
		t.Fatalf("expected desktop resized 156x46 with OwnerResizeMs, got %+v", s3)
	}

	// 4. User switches to Terminal -> Terminal explicitly claims ownership -> full 103x28!
	s4 := SyncSharedViewportClientEx(home, "pty_vp_1", "terminal:2", pid, 103, 28, &claimTrue, &winTrue, false)
	if s4.EffCols != 103 || s4.EffRows != 28 || !s4.IsOwner || s4.OwnerClientID != "terminal:2" {
		t.Fatalf("expected terminal owner 103x28 after focus claim, got %+v", s4)
	}

	// 5. Stale dead PID client must be pruned automatically
	_ = SyncSharedViewportClientEx(home, "pty_vp_1", "terminal:dead", 999999, 40, 12, &claimTrue, &winTrue, false)
	s5 := InspectSharedViewportClient(home, "pty_vp_1", "desktop:1", 156, 46)
	if s5.EffCols != 103 || s5.EffRows != 28 || s5.OwnerClientID != "terminal:2" {
		t.Fatalf("dead PID should be pruned and preserve live owner 103x28, got %+v", s5)
	}

	// 6. Terminal becomes inactive -> Desktop immediately inherits 156x46!
	_ = SyncSharedViewportClientEx(home, "pty_vp_1", "terminal:2", pid, 103, 28, nil, &winFalse, true)
	s6 := InspectSharedViewportClient(home, "pty_vp_1", "desktop:1", 156, 46)
	if s6.EffCols != 156 || s6.EffRows != 46 || !s6.IsOwner {
		t.Fatalf("expected desktop 156x46 after terminal becomes inactive, got %+v", s6)
	}

	// 7. Desktop detaches & Terminal becomes active again -> Terminal gets full 103x28!
	UnregisterSharedViewportClient(home, "pty_vp_1", "desktop:1")
	s7 := SyncSharedViewportClientEx(home, "pty_vp_1", "terminal:2", pid, 103, 28, nil, &winTrue, false)
	if s7.EffCols != 103 || s7.EffRows != 28 || !s7.IsOwner {
		t.Fatalf("expected terminal 103x28 after desktop detaches, got %+v", s7)
	}
}

func TestPassiveTerminalZeroFlickerResizeMuteAndSpinnerReflow(t *testing.T) {
	home := t.TempDir()
	pid := uint32(os.Getpid())
	claimTrue := true
	winTrue := true
	winFalse := false

	// Desktop owns 140x40; Terminal is passive at 80x24.
	deskSnap := SyncSharedViewportClientEx(home, "pty_mute_1", "desktop:1", pid, 140, 40, &claimTrue, &winTrue, false)
	termSnap := SyncSharedViewportClientEx(home, "pty_mute_1", "terminal:2", pid, 80, 24, nil, &winFalse, false)
	if termSnap.IsOwner {
		t.Fatalf("expected terminal to be passive")
	}

	var out bytes.Buffer
	gate := newTerminalOutputGate(home, "pty_mute_1", "terminal:2", &out, termSnap, 80, 24)

	// 1. During Desktop's 450ms resize-mute window, SIGWINCH redraw bytes must emit ZERO bytes to Terminal stdout!
	nowResize := deskSnap.OwnerResizeMs + 50
	gate.HandleStdout([]byte("\x1b[2J\x1b[H桌面缩放重绘内容\r\n"+strings.Repeat("─", 140)+"\r\n"), nowResize)
	gate.FlushPassiveIfDirty(80, 24, nowResize+80)
	if out.Len() != 0 {
		t.Fatalf("expected 0 stdout bytes during Desktop resize mute window (zero flicker), got %d bytes: %q", out.Len(), out.String())
	}

	// 2. Outside the 450ms mute window, real new output (including 140-col divider & cursor-up spinner overwrite
	//    `\x1b[1A\r\x1b[K` + CJK wide chars) renders cleanly wrapped to 80 cols with ZERO duplicate spinner lines!
	nowLive := deskSnap.OwnerResizeMs + 600
	stream := "\x1b[2J\x1b[H" +
		strings.Repeat("─", 140) + "\r\n" +
		"中文长段落测试：第一阶段初始化与并发校验全部通过\r\n" +
		"⠋ 正在处理任务步骤 1..."
	gate.HandleStdout([]byte(stream), nowLive)
	// Overwrite spinner in-place using relative cursor-up / CR + EL (just like agy/Ink)
	gate.HandleStdout([]byte("\r\x1b[K⠙ 正在处理任务步骤 2..."), nowLive+30)
	gate.FlushPassiveIfDirty(80, 24, nowLive+90)

	rendered := out.String()
	if !strings.Contains(rendered, "\x1b[?2026h") || !strings.Contains(rendered, "\x1b[?2026l") {
		t.Fatalf("expected synchronized output wrapper in passive diff render, got %q", rendered)
	}
	if strings.Contains(rendered, "步骤 1") {
		t.Fatalf("overwritten spinner line '步骤 1' must not duplicate in passive VTE output: %q", rendered)
	}
	if !strings.Contains(rendered, "步骤 2") || !strings.Contains(rendered, "中文长段落测试") {
		t.Fatalf("expected live updated spinner and CJK content in passive render, got %q", rendered)
	}
	// Divider must shrink to single 80-col rule (not 140 dashes wrapped onto 2 lines).
	if strings.Contains(rendered, strings.Repeat("─", 81)) {
		t.Fatalf("expected 140-col horizontal divider adapted to 80 cols, got %q", rendered)
	}

	// 3. Flushing again with no new output emits ZERO bytes (idempotent row diff).
	out.Reset()
	gate.FlushPassiveIfDirty(80, 24, nowLive+200)
	if out.Len() != 0 {
		t.Fatalf("expected 0 bytes when no rows changed, got %d", out.Len())
	}
}

func TestClassifyTerminalStdinChunkFiltersFocusOutAndQueryReplies(t *testing.T) {
	// 1. Focus-Out (`\x1b[O`) when user clicks Hive.app MUST NOT count as human input!
	fwd, human, focusIn, focusOut, onlyReply := classifyTerminalStdinChunk([]byte("\x1b[O"), false)
	if human || focusIn || !focusOut || onlyReply || len(fwd) != 0 {
		t.Fatalf("focus-out misclassified: fwd=%q human=%v in=%v out=%v reply=%v", fwd, human, focusIn, focusOut, onlyReply)
	}

	// 2. Focus-In (`\x1b[I`) triggers focusIn and strips unless hosted app enabled ?1004h.
	fwd, human, focusIn, focusOut, _ = classifyTerminalStdinChunk([]byte("\x1b[I"), false)
	if human || !focusIn || focusOut || len(fwd) != 0 {
		t.Fatalf("focus-in misclassified (app !wants): fwd=%q human=%v in=%v out=%v", fwd, human, focusIn, focusOut)
	}
	fwd, _, focusIn, _, _ = classifyTerminalStdinChunk([]byte("\x1b[I"), true)
	if !focusIn || string(fwd) != "\x1b[I" {
		t.Fatalf("focus-in should forward when app enabled ?1004h, got %q", fwd)
	}

	// 3. Automatic DSR CPR & DA1 & OSC 11 color replies MUST NOT claim focus as human input.
	for _, sample := range []string{"\x1b[24;1R", "\x1b[?62;4c", "\x1b[>1;10;0c", "\x1b[?2004;1$y", "\x1b]11;rgb:1111/2222/3333\x1b\\"} {
		_, human, focusIn, focusOut, onlyReply = classifyTerminalStdinChunk([]byte(sample), false)
		if human || focusIn || focusOut || !onlyReply {
			t.Fatalf("auto reply %q misclassified: human=%v in=%v out=%v onlyReply=%v", sample, human, focusIn, focusOut, onlyReply)
		}
	}

	// 4. Real human typing counts as humanInput and forwards verbatim.
	fwd, human, focusIn, focusOut, onlyReply = classifyTerminalStdinChunk([]byte("hello\r"), false)
	if !human || focusIn || focusOut || onlyReply || string(fwd) != "hello\r" {
		t.Fatalf("human input misclassified: fwd=%q human=%v", fwd, human)
	}
}
