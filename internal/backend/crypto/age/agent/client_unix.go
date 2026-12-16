//go:build !windows

package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func (c *Client) checkSocketSecurity() error {
	socketDir := filepath.Dir(c.socketPath)
	dirInfo, err := os.Lstat(socketDir)
	if err != nil {
		return fmt.Errorf("failed to stat socket directory: %w", err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return fmt.Errorf("socket directory is not a regular directory")
	}
	if dirInfo.Mode().Perm() != 0o700 {
		return fmt.Errorf("incorrect socket directory permissions: %v", dirInfo.Mode().Perm())
	}
	dirStat, ok := dirInfo.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("failed to get socket directory system info")
	}
	if dirStat.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("socket directory owned by wrong user: %d", dirStat.Uid)
	}

	info, err := os.Lstat(c.socketPath)
	if err != nil {
		return fmt.Errorf("failed to stat socket: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("socket path must not be a symlink")
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("socket path is not a unix socket")
	}

	// Check socket permissions.
	if info.Mode().Perm() != 0o600 {
		return fmt.Errorf("incorrect socket permissions: %v", info.Mode().Perm())
	}

	// Check socket ownership.
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("failed to get socket system info")
	}

	if stat.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("socket owned by wrong user: %d", stat.Uid)
	}

	return nil
}
