package leaf

import (
	"context"
	"errors"
	"fmt"

	"github.com/gopasspw/gopass/internal/queue"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/debug"
)

// Link creates a symlink.
func (s *Store) Link(ctx context.Context, from, to string) error {
	if err := s.checkReadOnly(ctx); err != nil {
		return err
	}
	if err := store.ValidateSecretName(from); err != nil {
		return err
	}
	if err := store.ValidateSecretName(to); err != nil {
		return err
	}

	if !s.Exists(ctx, from) {
		return fmt.Errorf("source %q does not exists", from)
	}

	if s.Exists(ctx, to) {
		return fmt.Errorf("destination %q already exists", to)
	}

	if err := s.storage.Link(ctx, s.passfile(ctx, from), s.passfile(ctx, to)); err != nil {
		return fmt.Errorf("failed to create symlink from %q to %q: %w", from, to, err)
	}

	debug.Log("created symlink from %q to %q", from, to)

	if err := s.storage.Add(ctx, s.passfile(ctx, to)); err != nil {
		if errors.Is(err, store.ErrGitNotInit) {
			return nil
		}

		return fmt.Errorf("failed to add %q to git: %w", to, err)
	}

	// try to enqueue this task, if the queue is not available
	// it will return the task and we will execute it inline
	commitCtx := ctx
	t := queue.GetQueue(ctx).Add(func(_ context.Context) (context.Context, error) {
		return nil, s.gitCommitAndPush(commitCtx, to)
	})

	_, err := t(ctx)

	return err
}
