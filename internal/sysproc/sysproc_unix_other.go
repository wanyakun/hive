//go:build !windows && !darwin && !linux

package sysproc

func snapshotPlatformProcesses() ([]procRecord, bool) {
	return snapshotUnixPSRecords()
}

// InspectProcessTreeFootprintMB falls back to `ps` RSS summation on non-Darwin/Linux Unix platforms.
func InspectProcessTreeFootprintMB(rootPID int) int64 {
	if rootPID <= 0 {
		return 0
	}
	records, ok := snapshotUnixPSRecords()
	if !ok {
		return 0
	}
	_, matched := collectProcessTreeFromRecords(records, rootPID, 0)
	var totalKB int64
	for _, r := range matched {
		if r.rssKB > 0 {
			totalKB += r.rssKB
		}
	}
	return totalKB / 1024
}

// InspectSystemSwapMB returns 0 on platforms without a native swap probe.
func InspectSystemSwapMB() int64 {
	return 0
}
