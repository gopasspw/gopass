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
	if subFrom == nil || subTo == nil {
		return fmt.Errorf("store is not initialized")
	}

	if !subFrom.Equals(subTo) {
		return fmt.Errorf("sylinks across stores are not supported")
	}

	return subFrom.Link(ctx, fName, tName)
}

// LinkTarget returns the target of a linked secret, if the named entry is a link.
func (r *Store) LinkTarget(ctx context.Context, name string) (string, bool, error) {
	sub, _ := r.getStore(name)
	if sub == nil {
		return "", false, fmt.Errorf("store is not initialized")
	}

	return sub.LinkTarget(ctx, name)
}
