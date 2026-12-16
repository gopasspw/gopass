package fs

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/pkg/termio"
)

// Fsck checks the storage integrity.
func (s *Store) Fsck(ctx context.Context) error {
	entries, err := s.List(ctx, "")
	if err != nil {
		return err
	}

	dirs := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		debug.Log("checking entry %q", entry)

		filename := filepath.Join(s.path, entry)
		dirs[filepath.Dir(filename)] = struct{}{}

		if err := s.fsckCheckFile(ctx, filename); err != nil {
			return err
		}
	}

	for dir := range dirs {
		debug.Log("checking dir %q", dir)
		if err := s.fsckCheckDir(ctx, dir); err != nil {
			return err
		}
	}

	if err := s.fsckCheckEmptyDirs(); err != nil {
		return err
	}

	debug.Log("checking root dir %q", s.path)
	if err := s.fsckCheckDir(ctx, s.path); err != nil {
		return err
	}

	debug.Log("checking git config")

	return s.InitConfig(ctx, termio.DetectName(ctx, nil), termio.DetectEmail(ctx, nil))
}

func (s *Store) fsckCheckFile(ctx context.Context, filename string) error {
	if err := s.checkSymlinkLeadingPath(filename); err != nil {
		debug.Log("skipping file behind symlink %q: %s", filename, err)

		return nil
	}

	fi, err := os.Lstat(filename)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		debug.Log("skipping non-regular file %q (%s)", filename, fi.Mode())

		return nil
	}

	if fi.Mode().Perm()&0o177 == 0 {
		return nil
	}

	out.Printf(ctx, "Permissions too wide: %s (%s)", out.Untrusted(filename), fi.Mode().String())

	np := fi.Mode().Perm() & 0o600
	out.Printf(ctx, "  Fixing permissions from %s to %s", fi.Mode().Perm().String(), np.String())
	if err := os.Chmod(filename, np); err != nil {
		out.Errorf(ctx, "  Failed to set permissions for %s to rw-------: %s", out.Untrusted(filename), err)
	}

	return nil
}

func (s *Store) fsckCheckDir(ctx context.Context, dirname string) error {
	if dirname != s.path {
		if err := s.checkSymlinkLeadingPath(dirname); err != nil {
			debug.Log("skipping dir behind symlink %q: %s", dirname, err)

			return nil
		}
	}

	fi, err := os.Lstat(dirname)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		debug.Log("skipping non-directory %q (%s)", dirname, fi.Mode())

		return nil
	}

	// check if any group or other perms are set,
	// i.e. check for perms other than rwx------
	if fi.Mode().Perm()&0o77 != 0 {
		out.Printf(ctx, "Permissions too wide %s on dir %s", fi.Mode().Perm().String(), out.Untrusted(dirname))

		np := fi.Mode().Perm() & 0o700
		out.Printf(ctx, "  Fixing permissions from %s to %s", fi.Mode().Perm().String(), np.String())
		if err := os.Chmod(dirname, np); err != nil {
			out.Errorf(ctx, "  Failed to set permissions for %s to rwx------: %s", out.Untrusted(dirname), err)
		}
	}

	// check for empty folders
	isEmpty, err := fsutil.IsEmptyDir(dirname)
	if err != nil {
		return err
	}
	if isEmpty {
		out.Errorf(ctx, "Folder %s is empty. Removing", out.Untrusted(dirname))

		return os.Remove(dirname)
	}

	return nil
}

func (s *Store) fsckCheckEmptyDirs() error {
	v := []string{}
	if err := filepath.Walk(s.path, func(fp string, fi os.FileInfo, ferr error) error {
		if ferr != nil {
			return ferr
		}
		if fi == nil || !fi.IsDir() {
			return nil
		}
		if strings.HasPrefix(fi.Name(), ".") {
			return filepath.SkipDir
		}
		if fp == s.path {
			return nil
		}

		// add candidate
		debug.Log("adding candidate %q", fp)
		v = append(v, fp)

		return nil
	}); err != nil {
		return err
	}

	// start with longest path (deepest dir)
	sort.Slice(v, func(i, j int) bool {
		return len(v[i]) > len(v[j])
	})

	for _, d := range v {
		if err := fsckRemoveEmptyDir(d); err != nil {
			return err
		}
	}

	return nil
}

func fsckRemoveEmptyDir(fp string) error {
	ls, err := os.ReadDir(fp)
	if err != nil {
		return err
	}
	if len(ls) > 0 {
		debug.Log("dir %q is not empty (%d)", fp, len(ls))

		return nil
	}

	debug.Log("removing %q ...", fp)

	return os.Remove(fp)
}
