package root

import (
	"context"
	"errors"
	"fmt"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass"
)

// RCSInit initializes the version control repo.
func (r *Store) RCSInit(ctx context.Context, name, userName, userEmail string) error {
	sub, err := r.GetSubStore(name)
	if err != nil {
		return err
	}
	ctx = ctxutil.WithUsername(ctx, userName)
	ctx = ctxutil.WithEmail(ctx, userEmail)

	return sub.GitInit(ctx)
}

// RCSInitConfig initializes the git repos local config.
func (r *Store) RCSInitConfig(ctx context.Context, name, userName, userEmail string) error {
	sub, err := r.GetSubStore(name)
	if err != nil {
		return err
	}

	return sub.Storage().InitConfig(ctx, userName, userEmail)
}

// RCSAddRemote adds a git remote.
func (r *Store) RCSAddRemote(ctx context.Context, name, remote, url string) error {
	sub, err := r.GetSubStore(name)
	if err != nil {
		return err
	}

	return sub.Storage().AddRemote(ctx, remote, url)
}

// RCSRemoveRemote removes a git remote.
func (r *Store) RCSRemoveRemote(ctx context.Context, name, remote string) error {
	sub, err := r.GetSubStore(name)
	if err != nil {
		return err
	}

	return sub.Storage().RemoveRemote(ctx, remote)
}

// RCSPull performs a git pull.
func (r *Store) RCSPull(ctx context.Context, name, origin, remote string) error {
	sub, err := r.GetSubStore(name)
	if err != nil {
		return err
	}

	return sub.Storage().Pull(ctx, origin, remote)
}

// RCSPush performs a git push.
func (r *Store) RCSPush(ctx context.Context, name, origin, remote string) error {
	sub, err := r.GetSubStore(name)
	if err != nil {
		return err
	}

	if err := sub.Storage().Push(ctx, origin, remote); err != nil {
		return err
	}
	if origin == "" && remote == "" {
		leaf.RecordAutoPush(config.WithMount(ctx, sub.Alias()), sub.Storage())
	}

	return nil
}

// ListRevisions will list all revisions for the named entity.
func (r *Store) ListRevisions(ctx context.Context, name string) ([]backend.Revision, error) {
	if err := store.ValidateSecretName(name); err != nil {
		return nil, err
	}
	if err := r.checkMountAvailable(name); err != nil {
		return nil, err
	}

	sub, sn := r.getStore(name)
	if sub == nil {
		return nil, fmt.Errorf("store is not initialized")
	}
	if sn == "" {
		return nil, fmt.Errorf("invalid secret name %q: must not be a mount point", name)
	}

	return sub.ListRevisions(ctx, sn)
}

// GetRevision will try to retrieve the given revision from the sync backend.
func (r *Store) GetRevision(ctx context.Context, name, revision string) (context.Context, gopass.Secret, error) {
	if err := store.ValidateSecretName(name); err != nil {
		return ctx, nil, err
	}
	if err := r.checkMountAvailable(name); err != nil {
		return ctx, nil, err
	}

	sub, sn := r.getStore(name)
	if sub == nil {
		return ctx, nil, fmt.Errorf("store is not initialized")
	}
	if sn == "" {
		return ctx, nil, fmt.Errorf("invalid secret name %q: must not be a mount point", name)
	}

	sec, err := sub.GetRevision(ctx, sn, revision)
	if err != nil || sec == nil {
		return ctx, sec, err
	}

	if ref, ok := sec.Ref(); ctxutil.IsFollowRef(ctx) && ok {
		if err := store.ValidateSecretName(ref); err != nil {
			return ctx, sec, fmt.Errorf("invalid reference %q by %s: %w", ref, sn, err)
		}
		if !sub.SameRecipientScope(ctx, sn, ref) {
			return ctx, sec, fmt.Errorf("refusing to follow reference %q from %q across different recipient scopes", ref, sn)
		}
		refSec, err := sub.GetRevision(ctx, ref, revision)
		if err != nil {
			return ctx, sec, fmt.Errorf("failed to read reference %s by %s: %w", ref, sn, err)
		}

		sec.SetPassword(refSec.Password())
	}

	return ctx, sec, nil
}

// GetRevisionRaw retrieves the raw decrypted plaintext bytes of a single
// revision without parsing, normalizing, or following gopass:// references.
func (r *Store) GetRevisionRaw(ctx context.Context, name, revision string) ([]byte, error) {
	if err := r.ValidateSecretName(name); err != nil {
		return nil, err
	}

	sub, sn := r.getStore(name)
	if sub == nil {
		return nil, fmt.Errorf("store is not initialized")
	}

	return sub.GetRevisionRaw(ctx, sn, revision)
}

// RCSStatus shows the git status for all stores. If name is non-empty only
// the store responsible for that entry is shown.
func (r *Store) RCSStatus(ctx context.Context, name string) error {
	if name != "" {
		sub, err := r.GetSubStore(name)
		if err != nil {
			return err
		}
		out.Printf(ctx, "Store: %s", sub.Path())

		return sub.GitStatus(ctx, "")
	}

	// Iterate over the root store and all mounts.
	var errs []error

	if r.store != nil {
		out.Printf(ctx, "Store: %s", r.store.Path())
		if err := r.store.GitStatus(ctx, ""); err != nil {
			out.Errorf(ctx, "Failed to get RCS status for root store: %s", err)
			errs = append(errs, err)
		}
	}

	for alias, sub := range r.mounts {
		if sub == nil {
			continue
		}

		out.Printf(ctx, "Store: %s (%s)", sub.Path(), alias)
		if err := sub.GitStatus(ctx, ""); err != nil {
			out.Errorf(ctx, "Failed to get RCS status for %s: %s", alias, err)
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}
