package action

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/backend"
	agebackend "github.com/gopasspw/gopass/internal/backend/crypto/age"
	"github.com/gopasspw/gopass/internal/backend/storage/gogit"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/pair"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecipientsMigratePQC_EndToEnd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", home)
	t.Setenv("GOPASS_GIT_BACKEND", "gogit")
	t.Setenv("GOPASS_AGE_PASSWORD", "keyring-test-passphrase")

	cfg := config.NewInMemory()
	rootDir := filepath.Join(home, "store-root")
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "core.autopush", "false"))
	require.NoError(t, cfg.Set("", "age.agent-enabled", "false"))

	ctx := cfg.WithConfig(t.Context())
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)
	ctx = ctxutil.WithUsername(ctx, "Test User")
	ctx = ctxutil.WithEmail(ctx, "test@example.com")
	ctx = ctxutil.WithAgePassphrase(ctx, "keyring-test-passphrase")
	ctx = agebackend.WithOnlyNative(ctx, true)

	// Bootstrap a classical X25519 identity in the real encrypted age keyring.
	xID, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	ageDir := filepath.Join(home, ".config", "gopass", "age")
	require.NoError(t, os.MkdirAll(ageDir, 0o700))

	var encKeyring bytes.Buffer
	sc, err := age.NewScryptRecipient("keyring-test-passphrase")
	require.NoError(t, err)
	sc.SetWorkFactor(10)
	w, err := age.Encrypt(&encKeyring, sc)
	require.NoError(t, err)
	_, err = w.Write([]byte(xID.String() + "\n"))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	require.NoError(t, os.WriteFile(filepath.Join(ageDir, "identities"), encKeyring.Bytes(), 0o600))

	// Initialize a legacy classical X25519 age store with secrets.
	_, err = gogit.Init(ctx, rootDir, "Test User", "test@example.com")
	require.NoError(t, err)
	initCtx := backend.WithCryptoBackend(backend.WithStorageBackend(ctx, backend.GoGit), backend.Age)

	act, err := newAction(cfg, semver.Version{}, false)
	require.NoError(t, err)
	require.NoError(t, act.Store.Init(initCtx, "", rootDir, xID.Recipient().String()))

	sec1 := secrets.NewAKV()
	sec1.SetPassword("legacy-secret-alpha")
	require.NoError(t, act.Store.Set(ctx, "app/alpha", sec1))

	sec2 := secrets.NewAKV()
	sec2.SetPassword("legacy-secret-beta")
	require.NoError(t, act.Store.Set(ctx, "app/beta", sec2))

	// Confirm secrets start out classically encrypted (X25519 stanza).
	beforeCipher, err := os.ReadFile(filepath.Join(rootDir, "app", "alpha.age"))
	require.NoError(t, err)
	assert.Contains(t, string(beforeCipher), "-> X25519 ")

	// Include an additional teammate PQ recipient alongside our auto-generated local PQ key.
	teammatePQ, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	var stdoutBuf, stderrBuf bytes.Buffer
	runCtx := out.WithWriter(ctx, &stdoutBuf, &stderrBuf)

	cmd := gptest.CliCtxWithFlags(runCtx, t, nil, teammatePQ.Recipient().String())
	require.NoError(t, act.RecipientsMigratePQC(runCtx, cmd))

	// Verify .age-recipients now contains ONLY post-quantum recipients (local + teammate).
	newRecps := act.Store.ListRecipients(runCtx, "")
	require.Len(t, newRecps, 2)
	for _, r := range newRecps {
		assert.True(t, pair.IsPostQuantumAgeRecipient(r), "expected PQ recipient, got %q", r)
	}
	assert.Contains(t, newRecps, teammatePQ.Recipient().String())

	// Verify both secrets were re-encrypted with mlkem768x25519 stanzas and decrypt cleanly.
	afterCipher, err := os.ReadFile(filepath.Join(rootDir, "app", "alpha.age"))
	require.NoError(t, err)
	assert.Contains(t, string(afterCipher), "-> mlkem768x25519 ")
	assert.NotContains(t, string(afterCipher), "-> X25519 ")

	gotAlpha, err := act.Store.Get(runCtx, "app/alpha")
	require.NoError(t, err)
	assert.Equal(t, "legacy-secret-alpha", gotAlpha.Password())

	gotBeta, err := act.Store.Get(runCtx, "app/beta")
	require.NoError(t, err)
	assert.Equal(t, "legacy-secret-beta", gotBeta.Password())

	// Verify teammate's PQ key can also decrypt the migrated secrets.
	tr, err := age.Decrypt(bytes.NewReader(afterCipher), teammatePQ)
	require.NoError(t, err)
	var teamPlain bytes.Buffer
	_, err = teamPlain.ReadFrom(tr)
	require.NoError(t, err)
	assert.Contains(t, teamPlain.String(), "legacy-secret-alpha")

	// Verify old classical identity was preserved in keyring alongside the new PQ identity.
	sub, err := act.Store.GetSubStore("")
	require.NoError(t, err)
	allIDs, err := sub.Crypto().ListIdentities(runCtx)
	require.NoError(t, err)
	assert.Contains(t, allIDs, xID.Recipient().String())
	hasLocalPQ := false
	for _, id := range allIDs {
		if strings.HasPrefix(id, "age1pq1") {
			hasLocalPQ = true
		}
	}
	assert.True(t, hasLocalPQ, "expected new local age1pq1... identity in keyring")

	// Re-running migrate-pqc on an already-PQC store is idempotent.
	stdoutBuf.Reset()
	require.NoError(t, act.RecipientsMigratePQC(runCtx, gptest.CliCtx(runCtx, t)))
	assert.Contains(t, stdoutBuf.String(), "already uses post-quantum")
}

func TestRecipientsMigratePQC_Guards(t *testing.T) {
	t.Run("rejects read-only store and classical positional arg", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, true)
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)

		// Classical positional arg rejected upfront.
		xID, err := age.GenerateX25519Identity()
		require.NoError(t, err)
		err = env.act.RecipientsMigratePQC(ctx, gptest.CliCtxWithFlags(ctx, t, nil, xID.Recipient().String()))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not a post-quantum age recipient")

		// Non-age mount (work is OpenPGP) rejected.
		err = env.act.RecipientsMigratePQC(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"store": "work"}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "only supported for age stores")

		// Read-only store rejected monotonically.
		cfg, _ := config.FromContext(ctx)
		require.NotNil(t, cfg)
		require.NoError(t, cfg.Set("", "core.readonly", "true"))
		err = env.act.RecipientsMigratePQC(ctx, gptest.CliCtx(ctx, t))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "read-only")
	})

	t.Run("command registration", func(t *testing.T) {
		u := gptest.NewUnitTester(t)
		ctx := config.NewContextInMemory()
		ctx = ctxutil.WithInteractive(ctx, false)
		act, err := newMock(ctx, u.StoreDir(""))
		require.NoError(t, err)

		recpCmd := findCommand(act.GetCommands(), "recipients")
		require.NotNil(t, recpCmd)
		migrateCmd := findCommand(recpCmd.Commands, "migrate-pqc")
		require.NotNil(t, migrateCmd)
		assert.Contains(t, migrateCmd.Aliases, "pqc")
	})
}

// setupMigratePQCStore creates a classical age store with two secrets, a git
// remote and core.autopush enabled.
func setupMigratePQCStore(t *testing.T) (context.Context, *Action, string, string) {
	t.Helper()

	home := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", home)
	t.Setenv("GOPASS_GIT_BACKEND", "gogit")
	t.Setenv("GOPASS_AGE_PASSWORD", "keyring-test-passphrase")

	cfg := config.NewInMemory()
	rootDir := filepath.Join(home, "store-root")
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "core.autopush", "false"))
	require.NoError(t, cfg.Set("", "age.agent-enabled", "false"))

	ctx := cfg.WithConfig(t.Context())
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)
	ctx = ctxutil.WithUsername(ctx, "Test User")
	ctx = ctxutil.WithEmail(ctx, "test@example.com")
	ctx = ctxutil.WithAgePassphrase(ctx, "keyring-test-passphrase")
	ctx = agebackend.WithOnlyNative(ctx, true)

	xID, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	ageDir := filepath.Join(home, ".config", "gopass", "age")
	require.NoError(t, os.MkdirAll(ageDir, 0o700))

	var keyring bytes.Buffer
	sc, err := age.NewScryptRecipient("keyring-test-passphrase")
	require.NoError(t, err)
	sc.SetWorkFactor(10)
	w, err := age.Encrypt(&keyring, sc)
	require.NoError(t, err)
	_, err = w.Write([]byte(xID.String() + "\n"))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	require.NoError(t, os.WriteFile(filepath.Join(ageDir, "identities"), keyring.Bytes(), 0o600))

	g, err := gogit.Init(ctx, rootDir, "Test User", "test@example.com")
	require.NoError(t, err)
	initCtx := backend.WithCryptoBackend(backend.WithStorageBackend(ctx, backend.GoGit), backend.Age)

	act, err := newAction(cfg, semver.Version{}, false)
	require.NoError(t, err)
	require.NoError(t, act.Store.Init(initCtx, "", rootDir, xID.Recipient().String()))

	for _, name := range []string{"app/alpha", "app/beta"} {
		sec := secrets.NewAKV()
		sec.SetPassword("legacy-secret")
		require.NoError(t, act.Store.Set(ctx, name, sec))
	}

	// The remote does not exist, so every push fails.
	require.NoError(t, g.AddRemote(ctx, "origin", filepath.Join(home, "missing.git")))
	require.NoError(t, cfg.Set("", "core.autopush", "true"))

	return ctx, act, rootDir, xID.Recipient().String()
}

func TestRecipientsMigratePQC_PushFails(t *testing.T) {
	baseCtx, act, rootDir, _ := setupMigratePQCStore(t)

	var stdoutBuf, stderrBuf bytes.Buffer
	ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
	require.NoError(t, act.RecipientsMigratePQC(ctx, gptest.CliCtx(ctx, t)))
	assert.Contains(t, stdoutBuf.String()+stderrBuf.String(), "the changes were not pushed")

	for _, r := range act.Store.ListRecipients(ctx, "") {
		assert.True(t, pair.IsPostQuantumAgeRecipient(r), "expected PQ recipient, got %q", r)
	}
	for _, name := range []string{"alpha.age", "beta.age"} {
		buf, err := os.ReadFile(filepath.Join(rootDir, "app", name))
		require.NoError(t, err)
		assert.Contains(t, string(buf), "-> mlkem768x25519 ", name)
		assert.NotContains(t, string(buf), "-> X25519 ", name)
	}
}

func TestRecipientsMigratePQC_UndecryptableEntryChangesNothing(t *testing.T) {
	baseCtx, act, rootDir, classical := setupMigratePQCStore(t)

	cfg, _ := config.FromContext(baseCtx)
	require.NoError(t, cfg.Set("", "core.autopush", "false"))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, "app", "broken.age"), []byte("garbage\n"), 0o600))

	files := []string{".age-recipients", "app/alpha.age", "app/beta.age"}
	before := make(map[string]string, len(files))
	for _, name := range files {
		buf, err := os.ReadFile(filepath.Join(rootDir, filepath.FromSlash(name)))
		require.NoError(t, err)
		before[name] = string(buf)
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
	err := act.RecipientsMigratePQC(ctx, gptest.CliCtx(ctx, t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "app/broken")

	assert.Equal(t, []string{classical}, act.Store.ListRecipients(ctx, ""))
	for _, name := range files {
		buf, err := os.ReadFile(filepath.Join(rootDir, filepath.FromSlash(name)))
		require.NoError(t, err)
		assert.Equal(t, before[name], string(buf), name)
	}
}
