package jjfs

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJJFSNewChecksDotJJAndRejectsOptionInjection(t *testing.T) {
	ctx := config.NewContextInMemory()

	emptyDir := t.TempDir()
	_, err := New(emptyDir)
	require.Error(t, err, "New must fail when .jj directory does not exist")

	repoDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(repoDir, ".jj"), 0o700))

	j, err := New(repoDir)
	require.NoError(t, err)
	assert.True(t, j.IsInitialized())

	// Option injection payloads must be rejected before invoking jj.
	require.Error(t, j.Add(ctx, "--config=git.executable-path=/bin/sh"))
	require.Error(t, j.Push(ctx, "--config=a=b", "main"))
	require.Error(t, j.Push(ctx, "origin", "--config=a=b"))
	require.Error(t, j.Pull(ctx, "--config=a=b", "main"))
	require.Error(t, j.Pull(ctx, "origin", "--config=a=b"))
	_, err = j.Revisions(ctx, "--config=a=b")
	require.Error(t, err)
	_, err = j.GetRevision(ctx, "foo.gpg", "--config=a=b")
	require.Error(t, err)
	_, err = j.GetRevision(ctx, "--config=a=b", "@")
	require.Error(t, err)
	require.Error(t, j.AddRemote(ctx, "--config=a=b", "https://example.com/repo.git"))
	require.Error(t, j.AddRemote(ctx, "origin", "--config=a=b"))
	require.Error(t, j.RemoveRemote(ctx, "--config=a=b"))
}

func TestJJFSCommandsUseSafeFileSetsAndLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stub jj binary is a POSIX shell script")
	}

	ctx := config.NewContextInMemory()
	repoDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(repoDir, ".jj"), 0o700))

	logFile := filepath.Join(t.TempDir(), "jj.log")
	binDir := t.TempDir()
	stub := filepath.Join(binDir, "jj")
	script := `#!/bin/sh
echo "$*" >> "` + logFile + `"
if [ "$1" = "file" ] && [ "$2" = "show" ]; then
  printf "secret-bytes"
  exit 0
fi
if [ "$1" = "log" ]; then
  printf "abc123\037Alice\0371700000000\037init\036"
  exit 0
fi
exit 0
`
	require.NoError(t, os.WriteFile(stub, []byte(script), 0o700))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	j, err := New(repoDir)
	require.NoError(t, err)

	// Simulate macOS /var -> /private/var by passing a path through a symlink
	// to repoDir while j.fs.Path() holds the resolved canonical directory.
	linkParent := t.TempDir()
	symlinkRepo := filepath.Join(linkParent, "repo-link")
	require.NoError(t, os.Symlink(repoDir, symlinkRepo))

	require.NoError(t, j.Add(ctx, filepath.Join(symlinkRepo, "glob:foo.gpg")))
	require.NoError(t, j.Commit(ctx, "save secret"))
	require.NoError(t, j.Pull(ctx, "origin", "main"))
	require.NoError(t, j.AddRemote(ctx, "origin", "https://example.com/store.git"))
	require.NoError(t, j.RemoveRemote(ctx, "origin"))
	require.NoError(t, j.Compact(ctx))

	revs, err := j.Revisions(ctx, "foo.gpg")
	require.NoError(t, err)
	require.Len(t, revs, 1)
	assert.Equal(t, "abc123", revs[0].Hash)

	got, err := j.GetRevision(ctx, "foo.gpg", "abc123")
	require.NoError(t, err)
	assert.Equal(t, []byte("secret-bytes"), got)

	rawLog, err := os.ReadFile(logFile)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")

	assert.Contains(t, lines, "file track -- file:glob:foo.gpg")
	assert.Contains(t, lines, "describe -m save secret")
	assert.Contains(t, lines, "new")
	assert.Contains(t, lines, "git fetch --remote origin")
	assert.Contains(t, lines, "rebase -d main@origin")
	assert.Contains(t, lines, "git remote add -- origin https://example.com/store.git")
	assert.Contains(t, lines, "git remote remove -- origin")
	assert.Contains(t, lines, "util gc")
	assert.Contains(t, lines, "file show --revision abc123 -- file:foo.gpg")
}
