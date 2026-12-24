package root

import (
	"context"
	"errors"
	"fmt"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/diff"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/pkg/debug"
)

// SyncStatus describes the outcome of the storage sync step for a mount.
type SyncStatus int

// SyncStep identifies a post-storage phase during mount synchronization.
type SyncStep string

// SyncMountResult captures the outcome of syncing a single store mount.
type SyncMountResult struct {
	Mount        string
	StorageName  string
	ReadOnly     bool
	Status       SyncStatus
	Added        int
	Removed      int
	ExportedKeys bool
	Err          error
}

// SyncHooks provides optional observational callbacks invoked during sync.
// Any nil callback is ignored.
type SyncHooks struct {
	// BeforeStorageSync is called immediately before pulling or pushing a mount.
	BeforeStorageSync func(mount, storageName string, readOnly bool)
	// AfterStorageSync is called after the pull/push step (and diff calculation
	// on non-error, non-no-remote outcomes). storageErr is the raw error from the
	// storage backend, if any.
	AfterStorageSync func(res SyncMountResult, storageErr error)
	// OnListError is called when listing entries before or after sync fails.
	OnListError func(mount string, err error)
	// OnStepError is called when a post-storage sync step fails.
	OnStepError func(mount string, step SyncStep, err error)
}

const (
	// SyncOK indicates the storage pull/push completed cleanly.
	SyncOK SyncStatus = iota
	// SyncSkippedNoRemote indicates the mount has no remote configured.
	SyncSkippedNoRemote
	// SyncSkippedNotSupported indicates the storage backend does not support syncing.
	SyncSkippedNotSupported
	// SyncSkippedNoGitRepo indicates the mount is not a version-controlled repository.
	SyncSkippedNoGitRepo
)

const (
	// SyncStepVerifyPins identifies recipient v2 pin verification.
	SyncStepVerifyPins SyncStep = "verify-pins"
	// SyncStepImportKeys identifies importing missing .public-keys/ entries.
	SyncStepImportKeys SyncStep = "import-keys"
	// SyncStepExportKeys identifies exporting missing .public-keys/ entries.
	SyncStepExportKeys SyncStep = "export-keys"
	// SyncStepPushKeys identifies pushing newly exported public keys.
	SyncStepPushKeys SyncStep = "push-keys"
)

// Sync synchronizes the root store and all mounted sub-stores with their remotes.
// It attempts every mount and returns all errors joined together.
func (r *Store) Sync(ctx context.Context) error {
	if r == nil || r.store == nil {
		return fmt.Errorf("store is not initialized")
	}

	ctx = r.WithStoreConfig(ctx)
	mps := append([]string{""}, r.MountPoints()...)

	var errs []error
	for _, mp := range mps {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)

			break
		}

		if _, err := r.SyncMountWithHooks(ctx, mp, nil); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// SyncMount synchronizes a single mount point ("" or "<root>" for the root
// store, or an exact mount alias) with its remote.
func (r *Store) SyncMount(ctx context.Context, mount string) error {
	_, err := r.SyncMountWithHooks(ctx, mount, nil)

	return err
}

// SyncMountWithHooks synchronizes a single mount point and optionally notifies
// hooks as each stage runs. It enforces core.readonly (pull-only, no key
// export or push), recipients.check v2 pin verification, and .public-keys/
// import safety.
func (r *Store) SyncMountWithHooks(ctx context.Context, mount string, hooks *SyncHooks) (SyncMountResult, error) {
	mp := mount
	if mp == "<root>" {
		mp = ""
	}
	res := SyncMountResult{Mount: mp}

	if r == nil {
		res.Err = fmt.Errorf("store is not initialized")

		return res, res.Err
	}

	ctx = r.WithStoreConfig(ctx)

	sub, err := r.syncSubStore(mp)
	if err != nil {
		res.Err = err

		return res, res.Err
	}

	mctx := config.WithMount(ctx, mp)
	res.ReadOnly = config.UserOrStoreBool(mctx, "core.readonly")
	res.StorageName = sub.Storage().Name()

	before, err := sub.List(ctx, "")
	if err != nil {
		notifyListError(hooks, mp, err)
	}

	if hooks != nil && hooks.BeforeStorageSync != nil {
		hooks.BeforeStorageSync(mp, res.StorageName, res.ReadOnly)
	}

	status, storageErr, wrappedErr := syncMountStorage(ctx, sub, mp, res.ReadOnly)
	res.Status = status
	if wrappedErr != nil {
		res.Err = wrappedErr
		notifyAfterStorageSync(hooks, res, storageErr)

		return res, res.Err
	}
	if status == SyncSkippedNoRemote {
		notifyAfterStorageSync(hooks, res, nil)

		return res, nil
	}

	after, err := sub.List(ctx, "")
	if err != nil {
		notifyListError(hooks, mp, err)
	}
	res.Added, res.Removed = diff.Stat(before, after)
	debug.Log("diff - added: %d - removed: %d", res.Added, res.Removed)
	notifyAfterStorageSync(hooks, res, nil)

	if err := syncMountPostStorage(ctx, mctx, sub, mp, &res, hooks); err != nil {
		res.Err = err

		return res, res.Err
	}

	return res, nil
}

func (r *Store) syncSubStore(mp string) (*leaf.Store, error) {
	sub, err := r.GetSubStore(mp)
	if err != nil {
		if uerr, ok := r.unavailable[mp]; ok {
			return nil, fmt.Errorf("mount %q is not available: %w", mp, uerr)
		}

		return nil, fmt.Errorf("failed to get sub store %q: %w", displayMount(mp), err)
	}
	if sub == nil {
		return nil, fmt.Errorf("failed to get sub store %q: nil", displayMount(mp))
	}

	return sub, nil
}

func syncMountStorage(ctx context.Context, sub *leaf.Store, mp string, readOnly bool) (SyncStatus, error, error) {
	var err error
	if readOnly {
		err = sub.Storage().Pull(ctx, "", "")
	} else {
		err = sub.Storage().Push(ctx, "", "")
	}

	switch {
	case err == nil:
		debug.Log("Sync storage op succeeded for %q (readonly=%t)", displayMount(mp), readOnly)
		if !readOnly {
			leaf.RecordAutoPush(config.WithMount(ctx, mp), sub.Storage())
		}

		return SyncOK, nil, nil
	case errors.Is(err, store.ErrGitNoRemote):
		debug.Log("Skipped sync for %q (no remote): %s", displayMount(mp), err)

		return SyncSkippedNoRemote, nil, nil
	case errors.Is(err, backend.ErrNotSupported):
		return SyncSkippedNotSupported, nil, nil
	case errors.Is(err, store.ErrGitNotInit):
		return SyncSkippedNoGitRepo, nil, nil
	default:
		if readOnly {
			return SyncOK, err, fmt.Errorf("failed to pull %q from its remote: %w", displayMount(mp), err)
		}

		return SyncOK, err, fmt.Errorf("failed to push %q to its remote: %w", displayMount(mp), err)
	}
}

func syncMountPostStorage(ctx, mctx context.Context, sub *leaf.Store, mp string, res *SyncMountResult, hooks *SyncHooks) error {
	name := displayMount(mp)

	// Verify recipients.check v2 pins across root and subdirectory ID files
	// before importing or exporting any keys.
	if err := sub.VerifyRecipientPins(ctx); err != nil {
		notifyStepError(hooks, mp, SyncStepVerifyPins, err)

		return fmt.Errorf("failed to verify recipients for %q: %w", name, err)
	}

	// Import missing public keys from .public-keys/ (enforcing single-key
	// verification, fingerprint match, and fail-closed import callback).
	if err := sub.ImportMissingPublicKeys(ctx); err != nil {
		notifyStepError(hooks, mp, SyncStepImportKeys, err)

		return fmt.Errorf("failed to import missing public keys for %q: %w", name, err)
	}

	// Export missing public keys only when the mount is writable and
	// core.exportkeys is enabled in user-controlled config.
	exportKeys := !res.ReadOnly && config.Bool(mctx, "core.exportkeys")
	debug.Log("Syncing Mount %s. ReadOnly: %t, Exportkeys: %t", mp, res.ReadOnly, exportKeys)
	if !exportKeys {
		return nil
	}

	exported, err := sub.UpdateExportedPublicKeys(ctx)
	if err != nil {
		notifyStepError(hooks, mp, SyncStepExportKeys, err)

		return fmt.Errorf("failed to export missing public keys for %q: %w", name, err)
	}
	res.ExportedKeys = exported

	// Only run a second push if keys were exported and the storage backend
	// synced with an active remote.
	if !exported || res.Status != SyncOK {
		return nil
	}

	if err := sub.Storage().Push(ctx, "", ""); err != nil {
		notifyStepError(hooks, mp, SyncStepPushKeys, err)

		return fmt.Errorf("failed to push %q to its remote: %w", name, err)
	}
	leaf.RecordAutoPush(mctx, sub.Storage())

	return nil
}

func displayMount(mp string) string {
	if mp == "" {
		return "<root>"
	}

	return mp
}

func notifyListError(hooks *SyncHooks, mp string, err error) {
	if hooks != nil && hooks.OnListError != nil {
		hooks.OnListError(mp, err)
	}
}

func notifyAfterStorageSync(hooks *SyncHooks, res SyncMountResult, err error) {
	if hooks != nil && hooks.AfterStorageSync != nil {
		hooks.AfterStorageSync(res, err)
	}
}

func notifyStepError(hooks *SyncHooks, mp string, step SyncStep, err error) {
	if hooks != nil && hooks.OnStepError != nil {
		hooks.OnStepError(mp, step, err)
	}
}
