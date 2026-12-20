package api_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/gopass/api"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultMountPath(t *testing.T) {
	setupShortIsolatedEnv(t)

	storesDir := filepath.Join(appdir.UserData(), "stores")

	assert.Equal(t, filepath.Join(storesDir, "foo"), api.DefaultMountPath("foo"))
	assert.Equal(t, filepath.Join(storesDir, "team-prod"), api.DefaultMountPath("team/prod"))
	assert.Empty(t, api.DefaultMountPath(""))
	assert.Empty(t, api.DefaultMountPath("   "))
	assert.Empty(t, api.DefaultMountPath("<root>"))
	assert.Empty(t, api.DefaultMountPath("../escape"))
	assert.Empty(t, api.DefaultMountPath("a/../b"))
	assert.Empty(t, api.DefaultMountPath("/leading"))
	assert.Empty(t, api.DefaultMountPath("trailing/"))
}

func TestAddMountWithOptionsCreateExistingAndListIdentities(t *testing.T) {
	setupShortIsolatedEnv(t)

	ctx := context.Background()
	passphrase := []byte("mount-opts-passphrase")

	var promptCalls atomic.Int32
	cb := api.HostCallbacks{
		PromptPassphrase: func(_ context.Context, _ string, _ bool) ([]byte, error) {
			promptCalls.Add(1)

			return append([]byte(nil), passphrase...), nil
		},
	}

	// 1. Initialize a fresh age + gogit root store.
	gp, setupRes, err := api.Setup(ctx, api.SetupOptions{
		Mode:           api.SetupModeNew,
		CryptoBackend:  "age",
		StorageBackend: "gogit",
		GenerateKey:    true,
		Name:           "Mount Tester",
		Email:          "mounts@example.com",
		Passphrase:     append([]byte(nil), passphrase...),
	}, api.WithHostCallbacks(cb))
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = gp.Close(context.Background())
	})
	require.NotEmpty(t, setupRes.GeneratedKeyID)

	// 2. ListIdentities for age reuses the already-unlocked root store backend
	// without triggering an extra passphrase prompt.
	beforePrompts := promptCalls.Load()
	ageIDs, err := gp.ListIdentities(ctx, "age")
	require.NoError(t, err)
	require.NotEmpty(t, ageIDs)
	assert.Equal(t, beforePrompts, promptCalls.Load(), "ListIdentities must reuse unlocked loaded backend")

	// Reject plain and unknown backends.
	_, err = gp.ListIdentities(ctx, "plain")
	require.Error(t, err)
	_, err = gp.ListIdentities(ctx, "bogus")
	require.Error(t, err)

	// 3. Create a new age + gogit mount with empty Path -> defaults to
	// DefaultMountPath("work") (<UserData>/stores/work).
	require.NoError(t, gp.AddMountWithOptions(ctx, api.AddMountOptions{
		Alias:          "work",
		Create:         true,
		CryptoBackend:  "age",
		StorageBackend: "gogit",
		Keys:           []string{ageIDs[0].ID},
		Name:           "Mount Tester",
		Email:          "mounts@example.com",
	}))

	expectedWorkPath := api.DefaultMountPath("work")
	require.FileExists(t, filepath.Join(expectedWorkPath, ".age-recipients"))
	require.DirExists(t, filepath.Join(expectedWorkPath, ".git"))

	// Round-trip secret write/read in the newly created mount.
	workSec := secrets.NewAKV()
	workSec.SetPassword("work-secret-value")
	require.NoError(t, gp.Set(ctx, "work/service", workSec))
	gotWork, err := gp.Get(ctx, "work/service", "latest")
	require.NoError(t, err)
	assert.Equal(t, "work-secret-value", gotWork.Password())

	// 4. Create an OpenPGP identity and initialize a nested openpgp + fs submount
	// alongside the age root store.
	// Seed a pure-Go OpenPGP store temporarily via a helper or generate an OpenPGP key
	// by initializing a temporary openpgp key via ListSetupIdentities? Use openpgp directly
	// via Setup in a sub-check or generate an identity in the current homedir.
	// Note: api.Setup won't run once root is initialized, so verify validation &
	// create an fs + age mount too, plus test openpgp in a dedicated subtest below.
	fsPath := filepath.Join(t.TempDir(), "local-fs-mount")
	require.NoError(t, gp.AddMountWithOptions(ctx, api.AddMountOptions{
		Alias:          "team/local",
		Path:           fsPath,
		Create:         true,
		CryptoBackend:  "age",
		StorageBackend: "fs",
		Keys:           []string{ageIDs[0].ID},
	}))
	require.FileExists(t, filepath.Join(fsPath, ".age-recipients"))
	_, gitStatErr := os.Lstat(filepath.Join(fsPath, ".git"))
	assert.True(t, os.IsNotExist(gitStatErr), "fs storage mount must not initialize .git")

	mounts, err := gp.Mounts(ctx)
	require.NoError(t, err)
	mountByAlias := make(map[string]api.MountInfo, len(mounts))
	for _, m := range mounts {
		mountByAlias[m.Alias] = m
	}
	assert.Equal(t, "age", mountByAlias["work"].Crypto)
	assert.Equal(t, "gogit", mountByAlias["work"].Storage)
	assert.Equal(t, "age", mountByAlias["team/local"].Crypto)
	assert.Equal(t, "fs", mountByAlias["team/local"].Storage)

	// 5. Validation & fail-closed checks on Create: true.
	require.Error(t, gp.AddMountWithOptions(ctx, api.AddMountOptions{
		Alias:          "already-exists",
		Path:           fsPath,
		Create:         true,
		CryptoBackend:  "age",
		StorageBackend: "fs",
		Keys:           []string{ageIDs[0].ID},
	}), "must refuse Create=true on an already-initialized store")
	require.FileExists(t, filepath.Join(fsPath, ".age-recipients"), "refused Create=true must not delete existing store")

	require.Error(t, gp.AddMountWithOptions(ctx, api.AddMountOptions{
		Alias:          "bad-plain",
		Create:         true,
		CryptoBackend:  "plain",
		StorageBackend: "fs",
		Keys:           []string{ageIDs[0].ID},
	}), "must refuse plain backend")

	require.Error(t, gp.AddMountWithOptions(ctx, api.AddMountOptions{
		Alias:          "no-keys",
		Create:         true,
		CryptoBackend:  "age",
		StorageBackend: "fs",
	}), "must require at least one key when Create=true")

	require.Error(t, gp.AddMountWithOptions(ctx, api.AddMountOptions{
		Alias:          "../escape",
		Create:         true,
		CryptoBackend:  "age",
		StorageBackend: "fs",
		Keys:           []string{ageIDs[0].ID},
	}))

	require.Error(t, gp.AddMountWithOptions(ctx, api.AddMountOptions{
		Alias:          "bad-storage",
		Create:         true,
		CryptoBackend:  "age",
		StorageBackend: "cryptfs",
		Keys:           []string{ageIDs[0].ID},
	}))

	// 6. Unmount team/local and re-mount it via Create: false with explicit backend checks.
	require.NoError(t, gp.RemoveMount(ctx, "team/local"))

	// Requesting gogit on a non-git directory must fail honestly instead of silently falling back to fs.
	require.Error(t, gp.AddMountWithOptions(ctx, api.AddMountOptions{
		Alias:          "team/local",
		Path:           fsPath,
		Create:         false,
		CryptoBackend:  "age",
		StorageBackend: "gogit",
	}))

	// Requesting openpgp on an age (.age-recipients) store must fail.
	require.Error(t, gp.AddMountWithOptions(ctx, api.AddMountOptions{
		Alias:          "team/local",
		Path:           fsPath,
		Create:         false,
		CryptoBackend:  "openpgp",
		StorageBackend: "fs",
	}))

	// Requesting a non-existent directory with Create=false must fail.
	require.Error(t, gp.AddMountWithOptions(ctx, api.AddMountOptions{
		Alias:  "missing",
		Path:   filepath.Join(t.TempDir(), "does-not-exist"),
		Create: false,
	}))

	// Symlink mount path must be rejected.
	if runtime.GOOS != "windows" {
		linkPath := filepath.Join(t.TempDir(), "symlink-store")
		require.NoError(t, os.Symlink(fsPath, linkPath))
		require.Error(t, gp.AddMountWithOptions(ctx, api.AddMountOptions{
			Alias:  "symlinked",
			Path:   linkPath,
			Create: false,
		}))
	}

	// Re-mounting with matching explicit storage + crypto backends succeeds.
	require.NoError(t, gp.AddMountWithOptions(ctx, api.AddMountOptions{
		Alias:          "team/local",
		Path:           fsPath,
		Create:         false,
		CryptoBackend:  "age",
		StorageBackend: "fs",
	}))

	// 7. Reopen store from scratch and verify persisted per-mount backends survive restart.
	require.NoError(t, gp.Close(ctx))
	gp2, err := api.NewWithOptions(ctx, api.WithHostCallbacks(cb))
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = gp2.Close(context.Background())
	})
	require.NoError(t, gp2.Unlock(ctx, passphrase))

	mounts2, err := gp2.Mounts(ctx)
	require.NoError(t, err)
	byAlias2 := make(map[string]api.MountInfo, len(mounts2))
	for _, m := range mounts2 {
		byAlias2[m.Alias] = m
	}
	require.Contains(t, byAlias2, "work")
	assert.Equal(t, "age", byAlias2["work"].Crypto)
	assert.Equal(t, "gogit", byAlias2["work"].Storage)
	require.Contains(t, byAlias2, "team/local")
	assert.Equal(t, "age", byAlias2["team/local"].Crypto)
	assert.Equal(t, "fs", byAlias2["team/local"].Storage)

	gotWork2, err := gp2.Get(ctx, "work/service", "latest")
	require.NoError(t, err)
	assert.Equal(t, "work-secret-value", gotWork2.Password())
}

func TestAddMountWithOptionsOpenPGPPersistsPerMountAndIgnoresStoreConfig(t *testing.T) {
	setupShortIsolatedEnv(t)

	ctx := context.Background()
	passphrase := []byte("openpgp-mount-pass")

	cb := api.HostCallbacks{
		PromptPassphrase: func(_ context.Context, _ string, _ bool) ([]byte, error) {
			return append([]byte(nil), passphrase...), nil
		},
	}

	// Initialize an openpgp + fs root store so an OpenPGP identity exists in the keyring.
	gp, setupRes, err := api.Setup(ctx, api.SetupOptions{
		Mode:           api.SetupModeNew,
		CryptoBackend:  "openpgp",
		StorageBackend: "fs",
		GenerateKey:    true,
		Name:           "PGP Tester",
		Email:          "pgp@example.com",
		Passphrase:     append([]byte(nil), passphrase...),
	}, api.WithHostCallbacks(cb))
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = gp.Close(context.Background())
	})
	require.NotEmpty(t, setupRes.GeneratedKeyID)

	ids, err := gp.ListIdentities(ctx, "openpgp")
	require.NoError(t, err)
	require.NotEmpty(t, ids)

	// Create a new openpgp + gogit submount.
	require.NoError(t, gp.AddMountWithOptions(ctx, api.AddMountOptions{
		Alias:          "pgp-team",
		Create:         true,
		CryptoBackend:  "openpgp",
		StorageBackend: "gogit",
		Keys:           []string{ids[0].ID},
		Name:           "PGP Tester",
		Email:          "pgp@example.com",
	}))

	mountDir := api.DefaultMountPath("pgp-team")
	require.FileExists(t, filepath.Join(mountDir, ".gpg-id"))
	require.DirExists(t, filepath.Join(mountDir, ".git"))

	// TB-1: Attempt to poison per-store config with crypto.backend = plain and storage.backend = fs.
	poisonCfg := "[crypto]\n\tbackend = plain\n[storage]\n\tbackend = fs\n"
	require.NoError(t, os.WriteFile(filepath.Join(mountDir, "config"), []byte(poisonCfg), 0o600))

	sec := secrets.NewAKV()
	sec.SetPassword("openpgp-submount-secret")
	require.NoError(t, gp.Set(ctx, "pgp-team/app", sec))
	require.NoError(t, gp.Close(ctx))

	// Reopen and verify per-mount user config wins over poisoned <store>/config.
	gp2, err := api.NewWithOptions(ctx, api.WithHostCallbacks(cb))
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = gp2.Close(context.Background())
	})
	require.NoError(t, gp2.Unlock(ctx, passphrase))

	mounts, err := gp2.Mounts(ctx)
	require.NoError(t, err)
	var pgpMount api.MountInfo
	for _, m := range mounts {
		if m.Alias == "pgp-team" {
			pgpMount = m
		}
	}
	assert.Equal(t, "gpg", pgpMount.Crypto)
	assert.Equal(t, "gogit", pgpMount.Storage)
	assert.False(t, strings.EqualFold(pgpMount.Crypto, "plain"))

	got, err := gp2.Get(ctx, "pgp-team/app", "latest")
	require.NoError(t, err)
	assert.Equal(t, "openpgp-submount-secret", got.Password())
}
