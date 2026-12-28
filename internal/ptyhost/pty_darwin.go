//go:build darwin

package ptyhost

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

const (
	darwinTIOCPTYGRANT = 0x20007454
	darwinTIOCPTYUNLK  = 0x20007452
	darwinTIOCPTYGNAME = 0x40807453
)

type unixWinsize struct {
	Row    uint16
	Col    uint16
	Xpixel uint16
	Ypixel uint16
}

type nativePTY struct {
	master *os.File
	cmd    *exec.Cmd
}

func startNativePTY(argv []string, workDir string, env []string, cols, rows int) (*nativePTY, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("empty PTY command")
	}
	binPath, err := exec.LookPath(argv[0])
	if err != nil {
		return nil, fmt.Errorf("找不到可执行文件 %q: %w", argv[0], err)
	}

	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open /dev/ptmx: %w", err)
	}
	cleanupMaster := true
	defer func() {
		if cleanupMaster {
			_ = master.Close()
		}
	}()

	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), darwinTIOCPTYGRANT, 0); errno != 0 {
		return nil, fmt.Errorf("TIOCPTYGRANT: %w", errno)
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), darwinTIOCPTYUNLK, 0); errno != 0 {
		return nil, fmt.Errorf("TIOCPTYUNLK: %w", errno)
	}
	var nameBuf [128]byte
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), darwinTIOCPTYGNAME, uintptr(unsafe.Pointer(&nameBuf[0]))); errno != 0 {
		return nil, fmt.Errorf("TIOCPTYGNAME: %w", errno)
	}
	nul := bytes.IndexByte(nameBuf[:], 0)
	if nul < 0 {
		nul = len(nameBuf)
	}
	slaveName := string(nameBuf[:nul])

	slave, err := os.OpenFile(slaveName, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, fmt.Errorf("open slave %s: %w", slaveName, err)
	}
	defer slave.Close()

	if cols <= 0 {
		cols = 100
	}
	if rows <= 0 {
		rows = 30
	}
	ws := unixWinsize{Row: uint16(rows), Col: uint16(cols)}
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))

	cmd := exec.Command(binPath, argv[1:]...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Env = env
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
		Ctty:    0,
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start PTY child %q: %w", argv[0], err)
	}
	cleanupMaster = false
	return &nativePTY{master: master, cmd: cmd}, nil
}

func (p *nativePTY) Read(b []byte) (int, error) {
	return p.master.Read(b)
}

func (p *nativePTY) Write(b []byte) (int, error) {
	return p.master.Write(b)
}

func (p *nativePTY) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return nil
	}
	ws := unixWinsize{Row: uint16(rows), Col: uint16(cols)}
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, p.master.Fd(), syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
	if errno != 0 {
		return errno
	}
	return nil
}

func (p *nativePTY) Wait() error {
	return p.cmd.Wait()
}

func (p *nativePTY) PID() int {
	if p.cmd != nil && p.cmd.Process != nil {
		return p.cmd.Process.Pid
	}
	return 0
}

func (p *nativePTY) Close() error {
	if p.cmd != nil && p.cmd.Process != nil {
		_ = p.cmd.Process.Signal(syscall.SIGHUP)
		_ = p.cmd.Process.Kill()
	}
	if p.master != nil {
		return p.master.Close()
	}
	return io.EOF
}
