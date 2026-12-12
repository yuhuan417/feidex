//go:build !windows

package dshruntime

import (
	"os/exec"
	"syscall"
)

// detachProcess puts the launched `dsh web` in its own session so it survives
// a Feidex restart or shutdown, matching the fact that the DSH runtime owns its
// own lifetime.
func detachProcess(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
