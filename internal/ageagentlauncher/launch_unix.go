//go:build !windows

package ageagentlauncher

import (
	"context"
	"os"
	"syscall"
)

func launch(_ context.Context) error {
	exe, err := resolveExecutable()
	if err != nil {
		return err
	}

	cmd := execCommand(exe, "age", "agent", "start")
	cmd.Env = filteredAgentEnv(os.Environ())
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}

	if err := cmd.Start(); err != nil {
		return err
	}
	reapChild(cmd)

	return nil
}
