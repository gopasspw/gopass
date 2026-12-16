package fs

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFsck(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)

	path := t.TempDir()

	l := &loader{}
	s, err := l.Init(ctx, path)
	require.NoError(t, err)
	require.NoError(t, l.Handles(ctx, path))

	for _, fn := range []string{
		filepath.Join(path, ".plain-ids"),
		filepath.Join(path, "foo", "bar"),
		filepath.Join(path, "foo", "zen"),
	} {
		require.NoError(t, os.MkdirAll(filepath.Dir(fn), 0o777))
		require.NoError(t, os.WriteFile(fn, []byte(fn), 0o663))
	}

	require.NoError(t, s.Fsck(ctx))
}

func TestFsckSkipsSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits not applicable on Windows")
	}

	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)

	outerDir := t.TempDir()
	outsideFile := filepath.Join(outerDir, "outside.txt")
	require.NoError(t, os.WriteFile(outsideFile, []byte("outside"), 0o644))
	require.NoError(t, os.Chmod(outsideFile, 0o644))

	outsideSubDir := filepath.Join(outerDir, "outside-dir")
	require.NoError(t, os.Mkdir(outsideSubDir, 0o755))
	require.NoError(t, os.Chmod(outsideSubDir, 0o755))

	storePath := filepath.Join(outerDir, "store")
	require.NoError(t, os.Mkdir(storePath, 0o700))
	s := New(storePath)

	// Regular in-store file with overly wide permissions should be tightened.
	wideFile := filepath.Join(storePath, "regular.age")
	require.NoError(t, os.WriteFile(wideFile, []byte("secret"), 0o644))
	require.NoError(t, os.Chmod(wideFile, 0o644))

	// Symlink to outside file, symlink to outside dir, and dangling symlink.
	require.NoError(t, os.Symlink(outsideFile, filepath.Join(storePath, "link-file.age")))
	require.NoError(t, os.Symlink(outsideSubDir, filepath.Join(storePath, "link-dir")))
	require.NoError(t, os.Symlink("missing.age", filepath.Join(storePath, "dangling.age")))

	require.NoError(t, s.Fsck(ctx))

	// Regular file tightened to 0o600.
	fi, err := os.Lstat(wideFile)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

	// Outside symlink targets must NOT be chmodded.
	fi, err = os.Lstat(outsideFile)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), fi.Mode().Perm(), "Fsck must not chmod through file symlinks")

	fi, err = os.Lstat(outsideSubDir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), fi.Mode().Perm(), "Fsck must not chmod through dir symlinks")
}
