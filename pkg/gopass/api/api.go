// Package api provides a gopass API implementation.
// It provides a simple interface to interact with the gopass password store.
// It is used by the gopass CLI and other tools to access the password store.
//
// # Stability
//
// This package is best-effort stable. Breaking changes are announced via a
// [PKG-BREAK] entry in CHANGELOG.md with a minimum deprecation window of two
// minor releases or three months. See docs/adr/A-12-pkg-api-stability.md.
package api

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	// load crypto backends.
	_ "github.com/gopasspw/gopass/internal/backend/crypto"
	// load storage backends.
	"github.com/gopasspw/gopass/internal/audit"
	_ "github.com/gopasspw/gopass/internal/backend/storage"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/queue"
	"github.com/gopasspw/gopass/internal/store/root"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/gopass"
)

// Gopass is a secret store implementation. It is the main entry point for the gopass API.
// All store operations are synchronized for safe concurrent use by daemons and integrations.
type Gopass struct {
	mu                  sync.RWMutex
	rs                  *root.Store
	callbacks           *HostCallbacks
	requireKeyProviders bool
	cloneDepth          int
}

// Revision describes a single historical revision of a secret.
type Revision struct {
	Hash        string    `json:"hash"`
	AuthorName  string    `json:"author_name"`
	AuthorEmail string    `json:"author_email"`
	Date        time.Time `json:"date"`
	Subject     string    `json:"subject"`
	Body        string    `json:"body,omitempty"`
}

// make sure that *Gopass implements Store.
var _ gopass.Store = &Gopass{}

// ErrNotImplemented is returned when a method is not yet implemented.
var ErrNotImplemented = fmt.Errorf("not yet implemented")

// ErrNotInitialized is returned when the store is not initialized.
// This happens when the gopass CLI has not been used to set up a password store yet.
var ErrNotInitialized = fmt.Errorf("password store not initialized. run 'gopass setup' first")

// New initializes an existing password store and returns a new Gopass instance.
// It will attempt to load an existing configuration or use the built-in defaults.
// If no password store is found the user will need to initialize it with the gopass
// CLI (`gopass setup`) first.
//
// WARNING: This will need to change to accommodate for runtime configuration.
func New(ctx context.Context) (*Gopass, error) {
	return NewWithOptions(ctx)
}

// List returns a list of all secret names.
func (g *Gopass) List(ctx context.Context) ([]string, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return nil, ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)

	return g.rs.List(ctx, tree.INF) //nolint:wrapcheck
}

// SameRecipientScope reports whether writes to two names use the same mount
// and recipient file. The secrets do not need to exist.
func (g *Gopass) SameRecipientScope(ctx context.Context, a, b string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return false
	}

	ctx = g.decorateContext(ctx)

	return g.rs.SameRecipientScope(ctx, a, b)
}

// Exists reports whether the named secret exists without decrypting it.
func (g *Gopass) Exists(ctx context.Context, name string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return false
	}

	ctx = g.decorateContext(ctx)

	return g.rs.Exists(ctx, name)
}

// AuditList returns a list of all secret names, filtered against the optional
// .gopass-audit-ignore file at the root of each mount point. Secrets matching
// any of the exclude patterns (RE2 syntax) in the file of their mount point
// are omitted from the result.
func (g *Gopass) AuditList(ctx context.Context) ([]string, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return nil, ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)

	return audit.FilteredList(ctx, g.rs)
}

// Get returns a single decrypted secret.
// Use "" or "latest" to get the latest revision; any other non-empty revision
// is retrieved from the storage backend's revision history.
func (g *Gopass) Get(ctx context.Context, name, revision string) (gopass.Secret, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return nil, ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)

	if revision != "" && revision != "latest" {
		if err := drainQueue(ctx); err != nil {
			return nil, err
		}

		_, sec, err := g.rs.GetRevision(ctx, name, revision)

		return sec, err //nolint:wrapcheck
	}

	return g.rs.Get(ctx, name) //nolint:wrapcheck
}

// Set adds a new revision to an existing secret or creates a new one if it doesn't exist.
// Create new secrets with secrets.New().
// The secret is passed as a gopass.Byter, which is an interface that can be satisfied by a []byte.
func (g *Gopass) Set(ctx context.Context, name string, sec gopass.Byter) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)

	return g.rs.Set(ctx, name, sec) //nolint:wrapcheck
}

// Remove removes a single secret.
func (g *Gopass) Remove(ctx context.Context, name string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)

	return g.rs.Delete(ctx, name) //nolint:wrapcheck
}

// RemoveAll removes all secrets with a given prefix.
func (g *Gopass) RemoveAll(ctx context.Context, prefix string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)

	return g.rs.Prune(ctx, prefix) //nolint:wrapcheck
}

// Rename moves a secret from one path to another.
func (g *Gopass) Rename(ctx context.Context, src, dest string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)

	return g.rs.Move(ctx, src, dest) //nolint:wrapcheck
}

// Sync synchronizes the root store and all mounted sub-stores with their remotes.
func (g *Gopass) Sync(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)
	if err := drainQueue(ctx); err != nil {
		return err
	}

	return g.rs.Sync(ctx) //nolint:wrapcheck
}

// SyncMount synchronizes a single store mount with its remote.
// Use "" or "<root>" to synchronize the root store, or pass a mount alias.
func (g *Gopass) SyncMount(ctx context.Context, mount string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)
	if err := drainQueue(ctx); err != nil {
		return err
	}

	return g.rs.SyncMount(ctx, mount) //nolint:wrapcheck
}

// Revisions lists all revision identifiers of this secret, newest first.
func (g *Gopass) Revisions(ctx context.Context, name string) ([]string, error) {
	revs, err := g.ListRevisions(ctx, name)
	if err != nil {
		return nil, err
	}

	hashes := make([]string, 0, len(revs))
	for _, r := range revs {
		hashes = append(hashes, r.Hash)
	}

	return hashes, nil
}

// ListRevisions returns detailed revision history for the named secret, newest first.
func (g *Gopass) ListRevisions(ctx context.Context, name string) ([]Revision, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return nil, ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)
	if err := drainQueue(ctx); err != nil {
		return nil, err
	}

	rs, err := g.rs.ListRevisions(ctx, name)
	if err != nil {
		return nil, err //nolint:wrapcheck
	}

	revs := make([]Revision, 0, len(rs))
	for _, r := range rs {
		revs = append(revs, Revision{
			Hash:        r.Hash,
			AuthorName:  r.AuthorName,
			AuthorEmail: r.AuthorEmail,
			Date:        r.Date,
			Subject:     r.Subject,
			Body:        r.Body,
		})
	}

	return revs, nil
}

func drainQueue(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	wait := 30 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl)
		if rem <= 0 {
			return ctx.Err()
		}
		if rem < wait {
			wait = rem
		}
	}

	return queue.GetQueue(ctx).Idle(wait) //nolint:wrapcheck
}

// String returns the name of this store.
func (g *Gopass) String() string {
	return "gopass"
}

// Lock clears cached credentials across the underlying crypto backends and any
// configured external key providers.
func (g *Gopass) Lock() error {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.lockLocked()
}

func (g *Gopass) lockLocked() error {
	var errs []error
	if g.rs != nil {
		if err := g.rs.Lock(); err != nil {
			errs = append(errs, err)
		}
	}
	if g.callbacks == nil {
		return errors.Join(errs...)
	}
	if g.callbacks.AgeIdentityProvider != nil {
		if err := g.callbacks.AgeIdentityProvider.Lock(); err != nil {
			errs = append(errs, fmt.Errorf("failed to lock age identity provider: %w", err))
		}
	}
	if g.callbacks.OpenPGPKeyProvider != nil {
		if err := g.callbacks.OpenPGPKeyProvider.Lock(); err != nil {
			errs = append(errs, fmt.Errorf("failed to lock openpgp key provider: %w", err))
		}
	}

	return errors.Join(errs...)
}

// Close shuts down all background processes, clears cached backend credentials,
// and closes the store.
//
// MUST be called before exiting to make sure any background processing
// (e.g. pending commits or pushes) are complete. Failing to do so might
// result in an invalid password store state.
func (g *Gopass) Close(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	var errs []error
	if g.rs != nil {
		ctx = g.decorateContext(ctx)
	}

	if err := queue.GetQueue(ctx).Close(ctx); err != nil {
		errs = append(errs, fmt.Errorf("failed to close queue: %w", err))
	}

	if err := g.lockLocked(); err != nil {
		errs = append(errs, fmt.Errorf("failed to lock store: %w", err))
	}

	return errors.Join(errs...)
}

// ConfigDir returns gopass' configuration directory.
func ConfigDir() string {
	return config.Directory()
}
