// Package fsutil provides some common file system utilities
// for gopass. It is used to handle file paths, directories, and files.
package fsutil

import (
	"bufio"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/debug"
)

var reCleanFilename = regexp.MustCompile(`[^\w\d@.-]`)

// CleanFilename strips all possibly suspicious characters from a filename.
// WARNING: NOT suitable for pathnames as slashes will be stripped as well!
func CleanFilename(in string) string {
	return strings.Trim(reCleanFilename.ReplaceAllString(in, "_"), "_ ")
}

// ExpandHomedir expands the tilde to the users home dir (if present).
func ExpandHomedir(path string) string {
	if len(path) > 1 && path[:2] == "~/" {
		dir := filepath.Clean(appdir.UserHome() + path[1:])
		debug.V(1).Log("Expanding %s to %s", path, dir)

		return dir
	}

	debug.V(2).Log("No tilde found in %s", path)

	return path
}

// CleanPath resolves common aliases in a path and cleans it as much as possible.
// It expands the tilde to the user's home directory and resolves relative paths.
func CleanPath(path string) string {
	// Replace ~ with GOPASS_HOMEDIR if set (mainly for testing and experiments),
	// otherwise replace ~ with user's homedir if set. We expect any reference
	// to the user's homedir to be replaced with one of these two values.
	if len(path) > 1 && path[:2] == "~/" {
		if hd := os.Getenv("GOPASS_HOMEDIR"); hd != "" {
			return filepath.Clean(hd + path[1:])
		}

		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Clean(home + path[1:])
		}
	}

	if p, err := filepath.Abs(path); err == nil && !strings.HasPrefix(path, "~") {
		return p
	}

	return filepath.Clean(path)
}

// ShrinkPath replaces the leading home directory in path with a tilde (~).
// If GOPASS_HOMEDIR is set it is used as the home directory reference; otherwise
// os.UserHomeDir is consulted. This makes paths portable across machines when
// stored in config files that are shared/synced across platforms.
func ShrinkPath(path string) string {
	if hd := os.Getenv("GOPASS_HOMEDIR"); hd != "" {
		if rel, err := filepath.Rel(hd, path); err == nil && !strings.HasPrefix(rel, "..") {
			return "~/" + filepath.ToSlash(rel)
		}

		return path
	}

	if home, err := os.UserHomeDir(); err == nil {
		if rel, err := filepath.Rel(home, path); err == nil && !strings.HasPrefix(rel, "..") {
			return "~/" + filepath.ToSlash(rel)
		}
	}

	return path
}

// IsDir checks if a certain path exists and is a directory.
func IsDir(path string) bool {
	fi, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			// not found
			return false
		}

		debug.Log("failed to check dir %s: %s\n", path, err)

		return false
	}

	return fi.IsDir()
}

// IsFile checks if a certain path is actually a file.
func IsFile(path string) bool {
	fi, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			// not found
			return false
		}

		debug.Log("failed to check file %s: %s\n", path, err)

		return false
	}

	return fi.Mode().IsRegular()
}

// IsNonEmptyFile checks if a certain path is a regular file and
// non-zero in size.
func IsNonEmptyFile(path string) bool {
	fi, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			// not found
			return false
		}

		debug.Log("failed to check file %s: %s\n", path, err)

		return false
	}

	if !fi.Mode().IsRegular() {
		return false
	}

	return fi.Size() > 0
}

// IsEmptyDir checks if a certain path is an empty directory.
func IsEmptyDir(path string) (bool, error) {
	empty := true

	if err := filepath.Walk(path, func(fp string, fi os.FileInfo, ferr error) error {
		if ferr != nil {
			if fp != path && errors.Is(ferr, os.ErrNotExist) {
				// Ignore transient entries (e.g. .git/objects/maintenance.lock)
				// that disappear concurrently during the walk.
				return nil
			}

			return ferr
		}
		if fp != path && fi.IsDir() && (fi.Name() == "." || fi.Name() == "..") {
			return filepath.SkipDir
		}
		if !fi.IsDir() {
			empty = false

			return filepath.SkipAll
		}

		return nil
	}); err != nil {
		return false, fmt.Errorf("failed to walk %s: %w", path, err)
	}

	return empty, nil
}

// Shred overwrites the given regular file with random data and deletes it.
// The file is overwritten `runs` times (minimum 1). The last run is with zeros.
// Symlinks and non-regular files are rejected so symlink targets are never
// overwritten.
//
// Security note (ADR A-08): Overwrite-before-delete is unreliable on modern
// storage media and filesystems — including SSDs with wear levelling,
// journaling filesystems (ext4, NTFS, HFS+), copy-on-write filesystems
// (ZFS, Btrfs, APFS), and network filesystems — where writes may land on
// different physical blocks or remain in snapshots/journals. Shred is provided
// as best-effort defense-in-depth only and is NOT a guaranteed secure-deletion
// mechanism.
func Shred(path string, runs int) error {
	if runs < 1 {
		return fmt.Errorf("shred runs must be at least 1, got %d", runs)
	}

	lfi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("failed to stat file %q: %w", path, err)
	}
	if lfi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to shred symlink %q", path)
	}
	if !lfi.Mode().IsRegular() {
		return fmt.Errorf("refusing to shred non-regular file %q", path)
	}

	fh, err := os.OpenFile(path, os.O_WRONLY|openNoFollow, 0o600)
	if err != nil {
		return fmt.Errorf("failed to open file %q: %w", path, err)
	}

	// ignore the error. this is only taking effect if we error out.
	defer func() {
		_ = fh.Close()
	}()

	fi, err := fh.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat file %q: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("refusing to shred non-regular file %q", path)
	}
	if !os.SameFile(lfi, fi) {
		return fmt.Errorf("file %q changed while opening for shred", path)
	}

	flen := fi.Size()

	// overwrite using pseudo-random data n-1 times and
	// use zeros in the last iteration
	bufFn := func() []byte {
		buf := make([]byte, 1024)
		_, _ = rand.Read(buf)

		return buf
	}

	for i := range runs {
		if i >= runs-1 {
			bufFn = func() []byte {
				return make([]byte, 1024)
			}
		}

		if _, err := fh.Seek(0, 0); err != nil {
			return fmt.Errorf("failed to seek to 0,0: %w", err)
		}

		var written int64

		for written < flen {
			buf := bufFn()

			n, err := fh.Write(buf[0:min(flen-written, int64(len(buf)))])
			if err != nil {
				if !errors.Is(err, io.EOF) {
					return fmt.Errorf("failed to write to file: %w", err)
				}
				// end of file, should not happen
				break
			}

			written += int64(n)
		}
		// if we fail to sync the written blocks to disk it'd be pointless
		// do any further loops
		if err := fh.Sync(); err != nil {
			return fmt.Errorf("failed to sync to disk: %w", err)
		}
	}

	if err := fh.Close(); err != nil {
		return fmt.Errorf("failed to close file after writing: %w", err)
	}

	if err := os.Remove(path); err != nil {
		return fmt.Errorf("failed to remove %s: %w", path, err)
	}

	return nil
}

// FileContains searches the given file for the search string and returns true
// iff it's an exact (substring) match.
func FileContains(path, needle string) bool {
	fh, err := os.Open(path)
	if err != nil {
		debug.Log("failed to open %q for reading: %s", path, err)

		return false
	}

	defer func() {
		_ = fh.Close()
	}()

	s := bufio.NewScanner(fh)
	s.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for s.Scan() {
		if strings.Contains(s.Text(), needle) {
			return true
		}
	}
	if err := s.Err(); err != nil {
		debug.Log("failed to scan %q: %s", path, err)
	}

	return false
}

// CopyFile copies a file from src to dst. Permissions will be preserved. It is expected to
// fail if the destination does exist but is not writeable, or if the destination is a symlink.
func CopyFile(from, to string) error {
	rdr, err := os.Open(from)
	if err != nil {
		return fmt.Errorf("failed to open file %q for reading: %w", from, err)
	}
	defer func() {
		_ = rdr.Close()
	}()

	rdrStat, err := rdr.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat open file %q: %w", from, err)
	}

	if lfi, err := os.Lstat(to); err == nil && lfi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to copy through symlink %q", to)
	}

	perm := rdrStat.Mode().Perm()
	wrt, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|openNoFollow, perm)
	if err != nil {
		return fmt.Errorf("failed to open file %q for writing: %w", to, err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = wrt.Close()
		}
	}()

	n, err := io.Copy(wrt, rdr)
	if err != nil {
		return fmt.Errorf("failed to copy content of %q to %q: %w", from, to, err)
	}

	debug.Log("copied %d bytes from %q to %q", n, from, to)

	// sync permission on the open fd, applies in case the destination did exist with different perms
	if err := wrt.Chmod(perm); err != nil {
		return fmt.Errorf("failed to sync permissions to %q: %w", to, err)
	}

	closed = true
	if err := wrt.Close(); err != nil {
		return fmt.Errorf("failed to close %q: %w", to, err)
	}

	return nil
}

// CopyFileForce copies a file from src to dst. Permissions will be preserved. The destination
// (including dangling symlinks) is removed before copying to avoid permission issues.
func CopyFileForce(from, to string) error {
	if fi, err := os.Lstat(to); err == nil {
		if fi.Mode().IsRegular() || fi.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(to); err != nil {
				return fmt.Errorf("failed to remove %q: %w", to, err)
			}
		}
	}

	return CopyFile(from, to)
}

// WritePrivateFile writes data to path so that only the current user can read
// it. An existing regular file is replaced by a new file with mode 0600, which
// drops its previous mode, owner and hard links. WritePrivateFile returns an
// error if path is a symbolic link to a file or directory. It writes in place
// to any other existing target, such as a pipe or a terminal.
func WritePrivateFile(path string, data []byte) error {
	fi, err := os.Lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("failed to stat %q: %w", path, err)
	}

	if err == nil && !fi.Mode().IsRegular() {
		if ti, err := os.Stat(path); err != nil || ti.Mode().IsRegular() || ti.IsDir() {
			return fmt.Errorf("%q is a symbolic link or a directory, not writing to it", path)
		}

		fh, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return fmt.Errorf("failed to open %q for writing: %w", path, err)
		}

		return writeAndClose(fh, data, false)
	}

	// os.CreateTemp creates the file exclusively with mode 0600.
	fh, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("failed to create a temporary file for %q: %w", path, err)
	}

	if err := writeAndClose(fh, data, true); err != nil {
		_ = os.Remove(fh.Name())

		return err
	}

	if err := os.Rename(fh.Name(), path); err != nil {
		_ = os.Remove(fh.Name())

		return fmt.Errorf("failed to move the temporary file to %q: %w", path, err)
	}

	return nil
}

func writeAndClose(fh *os.File, data []byte, syncFile bool) error {
	if _, err := fh.Write(data); err != nil {
		_ = fh.Close()

		return fmt.Errorf("failed to write %q: %w", fh.Name(), err)
	}

	if syncFile {
		if err := fh.Sync(); err != nil {
			_ = fh.Close()

			return fmt.Errorf("failed to sync %q: %w", fh.Name(), err)
		}
	}

	if err := fh.Close(); err != nil {
		return fmt.Errorf("failed to close %q: %w", fh.Name(), err)
	}

	return nil
}
