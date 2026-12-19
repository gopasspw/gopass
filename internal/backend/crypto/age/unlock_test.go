package age

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/age/agent"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupPassphraseAgeForUnlock(t *testing.T, passphrase string) (*Age, *age.X25519Identity, *atomic.Int32) {
	t.Helper()

	a := newTestAge(t)
	a.pwCallback = func(_ string, _ bool) ([]byte, error) {
		return []byte(passphrase), nil
	}

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	require.NoError(t, a.addIdentity(t.Context(), id))
	// Clear recipient cache so tests verify Encrypt/Set warming cleanly.
	_ = a.recpCache.Remove(idRecpCacheKey)

	var promptCalls atomic.Int32
	a.SetPasswordCallback(func(_ string, _ bool) ([]byte, error) {
		promptCalls.Add(1)
		t.Errorf("unexpected interactive password callback invocation")

		return nil, assert.AnError
	})

	return a, id, &promptCalls
}

func TestAgeUnlockStatusAndInProcessSession(t *testing.T) {
	const passphrase = "correct-horse-battery-staple"
	a, id, promptCalls := setupPassphraseAgeForUnlock(t, passphrase)

	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "age.agent-enabled", "false"))
	ctx := cfg.WithConfig(t.Context())

	// 1. Locked passphrase-protected keyring reports NeedsPassphrase=true, Unlocked=false
	// without invoking the password callback.
	st, err := a.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, "age", st.Backend)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)
	assert.Equal(t, int32(0), promptCalls.Load())

	// 2. Empty and wrong passphrases fail with backend.ErrInvalidPassphrase
	// without invoking the password callback or leaking the passphrase.
	err = a.UnlockWithPassphrase(ctx, nil)
	require.ErrorIs(t, err, backend.ErrInvalidPassphrase)

	wrong := []byte("wrong-secret-candidate")
	err = a.UnlockWithPassphrase(ctx, wrong)
	require.ErrorIs(t, err, backend.ErrInvalidPassphrase)
	assert.NotContains(t, err.Error(), "wrong-secret-candidate")
	assert.Equal(t, int32(0), promptCalls.Load())

	st, err = a.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)

	// 3. Valid passphrase unlocks the in-process session and warms Decrypt & Encrypt
	// with zero interactive prompts.
	pwBytes := []byte(passphrase)
	require.NoError(t, a.UnlockWithPassphrase(ctx, pwBytes))
	assert.Equal(t, int32(0), promptCalls.Load())

	st, err = a.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.True(t, st.Unlocked)

	plaintext := []byte("age in-process unlocked secret")
	ciphertext, err := a.Encrypt(ctx, plaintext, []string{id.Recipient().String()})
	require.NoError(t, err)

	got, err := a.Decrypt(ctx, ciphertext)
	require.NoError(t, err)
	assert.Equal(t, plaintext, got)
	assert.Equal(t, int32(0), promptCalls.Load())

	// Failed decrypt of ciphertext for an unrelated recipient must NOT clear
	// the in-process session or trigger a passphrase prompt.
	otherID, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	unrelatedCiphertext := encryptToRecipient(t, otherID.Recipient(), []byte("not ours"))
	_, err = a.Decrypt(ctx, unrelatedCiphertext)
	require.Error(t, err)
	assert.Equal(t, int32(0), promptCalls.Load())

	st, err = a.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.Unlocked, "unrelated decrypt failure must keep in-process session unlocked")

	// 4. Modifying the keyring on disk invalidates the in-process session.
	originalKeyring, err := os.ReadFile(a.identity)
	require.NoError(t, err)

	id2, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	rec, err := a.scryptRecipientFactory(passphrase)
	require.NoError(t, err)
	updatedKeyring, err := a.encrypt([]byte(id.String()+"\n"+id2.String()+"\n"), rec)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(a.identity, updatedKeyring, 0o600))

	st, err = a.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked, "modifying keyring on disk must invalidate in-process session")

	// Restore and re-unlock to verify Lock().
	require.NoError(t, os.WriteFile(a.identity, originalKeyring, 0o600))
	require.NoError(t, a.UnlockWithPassphrase(ctx, []byte(passphrase)))

	st, err = a.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.Unlocked)

	// 5. Lock() clears the in-process session immediately.
	a.Lock()

	st, err = a.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)
	assert.Equal(t, int32(0), promptCalls.Load())

	// 6. With age.agent-enabled=true but no running agent daemon, explicit
	// unlock falls back to the in-process session so Get/Set still succeed
	// with zero prompts and Lock() clears it cleanly.
	cfgAgentMissing := config.NewInMemory()
	require.NoError(t, cfgAgentMissing.Set("", "age.agent-enabled", "true"))
	ctxAgentMissing := cfgAgentMissing.WithConfig(t.Context())

	require.NoError(t, a.UnlockWithPassphrase(ctxAgentMissing, []byte(passphrase)))
	st, err = a.UnlockStatus(ctxAgentMissing)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.True(t, st.Unlocked)

	gotFallback, err := a.Decrypt(ctxAgentMissing, ciphertext)
	require.NoError(t, err)
	assert.Equal(t, plaintext, gotFallback)
	assert.Equal(t, int32(0), promptCalls.Load())

	a.Lock()
	st, err = a.UnlockStatus(ctxAgentMissing)
	require.NoError(t, err)
	assert.False(t, st.Unlocked)
}

func TestAgeUnlockStatusAndAgentSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("age agent requires Unix sockets")
	}

	useShortTempDir(t)

	const passphrase = "agent-unlock-passphrase"
	a, id, promptCalls := setupPassphraseAgeForUnlock(t, passphrase)

	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "age.agent-enabled", "true"))
	require.NoError(t, cfg.Set("", "age.agent-timeout", "60"))
	ctx := cfg.WithConfig(t.Context())

	ag := startFreshAgent(t)
	defer ag.Shutdown(ctx)

	// 1. Fresh empty agent must report Unlocked=false.
	st, err := a.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, "age", st.Backend)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)
	assert.Equal(t, int32(0), promptCalls.Load())

	// 2. Wrong passphrase fails with ErrInvalidPassphrase and keeps agent locked.
	err = a.UnlockWithPassphrase(ctx, []byte("wrong-agent-passphrase"))
	require.ErrorIs(t, err, backend.ErrInvalidPassphrase)
	assert.Equal(t, int32(0), promptCalls.Load())

	st, err = a.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.False(t, st.Unlocked)

	// 3. Valid passphrase warms the running age-agent session (and leaves no
	// unexpiring in-process copy).
	require.NoError(t, a.UnlockWithPassphrase(ctx, []byte(passphrase)))
	assert.False(t, a.hasInProcessSession("any"))
	assert.Equal(t, int32(0), promptCalls.Load())

	st, err = a.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.True(t, st.Unlocked)

	// Subsequent Decrypt and Encrypt succeed via the warmed agent with zero prompts.
	plaintext := []byte("agent-warmed secret")
	ciphertext, err := a.Encrypt(ctx, plaintext, []string{id.Recipient().String()})
	require.NoError(t, err)

	got, err := a.Decrypt(ctx, ciphertext)
	require.NoError(t, err)
	assert.Equal(t, plaintext, got)
	assert.Equal(t, int32(0), promptCalls.Load())

	// Failed decrypt of ciphertext for an unrelated recipient must NOT lock
	// the warm agent session or trigger a passphrase prompt.
	otherID, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	unrelatedCiphertext := encryptToRecipient(t, otherID.Recipient(), []byte("not ours"))
	_, err = a.Decrypt(ctx, unrelatedCiphertext)
	require.Error(t, err)
	assert.Equal(t, int32(0), promptCalls.Load())

	st, err = a.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.Unlocked, "unrelated decrypt failure must keep warm agent session unlocked")

	// 4. A fresh Age instance (e.g. GUI startup) detects the already-unlocked
	// age-agent session non-interactively.
	a2, err := New(ctx, false, "")
	require.NoError(t, err)
	a2.identity = a.identity
	a2.SetPasswordCallback(func(_ string, _ bool) ([]byte, error) {
		t.Errorf("fresh instance must not prompt when agent session is already unlocked")

		return nil, assert.AnError
	})

	st2, err := a2.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st2.NeedsPassphrase)
	assert.True(t, st2.Unlocked)

	got2, err := a2.Decrypt(ctx, ciphertext)
	require.NoError(t, err)
	assert.Equal(t, plaintext, got2)

	// 5. Lock() locks the agent so UnlockStatus reports Unlocked=false.
	a.Lock()

	st, err = a.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)

	// 6. Standard CLI load-identities unlock is also detected as Unlocked=true.
	client := agent.NewClient()
	token, err := client.BeginSession()
	require.NoError(t, err)
	require.NoError(t, client.LoadIdentitiesWithToken(id.String(), 60, token))

	st, err = a.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.True(t, st.Unlocked)

	got3, err := a.Decrypt(ctx, ciphertext)
	require.NoError(t, err)
	assert.Equal(t, plaintext, got3)
	assert.Equal(t, int32(0), promptCalls.Load())

	// 7. Auto-lock timeout expires the warmed agent session cleanly.
	require.NoError(t, cfg.Set("", "age.agent-timeout", "1"))
	ctxShort := cfg.WithConfig(t.Context())
	require.NoError(t, a.UnlockWithPassphrase(ctxShort, []byte(passphrase)))

	st, err = a.UnlockStatus(ctxShort)
	require.NoError(t, err)
	assert.True(t, st.Unlocked)

	require.Eventually(t, func() bool {
		cur, e := a.UnlockStatus(ctxShort)

		return e == nil && cur.NeedsPassphrase && !cur.Unlocked
	}, 3*time.Second, 50*time.Millisecond)
}

func TestAgeUnlockStatusNonPassphraseCases(t *testing.T) {
	t.Run("missing identity file", func(t *testing.T) {
		a := newTestAge(t)
		st, err := a.UnlockStatus(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "age", st.Backend)
		assert.False(t, st.NeedsPassphrase)
		assert.True(t, st.Unlocked)
		require.NoError(t, a.UnlockWithPassphrase(t.Context(), nil))
	})

	t.Run("recipient protected keyring never prompts or touches hardware", func(t *testing.T) {
		a := newTestAge(t)
		wrapper := keyringTestIdentity(t)
		software := keyringTestIdentity(t)
		bootstrap := filepath.Join(t.TempDir(), "unlock.txt")
		writeBootstrapIdentity(t, bootstrap, wrapper)
		ctx := protectedKeyringContext(t, bootstrap, wrapper.Recipient().String())
		require.NoError(t, a.saveIdentities(ctx, []string{software.String()}, true))

		a.SetPasswordCallback(func(_ string, _ bool) ([]byte, error) {
			t.Errorf("recipient-protected keyring must not prompt")

			return nil, assert.AnError
		})

		st, err := a.UnlockStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, "age", st.Backend)
		assert.False(t, st.NeedsPassphrase)
		assert.True(t, st.Unlocked)
		require.NoError(t, a.UnlockWithPassphrase(ctx, nil))
	})

	t.Run("external identity provider reports no local passphrase needed", func(t *testing.T) {
		a := newTestAge(t)
		id, err := age.GenerateX25519Identity()
		require.NoError(t, err)
		require.NoError(t, a.addIdentity(t.Context(), id))

		prov := &testIdentityProvider{
			identities: []age.Identity{id},
			recipients: []string{id.Recipient().String()},
		}
		ctx := WithIdentityProvider(t.Context(), prov)

		st, err := a.UnlockStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, "age", st.Backend)
		assert.False(t, st.NeedsPassphrase)
		assert.True(t, st.Unlocked)
		require.NoError(t, a.UnlockWithPassphrase(ctx, nil))
	})
}

func TestAgeUnlockConcurrentRace(t *testing.T) {
	const passphrase = "race-test-passphrase"
	a, id, _ := setupPassphraseAgeForUnlock(t, passphrase)
	// Concurrent Lock() can legitimately leave Decrypt temporarily locked, so
	// return an error without failing the test if the fallback callback fires.
	a.SetPasswordCallback(func(_ string, _ bool) ([]byte, error) {
		return nil, assert.AnError
	})

	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "age.agent-enabled", "false"))
	ctx := cfg.WithConfig(t.Context())

	require.NoError(t, a.UnlockWithPassphrase(ctx, []byte(passphrase)))
	ciphertext := encryptToRecipient(t, id.Recipient(), []byte("concurrent secret"))

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				_, _ = a.UnlockStatus(ctx)
				_, _ = a.Decrypt(ctx, ciphertext)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 5 {
			_ = a.UnlockWithPassphrase(ctx, []byte(passphrase))
			a.Lock()
			_ = a.UnlockWithPassphrase(ctx, []byte(passphrase))
		}
	}()
	wg.Wait()
}

type testIdentityProvider struct {
	identities []age.Identity
	recipients []string
}

func (p *testIdentityProvider) Identities(_ context.Context) ([]age.Identity, error) {
	return p.identities, nil
}

func (p *testIdentityProvider) Recipients(_ context.Context) ([]string, error) {
	return p.recipients, nil
}

func (p *testIdentityProvider) Lock() error {
	return nil
}
