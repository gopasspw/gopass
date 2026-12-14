//go:build !windows

package updater

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func canWrite(path string) error {
	return unix.Access(path, unix.W_OK) //nolint:wrapcheck
}

func replaceBinary(_, tfn, dest string) error {
	if err := os.Rename(tfn, dest); err != nil {
		return fmt.Errorf("failed to rename tempfile %s to %s: %w", tfn, dest, err)
	}

	return nil
}
