package sysproc

import (
	"encoding/binary"
	"os"
	"runtime"
	"testing"
)

func TestParseDarwinRusageV4AndSwapUsageBytes(t *testing.T) {
	// Test rusage_info_v4 offset 64 (ri_resident_size) and offset 72 (ri_phys_footprint).
	var rusageBuf [296]byte
	binary.LittleEndian.PutUint64(rusageBuf[64:72], 128*1024*1024)
	binary.LittleEndian.PutUint64(rusageBuf[72:80], 512*1024*1024)
	res, phys, ok := ParseDarwinRusageV4Bytes(rusageBuf[:])
	if !ok || res != 128*1024*1024 || phys != 512*1024*1024 {
		t.Fatalf("ParseDarwinRusageV4Bytes = (%d, %d, %v)", res, phys, ok)
	}
	if _, _, ok := ParseDarwinRusageV4Bytes(rusageBuf[:40]); ok {
		t.Fatal("expected short rusage buffer to return ok=false")
	}

	// Test xsw_usage 32-byte layout: offset 0 total, offset 8 avail, offset 16 used.
	var swapBuf [32]byte
	binary.LittleEndian.PutUint64(swapBuf[0:8], 8192*1024*1024)
	binary.LittleEndian.PutUint64(swapBuf[8:16], 3072*1024*1024)
	binary.LittleEndian.PutUint64(swapBuf[16:24], 5120*1024*1024)
	total, avail, used, ok := ParseDarwinSwapUsageBytes(swapBuf[:])
	if !ok || total != 8192*1024*1024 || avail != 3072*1024*1024 || used != 5120*1024*1024 {
		t.Fatalf("ParseDarwinSwapUsageBytes = (%d, %d, %d, %v)", total, avail, used, ok)
	}
	if _, _, _, ok := ParseDarwinSwapUsageBytes(swapBuf[:16]); ok {
		t.Fatal("expected short swap buffer to return ok=false")
	}
}

func TestParseLinuxProcParsers(t *testing.T) {
	statusSample := "Name:\tpython3\nVmSize:\t500000 kB\nVmRSS:\t102400 kB\nVmSwap:\t204800 kB\n"
	if got := ParseLinuxProcStatusFootprintKB(statusSample); got != 307200 {
		t.Fatalf("ParseLinuxProcStatusFootprintKB = %d, want 307200", got)
	}

	meminfoSample := "MemTotal: 16384000 kB\nSwapTotal: 8388608 kB\nSwapFree: 3145728 kB\n"
	if got := ParseLinuxMemInfoSwapUsedMB(meminfoSample); got != 5120 {
		t.Fatalf("ParseLinuxMemInfoSwapUsedMB = %d, want 5120", got)
	}
}

func TestCollectProcessTreeCapturesSetsidGrandchildrenAndExcludesSelfPGID(t *testing.T) {
	records := []procRecord{
		{pid: 50, ppid: 1, pgid: 50},    // hived (selfPGID = 50)
		{pid: 200, ppid: 50, pgid: 200}, // root turn process (Setpgid: true)
		{pid: 201, ppid: 200, pgid: 200},
		{pid: 202, ppid: 201, pgid: 202}, // grandchild called setsid/setpgid -> new PGID 202
		{pid: 203, ppid: 1, pgid: 202},   // great-grandchild reparented to pid 1 but still in PGID 202!
		{pid: 300, ppid: 50, pgid: 50},   // sibling in hived PGID (must NOT be touched)
		{pid: 400, ppid: 1, pgid: 400},   // unrelated process
	}

	tree, _ := collectProcessTreeFromRecords(records, 200, 50)
	wantPIDs := []int{200, 201, 202, 203}
	if len(tree.PIDs) != len(wantPIDs) {
		t.Fatalf("tree.PIDs = %v, want %v", tree.PIDs, wantPIDs)
	}
	for i, w := range wantPIDs {
		if tree.PIDs[i] != w {
			t.Fatalf("tree.PIDs[%d] = %d, want %d (full=%v)", i, tree.PIDs[i], w, tree.PIDs)
		}
	}
	wantPGIDs := []int{200, 202}
	if len(tree.PGIDs) != len(wantPGIDs) {
		t.Fatalf("tree.PGIDs = %v, want %v", tree.PGIDs, wantPGIDs)
	}
	for i, w := range wantPGIDs {
		if tree.PGIDs[i] != w {
			t.Fatalf("tree.PGIDs[%d] = %d, want %d (full=%v)", i, tree.PGIDs[i], w, tree.PGIDs)
		}
	}
}

func TestNativeProbesOnCurrentHost(t *testing.T) {
	pid := os.Getpid()
	tree := CollectDescendantTree(pid)
	foundSelf := false
	for _, p := range tree.PIDs {
		if p == pid {
			foundSelf = true
			break
		}
	}
	if !foundSelf {
		t.Fatalf("CollectDescendantTree(%d) did not include self: %+v", pid, tree)
	}

	fpMB := InspectProcessTreeFootprintMB(pid)
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		if fpMB <= 0 {
			t.Fatalf("expected InspectProcessTreeFootprintMB(%d) > 0 on %s, got %d", pid, runtime.GOOS, fpMB)
		}
	}
	swapMB := InspectSystemSwapMB()
	if swapMB < 0 {
		t.Fatalf("expected InspectSystemSwapMB() >= 0, got %d", swapMB)
	}
	freeGB := InspectFreeDiskGB(os.TempDir())
	if freeGB <= 0 {
		t.Fatalf("expected InspectFreeDiskGB(os.TempDir()) > 0, got %v", freeGB)
	}
}
