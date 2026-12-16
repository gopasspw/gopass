package leaf

import (
	"context"
	"encoding"
	"fmt"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/queue"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass"
)

// Set encodes and writes the ciphertext of one entry to disk.
func (s *Store) Set(ctx context.Context, name string, sec gopass.Byter) error {
	if s.crypto == nil {
		return backend.ErrNoCryptoBackend
	}

	if err := store.ValidateSecretName(name); err != nil {
		return err
	}

	if err := s.checkReadOnly(ctx); err != nil {
		return err
	}

	p := s.passfile(ctx, name)

	recipients, err := s.useableKeys(ctx, name)
	if err != nil {
		return fmt.Errorf("failed to list useable keys for %q: %w", p, err)
	}

	// make sure the encryptor can decrypt later
	recipients = s.ensureOurKeyID(ctx, recipients)

	// we cannot encrypt without recipients
	if len(recipients) < 1 {
		return fmt.Errorf("no useable recipients for %q. cannot encrypt without recipients", name)
	}

	var plain []byte
	if bm, ok := sec.(encoding.BinaryMarshaler); ok {
		plain, err = bm.MarshalBinary()
		if err != nil {
			return fmt.Errorf("failed to serialize secret %q: %w", name, err)
		}
	} else {
		plain = sec.Bytes()
	}

	ciphertext, err := s.crypto.Encrypt(ctx, plain, recipients)
	if err != nil {
		return fmt.Errorf("%w: %w", store.ErrEncrypt, err)
	}

	if err := s.storage.Set(ctx, p, ciphertext); err != nil {
		return fmt.Errorf("failed to write secret: %w", err)
	}

	// It is not possible to perform concurrent git add and git commit commands
	// so we need to skip this step when using concurrency and perform them
	// at the end of the batch processing.
	if IsNoGitOps(ctx) {
		debug.Log("sub.Set(%s) - skipping git ops (disabled)", name)

		return nil
	}

	if err := s.storage.TryAdd(ctx, p); err != nil {
		return fmt.Errorf("failed to add %q to git: %w", p, err)
	}

	if !ctxutil.IsGitCommit(ctx) {
		return nil
	}

	// try to enqueue this task, if the queue is not available
	// it will return the task and we will execute it inline
	commitCtx := ctx
	t := queue.GetQueue(ctx).Add(func(_ context.Context) (context.Context, error) {
		return nil, s.gitCommitAndPush(commitCtx, name)
	})

	_, err = t(ctx)

	return err
}

// CheckImport checks the storage state of a passkey import target.
func (s *Store) CheckImport(ctx context.Context, name string, first bool) error {
	if err := store.ValidateSecretName(name); err != nil {
		return err
	}
	checker, ok := s.storage.(backend.ImportChecker)
	if !ok {
		return nil
	}
	if first {
		if err := checker.CheckImport(ctx); err != nil {
			return err
		}
	}

	return checker.CheckImport(ctx, s.passfile(ctx, name))
}

func (s *Store) gitCommitAndPush(ctx context.Context, name string) error {
	commitMessage := ctxutil.GetCommitMessage(ctx)
	message := fmt.Sprintf("Save secret %s: %s", name, commitMessage)
	if commitMessage == "" {
		message = fmt.Sprintf("Save secret: %s", name)
	}
	if err := s.storage.TryCommit(ctx, message); err != nil {
		return fmt.Errorf("failed to commit changes to git: %w", err)
	}

	ctx = config.WithMount(ctx, s.alias)
	if !config.Bool(ctx, "core.autopush") {
		debug.Log("not pushing to git remote, core.autopush is false")

		return nil
	}

	debug.Log("pushing to remote ...")

	if err := s.storage.TryPush(ctx, "", ""); err != nil {
		return fmt.Errorf("failed to push to git remote: %w", err)
	}

	debug.Log("pushed to remote")

	return nil
}
