package api

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/gopasspw/gopass/internal/backend"
)

// ErrInvalidPassphrase is returned by Unlock when the supplied passphrase fails
// to decrypt or unlock a mounted keyring.
var ErrInvalidPassphrase = backend.ErrInvalidPassphrase

// UnlockStatus describes whether mounted crypto backends currently require
// an explicit passphrase to unlock and whether an active session is already unlocked.
type UnlockStatus struct {
	NeedsPassphrase bool     `json:"needs_passphrase"`
	Unlocked        bool     `json:"unlocked"`
	Backends        []string `json:"backends,omitempty"`
	PromptReason    string   `json:"prompt_reason,omitempty"`
}

// SafeStr returns a non-secret summary suitable for debug logs and diagnostics.
func (s UnlockStatus) SafeStr() string {
	return fmt.Sprintf("UnlockStatus{needsPassphrase:%t, unlocked:%t, backends:%v}",
		s.NeedsPassphrase, s.Unlocked, s.Backends)
}

// UnlockStatus inspects the root store and all mounted sub-stores without
// triggering any interactive passphrase prompt, pinentry, TTY read, or hardware
// token touch.
func (g *Gopass) UnlockStatus(ctx context.Context) (UnlockStatus, error) {
	if g == nil {
		return UnlockStatus{}, ErrNotInitialized
	}

	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return UnlockStatus{}, ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)

	st, err := g.rs.UnlockStatus(ctx)
	if err != nil {
		return UnlockStatus{}, fmt.Errorf("failed to inspect unlock status: %w", err)
	}

	return UnlockStatus{
		NeedsPassphrase: st.NeedsPassphrase,
		Unlocked:        st.Unlocked,
		Backends:        st.Backends,
		PromptReason:    formatUnlockPromptReason(st.Backends, st.PassphraseBackends, st.NeedsPassphrase),
	}, nil
}

// Unlock validates passphrase against all mounted passphrase-protected crypto
// backends and warms their active session or in-process key cache without
// falling back to interactive prompts or pinentry.
func (g *Gopass) Unlock(ctx context.Context, passphrase []byte) error {
	buf := slices.Clone(passphrase)
	defer clear(buf)

	if g == nil {
		return ErrNotInitialized
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)

	if err := g.rs.Unlock(ctx, buf); err != nil {
		if errors.Is(err, ErrInvalidPassphrase) {
			return err
		}

		return fmt.Errorf("failed to unlock store: %w", err)
	}

	return nil
}

func formatUnlockPromptReason(backends, passphraseBackends []string, needsPassphrase bool) string {
	if !needsPassphrase {
		if slices.Contains(backends, "gpg") {
			return "Protected by your GPG agent."
		}

		return ""
	}

	targets := passphraseBackends
	if len(targets) == 0 {
		targets = backends
	}

	hasAge := slices.Contains(targets, "age")
	hasOpenPGP := slices.Contains(targets, "openpgp")

	switch {
	case hasAge && hasOpenPGP:
		return "Enter your age / OpenPGP keyring passphrase to unlock."
	case hasAge:
		return "Enter your age keyring passphrase to unlock."
	case hasOpenPGP:
		return "Enter your OpenPGP keyring passphrase to unlock."
	default:
		return "Enter your keyring passphrase to unlock."
	}
}
