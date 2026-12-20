package action

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blang/semver/v4"
	git "github.com/go-git/go-git/v5"
	gitcfg "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSync(t *testing.T) {
	u := gptest.NewUnitTester(t)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
	}()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	t.Run("default", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.Sync(ctx, gptest.CliCtx(ctx, t)))
	})

	t.Run("sync --store=root", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.Sync(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"store": "root"})))
	})

	t.Run("sync --store with mounts prints the store once", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, u.InitStore("sub1"))
		require.NoError(t, u.InitStore("sub2"))
		require.NoError(t, act.Store.AddMount(ctx, "sub1", u.StoreDir("sub1")))
		require.NoError(t, act.Store.AddMount(ctx, "sub2", u.StoreDir("sub2")))

		// newMock runs an autosync, which would make sync skip this run.
		autosyncMu.Lock()
		autosyncLastRun = time.Time{}
		autosyncMu.Unlock()

		buf.Reset()
		require.NoError(t, act.Sync(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"store": "sub1"})))
		assert.Equal(t, 1, strings.Count(buf.String(), `Syncing with store/remote "sub1"`), buf.String())
	})
}

func TestSyncReadOnlyAndPinVerificationCLI(t *testing.T) {
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")
	t.Setenv("GOPASS_CONFIG_NO_MIGRATE", "true")
	t.Setenv("GOPASS_CONFIG", filepath.Join(td, "config"))
	t.Setenv("PASSWORD_STORE_DIR", "")

	storeDir := filepath.Join(td, "root")
	remoteDir := filepath.Join(td, "remote.git")
	_, err := git.PlainInit(remoteDir, true)
	require.NoError(t, err)

	require.NoError(t, os.MkdirAll(storeDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(storeDir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))

	repo, err := git.PlainInit(storeDir, false)
	require.NoError(t, err)
	wt, err := repo.Worktree()
	require.NoError(t, err)
	_, err = wt.Add(".plain-id")
	require.NoError(t, err)
	sig := &object.Signature{Name: "CLI Test", Email: "cli@example.com", When: time.Now().Add(-time.Minute)}
	_, err = wt.Commit("Initial", &git.CommitOptions{Author: sig, Committer: sig})
	require.NoError(t, err)
	_, err = repo.CreateRemote(&gitcfg.RemoteConfig{Name: "origin", URLs: []string{remoteDir}})
	require.NoError(t, err)
	require.NoError(t, repo.PushContext(t.Context(), &git.PushOptions{RemoteName: "origin"}))

	cfg := config.New()
	require.NoError(t, cfg.SetPath(storeDir))
	require.NoError(t, cfg.Set("", "storage.backend", "gogit"))
	require.NoError(t, cfg.Set("", "gogit.allow-unsigned-commits", "true"))
	require.NoError(t, cfg.Set("", "core.readonly", "true"))
	require.NoError(t, cfg.Set("", "recipients.check", "true"))

	act, err := newAction(cfg, semver.Version{}, false)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	ctx := out.WithWriter(t.Context(), buf, buf)
	ctx = cfg.WithConfig(ctx)
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = backend.WithCryptoBackend(ctx, backend.Plain)
	ctx = backend.WithStorageBackend(ctx, backend.GoGit)

	initialized, err := act.Store.IsInitialized(ctx)
	require.NoError(t, err)
	require.True(t, initialized)

	// Reset debounce so sync executes immediately.
	autosyncMu.Lock()
	autosyncLastRun = time.Time{}
	autosyncMu.Unlock()

	// 1. Readonly sync pulls cleanly and prints "pull (readonly) ..." and "All done".
	require.NoError(t, act.Sync(ctx, gptest.CliCtx(ctx, t)))
	assert.Contains(t, buf.String(), "pull (readonly)")
	assert.Contains(t, buf.String(), "All done")

	// 2. Collaborator tampers with .plain-id on remote; CLI sync must flag pin mismatch,
	//    omit "All done", advise 'gopass recipients ack', and preserve exit code 0.
	collabDir := filepath.Join(t.TempDir(), "collab")
	collabRepo, err := git.PlainCloneContext(t.Context(), collabDir, false, &git.CloneOptions{URL: remoteDir})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(collabDir, ".plain-id"), []byte("0xDEADBEEF\n0xEVILKEY\n"), 0o600))
	collabWT, err := collabRepo.Worktree()
	require.NoError(t, err)
	_, err = collabWT.Add(".plain-id")
	require.NoError(t, err)
	sig2 := &object.Signature{Name: "Collab", Email: "collab@example.com", When: time.Now()}
	_, err = collabWT.Commit("Tamper recipients", &git.CommitOptions{Author: sig2, Committer: sig2})
	require.NoError(t, err)
	require.NoError(t, collabRepo.PushContext(t.Context(), &git.PushOptions{RemoteName: "origin"}))

	autosyncMu.Lock()
	autosyncLastRun = time.Time{}
	autosyncMu.Unlock()

	buf.Reset()
	require.NoError(t, act.Sync(ctx, gptest.CliCtx(ctx, t)))
	assert.Contains(t, buf.String(), "Failed to verify recipients")
	assert.Contains(t, buf.String(), "gopass recipients ack")
	assert.NotContains(t, buf.String(), "All done")
}
