//go:build !windows

package sysproc

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// SetDetachedDaemonAttr detaches a spawned daemon into its own session on Unix.
func SetDetachedDaemonAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// SetHeadlessTurnProcessGroup places a headless worker turn subprocess into its own Unix process group
// and configures Cancel + WaitDelay so cancelling the turn context kills the entire descendant tree
// (parent + all children + setsid/setpgid grandchildren) with zero orphan leaks.
func SetHeadlessTurnProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return KillProcessTree(cmd.Process.Pid)
	}
	cmd.WaitDelay = 2 * time.Second
}

// CollectDescendantTree snapshots rootPID, all recursive PPID descendants, and all unique safe
// descendant PGIDs BEFORE killing rootPID so grandchildren spawned with setsid/setpgid cannot escape.
func CollectDescendantTree(rootPID int) ProcessTree {
	if rootPID <= 0 {
		return ProcessTree{}
	}
	selfPGID := syscall.Getpgrp()
	records, ok := snapshotPlatformProcesses()
	if !ok {
		tree := ProcessTree{
			RootPID: rootPID,
			PIDs:    []int{rootPID},
		}
		if rootPID > 1 && rootPID != selfPGID {
			tree.PGIDs = []int{rootPID}
		}
		return tree
	}
	tree, _ := collectProcessTreeFromRecords(records, rootPID, selfPGID)
	return tree
}

// KillProcessTree collects the full descendant tree (all descendant PIDs + all unique descendant PGIDs)
// before signalling rootPID, sends SIGTERM uniformly to every -pgid and pid, waits up to 2s for exit,
// then escalates with SIGKILL for any surviving targets.
func KillProcessTree(rootPID int) error {
	if rootPID <= 0 {
		return nil
	}

	// Capture the entire descendant tree BEFORE signalling rootPID so setsid/setpgid children are not orphaned.
	tree := CollectDescendantTree(rootPID)

	// Phase 1: Uniform SIGTERM to all collected process groups (-pgid) and PIDs.
	for _, pgid := range tree.PGIDs {
		if pgid > 1 {
			_ = syscall.Kill(-pgid, syscall.SIGTERM)
		}
	}
	for _, pid := range tree.PIDs {
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	}

	// Wait up to 2 seconds for all non-zombie processes in the tree to exit cleanly.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !isProcessTreeAlive(rootPID, tree.PIDs, tree.PGIDs) {
			return nil
		}
		time.Sleep(40 * time.Millisecond)
	}

	// Phase 2: Re-snapshot to catch any children spawned during the grace period, then SIGKILL survivors.
	fresh := CollectDescendantTree(rootPID)
	allPGIDs := mergeUniqueInts(tree.PGIDs, fresh.PGIDs)
	allPIDs := mergeUniqueInts(tree.PIDs, fresh.PIDs)

	var killErr error
	for _, pgid := range allPGIDs {
		if pgid > 1 {
			if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) && killErr == nil {
				killErr = err
			}
		}
	}
	for _, pid := range allPIDs {
		if pid > 0 {
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) && killErr == nil {
				killErr = err
			}
		}
	}
	return killErr
}

// KillProcessGroup is retained as an alias delegating to KillProcessTree for full backward compatibility.
func KillProcessGroup(pid int) error {
	return KillProcessTree(pid)
}

func snapshotUnixPSRecords() ([]procRecord, bool) {
	out, err := exec.Command("ps", "-axo", "pid=,ppid=,pgid=,rss=,stat=").Output()
	if err != nil {
		// Fallback without stat column if platform ps rejects stat=
		out2, err2 := exec.Command("ps", "-axo", "pid=,ppid=,pgid=,rss=").Output()
		if err2 != nil {
			return nil, false
		}
		return parseUnixPSRecords(string(out2), false), true
	}
	return parseUnixPSRecords(string(out), true), true
}

func parseUnixPSRecords(raw string, hasStat bool) []procRecord {
	lines := strings.Split(raw, "\n")
	records := make([]procRecord, 0, len(lines))
	minFields := 4
	if hasStat {
		minFields = 5
	}
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < minFields {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		pgid, err3 := strconv.Atoi(fields[2])
		rssKB, err4 := strconv.ParseInt(fields[3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || pid <= 0 {
			continue
		}
		isZombie := false
		if hasStat {
			isZombie = strings.HasPrefix(fields[4], "Z")
		}
		records = append(records, procRecord{
			pid:      pid,
			ppid:     ppid,
			pgid:     pgid,
			rssKB:    rssKB,
			isZombie: isZombie,
		})
	}
	return records
}

// ParseProcessTreeRSSKB parses `ps -axo pid=,ppid=,pgid=,rss=` output and sums total RSS (KiB)
// for rootPID, its process group, and all recursive descendant processes.
func ParseProcessTreeRSSKB(psOutput string, rootPID int) int64 {
	records := parseUnixPSRecords(psOutput, false)
	_, matched := collectProcessTreeFromRecords(records, rootPID, 0)
	var totalKB int64
	for _, r := range matched {
		if r.rssKB > 0 {
			totalKB += r.rssKB
		}
	}
	return totalKB
}

// InspectProcessTreeRSSMB returns physical memory footprint (MiB) of rootPID and its full descendant tree.
func InspectProcessTreeRSSMB(rootPID int) int64 {
	return InspectProcessTreeFootprintMB(rootPID)
}

func isProcessTreeAlive(rootPID int, knownPIDs, knownPGIDs []int) bool {
	if records, ok := snapshotPlatformProcesses(); ok {
		selfPGID := syscall.Getpgrp()
		_, matched := collectProcessTreeFromRecords(records, rootPID, selfPGID)
		for _, r := range matched {
			if !r.isZombie {
				return true
			}
		}
		pidSet := make(map[int]bool, len(knownPIDs))
		for _, p := range knownPIDs {
			pidSet[p] = true
		}
		pgidSet := make(map[int]bool, len(knownPGIDs))
		for _, g := range knownPGIDs {
			if g > 1 && g != selfPGID {
				pgidSet[g] = true
			}
		}
		for _, r := range records {
			if r.isZombie {
				continue
			}
			if pidSet[r.pid] || (r.pgid > 1 && pgidSet[r.pgid]) {
				return true
			}
		}
		return false
	}

	// Fallback when process enumeration is blocked: probe PGIDs and PIDs directly via kill(0).
	for _, pgid := range knownPGIDs {
		if pgid > 1 {
			if err := syscall.Kill(-pgid, 0); err == nil || !errors.Is(err, syscall.ESRCH) {
				return true
			}
		}
	}
	for _, pid := range knownPIDs {
		if pid > 0 && IsPIDAlive(pid) {
			return true
		}
	}
	return false
}

// InspectFreeDiskGB returns available disk space in GiB for the filesystem containing path
// (defaulting to os.TempDir() / "/"). Returns -1 if the filesystem cannot be inspected.
func InspectFreeDiskGB(path string) float64 {
	target := strings.TrimSpace(path)
	if target == "" {
		target = os.TempDir()
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(target, &st); err != nil {
		if target != "/" {
			if err2 := syscall.Statfs("/", &st); err2 != nil {
				return -1
			}
		} else {
			return -1
		}
	}
	if st.Bsize <= 0 {
		return -1
	}
	availBytes := uint64(st.Bavail) * uint64(st.Bsize)
	return float64(availBytes) / (1024.0 * 1024.0 * 1024.0)
}

// IsPIDAlive reports whether pid currently exists on Unix using signal 0.
func IsPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return !errors.Is(err, syscall.ESRCH)
}

// ExecReplace replaces the current process image via syscall.Exec on Unix.
func ExecReplace(exe string, args []string, env []string) error {
	return syscall.Exec(exe, args, env)
}
