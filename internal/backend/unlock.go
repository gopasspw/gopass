package backend

import (
	"context"
	"errors"
)

// ErrInvalidPassphrase is returned when a supplied passphrase fails to decrypt
// or unlock a backend keyring.
var ErrInvalidPassphrase = errors.New("invalid passphrase")

// UnlockStatus describes the non-interactive passphrase requirement and lock
// state of a single crypto backend.
type UnlockStatus struct {
	Backend         string
	NeedsPassphrase bool
	Unlocked        bool
}

// UnlockStatusProvider is an optional interface implemented by crypto backends
// that can report whether they require an explicit passphrase to unlock and
// whether an active session is already unlocked without triggering any
// interactive prompt, pinentry, TTY read, or hardware token touch.
type UnlockStatusProvider interface {
	UnlockStatus(ctx context.Context) (UnlockStatus, error)
}

// PassphraseUnlocker is an optional interface implemented by crypto backends
// that support explicit non-interactive passphrase unlocking.
type PassphraseUnlocker interface {
	UnlockWithPassphrase(ctx context.Context, passphrase []byte) error
}
