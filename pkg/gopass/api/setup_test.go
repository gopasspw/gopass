package api_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/go-git/go-git/v5"
	gitcfg "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/gopasspw/gopass/pkg/gopass/api"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func seedBareGitRemote(t *testing.T, bareRemote, relPath string, content []byte, msg string) {
	t.Helper()

	work := t.TempDir()
	repo, err := git.PlainInit(work, false)
	require.NoError(t, err)

	_, err = repo.CreateRemote(&gitcfg.RemoteConfig{
		Name: "origin",
		URLs: []string{bareRemote},
	})
	require.NoError(t, err)

	full := filepath.Join(work, filepath.FromSlash(relPath))
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
	require.NoError(t, os.WriteFile(full, content, 0o600))

	wt, err := repo.Worktree()
	require.NoError(t, err)
	_, err = wt.Add(relPath)
	require.NoError(t, err)
	_, err = wt.Commit(msg, &git.CommitOptions{
		Author: &object.Signature{
			Name:  "Seed",
			Email: "seed@example.com",
		},
	})
	require.NoError(t, err)
	require.NoError(t, repo.Push(&git.PushOptions{RemoteName: "origin"}))
}

func TestInspectSetup(t *testing.T) {
	setupShortIsolatedEnv(t)

	ctx := context.Background()
	env, err := api.InspectSetup(ctx)
	require.NoError(t, err)
	assert.False(t, env.Initialized)
	assert.NotEmpty(t, env.DefaultPath)

	require.NotEmpty(t, env.CryptoBackends)
	assert.Equal(t, "age", env.CryptoBackends[0].Name)
	assert.True(t, env.CryptoBackends[0].Available)
	assert.True(t, env.CryptoBackends[0].Default)

	hasOpenPGP := false
	for _, b := range env.CryptoBackends {
		if b.Name == "openpgp" {
			hasOpenPGP = true
			assert.True(t, b.Available)
		}
	}
	assert.True(t, hasOpenPGP)

	hasGoGit := false
	hasFS := false
	for _, s := range env.StorageBackends {
		if s.Name == "gogit" {
			hasGoGit = true
			assert.True(t, s.Available)
		}
		if s.Name == "fs" {
			hasFS = true
			assert.True(t, s.Available)
		}
	}
	assert.True(t, hasGoGit)
	assert.True(t, hasFS)
	assert.False(t, env.KeyringExists["age"])
	assert.False(t, env.KeyringLocked["age"])

	// Write a passphrase-protected age keyring and verify InspectSetup detects
	// it non-interactively without prompting.
	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	writeScryptAgeIdentityFile(t, "setup-inspect-pass", id)

	env2, err := api.InspectSetup(ctx)
	require.NoError(t, err)
	assert.False(t, env2.Initialized)
	assert.True(t, env2.KeyringExists["age"])
	assert.True(t, env2.KeyringLocked["age"])
}

func TestListSetupIdentities(t *testing.T) {
	setupShortIsolatedEnv(t)

	ctx := context.Background()

	// No age keyring yet: must return empty list without prompting.
	ids, err := api.ListSetupIdentities(ctx, "age", nil)
	require.NoError(t, err)
	assert.Empty(t, ids)

	// Create a passphrase-protected age keyring.
	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	writeScryptAgeIdentityFile(t, "age-list-pass", id)

	// Without passphrase and without callback: must fail closed.
	_, err = api.ListSetupIdentities(ctx, "age", nil)
	require.Error(t, err)

	// Wrong passphrase: must return ErrInvalidPassphrase.
	_, err = api.ListSetupIdentities(ctx, "age", []byte("wrong-pass"))
	require.ErrorIs(t, err, api.ErrInvalidPassphrase)

	// Correct passphrase: lists the identity.
	pw := []byte("age-list-pass")
	ids, err = api.ListSetupIdentities(ctx, "age", pw)
	require.NoError(t, err)
	require.Len(t, ids, 1)
	assert.Equal(t, id.Recipient().String(), ids[0].ID)

	// Plain backend must be rejected.
	_, err = api.ListSetupIdentities(ctx, "plain", nil)
	require.Error(t, err)
}

func TestSetupNewAgeRoundTripAndLock(t *testing.T) {
	setupShortIsolatedEnv(t)

	ctx := context.Background()
	prompted := false
	cb := api.HostCallbacks{
		PromptPassphrase: func(_ context.Context, _ string, _ bool) ([]byte, error) {
			prompted = true

			return nil, api.ErrCallbackNotConfigured
		},
	}

	opts := api.SetupOptions{
		Mode:           api.SetupModeNew,
		CryptoBackend:  "age",
		StorageBackend: "gogit",
		GenerateKey:    true,
		Name:           "Alice Example",
		Email:          "alice@example.com",
		Passphrase:     []byte("correct horse battery staple"),
	}
	defer opts.Zero()

	gp, res, err := api.Setup(ctx, opts, api.WithHostCallbacks(cb))
	require.NoError(t, err)
	defer func() { _ = gp.Close(ctx) }()

	assert.False(t, prompted, "Setup should not prompt when passphrase is provided")
	assert.NotEmpty(t, res.StorePath)
	assert.Equal(t, "age", res.CryptoBackend)
	assert.Equal(t, "gogit", res.StorageBackend)
	assert.True(t, strings.HasPrefix(res.GeneratedKeyID, "age1"))
	assert.Contains(t, res.Recipients, res.GeneratedKeyID)

	// Store should already be unlocked after Setup so Set/Get work without prompting.
	status, err := gp.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, status.NeedsPassphrase)
	assert.True(t, status.Unlocked)

	sec := secrets.NewAKV()
	sec.SetPassword("super-secret-value")
	require.NoError(t, gp.Set(ctx, "work/service", sec))

	got, err := gp.Get(ctx, "work/service", "latest")
	require.NoError(t, err)
	assert.Equal(t, "super-secret-value", got.Password())
	assert.False(t, prompted)

	// Lock clears the warmed session; Unlock validates wrong vs right passphrase.
	require.NoError(t, gp.Lock())
	status, err = gp.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.False(t, status.Unlocked)

	err = gp.Unlock(ctx, []byte("wrong-passphrase"))
	require.ErrorIs(t, err, api.ErrInvalidPassphrase)

	require.NoError(t, gp.Unlock(ctx, []byte("correct horse battery staple")))
	got2, err := gp.Get(ctx, "work/service", "latest")
	require.NoError(t, err)
	assert.Equal(t, "super-secret-value", got2.Password())

	// InspectSetup now reports initialized = true.
	env, err := api.InspectSetup(ctx)
	require.NoError(t, err)
	assert.True(t, env.Initialized)

	// Calling Setup a second time must refuse with ErrAlreadyInitialized.
	_, _, err = api.Setup(ctx, opts, api.WithHostCallbacks(cb))
	require.ErrorIs(t, err, api.ErrAlreadyInitialized)
}

func TestSetupNewOpenPGP(t *testing.T) {
	setupShortIsolatedEnv(t)

	ctx := context.Background()
	opts := api.SetupOptions{
		Mode:           api.SetupModeNew,
		CryptoBackend:  "openpgp",
		StorageBackend: "fs",
		GenerateKey:    true,
		Name:           "Bob Builder",
		Email:          "bob@example.com",
		Passphrase:     []byte("openpgp-setup-pass"),
	}
	defer opts.Zero()

	prompted := false
	cb := api.HostCallbacks{
		PromptPassphrase: func(_ context.Context, _ string, _ bool) ([]byte, error) {
			prompted = true

			return nil, api.ErrCallbackNotConfigured
		},
	}

	gp, res, err := api.Setup(ctx, opts, api.WithHostCallbacks(cb))
	require.NoError(t, err)
	defer func() { _ = gp.Close(ctx) }()

	assert.False(t, prompted)

	assert.Equal(t, "openpgp", res.CryptoBackend)
	assert.Equal(t, "fs", res.StorageBackend)
	assert.NotEmpty(t, res.GeneratedKeyID)

	// OpenPGP identities should now be discoverable without a passphrase.
	ids, err := api.ListSetupIdentities(ctx, "openpgp", nil)
	require.NoError(t, err)
	require.Len(t, ids, 1)
	assert.Contains(t, ids[0].Formatted, "Bob Builder")

	// Set/Get round-trip using the pure-Go OpenPGP backend (even when gpg exists on PATH).
	sec := secrets.NewAKV()
	sec.SetPassword("openpgp-secret")
	require.NoError(t, gp.Set(ctx, "personal/bank", sec))

	got, err := gp.Get(ctx, "personal/bank", "latest")
	require.NoError(t, err)
	assert.Equal(t, "openpgp-secret", got.Password())

	// Lock & Unlock verifies OpenPGP passphrase protection.
	require.NoError(t, gp.Lock())
	status, err := gp.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, status.NeedsPassphrase)
	assert.False(t, status.Unlocked)

	require.NoError(t, gp.Unlock(ctx, []byte("openpgp-setup-pass")))
	got2, err := gp.Get(ctx, "personal/bank", "latest")
	require.NoError(t, err)
	assert.Equal(t, "openpgp-secret", got2.Password())
}

func TestSetupNewWithExistingKey(t *testing.T) {
	setupShortIsolatedEnv(t)

	ctx := context.Background()
	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	writeScryptAgeIdentityFile(t, "existing-key-pass", id)

	// Wrong passphrase fails cleanly with ErrInvalidPassphrase and does not initialize store.
	_, _, err = api.Setup(ctx, api.SetupOptions{
		Mode:           api.SetupModeNew,
		CryptoBackend:  "age",
		StorageBackend: "fs",
		ExistingKeyID:  id.Recipient().String(),
		Passphrase:     []byte("bad-pass"),
	})
	require.ErrorIs(t, err, api.ErrInvalidPassphrase)

	env, err := api.InspectSetup(ctx)
	require.NoError(t, err)
	assert.False(t, env.Initialized)

	// Correct passphrase initializes the store using the existing key.
	gp, res, err := api.Setup(ctx, api.SetupOptions{
		Mode:           api.SetupModeNew,
		CryptoBackend:  "age",
		StorageBackend: "fs",
		ExistingKeyID:  id.Recipient().String(),
		Passphrase:     []byte("existing-key-pass"),
	})
	require.NoError(t, err)
	defer func() { _ = gp.Close(ctx) }()

	assert.Empty(t, res.GeneratedKeyID)
	assert.Contains(t, res.Recipients, id.Recipient().String())
}

func TestSetupNewWithEmptyAndNonEmptyGitRemote(t *testing.T) {
	setupShortIsolatedEnv(t)

	ctx := context.Background()
	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	writeScryptAgeIdentityFile(t, "remote-test-pass", id)

	// Non-empty bare remote must be rejected and rolled back so retry succeeds.
	nonEmptyRemote := initBareGitRemote(t, filepath.Join(t.TempDir(), "nonempty.git"))
	seedBareGitRemote(t, nonEmptyRemote, "README.md", []byte("existing"), "initial commit")

	_, _, err = api.Setup(ctx, api.SetupOptions{
		Mode:           api.SetupModeNew,
		CryptoBackend:  "age",
		StorageBackend: "gogit",
		ExistingKeyID:  id.Recipient().String(),
		Passphrase:     []byte("remote-test-pass"),
		Name:           "Alice",
		Email:          "alice@example.com",
		RemoteURL:      nonEmptyRemote,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not empty")

	// Verify rollback left the store uninitialized so retrying with an empty remote works.
	env, err := api.InspectSetup(ctx)
	require.NoError(t, err)
	assert.False(t, env.Initialized)

	emptyRemote := initBareGitRemote(t, filepath.Join(t.TempDir(), "empty.git"))
	gp, res, err := api.Setup(ctx, api.SetupOptions{
		Mode:           api.SetupModeNew,
		CryptoBackend:  "age",
		StorageBackend: "gogit",
		ExistingKeyID:  id.Recipient().String(),
		Passphrase:     []byte("remote-test-pass"),
		Name:           "Alice",
		Email:          "alice@example.com",
		RemoteURL:      emptyRemote,
	})
	require.NoError(t, err)
	defer func() { _ = gp.Close(ctx) }()

	assert.Equal(t, "gogit", res.StorageBackend)
	assert.True(t, remoteContainsFile(t, emptyRemote, ".age-recipients"))
}

func TestSetupCloneExistingVault(t *testing.T) {
	// First, build a valid remote bare repository with an initialized age store.
	remoteDir := initBareGitRemote(t, filepath.Join(t.TempDir(), "vault.git"))
	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	ctx := context.Background()
	seedBareGitRemote(t, remoteDir, ".age-recipients", []byte(id.Recipient().String()+"\n"), "init age store")

	// Also build an uninitialized remote (no .age-recipients / .gpg-id).
	badRemote := initBareGitRemote(t, filepath.Join(t.TempDir(), "not-a-store.git"))
	seedBareGitRemote(t, badRemote, "README.md", []byte("hello"), "readme only")

	// Fresh isolated environment for cloning.
	setupShortIsolatedEnv(t)
	writeScryptAgeIdentityFile(t, "clone-pass", id)

	// Cloning a non-store repo fails cleanly and rolls back.
	_, _, err = api.Setup(ctx, api.SetupOptions{
		Mode:           api.SetupModeClone,
		StorageBackend: "gogit",
		RemoteURL:      badRemote,
		Name:           "Alice",
		Email:          "alice@example.com",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not an initialized password store")

	env, err := api.InspectSetup(ctx)
	require.NoError(t, err)
	assert.False(t, env.Initialized)

	// Cloning the valid store succeeds.
	gp, res, err := api.Setup(ctx, api.SetupOptions{
		Mode:           api.SetupModeClone,
		StorageBackend: "gogit",
		RemoteURL:      remoteDir,
		Name:           "Alice",
		Email:          "alice@example.com",
		CheckKeys:      true,
	}, api.WithHostCallbacks(api.HostCallbacks{
		PromptPassphrase: func(_ context.Context, _ string, _ bool) ([]byte, error) {
			return []byte("clone-pass"), nil
		},
	}))
	require.NoError(t, err)
	defer func() { _ = gp.Close(ctx) }()

	assert.Equal(t, "age", res.CryptoBackend)
	assert.Equal(t, "gogit", res.StorageBackend)
	assert.True(t, res.TeamCanDecrypt)
	assert.False(t, res.TeamKeyExported)

	// Write and read a secret in the cloned store.
	sec := secrets.NewAKV()
	sec.SetPassword("cloned-secret-pw")
	require.NoError(t, gp.Set(ctx, "infra/db", sec))
	got, err := gp.Get(ctx, "infra/db", "latest")
	require.NoError(t, err)
	assert.Equal(t, "cloned-secret-pw", got.Password())
}

func TestSetupCreateTeamAndJoinTeam(t *testing.T) {
	ctx := context.Background()
	teamRemote := initBareGitRemote(t, filepath.Join(t.TempDir(), "team.git"))

	// User 1: Create personal root store + new team submount pushed to teamRemote.
	t.Run("create-team", func(t *testing.T) {
		setupShortIsolatedEnv(t)

		gp, res, err := api.Setup(ctx, api.SetupOptions{
			Mode:           api.SetupModeCreateTeam,
			CryptoBackend:  "age",
			StorageBackend: "gogit",
			GenerateKey:    true,
			Name:           "Owner",
			Email:          "owner@example.com",
			Passphrase:     []byte("owner-pass"),
			TeamAlias:      "work/ops",
			RemoteURL:      teamRemote,
		})
		require.NoError(t, err)
		defer func() { _ = gp.Close(ctx) }()

		assert.Equal(t, "work/ops", res.TeamAlias)
		assert.NotEmpty(t, res.TeamPath)
		assert.True(t, res.TeamCanDecrypt)
		assert.True(t, remoteContainsFile(t, teamRemote, ".age-recipients"))

		mounts, err := gp.Mounts(ctx)
		require.NoError(t, err)
		foundTeam := false
		for _, m := range mounts {
			if m.Alias == "work/ops" {
				foundTeam = true
				assert.True(t, m.Available)
			}
		}
		assert.True(t, foundTeam)
	})

	// User 2: Fresh environment joins the teamRemote submount alongside a new personal root store.
	t.Run("join-team", func(t *testing.T) {
		setupShortIsolatedEnv(t)

		gp, res, err := api.Setup(ctx, api.SetupOptions{
			Mode:           api.SetupModeJoinTeam,
			CryptoBackend:  "age",
			StorageBackend: "gogit",
			GenerateKey:    true,
			Name:           "Teammate",
			Email:          "teammate@example.com",
			Passphrase:     []byte("teammate-pass"),
			TeamAlias:      "work/ops",
			RemoteURL:      teamRemote,
			CheckKeys:      true,
		})
		require.NoError(t, err)
		defer func() { _ = gp.Close(ctx) }()

		assert.Equal(t, "work/ops", res.TeamAlias)
		assert.NotEmpty(t, res.TeamPath)
		assert.NotEmpty(t, res.GeneratedKeyID)

		mounts, err := gp.Mounts(ctx)
		require.NoError(t, err)
		foundRoot := false
		foundTeam := false
		for _, m := range mounts {
			if m.IsRoot {
				foundRoot = true
			}
			if m.Alias == "work/ops" {
				foundTeam = true
				assert.True(t, m.Available)
			}
		}
		assert.True(t, foundRoot)
		assert.True(t, foundTeam)
	})
}

func TestSetupValidationAndSecurity(t *testing.T) {
	setupShortIsolatedEnv(t)

	ctx := context.Background()

	// SafeStr and String must never leak Passphrase; Zero must clear it.
	secretOpts := api.SetupOptions{
		Mode:          api.SetupModeNew,
		CryptoBackend: "age",
		GenerateKey:   true,
		Passphrase:    []byte("top-secret-setup-pw"),
	}
	assert.NotContains(t, secretOpts.SafeStr(), "top-secret-setup-pw")
	assert.NotContains(t, secretOpts.String(), "top-secret-setup-pw")
	rawBuf := secretOpts.Passphrase
	secretOpts.Zero()
	assert.Nil(t, secretOpts.Passphrase)
	for _, b := range rawBuf {
		assert.Zero(t, b)
	}

	// Reject plain crypto backend.
	_, _, err := api.Setup(ctx, api.SetupOptions{
		Mode:          api.SetupModeNew,
		CryptoBackend: "plain",
		GenerateKey:   true,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "plain")

	// Reject mutually exclusive ExistingKeyID + GenerateKey.
	_, _, err = api.Setup(ctx, api.SetupOptions{
		Mode:          api.SetupModeNew,
		CryptoBackend: "age",
		ExistingKeyID: "age1abc",
		GenerateKey:   true,
		Passphrase:    []byte("pw"),
	})
	require.Error(t, err)

	// Reject neither ExistingKeyID nor GenerateKey.
	_, _, err = api.Setup(ctx, api.SetupOptions{
		Mode:          api.SetupModeNew,
		CryptoBackend: "age",
	})
	require.Error(t, err)

	// Reject empty passphrase for age key generation.
	_, _, err = api.Setup(ctx, api.SetupOptions{
		Mode:          api.SetupModeNew,
		CryptoBackend: "age",
		GenerateKey:   true,
	})
	require.Error(t, err)

	// Reject fs storage with clone or remote URL.
	_, _, err = api.Setup(ctx, api.SetupOptions{
		Mode:           api.SetupModeClone,
		StorageBackend: "fs",
		RemoteURL:      "https://example.com/store.git",
	})
	require.Error(t, err)

	// Reject leading-dash remote URL (argument injection protection).
	_, _, err = api.Setup(ctx, api.SetupOptions{
		Mode:           api.SetupModeClone,
		StorageBackend: "gogit",
		RemoteURL:      "--upload-pack=evil",
	})
	require.Error(t, err)

	// Reject invalid team alias (traversal / reserved).
	_, _, err = api.Setup(ctx, api.SetupOptions{
		Mode:          api.SetupModeCreateTeam,
		CryptoBackend: "age",
		GenerateKey:   true,
		Passphrase:    []byte("pw"),
		TeamAlias:     "../escape",
	})
	require.Error(t, err)

	// Reject symlink store path on Unix.
	if runtime.GOOS != "windows" {
		targetDir := t.TempDir()
		linkPath := filepath.Join(t.TempDir(), "symlink-store")
		require.NoError(t, os.Symlink(targetDir, linkPath))

		_, _, err = api.Setup(ctx, api.SetupOptions{
			Mode:          api.SetupModeNew,
			CryptoBackend: "age",
			GenerateKey:   true,
			Passphrase:    []byte("pw"),
			Path:          linkPath,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "symlink")
	}
}
