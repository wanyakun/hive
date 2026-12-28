//go:build linux

package sysproc

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

func parseLinuxProcStat(pid int, raw string) (procRecord, bool) {
	closeIdx := strings.LastIndexByte(raw, ')')
	if closeIdx < 0 || closeIdx+2 >= len(raw) {
		return procRecord{}, false
	}
	rest := strings.Fields(raw[closeIdx+2:])
	// After ") ", fields are: 0=state, 1=ppid, 2=pgrp, ...
	if len(rest) < 3 {
		return procRecord{}, false
	}
	ppid, err1 := strconv.Atoi(rest[1])
	pgid, err2 := strconv.Atoi(rest[2])
	if err1 != nil || err2 != nil {
		return procRecord{}, false
	}
	return procRecord{
		pid:      pid,
		ppid:     ppid,
		pgid:     pgid,
		isZombie: rest[0] == "Z",
	}, true
}

func snapshotPlatformProcesses() ([]procRecord, bool) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return snapshotUnixPSRecords()
	}
	records := make([]procRecord, 0, len(entries))
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid <= 0 {
			continue
		}
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			continue
		}
		if rec, ok := parseLinuxProcStat(pid, string(b)); ok {
			records = append(records, rec)
		}
	}
	if len(records) == 0 {
		return snapshotUnixPSRecords()
	}
	return records, true
}

// InspectProcessTreeFootprintMB sums VmRSS + VmSwap (MiB) across rootPID and all descendants via /proc.
func InspectProcessTreeFootprintMB(rootPID int) int64 {
	if rootPID <= 0 {
		return 0
	}
	tree := CollectDescendantTree(rootPID)
	var totalKB int64
	for _, pid := range tree.PIDs {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
		if err != nil {
			continue
		}
		totalKB += ParseLinuxProcStatusFootprintKB(string(b))
	}
	return totalKB / 1024
}

// InspectSystemSwapMB reads /proc/meminfo and returns SwapTotal - SwapFree in MiB.
func InspectSystemSwapMB() int64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	return ParseLinuxMemInfoSwapUsedMB(string(b))
}
