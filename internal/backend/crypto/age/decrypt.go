package age

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"filippo.io/age"
	"github.com/gopasspw/gopass/internal/backend/crypto/age/agent"
	"github.com/gopasspw/gopass/internal/backend/crypto/age/identityorder"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/debug"
)

// Decrypt will attempt to decrypt the given payload.
func (a *Age) Decrypt(ctx context.Context, ciphertext []byte) ([]byte, error) {
	if p := a.identityProvider(ctx); p != nil {
		ids, err := p.Identities(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to get identities from provider: %w", err)
		}
		if len(ids) == 0 {
			return nil, fmt.Errorf("failed to decrypt: identity provider returned no identities")
		}

		return a.decrypt(ciphertext, ids...)
	}

	if config.UserBool(ctx, "age.agent-enabled") {
		plaintext, done, err := a.decryptViaAgent(ctx, ciphertext)
		if done {
			return plaintext, err
		}
	}

	ids, err := a.getAllIds(ctx)
	if err != nil {
		return nil, err
	}

	plaintext, err := a.decrypt(ciphertext, ids...)
	if err != nil {
		return nil, err
	}

	if config.UserBool(ctx, "age.agent-enabled") {
		a.sendUnlockedSSHIdentities(ids)
	}

	return plaintext, nil
}

func (a *Age) decryptViaAgent(ctx context.Context, ciphertext []byte) ([]byte, bool, error) {
	session, err := a.usesKeyringSession(ctx)
	if err != nil {
		_ = agent.NewClient().Lock()

		return nil, true, err
	}
	if session {
		plaintext, err := a.decryptWithSession(ctx, ciphertext)

		return plaintext, true, err
	}
	if plaintext, handled, err := a.tryDecryptWithWarmSession(ctx, ciphertext); handled {
		if err == nil {
			return plaintext, true, nil
		}
		debug.Log("failed to decrypt with warm agent session: %s", err)
		if extPlaintext, extErr := a.tryDecryptExternalIdentities(ctx, ciphertext); extErr == nil {
			return extPlaintext, true, nil
		}

		return nil, true, err
	}

	plaintext, err := a.decryptWithAgent(ctx, ciphertext)
	if err == nil {
		return plaintext, true, nil
	}
	debug.Log("failed to decrypt with agent: %s", err)
	debug.Log("falling back to direct decryption")

	return nil, false, nil
}

// sendUnlockedSSHIdentities transfers only encrypted SSH identities that were
// actually used by the successful local decrypt. This avoids prompting for or
// exposing unrelated SSH keys. Failure is deliberately non-fatal: an older
// agent will reject the new command, while the local decrypt remains valid.
func (a *Age) sendUnlockedSSHIdentities(ids []age.Identity) {
	client := agent.NewClient()
	for _, id := range ids {
		sshID, ok := id.(*agentSSHIdentity)
		if !ok {
			continue
		}

		privateKey, err := sshID.takePrivateKey()
		if err != nil {
			debug.Log("failed to serialize unlocked SSH identity for agent transfer: %s", err)

			continue
		}
		if len(privateKey) == 0 {
			continue
		}
		err = client.SendSSHIdentity(privateKey)
		clear(privateKey)
		if err != nil {
			debug.Log("failed to send unlocked SSH identity to agent: %s", err)
		}
	}
}

func (a *Age) decryptWithAgent(ctx context.Context, ciphertext []byte) ([]byte, error) {
	client := agent.NewClient()
	// A running agent does not learn of a changed age.agent-timeout otherwise.
	if err := client.SetTimeout(agentTimeout(ctx)); err != nil {
		_ = client.Lock()

		return nil, fmt.Errorf("failed to set agent timeout: %w", err)
	}

	plaintext, err := client.Decrypt(ciphertext)
	if err == nil {
		return plaintext, nil
	}

	if !strings.Contains(err.Error(), "agent is locked") &&
		!strings.Contains(err.Error(), "no identities specified") {
		debug.Log("failed to decrypt with agent: %s", err)

		return nil, err
	}

	debug.Log("agent is locked, trying to unlock")
	if err := a.loadAgent(ctx, client); err != nil {
		return nil, err
	}

	return client.Decrypt(ciphertext)
}

// agentTimeout returns the configured idle timeout of the agent in seconds.
func agentTimeout(ctx context.Context) int {
	return max(config.AsInt(config.UserString(ctx, "age.agent-timeout")), 0)
}

// loadAgent reads all identities, which can ask for a passphrase, and hands
// them to an agent that uses no keyring session. It leaves the agent unlocked
// with the configured timeout. The load is tied to this attempt: if a lock
// reaches the agent while the passphrase prompt is open, the agent stays locked.
func (a *Age) loadAgent(ctx context.Context, client *agent.Client) error {
	timeout := agentTimeout(ctx)
	caps, _ := client.Capabilities()
	if !caps.Has("load-identities") {
		return a.loadOldAgent(ctx, client, timeout)
	}

	token, err := client.BeginSession()
	if err != nil {
		return fmt.Errorf("failed to begin agent unlock: %w", err)
	}
	ids, err := a.getAllIds(ctx)
	if err != nil {
		return err
	}
	sIds, err := a.identitiesToString(ids)
	if err != nil {
		return err
	}
	if err := client.LoadIdentitiesWithToken(sIds, timeout, token); err != nil {
		return fmt.Errorf("failed to load identities into agent: %w", err)
	}

	return nil
}

// loadOldAgent serves an agent of an earlier release that is still running. It
// cannot tie the load to the unlock attempt.
func (a *Age) loadOldAgent(ctx context.Context, client *agent.Client, timeout int) error {
	ids, err := a.getAllIds(ctx)
	if err != nil {
		return err
	}
	sIds, err := a.identitiesToString(ids)
	if err != nil {
		return err
	}
	// SSH identities cannot be sent this way. Without any other identity
	// there is nothing to send, but the agent is still unlocked.
	if sIds != "" {
		if err := client.SendIdentities(sIds); err != nil {
			return fmt.Errorf("failed to send identities to agent: %w", err)
		}
	}
	if err := client.Unlock(); err != nil {
		return fmt.Errorf("failed to unlock agent: %w", err)
	}
	if err := client.SetTimeout(timeout); err != nil {
		_ = client.Lock()

		return fmt.Errorf("failed to set agent timeout: %w", err)
	}

	return nil
}

func (a *Age) decrypt(ciphertext []byte, ids ...age.Identity) ([]byte, error) {
	debug.V(1).Log("decrypting with %d ids", len(ids))

	out := &bytes.Buffer{}
	f := bytes.NewReader(ciphertext)
	r, err := age.Decrypt(f, identityorder.Preserve(ids)...)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt: %w", err)
	}
	n, err := io.Copy(out, r)
	if err != nil {
		return nil, fmt.Errorf("failed to write plaintext to buffer: %w", err)
	}
	debug.V(1).Log("Decrypted %d bytes of ciphertext to %d bytes of plaintext", len(ciphertext), n)

	return out.Bytes(), nil
}

// keyringPassphraseAttempts returns how many times the keyring passphrase may be
// asked before the unlock fails. A mis-typed passphrase is common with long
// keyring passphrases, so the default matches the three tries gpg-agent grants.
// Values below one fall back to the default instead of locking the user out.
func keyringPassphraseAttempts(ctx context.Context) int {
	const defaultAttempts = 3

	if attempts := config.Int(ctx, "age.keyring-passphrase-attempts"); attempts > 0 {
		return attempts
	}

	return defaultAttempts
}

// decryptFile decrypts a passphrase- or recipient-encrypted age keyring.
// pwcb is called to obtain the passphrase; ppcb is invoked on a decrypt failure
// so cached passwords can be invalidated.
func (a *Age) decryptFile(ctx context.Context, filename string, pwcb func(string, bool) ([]byte, error), ppcb func(string)) ([]byte, error) {
	ciphertext, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	debug.V(1).Log("read %d bytes from %s", len(ciphertext), filename)

	passphrase, err := keyringUsesPassphrase(ciphertext)
	if err != nil {
		return nil, err
	}
	if !passphrase {
		ids, err := a.keyringUnlockIdentities(ctx)
		if err != nil {
			return nil, err
		}

		return a.decrypt(ciphertext, ids...)
	}

	return a.decryptPassphraseCiphertext(filename, ciphertext, keyringPassphraseAttempts(ctx), pwcb, ppcb)
}

func (a *Age) decryptPassphraseCiphertext(filename string, ciphertext []byte, attempts int, pwcb func(string, bool) ([]byte, error), ppcb func(string)) ([]byte, error) {
	if attempts < 1 {
		attempts = 1
	}
	for attempt := 1; ; attempt++ {
		pw, err := pwcb(filename, false)
		if err != nil {
			return nil, err
		}

		id, err := age.NewScryptIdentity(string(pw))
		if err != nil {
			return nil, err
		}

		plaintext, err := a.decrypt(ciphertext, id)
		if err == nil {
			return plaintext, nil
		}

		// A wrong passphrase is the only failure worth another prompt: a
		// corrupted keyring rejects every passphrase alike, so retrying it
		// would only waste the user's attempts.
		var noMatch *age.NoIdentityMatchError
		if attempt >= attempts || !errors.As(err, &noMatch) {
			ppcb(filename)

			return nil, err
		}
		debug.Log("wrong passphrase for %s (attempt %d/%d), asking again", filename, attempt, attempts)
		ppcb(filename)
	}
}

func (a *Age) getAllIds(ctx context.Context) ([]age.Identity, error) {
	ids, err := a.getAllIdentities(ctx)
	if err != nil {
		return nil, err
	}

	// Go map iteration is randomized, so we need to establish a stable
	// and user-controllable order before handing the identities to age
	// (see https://github.com/gopasspw/gopass/issues/3393).
	return orderedIdentities(ctx, ids), nil
}
