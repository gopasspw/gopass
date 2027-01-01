//go:build !windows

package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/require"
)

func TestGPGCommandArgs(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "gpg")
	argsFile := filepath.Join(dir, "args")
	require.NoError(t, os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$GPG_ARGS_FILE\"\n"), 0o700))
	t.Setenv("GPG_ARGS_FILE", argsFile)
	t.Setenv("GOPASS_GPG_BINARY", binary)

	for _, tc := range []struct {
		name string
		opts []string
	}{
		{name: "with options", opts: []string{"--homedir", "/other keyring"}},
		{name: "without options"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := config.NewContextInMemory()
			g, err := New(ctx, Config{Args: tc.opts})
			require.NoError(t, err)

			checkArgs := func(want ...string) {
				t.Helper()
				got, err := os.ReadFile(argsFile)
				require.NoError(t, err)
				require.Equal(t, strings.Join(slices.Concat(tc.opts, want), "\n")+"\n", string(got))
			}

			_, err = g.listKeys(ctx, "public", "alice@example.org")
			require.NoError(t, err)
			checkArgs("--with-colons", "--with-fingerprint", "--fixed-list-mode", "--list-public-keys", "--", "alice@example.org")

			_, err = g.GenerateIdentity(ctx, "Alice", "alice@example.org", "passphrase")
			require.NoError(t, err)
			checkArgs("--batch", "--gen-key")
		})
	}
}

func TestEncrypt(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	g := &GPG{}
	g.binary = "true"

	_, err := g.Encrypt(ctx, []byte("foo"), nil)
	// No recipients are configured so it will fail
	require.Error(t, err)
}

func TestDecrypt(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	g := &GPG{}
	g.binary = "true"

	// Exit 0 without valid GPG decryption status lines must be rejected.
	_, err := g.Decrypt(ctx, []byte("foo"))
	require.Error(t, err)
}

func TestGenerateIdentity(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	g := &GPG{}
	g.binary = "true"

	_, err := g.GenerateIdentity(ctx, "foo", "foo@bar.com", "bar")
	require.NoError(t, err)
}
