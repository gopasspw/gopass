// Package tempfile is a wrapper around os.MkdirTemp, providing an OO pattern
// as well as secure placement on a temporary ramdisk.
package tempfile

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ErrNotInit is returned when the file is not initialized.
var ErrNotInit = fmt.Errorf("not initialized")

// globalPrefix is prefixed to all temporary dirs.
var globalPrefix string

// File is a temporary file that is stored on a ramdisk if possible.
type File struct {
	dir       string
	dev       string
	fh        *os.File
	ramBacked bool
	unmountFn func(context.Context) error // optional test override; defaults to t.unmount
}

// New returns a new tempfile wrapper.
// It will create a temporary directory and a file inside it.
// If possible, it will mount a ramdisk to the temporary directory.
func New(ctx context.Context, prefix string) (*File, error) {
	base := tempdirBase()
	td, err := os.MkdirTemp(base, globalPrefix+prefix)
	if err != nil {
		return nil, fmt.Errorf("failed to create tempdir: %w", err)
	}

	tf := &File{
		dir:       td,
		ramBacked: base != "",
	}

	if err := tf.mount(ctx); err != nil {
		_ = tf.Remove(context.WithoutCancel(ctx))

		return nil, fmt.Errorf("failed to mount %s: %w", td, err)
	}

	fn := filepath.Join(tf.dir, "secret")

	fh, err := os.OpenFile(fn, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		_ = tf.Remove(context.WithoutCancel(ctx))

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

// Remove attempts to remove the tempfile.
func (t *File) Remove(ctx context.Context) error {
	_ = t.Close()

	// Always unlink temporary secret files before attempting unmount so plaintext
	// does not remain readable if unmounting fails.
	if t.dir != "" {
		t.wipeFiles()
	}

	unmountCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	unmount := t.unmount
	if t.unmountFn != nil {
		unmount = t.unmountFn
	}
	if err := unmount(unmountCtx); err != nil {
		return fmt.Errorf("failed to unmount %s from %s: %w", t.dev, t.dir, err)
	}

	if t.dir == "" {
		return nil
	}

	dir := t.dir
	t.dir = ""

	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("failed to remove %s: %w", dir, err)
	}

	return nil
}

func (t *File) wipeFiles() {
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		_ = os.Remove(filepath.Join(t.dir, "secret"))

		return
	}

	for _, e := range entries {
		p := filepath.Join(t.dir, e.Name())
		if !t.ramBacked && e.Type().IsRegular() {
			zeroFile(p)
		}
		_ = os.Remove(p)
	}
}

func zeroFile(path string) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 {
		return
	}

	fh, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer func() {
		_ = fh.Close()
	}()

	const chunkSize = 4096
	zeros := make([]byte, min(int64(chunkSize), fi.Size()))
	remaining := fi.Size()
	for remaining > 0 {
		n := min(remaining, int64(len(zeros)))
		if _, err := fh.Write(zeros[:n]); err != nil {
			break
		}
		remaining -= n
	}

	_ = fh.Sync()
}
