package fs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLinkRelativePathsAndConcurrency(t *testing.T) {
	storeRoot := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(storeRoot, "foo", "bar"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(storeRoot, "foo", "bar", "secret.gpg"), []byte("encrypted"), 0o600))

	s := New(storeRoot)
	ctx := context.Background()

	origWD, err := os.Getwd()
	require.NoError(t, err)

	// Cross-directory relative symlink.
	require.NoError(t, s.Link(ctx, "foo/bar/secret.gpg", "baz/qux/alias.gpg"))
	got, err := s.Get(ctx, "baz/qux/alias.gpg")
	require.NoError(t, err)
	assert.Equal(t, []byte("encrypted"), got)

	rawTarget, err := os.Readlink(filepath.Join(storeRoot, "baz", "qux", "alias.gpg"))
	require.NoError(t, err)
	assert.False(t, filepath.IsAbs(rawTarget), "Link must create relative symlinks")
	assert.Equal(t, filepath.Join("..", "..", "foo", "bar", "secret.gpg"), rawTarget)

	// Self-link is rejected.
	require.Error(t, s.Link(ctx, "foo/bar/secret.gpg", "foo/bar/secret.gpg"))

	// Concurrent Link calls must not race or mutate the process working directory.
	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			dst := fmt.Sprintf("concurrent/dir-%d/link-%d.gpg", idx, idx)
			if err := s.Link(ctx, "foo/bar/secret.gpg", dst); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	afterWD, err := os.Getwd()
	require.NoError(t, err)
	assert.Equal(t, origWD, afterWD, "Link must never mutate process CWD")
}

func TestLinkRejectsPathTraversal(t *testing.T) {
	base := t.TempDir()
	storeRoot := filepath.Join(base, "store")
	outside := filepath.Join(base, "outside")
	require.NoError(t, os.MkdirAll(filepath.Join(storeRoot, ".git"), 0o700))
	require.NoError(t, os.MkdirAll(outside, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(storeRoot, "secret.gpg"), []byte("encrypted"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret.gpg"), []byte("outside"), 0o600))
	require.NoError(t, os.Symlink(".git", filepath.Join(storeRoot, "evil")))

	s := New(storeRoot)
	ctx := context.Background()

	t.Run("destination escapes store", func(t *testing.T) {
		err := s.Link(ctx, "secret.gpg", "../outside/linked.gpg")
		require.Error(t, err, "Link must reject a destination outside the store root")
		_, statErr := os.Lstat(filepath.Join(outside, "linked.gpg"))
		assert.True(t, os.IsNotExist(statErr), "Link must not create anything outside the store root")
	})

	t.Run("source escapes store", func(t *testing.T) {
		err := s.Link(ctx, "../outside/secret.gpg", "linked.gpg")
		require.Error(t, err, "Link must reject a source outside the store root")
		_, statErr := os.Lstat(filepath.Join(storeRoot, "linked.gpg"))
		assert.True(t, os.IsNotExist(statErr), "Link must not create a link to a source outside the store root")
	})

	t.Run("destination via VCS symlink", func(t *testing.T) {
		err := s.Link(ctx, "secret.gpg", "evil/hooks/post-checkout")
		require.Error(t, err, "Link must reject a destination through a symlink to .git")
	})
}
