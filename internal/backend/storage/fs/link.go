package fs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/gopasspw/gopass/pkg/debug"
)

// Link creates a symlink, i.e. an alias to reach the same secret
// through different names.
func (s *Store) Link(ctx context.Context, from, to string) error {
	if runtime.GOOS == "windows" {
		from = filepath.FromSlash(from)
		to = filepath.FromSlash(to)
	}
	fromPath, err := s.safePath(from)
	if err != nil {
		return err
	}
	toPath, err := s.safePath(to)
	if err != nil {
		return err
	}
	if fromPath == s.path || toPath == s.path {
		return fmt.Errorf("refusing to link store root")
	}
	if fromPath == toPath {
		return fmt.Errorf("refusing to link %q to itself", from)
	}
	if err := s.checkSymlinkLeadingPath(fromPath); err != nil {
		return err
	}
	if err := s.checkSymlinkLeadingPath(toPath); err != nil {
		return err
	}

	toDir := filepath.Dir(toPath)
	relTarget, err := filepath.Rel(toDir, fromPath)
	if err != nil {
		return fmt.Errorf("failed to compute relative link target from %q to %q: %w", toDir, fromPath, err)
	}
	if err := s.validateSymlinkTarget(toPath, relTarget); err != nil {
		return err
	}

	if err := os.MkdirAll(toDir, 0o700); err != nil {
		return fmt.Errorf("failed to create destination dir %q: %w", toDir, err)
	}

	debug.Log("path: %q\n\tfromPath:\t%q\n\ttoPath:\t\t%q\n\ttoDir:\t\t%q\n\tlinkDst:\t%q",
		s.path, fromPath, toPath, toDir, relTarget)

	return os.Symlink(relTarget, toPath)
}
