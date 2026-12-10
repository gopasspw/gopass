package age

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// interactiveIdentity models a plugin identity without requiring a hardware
// token or external plugin executable. It can unwrap a real encrypted file key.
type interactiveIdentity struct {
	age.Identity
	calls int
	err   error
}

func (id *interactiveIdentity) Unwrap(stanzas []*age.Stanza) ([]byte, error) {
	id.calls++
	if id.err != nil {
		return nil, id.err
	}

	return id.Identity.Unwrap(stanzas)
}

func TestDecryptIdentityOrder(t *testing.T) {
	t.Parallel()

	native, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	pluginKey, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	backend := &Age{}
	plaintext := []byte("identity order regression")
	// Both identities match the ciphertext. Native-first sorting would bypass
	// the preferred interactive identity even though it can decrypt this entry.
	ciphertext, err := backend.encrypt(plaintext, native.Recipient(), pluginKey.Recipient())
	require.NoError(t, err)
	fatal := errors.New("authentication cancelled")

	for _, tc := range []struct {
		name        string
		nativeFirst bool
		pluginError error
		wantCalls   int
		wantError   error
	}{
		{name: "interactive first", wantCalls: 1},
		{name: "native first", nativeFirst: true},
		{name: "nonmatching interactive falls back", pluginError: age.ErrIncorrectIdentity, wantCalls: 1},
		{name: "authentication error stops decryption", pluginError: fatal, wantCalls: 1, wantError: fatal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			interactive := &interactiveIdentity{Identity: pluginKey, err: tc.pluginError}
			ids := []age.Identity{interactive, native}
			if tc.nativeFirst {
				ids = []age.Identity{native, interactive}
			}

			got, err := backend.decrypt(ciphertext, ids...)
			if tc.wantError != nil {
				require.ErrorIs(t, err, tc.wantError)
				assert.Nil(t, got)
			} else {
				require.NoError(t, err)
				assert.Equal(t, plaintext, got)
			}
			assert.Equal(t, tc.wantCalls, interactive.calls)
		})
	}
}

func TestDecryptScryptIdentity(t *testing.T) {
	t.Parallel()

	const passphrase = "test keyring passphrase"
	recipient, err := age.NewScryptRecipient(passphrase)
	require.NoError(t, err)
	// Keep the test inexpensive without changing production keyring settings.
	recipient.SetWorkFactor(10)
	id, err := age.NewScryptIdentity(passphrase)
	require.NoError(t, err)
	backend := &Age{}
	plaintext := []byte("test keyring identities")
	ciphertext, err := backend.encrypt(plaintext, recipient)
	require.NoError(t, err)
	got, err := backend.decrypt(ciphertext, id)
	require.NoError(t, err)
	assert.Equal(t, plaintext, got)
}

// promptSequence returns a password callback that hands out passphrases in
// order, repeating the last one, and records how often it was asked.
func promptSequence(passphrases ...string) (func(string, bool) ([]byte, error), *int) {
	calls := 0

	return func(_ string, _ bool) ([]byte, error) {
		pw := passphrases[min(calls, len(passphrases)-1)]
		calls++

		return []byte(pw), nil
	}, &calls
}

// writeScryptKeyring encrypts plaintext with passphrase and writes it to a
// temporary keyring file.
func writeScryptKeyring(t *testing.T, passphrase string, plaintext []byte) string {
	t.Helper()

	recipient, err := age.NewScryptRecipient(passphrase)
	require.NoError(t, err)
	// Keep the test inexpensive without changing production keyring settings.
	recipient.SetWorkFactor(10)

	backend := &Age{}
	ciphertext, err := backend.encrypt(plaintext, recipient)
	require.NoError(t, err)

	path := filepath.Join(t.TempDir(), "keyring.age")
	require.NoError(t, os.WriteFile(path, ciphertext, 0o600))

	return path
}

func TestDecryptFileAsksAgainAfterAWrongPassphrase(t *testing.T) {
	t.Parallel()

	const passphrase = "correct horse battery staple"
	plaintext := []byte("keyring contents")
	path := writeScryptKeyring(t, passphrase, plaintext)

	pwcb, calls := promptSequence("wrong", passphrase)
	got, err := (&Age{}).decryptFile(t.Context(), path, pwcb, func(string) {})
	require.NoError(t, err)
	assert.Equal(t, plaintext, got)
	assert.Equal(t, 2, *calls)
}

func TestDecryptFileStopsAfterTheConfiguredAttempts(t *testing.T) {
	t.Parallel()

	path := writeScryptKeyring(t, "correct horse battery staple", []byte("keyring contents"))

	cfg := config.NewInMemory()
	require.NoError(t, cfg.SetEnv("age.keyring-passphrase-attempts", "2"))
	ctx := cfg.WithConfig(t.Context())

	pwcb, calls := promptSequence("wrong", "still wrong", "also wrong")
	got, err := (&Age{}).decryptFile(ctx, path, pwcb, func(string) {})
	require.Error(t, err)
	assert.Nil(t, got)
	assert.Equal(t, 2, *calls, "a wrong passphrase must not be asked more often than configured")
}

func TestDecryptFileDoesNotRetryACorruptKeyring(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "corrupt.age")
	require.NoError(t, os.WriteFile(path, []byte("age-encryption.org/v1\n-> scrypt"), 0o600))

	pwcb, calls := promptSequence("whatever")
	got, err := (&Age{}).decryptFile(t.Context(), path, pwcb, func(string) {})
	require.Error(t, err)
	assert.Nil(t, got)
	assert.Equal(t, 0, *calls, "a corrupt keyring must not consume passphrase attempts")
}

func TestKeyringPassphraseAttempts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value string
		want  int
	}{
		{name: "default", value: "", want: 3},
		{name: "configured", value: "1", want: 1},
		{name: "zero falls back to the default", value: "0", want: 3},
		{name: "negative falls back to the default", value: "-2", want: 3},
		{name: "unparsable falls back to the default", value: "many", want: 3},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := config.NewInMemory()
			if tc.value != "" {
				require.NoError(t, cfg.SetEnv("age.keyring-passphrase-attempts", tc.value))
			}

			assert.Equal(t, tc.want, keyringPassphraseAttempts(cfg.WithConfig(t.Context())))
		})
	}
}
