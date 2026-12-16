//go:build windows

package updater

import (
	"fmt"
	"os"
	"path/filepath"
)

func canWrite(path string) error {
	return nil
}

// Windows won't allow us to remove the binary that's currently being executed.
// So rename the binary first, move the new binary into place, and restore the
// backup if moving the new binary fails.
//
// See https://stackoverflow.com/a/459860
func replaceBinary(dir, tfn, dest string) error {
	bakFile := filepath.Join(dir, filepath.Base(dest)+".bak")
	// check if the backup file already exists
	if _, err := os.Lstat(bakFile); err == nil {
		// ... then remove it
		_ = os.Remove(bakFile)
	}

	movedOld := false
	if _, err := os.Lstat(dest); err == nil {
		// we can't remove the currently running binary, but should be able to
		// rename it.
		if err := os.Rename(dest, bakFile); err != nil {
			return fmt.Errorf("unable to rename %s to %s: %w", dest, bakFile, err)
		}

		movedOld = true
	}

	if err := os.Rename(tfn, dest); err != nil {
		if movedOld {
			if rbErr := os.Rename(bakFile, dest); rbErr != nil {
				return fmt.Errorf("failed to rename tempfile %s to %s (%w) and rollback from %s failed: %w", tfn, dest, err, bakFile, rbErr)
			}
		}

		return fmt.Errorf("failed to rename tempfile %s to %s: %w", tfn, dest, err)
	}

	return nil
}
