//go:build windows

package dshruntime

import "os"

func processAlive(pid int) bool {
	return pid > 0
}

func terminateProcess(pid int) {
	if pid <= 0 {
		return
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	_ = process.Kill()
}

func terminateProcessGroup(pid int) {
	terminateProcess(pid)
}

func killProcess(pid int) {
	terminateProcess(pid)
}

func killProcessGroup(pid int) {
	terminateProcess(pid)
}
