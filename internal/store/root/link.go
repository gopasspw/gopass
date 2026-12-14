package root

import (
	"context"
	"fmt"
)

// Link creates a symlink.
func (r *Store) Link(ctx context.Context, from, to string) error {
	if err := r.ValidateSecretName(from); err != nil {
		return err
	}
	if err := r.ValidateSecretName(to); err != nil {
		return err
	}

	subFrom, fName := r.getStore(from)
	subTo, tName := r.getStore(to)

	if !subFrom.Equals(subTo) {
		return fmt.Errorf("sylinks across stores are not supported")
	}

	return subFrom.Link(ctx, fName, tName)
}

// LinkTarget returns the target of a linked secret, if the named entry is a link.
func (r *Store) LinkTarget(ctx context.Context, name string) (string, bool, error) {
	sub, _ := r.getStore(name)

	return sub.LinkTarget(ctx, name)
}
