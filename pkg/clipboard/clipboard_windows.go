//go:build windows

package clipboard

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/gopasspw/gopass/pkg/debug"
	"golang.org/x/sys/windows"
)

func setDetachedSysProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS,
	}
}

func terminatePredecessor(pid int) {
	if pid <= 0 || pid == os.Getpid() {
		return
	}

	proc, err := os.FindProcess(pid)
	if err != nil {
		debug.Log("failed to find previous unclip process %d: %s", pid, err)

		return
	}
	defer func() {
		_ = proc.Release()
	}()

	if err := proc.Kill(); err != nil {
		debug.Log("failed to terminate previous unclip process %d: %s", pid, err)
	}
}
