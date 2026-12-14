//go:build !windows

package agent

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

// ensureSocketDir creates socketDir with mode 0o700 if missing, rejects
// symlinks or non-directories, verifies ownership by the current UID, and
// tightens overly permissive modes to 0o700.
func ensureSocketDir(socketDir string) error {
	if err := os.MkdirAll(socketDir, 0o700); err != nil {
		return fmt.Errorf("failed to create socket directory: %w", err)
	}

	info, err := os.Lstat(socketDir)
	if err != nil {
		return fmt.Errorf("failed to stat socket directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("socket directory %q is not a regular directory", socketDir)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("failed to get socket directory system info")
	}
	if stat.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("socket directory owned by wrong user: %d", stat.Uid)
	}

	if info.Mode().Perm() != 0o700 {
		if err := os.Chmod(socketDir, 0o700); err != nil { //nolint:gosec // G302: directory requires 0700 traverse bit
			return fmt.Errorf("failed to tighten socket directory permissions: %w", err)
		}
		info, err = os.Lstat(socketDir)
		if err != nil {
			return fmt.Errorf("failed to re-stat socket directory: %w", err)
		}
		if info.Mode().Perm() != 0o700 {
			return fmt.Errorf("incorrect socket directory permissions: %v", info.Mode().Perm())
		}
	}

	return nil
}

// listenSocket binds a Unix domain socket at socketPath with 0o600 permissions
// already applied before it becomes visible at socketPath, eliminating the
// bind-before-chmod TOCTOU window without mutating process-global umask.
func listenSocket(socketPath string) (net.Listener, os.FileInfo, error) {
	socketDir := filepath.Dir(socketPath)
	if err := ensureSocketDir(socketDir); err != nil {
		return nil, nil, err
	}

	if _, err := os.Lstat(socketPath); err == nil {
		return nil, nil, fmt.Errorf("failed to listen on socket: %s already exists", socketPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("failed to inspect socket path: %w", err)
	}

	var randBytes [4]byte
	if _, err := rand.Read(randBytes[:]); err != nil {
		return nil, nil, fmt.Errorf("failed to generate temporary socket name: %w", err)
	}
	tmpPath := filepath.Join(socketDir, ".s"+hex.EncodeToString(randBytes[:]))

	l, err := net.Listen("unix", tmpPath)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to listen on socket: %w", err)
	}

	if ul, ok := l.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}

	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = l.Close()
		_ = os.Remove(tmpPath)

		return nil, nil, fmt.Errorf("failed to set socket permissions: %w", err)
	}

	if err := publishSocket(tmpPath, socketPath); err != nil {
		_ = l.Close()
		_ = os.Remove(tmpPath)

		return nil, nil, fmt.Errorf("failed to publish socket: %w", err)
	}

	info, err := os.Lstat(socketPath)
	if err != nil {
		_ = l.Close()
		_ = os.Remove(socketPath)

		return nil, nil, fmt.Errorf("failed to stat published socket: %w", err)
	}

	return l, info, nil
}

// publishSocket atomically publishes the 0o600 socket inode at socketPath
// without overwriting an existing socket, falling back to rename only if the
// filesystem does not support hard links.
func publishSocket(tmpPath, socketPath string) error {
	err := os.Link(tmpPath, socketPath)
	if err == nil {
		_ = os.Remove(tmpPath)

		return nil
	}
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EOPNOTSUPP) {
		return os.Rename(tmpPath, socketPath)
	}

	return err
}
