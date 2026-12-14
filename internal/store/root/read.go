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

	sec, err := sub.Get(ctx, sn)
	if err != nil {
		return sec, err
	}

	if ref, ok := sec.Ref(); ctxutil.IsFollowRef(ctx) && ok {
		if err := store.ValidateSecretName(ref); err != nil {
			return sec, fmt.Errorf("invalid reference %q by %s: %w", ref, sn, err)
		}
		refSec, err := sub.Get(ctx, ref)
		if err != nil {
			return sec, fmt.Errorf("failed to read reference %s by %s: %w", ref, sn, err)
		}

		sec.SetPassword(refSec.Password())
	}

	return sec, nil
}
