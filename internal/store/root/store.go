// Package root provides the root store implementation for gopass.
// It implements the gopass.Store interface and provides methods to
// interact with the password store. It is responsible for managing
// the underlying storage backends and mounting them as needed.
package root

import (
	"context"
	"fmt"
	"runtime"
	"strings"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/pkg/debug"
)

// Store is the public facing password store. It contains one or more
// leaf stores.
type Store struct {
	cfg            *config.Config
	mounts         map[string]*leaf.Store
	store          *leaf.Store
	importCallback store.ImportCallback
	// unavailable holds the configured mounts that failed to load, by alias.
	unavailable map[string]error
}

// New creates a new store.
func New(cfg *config.Config) *Store {
	if cfg == nil {
		cfg = &config.Config{}
	}

	r := &Store{
		cfg:    cfg,
		mounts: make(map[string]*leaf.Store, len(cfg.Mounts())),
	}

	debug.Log("created store %s", r)

	return r
}

// Reopen returns a new, not yet initialized store with the same config and
// import callback.
func (r *Store) Reopen() *Store {
	n := New(r.cfg)
	n.importCallback = r.importCallback

	return n
}

// WithStoreConfig populates the context with the store config.
func (r *Store) WithStoreConfig(ctx context.Context) context.Context {
	if r == nil || r.cfg == nil {
		return ctx
	}

	return r.cfg.WithConfig(ctx)
}

// HasImportFunc reports whether SetImportFunc set a callback.
func (r *Store) HasImportFunc() bool {
	return r.importCallback != nil
}

// SetImportFunc sets the callback used to ask the user for confirmation before
// importing a public key into the keyring. It is stored on the root store and
// automatically propagated to any leaf store that is initialized later.
func (r *Store) SetImportFunc(fn store.ImportCallback) {
	r.importCallback = fn

	// propagate to already-initialized leaf stores
	if r.store != nil {
		r.store.SetImportFunc(fn)
	}

	for _, sub := range r.mounts {
		if sub != nil {
			sub.SetImportFunc(fn)
		}
	}
}

// Exists checks the existence of a single entry.
func (r *Store) Exists(ctx context.Context, name string) bool {
	sub, name := r.getStore(name)
	if sub == nil {
		return false
	}

	return sub.Exists(ctx, name)
}

// IsDir checks if a given key is actually a folder.
func (r *Store) IsDir(ctx context.Context, name string) bool {
	sub, name := r.getStore(name)
	if sub == nil {
		return false
	}

	return sub.IsDir(ctx, name)
}

func (r *Store) String() string {
	ms := make([]string, 0, len(r.mounts))
	for alias, sub := range r.mounts {
		ms = append(ms, alias+"="+sub.String())
	}

	path := ""
	if r.store != nil {
		path = r.store.Path()
	}

	return fmt.Sprintf("Store(Path: %s, Mounts: %+v)", path, strings.Join(ms, ","))
}

// Path returns the store path.
func (r *Store) Path() string {
	if r.store == nil {
		return ""
	}

	return r.store.Path()
}

// Alias always returns an empty string.
func (r *Store) Alias() string {
	return ""
}

// Storage returns the storage backend for the given mount point.
func (r *Store) Storage(ctx context.Context, name string) backend.Storage {
	sub, _ := r.getStore(name)
	if sub == nil || !sub.Valid() {
		debug.Log("failed to get mount point for %q", name)

		return nil
	}

	return sub.Storage()
}

// Concurrency returns the concurrency level supported by this store,
// which is the minimum of the root store and all mount points,
// limited by the number of cores.
func (r *Store) Concurrency() int {
	c := runtime.NumCPU()
	if r.store != nil {
		c = min(c, r.store.Concurrency())
	}

	for _, sub := range r.mounts {
		if sub != nil {
			c = min(c, sub.Concurrency())
		}
	}

	return max(c, 1)
}
