package leaf

import (
	"context"
	"fmt"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/recipients"
	"github.com/gopasspw/gopass/pkg/ctxutil"
)

func (s *Store) initStorageBackend(ctx context.Context) error {
	ctx = config.WithMount(ctxutil.WithAlias(ctx, s.alias), s.alias)

	store, err := backend.DetectStorage(ctx, s.path)
	if err != nil {
		return fmt.Errorf("unknown storage backend: %w", err)
	}

	s.setStorage(store)

	return nil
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
	if s.savingHash != "" {
		parsed := recipients.Unmarshal(content)
		if parsed.Err() == nil && parsed.Hash() == s.savingHash {
			return parsed.IDs(), nil
		}
	}

	rs, err := s.checkRecipients(ctx, s.idFile(ctx, ""), content)
	if err != nil {
		return nil, err
	}

	return rs.IDs(), nil
}
