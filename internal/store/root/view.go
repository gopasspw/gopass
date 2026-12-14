package root

import (
	"context"
	"fmt"

	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass"
)

const maxLinks = 8

// View is a read-only view of the store that only returns permitted secrets.
type View struct {
	store *Store
	allow func(ctx context.Context, name string) bool
}

// Restrict returns a view that only reads names accepted by allow. A reference
// is only followed if its target is accepted as well.
func (r *Store) Restrict(allow func(ctx context.Context, name string) bool) *View {
	return &View{store: r, allow: allow}
}

// RecipientScope returns a view limited to the secrets that are encrypted for
// the same recipients as name.
func (r *Store) RecipientScope(name string) *View {
	return r.Restrict(func(ctx context.Context, other string) bool {
		return r.SameRecipientScope(ctx, name, other)
	})
}

// Get returns the secret, or an error if name or the reference it holds is not permitted.
func (v *View) Get(ctx context.Context, name string) (gopass.Secret, error) {
	if err := v.check(ctx, name); err != nil {
		return nil, err
	}

	// The reference is resolved here, so its target passes the same check.
	noFollow := ctxutil.WithFollowRef(ctx, false)

	sec, err := v.store.Get(noFollow, name)
	if err != nil {
		return nil, err
	}

	ref, ok := sec.Ref()
	if !ok || !ctxutil.IsFollowRef(ctx) {
		return sec, nil
	}

	// References are relative to the mount of the referencing secret, and
	// the store reads them from that mount even if another one is mounted
	// below it. Such a target has no name the view could check.
	mp := v.store.MountPoint(name)
	target := ref
	if mp != "" {
		target = mp + "/" + ref
	}
	if v.store.MountPoint(target) != mp {
		return nil, fmt.Errorf("access denied: reference of %q is covered by another mount", name)
	}

	if err := v.check(ctx, target); err != nil {
		return nil, fmt.Errorf("reference of %q: %w", name, err)
	}

	refSec, err := v.store.Get(noFollow, target)
	if err != nil {
		return nil, fmt.Errorf("failed to read reference %s by %s: %w", ref, name, err)
	}

	sec.SetPassword(refSec.Password())

	return sec, nil
}

// check also applies to the target of a linked secret, which is what a read
// of the link returns.
func (v *View) check(ctx context.Context, name string) error {
	for range maxLinks {
		if err := store.ValidateSecretName(name); err != nil {
			return fmt.Errorf("access denied: %w", err)
		}

		if !v.allow(ctx, name) {
			return fmt.Errorf("access denied: %q is not within an allowed path", name)
		}

		target, linked, err := v.store.LinkTarget(ctx, name)
		if err != nil {
			return fmt.Errorf("access denied: %w", err)
		}
		if !linked {
			return nil
		}
		name = target
	}

	return fmt.Errorf("access denied: too many links")
}
