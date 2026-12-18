package backend

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDetectCrypto(t *testing.T) {
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")

	for _, tc := range []struct {
		name string
		file string
	}{
		{
			name: "plain",
			file: ".plain-id",
		},
		{
			name: "gpg",
			file: ".gpg-id",
		},
		{
			name: "age",
			file: ".age-recipients",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := config.NewContextInMemory()

			fsDir := filepath.Join(t.TempDir(), "fs")
			_ = os.RemoveAll(fsDir)
			require.NoError(t, os.MkdirAll(fsDir, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(fsDir, tc.file), []byte("foo"), 0o600))

			r, err := DetectStorage(ctx, fsDir)
			require.NoError(t, err)
			assert.NotNil(t, r)
			assert.Equal(t, "fs", r.Name())

			c, err := DetectCrypto(ctx, r)
			require.NoError(t, err, tc.name)
			require.NotNil(t, c, tc.name)
			assert.Equal(t, tc.name, c.Name())
		})
	}
}

func TestDetectCryptoPlainNeedsOptIn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		want  bool
	}{
		{name: "unset"},
		{name: "false", value: "false"},
		{name: "true", value: "true", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOPASS_DISABLE_ENCRYPTION", tc.value)
			ctx := config.NewContextInMemory()

			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".plain-id"), []byte("0xDEADBEEF"), 0o600))

			r, err := DetectStorage(ctx, dir)
			require.NoError(t, err)

			c, err := DetectCrypto(ctx, r)
			if tc.want {
				require.NoError(t, err)
				require.NotNil(t, c)
				assert.Equal(t, "plain", c.Name())
			} else {
				require.ErrorIs(t, err, ErrNoCryptoBackend)
				assert.Nil(t, c)
			}
		})
	}
}

func TestGPGBackendFromEnv(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want CryptoBackend
		ok   bool
	}{
		{"", Plain, false},
		{"openpgp", OpenPGP, true},
		{"OPENPGP", OpenPGP, true},
		{"gpgcli", GPGCLI, true},
		{"gpg", GPGCLI, true},
		{"cli", GPGCLI, true},
		{"bogus", Plain, false},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Setenv("GOPASS_GPG_BACKEND", tc.env)
			got, ok := GPGBackendFromEnv()
			assert.Equal(t, tc.ok, ok)
			if tc.ok {
				assert.Equal(t, tc.want, got)
			}
		})
	}
}

func TestResolveCryptoBackend(t *testing.T) {
	ctx := config.NewContextInMemory()

	// Non-GPGCLI backends are returned unchanged.
	assert.Equal(t, Age, ResolveCryptoBackend(ctx, Age))
	assert.Equal(t, OpenPGP, ResolveCryptoBackend(ctx, OpenPGP))
	assert.Equal(t, Plain, ResolveCryptoBackend(ctx, Plain))

	// When gpg is absent on PATH and GOPASS_GPG_BINARY is unset, GPGCLI downgrades to OpenPGP.
	t.Run("fallback to OpenPGP when gpg absent", func(t *testing.T) {
		t.Setenv("GOPASS_GPG_BINARY", "")
		t.Setenv("PATH", t.TempDir())
		assert.Equal(t, OpenPGP, ResolveCryptoBackend(ctx, GPGCLI))
	})

	// When gpg is present on PATH, GPGCLI stays GPGCLI.
	if _, err := exec.LookPath("gpg"); err == nil {
		t.Run("keeps GPGCLI when gpg present", func(t *testing.T) {
			t.Setenv("GOPASS_GPG_BINARY", "")
			assert.Equal(t, GPGCLI, ResolveCryptoBackend(ctx, GPGCLI))
		})
	}
}

func TestResolveGPGBackend(t *testing.T) {
	t.Setenv("GOPASS_GPG_BINARY", "")
	t.Setenv("GOPASS_GPG_BACKEND", "openpgp")

	// Explicit context backend wins over environment.
	ctx := WithCryptoBackend(config.NewContextInMemory(), GPGCLI)
	assert.Equal(t, ResolveCryptoBackend(ctx, GPGCLI), ResolveGPGBackend(ctx, GPGCLI))

	// Environment wins over user config and default.
	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "crypto.backend", "gpgcli"))
	ctx = cfg.WithConfig(context.Background())
	assert.Equal(t, OpenPGP, ResolveGPGBackend(ctx, GPGCLI))

	// User-only crypto.backend wins over default when env is unset.
	t.Setenv("GOPASS_GPG_BACKEND", "")
	cfg = config.NewInMemory()
	require.NoError(t, cfg.Set("", "crypto.backend", "openpgp"))
	ctx = cfg.WithConfig(context.Background())
	assert.Equal(t, OpenPGP, ResolveGPGBackend(ctx, GPGCLI))

	// Non-GPG-family crypto.backend is ignored by ResolveGPGBackend.
	cfg = config.NewInMemory()
	require.NoError(t, cfg.Set("", "crypto.backend", "age"))
	ctx = cfg.WithConfig(context.Background())
	assert.Equal(t, ResolveCryptoBackend(ctx, GPGCLI), ResolveGPGBackend(ctx, GPGCLI))
}

func TestDetectCryptoAutoFallbackAndSelection(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	t.Run("auto-fallback to openpgp when gpg missing from PATH", func(t *testing.T) {
		t.Setenv("GOPASS_GPG_BINARY", "")
		t.Setenv("GOPASS_GPG_BACKEND", "")
		t.Setenv("PATH", t.TempDir())

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".gpg-id"), []byte("DEADBEEF\n"), 0o600))

		ctx := config.NewContextInMemory()
		st, err := DetectStorage(ctx, dir)
		require.NoError(t, err)

		c, err := DetectCrypto(ctx, st)
		require.NoError(t, err)
		require.NotNil(t, c)
		assert.Equal(t, "gpg", c.Name())
		assert.True(t, strings.HasPrefix(fmt.Sprint(c), "openpgp("), "expected openpgp fallback, got %s", fmt.Sprint(c))
	})

	t.Run("GOPASS_GPG_BACKEND=openpgp selects openpgp for .gpg-id but keeps age for .age-recipients", func(t *testing.T) {
		t.Setenv("GOPASS_GPG_BACKEND", "openpgp")
		ctx := config.NewContextInMemory()

		gpgDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(gpgDir, ".gpg-id"), []byte("DEADBEEF\n"), 0o600))
		gpgSt, err := DetectStorage(ctx, gpgDir)
		require.NoError(t, err)
		cGPG, err := DetectCrypto(ctx, gpgSt)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(fmt.Sprint(cGPG), "openpgp("), "got %s", fmt.Sprint(cGPG))

		ageDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(ageDir, ".age-recipients"), []byte("age1example\n"), 0o600))
		ageSt, err := DetectStorage(ctx, ageDir)
		require.NoError(t, err)
		cAge, err := DetectCrypto(ctx, ageSt)
		require.NoError(t, err)
		assert.Equal(t, "age", cAge.Name())
	})

	t.Run("user-only crypto.backend ignores per-store config", func(t *testing.T) {
		if _, err := exec.LookPath("gpg"); err != nil {
			t.Skip("gpg not on PATH")
		}
		t.Setenv("GOPASS_GPG_BACKEND", "")
		t.Setenv("GOPASS_GPG_BINARY", "")

		storeDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(storeDir, ".gpg-id"), []byte("DEADBEEF\n"), 0o600))
		// Hostile per-store config trying to switch backend to openpgp.
		require.NoError(t, os.WriteFile(filepath.Join(storeDir, "config"), []byte("[crypto]\n\tbackend = openpgp\n"), 0o600))

		cfg := config.NewInMemory()
		require.NoError(t, cfg.SetPath(storeDir))
		ctx := cfg.WithConfig(context.Background())

		st, err := DetectStorage(ctx, storeDir)
		require.NoError(t, err)
		c, err := DetectCrypto(ctx, st)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(fmt.Sprint(c), "gpgcli("), "per-store crypto.backend must be ignored, got %s", fmt.Sprint(c))
	})
}
