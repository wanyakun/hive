//go:build !windows

package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wanyakun/hive/internal/driver"
	"github.com/wanyakun/hive/internal/store"
	"github.com/wanyakun/hive/internal/sysproc"
)

func TestParseProcessTreeRSSKBAndInspectHostProbes(t *testing.T) {
	psSample := strings.Join([]string{
		"  100     1   100   4096",
		"  200   100   200  10240", // rootPID (pgid=200)
		"  201   200   200  20480", // direct child in pgid=200
		"  202   201   200  30720", // grandchild in pgid=200
		"  203   202   999  40960", // detached grandchild (different pgid, linked by ppid)
		"  300     1   300 999999", // unrelated process (must NOT be counted)
	}, "\n")

	gotKB := sysproc.ParseProcessTreeRSSKB(psSample, 200)
	wantKB := int64(10240 + 20480 + 30720 + 40960)
	if gotKB != wantKB {
		t.Fatalf("ParseProcessTreeRSSKB(200) = %d KiB, want %d KiB", gotKB, wantKB)
	}

	freeGB := sysproc.InspectFreeDiskGB(os.TempDir())
	if freeGB <= 0 {
		t.Fatalf("expected InspectFreeDiskGB(os.TempDir()) > 0, got %v", freeGB)
	}
	swapMB := sysproc.InspectSystemSwapMB()
	if swapMB < 0 {
		t.Fatalf("expected InspectSystemSwapMB() >= 0, got %d", swapMB)
	}
}

// TestOOMCircuitBreakerKillsParentAndSetsidGrandchildTree launches a real multi-level process tree
// via CodexDriver (with Setpgid: true) where a grandchild calls os.setsid() (detaching into its
// OWN process group!) and spawns a great-grandchild, both ignoring SIGTERM. It verifies Airbag #1
// (per-turn footprint limit) kills ALL levels cleanly (zero orphan leaks), persists
// failed(oom_circuit_breaker) without being clobbered by FinishTurn, marks write lease stale_alert,
// and posts a SYSTEM_ALERT recommending streaming chunked reads.
func TestOOMCircuitBreakerKillsParentAndSetsidGrandchildTree(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)

	repo := initGitRepoForDaemon(t)
	oomTOML := `version = 1
[limits]
max_turn_footprint_mb = 1
max_total_turns_footprint_mb = 0
max_system_swap_mb = 0
min_free_disk_gb = 0

[[roster_template]]
name = "gpt"
role = "worker"
driver = "codex"
workspace = "inherit"
`
	if err := os.WriteFile(filepath.Join(repo, ".hive.toml"), []byte(oomTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	pidDir := t.TempDir()
	parentPIDFile := filepath.Join(pidDir, "parent.pid")
	grandPIDFile := filepath.Join(pidDir, "grandchild.pid")
	greatGrandPIDFile := filepath.Join(pidDir, "greatgrand.pid")
	driverScript := filepath.Join(pidDir, "fake-codex-oom.sh")

	var grandCmd string
	if pyPath, err := exec.LookPath("python3"); err == nil {
		// Grandchild calls os.setsid() -> independent PGID != parentPID, ignores SIGTERM,
		// allocates ~12 MiB physical memory, and spawns a great-grandchild also ignoring SIGTERM!
		grandCmd = fmt.Sprintf(
			`%q -c '
import os, signal, subprocess, sys, time
os.setsid()
signal.signal(signal.SIGTERM, signal.SIG_IGN)
open(%q, "w").write(str(os.getpid()))
child = subprocess.Popen([sys.executable, "-c",
    "import os, signal, time; signal.signal(signal.SIGTERM, signal.SIG_IGN); open(" + repr(%q) + ", \"w\").write(str(os.getpid())); time.sleep(30)"
])
buf = bytearray(12 * 1024 * 1024)
buf[::4096] = b"\x01" * (len(buf) // 4096)
time.sleep(30)
child.wait()
' &`,
			pyPath, grandPIDFile, greatGrandPIDFile,
		)
	} else {
		grandCmd = fmt.Sprintf(
			`(trap '' TERM; echo $$ > %q; (trap '' TERM; echo $$ > %q; sleep 30) & sleep 30) &`,
			grandPIDFile, greatGrandPIDFile,
		)
	}

	scriptBody := fmt.Sprintf(`#!/bin/sh
trap '' TERM
echo $$ > %q
%s
GRAND=$!
wait "$GRAND"
`, parentPIDFile, grandCmd)
	if err := os.WriteFile(driverScript, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}

	codexDrv := driver.NewCodexDriver()
	codexDrv.BinPath = driverScript
	srv.SetDrivers(map[string]driver.Driver{
		"codex": codexDrv,
		"agy":   driver.NewAgyDriver(),
	})
	srv.SetFullResourceInspectors(
		func(pid int) int64 {
			if realMB := sysproc.InspectProcessTreeFootprintMB(pid); realMB > 0 {
				return realMB
			}
			if sysproc.IsPIDAlive(pid) {
				return 16
			}
			return 0
		},
		func() int64 { return 0 },
		func(_ string) float64 { return 100.0 },
	)
	srv.SetAutoDispatch(true)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "oom-setsid-guard-test",
		RepoRoot:    repo,
		CoordDriver: "agy",
	}, &created); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	sid := created.Session.ID

	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "coord",
		Mentions:  []string{"gpt"},
		Type:      "BRIEF",
		Title:     "触发含独立进程组孙进程的 OOM 熔断实测",
		Body:      "请 @gpt 执行大内存任务",
		LockTo:    "gpt",
	}, nil); err != nil {
		t.Fatalf("board.post: %v", err)
	}

	readPID := func(path string) int {
		b, err := os.ReadFile(path)
		if err != nil {
			return 0
		}
		v, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return v
	}

	var parentPID, grandPID, greatGrandPID int
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		parentPID = readPID(parentPIDFile)
		grandPID = readPID(grandPIDFile)
		greatGrandPID = readPID(greatGrandPIDFile)
		var st store.SessionStatus
		if err := cli.Call(ctx, "session.status", SessionIDParams{SessionID: sid}, &st); err == nil {
			for _, m := range st.Members {
				if m.Name == "gpt" && m.State == "working" && m.ActiveTurnPID > 0 && parentPID > 0 && grandPID > 0 && greatGrandPID > 0 {
					goto ready
				}
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for multi-level PIDs (parent=%d grand=%d greatGrand=%d)", parentPID, grandPID, greatGrandPID)

ready:
	time.Sleep(150 * time.Millisecond)

	// Confirm CollectDescendantTree captures all 3 levels (including setsid grandchild's PGID).
	tree := sysproc.CollectDescendantTree(parentPID)
	hasPID := func(list []int, target int) bool {
		for _, v := range list {
			if v == target {
				return true
			}
		}
		return false
	}
	if !hasPID(tree.PIDs, parentPID) || !hasPID(tree.PIDs, grandPID) || !hasPID(tree.PIDs, greatGrandPID) {
		t.Fatalf("CollectDescendantTree(%d) missed descendants: got PIDs=%v PGIDs=%v (want %d,%d,%d)",
			parentPID, tree.PIDs, tree.PGIDs, parentPID, grandPID, greatGrandPID)
	}

	// Trigger deterministic L0 watchdog pass -> must kill ENTIRE multi-level tree including setsid grandchild!
	srv.RunWatchdogTick(ctx, time.Now())

	waitDead := time.Now().Add(5 * time.Second)
	for time.Now().Before(waitDead) {
		if !sysproc.IsPIDAlive(parentPID) &&
			!sysproc.IsPIDAlive(grandPID) &&
			!sysproc.IsPIDAlive(greatGrandPID) &&
			!srv.scheduler.HasActiveTurn(sid, "gpt") {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}

	if sysproc.IsPIDAlive(parentPID) {
		_ = sysproc.KillProcessTree(parentPID)
		t.Fatalf("parent PID %d survived OOM circuit breaker!", parentPID)
	}
	if sysproc.IsPIDAlive(grandPID) {
		_ = sysproc.KillProcessTree(grandPID)
		t.Fatalf("setsid grandchild PID %d survived OOM circuit breaker (orphan leak)!", grandPID)
	}
	if sysproc.IsPIDAlive(greatGrandPID) {
		_ = sysproc.KillProcessTree(greatGrandPID)
		t.Fatalf("great-grandchild PID %d survived OOM circuit breaker (orphan leak)!", greatGrandPID)
	}

	var finalStatus store.SessionStatus
	if err := cli.Call(ctx, "session.status", SessionIDParams{SessionID: sid}, &finalStatus); err != nil {
		t.Fatalf("session.status: %v", err)
	}
	var gpt *store.Member
	for i := range finalStatus.Members {
		if finalStatus.Members[i].Name == "gpt" {
			gpt = &finalStatus.Members[i]
			break
		}
	}
	if gpt == nil {
		t.Fatal("missing @gpt member")
	}
	if gpt.State != "failed" || gpt.StateReason != "oom_circuit_breaker" {
		t.Fatalf("expected @gpt state=failed reason=oom_circuit_breaker, got state=%q reason=%q", gpt.State, gpt.StateReason)
	}
	if finalStatus.Lease.Status != "stale_alert" {
		t.Fatalf("expected write lease marked stale_alert, got %+v", finalStatus.Lease)
	}

	var posts []store.BoardPost
	if err := cli.Call(ctx, "board.read", ReadParams{SessionID: sid, Limit: 20, FullBody: true}, &posts); err != nil {
		t.Fatalf("board.read: %v", err)
	}
	foundAlert := false
	for _, p := range posts {
		if p.Type == "SYSTEM_ALERT" &&
			strings.Contains(p.Body, "oom_circuit_breaker") &&
			strings.Contains(p.Body, "流式分块读取") {
			foundAlert = true
			break
		}
	}
	if !foundAlert {
		t.Fatalf("expected SYSTEM_ALERT containing oom_circuit_breaker and 流式分块读取, got posts=%+v", posts)
	}
}

// TestTotalTurnsFootprintBreakerKillsLargestTurn verifies Airbag #2:
// when individual turns are each below max_turn_footprint_mb (6144 MiB), but their combined
// footprint exceeds max_total_turns_footprint_mb (10240 MiB), watchdog kills ONLY the largest turn
// with failed(oom_circuit_breaker), marks its lease stale_alert, and leaves smaller turns running.
func TestTotalTurnsFootprintBreakerKillsLargestTurn(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)

	repo := initGitRepoForDaemon(t)
	tomlCfg := `version = 1
[limits]
max_concurrent_turns = 3
max_turn_footprint_mb = 6144
max_total_turns_footprint_mb = 10240
max_system_swap_mb = 0
min_free_disk_gb = 0

[[roster_template]]
name = "small"
role = "worker"
driver = "codex"
workspace = "inherit"

[[roster_template]]
name = "big"
role = "worker"
driver = "codex"
workspace = "worktree"
`
	if err := os.WriteFile(filepath.Join(repo, ".hive.toml"), []byte(tomlCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	pidDir := t.TempDir()
	driverScript := filepath.Join(pidDir, "fake-codex-total.sh")
	scriptBody := fmt.Sprintf(`#!/bin/sh
echo $$ > %q/"$HIVE_AGENT_NAME.parent.pid"
(echo $$ > %q/"$HIVE_AGENT_NAME.grand.pid"; sleep 30) &
wait
`, pidDir, pidDir)
	if err := os.WriteFile(driverScript, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}

	codexDrv := driver.NewCodexDriver()
	codexDrv.BinPath = driverScript
	srv.SetDrivers(map[string]driver.Driver{
		"codex": codexDrv,
		"agy":   driver.NewAgyDriver(),
	})

	var probeMu sync.Mutex
	var smallPID, bigPID int
	// Each below 6144 MiB individually (5000 + 5800 = 10800 > 10240 total limit).
	srv.SetFullResourceInspectors(
		func(pid int) int64 {
			probeMu.Lock()
			sp, bp := smallPID, bigPID
			probeMu.Unlock()
			if pid == bp && bp > 0 {
				return 5800
			}
			if pid == sp && sp > 0 {
				return 5000
			}
			return 100
		},
		func() int64 { return 0 },
		func(_ string) float64 { return 100.0 },
	)
	srv.SetAutoDispatch(true)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "total-footprint-test",
		RepoRoot:    repo,
		CoordDriver: "agy",
	}, &created); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	sid := created.Session.ID

	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "coord",
		Mentions:  []string{"small", "big"},
		Type:      "BRIEF",
		Title:     "测试全机汇总物理足迹超限熔断",
		Body:      "@small 和 @big 并发启动",
		LockTo:    "big",
	}, nil); err != nil {
		t.Fatalf("board.post: %v", err)
	}

	readPID := func(name string) int {
		b, err := os.ReadFile(filepath.Join(pidDir, name))
		if err != nil {
			return 0
		}
		v, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return v
	}

	var bigGrandPID int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sp := readPID("small.parent.pid")
		bp := readPID("big.parent.pid")
		probeMu.Lock()
		smallPID = sp
		bigPID = bp
		probeMu.Unlock()
		bigGrandPID = readPID("big.grand.pid")
		var st store.SessionStatus
		if err := cli.Call(ctx, "session.status", SessionIDParams{SessionID: sid}, &st); err == nil {
			ready := 0
			for _, m := range st.Members {
				if (m.Name == "small" || m.Name == "big") && m.State == "working" && m.ActiveTurnPID > 0 {
					ready++
				}
			}
			if ready == 2 && sp > 0 && bp > 0 && bigGrandPID > 0 {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	defer srv.scheduler.CancelSessionTurns(sid)

	srv.RunWatchdogTick(ctx, time.Now())

	waitDead := time.Now().Add(4 * time.Second)
	for time.Now().Before(waitDead) {
		if !sysproc.IsPIDAlive(bigPID) && !sysproc.IsPIDAlive(bigGrandPID) && !srv.scheduler.HasActiveTurn(sid, "big") {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if sysproc.IsPIDAlive(bigPID) || sysproc.IsPIDAlive(bigGrandPID) {
		_ = sysproc.KillProcessTree(bigPID)
		t.Fatalf("expected @big parent (%d) and grandchild (%d) killed by total footprint guard", bigPID, bigGrandPID)
	}

	var st store.SessionStatus
	if err := cli.Call(ctx, "session.status", SessionIDParams{SessionID: sid}, &st); err != nil {
		t.Fatalf("session.status: %v", err)
	}
	byName := map[string]store.Member{}
	for _, m := range st.Members {
		byName[m.Name] = m
	}
	if byName["big"].State != "failed" || byName["big"].StateReason != "oom_circuit_breaker" {
		t.Fatalf("expected @big failed(oom_circuit_breaker), got %+v", byName["big"])
	}
	if byName["small"].State != "working" {
		t.Fatalf("expected smaller @small to remain working, got %+v", byName["small"])
	}
	if st.Lease.Status != "stale_alert" {
		t.Fatalf("expected @big lease marked stale_alert, got %+v", st.Lease)
	}

	var posts []store.BoardPost
	if err := cli.Call(ctx, "board.read", ReadParams{SessionID: sid, Limit: 20, FullBody: true}, &posts); err != nil {
		t.Fatalf("board.read: %v", err)
	}
	found := false
	for _, p := range posts {
		if p.Type == "SYSTEM_ALERT" && strings.Contains(p.Body, "max_total_turns_footprint_mb") && strings.Contains(p.Body, "oom_circuit_breaker") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected SYSTEM_ALERT mentioning max_total_turns_footprint_mb, got posts=%+v", posts)
	}
}

// TestSwapPressureGuardKillsLargestTurn verifies Airbag #3:
// when host swap usage exceeds max_system_swap_mb (12288 MiB), watchdog kills the largest-footprint
// turn with failed(swap_pressure_guard), does not let FinishTurn clobber it, marks write lease
// stale_alert, and posts a SYSTEM_ALERT.
func TestSwapPressureGuardKillsLargestTurn(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)

	repo := initGitRepoForDaemon(t)
	tomlCfg := `version = 1
[limits]
max_concurrent_turns = 3
max_turn_footprint_mb = 6144
max_total_turns_footprint_mb = 20480
max_system_swap_mb = 12288
min_free_disk_gb = 0

[[roster_template]]
name = "small"
role = "worker"
driver = "codex"
workspace = "inherit"

[[roster_template]]
name = "big"
role = "worker"
driver = "codex"
workspace = "worktree"
`
	if err := os.WriteFile(filepath.Join(repo, ".hive.toml"), []byte(tomlCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	pidDir := t.TempDir()
	driverScript := filepath.Join(pidDir, "fake-codex-swap.sh")
	scriptBody := fmt.Sprintf(`#!/bin/sh
echo $$ > %q/"$HIVE_AGENT_NAME.parent.pid"
(echo $$ > %q/"$HIVE_AGENT_NAME.grand.pid"; sleep 30) &
wait
`, pidDir, pidDir)
	if err := os.WriteFile(driverScript, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}

	codexDrv := driver.NewCodexDriver()
	codexDrv.BinPath = driverScript
	srv.SetDrivers(map[string]driver.Driver{
		"codex": codexDrv,
		"agy":   driver.NewAgyDriver(),
	})

	var probeMu sync.Mutex
	var smallPID, bigPID int
	var simSwapMB int64 = 1024
	srv.SetFullResourceInspectors(
		func(pid int) int64 {
			probeMu.Lock()
			sp, bp := smallPID, bigPID
			probeMu.Unlock()
			if pid == bp && bp > 0 {
				return 3600
			}
			if pid == sp && sp > 0 {
				return 400
			}
			return 100
		},
		func() int64 {
			probeMu.Lock()
			defer probeMu.Unlock()
			return simSwapMB
		},
		func(_ string) float64 { return 100.0 },
	)
	srv.SetAutoDispatch(true)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "swap-guard-test",
		RepoRoot:    repo,
		CoordDriver: "agy",
	}, &created); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	sid := created.Session.ID

	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "coord",
		Mentions:  []string{"small", "big"},
		Type:      "BRIEF",
		Title:     "测试全机 Swap 压力熔断",
		Body:      "@small 和 @big 并发启动",
		LockTo:    "big",
	}, nil); err != nil {
		t.Fatalf("board.post: %v", err)
	}

	readPID := func(name string) int {
		b, err := os.ReadFile(filepath.Join(pidDir, name))
		if err != nil {
			return 0
		}
		v, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return v
	}

	var bigGrandPID int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sp := readPID("small.parent.pid")
		bp := readPID("big.parent.pid")
		probeMu.Lock()
		smallPID = sp
		bigPID = bp
		probeMu.Unlock()
		bigGrandPID = readPID("big.grand.pid")
		var st store.SessionStatus
		if err := cli.Call(ctx, "session.status", SessionIDParams{SessionID: sid}, &st); err == nil {
			ready := 0
			for _, m := range st.Members {
				if (m.Name == "small" || m.Name == "big") && m.State == "working" && m.ActiveTurnPID > 0 {
					ready++
				}
			}
			if ready == 2 && sp > 0 && bp > 0 && bigGrandPID > 0 {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	defer srv.scheduler.CancelSessionTurns(sid)

	// Spike host swap usage above 12288 MiB threshold.
	probeMu.Lock()
	simSwapMB = 14336
	probeMu.Unlock()

	srv.RunWatchdogTick(ctx, time.Now())

	waitDead := time.Now().Add(4 * time.Second)
	for time.Now().Before(waitDead) {
		if !sysproc.IsPIDAlive(bigPID) && !sysproc.IsPIDAlive(bigGrandPID) && !srv.scheduler.HasActiveTurn(sid, "big") {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if sysproc.IsPIDAlive(bigPID) || sysproc.IsPIDAlive(bigGrandPID) {
		_ = sysproc.KillProcessTree(bigPID)
		t.Fatalf("expected @big parent (%d) and grandchild (%d) killed by swap_pressure_guard", bigPID, bigGrandPID)
	}

	var st store.SessionStatus
	if err := cli.Call(ctx, "session.status", SessionIDParams{SessionID: sid}, &st); err != nil {
		t.Fatalf("session.status: %v", err)
	}
	byName := map[string]store.Member{}
	for _, m := range st.Members {
		byName[m.Name] = m
	}
	if byName["big"].State != "failed" || byName["big"].StateReason != "swap_pressure_guard" {
		t.Fatalf("expected @big failed(swap_pressure_guard), got %+v", byName["big"])
	}
	if byName["small"].State != "working" {
		t.Fatalf("expected lower-footprint @small to remain working, got %+v", byName["small"])
	}
	if st.Lease.Status != "stale_alert" {
		t.Fatalf("expected @big lease marked stale_alert, got %+v", st.Lease)
	}

	var posts []store.BoardPost
	if err := cli.Call(ctx, "board.read", ReadParams{SessionID: sid, Limit: 20, FullBody: true}, &posts); err != nil {
		t.Fatalf("board.read: %v", err)
	}
	found := false
	for _, p := range posts {
		if p.Type == "SYSTEM_ALERT" && strings.Contains(p.Body, "swap_pressure_guard") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected SYSTEM_ALERT mentioning swap_pressure_guard, got posts=%+v", posts)
	}
}

// TestLowDiskSwapGuardPausesDispatchAndKillsLargestTurn verifies Airbag #4:
// 1. When free disk < min_free_disk_gb, watchdog kills the active turn with the LARGEST footprint
//    (both parent and grandchild) and sets state=failed (low_disk_swap_guard) + SYSTEM_ALERT.
// 2. While free disk < min_free_disk_gb, Scheduler pauses dispatching new headless turns.
func TestLowDiskSwapGuardPausesDispatchAndKillsLargestTurn(t *testing.T) {
	ctx := context.Background()
	_, srv, cli := startTestDaemon(t)

	repo := initGitRepoForDaemon(t)
	diskTOML := `version = 1
[limits]
max_concurrent_turns = 3
max_turn_footprint_mb = 6144
max_total_turns_footprint_mb = 20480
max_system_swap_mb = 0
min_free_disk_gb = 8

[[roster_template]]
name = "small"
role = "worker"
driver = "codex"
workspace = "inherit"

[[roster_template]]
name = "big"
role = "worker"
driver = "codex"
workspace = "worktree"

[[roster_template]]
name = "queued"
role = "worker"
driver = "codex"
workspace = "readonly"
`
	if err := os.WriteFile(filepath.Join(repo, ".hive.toml"), []byte(diskTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	pidDir := t.TempDir()
	driverScript := filepath.Join(pidDir, "fake-codex-sleep.sh")
	scriptBody := fmt.Sprintf(`#!/bin/sh
echo $$ > %q/"$HIVE_AGENT_NAME.parent.pid"
(echo $$ > %q/"$HIVE_AGENT_NAME.grand.pid"; sleep 30) &
wait
`, pidDir, pidDir)
	if err := os.WriteFile(driverScript, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}

	codexDrv := driver.NewCodexDriver()
	codexDrv.BinPath = driverScript
	srv.SetDrivers(map[string]driver.Driver{
		"codex": codexDrv,
		"agy":   driver.NewAgyDriver(),
	})

	var probeMu sync.Mutex
	simFreeGB := 50.0
	var smallPID, bigPID int
	srv.SetFullResourceInspectors(
		func(pid int) int64 {
			probeMu.Lock()
			bp, sp := bigPID, smallPID
			probeMu.Unlock()
			if pid == bp && bp > 0 {
				return 4200
			}
			if pid == sp && sp > 0 {
				return 300
			}
			return 200
		},
		func() int64 { return 0 },
		func(_ string) float64 {
			probeMu.Lock()
			defer probeMu.Unlock()
			return simFreeGB
		},
	)
	srv.SetAutoDispatch(true)

	var created store.CreateSessionResult
	if err := cli.Call(ctx, "session.create", CreateSessionParams{
		Name:        "low-disk-test",
		RepoRoot:    repo,
		CoordDriver: "agy",
	}, &created); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	sid := created.Session.ID

	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "coord",
		Mentions:  []string{"small", "big"},
		Type:      "BRIEF",
		Title:     "并行启动双无头任务测试低盘保护",
		Body:      "@small 和 @big 同时启动",
		LockTo:    "big",
	}, nil); err != nil {
		t.Fatalf("board.post: %v", err)
	}

	readPID := func(name string) int {
		b, err := os.ReadFile(filepath.Join(pidDir, name))
		if err != nil {
			return 0
		}
		v, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return v
	}

	var bigGrandPID int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sp := readPID("small.parent.pid")
		bp := readPID("big.parent.pid")
		probeMu.Lock()
		smallPID = sp
		bigPID = bp
		probeMu.Unlock()
		bigGrandPID = readPID("big.grand.pid")
		var st store.SessionStatus
		if err := cli.Call(ctx, "session.status", SessionIDParams{SessionID: sid}, &st); err == nil {
			workingReady := 0
			for _, m := range st.Members {
				if (m.Name == "small" || m.Name == "big") && m.State == "working" && m.ActiveTurnPID > 0 {
					workingReady++
				}
			}
			if workingReady == 2 && sp > 0 && bp > 0 && bigGrandPID > 0 {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	probeMu.Lock()
	spFinal, bpFinal := smallPID, bigPID
	probeMu.Unlock()
	if spFinal == 0 || bpFinal == 0 || bigGrandPID == 0 {
		t.Fatalf("expected both workers running, got small=%d big=%d bigGrand=%d", spFinal, bpFinal, bigGrandPID)
	}

	// Drop simulated system disk free space to 3.2 GiB (< 8 GiB threshold).
	probeMu.Lock()
	simFreeGB = 3.2
	probeMu.Unlock()

	srv.RunWatchdogTick(ctx, time.Now())

	waitDead := time.Now().Add(4 * time.Second)
	for time.Now().Before(waitDead) {
		if !sysproc.IsPIDAlive(bigPID) && !sysproc.IsPIDAlive(bigGrandPID) && !srv.scheduler.HasActiveTurn(sid, "big") {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if sysproc.IsPIDAlive(bigPID) || sysproc.IsPIDAlive(bigGrandPID) {
		_ = sysproc.KillProcessTree(bigPID)
		t.Fatalf("expected @big parent (%d) and grandchild (%d) killed by low_disk_swap_guard", bigPID, bigGrandPID)
	}

	if err := cli.Call(ctx, "board.post", PostParams{
		SessionID: sid,
		Author:    "coord",
		Mentions:  []string{"queued"},
		Type:      "BRIEF",
		Title:     "低盘期间尝试唤醒新成员",
		Body:      "@queued 不应在低盘期间拉起无头进程",
		LockTo:    "keep",
	}, nil); err != nil {
		t.Fatalf("board.post queued: %v", err)
	}
	time.Sleep(150 * time.Millisecond)

	var st store.SessionStatus
	if err := cli.Call(ctx, "session.status", SessionIDParams{SessionID: sid}, &st); err != nil {
		t.Fatalf("session.status: %v", err)
	}
	byName := map[string]store.Member{}
	for _, m := range st.Members {
		byName[m.Name] = m
	}
	if byName["big"].State != "failed" || byName["big"].StateReason != "low_disk_swap_guard" {
		t.Fatalf("expected @big failed(low_disk_swap_guard), got %+v", byName["big"])
	}
	if byName["small"].State != "working" {
		t.Fatalf("expected lower-footprint @small still working after single largest-victim pass, got %+v", byName["small"])
	}
	if byName["queued"].State == "working" || readPID("queued.parent.pid") != 0 {
		t.Fatalf("expected @queued dispatch paused while free disk < 8 GiB, got %+v", byName["queued"])
	}
	if st.Lease.Status != "stale_alert" {
		t.Fatalf("expected @big's write lease marked stale_alert, got %+v", st.Lease)
	}

	var posts []store.BoardPost
	if err := cli.Call(ctx, "board.read", ReadParams{SessionID: sid, Limit: 20, FullBody: true}, &posts); err != nil {
		t.Fatalf("board.read: %v", err)
	}
	foundDiskAlert := false
	for _, p := range posts {
		if p.Type == "SYSTEM_ALERT" && strings.Contains(p.Body, "low_disk_swap_guard") {
			foundDiskAlert = true
			break
		}
	}
	if !foundDiskAlert {
		t.Fatalf("expected SYSTEM_ALERT mentioning low_disk_swap_guard, got posts=%+v", posts)
	}

	srv.scheduler.CancelSessionTurns(sid)
}
