package age

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"filippo.io/age"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// inMemIdentityProvider is a thread-safe in-memory IdentityProvider that
// simulates a mobile hardware keystore (Secure Enclave / StrongBox) holding
// unwrapped age identity bytes in RAM until Lock() zeroes and releases them.
type inMemIdentityProvider struct {
	mu           sync.RWMutex
	rawKeys      [][]byte // mutable secret material zeroed on Lock()
	identities   []age.Identity
	recipients   []string
	locked       bool
	idErr        error
	recpErr      error
	lockErr      error
	idCalls      atomic.Int64
	recpCalls    atomic.Int64
	lockCalls    atomic.Int64
	zeroedChecks [][]byte // retained references to verify buffers were zeroed
}

func newInMemIdentityProvider(t *testing.T, ids ...age.Identity) *inMemIdentityProvider {
	t.Helper()

	p := &inMemIdentityProvider{}
	p.setIdentities(t, ids...)

	return p
}

func (p *inMemIdentityProvider) setIdentities(t *testing.T, ids ...age.Identity) {
	t.Helper()

	p.mu.Lock()
	defer p.mu.Unlock()

	p.rawKeys = nil
	p.zeroedChecks = nil
	p.identities = make([]age.Identity, 0, len(ids))
	p.recipients = make([]string, 0, len(ids))
	p.locked = false

	for _, id := range ids {
		s, ok := identityToString(id)
		require.True(t, ok, "test identity must be serializable")
		raw := []byte(s)
		p.rawKeys = append(p.rawKeys, raw)
		p.zeroedChecks = append(p.zeroedChecks, raw)
		p.identities = append(p.identities, id)

		recp := IdentityToRecipient(id)
		require.NotNil(t, recp)
		str, ok := recp.(interface{ String() string })
		require.True(t, ok)
		p.recipients = append(p.recipients, str.String())
	}
}

func (p *inMemIdentityProvider) Identities(_ context.Context) ([]age.Identity, error) {
	p.idCalls.Add(1)

	p.mu.RLock()
	defer p.mu.RUnlock()

	if p.idErr != nil {
		return nil, p.idErr
	}
	if p.locked {
		return nil, errors.New("provider is locked")
	}

	out := make([]age.Identity, len(p.identities))
	copy(out, p.identities)

	return out, nil
}

func (p *inMemIdentityProvider) Recipients(_ context.Context) ([]string, error) {
	p.recpCalls.Add(1)

	p.mu.RLock()
	defer p.mu.RUnlock()

	if p.recpErr != nil {
		return nil, p.recpErr
	}

	out := make([]string, len(p.recipients))
	copy(out, p.recipients)

	return out, nil
}

func (p *inMemIdentityProvider) Lock() error {
	p.lockCalls.Add(1)

	p.mu.Lock()
	defer p.mu.Unlock()

	for _, buf := range p.rawKeys {
		clear(buf)
	}
	p.rawKeys = nil
	p.identities = nil
	p.locked = true

	return p.lockErr
}

func TestIdentityProviderContext(t *testing.T) {
	t.Parallel()

	assert.Nil(t, IdentityProviderFromContext(nil)) //nolint:staticcheck // testing nil ctx safety
	assert.Nil(t, IdentityProviderFromContext(t.Context()))

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	p := newInMemIdentityProvider(t, id)

	ctx := WithIdentityProvider(t.Context(), p)
	assert.Same(t, p, IdentityProviderFromContext(ctx))
}

func TestIdentityProviderLifecycle(t *testing.T) {
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	t.Setenv("PATH", "")

	x25519ID, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	hybridID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	p := newInMemIdentityProvider(t, x25519ID, hybridID)
	ctx := WithIdentityProvider(config.NewInMemory().WithConfig(t.Context()), p)

	a, err := New(ctx, true, "")
	require.NoError(t, err)
	assert.Nil(t, a.askPass, "askPass must not be initialized when IdentityProvider is active")

	// ListIdentities and FindRecipients use Recipients() without unwrapping private keys.
	listed, err := a.ListIdentities(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{x25519ID.Recipient().String(), hybridID.Recipient().String()}, listed)
	assert.Zero(t, p.idCalls.Load(), "ListIdentities must not call provider.Identities")

	found, err := a.FindRecipients(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, listed, found)

	matched, err := a.FindIdentities(ctx, x25519ID.Recipient().String(), "age1notmatching")
	require.NoError(t, err)
	assert.Equal(t, []string{x25519ID.Recipient().String()}, matched)
	assert.Zero(t, p.idCalls.Load(), "FindIdentities must not call provider.Identities")

	// Encrypt and Decrypt round-trip for X25519 and Hybrid recipients.
	plaintext := []byte("top secret mobile payload\nuser: alice\n")
	ct, err := a.Encrypt(ctx, plaintext, []string{x25519ID.Recipient().String()})
	require.NoError(t, err)
	assert.Zero(t, p.idCalls.Load(), "Encrypt must not call provider.Identities")

	got, err := a.Decrypt(ctx, ct)
	require.NoError(t, err)
	assert.Equal(t, plaintext, got)
	assert.Equal(t, int64(1), p.idCalls.Load())

	ctHybrid, err := a.Encrypt(ctx, plaintext, []string{hybridID.Recipient().String()})
	require.NoError(t, err)

	gotHybrid, err := a.Decrypt(ctx, ctHybrid)
	require.NoError(t, err)
	assert.Equal(t, plaintext, gotHybrid)

	// Identities() delegates directly to provider.
	ids, err := a.Identities(ctx)
	require.NoError(t, err)
	assert.Len(t, ids, 2)

	// Lock() invokes provider.Lock() and zeroes raw key buffers.
	a.Lock()
	assert.Equal(t, int64(1), p.lockCalls.Load())
	for i, buf := range p.zeroedChecks {
		for j, b := range buf {
			require.Zero(t, b, "raw key buffer %d byte %d was not zeroed on Lock()", i, j)
		}
	}

	// Decrypt must fail closed after Lock().
	_, err = a.Decrypt(ctx, ct)
	require.Error(t, err)
}

func TestIdentityProviderIsolationNoSubprocessOrLocalFiles(t *testing.T) {
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	// Empty PATH guarantees any attempt to spawn an external binary (age-plugin-*,
	// pinentry, gpg-connect-agent, etc.) would fail.
	t.Setenv("PATH", "")

	// Populate a corrupt local identities file, a .passage/identities file, and a
	// fake ~/.ssh directory to prove none of them are read.
	ageDir := filepath.Join(td, ".config", "gopass", "age")
	require.NoError(t, os.MkdirAll(ageDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(ageDir, "identities"), []byte("not-a-valid-age-file"), 0o600))

	passageDir := filepath.Join(td, ".passage")
	require.NoError(t, os.MkdirAll(passageDir, 0o700))
	localID, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(passageDir, "identities"), []byte(localID.String()+"\n"), 0o600))

	sshDir := filepath.Join(td, ".ssh")
	require.NoError(t, os.MkdirAll(sshDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(sshDir, "id_ed25519.pub"), []byte(testValidSSHPubKey(t)+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(sshDir, "id_ed25519"), []byte("corrupt-ssh-key"), 0o600))

	providerID, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	p := newInMemIdentityProvider(t, providerID)

	// Enable age.agent-enabled and install a launcher that fails the test if ever invoked.
	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "age.agent-enabled", "true"))
	require.NoError(t, cfg.Set("", "age.plugins", "yubikey"))

	var launcherCalled atomic.Bool
	ctx := cfg.WithConfig(t.Context())
	ctx = WithAgentLauncher(ctx, func(context.Context) error {
		launcherCalled.Store(true)

		return errors.New("agent launcher must not be called with IdentityProvider")
	})
	ctx = WithIdentityProvider(ctx, p)

	a, err := New(ctx, true, sshDir)
	require.NoError(t, err)
	assert.False(t, launcherCalled.Load(), "tryStartAgent must be skipped when IdentityProvider is active")

	// ListIdentities returns ONLY the provider recipient (neither ~/.ssh nor ~/.passage nor local identities).
	listed, err := a.ListIdentities(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{providerID.Recipient().String()}, listed)

	// Encrypting to a plugin recipient must fail closed without executing age-plugin-*.
	pluginRecp := "age1yubikey1qt2r3tfk7wvlykudm7ew28dqqm3h8ln9zfsxsq4lcd2w8rh4n4hhz46ur24"
	_, err = a.Encrypt(ctx, []byte("secret"), []string{providerID.Recipient().String(), pluginRecp})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not supported when an identity provider is active")

	// FindRecipients must reject plugin recipients without touching plugin binaries.
	found, err := a.FindRecipients(ctx, pluginRecp, providerID.Recipient().String())
	require.NoError(t, err)
	assert.Equal(t, []string{providerID.Recipient().String()}, found)

	// GenerateIdentity must refuse to write local identity files.
	_, err = a.GenerateIdentity(ctx, "Test", "test@example.com", "pw")
	require.ErrorIs(t, err, backend.ErrNotSupported)
	_, err = a.GenerateHybridIdentity(ctx, "pw")
	require.ErrorIs(t, err, backend.ErrNotSupported)

	// Encrypting to localID (from ~/.passage/identities) must fail with ErrNoLocalIdentity
	// because ~/.passage/identities is ignored.
	_, err = a.Encrypt(ctx, []byte("secret"), []string{localID.Recipient().String()})
	require.ErrorIs(t, err, ErrNoLocalIdentity)

	// Even with --force, Decrypt must fail because ~/.passage/identities is not consulted.
	ctLocal, err := a.Encrypt(ctxutil.WithForce(ctx, true), []byte("secret"), []string{localID.Recipient().String()})
	require.NoError(t, err)
	_, err = a.Decrypt(ctx, ctLocal)
	require.Error(t, err)

	// Lock must not touch age-agent and must call provider.Lock().
	a.Lock()
	assert.Equal(t, int64(1), p.lockCalls.Load())
	assert.False(t, launcherCalled.Load())
}

func TestIdentityProviderFailClosed(t *testing.T) {
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	t.Setenv("PATH", "")

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	p := newInMemIdentityProvider(t, id)
	ctx := WithIdentityProvider(config.NewInMemory().WithConfig(t.Context()), p)

	a, err := New(ctx, false, "")
	require.NoError(t, err)

	ct, err := a.Encrypt(ctx, []byte("payload"), []string{id.Recipient().String()})
	require.NoError(t, err)

	t.Run("Identities error fails closed", func(t *testing.T) {
		p.mu.Lock()
		p.idErr = errors.New("biometric authentication canceled")
		p.mu.Unlock()
		t.Cleanup(func() {
			p.mu.Lock()
			p.idErr = nil
			p.mu.Unlock()
		})

		_, err := a.Decrypt(ctx, ct)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "biometric authentication canceled")
	})

	t.Run("empty Identities fails closed", func(t *testing.T) {
		emptyProvider := &inMemIdentityProvider{}
		emptyCtx := WithIdentityProvider(config.NewInMemory().WithConfig(t.Context()), emptyProvider)

		_, err := a.Decrypt(emptyCtx, ct)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no identities")
	})

	t.Run("Recipients error fails closed", func(t *testing.T) {
		p.mu.Lock()
		p.recpErr = errors.New("keystore unavailable")
		p.mu.Unlock()
		t.Cleanup(func() {
			p.mu.Lock()
			p.recpErr = nil
			p.mu.Unlock()
		})

		_, err := a.Encrypt(ctx, []byte("payload"), []string{id.Recipient().String()})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "keystore unavailable")

		_, err = a.ListIdentities(ctx)
		require.Error(t, err)

		_, err = a.FindIdentities(ctx, id.Recipient().String())
		require.Error(t, err)

		_, err = a.FindRecipients(ctx)
		require.Error(t, err)
	})
}

func TestIdentityProviderConcurrentRaceSafety(t *testing.T) {
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	t.Setenv("PATH", "")

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	recp := id.Recipient().String()

	p := newInMemIdentityProvider(t, id)
	ctx := WithIdentityProvider(config.NewInMemory().WithConfig(t.Context()), p)

	a, err := New(ctx, false, "")
	require.NoError(t, err)

	seedCT, err := a.Encrypt(ctx, []byte("concurrent-secret"), []string{recp})
	require.NoError(t, err)

	const workers = 8
	const iters = 25
	var wg sync.WaitGroup

	// Concurrent encrypt + decrypt + list + find workers.
	for range workers {
		wg.Go(func() {
			for range iters {
				ct, encErr := a.Encrypt(ctx, []byte("concurrent-secret"), []string{recp})
				if encErr == nil {
					_, _ = a.Decrypt(ctx, ct)
				}
				_, _ = a.Decrypt(ctx, seedCT)
				_, _ = a.ListIdentities(ctx)
				_, _ = a.FindRecipients(ctx)
				_, _ = a.FindIdentities(ctx, recp)
			}
		})
	}

	// Concurrent Lock / re-unlock cycling to verify zero data races.
	wg.Go(func() {
		for range iters {
			a.Lock()
			p.setIdentities(t, id)
		}
	})

	wg.Wait()

	// Ensure final unlocked state still decrypts cleanly.
	p.setIdentities(t, id)
	got, err := a.Decrypt(ctx, seedCT)
	require.NoError(t, err)
	assert.Equal(t, []byte("concurrent-secret"), got)
}
