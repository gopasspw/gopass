//go:build !windows

package clipboard

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/gopasspw/gopass/pkg/debug"
)

func setDetachedSysProcAttr(cmd *exec.Cmd) {
	// https://groups.google.com/d/msg/golang-nuts/shST-SDqIp4/za4oxEiVtI0J
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
}

func terminatePredecessor(pid int) {
	if pid <= 0 || pid == os.Getpid() {
		return
	}

	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		debug.Log("failed to terminate previous unclip process %d: %s", pid, err)
	}
}
