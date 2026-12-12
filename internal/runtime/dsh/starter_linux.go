//go:build linux

package dshruntime

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// wrapDetachedCommand launches the backend through a transient systemd user
// scope when possible. A plain child would stay in Feidex's service cgroup, so
// `systemctl stop/restart feidex` would kill a long-running `dsh web` together
// with its active turns. The extra scope gives the backend its own lifecycle.
func wrapDetachedCommand(command string, args []string) (string, []string) {
	runner, err := exec.LookPath("systemd-run")
	if err != nil {
		return command, args
	}
	runtimeDir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR"))
	if runtimeDir == "" {
		return command, args
	}
	if _, err := os.Stat(filepath.Join(runtimeDir, "systemd", "private")); err != nil {
		return command, args
	}
	unit := fmt.Sprintf("feidex-dsh-web-%d-%d", os.Getpid(), time.Now().UnixNano())
	wrapped := []string{
		"--user",
		"--scope",
		"--quiet",
		"--collect",
		"--unit=" + unit,
		"--",
		command,
	}
	wrapped = append(wrapped, args...)
	return runner, wrapped
}
