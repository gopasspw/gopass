package root

import (
	"context"
	"fmt"

	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass"
)

// Get returns the plaintext of a single key.
func (r *Store) Get(ctx context.Context, name string) (gopass.Secret, error) {
	sub, sn := r.getStore(name)
	if sub == nil {
		return nil, fmt.Errorf("store is not initialized")
	}

	sec, err := sub.Get(ctx, sn)
	if err != nil || sec == nil {
		return sec, err
	}

	if ref, ok := sec.Ref(); ctxutil.IsFollowRef(ctx) && ok {
		if err := store.ValidateSecretName(ref); err != nil {
			return sec, fmt.Errorf("invalid reference %q by %s: %w", ref, sn, err)
		}
		if !sub.SameRecipientScope(ctx, sn, ref) {
			return sec, fmt.Errorf("refusing to follow reference %q from %q across different recipient scopes", ref, sn)
		}
		refSec, err := sub.Get(ctx, ref)
		if err != nil {
			return sec, fmt.Errorf("failed to read reference %s by %s: %w", ref, sn, err)
		}

		sec.SetPassword(refSec.Password())
	}

	return sec, nil
}

// GetRaw returns the raw decrypted plaintext bytes of a single entry without
// parsing, normalizing, or following gopass:// references.
func (r *Store) GetRaw(ctx context.Context, name string) ([]byte, error) {
	if err := r.ValidateSecretName(name); err != nil {
		return nil, err
	}

	sub, sn := r.getStore(name)
	if sub == nil {
		return nil, fmt.Errorf("store is not initialized")
	}

	return sub.GetRaw(ctx, sn)
}
