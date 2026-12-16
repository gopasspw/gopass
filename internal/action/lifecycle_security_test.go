package action

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/plain"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type ambiguousMockCrypto struct {
	*plain.Mocker
	matches   []string
	formatted map[string]string
}

func (a *ambiguousMockCrypto) Name() string { return "gpgcli" }

func (a *ambiguousMockCrypto) FindRecipients(context.Context, ...string) ([]string, error) {
	return a.matches, nil
}

func (a *ambiguousMockCrypto) FormatKey(_ context.Context, id, _ string) string {
	if s, ok := a.formatted[id]; ok {
		return s
	}

	return id
}

func TestRecipientsRemoveWarningAndLastRecipientGuard(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	var outBuf bytes.Buffer
	ctx = out.WithWriter(ctx, &outBuf, &outBuf)
	origOut, origErr, origStdout := out.Stdout, out.Stderr, stdout
	out.Stdout = &outBuf
	out.Stderr = &outBuf
	stdout = &outBuf
	t.Cleanup(func() {
		out.Stdout = origOut
		out.Stderr = origErr
		stdout = origStdout
	})

	// Removing the sole remaining recipient without --force must fail.
	err = act.RecipientsRemove(ctx, gptest.CliCtx(ctx, t, "0xDEADBEEF"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "last remaining recipient")

	// Add a second recipient, then remove the first by exact ID (direct path)
	// and assert removalWarning is printed.
	require.NoError(t, act.RecipientsAdd(ctx, gptest.CliCtx(ctx, t, "0xFEEDBEEF")))
	outBuf.Reset()

	require.NoError(t, act.RecipientsRemove(ctx, gptest.CliCtx(ctx, t, "0xDEADBEEF")))
	assert.Contains(t, outBuf.String(), "REMOVING A USER WILL NOT REVOKE ACCESS FROM OLD REVISONS")
}

func TestRecipientsResolveAbortsOnAmbiguousMatchAndSanitizesFormatKey(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	var outBuf, errBuf bytes.Buffer
	ctx = out.WithWriter(ctx, &outBuf, &errBuf)

	ambig := &ambiguousMockCrypto{
		Mocker:  plain.New(),
		matches: []string{"AAAA1111AAAA1111AAAA1111AAAA1111AAAA1111", "BBBB2222BBBB2222BBBB2222BBBB2222BBBB2222"},
		formatted: map[string]string{
			"AAAA1111AAAA1111AAAA1111AAAA1111AAAA1111": "Alice \x1b]52;c;YQ==\x07 <alice@example.com>",
			"BBBB2222BBBB2222BBBB2222BBBB2222BBBB2222": "Bob <bob@example.com>",
		},
	}

	_, _, err = act.recipients.resolveRecipientForRemove(ctx, ambig, "alice", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ambiguous recipient")
	assert.NotContains(t, outBuf.String(), "\x1b")
	assert.NotContains(t, outBuf.String(), "\x07")
}

func TestInitExportPublicKeyRefusesOverwriteAndSymlink(t *testing.T) {
	_ = gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithInteractive(ctx, true)
	ctx = ctxutil.WithAlwaysYes(ctx, false)

	dir := t.TempDir()
	t.Chdir(dir)

	oldStdin, oldStderr := termio.Stdin, termio.Stderr
	t.Cleanup(func() { termio.Stdin, termio.Stderr = oldStdin, oldStderr })
	termio.Stderr = io.Discard

	h := &setupHandler{}

	// First export creates 0600 file.
	termio.Stdin = strings.NewReader("y\n")
	require.NoError(t, h.initExportPublicKey(ctx, pubKeyExportCrypto{plain.New()}, "alice"))

	fn := filepath.Join(dir, "alice.pub.key")
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(fn)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	}

	// Second export to same file must fail due to O_EXCL.
	termio.Stdin = strings.NewReader("y\n")
	err := h.initExportPublicKey(ctx, pubKeyExportCrypto{plain.New()}, "alice")
	require.Error(t, err)

	// Export targeting a symlink must also fail without touching target.
	if runtime.GOOS != "windows" {
		victim := filepath.Join(dir, "victim")
		require.NoError(t, os.WriteFile(victim, []byte("keep"), 0o600))
		require.NoError(t, os.Symlink(victim, filepath.Join(dir, "bob.pub.key")))

		termio.Stdin = strings.NewReader("y\n")
		err = h.initExportPublicKey(ctx, pubKeyExportCrypto{plain.New()}, "bob")
		require.Error(t, err)

		got, err := os.ReadFile(victim)
		require.NoError(t, err)
		assert.Equal(t, "keep", string(got))
	}
}

func TestInitDetectPassagePromptsAndTargetsStoreSubdir(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithInteractive(ctx, true)
	ctx = ctxutil.WithAlwaysYes(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	passageDir := filepath.Join(u.Dir, ".passage")
	passageStoreDir := filepath.Join(passageDir, "store")
	require.NoError(t, os.MkdirAll(passageStoreDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(passageDir, "identities"), []byte("AGE-SECRET-KEY-1TEST\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(passageStoreDir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))

	oldStdin, oldStderr := termio.Stdin, termio.Stderr
	t.Cleanup(func() { termio.Stdin, termio.Stderr = oldStdin, oldStderr })
	termio.Stderr = io.Discard

	// Declining prompt must not mount passage.
	termio.Stdin = strings.NewReader("n\n")
	require.NoError(t, act.setup.initDetectPassage(ctx))
	assert.NotContains(t, act.Store.Mounts(), "passage")

	// Accepting prompt mounts ~/.passage/store, NOT ~/.passage.
	termio.Stdin = strings.NewReader("y\n")
	require.NoError(t, act.setup.initDetectPassage(ctx))
	assert.Equal(t, passageStoreDir, act.Store.Mounts()["passage"])
}

func TestCloneSubmountRequiresInitializedRootBeforeCloning(t *testing.T) {
	u := gptest.NewUnitTester(t)
	// Remove root store ID file so root store is NOT initialized.
	require.NoError(t, os.Remove(filepath.Join(u.StoreDir(""), ".plain-id")))

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)
	ctx = backend.WithCryptoBackend(ctx, backend.Plain)
	ctx = backend.WithStorageBackend(ctx, backend.GitFS)

	cfg := config.NewInMemory()
	require.NoError(t, cfg.SetPath(u.StoreDir("")))
	act, err := newAction(cfg, semver.Version{}, false)
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	cloneTarget := filepath.Join(t.TempDir(), "should-not-be-created", "sub")
	err = act.clone(ctx, "https://user:SENTINEL_CLONE_PASS@example.invalid/repo.git", "team", cloneTarget)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Root-Store is not initialized")
	assert.NotContains(t, err.Error(), "SENTINEL_CLONE_PASS")
	assert.NoDirExists(t, filepath.Dir(cloneTarget))
}

func TestNonEmptyRemoteErrorRedactsURLCredentials(t *testing.T) {
	t.Parallel()

	err := nonEmptyRemoteError("gopass", "team", "https://alice:SENTINEL_REMOTE_SECRET@git.example.com/team/pass.git", []string{"main"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "SENTINEL_REMOTE_SECRET")
	assert.Contains(t, err.Error(), "REDACTED@git.example.com")
}

func TestAutoSyncIntervalConcurrencyAndOverflow(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithInteractive(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, true)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)
	require.NoError(t, act.cfg.Set("", "core.autosync", "false"))

	ctx = out.WithWriter(ctx, io.Discard, io.Discard)

	t.Setenv("GOPASS_AUTOSYNC_INTERVAL", "999999999999")
	autosyncMu.Lock()
	origInterval := autosyncInterval
	autosyncMu.Unlock()
	t.Cleanup(func() {
		autosyncMu.Lock()
		autosyncInterval = origInterval
		autosyncMu.Unlock()
	})

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			_ = act.syncH.autoSync(ctx)
		})
	}
	wg.Wait()

	autosyncMu.Lock()
	got := autosyncInterval
	autosyncMu.Unlock()
	assert.Positive(t, got, "autosyncInterval must not overflow to negative duration")
}
