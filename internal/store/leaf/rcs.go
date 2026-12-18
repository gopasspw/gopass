package leaf

import (
	"context"
	"fmt"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/gopass/secrets/secparse"
)

// GitInit initializes the git storage.
func (s *Store) GitInit(ctx context.Context) error {
	storage, err := backend.InitStorage(ctx, backend.GetStorageBackend(ctx), s.path)
	if err != nil {
		return err
	}
	s.setStorage(storage)

	return nil
}

// ListRevisions will list all revisions for a secret.
func (s *Store) ListRevisions(ctx context.Context, name string) ([]backend.Revision, error) {
	if s.crypto == nil {
		return nil, backend.ErrNoCryptoBackend
	}
	if err := store.ValidateSecretName(name); err != nil {
		return nil, err
	}

	p := s.passfile(ctx, name)

	return s.storage.Revisions(ctx, p)
}

// GetRevision will retrieve a single revision from the backend.
func (s *Store) GetRevision(ctx context.Context, name, revision string) (gopass.Secret, error) {
	content, err := s.getRevisionPlaintext(ctx, name, revision)
	if err != nil {
		return nil, err
	}

	if !ctxutil.IsShowParsing(ctx) {
		debug.Log("secrets parsing is disabled. parsing as AKV")

		return secrets.ParseAKV(content), nil
	}

	sec, err := secparse.Parse(content)
	if err != nil {
		debug.Log("Failed to parse secret: %s", out.Secret(err.Error()))
	}

	return sec, nil
}

// GetRevisionRaw returns the raw decrypted plaintext bytes of a single revision
// without parsing, normalizing, or following references.
func (s *Store) GetRevisionRaw(ctx context.Context, name, revision string) ([]byte, error) {
	return s.getRevisionPlaintext(ctx, name, revision)
}

func (s *Store) getRevisionPlaintext(ctx context.Context, name, revision string) ([]byte, error) {
	if s.crypto == nil {
		return nil, backend.ErrNoCryptoBackend
	}
	if err := store.ValidateSecretName(name); err != nil {
		return nil, err
	}

	p := s.passfile(ctx, name)
	ciphertext, err := s.storage.GetRevision(ctx, p, revision)
	if err != nil {
		return nil, fmt.Errorf("failed to get ciphertext of %q@%q: %w", name, revision, err)
	}

	content, err := s.crypto.Decrypt(ctx, ciphertext)
	if err != nil {
		debug.Log("Decryption failed: %s", err)

		return nil, store.ErrDecrypt
	}

	return content, nil
}

// GitStatus shows the git status output.
func (s *Store) GitStatus(ctx context.Context, _ string) error {
	debug.Log("RCS status for %s", s.path)
	buf, err := s.storage.Status(ctx)
	if err != nil {
		debug.Log("RCS status failed for %s: %s", s.path, err)

		return fmt.Errorf("failed to get RCS status for %s: %w", s.path, err)
	}

	out.Print(ctx, out.Untrusted(string(buf)))

	return nil
}
