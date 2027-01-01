//go:build windows

package ptyhost

import "os/exec"

func isProcessAlive(pid uint32) bool {
	return pid != 0
}

func configureDetachedHostCmd(_ *exec.Cmd) {}
