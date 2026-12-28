//go:build windows

package ptyhost

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

const (
	winExtendedStartupInfoPresent     = 0x00080000
	winCreateUnicodeEnvironment       = 0x00000400
	winProcThreadAttributePseudoCon   = 0x00020016
	winInfinite                       = 0xFFFFFFFF
)

var (
	k32                             = syscall.NewLazyDLL("kernel32.dll")
	procCreatePseudoConsole         = k32.NewProc("CreatePseudoConsole")
	procResizePseudoConsole         = k32.NewProc("ResizePseudoConsole")
	procClosePseudoConsole          = k32.NewProc("ClosePseudoConsole")
	procInitProcThreadAttrList      = k32.NewProc("InitializeProcThreadAttributeList")
	procUpdateProcThreadAttr        = k32.NewProc("UpdateProcThreadAttribute")
	procDeleteProcThreadAttrList    = k32.NewProc("DeleteProcThreadAttributeList")
	procCreateProcessW              = k32.NewProc("CreateProcessW")
)

type winStartupInfoEx struct {
	StartupInfo   syscall.StartupInfo
	AttributeList uintptr
}

type nativePTY struct {
	hpc    syscall.Handle
	inW    *os.File
	outR   *os.File
	proc   syscall.Handle
	thread syscall.Handle
	pid    int
}

func packCoord(cols, rows int) uintptr {
	if cols <= 0 {
		cols = 100
	}
	if rows <= 0 {
		rows = 30
	}
	return uintptr(uint32(uint16(cols)) | (uint32(uint16(rows)) << 16))
}

func buildWinCommandLine(argv []string) string {
	var parts []string
	for _, a := range argv {
		parts = append(parts, syscall.EscapeArg(a))
	}
	return strings.Join(parts, " ")
}

func buildWinEnvBlock(env []string) []uint16 {
	if len(env) == 0 {
		return nil
	}
	var block []uint16
	for _, kv := range env {
		block = append(block, utf16.Encode([]rune(kv))...)
		block = append(block, 0)
	}
	block = append(block, 0)
	return block
}

func startNativePTY(argv []string, workDir string, env []string, cols, rows int) (*nativePTY, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("empty PTY command")
	}
	binPath, err := exec.LookPath(argv[0])
	if err != nil {
		return nil, fmt.Errorf("找不到可执行文件 %q: %w", argv[0], err)
	}
	if err := procCreatePseudoConsole.Find(); err != nil {
		return nil, fmt.Errorf("当前 Windows 版本不支持 ConPTY API: %w", err)
	}

	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = inR.Close()
		_ = inW.Close()
		return nil, err
	}

	var hpc syscall.Handle
	r1, _, callErr := procCreatePseudoConsole.Call(
		packCoord(cols, rows),
		inR.Fd(),
		outW.Fd(),
		0,
		uintptr(unsafe.Pointer(&hpc)),
	)
	_ = inR.Close()
	_ = outW.Close()
	if r1 != 0 {
		_ = inW.Close()
		_ = outR.Close()
		return nil, fmt.Errorf("CreatePseudoConsole failed (hr=0x%x): %v", r1, callErr)
	}

	var attrSize uintptr
	_, _, _ = procInitProcThreadAttrList.Call(0, 1, 0, uintptr(unsafe.Pointer(&attrSize)))
	attrBuf := make([]byte, attrSize)
	attrPtr := uintptr(unsafe.Pointer(&attrBuf[0]))
	ok, _, err := procInitProcThreadAttrList.Call(attrPtr, 1, 0, uintptr(unsafe.Pointer(&attrSize)))
	if ok == 0 {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hpc))
		_ = inW.Close()
		_ = outR.Close()
		return nil, fmt.Errorf("InitializeProcThreadAttributeList: %w", err)
	}
	defer procDeleteProcThreadAttrList.Call(attrPtr)

	ok, _, err = procUpdateProcThreadAttr.Call(
		attrPtr,
		0,
		winProcThreadAttributePseudoCon,
		uintptr(hpc),
		unsafe.Sizeof(hpc),
		0,
		0,
	)
	if ok == 0 {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hpc))
		_ = inW.Close()
		_ = outR.Close()
		return nil, fmt.Errorf("UpdateProcThreadAttribute: %w", err)
	}

	var siEx winStartupInfoEx
	siEx.StartupInfo.Cb = uint32(unsafe.Sizeof(siEx))
	siEx.AttributeList = attrPtr

	fullArgv := append([]string{binPath}, argv[1:]...)
	cmdLine, err := syscall.UTF16PtrFromString(buildWinCommandLine(fullArgv))
	if err != nil {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hpc))
		_ = inW.Close()
		_ = outR.Close()
		return nil, err
	}
	var dirPtr *uint16
	if workDir != "" {
		dirPtr, _ = syscall.UTF16PtrFromString(workDir)
	}
	var envPtr uintptr
	flags := uint32(winExtendedStartupInfoPresent)
	if envBlock := buildWinEnvBlock(env); len(envBlock) > 0 {
		envPtr = uintptr(unsafe.Pointer(&envBlock[0]))
		flags |= winCreateUnicodeEnvironment
	}

	var pi syscall.ProcessInformation
	ok, _, err = procCreateProcessW.Call(
		0,
		uintptr(unsafe.Pointer(cmdLine)),
		0,
		0,
		0,
		uintptr(flags),
		envPtr,
		uintptr(unsafe.Pointer(dirPtr)),
		uintptr(unsafe.Pointer(&siEx)),
		uintptr(unsafe.Pointer(&pi)),
	)
	if ok == 0 {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hpc))
		_ = inW.Close()
		_ = outR.Close()
		return nil, fmt.Errorf("CreateProcessW ConPTY: %w", err)
	}

	return &nativePTY{
		hpc:    hpc,
		inW:    inW,
		outR:   outR,
		proc:   pi.Process,
		thread: pi.Thread,
		pid:    int(pi.ProcessId),
	}, nil
}

func (p *nativePTY) Read(b []byte) (int, error) {
	return p.outR.Read(b)
}

func (p *nativePTY) Write(b []byte) (int, error) {
	return p.inW.Write(b)
}

func (p *nativePTY) Resize(cols, rows int) error {
	r1, _, err := procResizePseudoConsole.Call(uintptr(p.hpc), packCoord(cols, rows))
	if r1 != 0 {
		return fmt.Errorf("ResizePseudoConsole (hr=0x%x): %v", r1, err)
	}
	return nil
}

func (p *nativePTY) Wait() error {
	_, err := syscall.WaitForSingleObject(p.proc, winInfinite)
	return err
}

func (p *nativePTY) PID() int {
	return p.pid
}

func (p *nativePTY) Close() error {
	if p.hpc != 0 {
		_, _, _ = procClosePseudoConsole.Call(uintptr(p.hpc))
		p.hpc = 0
	}
	if p.proc != 0 {
		_ = syscall.TerminateProcess(p.proc, 0)
		_ = syscall.CloseHandle(p.proc)
		p.proc = 0
	}
	if p.thread != 0 {
		_ = syscall.CloseHandle(p.thread)
		p.thread = 0
	}
	if p.inW != nil {
		_ = p.inW.Close()
	}
	if p.outR != nil {
		_ = p.outR.Close()
	}
	return nil
}
