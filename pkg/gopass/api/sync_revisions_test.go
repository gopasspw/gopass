package api_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	gitcfg "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/queue"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/api"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type apiGitFixture struct {
	rootDir    string
	rootRemote string
	teamDir    string
	teamRemote string
	roDir      string
	roRemote   string
}

func initBareGitRemote(t *testing.T, dir string) string {
	t.Helper()

	_, err := git.PlainInit(dir, true)
	require.NoError(t, err)

	return dir
}

func initStoreRepoWithRemote(t *testing.T, ctx context.Context, storeDir, bareRemote string) {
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
		Name:  "API Tester",
		Email: "api@example.com",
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

func pushRemoteCommit(t *testing.T, ctx context.Context, bareRemote, relPath string, content []byte, msg string) {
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
		Name:  "Remote Collaborator",
		Email: "remote@example.com",
		When:  time.Now(),
	}
	_, err = wt.Commit(msg, &git.CommitOptions{Author: sig, Committer: sig})
	require.NoError(t, err)

	err = repo.PushContext(ctx, &git.PushOptions{RemoteName: "origin"})
	require.NoError(t, err)
}

func remoteContainsFile(t *testing.T, bareRemote, relPath string) bool {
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

func setupGoGitAPIStore(t *testing.T) (context.Context, *api.Gopass, apiGitFixture) {
	t.Helper()

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")
	t.Setenv("GOPASS_CONFIG_NO_MIGRATE", "true")
	t.Setenv("GOPASS_CONFIG", filepath.Join(td, "config"))
	t.Setenv("PASSWORD_STORE_DIR", "")

	f := apiGitFixture{
		rootDir:    filepath.Join(td, "root-store"),
		rootRemote: initBareGitRemote(t, filepath.Join(td, "root-remote.git")),
		teamDir:    filepath.Join(td, "team-store"),
		teamRemote: initBareGitRemote(t, filepath.Join(td, "team-remote.git")),
		roDir:      filepath.Join(td, "ro-store"),
		roRemote:   initBareGitRemote(t, filepath.Join(td, "ro-remote.git")),
	}

	ctx := ctxutil.WithHidden(t.Context(), true)
	ctx = ctxutil.WithUsername(ctx, "API Tester")
	ctx = ctxutil.WithEmail(ctx, "api@example.com")

	initStoreRepoWithRemote(t, ctx, f.rootDir, f.rootRemote)
	initStoreRepoWithRemote(t, ctx, f.teamDir, f.teamRemote)
	initStoreRepoWithRemote(t, ctx, f.roDir, f.roRemote)

	cfg := config.New()
	require.NoError(t, cfg.SetPath(f.rootDir))
	require.NoError(t, cfg.SetMountPath("team", f.teamDir))
	require.NoError(t, cfg.SetMountPath("ro", f.roDir))
	require.NoError(t, cfg.Set("", "storage.backend", "gogit"))
	require.NoError(t, cfg.Set("", "core.autopush", "false"))
	require.NoError(t, cfg.Set("", "gogit.allow-unsigned-commits", "true"))
	require.NoError(t, cfg.Set("", "store.ro.core.readonly", "true"))
	require.NoError(t, cfg.Set("", "recipients.check", "true"))

	gp, err := api.New(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, gp.Close(ctx))
	})

	return ctx, gp, f
}

func TestAPISyncAndSyncMount(t *testing.T) {
	ctx, gp, f := setupGoGitAPIStore(t)

	// Verify gopass.Store interface compliance (ADR A-12 backward compatibility).
	var st gopass.Store = gp

	// Write local secrets (autopush=false keeps them unpushed until Sync).
	rootSec := secrets.New()
	rootSec.SetPassword("root-pw")
	require.NoError(t, st.Set(ctx, "root-entry", rootSec))

	teamSec := secrets.New()
	teamSec.SetPassword("team-local-pw")
	require.NoError(t, st.Set(ctx, "team/local", teamSec))

	// Collaborators push changes to teamRemote and roRemote.
	pushRemoteCommit(t, ctx, f.teamRemote, "remote-item.txt", []byte("team-remote-pw\n"), "Team collaborator commit")
	pushRemoteCommit(t, ctx, f.roRemote, "ro-item.txt", []byte("ro-remote-pw\n"), "Readonly remote commit")

	// Add an unpushed local commit directly in roDir to confirm readonly sync
	// pulls remote changes without pushing local commits.
	roRepo, err := git.PlainOpen(f.roDir)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(f.roDir, "ro-local-unpushed.txt"), []byte("do-not-push\n"), 0o600))
	roWT, err := roRepo.Worktree()
	require.NoError(t, err)
	_, err = roWT.Add("ro-local-unpushed.txt")
	require.NoError(t, err)
	sig := &object.Signature{Name: "API Tester", Email: "api@example.com", When: time.Now()}
	_, err = roWT.Commit("Unpushed local commit on ro mount", &git.CommitOptions{Author: sig, Committer: sig})
	require.NoError(t, err)

	// 1. SyncMount("<root>") pushes root without syncing team yet.
	require.NoError(t, gp.SyncMount(ctx, "<root>"))
	assert.True(t, remoteContainsFile(t, f.rootRemote, "root-entry.txt"))
	assert.False(t, remoteContainsFile(t, f.teamRemote, "local.txt"))

	// 2. SyncMount("ro") pulls roRemote updates and must NOT push local commit.
	require.NoError(t, gp.SyncMount(ctx, "ro"))
	gotRO, err := gp.Get(ctx, "ro/ro-item", "latest")
	require.NoError(t, err)
	assert.Equal(t, "ro-remote-pw", gotRO.Password())
	assert.False(t, remoteContainsFile(t, f.roRemote, "ro-local-unpushed.txt"))

	// 3. Sync(ctx) syncs all mounts (including team push + pull).
	require.NoError(t, st.Sync(ctx))
	assert.True(t, remoteContainsFile(t, f.teamRemote, "local.txt"))
	gotTeam, err := gp.Get(ctx, "team/remote-item", "latest")
	require.NoError(t, err)
	assert.Equal(t, "team-remote-pw", gotTeam.Password())
	assert.False(t, remoteContainsFile(t, f.roRemote, "ro-local-unpushed.txt"))

	// 4. SyncMount on unknown mount returns an error.
	err = gp.SyncMount(ctx, "does-not-exist")
	require.Error(t, err)
	require.NotErrorIs(t, err, api.ErrNotImplemented)

	// 5. Tampered recipient file pulled from remote fails with ErrInvalidHash.
	pushRemoteCommit(t, ctx, f.teamRemote, ".plain-id", []byte("0xDEADBEEF\n0xEVILKEY\n"), "Tamper team recipients")
	err = gp.SyncMount(ctx, "team")
	require.ErrorIs(t, err, leaf.ErrInvalidHash)

	err = st.Sync(ctx)
	require.ErrorIs(t, err, leaf.ErrInvalidHash)

	// 6. Zero-value Gopass fails cleanly with ErrNotInitialized.
	var uninit api.Gopass
	require.ErrorIs(t, uninit.Sync(ctx), api.ErrNotInitialized)
	require.ErrorIs(t, uninit.SyncMount(ctx, ""), api.ErrNotInitialized)
}

func TestAPIRevisionsAndListRevisions(t *testing.T) {
	ctx, gp, _ := setupGoGitAPIStore(t)

	var st gopass.Store = gp

	// Write multiple revisions on both root and mounted store (synchronous commits).
	for _, pw := range []string{"pw-v1", "pw-v2", "pw-v3"} {
		s := secrets.New()
		s.SetPassword(pw)
		require.NoError(t, st.Set(ctx, "app/service", s))
	}

	for _, pw := range []string{"team-v1", "team-v2"} {
		s := secrets.New()
		s.SetPassword(pw)
		require.NoError(t, st.Set(ctx, "team/db", s))
	}

	// Verify queue draining: a write enqueued on an async background queue is
	// visible immediately to ListRevisions and Get(..., rev).
	qCtx := queue.WithQueue(ctx, queue.New(ctx))
	queuedSec := secrets.New()
	queuedSec.SetPassword("queued-pw")
	require.NoError(t, st.Set(qCtx, "app/queued", queuedSec))
	queuedRevs, err := gp.ListRevisions(qCtx, "app/queued")
	require.NoError(t, err)
	require.Len(t, queuedRevs, 1)
	gotQueued, err := st.Get(qCtx, "app/queued", queuedRevs[0].Hash)
	require.NoError(t, err)
	assert.Equal(t, "queued-pw", gotQueued.Password())
	require.NoError(t, queue.GetQueue(qCtx).Close(ctx))

	// Verify ListRevisions and Revisions on root secret.
	richRevs, err := gp.ListRevisions(ctx, "app/service")
	require.NoError(t, err)
	require.Len(t, richRevs, 3)

	hashes, err := st.Revisions(ctx, "app/service")
	require.NoError(t, err)
	require.Len(t, hashes, 3)

	wantRoot := []string{"pw-v3", "pw-v2", "pw-v1"}
	for i, wantPW := range wantRoot {
		assert.NotEmpty(t, richRevs[i].Hash)
		assert.Equal(t, richRevs[i].Hash, hashes[i])
		assert.Equal(t, "API Tester", richRevs[i].AuthorName)
		assert.Equal(t, "api@example.com", richRevs[i].AuthorEmail)
		assert.False(t, richRevs[i].Date.IsZero())
		assert.NotEmpty(t, richRevs[i].Subject)

		sec, err := st.Get(ctx, "app/service", hashes[i])
		require.NoError(t, err)
		assert.Equal(t, wantPW, sec.Password())
	}

	// Verify ListRevisions and Revisions on mounted secret.
	teamRevs, err := gp.ListRevisions(ctx, "team/db")
	require.NoError(t, err)
	require.Len(t, teamRevs, 2)

	teamHashes, err := st.Revisions(ctx, "team/db")
	require.NoError(t, err)
	assert.Equal(t, []string{teamRevs[0].Hash, teamRevs[1].Hash}, teamHashes)

	olderTeamSec, err := st.Get(ctx, "team/db", teamHashes[1])
	require.NoError(t, err)
	assert.Equal(t, "team-v1", olderTeamSec.Password())

	// Secret-name validation (store.ValidateSecretName) must be enforced.
	for _, bad := range []string{"", "../escape", "-flag", "/leading", "trailing/", "team/../secret", ".git/config", "foo\x00bar", "team"} {
		_, err = st.Revisions(ctx, bad)
		require.Error(t, err, "Revisions(%q) must fail", bad)
		_, err = gp.ListRevisions(ctx, bad)
		require.Error(t, err, "ListRevisions(%q) must fail", bad)
		_, err = st.Get(ctx, bad, "HEAD")
		require.Error(t, err, "Get(%q, HEAD) must fail", bad)
	}

	// Zero-value Gopass fails cleanly with ErrNotInitialized.
	var uninit api.Gopass
	_, err = uninit.Revisions(ctx, "app/service")
	require.ErrorIs(t, err, api.ErrNotInitialized)
	_, err = uninit.ListRevisions(ctx, "app/service")
	require.ErrorIs(t, err, api.ErrNotInitialized)
}

func TestAPISyncAndRevisionsConcurrentRace(t *testing.T) {
	ctx, gp, _ := setupGoGitAPIStore(t)

	// Seed a secret so concurrent readers always have revisions to inspect.
	seed := secrets.New()
	seed.SetPassword("seed-pw")
	require.NoError(t, gp.Set(ctx, "shared/entry", seed))
	require.NoError(t, gp.Sync(ctx))

	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()

			name := fmt.Sprintf("race/worker-%d", id)
			for j := range 3 {
				s := secrets.New()
				s.SetPassword(fmt.Sprintf("pw-%d-%d", id, j))
				assert.NoError(t, gp.Set(ctx, name, s))

				revs, err := gp.ListRevisions(ctx, "shared/entry")
				assert.NoError(t, err)
				if len(revs) > 0 {
					sec, gErr := gp.Get(ctx, "shared/entry", revs[0].Hash)
					assert.NoError(t, gErr)
					if sec != nil {
						assert.Equal(t, "seed-pw", sec.Password())
					}
				}

				hashes, err := gp.Revisions(ctx, name)
				assert.NoError(t, err)
				assert.NotEmpty(t, hashes)

				if j%2 == 0 {
					assert.NoError(t, gp.SyncMount(ctx, ""))
				} else {
					assert.NoError(t, gp.Sync(ctx))
				}
			}
		}(i)
	}
	wg.Wait()
}
