package openpgp

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenPGPUnlockStatusAndUnlockWithPassphrase(t *testing.T) {
	t.Parallel()

	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)
	dir := filepath.Join(t.TempDir(), "openpgp")

	var promptCalls atomic.Int32
	failingPrompter := func(_ context.Context, _ string) ([]byte, error) {
		promptCalls.Add(1)
		t.Errorf("unexpected interactive passphrase prompt")

		return nil, assert.AnError
	}

	o, err := New(Config{
		Dir:                dir,
		PassphrasePrompter: failingPrompter,
	})
	require.NoError(t, err)

	// 1. Missing secring reports NeedsPassphrase=false, Unlocked=true.
	st, err := o.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, "openpgp", st.Backend)
	assert.False(t, st.NeedsPassphrase)
	assert.True(t, st.Unlocked)
	require.NoError(t, o.UnlockWithPassphrase(ctx, nil))

	// 2. Generate passphrase-protected keypair and encrypt a test message.
	const passphrase = "openpgp-unlock-passphrase"
	fp, err := o.GenerateIdentity(ctx, "Alice", "alice@example.com", passphrase)
	require.NoError(t, err)

	plaintext := []byte("openpgp unlocked secret")
	ciphertext, err := o.Encrypt(ctx, plaintext, []string{fp})
	require.NoError(t, err)

	// 3. Locked encrypted secring reports NeedsPassphrase=true, Unlocked=false
	// without calling PassphrasePrompter.
	st, err = o.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, "openpgp", st.Backend)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)
	assert.Equal(t, int32(0), promptCalls.Load())

	// 4. Empty and wrong passphrases fail with backend.ErrInvalidPassphrase.
	err = o.UnlockWithPassphrase(ctx, nil)
	require.ErrorIs(t, err, backend.ErrInvalidPassphrase)

	err = o.UnlockWithPassphrase(ctx, []byte("wrong-openpgp-passphrase"))
	require.ErrorIs(t, err, backend.ErrInvalidPassphrase)
	assert.NotContains(t, err.Error(), "wrong-openpgp-passphrase")
	assert.Equal(t, int32(0), promptCalls.Load())

	st, err = o.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)

	// 5. Correct passphrase unlocks and warms Decrypt with zero prompter calls.
	require.NoError(t, o.UnlockWithPassphrase(ctx, []byte(passphrase)))
	assert.Equal(t, int32(0), promptCalls.Load())

	st, err = o.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.True(t, st.Unlocked)

	got, err := o.Decrypt(ctx, ciphertext)
	require.NoError(t, err)
	assert.Equal(t, plaintext, got)
	assert.Equal(t, int32(0), promptCalls.Load())

	// 6. Lock() clears cached unlocked keys so UnlockStatus reports Unlocked=false.
	o.Lock()

	st, err = o.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)
	assert.Equal(t, int32(0), promptCalls.Load())
}

func TestOpenPGPUnlockStatusUnencryptedAndProvider(t *testing.T) {
	t.Parallel()

	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)

	t.Run("unencrypted secring needs no passphrase", func(t *testing.T) {
		t.Parallel()

		o, err := New(Config{Dir: filepath.Join(t.TempDir(), "openpgp")})
		require.NoError(t, err)

		_, err = o.GenerateIdentity(ctx, "Bob", "bob@example.com", "")
		require.NoError(t, err)

		st, err := o.UnlockStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, "openpgp", st.Backend)
		assert.False(t, st.NeedsPassphrase)
		assert.True(t, st.Unlocked)
		require.NoError(t, o.UnlockWithPassphrase(ctx, nil))
	})

	t.Run("external key provider needs no local passphrase", func(t *testing.T) {
		t.Parallel()

		o, err := New(Config{Dir: filepath.Join(t.TempDir(), "openpgp")})
		require.NoError(t, err)

		_, err = o.GenerateIdentity(ctx, "Carol", "carol@example.com", "secret-pw")
		require.NoError(t, err)

		provCtx := WithKeyProvider(ctx, &stubOpenPGPKeyProvider{})
		st, err := o.UnlockStatus(provCtx)
		require.NoError(t, err)
		assert.Equal(t, "openpgp", st.Backend)
		assert.False(t, st.NeedsPassphrase)
		assert.True(t, st.Unlocked)
		require.NoError(t, o.UnlockWithPassphrase(provCtx, nil))
	})
}

func TestOpenPGPUnlockConcurrentRace(t *testing.T) {
	t.Parallel()

	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)
	o, err := New(Config{Dir: filepath.Join(t.TempDir(), "openpgp")})
	require.NoError(t, err)

	const passphrase = "concurrent-openpgp-pw"
	fp, err := o.GenerateIdentity(ctx, "Race", "race@example.com", passphrase)
	require.NoError(t, err)

	ciphertext, err := o.Encrypt(ctx, []byte("race secret"), []string{fp})
	require.NoError(t, err)
	require.NoError(t, o.UnlockWithPassphrase(ctx, []byte(passphrase)))

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				_, _ = o.UnlockStatus(ctx)
				_, _ = o.Decrypt(ctx, ciphertext)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 3 {
			_ = o.UnlockWithPassphrase(ctx, []byte(passphrase))
		}
	}()
	wg.Wait()
	o.Lock()
}

type stubOpenPGPKeyProvider struct{}

func (stubOpenPGPKeyProvider) Entities(_ context.Context) (openpgp.EntityList, error) {
	return nil, nil
}

func (stubOpenPGPKeyProvider) StoreEntity(_ context.Context, _ *openpgp.Entity) error {
	return nil
}

func (stubOpenPGPKeyProvider) Lock() error {
	return nil
}
