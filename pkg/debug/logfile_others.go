//go:build !unix

package debug

import (
	"io/fs"
	"os"
)

const openFlags = 0

func restrictToUser(*os.File, fs.FileInfo) error {
	return nil
}
