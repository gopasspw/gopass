package plain

import (
	"context"
	"fmt"
	"os"
	"strconv"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

const (
	name = "plain"
	// OptInEnv must be set to a true value before a store is detected as plain.
	OptInEnv = "GOPASS_DISABLE_ENCRYPTION"
)

func init() {
	backend.CryptoRegistry.Register(backend.Plain, name, &loader{})
}

type loader struct{}

// New implements backend.CryptoLoader.
func (l loader) New(ctx context.Context) (backend.Crypto, error) {
	debug.Log("Using Crypto Backend: %s (NO ENCRYPTION)", name)

	return New(), nil
}

// Handles accepts a store with an IDFile only if the user opted in through
// OptInEnv. The IDFile is part of the store, so it alone must not be able to
// turn off encryption.
func (l loader) Handles(ctx context.Context, s backend.Storage) error {
	if !s.Exists(ctx, IDFile) {
		return fmt.Errorf("not supported")
	}

	if ok, _ := strconv.ParseBool(os.Getenv("GOPASS_DISABLE_ENCRYPTION")); !ok {
		out.Warningf(ctx, "Store %s asks for the %s backend, which does not encrypt. Ignoring it. Set %s=true to use it anyway.", s, name, OptInEnv)

		return fmt.Errorf("%s backend needs %s=true", name, OptInEnv)
	}

	return nil
}

func (l loader) Priority() int {
	return 1000
}

func (l loader) String() string {
	return name
}
