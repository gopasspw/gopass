package leaf

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSet(t *testing.T) {
	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)

	s, err := createSubStore(t)
	require.NoError(t, err)

	sec := secrets.NewAKV()
	sec.SetPassword("foo")
	_, err = sec.Write([]byte("bar"))
	require.NoError(t, err)
	require.NoError(t, s.Set(ctx, "zab/zab", sec))

	require.Error(t, s.Set(ctx, "../../../../../etc/passwd", sec))
	require.Error(t, s.Set(ctx, "", sec))
	require.Error(t, s.Set(ctx, "dir/", sec))
	require.Error(t, s.Set(ctx, ".", sec))

	require.NoError(t, s.Set(ctx, "zab", sec))
}

// TestSetWarnsAboutInvalidRecipient verifies that when a recipient has no
// useable key (e.g. because it is expired or not present in the keyring),
// gopass emits a visible warning instead of silently omitting that recipient.
func TestSetWarnsAboutInvalidRecipient(t *testing.T) {
	dir := t.TempDir()
	sd := filepath.Join(dir, "sub")

	// 0xDEADBEEF is in the plain backend's static key list; 0xBADKEY is not.
	_, _, err := createStore(sd, []string{"0xDEADBEEF", "0xBADKEY"}, nil)
	require.NoError(t, err)

	t.Setenv("GOPASS_HOMEDIR", dir)
	t.Setenv("CHECKPOINT_DISABLE", "true")
	t.Setenv("GOPASS_NO_NOTIFY", "true")
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")
	t.Setenv("GNUPGHOME", filepath.Join(dir, ".gnupg"))
	require.NoError(t, os.Unsetenv("PAGER"))

	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)

	ctx, _, stderr := captureOutput(t, ctx)
	ctx, err = backend.WithCryptoBackendString(ctx, "plain")
	require.NoError(t, err)
	ctx, err = backend.WithStorageBackendString(ctx, "fs")
	require.NoError(t, err)

	s, err := New(ctx, "", sd)
	require.NoError(t, err)

	sec := secrets.NewAKV()
	sec.SetPassword("hunter2")
	require.NoError(t, s.Set(ctx, "test/entry", sec))

	// A warning about the recipient with no useable key must have been printed.
	assert.Contains(t, stderrContents(t, stderr), "0xBADKEY")
}

func TestSetReadonly(t *testing.T) {
	for _, tc := range []struct {
		name    string
		user    string
		store   string
		wantErr bool
	}{
		{name: "unset"},
		{name: "user", user: "true", wantErr: true},
		{name: "user, any spelling", user: "yes", wantErr: true},
		{name: "store", store: "true", wantErr: true},
		{name: "store cannot turn it off", user: "true", store: "false", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := createSubStore(t)
			require.NoError(t, err)

			require.NoError(t, config.New().SetPath(s.path))
			cfg := config.New()
			if tc.user != "" {
				require.NoError(t, cfg.Set("", "core.readonly", tc.user))
			}
			if tc.store != "" {
				require.NoError(t, cfg.Set("<root>", "core.readonly", tc.store))
			}
			ctx := gpg.WithAlwaysTrust(cfg.WithConfig(t.Context()), true)

			sec := secrets.NewAKV()
			sec.SetPassword("foo")
			err = s.Set(ctx, "zab", sec)
			if tc.wantErr {
				require.ErrorContains(t, err, "core.readonly")

				return
			}
			require.NoError(t, err)
		})
	}
}

type failingCrypto struct {
	backend.Crypto
}

func (failingCrypto) Encrypt(context.Context, []byte, []string) ([]byte, error) {
	return nil, errors.New("plugin not allowed")
}

func TestSetReportsEncryptError(t *testing.T) {
	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)

	s, err := createSubStore(t)
	require.NoError(t, err)
	s.crypto = failingCrypto{s.crypto}

	sec := secrets.NewAKV()
	sec.SetPassword("foo")

	err = s.Set(ctx, "zab", sec)
	require.ErrorIs(t, err, store.ErrEncrypt)
	assert.ErrorContains(t, err, "plugin not allowed")
}
