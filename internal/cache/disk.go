// Package cache provides a simple on disk cache for gopass.
// It stores the data in a user specific directory.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/debug"
)

const maxCacheEntrySize = 4 << 20 // 4 MiB

// OnDisk is a simple on disk cache.
type OnDisk struct {
	ttl  time.Duration
	name string
	dir  string
}

// NewOnDisk creates a new on disk cache.
// A ttl of zero or less never expires entries.
func NewOnDisk(name string, ttl time.Duration) (*OnDisk, error) {
	d := filepath.Join(appdir.UserCache(), "gopass", name)

	return NewOnDiskWithDir(name, d, ttl)
}

// NewOnDiskWithDir creates a new on disk cache.
func NewOnDiskWithDir(name, dir string, ttl time.Duration) (*OnDisk, error) {
	debug.V(1).Log("New on disk cache %s created at %s", name, dir)

	o := &OnDisk{
		ttl:  ttl,
		name: name,
		dir:  filepath.Clean(dir),
	}

	return o, o.ensureDir()
}

func (o *OnDisk) ensureDir() error {
	if err := os.MkdirAll(o.dir, 0o700); err != nil {
		return fmt.Errorf("failed to create ondisk cache dir %s: %w", o.dir, err)
	}

	fi, err := os.Lstat(o.dir)
	if err != nil {
		return fmt.Errorf("failed to stat ondisk cache dir %s: %w", o.dir, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("ondisk cache dir %s is not a regular directory", o.dir)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(o.dir, 0o700); err != nil { //nolint:gosec // G302: directory requires 0700 traverse bit
			return fmt.Errorf("failed to tighten permissions on ondisk cache dir %s: %w", o.dir, err)
		}
	}

	return nil
}

// keyPath validates key and derives a collision-free, traversal-proof file path
// inside o.dir using SHA-256 hex encoding.
func (o *OnDisk) keyPath(key string) (string, error) {
	if key == "" || key == "." || key == ".." {
		return "", fmt.Errorf("invalid cache key %q", key)
	}
	sum := sha256.Sum256([]byte(key))
	fn := filepath.Join(o.dir, hex.EncodeToString(sum[:]))
	if filepath.Dir(fn) != filepath.Clean(o.dir) {
		return "", fmt.Errorf("cache key escapes cache directory")
	}

	return fn, nil
}

// String return the identity of this cache instance.
func (o *OnDisk) String() string {
	return fmt.Sprintf("OnDiskCache(name: %s, ttl: %d, dir: %s)", o.name, o.ttl, o.dir)
}

// Get fetches an entry from the cache.
func (o *OnDisk) Get(key string) ([]string, error) {
	fn, err := o.keyPath(key)
	if err != nil {
		return nil, err
	}

	fi, err := os.Lstat(fn)
	if err != nil {
		return nil, fmt.Errorf("failed to stat %s: %w", fn, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("cache entry %s is not a regular file", fn)
	}

	if o.ttl > 0 && time.Now().After(fi.ModTime().Add(o.ttl)) {
		return nil, fmt.Errorf("expired")
	}

	fh, err := os.Open(fn)
	if err != nil {
		return nil, fmt.Errorf("failed to open file %s: %w", fn, err)
	}
	defer func() {
		_ = fh.Close()
	}()

	ffi, err := fh.Stat()
	if err != nil {
		return nil, fmt.Errorf("failed to stat open file %s: %w", fn, err)
	}
	if !ffi.Mode().IsRegular() || !os.SameFile(fi, ffi) {
		return nil, fmt.Errorf("cache entry %s changed concurrently", fn)
	}

	buf, err := io.ReadAll(io.LimitReader(fh, maxCacheEntrySize+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read file %s: %w", fn, err)
	}
	if len(buf) > maxCacheEntrySize {
		return nil, fmt.Errorf("cache entry %s exceeds maximum size", fn)
	}
	if len(buf) == 0 {
		return nil, fmt.Errorf("empty cache entry")
	}

	return strings.Split(string(buf), "\n"), nil
}

// Set adds an entry to the cache atomically with 0o600 permissions.
func (o *OnDisk) Set(key string, value []string) error {
	// we need to make sure not to log things here as plugin Identities' recipients
	// can contain secret data
	if err := o.ensureDir(); err != nil {
		return err
	}
	fn, err := o.keyPath(key)
	if err != nil {
		return err
	}

	if fi, err := os.Lstat(fn); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to overwrite symlink cache entry %s", fn)
	}

	tmp, err := os.CreateTemp(o.dir, ".cache-*")
	if err != nil {
		return fmt.Errorf("failed to create temp cache file in %s: %w", o.dir, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(0o600); err != nil {
			return fmt.Errorf("failed to chmod temp cache file %s: %w", tmpName, err)
		}
	}
	if _, err := tmp.WriteString(strings.Join(value, "\n")); err != nil {
		return fmt.Errorf("failed to write cache entry to %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("failed to sync temp cache file %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("failed to close temp cache file %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, fn); err != nil {
		return fmt.Errorf("failed to commit cache file %s: %w", fn, err)
	}
	cleanup = false

	return nil
}

// ModTime returns the modification time of the cache entry.
func (o *OnDisk) ModTime(key string) time.Time {
	fn, err := o.keyPath(key)
	if err != nil {
		return time.Time{}
	}
	fi, err := os.Lstat(fn)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return time.Time{}
	}

	return fi.ModTime()
}

// Remove removes an entry from the cache.
func (o *OnDisk) Remove(key string) error {
	if err := o.ensureDir(); err != nil {
		return err
	}
	fn, err := o.keyPath(key)
	if err != nil {
		return err
	}

	return os.Remove(fn)
}

// Purge removes all entries from the cache.
func (o *OnDisk) Purge() error {
	return os.RemoveAll(o.dir)
}
