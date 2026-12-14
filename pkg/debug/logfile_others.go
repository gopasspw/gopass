//go:build !unix

package debug

import (
	"fmt"
	"io/fs"
	"os"
)

const openFlags = 0

func checkLogFilePath(name string) error {
	lfi, err := os.Lstat(name)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}

		return err
	}
	if lfi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("debug log %q is a symlink", name)
	}
	if !lfi.Mode().IsRegular() {
		return fmt.Errorf("debug log %q is not a regular file", name)
	}

	return nil
}

func restrictToUser(*os.File, fs.FileInfo) error {
	return nil
}
