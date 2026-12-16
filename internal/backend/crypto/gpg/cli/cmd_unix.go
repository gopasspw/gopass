//go:build !windows

package cli

import (
	"os"
	"os/exec"
	"time"
)

const cmdWaitDelay = 2 * time.Second

// configureCmdCancel asks timed-out or canceled gpg subprocesses to exit
// gracefully with SIGINT before falling back to SIGKILL after cmdWaitDelay,
// avoiding orphaned pinentry prompts and stale GPG lockfiles.
func configureCmdCancel(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}

		return cmd.Process.Signal(os.Interrupt)
	}
	cmd.WaitDelay = cmdWaitDelay
}
