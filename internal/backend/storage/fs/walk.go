package fs

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gopasspw/gopass/pkg/debug"
)

const (
	maxWalkDepth    = 32
	maxSymlinkWalks = 1024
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

	totalSymlinks := 0

	return walk(realRoot, realRoot, root, []string{realRoot}, walkFn, 0, &totalSymlinks)
}

// walk walks filename and reports its entries below linkDir. active holds the
// real directories the walk is currently inside, the root and every symlinked
// directory followed to get here. A link back into one of them is a cycle.
func walk(root, filename, linkDir string, active []string, walkFn filepath.WalkFunc, depth int, totalSymlinks *int) error {
	sWalkFn := func(p string, info fs.FileInfo, walkErr error) error {
		fname, err := filepath.Rel(filename, p)
		if err != nil {
			return err
		}
		joined := filepath.Join(linkDir, fname)

		if walkErr != nil {
			return walkFn(joined, info, walkErr)
		}
		if info == nil {
			return nil
		}

		// handle non-symlinks
		if info.Mode()&fs.ModeSymlink != fs.ModeSymlink {
			return walkFn(joined, info, nil)
		}

		// handle symlinks
		destPath, err := filepath.EvalSymlinks(p)
		if err != nil {
			if os.IsNotExist(err) {
				destInfo, lstatErr := os.Lstat(p)
				if lstatErr != nil {
					return lstatErr
				}

				return walkFn(joined, destInfo, nil)
			}

			return err
		}

		// Validate that the symlink target stays within the store root.
		// A target outside the root could expose arbitrary filesystem
		// structure (information disclosure) or cause a DoS via large
		// directory trees.  Skip silently rather than erroring so that
		// a single stray symlink does not abort the entire walk.
		if destPath != root && !strings.HasPrefix(destPath, root+string(filepath.Separator)) {
			debug.Log("skipping symlink %q: target %q escapes store root", joined, destPath)

			return nil
		}

		// Never follow symlinks resolving into VCS metadata directories.
		if relDest, relErr := filepath.Rel(root, destPath); relErr != nil || (relDest != "." && rejectVCSDir(relDest) != nil) {
			debug.Log("skipping symlink %q: target %q resolves into VCS metadata", joined, destPath)

			return nil
		}

		destInfo, err := os.Lstat(destPath)
		if err != nil {
			return walkFn(joined, destInfo, err)
		}

		if destInfo.IsDir() {
			if slices.ContainsFunc(active, func(dir string) bool {
				return dir == destPath || strings.HasPrefix(dir, destPath+string(filepath.Separator))
			}) {
				debug.Log("skipping symlink %q: target %q contains the directory being walked", joined, destPath)

				return nil
			}
			realParent := filepath.Dir(p)
			if destPath == realParent || strings.HasPrefix(realParent, destPath+string(filepath.Separator)) {
				debug.Log("skipping symlink %q: target %q is an ancestor of %q", joined, destPath, realParent)

				return nil
			}
			if depth >= maxWalkDepth || *totalSymlinks >= maxSymlinkWalks {
				return fmt.Errorf("symlink recursion limit exceeded at %q", joined)
			}

			*totalSymlinks++

			return walk(root, destPath, joined, append(slices.Clip(active), destPath), walkFn, depth+1, totalSymlinks)
		}

		return walkFn(joined, info, nil)
	}

	return filepath.Walk(filename, sWalkFn)
}
