//go:build unix

package debug

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// openFlags refuses a symlink and keeps a pipe without a reader from blocking.
const openFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

func checkLogFilePath(string) error {
	return nil
}

// restrictToUser rejects a file owned by another user and removes any group
// and other permissions from the user's own file.
func restrictToUser(f *os.File, fi fs.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("can not determine the file owner")
	}

	if uid := os.Geteuid(); int(st.Uid) != uid {
		return fmt.Errorf("file is owned by uid %d, not by the current user (uid %d)", st.Uid, uid)
	}

	if fi.Mode().Perm()&0o077 == 0 {
		return nil
	}

	return f.Chmod(0o600)
}
