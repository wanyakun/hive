package sysproc

import (
	"encoding/binary"
	"sort"
	"strconv"
	"strings"
)

// ProcessTree captures a root process together with all descendant PIDs and unique descendant PGIDs
// snapshotted prior to signalling so setsid/setpgid grandchildren cannot escape into ppid=1 orphans.
type ProcessTree struct {
	RootPID int
	PIDs    []int
	PGIDs   []int
}

type procRecord struct {
	pid      int
	ppid     int
	pgid     int
	rssKB    int64
	isZombie bool
}

func collectProcessTreeFromRecords(records []procRecord, rootPID int, selfPGID int) (ProcessTree, []procRecord) {
	tree := ProcessTree{RootPID: rootPID}
	if rootPID <= 0 {
		return tree, nil
	}

	byPID := make(map[int]procRecord, len(records))
	for _, r := range records {
		if r.pid > 0 {
			byPID[r.pid] = r
		}
	}

	// Identify the parent's PGID of rootPID so we never accidentally signal hived or the test harness PGID.
	rootParentPGID := 0
	if rootRec, ok := byPID[rootPID]; ok && rootRec.ppid > 0 {
		if parentRec, pok := byPID[rootRec.ppid]; pok {
			rootParentPGID = parentRec.pgid
		}
	}

	isSafePGID := func(pgid int) bool {
		if pgid <= 1 {
			return false
		}
		if selfPGID > 0 && pgid == selfPGID {
			return false
		}
		if rootParentPGID > 0 && pgid == rootParentPGID {
			return false
		}
		return true
	}

	included := map[int]bool{rootPID: true}
	pgidSet := map[int]bool{}

	if isSafePGID(rootPID) {
		pgidSet[rootPID] = true
		for _, r := range records {
			if r.pgid == rootPID {
				included[r.pid] = true
			}
		}
	}
	if rootRec, ok := byPID[rootPID]; ok && isSafePGID(rootRec.pgid) {
		pgidSet[rootRec.pgid] = true
		for _, r := range records {
			if r.pgid == rootRec.pgid {
				included[r.pid] = true
			}
		}
	}

	// Fixed-point expansion over both PPID parent-child edges and safe descendant PGIDs
	// so grandchildren that called setsid/setpgid (and any great-grandchildren sharing that PGID)
	// are captured completely before signalling the parent.
	changed := true
	for changed {
		changed = false
		for _, r := range records {
			if r.pid <= 0 {
				continue
			}
			if !included[r.pid] && (included[r.ppid] || (r.pgid > 1 && pgidSet[r.pgid])) {
				included[r.pid] = true
				changed = true
			}
			if included[r.pid] && isSafePGID(r.pgid) && !pgidSet[r.pgid] {
				pgidSet[r.pgid] = true
				changed = true
			}
		}
	}

	matched := make([]procRecord, 0, len(included))
	pidSeen := make(map[int]bool, len(included))
	for _, r := range records {
		if included[r.pid] && !pidSeen[r.pid] {
			pidSeen[r.pid] = true
			matched = append(matched, r)
			tree.PIDs = append(tree.PIDs, r.pid)
		}
	}
	if !pidSeen[rootPID] {
		tree.PIDs = append(tree.PIDs, rootPID)
	}
	sort.Ints(tree.PIDs)

	for pgid := range pgidSet {
		tree.PGIDs = append(tree.PGIDs, pgid)
	}
	sort.Ints(tree.PGIDs)
	return tree, matched
}

func mergeUniqueInts(slices ...[]int) []int {
	seen := make(map[int]bool)
	var out []int
	for _, list := range slices {
		for _, v := range list {
			if v > 0 && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	sort.Ints(out)
	return out
}

// ParseDarwinRusageV4Bytes parses Apple XNU `struct rusage_info_v4` bytes:
// offset 64 = uint64 ri_resident_size, offset 72 = uint64 ri_phys_footprint.
func ParseDarwinRusageV4Bytes(raw []byte) (residentBytes uint64, physFootprintBytes uint64, ok bool) {
	if len(raw) < 80 {
		return 0, 0, false
	}
	residentBytes = binary.LittleEndian.Uint64(raw[64:72])
	physFootprintBytes = binary.LittleEndian.Uint64(raw[72:80])
	return residentBytes, physFootprintBytes, true
}

// ParseDarwinSwapUsageBytes parses Apple XNU `struct xsw_usage` (32 bytes from sysctl "vm.swapusage"):
// offset 0 = uint64 xsu_total, offset 8 = uint64 xsu_avail, offset 16 = uint64 xsu_used.
func ParseDarwinSwapUsageBytes(raw []byte) (totalBytes uint64, availBytes uint64, usedBytes uint64, ok bool) {
	if len(raw) < 24 {
		return 0, 0, 0, false
	}
	totalBytes = binary.LittleEndian.Uint64(raw[0:8])
	availBytes = binary.LittleEndian.Uint64(raw[8:16])
	usedBytes = binary.LittleEndian.Uint64(raw[16:24])
	return totalBytes, availBytes, usedBytes, true
}

// ParseLinuxProcStatusFootprintKB parses /proc/<pid>/status and returns VmRSS + VmSwap in KiB.
func ParseLinuxProcStatusFootprintKB(content string) int64 {
	var rssKB, swapKB int64
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if v, err := strconv.ParseInt(fields[1], 10, 64); err == nil && v > 0 {
					rssKB = v
				}
			}
		} else if strings.HasPrefix(line, "VmSwap:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if v, err := strconv.ParseInt(fields[1], 10, 64); err == nil && v > 0 {
					swapKB = v
				}
			}
		}
	}
	return rssKB + swapKB
}

// ParseLinuxMemInfoSwapUsedMB parses /proc/meminfo and returns SwapTotal - SwapFree in MiB.
func ParseLinuxMemInfoSwapUsedMB(content string) int64 {
	var totalKB, freeKB int64
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "SwapTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if v, err := strconv.ParseInt(fields[1], 10, 64); err == nil && v > 0 {
					totalKB = v
				}
			}
		} else if strings.HasPrefix(line, "SwapFree:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if v, err := strconv.ParseInt(fields[1], 10, 64); err == nil && v > 0 {
					freeKB = v
				}
			}
		}
	}
	if totalKB <= freeKB {
		return 0
	}
	return (totalKB - freeKB) / 1024
}
