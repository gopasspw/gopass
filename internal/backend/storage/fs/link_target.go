package fs

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
)

// LinkTarget returns the real location of name relative to the store root, if
// name or one of its parent directories is a symlink.
func (s *Store) LinkTarget(_ context.Context, name string) (string, bool, error) {
	if runtime.GOOS == "windows" {
		name = filepath.FromSlash(name)
	}

	path, realRel, err := s.resolvePath(name)
	if err != nil {
		return "", false, err
	}

	if err := rejectVCSDir(realRel); err != nil {
		return "", false, err
	}

	// realRel only covers the existing part of a path.
	if _, err := os.Lstat(path); err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}

		return "", false, err
	}

	// Comparing realRel with name is not enough: a file system that ignores
	// case reports the name as it is stored.
	link, err := s.linkOnPath(path)
	if err != nil || link == "" {
		return "", false, err
	}

	return filepath.ToSlash(realRel), true, nil
}
