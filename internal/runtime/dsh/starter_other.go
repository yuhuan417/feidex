//go:build !linux

package dshruntime

// wrapDetachedCommand is a no-op where Feidex has no per-unit cgroup to escape.
func wrapDetachedCommand(command string, args []string) (string, []string) {
	return command, args
}
