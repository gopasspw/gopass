package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg/gpgconf"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
)

const (
	name = "gpgcli"
)

// ErrGPGBinaryNotFound is returned when no gpg binary is available on PATH or
// via gpgconf. It signals that callers should fall back to the pure-Go openpgp
// backend.
var ErrGPGBinaryNotFound = errors.New("gpg binary not found in PATH")

func init() {
	backend.CryptoRegistry.Register(backend.GPGCLI, name, &loader{})
}

type loader struct{}

// New implements backend.CryptoLoader.
func (l loader) New(ctx context.Context) (backend.Crypto, error) {
	debug.Log("Using Crypto Backend: %s", name)

	return New(ctx, Config{
		Umask:  fsutil.Umask(),
		Args:   gpgconf.GPGOpts(),
		Binary: os.Getenv("GOPASS_GPG_BINARY"),
	})
}

func (l loader) Handles(ctx context.Context, s backend.Storage) error {
	if !s.Exists(ctx, IDFile) {
		return fmt.Errorf("not supported")
	}

	if os.Getenv("GOPASS_GPG_BINARY") == "" {
		if _, err := exec.LookPath("gpg"); err != nil {
			if _, berr := gpgconf.Binary(ctx, ""); berr != nil {
				return ErrGPGBinaryNotFound
			}
		}
	}

	return nil
}

func (l loader) Priority() int {
	return 1
}

func (l loader) String() string {
	return name
}
