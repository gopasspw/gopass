package api_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"
	goopenpgp "github.com/ProtonMail/go-crypto/openpgp"
	"github.com/gopasspw/gopass/internal/backend/crypto/age/agent"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/api"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Compile-time check matching gopass-gui's internal/core/unlock.go native interface.
var _ interface {
	Unlock(context.Context, []byte) error
} = (*api.Gopass)(nil)

func writeScryptAgeIdentityFile(t *testing.T, passphrase string, ids ...*age.X25519Identity) {
	t.Helper()

	rec, err := age.NewScryptRecipient(passphrase)
	require.NoError(t, err)
	rec.SetWorkFactor(10)

	lines := make([]string, 0, len(ids))
	for _, id := range ids {
		lines = append(lines, id.String())
	}

	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, rec)
	require.NoError(t, err)
	_, err = w.Write([]byte(strings.Join(lines, "\n") + "\n"))
	require.NoError(t, err)
	require.NoError(t, w.Close())

	idPath := filepath.Join(appdir.UserConfig(), "age", "identities")
	require.NoError(t, os.MkdirAll(filepath.Dir(idPath), 0o700))
	require.NoError(t, os.WriteFile(idPath, buf.Bytes(), 0o600))
}

func encryptAgeSecretFile(t *testing.T, path string, rec age.Recipient, plaintext []byte) {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, rec)
	require.NoError(t, err)
	_, err = w.Write(plaintext)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	require.NoError(t, os.WriteFile(path, buf.Bytes(), 0o600))
}

func setupShortIsolatedEnv(t *testing.T) string {
	t.Helper()

	if runtime.GOOS != "windows" {
		probe := filepath.Join(os.TempDir(), strings.ReplaceAll(t.Name(), "/", "_")+strings.Repeat("x", 10), "001", ".run", "gopass-age-agent.sock")
		if len(probe) > 100 {
			for _, c := range []string{"/tmp/gpa", "/tmp/claude/gpa"} {
				if err := os.MkdirAll(c, 0o700); err == nil {
					t.Setenv("TMPDIR", c)

					break
				}
			}
		}
	}

	return setupIsolatedEnv(t)
}

func startTestAgeAgent(t *testing.T) *agent.Agent {
	t.Helper()

	ag, err := agent.New()
	require.NoError(t, err)

	ctx := t.Context()
	runErr := make(chan error, 1)
	go func() {
		runErr <- ag.Run(ctx)
	}()

	client := agent.NewClient()
	var lastErr error
	for range 60 {
		if err := client.Ping(); err == nil {
			t.Cleanup(func() { ag.Shutdown(context.Background()) })

			return ag
		} else {
			lastErr = err
		}
		select {
		case err := <-runErr:
			if err != nil {
				t.Fatalf("age agent exited early: %v", err)
			}
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}

	t.Fatalf("age agent did not start in time: %v", lastErr)

	return nil
}

func TestAPIUnlockAgeInProcessSession(t *testing.T) {
	td := setupIsolatedEnv(t)
	const passphrase = "api-age-passphrase"

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	recp := id.Recipient().String()
	writeScryptAgeIdentityFile(t, passphrase, id)

	rootDir := filepath.Join(td, "age-store")
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".age-recipients"), []byte(recp+"\n"), 0o600))
	encryptAgeSecretFile(t, filepath.Join(rootDir, "app", "token.age"), id.Recipient(), []byte("s3cr3t-value\nuser: alice\n"))

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "storage.backend", "fs"))
	require.NoError(t, cfg.Set("", "age.agent-enabled", "false"))
	require.NoError(t, cfg.Set("", "recipients.check", "false"))

	ctx := ctxutil.WithHidden(t.Context(), true)

	var promptCalls atomic.Int32
	gp, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		PromptPassphrase: func(_ context.Context, _ string, _ bool) ([]byte, error) {
			promptCalls.Add(1)
			t.Errorf("PromptPassphrase must not be called")

			return nil, assert.AnError
		},
	}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = gp.Close(ctx) })

	// 1. Non-interactive UnlockStatus detects locked passphrase-protected age store.
	st, err := gp.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)
	assert.Equal(t, []string{"age"}, st.Backends)
	assert.Contains(t, st.PromptReason, "age")
	assert.Contains(t, st.SafeStr(), "needsPassphrase:true")
	assert.Equal(t, int32(0), promptCalls.Load())

	// 2. Empty and wrong passphrases fail with api.ErrInvalidPassphrase.
	require.ErrorIs(t, gp.Unlock(ctx, nil), api.ErrInvalidPassphrase)
	require.ErrorIs(t, gp.Unlock(ctx, []byte("")), api.ErrInvalidPassphrase)

	wrongErr := gp.Unlock(ctx, []byte("wrong-api-passphrase"))
	require.ErrorIs(t, wrongErr, api.ErrInvalidPassphrase)
	assert.NotContains(t, wrongErr.Error(), "wrong-api-passphrase")
	assert.Equal(t, int32(0), promptCalls.Load())

	st, err = gp.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)

	// 3. Correct passphrase unlocks and warms Get and Set with zero prompts.
	require.NoError(t, gp.Unlock(ctx, []byte(passphrase)))
	assert.Equal(t, int32(0), promptCalls.Load())

	st, err = gp.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.True(t, st.Unlocked)

	got, err := gp.Get(ctx, "app/token", "latest")
	require.NoError(t, err)
	assert.Equal(t, "s3cr3t-value", got.Password())

	sec2 := secrets.New()
	sec2.SetPassword("second-secret")
	require.NoError(t, gp.Set(ctx, "app/second", sec2))

	got2, err := gp.Get(ctx, "app/second", "latest")
	require.NoError(t, err)
	assert.Equal(t, "second-secret", got2.Password())
	assert.Equal(t, int32(0), promptCalls.Load())

	// 4. Lock() clears the unlocked in-process session immediately.
	require.NoError(t, gp.Lock())

	st, err = gp.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)
	assert.Equal(t, int32(0), promptCalls.Load())
}

func TestAPIUnlockAgeWithAgentSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("age agent requires Unix sockets")
	}

	td := setupShortIsolatedEnv(t)
	const passphrase = "api-agent-passphrase"

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	recp := id.Recipient().String()
	writeScryptAgeIdentityFile(t, passphrase, id)

	rootDir := filepath.Join(td, "age-agent-store")
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".age-recipients"), []byte(recp+"\n"), 0o600))
	encryptAgeSecretFile(t, filepath.Join(rootDir, "app", "agent.age"), id.Recipient(), []byte("agent-secret\n"))

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "storage.backend", "fs"))
	require.NoError(t, cfg.Set("", "age.agent-enabled", "true"))
	require.NoError(t, cfg.Set("", "age.agent-timeout", "60"))
	require.NoError(t, cfg.Set("", "recipients.check", "false"))

	startTestAgeAgent(t)

	ctx := ctxutil.WithHidden(t.Context(), true)

	var promptCalls atomic.Int32
	failingCB := api.HostCallbacks{
		PromptPassphrase: func(_ context.Context, _ string, _ bool) ([]byte, error) {
			promptCalls.Add(1)
			t.Errorf("PromptPassphrase must not be called")

			return nil, assert.AnError
		},
	}

	gp, err := api.NewWithOptions(ctx, api.WithHostCallbacks(failingCB))
	require.NoError(t, err)
	t.Cleanup(func() { _ = gp.Close(ctx) })

	// 1. Fresh empty agent reports locked without prompting.
	st, err := gp.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)
	assert.Equal(t, []string{"age"}, st.Backends)
	assert.Equal(t, int32(0), promptCalls.Load())

	// 2. Wrong passphrase fails with ErrInvalidPassphrase.
	require.ErrorIs(t, gp.Unlock(ctx, []byte("bad-agent-pw")), api.ErrInvalidPassphrase)
	assert.Equal(t, int32(0), promptCalls.Load())

	// 3. Valid passphrase warms the age-agent session.
	require.NoError(t, gp.Unlock(ctx, []byte(passphrase)))
	assert.Equal(t, int32(0), promptCalls.Load())

	st, err = gp.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.True(t, st.Unlocked)

	got, err := gp.Get(ctx, "app/agent", "latest")
	require.NoError(t, err)
	assert.Equal(t, "agent-secret", got.Password())

	sec2 := secrets.New()
	sec2.SetPassword("agent-written")
	require.NoError(t, gp.Set(ctx, "app/written", sec2))
	assert.Equal(t, int32(0), promptCalls.Load())

	// 4. A fresh Gopass instance detects the already-unlocked age-agent session on startup.
	gp2, err := api.NewWithOptions(ctx, api.WithHostCallbacks(failingCB))
	require.NoError(t, err)
	t.Cleanup(func() { _ = gp2.Close(ctx) })

	st2, err := gp2.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st2.NeedsPassphrase)
	assert.True(t, st2.Unlocked)

	got2, err := gp2.Get(ctx, "app/written", "latest")
	require.NoError(t, err)
	assert.Equal(t, "agent-written", got2.Password())
	assert.Equal(t, int32(0), promptCalls.Load())

	// 5. Lock() clears the agent session so both instances see Unlocked=false.
	require.NoError(t, gp.Lock())

	st, err = gp.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)

	st2, err = gp2.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st2.NeedsPassphrase)
	assert.False(t, st2.Unlocked)
	assert.Equal(t, int32(0), promptCalls.Load())
}

func TestAPIUnlockOpenPGPStore(t *testing.T) {
	td := setupIsolatedEnv(t)
	const passphrase = "api-openpgp-passphrase"

	alice := newTestOpenPGPEntity(t, "Alice", "alice@example.com")
	aliceFP := entityFingerprintHex(alice)

	rootDir := filepath.Join(td, "openpgp-store")
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".gpg-id"), []byte(aliceFP+"\n"), 0o600))

	pgpDir := filepath.Join(appdir.UserConfig(), "openpgp")
	writePubring(t, pgpDir, alice)

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "crypto.backend", "openpgp"))
	require.NoError(t, cfg.Set("", "storage.backend", "fs"))
	require.NoError(t, cfg.Set("", "recipients.check", "false"))

	ctx := ctxutil.WithHidden(t.Context(), true)

	// Seed an encrypted secret before encrypting secring.gpg on disk.
	gpSeed, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		OpenPGPKeyProvider: &testOpenPGPProvider{entities: goopenpgp.EntityList{alice}},
	}))
	require.NoError(t, err)
	sec := secrets.New()
	sec.SetPassword("openpgp-api-secret")
	require.NoError(t, gpSeed.Set(ctx, "pgp/item", sec))
	require.NoError(t, gpSeed.Close(ctx))

	writeEncryptedSecring(t, pgpDir, alice, []byte(passphrase))

	var promptCalls atomic.Int32
	gp, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		PromptPassphrase: func(_ context.Context, _ string, _ bool) ([]byte, error) {
			promptCalls.Add(1)
			t.Errorf("PromptPassphrase must not be called")

			return nil, assert.AnError
		},
	}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = gp.Close(ctx) })

	// 1. Locked encrypted openpgp store reports NeedsPassphrase=true, Unlocked=false.
	st, err := gp.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)
	assert.Equal(t, []string{"openpgp"}, st.Backends)
	assert.Contains(t, st.PromptReason, "OpenPGP")
	assert.Equal(t, int32(0), promptCalls.Load())

	// 2. Empty and wrong passphrases fail with ErrInvalidPassphrase.
	require.ErrorIs(t, gp.Unlock(ctx, nil), api.ErrInvalidPassphrase)
	require.ErrorIs(t, gp.Unlock(ctx, []byte("wrong-openpgp")), api.ErrInvalidPassphrase)
	assert.Equal(t, int32(0), promptCalls.Load())

	// 3. Valid passphrase unlocks and warms Get with zero prompts.
	require.NoError(t, gp.Unlock(ctx, []byte(passphrase)))
	assert.Equal(t, int32(0), promptCalls.Load())

	st, err = gp.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.True(t, st.Unlocked)

	got, err := gp.Get(ctx, "pgp/item", "latest")
	require.NoError(t, err)
	assert.Equal(t, "openpgp-api-secret", got.Password())
	assert.Equal(t, int32(0), promptCalls.Load())

	// 4. Lock() re-locks openpgp so UnlockStatus reports Unlocked=false again.
	require.NoError(t, gp.Lock())

	st, err = gp.UnlockStatus(ctx)
	require.NoError(t, err)
	assert.True(t, st.NeedsPassphrase)
	assert.False(t, st.Unlocked)
	assert.Equal(t, int32(0), promptCalls.Load())
}

func TestAPIUnlockPlainGPGAndMixedMounts(t *testing.T) {
	t.Run("plain store needs no passphrase", func(t *testing.T) {
		td := setupIsolatedEnv(t)
		t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")

		rootDir := filepath.Join(td, "plain-store")
		require.NoError(t, os.MkdirAll(rootDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))

		cfg := config.New()
		require.NoError(t, cfg.SetPath(rootDir))
		require.NoError(t, cfg.Set("", "storage.backend", "fs"))

		ctx := ctxutil.WithHidden(t.Context(), true)
		gp, err := api.New(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { _ = gp.Close(ctx) })

		st, err := gp.UnlockStatus(ctx)
		require.NoError(t, err)
		assert.False(t, st.NeedsPassphrase)
		assert.True(t, st.Unlocked)
		assert.Equal(t, []string{"plain"}, st.Backends)
		assert.Empty(t, st.PromptReason)
		require.NoError(t, gp.Unlock(ctx, nil))
	})

	t.Run("gpg cli store reports NeedsPassphrase false", func(t *testing.T) {
		if _, err := exec.LookPath("gpg"); err != nil {
			t.Skip("gpg binary not installed")
		}

		td := setupIsolatedEnv(t)
		gpgHome := filepath.Join(td, "gnupg")
		require.NoError(t, os.MkdirAll(gpgHome, 0o700))
		t.Setenv("GNUPGHOME", gpgHome)

		rootDir := filepath.Join(td, "gpg-store")
		require.NoError(t, os.MkdirAll(rootDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".gpg-id"), []byte("0xDEADBEEF\n"), 0o600))

		cfg := config.New()
		require.NoError(t, cfg.SetPath(rootDir))
		require.NoError(t, cfg.Set("", "crypto.backend", "gpgcli"))
		require.NoError(t, cfg.Set("", "storage.backend", "fs"))

		ctx := ctxutil.WithHidden(t.Context(), true)
		gp, err := api.New(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { _ = gp.Close(ctx) })

		st, err := gp.UnlockStatus(ctx)
		require.NoError(t, err)
		assert.False(t, st.NeedsPassphrase)
		assert.True(t, st.Unlocked)
		assert.Equal(t, []string{"gpg"}, st.Backends)
		assert.Contains(t, st.PromptReason, "GPG agent")
		require.NoError(t, gp.Unlock(ctx, nil))
	})

	t.Run("mixed plain root and age submounts aggregate backends and unlock all mounts", func(t *testing.T) {
		td := setupIsolatedEnv(t)
		t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")
		const passphrase = "mixed-mount-passphrase"

		id, err := age.GenerateX25519Identity()
		require.NoError(t, err)
		recp := id.Recipient().String()
		writeScryptAgeIdentityFile(t, passphrase, id)

		rootDir := filepath.Join(td, "plain-root")
		require.NoError(t, os.MkdirAll(rootDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))

		workDir := filepath.Join(td, "age-work")
		require.NoError(t, os.MkdirAll(workDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".age-recipients"), []byte(recp+"\n"), 0o600))
		encryptAgeSecretFile(t, filepath.Join(workDir, "db.age"), id.Recipient(), []byte("work-secret\n"))

		personalDir := filepath.Join(td, "age-personal")
		require.NoError(t, os.MkdirAll(personalDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(personalDir, ".age-recipients"), []byte(recp+"\n"), 0o600))
		encryptAgeSecretFile(t, filepath.Join(personalDir, "note.age"), id.Recipient(), []byte("personal-secret\n"))

		cfg := config.New()
		require.NoError(t, cfg.SetPath(rootDir))
		require.NoError(t, cfg.Set("", "storage.backend", "fs"))
		require.NoError(t, cfg.Set("", "age.agent-enabled", "false"))
		require.NoError(t, cfg.Set("", "recipients.check", "false"))
		require.NoError(t, cfg.SetMountPath("work", workDir))
		require.NoError(t, cfg.SetMountPath("personal", personalDir))

		ctx := ctxutil.WithHidden(t.Context(), true)

		var promptCalls atomic.Int32
		gp, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
			PromptPassphrase: func(_ context.Context, _ string, _ bool) ([]byte, error) {
				promptCalls.Add(1)
				t.Errorf("PromptPassphrase must not be called")

				return nil, assert.AnError
			},
		}))
		require.NoError(t, err)
		t.Cleanup(func() { _ = gp.Close(ctx) })

		st, err := gp.UnlockStatus(ctx)
		require.NoError(t, err)
		assert.True(t, st.NeedsPassphrase)
		assert.False(t, st.Unlocked)
		assert.Equal(t, []string{"age", "plain"}, st.Backends)

		require.NoError(t, gp.Unlock(ctx, []byte(passphrase)))

		st, err = gp.UnlockStatus(ctx)
		require.NoError(t, err)
		assert.True(t, st.NeedsPassphrase)
		assert.True(t, st.Unlocked)

		// Both distinct mounted age leaf stores must be warmed and decrypt with zero prompts.
		s1, err := gp.Get(ctx, "work/db", "latest")
		require.NoError(t, err)
		assert.Equal(t, "work-secret", s1.Password())

		s2, err := gp.Get(ctx, "personal/note", "latest")
		require.NoError(t, err)
		assert.Equal(t, "personal-secret", s2.Password())
		assert.Equal(t, int32(0), promptCalls.Load())

		require.NoError(t, gp.Lock())

		st, err = gp.UnlockStatus(ctx)
		require.NoError(t, err)
		assert.True(t, st.NeedsPassphrase)
		assert.False(t, st.Unlocked)
	})

	t.Run("mixed age and openpgp mounts roll back on partial passphrase failure", func(t *testing.T) {
		td := setupIsolatedEnv(t)
		const agePass = "shared-pass-age-only"
		const pgpPass = "different-openpgp-pass"

		id, err := age.GenerateX25519Identity()
		require.NoError(t, err)
		writeScryptAgeIdentityFile(t, agePass, id)

		alice := newTestOpenPGPEntity(t, "Mixed", "mixed@example.com")
		aliceFP := entityFingerprintHex(alice)
		pgpDir := filepath.Join(appdir.UserConfig(), "openpgp")
		writePubring(t, pgpDir, alice)
		writeEncryptedSecring(t, pgpDir, alice, []byte(pgpPass))

		rootDir := filepath.Join(td, "age-root")
		require.NoError(t, os.MkdirAll(rootDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".age-recipients"), []byte(id.Recipient().String()+"\n"), 0o600))

		pgpMountDir := filepath.Join(td, "pgp-mount")
		require.NoError(t, os.MkdirAll(pgpMountDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(pgpMountDir, ".gpg-id"), []byte(aliceFP+"\n"), 0o600))

		cfg := config.New()
		require.NoError(t, cfg.SetPath(rootDir))
		require.NoError(t, cfg.Set("", "crypto.backend", "openpgp"))
		require.NoError(t, cfg.Set("", "storage.backend", "fs"))
		require.NoError(t, cfg.Set("", "age.agent-enabled", "false"))
		require.NoError(t, cfg.Set("", "recipients.check", "false"))
		require.NoError(t, cfg.SetMountPath("pgp", pgpMountDir))

		ctx := ctxutil.WithHidden(t.Context(), true)
		gp, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
			PromptPassphrase: func(_ context.Context, _ string, _ bool) ([]byte, error) {
				t.Errorf("PromptPassphrase must not be called")

				return nil, assert.AnError
			},
		}))
		require.NoError(t, err)
		t.Cleanup(func() { _ = gp.Close(ctx) })

		st, err := gp.UnlockStatus(ctx)
		require.NoError(t, err)
		assert.True(t, st.NeedsPassphrase)
		assert.False(t, st.Unlocked)
		assert.Equal(t, []string{"age", "openpgp"}, st.Backends)
		assert.Contains(t, st.PromptReason, "age / OpenPGP")

		// Supplying only age's passphrase fails on openpgp and rolls back root's unlock.
		err = gp.Unlock(ctx, []byte(agePass))
		require.ErrorIs(t, err, api.ErrInvalidPassphrase)

		st, err = gp.UnlockStatus(ctx)
		require.NoError(t, err)
		assert.True(t, st.NeedsPassphrase)
		assert.False(t, st.Unlocked)
	})
}

func TestAPIUnlockConcurrentRace(t *testing.T) {
	td := setupIsolatedEnv(t)
	const passphrase = "concurrent-api-passphrase"

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	recp := id.Recipient().String()
	writeScryptAgeIdentityFile(t, passphrase, id)

	rootDir := filepath.Join(td, "race-age-store")
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".age-recipients"), []byte(recp+"\n"), 0o600))
	encryptAgeSecretFile(t, filepath.Join(rootDir, "race.age"), id.Recipient(), []byte("race-val\n"))

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "storage.backend", "fs"))
	require.NoError(t, cfg.Set("", "age.agent-enabled", "false"))
	require.NoError(t, cfg.Set("", "recipients.check", "false"))

	ctx := ctxutil.WithHidden(t.Context(), true)
	gp, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		PromptPassphrase: func(_ context.Context, _ string, _ bool) ([]byte, error) {
			return nil, assert.AnError
		},
	}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = gp.Close(ctx) })

	require.NoError(t, gp.Unlock(ctx, []byte(passphrase)))

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				_, _ = gp.UnlockStatus(ctx)
				_, _ = gp.Get(ctx, "race", "latest")
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 5 {
			_ = gp.Unlock(ctx, []byte(passphrase))
			_ = gp.Lock()
			_ = gp.Unlock(ctx, []byte(passphrase))
		}
	}()
	wg.Wait()
}
