package gitfs

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGitFSCloneGitattributesSymlinkDoesNotOverwriteCanary(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}

	ctx := ctxutil.WithGitInit(config.NewContextInMemory(), true)

	base := t.TempDir()
	canary := filepath.Join(base, "canary.txt")
	require.NoError(t, os.WriteFile(canary, []byte("precious-canary"), 0o600))

	remoteDir := filepath.Join(base, "remote")
	require.NoError(t, os.MkdirAll(remoteDir, 0o700))

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v failed: %s", args, string(out))
	}

	runGit(remoteDir, "init")
	runGit(remoteDir, "config", "user.name", "Attacker")
	runGit(remoteDir, "config", "user.email", "attacker@example.com")
	require.NoError(t, os.Symlink(canary, filepath.Join(remoteDir, ".gitattributes")))
	runGit(remoteDir, "add", ".gitattributes")
	runGit(remoteDir, "commit", "-m", "plant symlink .gitattributes")

	cloneDir := filepath.Join(base, "clone")
	_, err := Clone(ctx, remoteDir, cloneDir, "Victim", "victim@example.com")
	require.NoError(t, err)

	got, err := os.ReadFile(canary)
	require.NoError(t, err)
	assert.Equal(t, "precious-canary", string(got), "canary outside store must remain untouched")

	fi, err := os.Lstat(filepath.Join(cloneDir, ".gitattributes"))
	require.NoError(t, err)
	assert.True(t, fi.Mode().IsRegular(), ".gitattributes symlink must be replaced with a regular file")
}

func TestGitFSRejectsOptionInjectionArguments(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}

	ctx := ctxutil.WithGitInit(config.NewContextInMemory(), true)
	dir := t.TempDir()

	g, err := Init(ctx, dir, "Test", "test@example.com")
	require.NoError(t, err)

	require.NoError(t, g.Set(ctx, "secret.gpg", []byte("ciphertext")))
	require.NoError(t, g.Add(ctx, "secret.gpg"))
	require.NoError(t, g.Commit(ctx, "add secret"))

	// Valid GetRevision must still work via git cat-file blob -- <rev>:<name>.
	revData, err := g.GetRevision(ctx, "secret.gpg", "HEAD")
	require.NoError(t, err)
	assert.Equal(t, []byte("ciphertext"), revData)

	// Option injection payloads must be rejected before invoking git.
	canary := filepath.Join(t.TempDir(), "should-not-exist")
	_, err = Clone(ctx, "--upload-pack=touch "+canary, filepath.Join(t.TempDir(), "dst"), "Test", "test@example.com")
	require.Error(t, err)
	_, err = Clone(ctx, dir, "--config=core.fsmonitor=evil", "Test", "test@example.com")
	require.Error(t, err)

	require.Error(t, g.AddRemote(ctx, "--flag", "https://example.com/repo.git"))
	require.Error(t, g.AddRemote(ctx, "origin", "--upload-pack=evil"))
	require.Error(t, g.RemoveRemote(ctx, "--flag"))
	_, err = g.ListRemoteBranches(ctx, "--upload-pack=evil")
	require.Error(t, err)
	require.Error(t, g.Pull(ctx, "origin", "--upload-pack=evil"))
	require.Error(t, g.Push(ctx, "origin", "--receive-pack=evil"))
	require.Error(t, g.Pull(ctx, "--upload-pack=evil", "master"))
	require.Error(t, g.Push(ctx, "--receive-pack=evil", "master"))
	_, err = g.Revisions(ctx, "--output="+canary)
	require.Error(t, err)
	_, err = g.GetRevision(ctx, "secret.gpg", "--output="+canary)
	require.Error(t, err)
	_, err = g.GetRevision(ctx, "--flag", "HEAD")
	require.Error(t, err)

	_, statErr := os.Stat(canary)
	assert.True(t, os.IsNotExist(statErr), "option injection must never create files on disk")
}

func TestGitFSListUntrackedFilesZeroDelimited(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}

	ctx := ctxutil.WithGitInit(config.NewContextInMemory(), true)
	dir := t.TempDir()

	g, err := Init(ctx, dir, "Test", "test@example.com")
	require.NoError(t, err)

	require.NoError(t, g.Set(ctx, "with space.gpg", []byte("data")))
	ut := g.ListUntrackedFiles(ctx)
	assert.Contains(t, ut, "with space.gpg")
}
