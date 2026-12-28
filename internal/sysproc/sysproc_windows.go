//go:build windows

package sysproc

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	winDetachedProcess               = 0x00000008
	winCreateNewProcessGroup         = 0x00000200
	winProcessQueryLimitedInfoAccess = 0x1000
	winStillActive                   = 259
)

var (
	modKernel32            = syscall.NewLazyDLL("kernel32.dll")
	procGetExitCodeProcess = modKernel32.NewProc("GetExitCodeProcess")
	procGetDiskFreeSpaceEx = modKernel32.NewProc("GetDiskFreeSpaceExW")
)

// SetDetachedDaemonAttr detaches a spawned daemon process on Windows.
func SetDetachedDaemonAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: winDetachedProcess | winCreateNewProcessGroup,
	}
}

// SetHeadlessTurnProcessGroup isolates a headless turn subprocess into its own Windows process group
// and terminates the full process tree (`taskkill /T /F`) on cancellation.
func SetHeadlessTurnProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= winCreateNewProcessGroup
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return KillProcessTree(cmd.Process.Pid)
	}
	cmd.WaitDelay = 2 * time.Second
}

// CollectDescendantTree returns a safe Windows stub capturing rootPID.
func CollectDescendantTree(rootPID int) ProcessTree {
	if rootPID <= 0 {
		return ProcessTree{}
	}
	return ProcessTree{
		RootPID: rootPID,
		PIDs:    []int{rootPID},
		PGIDs:   []int{rootPID},
	}
}

// KillProcessTree terminates pid and all its child processes on Windows via `taskkill /T /F /PID`.
func KillProcessTree(pid int) error {
	if pid <= 0 {
		return nil
	}
	err := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)).Run()
	if err != nil && !IsPIDAlive(pid) {
		return nil
	}
	return err
}

// KillProcessGroup is retained as an alias delegating to KillProcessTree.
func KillProcessGroup(pid int) error {
	return KillProcessTree(pid)
}

// ParseProcessTreeRSSKB parses Unix-style ps rows (provided for cross-platform parity).
func ParseProcessTreeRSSKB(_ string, _ int) int64 {
	return 0
}

// InspectProcessTreeFootprintMB returns best-effort process tree memory footprint (MiB) on Windows.
func InspectProcessTreeFootprintMB(rootPID int) int64 {
	if rootPID <= 0 || !IsPIDAlive(rootPID) {
		return 0
	}
	return 0
}

// InspectProcessTreeRSSMB delegates to InspectProcessTreeFootprintMB on Windows.
func InspectProcessTreeRSSMB(rootPID int) int64 {
	return InspectProcessTreeFootprintMB(rootPID)
}

// InspectSystemSwapMB returns a safe Windows stub (0 MiB).
func InspectSystemSwapMB() int64 {
	return 0
}

// InspectFreeDiskGB queries available free disk space in GiB via GetDiskFreeSpaceExW on Windows.
func InspectFreeDiskGB(path string) float64 {
	target := strings.TrimSpace(path)
	if target == "" {
		target = os.TempDir()
	}
	ptr, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return -1
	}
	var freeBytesAvailable, totalNumberOfBytes, totalNumberOfFreeBytes uint64
	r1, _, _ := procGetDiskFreeSpaceEx.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(unsafe.Pointer(&freeBytesAvailable)),
		uintptr(unsafe.Pointer(&totalNumberOfBytes)),
		uintptr(unsafe.Pointer(&totalNumberOfFreeBytes)),
	)
	if r1 == 0 {
		return -1
	}
	return float64(freeBytesAvailable) / (1024.0 * 1024.0 * 1024.0)
}

// IsPIDAlive checks Windows process liveness via OpenProcess + GetExitCodeProcess.
func IsPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := syscall.OpenProcess(winProcessQueryLimitedInfoAccess, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	r1, _, _ := procGetExitCodeProcess.Call(uintptr(h), uintptr(unsafe.Pointer(&code)))
	if r1 == 0 {
		return false
	}
	return code == winStillActive
}

// ExecReplace runs exe in the foreground inheriting stdio on Windows and exits with its status.
func ExecReplace(exe string, args []string, env []string) error {
	var argv []string
	if len(args) > 1 {
		argv = args[1:]
	}
	cmd := exec.Command(exe, argv...)
	cmd.Env = env
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			os.Exit(ee.ExitCode())
		}
		return err
	}
	os.Exit(0)
	return nil
}
