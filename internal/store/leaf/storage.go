package leaf

import (
	"context"
	"fmt"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
)

// initStorageBackend opens the storage and returns the value to record for
// it, empty for none.
func (s *Store) initStorageBackend(ctx context.Context) (string, error) {
	ctx = config.WithMount(ctxutil.WithAlias(ctx, s.alias), s.alias)

	store, rec, err := s.openStorage(ctx)
	if err != nil {
		return "", fmt.Errorf("unknown storage backend: %w", err)
	}

	s.setStorage(store)

	return rec, nil
}

// recipientsChecker is a storage that encrypts data of its own to the
// recipients of the store, such as cryptfs with its name mapping.
type recipientsChecker interface {
	SetRecipientsCheck(check func(ctx context.Context, content []byte) ([]string, error))
}

func (s *Store) setStorage(st backend.Storage) {
	s.storage = st
	if rc, ok := st.(recipientsChecker); ok {
		rc.SetRecipientsCheck(s.storageRecipients)
	}
}

// storageRecipients returns the IDs in the given content of the root
// recipients file, if the store accepts that content: it must pass
// checkRecipients or be the list saveRecipients is writing right now.
func (s *Store) storageRecipients(ctx context.Context, content []byte) ([]string, error) {
	rs, err := s.checkRecipients(ctx, s.idFile(ctx, ""), content)
	if err != nil && rs.Hash() != s.savingHash {
		return nil, err
	}

	return rs.IDs(), nil
}
