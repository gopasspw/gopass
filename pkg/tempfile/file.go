// Package tempfile is a wrapper around os.MkdirTemp, providing an OO pattern
// as well as secure placement on a temporary ramdisk.
package tempfile

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
)

// ErrNotInit is returned when the file is not initialized.
var ErrNotInit = fmt.Errorf("not initialized")

// globalPrefix is prefixed to all temporary dirs.
var globalPrefix string

// File is a temporary file that is stored on a ramdisk if possible.
type File struct {
	dir string
	dev string
	fh  *os.File
}

// New returns a new tempfile wrapper.
// It will create a temporary directory and a file inside it.
// If possible, it will mount a ramdisk to the temporary directory.
func New(ctx context.Context, prefix string) (*File, error) {
	td, err := os.MkdirTemp(tempdirBase(), globalPrefix+prefix)
	if err != nil {
		return nil, fmt.Errorf("failed to create tempdir: %w", err)
	}

	tf := &File{
		dir: td,
	}

	if err := tf.mount(ctx); err != nil {
		_ = os.RemoveAll(tf.dir)

		return nil, fmt.Errorf("failed to mount %s: %w", tf.dir, err)
	}

	fn := filepath.Join(tf.dir, "secret")

	fh, err := os.OpenFile(fn, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("failed to open file %s: %w", fn, err)
	}

	tf.fh = fh

	return tf, nil
}

// Name returns the name of the tempfile.
func (t *File) Name() string {
	if t.fh == nil {
		return ""
	}

	return t.fh.Name()
}

// Write implements io.Writer.
func (t *File) Write(p []byte) (int, error) {
	if t.fh == nil {
		return 0, ErrNotInit
	}

	return t.fh.Write(p) //nolint:wrapcheck
}

// Close implements io.WriteCloser.
func (t *File) Close() error {
	if t.fh == nil {
		return nil
	}

	return t.fh.Close() //nolint:wrapcheck
}

// Remove overwrites and removes the tempfile, then its directory. It attempts
// every step even if an earlier one fails.
func (t *File) Remove(ctx context.Context) error {
	_ = t.Close()

	var errs []error

	// Erase the content first, so that it does not outlive a failed unmount.
	if t.fh != nil {
		name := t.fh.Name()
		if err := fsutil.Shred(name, 1); err != nil {
			debug.Log("failed to overwrite %s: %s", name, err)

			if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, fmt.Errorf("failed to remove %s: %w", name, err))
			}
		}
	}

	if err := t.unmount(ctx); err != nil {
		errs = append(errs, fmt.Errorf("failed to unmount %s from %s: %w", t.dev, t.dir, err))
	}

	if t.dir != "" {
		if err := os.RemoveAll(t.dir); err != nil {
			errs = append(errs, fmt.Errorf("failed to remove %s: %w", t.dir, err))
		}
	}

	return errors.Join(errs...)
}
