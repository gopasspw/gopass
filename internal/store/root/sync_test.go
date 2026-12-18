package root

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	gitcfg "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func initBareRemote(t *testing.T, dir string) string {
	t.Helper()

	_, err := git.PlainInit(dir, true)
	require.NoError(t, err)

	return dir
}

func initGoGitStoreWithRemote(t *testing.T, ctx context.Context, storeDir, bareRemote string) {
	t.Helper()

	require.NoError(t, os.MkdirAll(storeDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(storeDir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))

	repo, err := git.PlainInit(storeDir, false)
	require.NoError(t, err)

	wt, err := repo.Worktree()
	require.NoError(t, err)
	_, err = wt.Add(".plain-id")
	require.NoError(t, err)

	sig := &object.Signature{
		Name:  "Test User",
		Email: "test@example.com",
		When:  time.Now().Add(-time.Minute),
	}
	_, err = wt.Commit("Initial commit", &git.CommitOptions{Author: sig, Committer: sig})
	require.NoError(t, err)

	_, err = repo.CreateRemote(&gitcfg.RemoteConfig{
		Name: "origin",
		URLs: []string{bareRemote},
	})
	require.NoError(t, err)

	err = repo.PushContext(ctx, &git.PushOptions{RemoteName: "origin"})
	require.NoError(t, err)
}

func pushCollaboratorFile(t *testing.T, ctx context.Context, bareRemote, relPath string, content []byte, msg string) {
	t.Helper()

	collabDir := filepath.Join(t.TempDir(), "collab")
	repo, err := git.PlainCloneContext(ctx, collabDir, false, &git.CloneOptions{URL: bareRemote})
	require.NoError(t, err)

	fullPath := filepath.Join(collabDir, filepath.FromSlash(relPath))
	require.NoError(t, os.MkdirAll(filepath.Dir(fullPath), 0o700))
	require.NoError(t, os.WriteFile(fullPath, content, 0o600))

	wt, err := repo.Worktree()
	require.NoError(t, err)
	_, err = wt.Add(relPath)
	require.NoError(t, err)

	sig := &object.Signature{
		Name:  "Collaborator",
		Email: "collab@example.com",
		When:  time.Now(),
	}
	_, err = wt.Commit(msg, &git.CommitOptions{Author: sig, Committer: sig})
	require.NoError(t, err)

	err = repo.PushContext(ctx, &git.PushOptions{RemoteName: "origin"})
	require.NoError(t, err)
}

func bareRemoteHasFile(t *testing.T, bareRemote, relPath string) bool {
	t.Helper()

	repo, err := git.PlainOpen(bareRemote)
	require.NoError(t, err)

	refs, err := repo.References()
	require.NoError(t, err)
	defer refs.Close()

	var headHash plumbing.Hash
	err = refs.ForEach(func(ref *plumbing.Reference) error {
		if ref.Name().IsBranch() {
			headHash = ref.Hash()
		}

		return nil
	})
	require.NoError(t, err)
	if headHash.IsZero() {
		return false
	}

	commit, err := repo.CommitObject(headHash)
	require.NoError(t, err)
	treeObj, err := commit.Tree()
	require.NoError(t, err)
	_, err = treeObj.File(relPath)

	return err == nil
}

type rootGitFixture struct {
	rs         *Store
	cfg        *config.Config
	rootRemote string
	teamRemote string
}

func setupGoGitRootStore(t *testing.T) (context.Context, rootGitFixture) {
	t.Helper()

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")
	t.Setenv("GOPASS_CONFIG_NO_MIGRATE", "true")
	t.Setenv("GOPASS_CONFIG", filepath.Join(td, "config"))
	t.Setenv("PASSWORD_STORE_DIR", "")

	rootDir := filepath.Join(td, "root")
	rootRemote := initBareRemote(t, filepath.Join(td, "root-remote.git"))

	teamDir := filepath.Join(td, "team")
	teamRemote := initBareRemote(t, filepath.Join(td, "team-remote.git"))

	ctx := ctxutil.WithAlwaysYes(t.Context(), true)
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = ctxutil.WithUsername(ctx, "Test User")
	ctx = ctxutil.WithEmail(ctx, "test@example.com")

	initGoGitStoreWithRemote(t, ctx, rootDir, rootRemote)
	initGoGitStoreWithRemote(t, ctx, teamDir, teamRemote)

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.SetMountPath("team", teamDir))
	require.NoError(t, cfg.Set("", "storage.backend", "gogit"))
	require.NoError(t, cfg.Set("", "core.autopush", "false"))
	require.NoError(t, cfg.Set("", "gogit.allow-unsigned-commits", "true"))

	rs := New(cfg)
	ctx = rs.WithStoreConfig(ctx)
	ctx = backend.WithCryptoBackend(ctx, backend.Plain)
	ctx = backend.WithStorageBackend(ctx, backend.GoGit)

	initialized, err := rs.IsInitialized(ctx)
	require.NoError(t, err)
	require.True(t, initialized)

	return ctx, rootGitFixture{
		rs:         rs,
		cfg:        cfg,
		rootRemote: rootRemote,
		teamRemote: teamRemote,
	}
}

func TestSyncRootAndMountBidirectional(t *testing.T) {
	ctx, f := setupGoGitRootStore(t)

	// Write a local secret to root (autopush=false keeps it local until Sync).
	sec := secrets.New()
	sec.SetPassword("root-secret-pw")
	require.NoError(t, f.rs.Set(ctx, "local-root", sec))
	assert.False(t, bareRemoteHasFile(t, f.rootRemote, "local-root.txt"))

	// Push a secret from a collaborator into team's bare remote.
	pushCollaboratorFile(t, ctx, f.teamRemote, "from-remote.txt", []byte("remote-pw\n"), "Add remote secret")

	// Sync all mounts.
	require.NoError(t, f.rs.Sync(ctx))

	// Root local commit must now be on rootRemote; team remote secret must be pulled locally.
	assert.True(t, bareRemoteHasFile(t, f.rootRemote, "local-root.txt"))
	got, err := f.rs.Get(ctx, "team/from-remote")
	require.NoError(t, err)
	assert.Equal(t, "remote-pw", got.Password())

	// SyncMount("<root>") and SyncMount("team") both work cleanly.
	require.NoError(t, f.rs.SyncMount(ctx, "<root>"))
	require.NoError(t, f.rs.SyncMount(ctx, "team"))
}

func TestSyncReadOnlyPullsWithoutPushing(t *testing.T) {
	ctx, f := setupGoGitRootStore(t)

	// Mark "team" read-only in user config.
	require.NoError(t, f.cfg.Set("", "store.team.core.readonly", "true"))

	// Create an unpushed local commit directly in team's git repo to verify
	// that readonly sync pulls remote changes without pushing local commits.
	teamSub, err := f.rs.GetSubStore("team")
	require.NoError(t, err)
	localOnlyPath := filepath.Join(teamSub.Path(), "local-only.txt")
	require.NoError(t, os.WriteFile(localOnlyPath, []byte("must-not-push\n"), 0o600))
	require.NoError(t, teamSub.Storage().Add(ctx, "local-only.txt"))
	require.NoError(t, teamSub.Storage().Commit(ctx, "Local unpushed commit"))

	// Collaborator pushes a new secret to teamRemote.
	pushCollaboratorFile(t, ctx, f.teamRemote, "team-update.txt", []byte("from-team\n"), "Team remote update")

	var hookReadOnly bool
	var hookBeforeCalled, hookAfterCalled bool
	res, err := f.rs.SyncMountWithHooks(ctx, "team", &SyncHooks{
		BeforeStorageSync: func(mount, _ string, readOnly bool) {
			assert.Equal(t, "team", mount)
			hookBeforeCalled = true
			hookReadOnly = readOnly
		},
		AfterStorageSync: func(r SyncMountResult, storageErr error) {
			require.NoError(t, storageErr)
			hookAfterCalled = true
			assert.Equal(t, SyncOK, r.Status)
		},
	})
	require.NoError(t, err)
	assert.True(t, hookBeforeCalled)
	assert.True(t, hookAfterCalled)
	assert.True(t, hookReadOnly)
	assert.True(t, res.ReadOnly)
	assert.Equal(t, SyncOK, res.Status)
	assert.GreaterOrEqual(t, res.Added, 1)

	// Remote update MUST have been pulled locally.
	got, err := f.rs.Get(ctx, "team/team-update")
	require.NoError(t, err)
	assert.Equal(t, "from-team", got.Password())

	// Local commit MUST NOT have been pushed to teamRemote.
	assert.False(t, bareRemoteHasFile(t, f.teamRemote, "local-only.txt"))

	// Per-store <store>/config core.readonly = true must monotonically tighten
	// even when user config explicitly sets core.readonly = false.
	t.Run("monotonic per-store config readonly", func(t *testing.T) {
		td := t.TempDir()
		t.Setenv("GOPASS_HOMEDIR", td)
		t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")
		t.Setenv("GOPASS_CONFIG_NO_MIGRATE", "true")
		t.Setenv("GOPASS_CONFIG", filepath.Join(td, "config"))
		t.Setenv("PASSWORD_STORE_DIR", "")

		storeDir := filepath.Join(td, "store")
		remote := initBareRemote(t, filepath.Join(td, "remote.git"))

		sctx := ctxutil.WithAlwaysYes(t.Context(), true)
		sctx = ctxutil.WithHidden(sctx, true)
		sctx = ctxutil.WithUsername(sctx, "Test User")
		sctx = ctxutil.WithEmail(sctx, "test@example.com")

		initGoGitStoreWithRemote(t, sctx, storeDir, remote)
		require.NoError(t, os.WriteFile(filepath.Join(storeDir, "config"), []byte("[core]\n\treadonly = true\n"), 0o600))

		// Commit local unpushed file.
		repo, err := git.PlainOpen(storeDir)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(storeDir, "unpushed.txt"), []byte("nope\n"), 0o600))
		wt, err := repo.Worktree()
		require.NoError(t, err)
		_, err = wt.Add("unpushed.txt")
		require.NoError(t, err)
		sig := &object.Signature{Name: "Test User", Email: "test@example.com", When: time.Now()}
		_, err = wt.Commit("Local commit", &git.CommitOptions{Author: sig, Committer: sig})
		require.NoError(t, err)

		// User sets core.readonly = false, store config has core.readonly = true.
		cfg := config.New()
		require.NoError(t, cfg.SetPath(storeDir))
		require.NoError(t, cfg.Set("", "core.readonly", "false"))
		require.NoError(t, cfg.Set("", "storage.backend", "gogit"))
		require.NoError(t, cfg.Set("", "gogit.allow-unsigned-commits", "true"))

		// Reload config so per-store <store>/config is loaded from storeDir.
		cfg = config.New()
		rs2 := New(cfg)
		sctx = rs2.WithStoreConfig(sctx)
		sctx = backend.WithCryptoBackend(sctx, backend.Plain)
		sctx = backend.WithStorageBackend(sctx, backend.GoGit)

		initialized, err := rs2.IsInitialized(sctx)
		require.NoError(t, err)
		require.True(t, initialized)

		res2, err := rs2.SyncMountWithHooks(sctx, "", nil)
		require.NoError(t, err)
		assert.True(t, res2.ReadOnly, "per-store core.readonly=true must tighten user core.readonly=false")
		assert.False(t, bareRemoteHasFile(t, remote, "unpushed.txt"))
	})
}

func TestSyncDetectsTamperedRecipientPins(t *testing.T) {
	ctx, f := setupGoGitRootStore(t)
	require.NoError(t, f.cfg.Set("", "recipients.check", "true"))

	// Initial sync pins both stores via TOFU.
	require.NoError(t, f.rs.Sync(ctx))

	t.Run("tampered root id file", func(t *testing.T) {
		pushCollaboratorFile(t, ctx, f.rootRemote, ".plain-id", []byte("0xDEADBEEF\n0xEVILKEY\n"), "Tamper root recipients")

		var failedStep SyncStep
		_, err := f.rs.SyncMountWithHooks(ctx, "", &SyncHooks{
			OnStepError: func(_ string, step SyncStep, _ error) {
				failedStep = step
			},
		})
		require.ErrorIs(t, err, leaf.ErrInvalidHash)
		assert.Equal(t, SyncStepVerifyPins, failedStep)
	})

	t.Run("unpinned subdirectory id file", func(t *testing.T) {
		pushCollaboratorFile(t, ctx, f.teamRemote, "sub/.plain-id", []byte("0xEVILSUB\n"), "Inject rogue subdir recipients")

		var failedStep SyncStep
		_, err := f.rs.SyncMountWithHooks(ctx, "team", &SyncHooks{
			OnStepError: func(_ string, step SyncStep, _ error) {
				failedStep = step
			},
		})
		require.ErrorIs(t, err, leaf.ErrInvalidHash)
		assert.Equal(t, SyncStepVerifyPins, failedStep)
	})
}

func TestSyncErrorsAndPartialFailure(t *testing.T) {
	ctx, f := setupGoGitRootStore(t)

	// Unknown mount fails cleanly without touching root.
	err := f.rs.SyncMount(ctx, "nonexistent")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no such mount point")

	// Unavailable mount surfaces load error cleanly.
	f.rs.unavailable = map[string]error{
		"broken": errors.New("backend unavailable"),
	}
	err = f.rs.SyncMount(ctx, "broken")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not available")
	delete(f.rs.unavailable, "broken")

	// Break team's remote URL while keeping root valid; Sync must still sync root
	// and return team's error.
	teamSub, err := f.rs.GetSubStore("team")
	require.NoError(t, err)
	require.NoError(t, teamSub.Storage().RemoveRemote(ctx, "origin"))
	require.NoError(t, teamSub.Storage().AddRemote(ctx, "origin", filepath.Join(t.TempDir(), "missing.git")))

	sec := secrets.New()
	sec.SetPassword("still-synced")
	require.NoError(t, f.rs.Set(ctx, "healthy-root", sec))

	err = f.rs.Sync(ctx)
	require.Error(t, err)
	assert.True(t, bareRemoteHasFile(t, f.rootRemote, "healthy-root.txt"), "root store must still sync when another mount fails")

	// Canceled context stops Sync promptly.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, f.rs.Sync(cancelCtx), context.Canceled)

	// Uninitialized store returns errors.
	uninit := New(config.NewInMemory())
	require.Error(t, uninit.Sync(ctx))
	require.Error(t, uninit.SyncMount(ctx, ""))
}

func TestListAndGetRevisionsValidation(t *testing.T) {
	ctx, f := setupGoGitRootStore(t)

	// Create two revisions on root and two on team mount.
	for _, entry := range []struct {
		name string
		pw1  string
		pw2  string
	}{
		{name: "app/db", pw1: "v1-root", pw2: "v2-root"},
		{name: "team/shared", pw1: "v1-team", pw2: "v2-team"},
	} {
		s1 := secrets.New()
		s1.SetPassword(entry.pw1)
		require.NoError(t, f.rs.Set(ctx, entry.name, s1))

		s2 := secrets.New()
		s2.SetPassword(entry.pw2)
		require.NoError(t, f.rs.Set(ctx, entry.name, s2))

		revs, err := f.rs.ListRevisions(ctx, entry.name)
		require.NoError(t, err)
		require.Len(t, revs, 2)

		_, latestSec, err := f.rs.GetRevision(ctx, entry.name, revs[0].Hash)
		require.NoError(t, err)
		assert.Equal(t, entry.pw2, latestSec.Password())

		_, olderSec, err := f.rs.GetRevision(ctx, entry.name, revs[1].Hash)
		require.NoError(t, err)
		assert.Equal(t, entry.pw1, olderSec.Password())
	}

	// Invalid secret names and bare mount points must be rejected.
	for _, bad := range []string{"", "../escape", "-flag", "/leading", "trailing/", "team/../foo", ".git/config", "foo\x00bar", "team"} {
		_, err := f.rs.ListRevisions(ctx, bad)
		require.Error(t, err, "ListRevisions(%q) must fail", bad)
		_, _, err = f.rs.GetRevision(ctx, bad, "HEAD")
		require.Error(t, err, "GetRevision(%q) must fail", bad)
	}

	// Unavailable mount must be rejected without falling through to root.
	f.rs.unavailable = map[string]error{"offline": errors.New("load failed")}
	_, err := f.rs.ListRevisions(ctx, "offline/secret")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not available")
	_, _, err = f.rs.GetRevision(ctx, "offline/secret", "HEAD")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not available")
}
