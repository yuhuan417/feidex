//go:build windows

package dshruntime

import (
	"os/exec"
	"syscall"
)

// createNewProcessGroup keeps console control events aimed at Feidex from
// reaching the launched `dsh web` process.
const createNewProcessGroup = 0x00000200

func detachProcess(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewProcessGroup}
}
