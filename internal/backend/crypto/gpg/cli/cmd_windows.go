//go:build windows

package cli

import (
	"os/exec"
	"time"
)

const cmdWaitDelay = 2 * time.Second

func configureCmdCancel(cmd *exec.Cmd) {
	cmd.WaitDelay = cmdWaitDelay
}
