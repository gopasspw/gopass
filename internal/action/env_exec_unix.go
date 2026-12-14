//go:build !windows

package action

import (
	"fmt"
	"os/exec"
	"syscall"
)

// execReplace replaces the current gopass process with the given command using
// syscall.Exec. The replaced process's own /proc/<pid>/environ (and ps eww on
// macOS) still contains the injected variables; use --stdin or --file to keep
// secret values out of process environments altogether.
// env is deduplicated with last-wins semantics before calling syscall.Exec.
func execReplace(args []string, env []string) error {
	path, err := exec.LookPath(args[0])
	if err != nil {
		return fmt.Errorf("command %q not found: %w", args[0], err)
	}

	return syscall.Exec(path, args, mergeEnv(nil, env))
}
