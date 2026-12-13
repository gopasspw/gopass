package leaf

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/debug"
)

// BackendKey returns the user config key that records which backend of the
// given kind ("crypto" or "storage") the store at path was used with. The
// files of a store select its backends, so without this record a change to
// those files could move the store to another backend. The path is hex-encoded
// because a config subsection cannot hold every path.
func BackendKey(path, kind string) string {
	return "store." + hex.EncodeToString([]byte(filepath.Clean(path))) + "." + kind
}

// ForgetBackends removes the recorded backends of the store at path. Call it
// when the user replaces the store at that path, e.g. by cloning.
func ForgetBackends(ctx context.Context, path string) {
	if !config.InContext(ctx) {
		return
	}

	cfg, _ := config.FromContext(ctx)
	for _, kind := range []string{"crypto", "storage"} {
		key := BackendKey(path, kind)
		if cfg.GetGlobal(key) == "" {
			continue
		}
		if err := cfg.Unset("", key); err != nil {
			debug.Log("failed to unset %s: %s", key, err)
		}
	}
}

// recordedBackend returns the backend of the given kind this store was used
// with, if any.
func (s *Store) recordedBackend(ctx context.Context, kind string) string {
	if !config.InContext(ctx) {
		return ""
	}

	cfg, _ := config.FromContext(ctx)

	return cfg.GetGlobal(BackendKey(s.path, kind))
}

// RecordStorageBackend records the storage backend the user chose for the
// store at path.
func RecordStorageBackend(ctx context.Context, path string, be backend.StorageBackend) {
	record(ctx, path, "storage", backend.StorageBackendName(be))
}

// recordBackends records the crypto backend of this store and the storage
// backend the user chose for it.
func (s *Store) recordBackends(ctx context.Context, storage string) {
	if s.crypto != nil {
		record(ctx, s.path, "crypto", s.crypto.Name())
	}
	record(ctx, s.path, "storage", storage)
}

// A config that cannot be written must not make the store unusable.
func record(ctx context.Context, path, kind, name string) {
	if !config.InContext(ctx) {
		return
	}

	cfg, _ := config.FromContext(ctx)
	key := BackendKey(path, kind)
	if cfg.GetGlobal(key) == name {
		return
	}
	if err := cfg.Set("", key, name); err != nil {
		debug.Log("failed to record %s = %q: %s", key, name, err)
	}
}

// requestedStorage returns the name of the storage backend requested in ctx,
// or the one of the open storage. A requested backend that failed to open is
// still what the user chose.
func (s *Store) requestedStorage(ctx context.Context) string {
	if backend.HasStorageBackend(ctx) {
		return backend.StorageBackendName(backend.GetStorageBackend(ctx))
	}

	return s.storage.Name()
}

// openStorage opens the storage of this store, see backend.SelectStorage. It
// returns the value to record for the store, empty for none.
func (s *Store) openStorage(ctx context.Context) (backend.Storage, string, error) {
	st, rec, err := backend.OpenStorage(ctx, s.path, s.recordedBackend(ctx, "storage"))

	var mismatch *backend.StorageMismatchError
	if !errors.As(err, &mismatch) {
		return st, rec, err
	}
	if mismatch.Recorded != "" {
		return nil, "", s.backendChanged("storage", mismatch.Recorded, mismatch.Files)
	}

	key := BackendKey(s.path, "storage")

	return nil, "", fmt.Errorf("the config of the store at %s names the %s storage backend, but its files select %s. "+
		"A change in the store can cause this. To use %s, run `gopass config %s %s`. To use %s, run `gopass config %s %s`",
		s.path, mismatch.Store, mismatch.Files, mismatch.Store, key, mismatch.Store, mismatch.Files, key, mismatch.Files)
}

func (s *Store) backendChanged(kind, recorded, detected string) error {
	key := BackendKey(s.path, kind)

	return fmt.Errorf("the store at %s was used with the %s %s backend, but its files now select %s. "+
		"A change in the store can cause this. If you changed the backend yourself, accept it with `gopass config %s %s`",
		s.path, recorded, kind, detected, key, detected)
}
