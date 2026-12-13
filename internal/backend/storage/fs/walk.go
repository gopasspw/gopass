package fs

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gopasspw/gopass/pkg/debug"
)

func walkSymlinks(root string, walkFn filepath.WalkFunc) error {
	// Resolve root to its canonical real path so that the escape check in
	// walk() works correctly on systems where the temp directory itself is
	// reached via a symlink (e.g. /var → /private/var on macOS).  We keep
	// the original root as the walk base and link-dir so that paths reported
	// to walkFn remain relative to what the caller passed in.
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}

	return walk(realRoot, root, root, []string{realRoot}, walkFn)
}

// walk walks filename and reports its entries below linkDir. active holds the
// real directories the walk is currently inside, the root and every symlinked
// directory followed to get here. A link back into one of them is a cycle.
func walk(root, filename, linkDir string, active []string, walkFn filepath.WalkFunc) error {
	sWalkFn := func(path string, info fs.FileInfo, _ error) error {
		fname, err := filepath.Rel(filename, path)
		if err != nil {
			return err
		}
		path = filepath.Join(linkDir, fname)

		// handle non-symlinks
		if info.Mode()&fs.ModeSymlink != fs.ModeSymlink {
			return walkFn(path, info, err)
		}

		// handle symlinks
		destPath, err := filepath.EvalSymlinks(path)
		if err != nil {
			if os.IsNotExist(err) {
				destInfo, lstatErr := os.Lstat(path)
				if lstatErr != nil {
					return lstatErr
				}

				return walkFn(path, destInfo, nil)
			}

			return err
		}

		// Validate that the symlink target stays within the store root.
		// A target outside the root could expose arbitrary filesystem
		// structure (information disclosure) or cause a DoS via large
		// directory trees.  Skip silently rather than erroring so that
		// a single stray symlink does not abort the entire walk.
		if destPath != root && !strings.HasPrefix(destPath, root+string(filepath.Separator)) {
			debug.Log("skipping symlink %q: target %q escapes store root", path, destPath)

			return nil
		}

		destInfo, err := os.Lstat(destPath)
		if err != nil {
			return walkFn(path, destInfo, err)
		}

		if destInfo.IsDir() {
			if slices.ContainsFunc(active, func(dir string) bool {
				return dir == destPath || strings.HasPrefix(dir, destPath+string(filepath.Separator))
			}) {
				debug.Log("skipping symlink %q: target %q contains the directory being walked", path, destPath)

				return nil
			}

			return walk(root, destPath, path, append(slices.Clip(active), destPath), walkFn)
		}

		return walkFn(path, info, err)
	}

	return filepath.Walk(filename, sWalkFn)
}
