package api_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	gitcfg "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/queue"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/api"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIMountsCRUDAndCloneValidation(t *testing.T) {
	ctx, gp, f := setupGoGitAPIStore(t)
	td := filepath.Dir(f.rootDir)

	// 1. Mounts returns root + configured submounts with accurate metadata.
	mounts, err := gp.Mounts(ctx)
	require.NoError(t, err)
	require.Len(t, mounts, 3)

	assert.True(t, mounts[0].IsRoot)
	assert.Empty(t, mounts[0].Alias)
	assert.True(t, mounts[0].Available)
	assert.False(t, mounts[0].ReadOnly)
	assert.Equal(t, "plain", mounts[0].Crypto)
	assert.Equal(t, "gogit", mounts[0].Storage)

	// Ensure JSON marshaling works cleanly for GUI/mobile consumers.
	rawJSON, err := json.Marshal(mounts)
	require.NoError(t, err)
	assert.Contains(t, string(rawJSON), `"is_root":true`)
	assert.Contains(t, string(rawJSON), `"read_only":true`)

	// 2. AddMount rejects invalid aliases.
	extraDir := filepath.Join(td, "extra-store")
	require.NoError(t, os.MkdirAll(extraDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(extraDir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))
	// Add a per-store config tightening core.readonly=true to verify dynamic LoadMount.
	require.NoError(t, os.WriteFile(filepath.Join(extraDir, "config"), []byte("[core]\n\treadonly = true\n"), 0o600))

	for _, badAlias := range []string{"", "<root>", "<ROOT>", "../escape", "/leading", "trailing/", "-flag", "a\\b", "bad space", "a;b"} {
		require.Error(t, gp.AddMount(ctx, badAlias, extraDir), "AddMount(%q) must fail", badAlias)
		require.Error(t, gp.RemoveMount(ctx, badAlias), "RemoveMount(%q) must fail", badAlias)
		require.Error(t, gp.CloneMount(ctx, badAlias, f.teamRemote, filepath.Join(td, "bad-clone")), "CloneMount(%q) must fail", badAlias)
	}

	// 3. AddMount rejects empty path, file path, duplicate path, and symlink path.
	require.Error(t, gp.AddMount(ctx, "empty-path", ""))
	require.Error(t, gp.AddMount(ctx, "ctrl-path", filepath.Join(td, "bad\x00path")))
	filePath := filepath.Join(td, "not-a-dir")
	require.NoError(t, os.WriteFile(filePath, []byte("x"), 0o600))
	require.Error(t, gp.AddMount(ctx, "file-mount", filePath))
	require.Error(t, gp.AddMount(ctx, "dup-root", f.rootDir))
	require.Error(t, gp.AddMount(ctx, "dup-team", f.teamDir))

	if runtime.GOOS != "windows" {
		symDir := filepath.Join(td, "extra-symlink")
		require.NoError(t, os.Symlink(extraDir, symDir))
		err = gp.AddMount(ctx, "sym-mount", symDir)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "symlink")
	}

	// 4. Valid AddMount succeeds and immediately honors <mount>/config core.readonly=true.
	require.NoError(t, gp.AddMount(ctx, "extra", extraDir))

	pol, err := gp.EffectivePolicy(ctx, "extra")
	require.NoError(t, err)
	assert.True(t, pol.ReadOnly, "dynamically added mount must load <mount>/config immediately")

	sec := secrets.New()
	sec.SetPassword("blocked")
	err = gp.Set(ctx, "extra/item", sec)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "core.readonly")

	// 5. RemoveMount removes existing mount and rejects unknown mount.
	require.NoError(t, gp.RemoveMount(ctx, "extra"))
	require.Error(t, gp.RemoveMount(ctx, "extra"))

	// 6. CloneMount rejects leading-dash repo URLs, already-mounted aliases, symlinks, and non-empty dirs.
	require.Error(t, gp.CloneMount(ctx, "dash-repo", "--upload-pack=evil", filepath.Join(td, "dash-clone")))
	require.Error(t, gp.CloneMount(ctx, "team", f.teamRemote, filepath.Join(td, "already-mounted")))
	require.Error(t, gp.CloneMount(ctx, "nonempty", f.teamRemote, extraDir))

	if runtime.GOOS != "windows" {
		cloneSym := filepath.Join(td, "clone-symlink")
		require.NoError(t, os.Symlink(filepath.Join(td, "nonexistent-target"), cloneSym))
		err = gp.CloneMount(ctx, "clone-sym", f.teamRemote, cloneSym)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "symlink")
	}

	// 7. CloneMount of a valid bare remote succeeds and exposes its secrets.
	cloneRemote := initBareGitRemote(t, filepath.Join(td, "clone-remote.git"))
	seedCloneDir := filepath.Join(td, "seed-clone")
	initStoreRepoWithRemote(t, ctx, seedCloneDir, cloneRemote)
	pushRemoteCommit(t, ctx, cloneRemote, "cloned-item.txt", []byte("cloned-pw\n"), "Add cloned item")

	cloneDest := filepath.Join(td, "cloned-mount")
	require.NoError(t, gp.CloneMount(ctx, "cloned", cloneRemote, cloneDest))

	got, err := gp.Get(ctx, "cloned/cloned-item", "latest")
	require.NoError(t, err)
	assert.Equal(t, "cloned-pw", got.Password())

	// 8. CloneMount of an uninitialized Git repo (no .plain-id) fails and cleans up destination.
	uninitRemote := initBareGitRemote(t, filepath.Join(td, "uninit-remote.git"))
	{
		tmpRepoDir := filepath.Join(td, "uninit-work")
		repo, rErr := git.PlainInit(tmpRepoDir, false)
		require.NoError(t, rErr)
		require.NoError(t, os.WriteFile(filepath.Join(tmpRepoDir, "README.md"), []byte("not a store\n"), 0o600))
		wt, wErr := repo.Worktree()
		require.NoError(t, wErr)
		_, wErr = wt.Add("README.md")
		require.NoError(t, wErr)
		sig := &object.Signature{Name: "Test", Email: "test@example.com", When: time.Now()}
		_, wErr = wt.Commit("init", &git.CommitOptions{Author: sig, Committer: sig})
		require.NoError(t, wErr)
		_, wErr = repo.CreateRemote(&gitcfg.RemoteConfig{Name: "origin", URLs: []string{uninitRemote}})
		require.NoError(t, wErr)
		require.NoError(t, repo.PushContext(ctx, &git.PushOptions{RemoteName: "origin"}))
	}
	failedDest := filepath.Join(td, "failed-clone")
	err = gp.CloneMount(ctx, "uninit-mount", uninitRemote, failedDest)
	require.Error(t, err)
	_, statErr := os.Lstat(failedDest)
	assert.True(t, os.IsNotExist(statErr), "failed CloneMount must clean up partial directory")

	// 9. CloneMount error redacts URL credentials.
	err = gp.CloneMount(ctx, "redacted", "https://alice:SUPERSECRETTOKEN@127.0.0.1:1/repo.git", filepath.Join(td, "redacted-dest"))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "SUPERSECRETTOKEN")
}

func TestAPIUnavailableMountNeverFallsThroughToRoot(t *testing.T) {
	td := setupIsolatedEnv(t)
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")

	rootDir := filepath.Join(td, "root-store")
	goneDir := filepath.Join(td, "gone-store")
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))
	require.NoError(t, os.MkdirAll(goneDir, 0o700)) // Missing .plain-id -> unavailable mount.

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.SetMountPath("gone", goneDir))

	ctx := ctxutil.WithHidden(t.Context(), true)
	gp, err := api.New(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, gp.Close(ctx)) })

	mounts, err := gp.Mounts(ctx)
	require.NoError(t, err)
	require.Len(t, mounts, 2)
	assert.Equal(t, "gone", mounts[1].Alias)
	assert.False(t, mounts[1].Available)
	assert.NotEmpty(t, mounts[1].Error)

	// Operations under the unavailable mount must NEVER fall through to root.
	sec := secrets.New()
	sec.SetPassword("nope")
	require.Error(t, gp.Set(ctx, "gone/secret", sec))
	require.Error(t, gp.Copy(ctx, "root-item", "gone/secret"))
	require.Error(t, gp.Link(ctx, "root-item", "gone/link"))
	_, err = gp.RawGet(ctx, "gone/secret", "latest")
	require.Error(t, err)
	assert.NoDirExists(t, filepath.Join(rootDir, "gone"))

	// RemoveMount can clean up an unavailable mount.
	require.NoError(t, gp.RemoveMount(ctx, "gone"))
	mounts, err = gp.Mounts(ctx)
	require.NoError(t, err)
	require.Len(t, mounts, 1)
}

func TestAPITreeSearchCopyLinkRawGet(t *testing.T) {
	ctx, gp, f := setupGoGitAPIStore(t)

	// Seed secrets including a raw non-normalized secret, a gopass:// reference, and a sub-scope.
	rawPayload := []byte("my-raw-pw  \n# preserve raw formatting\nkey: value\n\n")
	require.NoError(t, gp.Set(ctx, "web/github", rawByter(rawPayload)))

	refPayload := []byte("gopass://web/github\n")
	require.NoError(t, gp.Set(ctx, "web/github-ref", rawByter(refPayload)))

	teamSec := secrets.New()
	teamSec.SetPassword("team-db-pw")
	require.NoError(t, gp.Set(ctx, "team/prod/database", teamSec))

	// Update web/github to a second revision so we can test RawGet with explicit revision.
	rawV2 := []byte("my-raw-pw-v2\nsecond-line: raw\n")
	require.NoError(t, gp.Set(ctx, "web/github", rawByter(rawV2)))

	// 1. RawGet returns exact bytes without parsing or following gopass:// references.
	gotLatest, err := gp.RawGet(ctx, "web/github", "latest")
	require.NoError(t, err)
	assert.Equal(t, rawV2, gotLatest)

	gotRef, err := gp.RawGet(ctxutil.WithFollowRef(ctx, true), "web/github-ref", "")
	require.NoError(t, err)
	assert.Equal(t, refPayload, gotRef, "RawGet must never follow gopass:// references")

	revs, err := gp.Revisions(ctx, "web/github")
	require.NoError(t, err)
	require.Len(t, revs, 2)

	gotV1, err := gp.RawGet(ctx, "web/github", revs[1])
	require.NoError(t, err)
	assert.Equal(t, rawPayload, gotV1)

	// RawGet with async queue drains before fetching explicit revision.
	qCtx := queue.WithQueue(ctx, queue.New(ctx))
	queuedRaw := []byte("queued-raw-bytes\r\n")
	require.NoError(t, gp.Set(qCtx, "web/queued-raw", rawByter(queuedRaw)))
	qRevs, err := gp.Revisions(qCtx, "web/queued-raw")
	require.NoError(t, err)
	require.Len(t, qRevs, 1)
	gotQueuedRaw, err := gp.RawGet(qCtx, "web/queued-raw", qRevs[0])
	require.NoError(t, err)
	assert.Equal(t, queuedRaw, gotQueuedRaw)
	require.NoError(t, queue.GetQueue(qCtx).Close(ctx))

	// RawGet validates secret names.
	for _, bad := range []string{"", "../escape", "-flag", "team", ".git/config"} {
		_, err = gp.RawGet(ctx, bad, "latest")
		require.Error(t, err, "RawGet(%q) must fail", bad)
	}

	// 2. Copy within same mount preserves raw bytes, rejects invalid names and readonly dest.
	require.NoError(t, gp.Copy(ctx, "web/github", "web/github-copy"))
	copiedRaw, err := gp.RawGet(ctx, "web/github-copy", "latest")
	require.NoError(t, err)
	assert.Equal(t, rawV2, copiedRaw)

	err = gp.Copy(ctx, "web/github", "ro/github-copy")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "core.readonly")

	require.Error(t, gp.Copy(ctx, "../escape", "web/dest"))
	require.Error(t, gp.Copy(ctx, "web/github", "../escape"))

	// Cross-mount copy with broader recipients fails closed unless forced.
	require.NoError(t, os.WriteFile(filepath.Join(f.teamDir, ".plain-id"), []byte("0xDEADBEEF\n0xEXTRA\n"), 0o600))
	// Disable recipients.check on team so the test specifically exercises cross-mount broader-recipient confirmation.
	cfg := config.New()
	require.NoError(t, cfg.Set("", "recipients.check", "false"))
	gpNoCheck, err := api.New(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, gpNoCheck.Close(ctx)) })

	err = gpNoCheck.Copy(ctx, "web/github", "team/broader-copy")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "broadens recipients")

	require.NoError(t, gpNoCheck.Copy(ctxutil.WithForce(ctx, true), "web/github", "team/broader-copy"))
	assert.True(t, gpNoCheck.Exists(ctx, "team/broader-copy"))

	// 3. Link within same scope succeeds; cross-mount, cross-scope, readonly, and invalid names fail.
	if runtime.GOOS != "windows" {
		require.NoError(t, gp.Link(ctx, "web/github", "web/github-link"))
		assert.True(t, gp.Exists(ctx, "web/github-link"))

		require.Error(t, gp.Link(ctx, "web/github", "team/cross-link"))
		require.Error(t, gp.Link(ctx, "web/github", "ro/ro-link"))
		require.Error(t, gp.Link(ctx, "../escape", "web/bad-link"))
		require.Error(t, gp.Link(ctx, "web/github", "../escape"))

		// Subdirectory recipient scope isolation: Link across different .plain-id scopes must fail.
		subScopeDir := filepath.Join(f.rootDir, "restricted")
		require.NoError(t, os.MkdirAll(subScopeDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(subScopeDir, ".plain-id"), []byte("0xOTHER\n"), 0o600))
		err = gp.Link(ctx, "web/github", "restricted/leak-link")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "recipient scopes")
	}

	// 4. ListTree returns hierarchical structure including mounts and links.
	treeNode, err := gp.ListTree(ctx)
	require.NoError(t, err)
	require.NotNil(t, treeNode)
	assert.Equal(t, "gopass", treeNode.Name)
	assert.NotEmpty(t, treeNode.Children)

	treeJSON, err := json.Marshal(treeNode)
	require.NoError(t, err)
	assert.Contains(t, string(treeJSON), `"is_mount":true`)
	assert.Contains(t, string(treeJSON), `"path":"team/prod/database"`)
	if runtime.GOOS != "windows" {
		assert.Contains(t, string(treeJSON), `"is_link":true`)
	}

	// 5. Search ranks exact/basename/substring/multi-token and falls back to fuzzy search.
	allRes, err := gp.Search(ctx, "")
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(allRes), 3)

	exactRes, err := gp.Search(ctx, "web/github")
	require.NoError(t, err)
	require.NotEmpty(t, exactRes)
	assert.Equal(t, "web/github", exactRes[0].Name)
	assert.Equal(t, 1000, exactRes[0].Score)
	assert.Empty(t, exactRes[0].Mount)

	tokenRes, err := gp.Search(ctx, "prod database")
	require.NoError(t, err)
	require.Len(t, tokenRes, 1)
	assert.Equal(t, "team/prod/database", tokenRes[0].Name)
	assert.Equal(t, "team", tokenRes[0].Mount)

	fuzzyRes, err := gp.Search(ctx, "databse")
	require.NoError(t, err)
	require.NotEmpty(t, fuzzyRes)
	assert.Equal(t, "team/prod/database", fuzzyRes[0].Name)
}

func TestAPIConflictsListAndResolve(t *testing.T) {
	ctx, gp, f := setupGoGitAPIStore(t)

	// Create a real gogit merge conflict on "shared/api" and "shared/db" and "shared/both".
	for _, name := range []string{"shared/api", "shared/db", "shared/both"} {
		require.NoError(t, gp.Set(ctx, name, rawByter([]byte("base-"+name+"\n"))))
	}
	require.NoError(t, gp.SyncMount(ctx, ""))

	// Diverge local and remote on all three entries.
	localAPI := []byte("local-api-pw\n# local comment\n")
	remoteAPI := []byte("remote-api-pw\n# remote comment\n")
	localDB := []byte("local-db-pw\n")
	remoteDB := []byte("remote-db-pw\n")
	localBoth := []byte("local-both-pw\n")
	remoteBoth := []byte("remote-both-pw\n")

	require.NoError(t, gp.Set(ctx, "shared/api", rawByter(localAPI)))
	require.NoError(t, gp.Set(ctx, "shared/db", rawByter(localDB)))
	require.NoError(t, gp.Set(ctx, "shared/both", rawByter(localBoth)))

	pushRemoteCommit(t, ctx, f.rootRemote, "shared/api.txt", remoteAPI, "Remote api change")
	pushRemoteCommit(t, ctx, f.rootRemote, "shared/db.txt", remoteDB, "Remote db change")
	pushRemoteCommit(t, ctx, f.rootRemote, "shared/both.txt", remoteBoth, "Remote both change")

	// Sync triggers gogit merge which materializes *.conflict-<shortsha>.txt files.
	require.NoError(t, gp.SyncMount(ctx, ""))

	conflicts, err := gp.ListConflicts(ctx)
	require.NoError(t, err)
	require.Len(t, conflicts, 3)

	byName := make(map[string]api.Conflict, len(conflicts))
	for _, c := range conflicts {
		byName[c.Name] = c
		assert.NotEmpty(t, c.ShortSHA)
		assert.Contains(t, c.ConflictPath, ".conflict-"+c.ShortSHA)
	}
	require.Contains(t, byName, "shared/api")
	require.Contains(t, byName, "shared/db")
	require.Contains(t, byName, "shared/both")

	// Security & validation checks on ResolveConflict:
	// - Mismatched name vs conflictPath rejected.
	require.Error(t, gp.ResolveConflict(ctx, "shared/db", byName["shared/api"].ConflictPath, api.ConflictKeepLocal))
	// - Non-conflict path rejected.
	require.Error(t, gp.ResolveConflict(ctx, "shared/api", "shared/api", api.ConflictKeepLocal))
	// - Unknown choice rejected.
	require.Error(t, gp.ResolveConflict(ctx, "shared/api", byName["shared/api"].ConflictPath, api.ConflictChoice("drop")))
	// - Invalid secret names rejected.
	require.Error(t, gp.ResolveConflict(ctx, "../escape", byName["shared/api"].ConflictPath, api.ConflictKeepLocal))
	require.Error(t, gp.ResolveConflict(ctx, "shared/api", "../escape.conflict-1234567", api.ConflictKeepLocal))

	// - Readonly mount blocks ResolveConflict without deleting the conflict file.
	roConflictFile := filepath.Join(f.roDir, "ro-entry.conflict-abcdef0.txt")
	require.NoError(t, os.WriteFile(filepath.Join(f.roDir, "ro-entry.txt"), []byte("ro-local\n"), 0o600))
	require.NoError(t, os.WriteFile(roConflictFile, []byte("ro-remote\n"), 0o600))
	err = gp.ResolveConflict(ctx, "ro/ro-entry", "ro/ro-entry.conflict-abcdef0", api.ConflictKeepRemote)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "core.readonly")
	assert.FileExists(t, roConflictFile)

	// 1. ConflictKeepLocal keeps local raw bytes and removes conflict file.
	require.NoError(t, gp.ResolveConflict(ctx, "shared/api", byName["shared/api"].ConflictPath, api.ConflictKeepLocal))
	gotAPI, err := gp.RawGet(ctx, "shared/api", "latest")
	require.NoError(t, err)
	assert.Equal(t, localAPI, gotAPI)
	assert.False(t, gp.Exists(ctx, byName["shared/api"].ConflictPath))

	// 2. ConflictKeepRemote replaces local with raw conflict bytes and removes conflict file.
	require.NoError(t, gp.ResolveConflict(ctx, "shared/db", byName["shared/db"].ConflictPath, api.ConflictKeepRemote))
	gotDB, err := gp.RawGet(ctx, "shared/db", "latest")
	require.NoError(t, err)
	assert.Equal(t, remoteDB, gotDB)
	assert.False(t, gp.Exists(ctx, byName["shared/db"].ConflictPath))

	// 3. ConflictKeepBoth keeps local, writes remote to <name>-remote-<shortsha>, and removes conflict file.
	bothConflict := byName["shared/both"]
	require.NoError(t, gp.ResolveConflict(ctx, "shared/both", bothConflict.ConflictPath, api.ConflictKeepBoth))
	gotBothLocal, err := gp.RawGet(ctx, "shared/both", "latest")
	require.NoError(t, err)
	assert.Equal(t, localBoth, gotBothLocal)

	keepName := "shared/both-remote-" + bothConflict.ShortSHA
	gotBothRemote, err := gp.RawGet(ctx, keepName, "latest")
	require.NoError(t, err)
	assert.Equal(t, remoteBoth, gotBothRemote)
	assert.False(t, gp.Exists(ctx, bothConflict.ConflictPath))

	// Only the untouched ro conflict remains.
	remaining, err := gp.ListConflicts(ctx)
	require.NoError(t, err)
	require.Len(t, remaining, 1)
	assert.Equal(t, "ro/ro-entry", remaining[0].Name)
}

func TestAPIEffectivePolicyMonotonic(t *testing.T) {
	td := setupIsolatedEnv(t)
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")

	rootDir := filepath.Join(td, "root-store")
	tightDir := filepath.Join(td, "tight-store")
	weakenDir := filepath.Join(td, "weaken-store")

	for _, dir := range []string{rootDir, tightDir, weakenDir} {
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))
	}

	// tight-store: per-store <store>/config tightens protective keys AND tries to alter user-only keys.
	tightCfg := `[core]
	readonly = true
	cliptimeout = 9999
	autopush = false
	autosync = false
	exportkeys = false
[show]
	safecontent = true
	hidden-keys = store_pin
[recipients]
	check = true
[generate]
	strict = true
	symbols = true
	length = 40
[pwgen]
	xkcd-len = 7
`
	require.NoError(t, os.WriteFile(filepath.Join(tightDir, "config"), []byte(tightCfg), 0o600))

	// weaken-store: per-store <store>/config attempts to WEAKEN every protective setting.
	weakenCfg := `[core]
	readonly = false
	cliptimeout = 1
	autopush = false
	autosync = false
	exportkeys = false
[show]
	safecontent = false
	hidden-keys =
[recipients]
	check = false
[generate]
	strict = false
	symbols = false
	length = 6
[pwgen]
	xkcd-len = 1
`
	require.NoError(t, os.WriteFile(filepath.Join(weakenDir, "config"), []byte(weakenCfg), 0o600))

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.SetMountPath("tight", tightDir))
	require.NoError(t, cfg.SetMountPath("weaken", weakenDir))

	// User-level settings:
	require.NoError(t, cfg.Set("", "core.cliptimeout", "30"))
	require.NoError(t, cfg.Set("", "core.autopush", "true"))
	require.NoError(t, cfg.Set("", "core.autosync", "true"))
	require.NoError(t, cfg.Set("", "core.exportkeys", "true"))
	require.NoError(t, cfg.Set("", "show.hidden-keys", "user_token"))
	require.NoError(t, cfg.Set("", "store.tight.show.hidden-keys", "mount_secret"))
	require.NoError(t, cfg.Set("", "store.tight.core.autopush", "false"))

	// User protects weaken mount via global user settings.
	require.NoError(t, cfg.Set("", "show.safecontent", "true"))
	require.NoError(t, cfg.Set("", "recipients.check", "true"))
	require.NoError(t, cfg.Set("", "generate.strict", "true"))
	require.NoError(t, cfg.Set("", "generate.symbols", "true"))
	require.NoError(t, cfg.Set("", "generate.length", "28"))
	require.NoError(t, cfg.Set("", "pwgen.xkcd-len", "5"))
	require.NoError(t, cfg.Set("", "store.weaken.core.readonly", "true"))

	ctx := ctxutil.WithHidden(t.Context(), true)
	gp, err := api.New(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, gp.Close(ctx)) })

	// 1. Root store ("", "<root>" are equivalent).
	pRoot, err := gp.EffectivePolicy(ctx, "")
	require.NoError(t, err)
	pRootAlias, err := gp.EffectivePolicy(ctx, "<root>")
	require.NoError(t, err)
	assert.Equal(t, pRoot, pRootAlias)
	assert.False(t, pRoot.ReadOnly)
	assert.True(t, pRoot.SafeContent)
	assert.True(t, pRoot.RecipientsCheck)
	assert.Equal(t, 28, pRoot.GenerateLength)
	assert.Equal(t, 5, pRoot.XKCDLength)
	assert.Equal(t, []string{"user_token"}, pRoot.HiddenKeys)
	assert.Equal(t, 30, pRoot.ClipTimeout)
	assert.True(t, pRoot.AutoPush)
	assert.True(t, pRoot.AutoSync)
	assert.True(t, pRoot.ExportKeys)

	// 2. tight mount: per-store config tightened lengths/readonly and appended hidden-keys,
	// while user-only settings ignored <store>/config (and respected user's store.tight.core.autopush=false).
	pTight, err := gp.EffectivePolicy(ctx, "tight")
	require.NoError(t, err)
	assert.Equal(t, "tight", pTight.Mount)
	assert.True(t, pTight.ReadOnly)
	assert.True(t, pTight.SafeContent)
	assert.True(t, pTight.RecipientsCheck)
	assert.True(t, pTight.GenerateStrict)
	assert.True(t, pTight.GenerateSymbols)
	assert.Equal(t, 40, pTight.GenerateLength)
	assert.Equal(t, 7, pTight.XKCDLength)
	assert.Equal(t, []string{"mount_secret", "store_pin", "user_token"}, pTight.HiddenKeys)
	assert.Equal(t, 30, pTight.ClipTimeout)
	assert.False(t, pTight.AutoPush) // User per-mount override in global config
	assert.True(t, pTight.AutoSync)  // Store config's false ignored
	assert.True(t, pTight.ExportKeys)

	// 3. weaken mount: per-store config CANNOT weaken any user protection!
	pWeaken, err := gp.EffectivePolicy(ctx, "weaken")
	require.NoError(t, err)
	assert.True(t, pWeaken.ReadOnly)
	assert.True(t, pWeaken.SafeContent)
	assert.True(t, pWeaken.RecipientsCheck)
	assert.True(t, pWeaken.GenerateStrict)
	assert.True(t, pWeaken.GenerateSymbols)
	assert.Equal(t, 28, pWeaken.GenerateLength)
	assert.Equal(t, 5, pWeaken.XKCDLength)
	assert.Equal(t, []string{"user_token"}, pWeaken.HiddenKeys)
	assert.Equal(t, 30, pWeaken.ClipTimeout)
	assert.True(t, pWeaken.AutoPush)
	assert.True(t, pWeaken.AutoSync)
	assert.True(t, pWeaken.ExportKeys)

	// 4. Unknown and invalid mounts fail cleanly.
	_, err = gp.EffectivePolicy(ctx, "does-not-exist")
	require.Error(t, err)
	_, err = gp.EffectivePolicy(ctx, "../bad")
	require.Error(t, err)
}

func TestAPIPart1ConcurrentRace(t *testing.T) {
	ctx, gp, _ := setupGoGitAPIStore(t)

	seed := secrets.New()
	seed.SetPassword("seed-secret")
	require.NoError(t, gp.Set(ctx, "concurrent/seed", seed))

	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()

			name := fmt.Sprintf("concurrent/worker-%d", id)
			copyName := fmt.Sprintf("concurrent/copy-%d", id)

			for j := range 4 {
				raw := fmt.Appendf(nil, "pw-%d-%d\n", id, j)
				assert.NoError(t, gp.Set(ctx, name, rawByter(raw)))

				got, err := gp.RawGet(ctx, name, "latest")
				assert.NoError(t, err)
				assert.Equal(t, raw, got)

				assert.NoError(t, gp.Copy(ctx, name, copyName))

				_, err = gp.Mounts(ctx)
				assert.NoError(t, err)

				_, err = gp.ListTree(ctx)
				assert.NoError(t, err)

				res, err := gp.Search(ctx, "worker")
				assert.NoError(t, err)
				assert.NotEmpty(t, res)

				_, err = gp.ListConflicts(ctx)
				assert.NoError(t, err)

				pol, err := gp.EffectivePolicy(ctx, "")
				assert.NoError(t, err)
				assert.True(t, pol.RecipientsCheck)
			}
		}(i)
	}
	wg.Wait()

	// Zero-value Gopass fails cleanly across all new methods.
	var uninit api.Gopass
	_, err := uninit.Mounts(ctx)
	require.ErrorIs(t, err, api.ErrNotInitialized)
	require.ErrorIs(t, uninit.AddMount(ctx, "a", "/tmp"), api.ErrNotInitialized)
	require.ErrorIs(t, uninit.RemoveMount(ctx, "a"), api.ErrNotInitialized)
	require.ErrorIs(t, uninit.CloneMount(ctx, "a", "https://example.com/r.git", "/tmp"), api.ErrNotInitialized)
	_, err = uninit.ListTree(ctx)
	require.ErrorIs(t, err, api.ErrNotInitialized)
	_, err = uninit.Search(ctx, "foo")
	require.ErrorIs(t, err, api.ErrNotInitialized)
	require.ErrorIs(t, uninit.Copy(ctx, "a", "b"), api.ErrNotInitialized)
	require.ErrorIs(t, uninit.Link(ctx, "a", "b"), api.ErrNotInitialized)
	_, err = uninit.RawGet(ctx, "a", "latest")
	require.ErrorIs(t, err, api.ErrNotInitialized)
	_, err = uninit.ListConflicts(ctx)
	require.ErrorIs(t, err, api.ErrNotInitialized)
	require.ErrorIs(t, uninit.ResolveConflict(ctx, "a", "a.conflict-1234567", api.ConflictKeepLocal), api.ErrNotInitialized)
	_, err = uninit.EffectivePolicy(ctx, "")
	require.ErrorIs(t, err, api.ErrNotInitialized)
}

type rawByter []byte

func (r rawByter) Bytes() []byte { return r }
