package gogit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// commitRawTreeEntry creates a commit directly in repo's object store containing
// a single raw tree entry (including symlinks or submodules) on top of HEAD.
func commitRawTreeEntry(t *testing.T, repo *git.Repository, entry object.TreeEntry, blobData []byte) plumbing.Hash {
	t.Helper()

	if blobData != nil {
		obj := repo.Storer.NewEncodedObject()
		obj.SetType(plumbing.BlobObject)
		w, err := obj.Writer()
		require.NoError(t, err)
		_, err = w.Write(blobData)
		require.NoError(t, err)
		require.NoError(t, w.Close())
		h, err := repo.Storer.SetEncodedObject(obj)
		require.NoError(t, err)
		entry.Hash = h
	}

	var entries []object.TreeEntry
	var parents []plumbing.Hash
	if head, err := repo.Head(); err == nil {
		parents = append(parents, head.Hash())
		c, err := repo.CommitObject(head.Hash())
		require.NoError(t, err)
		tree, err := c.Tree()
		require.NoError(t, err)
		for _, e := range tree.Entries {
			if e.Name != entry.Name {
				entries = append(entries, e)
			}
		}
	}
	entries = append(entries, entry)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })

	tree := &object.Tree{Entries: entries}
	treeObj := repo.Storer.NewEncodedObject()
	require.NoError(t, tree.Encode(treeObj))
	treeHash, err := repo.Storer.SetEncodedObject(treeObj)
	require.NoError(t, err)

	sig := object.Signature{Name: "Attacker", Email: "a@example.com", When: time.Now()}
	commit := &object.Commit{
		Author:       sig,
		Committer:    sig,
		Message:      "crafted entry " + entry.Name,
		TreeHash:     treeHash,
		ParentHashes: parents,
	}
	cObj := repo.Storer.NewEncodedObject()
	require.NoError(t, commit.Encode(cObj))
	commitHash, err := repo.Storer.SetEncodedObject(cObj)
	require.NoError(t, err)

	headRef, err := repo.Reference(plumbing.HEAD, false)
	require.NoError(t, err)
	branchRef := headRef.Target()
	if branchRef == "" {
		branchRef = plumbing.NewBranchReferenceName("master")
	}
	require.NoError(t, repo.Storer.SetReference(plumbing.NewHashReference(branchRef, commitHash)))

	return commitHash
}

func TestGoGitCloneGitattributesSymlinkDoesNotOverwriteCanary(t *testing.T) {
	ctx := testContext()

	base := t.TempDir()
	canary := filepath.Join(base, "canary.txt")
	require.NoError(t, os.WriteFile(canary, []byte("precious-canary"), 0o600))

	remoteDir := filepath.Join(base, "remote")
	remote, err := Init(ctx, remoteDir, "R", "r@e.org")
	require.NoError(t, err)

	// Commit a malicious .gitattributes symlink pointing at the outside canary.
	commitRawTreeEntry(t, remote.repo, object.TreeEntry{
		Name: ".gitattributes",
		Mode: filemode.Symlink,
	}, []byte(canary))

	cloneDir := filepath.Join(base, "clone")
	_, err = Clone(ctx, remoteDir, cloneDir, "L", "l@e.org")
	require.Error(t, err, "Clone must reject a remote tree with an escaping .gitattributes symlink")

	got, err := os.ReadFile(canary)
	require.NoError(t, err)
	assert.Equal(t, "precious-canary", string(got), "canary outside store must remain untouched")
}

func TestGoGitCloneAndFastForwardPullRejectUnsafeSymlinksAndSubmodules(t *testing.T) {
	ctx := testContext()

	cases := []struct {
		name  string
		entry object.TreeEntry
		blob  []byte
	}{
		{
			name:  "escaping symlink",
			entry: object.TreeEntry{Name: "esc", Mode: filemode.Symlink},
			blob:  []byte("../../outside"),
		},
		{
			name:  "vcs symlink",
			entry: object.TreeEntry{Name: "evil", Mode: filemode.Symlink},
			blob:  []byte(".git/config"),
		},
		{
			name:  "self loop symlink",
			entry: object.TreeEntry{Name: "loop", Mode: filemode.Symlink},
			blob:  []byte("."),
		},
		{
			name:  "submodule entry",
			entry: object.TreeEntry{Name: "submod", Mode: filemode.Submodule, Hash: plumbing.NewHash("1111111111111111111111111111111111111111")},
			blob:  nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			remoteDir := t.TempDir()
			remote, err := Init(ctx, remoteDir, "R", "r@e.org")
			require.NoError(t, err)
			require.NoError(t, remote.Set(ctx, "ok.gpg", []byte("ok")))
			require.NoError(t, remote.Add(ctx, "ok.gpg"))
			require.NoError(t, remote.Commit(ctx, "base"))

			// Prepare a clean local clone BEFORE the malicious commit so we can test fast-forward Pull.
			localDir := t.TempDir()
			local, err := Clone(ctx, remoteDir, localDir, "L", "l@e.org")
			require.NoError(t, err)

			// Inject the malicious tree entry on remote.
			commitRawTreeEntry(t, remote.repo, tc.entry, tc.blob)

			// 1. Fast-forward Pull must reject it.
			require.Error(t, local.Pull(ctx, "origin", "master"), "fast-forward Pull must reject %s", tc.name)
			_, statErr := os.Lstat(filepath.Join(localDir, tc.entry.Name))
			assert.True(t, os.IsNotExist(statErr), "fast-forward Pull must not materialize %s", tc.name)

			// 2. Fresh Clone must also reject it before checkout.
			freshDir := t.TempDir()
			_, err = Clone(ctx, remoteDir, freshDir, "L", "l@e.org")
			require.Error(t, err, "Clone must reject %s", tc.name)
			_, statErr = os.Lstat(filepath.Join(freshDir, tc.entry.Name))
			assert.True(t, os.IsNotExist(statErr), "Clone must not materialize %s", tc.name)
		})
	}
}

func TestGoGitMergeFileModeRespects0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits not applicable on Windows")
	}

	ctx := testContext()

	remoteDir := t.TempDir()
	remote, err := Init(ctx, remoteDir, "R", "r@e.org")
	require.NoError(t, err)
	require.NoError(t, remote.Set(ctx, "base.gpg", []byte("base")))
	require.NoError(t, remote.Add(ctx, "base.gpg"))
	require.NoError(t, remote.Commit(ctx, "base"))

	localDir := t.TempDir()
	local, err := Clone(ctx, remoteDir, localDir, "L", "l@e.org")
	require.NoError(t, err)

	// Diverge local and remote to trigger mergeRemote + applyFileMode.
	require.NoError(t, local.Set(ctx, "local.gpg", []byte("l")))
	require.NoError(t, local.Add(ctx, "local.gpg"))
	require.NoError(t, local.Commit(ctx, "local"))

	require.NoError(t, remote.Set(ctx, "remote.gpg", []byte("r")))
	require.NoError(t, remote.Add(ctx, "remote.gpg"))
	require.NoError(t, remote.Commit(ctx, "remote"))

	require.NoError(t, local.Pull(ctx, "origin", "master"))

	fi, err := os.Stat(filepath.Join(localDir, "remote.gpg"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "merged file must be 0o600, not world-readable")
}

func TestGoGitIsRecipientPathAndUniqueConflictName(t *testing.T) {
	for _, sensitive := range []string{
		".gpg-id", "sub/.gpg-id", ".age-recipients", ".age-ids",
		".plain-id", ".gopass-mapping", "config", "config.worktree",
		".gitattributes", ".public-keys/0xDEADBEEF", ".gpg-keys/0xDEADBEEF",
	} {
		assert.True(t, isRecipientPath(sensitive), "expected %q to be protected as recipient/metadata path", sensitive)
	}
	assert.False(t, isRecipientPath("secrets/foo.gpg"))

	ctx := testContext()
	dir := t.TempDir()
	g, err := Init(ctx, dir, "T", "t@e.org")
	require.NoError(t, err)

	h := plumbing.NewHash("1234567890abcdef1234567890abcdef12345678")
	// Pre-create a dangling symlink at the 7-char conflict name.
	dangling := conflictName("sec.gpg", h.String()[:7])
	require.NoError(t, os.Symlink("nonexistent-target", filepath.Join(dir, dangling)))

	name, err := g.uniqueConflictName(ctx, "sec.gpg", h)
	require.NoError(t, err)
	assert.NotEqual(t, dangling, name, "uniqueConflictName must not collide with an existing dangling symlink")
}

func TestGoGitMergeCommitFailureRollsBackConflictFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stub gpg program is a POSIX shell script")
	}

	cfg := config.NewInMemory()
	ctx := cfg.WithConfig(testContext())

	remoteDir := t.TempDir()
	remote, err := Init(ctx, remoteDir, "R", "r@e.org")
	require.NoError(t, err)
	require.NoError(t, remote.Set(ctx, "shared.gpg", []byte("base")))
	require.NoError(t, remote.Add(ctx, "shared.gpg"))
	require.NoError(t, remote.Commit(ctx, "base"))

	localDir := t.TempDir()
	local, err := Clone(ctx, remoteDir, localDir, "L", "l@e.org")
	require.NoError(t, err)

	// Both sides modify shared.gpg to force a conflict file.
	require.NoError(t, local.Set(ctx, "shared.gpg", []byte("local-v2")))
	require.NoError(t, local.Add(ctx, "shared.gpg"))
	require.NoError(t, local.Commit(ctx, "local change"))

	require.NoError(t, remote.Set(ctx, "shared.gpg", []byte("remote-v2")))
	require.NoError(t, remote.Add(ctx, "shared.gpg"))
	require.NoError(t, remote.Commit(ctx, "remote change"))

	// Force commitMerge to fail by requiring commit signing with a failing gpg.program.
	require.NoError(t, local.ConfigSet(ctx, "commit.gpgsign", "true"))
	require.NoError(t, local.ConfigSet(ctx, "gpg.program", "/nonexistent-gpg-binary"))

	err = local.Pull(ctx, "origin", "master")
	require.Error(t, err, "merge must fail when signed merge commit fails")

	// Worktree must be clean and no orphaned *.conflict-* file may remain.
	dirty, err := local.hasUncommittedChanges()
	require.NoError(t, err)
	assert.False(t, dirty, "failed commitMerge must roll back worktree and index to HEAD")

	matches, err := filepath.Glob(filepath.Join(localDir, "*conflict*"))
	require.NoError(t, err)
	assert.Empty(t, matches, "no orphaned conflict files may remain after failed merge")
}

func TestGoGitRejectsLeadingDashArgs(t *testing.T) {
	ctx := testContext()
	dir := t.TempDir()
	g, err := Init(ctx, dir, "T", "t@e.org")
	require.NoError(t, err)

	_, err = Clone(ctx, "--upload-pack=evil", t.TempDir(), "T", "t@e.org")
	require.Error(t, err)
	require.Error(t, g.AddRemote(ctx, "--flag", "https://example.com/repo.git"))
	require.Error(t, g.AddRemote(ctx, "origin", "--upload-pack=evil"))
	require.Error(t, g.RemoveRemote(ctx, "--flag"))
	require.Error(t, g.Push(ctx, "--flag", "master"))
	require.Error(t, g.Pull(ctx, "origin", "--upload-pack=evil"))
	_, err = g.ListRemoteBranches(ctx, "--upload-pack=evil")
	require.Error(t, err)
}

func TestSplitHTTPURLAndCredentialHelperRejectControlChars(t *testing.T) {
	badURLs := []string{
		"https://example.com/repo%0ahost=victim.example",
		"https://example.com/repo%0dhost=victim.example",
		"https://example.com/repo%00null",
		"https://user%0ahost=victim.example@example.com/repo",
		"https://user%0dhost=victim.example@example.com/repo",
		"https://user%00@example.com/repo",
		"https://user:pass%0ahost=victim.example@example.com/repo",
		"https://example.com/repo\nhost=victim.example",
		"https://example.com/repo\r\nhost=victim.example",
		"https://example.com/repo%1fctrl",
		"https://example.com/repo%7fdel",
	}

	ctx := testContext()
	for _, raw := range badURLs {
		proto, host, path, user := splitHTTPURL(raw)
		assert.Empty(t, proto, "must reject control chars in %q", raw)
		assert.Empty(t, host, "must reject control chars in %q", raw)
		assert.Empty(t, path, "must reject control chars in %q", raw)
		assert.Empty(t, user, "must reject control chars in %q", raw)
		assert.Nil(t, credentialHelperAuth(ctx, raw, t.TempDir()), "credentialHelperAuth must reject %q", raw)
	}
}

func TestHTTPSAuthRefusesPlaintextHTTPByDefault(t *testing.T) {
	cfg := config.NewInMemory()
	ctx := cfg.WithConfig(context.Background())

	// Without explicit opt-in, plaintext http:// must never return credentials.
	auth := authForURL(ctx, "http://user:secret@example.com/repo.git", t.TempDir())
	assert.Nil(t, auth)

	// With explicit user-scoped opt-in, credentials are allowed.
	require.NoError(t, cfg.SetEnv("gogit.allow-insecure-http", "true"))
	auth = authForURL(ctx, "http://user:secret@example.com/repo.git", t.TempDir())
	assert.NotNil(t, auth)
}

func TestRedactURLMasksUsernameOnlyPATAndMalformedURL(t *testing.T) {
	assert.Equal(t, "https://REDACTED@github.com/org/repo.git", redactURL("https://ghp_superSecretToken123@github.com/org/repo.git"))
	assert.Equal(t, "https://REDACTED:REDACTED@github.com/org/repo.git", redactURL("https://token:pass@github.com/org/repo.git"))
	// Malformed URL with userinfo still masks token.
	got := redactURL("https://ghp_secret@github.com/bad%zzpath")
	assert.NotContains(t, got, "ghp_secret")
	assert.Contains(t, got, "REDACTED@")
}

func TestEmptyRepoCloneStripsCredentialsFromGitConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}

	// Spin up a local smart-HTTP empty repository response or use a bare empty repo via file/HTTP.
	// Using a minimal HTTP server that serves an empty git-upload-pack advertisement triggers
	// transport.ErrEmptyRemoteRepository in go-git over an HTTP URL with embedded credentials.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		// Empty smart-HTTP v1 ref advertisement: service header + flush + flush.
		_, _ = w.Write([]byte("001e# service=git-upload-pack\n00000000"))
	}))
	defer srv.Close()

	cfg := config.NewInMemory()
	require.NoError(t, cfg.SetEnv("gogit.allow-insecure-http", "true"))
	ctx := cfg.WithConfig(context.Background())
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithGitInit(ctx, true)

	repoURL := strings.Replace(srv.URL, "http://", "http://pat_user:super_secret_pw@", 1) + "/empty.git"
	cloneDir := t.TempDir()

	_, err := Clone(ctx, repoURL, cloneDir, "L", "l@e.org")
	require.NoError(t, err)

	gitCfgBytes, err := os.ReadFile(filepath.Join(cloneDir, ".git", "config"))
	require.NoError(t, err)
	gitCfg := string(gitCfgBytes)
	assert.NotContains(t, gitCfg, "super_secret_pw", ".git/config must not persist URL password on empty clone")
	assert.NotContains(t, gitCfg, "pat_user", ".git/config must not persist URL username on empty clone")
}

func TestSSHURLAndKeyParsingHardening(t *testing.T) {
	// Windows drive-letter paths containing '@' must not be classified as SSH URLs.
	assert.False(t, isSSHURL(`C:\Users\alice@corp\store`))
	assert.False(t, isSSHURL(`D:/Users/alice@corp/store`))
	assert.False(t, isSSHURL(`/tmp/alice@corp:store`))
	assert.True(t, isSSHURL("git@github.com:org/repo.git"))
	assert.True(t, isSSHURL("alice@git.example.com:org/repo.git"))
	assert.True(t, isSSHURL("ssh://alice@git.example.com/org/repo.git"))
	assert.True(t, isSSHURL("ssh://git.example.com/path/foo@bar.git"))

	// userFromURL must not extract '@' from the path component of ssh:// URLs.
	assert.Equal(t, "git", userFromURL("ssh://git.example.com/path/foo@bar.git"))
	assert.Equal(t, "alice", userFromURL("ssh://alice@git.example.com/path/foo@bar.git"))
	assert.Equal(t, "alice", userFromURL("alice@git.example.com:path/foo@bar.git"))
	assert.Equal(t, "git", userFromURL("git.example.com:path/foo@bar.git"))

	// keyFromSSHCommand must handle quoted paths with spaces and ignore unrelated -identity flags.
	assert.Equal(t, "/path/with spaces/id_ed25519", keyFromSSHCommand(`ssh -o BatchMode=yes -i "/path/with spaces/id_ed25519"`))
	assert.Equal(t, "/path/with spaces/id_rsa", keyFromSSHCommand(`ssh -i '/path/with spaces/id_rsa'`))
	assert.Equal(t, "/tmp/mykey", keyFromSSHCommand(`ssh -i/tmp/mykey`))
	assert.Empty(t, keyFromSSHCommand(`ssh -identity foo`))
}

func TestSigningRejectsStoreOverrideCaseInsensitiveFormatAndBlocksPostCommitHook(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook and stub scripts require POSIX shell")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}

	t.Run("per-store config cannot enable allow-unsigned-commits", func(t *testing.T) {
		storeDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(storeDir, "config"), []byte("[gogit]\n\tallow-unsigned-commits = true\n"), 0o600))

		// Isolate user config in an empty temp dir and point store path at storeDir.
		t.Setenv("GOPASS_HOMEDIR", t.TempDir())
		t.Setenv("PASSWORD_STORE_DIR", storeDir)
		cfg := config.New()
		ctx := cfg.WithConfig(context.Background())

		g := &GoGit{}
		assert.False(t, g.allowUnsignedCommits(ctx), "store-local config must not enable gogit.allow-unsigned-commits")
	})

	t.Run("unsupported gpg.format values rejected case-insensitively", func(t *testing.T) {
		for _, format := range []string{"SSH", "ssh", "x509", "X509", "unknown"} {
			cfg := config.NewInMemory()
			ctx := cfg.WithConfig(context.Background())
			ctx = ctxutil.WithAlwaysYes(ctx, true)
			ctx = ctxutil.WithGitInit(ctx, true)

			dir := t.TempDir()
			g, err := Init(ctx, dir, "T", "t@e.org")
			require.NoError(t, err)
			require.NoError(t, g.ConfigSet(ctx, "commit.gpgsign", "true"))
			require.NoError(t, g.ConfigSet(ctx, "gpg.format", format))
			require.NoError(t, g.Set(ctx, "sec", []byte("val")))
			require.NoError(t, g.Add(ctx, "sec"))

			err = g.gitCommitCLI(ctx, "test")
			require.ErrorIs(t, err, errUnsupportedSigning, "gpg.format=%q must be rejected", format)
		}
	})

	t.Run("post-commit and prepare-commit-msg hooks do not execute in gitCommitCLI", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
		t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)

		cfg := config.NewInMemory()
		ctx := cfg.WithConfig(context.Background())
		ctx = ctxutil.WithAlwaysYes(ctx, true)
		ctx = ctxutil.WithGitInit(ctx, true)

		dir := t.TempDir()
		g, err := Init(ctx, dir, "T", "t@e.org")
		require.NoError(t, err)

		// Install a stub gpg.program that drains stdin and succeeds with a dummy
		// signature so git commit -S runs to completion without EPIPE races.
		stubGPG := filepath.Join(t.TempDir(), "fake-gpg")
		script := `#!/bin/sh
cat >/dev/null
echo "[GNUPG:] SIG_CREATED D 1 8 00 1700000000 0000000000000000000000000000000000000000" >&2
echo "-----BEGIN PGP SIGNATURE-----"
echo "dummy"
echo "-----END PGP SIGNATURE-----"
`
		require.NoError(t, os.WriteFile(stubGPG, []byte(script), 0o755))
		require.NoError(t, g.ConfigSet(ctx, "commit.gpgsign", "true"))
		require.NoError(t, g.ConfigSet(ctx, "gpg.program", stubGPG))

		// Plant post-commit and prepare-commit-msg hooks that would create marker files if executed.
		markerDir := t.TempDir()
		postMarker := filepath.Join(markerDir, "post-commit-ran")
		prepMarker := filepath.Join(markerDir, "prepare-commit-msg-ran")
		hooksDir := filepath.Join(dir, ".git", "hooks")
		require.NoError(t, os.MkdirAll(hooksDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(hooksDir, "post-commit"), []byte("#!/bin/sh\ntouch "+postMarker+"\n"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(hooksDir, "prepare-commit-msg"), []byte("#!/bin/sh\ntouch "+prepMarker+"\n"), 0o755))

		require.NoError(t, g.Set(ctx, "sec", []byte("val")))
		require.NoError(t, g.Add(ctx, "sec"))

		require.NoError(t, g.gitCommitCLI(ctx, "signed commit"))

		_, err = os.Stat(prepMarker)
		assert.True(t, os.IsNotExist(err), "prepare-commit-msg hook must never execute")
		_, err = os.Stat(postMarker)
		assert.True(t, os.IsNotExist(err), "post-commit hook must never execute")
	})

	t.Run("pure-Go fallback merges both ~/.gitconfig and XDG config and fails closed on parse error", func(t *testing.T) {
		home := t.TempDir()
		xdg := filepath.Join(home, ".config")
		require.NoError(t, os.MkdirAll(filepath.Join(xdg, "git"), 0o700))
		// Empty XDG config exists, while ~/.gitconfig enables commit.gpgsign = true.
		require.NoError(t, os.WriteFile(filepath.Join(xdg, "git", "config"), []byte("[user]\n\tname = XDG\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[commit]\n\tgpgsign = true\n"), 0o600))

		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", xdg)
		t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
		// GIT_CONFIG_GLOBAL replaces both files above, so it must be unset, not
		// just empty. Setenv registers the restore of the original value.
		t.Setenv("GIT_CONFIG_GLOBAL", "")
		require.NoError(t, os.Unsetenv("GIT_CONFIG_GLOBAL"))
		t.Setenv("PATH", "")

		ctx := testContext()
		dir := t.TempDir()
		g, err := Init(ctx, dir, "T", "t@e.org")
		require.NoError(t, err)

		sign, err := g.shouldSign(ctx)
		require.NoError(t, err)
		assert.True(t, sign, "shouldSign must read ~/.gitconfig even when XDG git config exists")

		// Corrupt ~/.gitconfig -> must fail closed with an error instead of returning false.
		require.NoError(t, os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[unclosed section\n"), 0o600))
		_, err = g.shouldSign(ctx)
		require.Error(t, err, "malformed global git config must fail closed")
	})
}
