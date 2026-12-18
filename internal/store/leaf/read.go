package leaf

import (
	"context"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/gopass/secrets/secparse"
)

// Get returns the plaintext of a single key.
func (s *Store) Get(ctx context.Context, name string) (gopass.Secret, error) {
	content, err := s.getPlaintext(ctx, name)
	if err != nil {
		return nil, err
	}

	if !ctxutil.IsShowParsing(ctx) {
		debug.Log("secrets parsing is disabled. parsing as AKV")

		return secrets.ParseAKV(content), nil
	}

	debug.Log("secrets parsing is enabled")

	return secparse.Parse(content)
}

// GetRaw returns the raw decrypted plaintext bytes of a single entry without
// parsing, normalizing, or following references.
func (s *Store) GetRaw(ctx context.Context, name string) ([]byte, error) {
	return s.getPlaintext(ctx, name)
}

func (s *Store) getPlaintext(ctx context.Context, name string) ([]byte, error) {
	if s.crypto == nil {
		return nil, backend.ErrNoCryptoBackend
	}
	if err := store.ValidateSecretName(name); err != nil {
		return nil, err
	}

	p := s.passfile(ctx, name)

	ciphertext, err := s.storage.Get(ctx, p)
	if err != nil {
		debug.Log("File %s not found: %s", p, err)

		return nil, store.ErrNotFound
	}

	content, err := s.crypto.Decrypt(ctx, ciphertext)
	if err != nil {
		// content may hold a part of the secret that was decrypted before the failure.
		out.Errorf(ctx, "Decryption failed: %s", err)

		return nil, store.ErrDecrypt
	}

	return content, nil
}

// plaintext passes decrypted bytes to Set unchanged. Parsing a secret
// normalizes it, which an operation that only re-encrypts must not do.
type plaintext []byte

func (p plaintext) Bytes() []byte { return p }

// SafeStr always returns "(elided)" so raw decrypted bytes are never written
// to debug logs unless GOPASS_DEBUG_LOG_SECRETS is explicitly enabled.
func (p plaintext) SafeStr() string { return "(elided)" }
