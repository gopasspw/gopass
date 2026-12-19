package age

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"filippo.io/age"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/age/agent"
	"github.com/gopasspw/gopass/internal/backend/crypto/age/identityfile"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/debug"
)

var (
	_ backend.UnlockStatusProvider = (*Age)(nil)
	_ backend.PassphraseUnlocker   = (*Age)(nil)
)

// UnlockStatus inspects the local age keyring header and any live in-process or
// age-agent session without triggering passphrase prompts, pinentry, TTY reads,
// or hardware token touches.
func (a *Age) UnlockStatus(ctx context.Context) (backend.UnlockStatus, error) {
	if a == nil || a.identityProvider(ctx) != nil {
		return backend.UnlockStatus{
			Backend:         name,
			NeedsPassphrase: false,
			Unlocked:        true,
		}, nil
	}

	ciphertext, err := readRegularFileLimited(a.identity, sessionFileLimit)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return backend.UnlockStatus{
				Backend:         name,
				NeedsPassphrase: false,
				Unlocked:        true,
			}, nil
		}

		return backend.UnlockStatus{Backend: name}, fmt.Errorf("failed to inspect age keyring: %w", err)
	}

	passphraseProtected, err := keyringUsesPassphrase(ciphertext)
	if err != nil {
		return backend.UnlockStatus{Backend: name}, err
	}
	if !passphraseProtected {
		return backend.UnlockStatus{
			Backend:         name,
			NeedsPassphrase: false,
			Unlocked:        true,
		}, nil
	}

	source, err := a.sessionFingerprint(ctx)
	if err != nil {
		debug.Log("age: failed to fingerprint keyring during UnlockStatus: %s", err)

		return backend.UnlockStatus{
			Backend:         name,
			NeedsPassphrase: true,
			Unlocked:        false,
		}, nil
	}

	unlocked := a.hasInProcessSession(source)
	if !unlocked && config.UserBool(ctx, "age.agent-enabled") {
		unlocked = a.isAgentSessionUnlocked(ctx, source)
	}

	return backend.UnlockStatus{
		Backend:         name,
		NeedsPassphrase: true,
		Unlocked:        unlocked,
	}, nil
}

// UnlockWithPassphrase validates passphrase against the local passphrase-protected
// age identity keyring using a scoped one-shot callback (never falling back to
// interactive prompts or pinentry), then warms either the running age-agent
// session or an in-process identity session cleared by Lock().
func (a *Age) UnlockWithPassphrase(ctx context.Context, passphrase []byte) error {
	buf := slices.Clone(passphrase)
	defer clear(buf)

	if a == nil || a.identityProvider(ctx) != nil {
		return nil
	}

	ciphertext, err := readRegularFileLimited(a.identity, sessionFileLimit)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}

		return fmt.Errorf("failed to read age keyring: %w", err)
	}

	passphraseProtected, err := keyringUsesPassphrase(ciphertext)
	if err != nil {
		return err
	}
	if !passphraseProtected {
		return nil
	}

	if len(buf) == 0 {
		return backend.ErrInvalidPassphrase
	}

	source, err := a.sessionFingerprint(ctx)
	if err != nil {
		return err
	}

	plaintext, err := a.decryptPassphraseKeyringOnce(ciphertext, buf)
	if err != nil {
		return err
	}
	defer clear(plaintext)

	ids, err := identityfile.Parse(bytes.NewReader(plaintext), parseIdentity)
	if err != nil {
		return fmt.Errorf("failed to parse age keyring identities: %w", err)
	}

	current, err := a.sessionFingerprint(ctx)
	if err != nil {
		return err
	}
	if current != source {
		return errors.New("age keyring changed while unlocking; retry with the current keyring")
	}

	// Refresh the recipient cache so subsequent Encrypt/Set calls do not need
	// to re-decrypt the keyring.
	if a.recpCache != nil {
		a.cacheIDRecipients(ids)
	}

	if config.UserBool(ctx, "age.agent-enabled") {
		warmed, err := a.warmAgentSession(ctx, ids, source)
		if err != nil {
			return err
		}
		if warmed {
			// Rely on age-agent as the single source of truth so Lock() and
			// age.agent-timeout apply without an unexpiring in-process copy.
			a.clearInProcessSession()

			return nil
		}
	}

	a.setInProcessSession(source, ids)

	return nil
}

// decryptPassphraseKeyringOnce attempts to decrypt a passphrase-encrypted age
// keyring exactly once using a scoped one-shot password callback returning buf.
// It never falls back to interactive prompts, askPass, or pinentry and never
// includes the passphrase in errors or debug logs.
func (a *Age) decryptPassphraseKeyringOnce(ciphertext, buf []byte) ([]byte, error) {
	used := false
	pwcb := func(_ string, _ bool) ([]byte, error) {
		if used {
			return nil, backend.ErrInvalidPassphrase
		}
		used = true

		return buf, nil
	}

	plaintext, err := a.decryptPassphraseCiphertext(a.identity, ciphertext, 1, pwcb, func(string) {})
	if err != nil {
		var noMatch *age.NoIdentityMatchError
		if errors.Is(err, backend.ErrInvalidPassphrase) || errors.As(err, &noMatch) {
			return nil, fmt.Errorf("failed to decrypt age keyring: %w", backend.ErrInvalidPassphrase)
		}

		return nil, fmt.Errorf("failed to decrypt age keyring: %w", err)
	}

	return plaintext, nil
}

func (a *Age) isAgentSessionUnlocked(ctx context.Context, source string) bool {
	if source == "" {
		return false
	}

	status, err := agent.NewClient().SessionStatus(source)
	if err != nil {
		return false
	}
	if status == agent.SessionStatusActive {
		return true
	}
	// A standard non-session agent unlock (for example from CLI `gopass show` or
	// `gopass age agent unlock`) satisfies passphrase-protected keyrings unless
	// age.keyring-identities mandates a source-bound session.
	if status == agent.SessionStatusUnlocked && strings.TrimSpace(config.UserString(ctx, "age.keyring-identities")) == "" {
		return true
	}

	return false
}

func (a *Age) warmAgentSession(ctx context.Context, ids []age.Identity, source string) (bool, error) {
	client := agent.NewClient()
	if err := client.Ping(); err != nil {
		debug.Log("age agent not reachable during explicit unlock, using in-process session: %s", err)

		return false, nil
	}

	serialized, err := a.identitiesToString(orderedIdentities(ctx, idMap(ids)))
	if err != nil {
		return false, err
	}
	if serialized == "" {
		return false, nil
	}

	generation, err := client.BeginSession()
	if err != nil {
		debug.Log("age agent does not support session unlock, using in-process session: %s", err)

		return false, nil
	}

	current, err := a.sessionFingerprint(ctx)
	if err != nil {
		return false, err
	}
	if source != current {
		return false, errors.New("age keyring changed while unlocking; retry with the current keyring")
	}

	timeout := agentTimeout(ctx)
	if err := client.LoadIdentitiesWithGeneration(serialized, source, timeout, generation); err != nil {
		return false, fmt.Errorf("failed to load age session: %w", err)
	}

	return true, nil
}

// tryDecryptWithWarmSession decrypts through an already-warmed source-bound
// agent session matching the current keyring fingerprint without mutating or
// unlocking a non-session agent.
func (a *Age) tryDecryptWithWarmSession(ctx context.Context, ciphertext []byte) ([]byte, bool, error) {
	source, err := a.sessionFingerprint(ctx)
	if err != nil {
		return nil, false, nil
	}

	client := agent.NewClient()
	status, err := client.SessionStatus(source)
	if err != nil || status != agent.SessionStatusActive {
		return nil, false, nil
	}

	plaintext, err := client.DecryptSession(ciphertext, source)
	if err != nil {
		if strings.Contains(err.Error(), "agent is locked") || strings.Contains(err.Error(), "no identities specified") {
			return nil, false, nil
		}

		return nil, true, err
	}

	return plaintext, true, nil
}

// tryDecryptExternalIdentities attempts decryption using only non-keyring
// identities (SSH and passage) so a failed warm-session decryption never
// prompts for the native keyring passphrase or locks the warm agent session.
func (a *Age) tryDecryptExternalIdentities(ctx context.Context, ciphertext []byte) ([]byte, error) {
	if IsOnlyNative(ctx) {
		return nil, errors.New("external identities disabled")
	}

	ext := make(map[string]age.Identity)
	if a.loadSSHKeys || a.sshKeyPath != "" {
		if sshIDs, err := a.getSSHIdentities(ctx); err == nil {
			maps.Copy(ext, sshIDs)
		}
	}
	if psIDs, err := a.getPassageIdentities(ctx); err == nil {
		maps.Copy(ext, psIDs)
	}
	if len(ext) == 0 {
		return nil, errors.New("no external identities available")
	}

	return a.decrypt(ciphertext, orderedIdentities(ctx, ext)...)
}

func (a *Age) setInProcessSession(source string, ids []age.Identity) {
	a.sessionMu.Lock()
	clear(a.sessionIdentities)
	a.sessionIdentities = slices.Clone(ids)
	a.sessionSource = source
	a.sessionUnlocked = true
	a.sessionMu.Unlock()
}

func (a *Age) clearInProcessSession() {
	a.sessionMu.Lock()
	clear(a.sessionIdentities)
	a.sessionIdentities = nil
	a.sessionSource = ""
	a.sessionUnlocked = false
	a.sessionMu.Unlock()
}

func (a *Age) hasInProcessSession(source string) bool {
	if source == "" {
		return false
	}

	a.sessionMu.RLock()
	unlocked := a.sessionUnlocked && a.sessionSource == source
	a.sessionMu.RUnlock()

	return unlocked
}

func (a *Age) inProcessSessionIdentities(ctx context.Context) ([]age.Identity, bool) {
	a.sessionMu.RLock()
	if !a.sessionUnlocked {
		a.sessionMu.RUnlock()

		return nil, false
	}
	expected := a.sessionSource
	ids := slices.Clone(a.sessionIdentities)
	a.sessionMu.RUnlock()

	current, err := a.sessionFingerprint(ctx)
	if err != nil || current != expected {
		a.clearInProcessSession()

		return nil, false
	}

	return ids, true
}
