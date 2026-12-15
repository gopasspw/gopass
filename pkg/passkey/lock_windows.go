//go:build windows

package passkey

import (
	"encoding/hex"
	"hash/fnv"
	"os"
	"path/filepath"

	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/debug"
	"golang.org/x/sys/windows"
)

// acquireStoreLock acquires a cross-process advisory file lock keyed by
// storePath so concurrent gopass processes cannot race on passkey counter
// updates or secret modifications.
func acquireStoreLock(storePath string) (func(), error) {
	if storePath == "" {
		return func() {}, nil
	}

	dir := appdir.UserRuntime()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		debug.Log("unable to create passkey lock directory %q: %s", dir, err)

		return func() {}, nil
	}

	h := fnv.New64a()
	_, _ = h.Write([]byte(filepath.Clean(storePath)))
	lockPath := filepath.Join(dir, "passkey-"+hex.EncodeToString(h.Sum(nil))+".lock")

	fh, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec
	if err != nil {
		debug.Log("unable to open passkey lock file %q: %s", lockPath, err)

		return func() {}, nil
	}

	ol := new(windows.Overlapped)
	if err := windows.LockFileEx(windows.Handle(fh.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, ol); err != nil {
		_ = fh.Close()

		return nil, err
	}

	return func() {
		_ = windows.UnlockFileEx(windows.Handle(fh.Fd()), 0, 1, 0, new(windows.Overlapped))
		_ = fh.Close()
	}, nil
}
