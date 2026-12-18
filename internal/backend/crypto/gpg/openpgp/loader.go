package openpgp

import (
	"context"
	"fmt"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/pkg/debug"
)

const loaderName = "openpgp"

func init() {
	backend.CryptoRegistry.Register(backend.OpenPGP, loaderName, &loader{})
}

type loader struct{}

// New implements backend.CryptoLoader.
func (l loader) New(ctx context.Context) (backend.Crypto, error) {
	debug.Log("Using Crypto Backend: %s", loaderName)

	return New(Config{
		KeyProvider:        KeyProviderFromContext(ctx),
		ExternalDecrypter:  ExternalDecrypterFromContext(ctx),
		PassphrasePrompter: PassphrasePrompterFromContext(ctx),
	})
}

// Handles returns nil iff the store contains a .gpg-id file. Unlike gpgcli,
// it does NOT require an external gpg binary on PATH.
func (l loader) Handles(ctx context.Context, s backend.Storage) error {
	if s.Exists(ctx, IDFile) {
		return nil
	}

	return fmt.Errorf("not supported")
}

// Priority is higher (later) than gpgcli (1) so that when both the gpg binary
// and openpgp are available, auto-detection still prefers the CLI backend.
// Auto-fallback to openpgp is driven by gpgcli.Handles failing when gpg is
// absent.
func (l loader) Priority() int {
	return 2
}

func (l loader) String() string {
	return loaderName
}
