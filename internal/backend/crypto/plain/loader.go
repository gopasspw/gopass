package plain

import (
	"context"
	"fmt"
	"os"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

const (
	name = "plain"
)

func init() {
	backend.CryptoRegistry.Register(backend.Plain, name, &loader{})
}

func isPlainEnabled() bool {
	return os.Getenv("GOPASS_DISABLE_ENCRYPTION") == "true"
}

type loader struct{}

// New implements backend.CryptoLoader.
func (l loader) New(ctx context.Context) (backend.Crypto, error) {
	if !isPlainEnabled() {
		return nil, fmt.Errorf("plaintext backend is disabled; set GOPASS_DISABLE_ENCRYPTION=true to opt in: %w", backend.ErrNotSupported)
	}

	out.Warningf(ctx, "Using plaintext backend (GOPASS_DISABLE_ENCRYPTION=true) — secrets are NOT encrypted!")
	debug.Log("Using Crypto Backend: %s (NO ENCRYPTION)", name)

	return New(), nil
}

func (l loader) Handles(ctx context.Context, s backend.Storage) error {
	if !isPlainEnabled() {
		return fmt.Errorf("plaintext backend is disabled: %w", backend.ErrNotSupported)
	}

	if s.Exists(ctx, IDFile) {
		return nil
	}

	return fmt.Errorf("not supported")
}

func (l loader) Priority() int {
	return 1000
}

func (l loader) String() string {
	return name
}
