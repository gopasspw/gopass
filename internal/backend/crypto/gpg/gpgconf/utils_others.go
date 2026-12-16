//go:build !linux && !windows

package gpgconf

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

func TTY() string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "/usr/bin/tty")
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(out))
}

func Umask(mask int) int {
	return syscall.Umask(mask)
}
