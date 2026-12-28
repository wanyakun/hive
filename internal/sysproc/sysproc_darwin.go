//go:build darwin

package sysproc

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	darwinRusageInfoV4 = 4
	darwinProcSZOMB    = 5
)

//go:cgo_import_dynamic libc_proc_pid_rusage proc_pid_rusage "/usr/lib/libSystem.B.dylib"
var libc_proc_pid_rusage_trampoline_addr uintptr

//go:linkname darwinSyscall syscall.syscall
func darwinSyscall(fn, a1, a2, a3 uintptr) (r1, r2 uintptr, err syscall.Errno)

// darwinProcPIDFootprintBytes invokes libSystem.B.dylib `proc_pid_rusage(pid, RUSAGE_INFO_V4, &buf)`
// directly with zero fork and zero CGO, returning max(ri_resident_size, ri_phys_footprint) in bytes.
func darwinProcPIDFootprintBytes(pid int) (uint64, bool) {
	if pid <= 0 {
		return 0, false
	}
	// rusage_info_v4 is 296 bytes; allocate 64 uint64s (512 bytes, 8-byte aligned).
	var buf [64]uint64
	r1, _, _ := darwinSyscall(
		libc_proc_pid_rusage_trampoline_addr,
		uintptr(pid),
		uintptr(darwinRusageInfoV4),
		uintptr(unsafe.Pointer(&buf[0])),
	)
	if int32(r1) != 0 {
		return 0, false
	}
	raw := unsafe.Slice((*byte)(unsafe.Pointer(&buf[0])), len(buf)*8)
	resBytes, physBytes, ok := ParseDarwinRusageV4Bytes(raw)
	if !ok {
		return 0, false
	}
	if physBytes > resBytes {
		return physBytes, true
	}
	return resBytes, true
}

// snapshotPlatformProcesses enumerates processes via zero-fork sysctl("kern.proc.all"),
// falling back to `ps` only if sysctl is blocked by an unusual sandbox policy.
func snapshotPlatformProcesses() ([]procRecord, bool) {
	kprocs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err == nil && len(kprocs) > 0 {
		records := make([]procRecord, 0, len(kprocs))
		for i := range kprocs {
			kp := &kprocs[i]
			pid := int(kp.Proc.P_pid)
			if pid <= 0 {
				continue
			}
			records = append(records, procRecord{
				pid:      pid,
				ppid:     int(kp.Eproc.Ppid),
				pgid:     int(kp.Eproc.Pgid),
				isZombie: kp.Proc.P_stat == darwinProcSZOMB,
			})
		}
		return records, true
	}
	return snapshotUnixPSRecords()
}

// InspectProcessTreeFootprintMB returns the total physical memory footprint (MiB) of rootPID and
// its entire descendant tree on macOS using zero-fork `proc_pid_rusage(RUSAGE_INFO_V4)`, taking
// max(ri_resident_size, ri_phys_footprint) per process so VM Compressor + Swap pages cannot hide OOM.
func InspectProcessTreeFootprintMB(rootPID int) int64 {
	if rootPID <= 0 {
		return 0
	}
	tree := CollectDescendantTree(rootPID)
	if len(tree.PIDs) == 0 {
		return 0
	}

	var totalBytes uint64
	var missingPIDs []int
	for _, pid := range tree.PIDs {
		if b, ok := darwinProcPIDFootprintBytes(pid); ok {
			totalBytes += b
		} else {
			missingPIDs = append(missingPIDs, pid)
		}
	}

	// Only fall back to `ps` RSS for PIDs that proc_pid_rusage could not inspect (e.g. sandbox/EPERM).
	if len(missingPIDs) > 0 {
		if psRecs, ok := snapshotUnixPSRecords(); ok {
			rssByPID := make(map[int]int64, len(psRecs))
			for _, r := range psRecs {
				rssByPID[r.pid] = r.rssKB
			}
			for _, pid := range missingPIDs {
				if kb := rssByPID[pid]; kb > 0 {
					totalBytes += uint64(kb) * 1024
				}
			}
		}
	}
	return int64(totalBytes / (1024 * 1024))
}

// InspectSystemSwapMB returns system-wide macOS swap usage (MiB) via zero-fork sysctl("vm.swapusage").
func InspectSystemSwapMB() int64 {
	raw, err := unix.SysctlRaw("vm.swapusage")
	if err != nil {
		return 0
	}
	_, _, usedBytes, ok := ParseDarwinSwapUsageBytes(raw)
	if !ok {
		return 0
	}
	return int64(usedBytes / (1024 * 1024))
}
