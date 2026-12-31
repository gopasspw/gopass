package fsutil

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCleanFilename(t *testing.T) {
	t.Parallel()

	m := map[string]string{
		`"§$%&aÜÄ*&b%§"'Ä"c%$"'"`: "a____b______c",
	}
	for k, v := range m {
		out := CleanFilename(k)
		t.Logf("%s -> %s / %s", k, v, out)

		assert.Equal(t, v, out)
	}
}

func TestCleanPath(t *testing.T) {
	tempdir := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", "")

	home, err := os.UserHomeDir()
	if err != nil {
		home = "~"
	}

	m := map[string]string{
		".":                                 "",
		"/home/user/../bob/.password-store": "/home/bob/.password-store",
		"/home/user//.password-store":       "/home/user/.password-store",
		tempdir + "/foo.gpg":                tempdir + "/foo.gpg",
		"~/.password-store":                 home + "/.password-store",
	}

	for in, out := range m {
		got := CleanPath(in)

		if strings.HasPrefix(out, "~") {
			assert.Equal(t, out, got)

			continue
		}
		// filepath.Abs turns /home/bob into C:\home\bob on Windows
		absOut, err := filepath.Abs(out)
		require.NoError(t, err)
		assert.Equal(t, absOut, got)
	}
}

func TestCleanPathWithGopassHomedir(t *testing.T) {
	tempdir := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", tempdir)

	// ~/.local/... must expand to $GOPASS_HOMEDIR/.local/..., not $GOPASS_HOMEDIR.local/...
	assert.Equal(t, filepath.Join(tempdir, ".local", "share"), CleanPath("~/.local/share"))
	assert.Equal(t, filepath.Join(tempdir, ".password-store"), CleanPath("~/.password-store"))
}

func TestShrinkPath(t *testing.T) {
	tempdir := t.TempDir()

	t.Run("with GOPASS_HOMEDIR", func(t *testing.T) {
		t.Setenv("GOPASS_HOMEDIR", tempdir)

		assert.Equal(t, "~/.local/share/gopass", ShrinkPath(filepath.Join(tempdir, ".local", "share", "gopass")))
		assert.Equal(t, "~/.password-store", ShrinkPath(filepath.Join(tempdir, ".password-store")))
		assert.Equal(t, "~/..foo", ShrinkPath(filepath.Join(tempdir, "..foo")))
		assert.Equal(t, "~/.", ShrinkPath(tempdir))
		assert.Equal(t, tempdir, CleanPath(ShrinkPath(tempdir)))
		// path outside GOPASS_HOMEDIR should be returned as-is
		assert.Equal(t, "/tmp/other", ShrinkPath("/tmp/other"))
	})

	t.Run("without GOPASS_HOMEDIR", func(t *testing.T) {
		t.Setenv("GOPASS_HOMEDIR", "")

		home, err := os.UserHomeDir()
		require.NoError(t, err)

		assert.Equal(t, "~/.local/share/gopass", ShrinkPath(filepath.Join(home, ".local", "share", "gopass")))
		assert.Equal(t, "~/.", ShrinkPath(home))
		assert.Equal(t, filepath.Clean(home), CleanPath(ShrinkPath(home)))
		// path outside home dir should be returned as-is
		assert.Equal(t, "/tmp/other", ShrinkPath("/tmp/other"))
	})
}

func TestIsDir(t *testing.T) {
	t.Parallel()

	tempdir := t.TempDir()

	fn := filepath.Join(tempdir, "foo")
	require.NoError(t, os.WriteFile(fn, []byte("bar"), 0o644))
	assert.True(t, IsDir(tempdir))
	assert.False(t, IsDir(fn))
	assert.False(t, IsDir(filepath.Join(tempdir, "non-existing")))
}

func TestIsFile(t *testing.T) {
	t.Parallel()

	tempdir := t.TempDir()

	fn := filepath.Join(tempdir, "foo")
	require.NoError(t, os.WriteFile(fn, []byte("bar"), 0o644))
	assert.False(t, IsFile(tempdir))
	assert.True(t, IsFile(fn))
}

func TestShred(t *testing.T) {
	t.Parallel()

	tempdir := t.TempDir()

	fn := filepath.Join(tempdir, "file")
	// test successful shread
	fh, err := os.OpenFile(fn, os.O_WRONLY|os.O_CREATE, 0o644)
	require.NoError(t, err)

	buf := make([]byte, 1024)
	for range 10 * 1024 {
		_, _ = rand.Read(buf)
		_, _ = fh.Write(buf)
	}

	require.NoError(t, fh.Close())
	require.NoError(t, Shred(fn, 8))
	assert.False(t, IsFile(fn))

	// test failed
	fh, err = os.OpenFile(fn, os.O_WRONLY|os.O_CREATE, 0o400)
	require.NoError(t, err)

	buf = make([]byte, 1024)
	for range 10 * 1024 {
		_, _ = rand.Read(buf)
		_, _ = fh.Write(buf)
	}

	require.NoError(t, fh.Close())
	// A read-only file may still be writable by a privileged process.
	fh, err = os.OpenFile(fn, os.O_WRONLY, 0)
	if err == nil {
		require.NoError(t, fh.Close())
		require.NoError(t, Shred(fn, 8))
		assert.False(t, IsFile(fn))
	} else {
		require.ErrorIs(t, err, os.ErrPermission)
		require.ErrorIs(t, Shred(fn, 8), os.ErrPermission)
		assert.True(t, IsFile(fn))
	}

	// Exercise the error path regardless of process privileges.
	require.ErrorIs(t, Shred(filepath.Join(tempdir, "missing"), 8), os.ErrNotExist)
	require.Error(t, Shred(tempdir, 8))
	assert.True(t, IsDir(tempdir))
}

func TestIsEmptyDir(t *testing.T) {
	t.Parallel()

	tempdir := t.TempDir()

	fn := filepath.Join(tempdir, "foo", "bar", "baz", "zab")
	require.NoError(t, os.MkdirAll(fn, 0o755))

	isEmpty, err := IsEmptyDir(tempdir)
	require.NoError(t, err)
	assert.True(t, isEmpty)

	fn = filepath.Join(fn, ".config.yml")
	require.NoError(t, os.WriteFile(fn, []byte("foo"), 0o644))

	isEmpty, err = IsEmptyDir(tempdir)
	require.NoError(t, err)
	assert.False(t, isEmpty)
}

func TestIsEmptyDirDot(t *testing.T) {
	tempdir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tempdir, "secret.gpg"), []byte("x"), 0o644))
	t.Chdir(tempdir)

	isEmpty, err := IsEmptyDir(".")
	require.NoError(t, err)
	assert.False(t, isEmpty)
}

func TestCopyFile(t *testing.T) {
	t.Parallel()

	tempdir := t.TempDir()

	sfn := filepath.Join(tempdir, "foo")
	require.NoError(t, os.MkdirAll(filepath.Dir(sfn), 0o755))
	require.NoError(t, os.WriteFile(sfn, []byte("foo"), 0o644))

	dfn := filepath.Join(tempdir, "bar")

	require.NoError(t, CopyFile(sfn, dfn))

	// try to overwrite existing file w/o write bit
	dfn = filepath.Join(tempdir, "bar2")
	require.NoError(t, os.WriteFile(dfn, []byte("old"), 0o400))
	// Check actual write access, rather than assuming mode bits are enforced.
	fh, err := os.OpenFile(dfn, os.O_WRONLY, 0)
	if err == nil {
		require.NoError(t, fh.Close())
		require.NoError(t, CopyFile(sfn, dfn))
		content, err := os.ReadFile(dfn)
		require.NoError(t, err)
		assert.Equal(t, []byte("foo"), content)
	} else {
		require.ErrorIs(t, err, os.ErrPermission)
		require.ErrorIs(t, CopyFile(sfn, dfn), os.ErrPermission)
		content, err := os.ReadFile(dfn)
		require.NoError(t, err)
		assert.Equal(t, []byte("old"), content)
	}

	// Exercise an error path regardless of process privileges.
	require.Error(t, CopyFile(sfn, tempdir))

	// Use a separate read-only destination for the forced copy.
	dfn = filepath.Join(tempdir, "bar3")
	require.NoError(t, os.WriteFile(dfn, []byte("old"), 0o400))
	require.NoError(t, CopyFileForce(sfn, dfn))
	content, err := os.ReadFile(dfn)
	require.NoError(t, err)
	assert.Equal(t, []byte("foo"), content)
}

func TestWritePrivateFile(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("needs POSIX file modes and symlinks")
	}

	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, path string)
		wantErr bool
	}{
		{name: "new file", prepare: func(*testing.T, string) {}},
		{name: "existing file with wide mode", prepare: func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, os.WriteFile(path, []byte("old"), 0o600))
			require.NoError(t, os.Chmod(path, 0o666))
		}},
		{name: "symlink to file", wantErr: true, prepare: func(t *testing.T, path string) {
			t.Helper()
			target := path + ".target"
			require.NoError(t, os.WriteFile(target, []byte("old"), 0o600))
			require.NoError(t, os.Symlink(target, path))
		}},
		{name: "dangling symlink", wantErr: true, prepare: func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, os.Symlink(path+".target", path))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, "out")
			tc.prepare(t, path)

			err := WritePrivateFile(path, []byte("new"))
			if tc.wantErr {
				require.Error(t, err)
				if got, err := os.ReadFile(path + ".target"); err == nil {
					assert.Equal(t, "old", string(got))
				}

				return
			}
			require.NoError(t, err)

			got, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, "new", string(got))

			fi, err := os.Lstat(path)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), fi.Mode())

			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			assert.Len(t, entries, 1)
		})
	}
}

func TestWritePrivateFileInPlace(t *testing.T) {
	t.Parallel()

	if _, err := os.Stat(os.DevNull); err != nil {
		t.Skip(err)
	}

	require.NoError(t, WritePrivateFile(os.DevNull, []byte("new")))
	fi, err := os.Stat(os.DevNull)
	require.NoError(t, err)
	assert.False(t, fi.Mode().IsRegular())
}

func TestShredRejectsSymlinksAndInvalidRuns(t *testing.T) {
	t.Parallel()

	td := t.TempDir()

	reg := filepath.Join(td, "keep.txt")
	require.NoError(t, os.WriteFile(reg, []byte("important"), 0o600))
	require.Error(t, Shred(reg, 0))
	require.Error(t, Shred(reg, -1))
	got, err := os.ReadFile(reg)
	require.NoError(t, err)
	assert.Equal(t, "important", string(got))

	target := filepath.Join(td, "target.txt")
	require.NoError(t, os.WriteFile(target, []byte("do-not-destroy"), 0o600))
	link := filepath.Join(td, "link.txt")
	require.NoError(t, os.Symlink(target, link))

	require.Error(t, Shred(link, 3))
	got, err = os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "do-not-destroy", string(got), "Shred must never overwrite a symlink target")

	subDir := filepath.Join(td, "subdir")
	require.NoError(t, os.Mkdir(subDir, 0o700))
	require.Error(t, Shred(subDir, 1))
}

func TestCopyFileAndForceSymlinkSafety(t *testing.T) {
	t.Parallel()

	td := t.TempDir()
	src := filepath.Join(td, "src.txt")
	require.NoError(t, os.WriteFile(src, []byte("new-content"), 0o600))

	liveTarget := filepath.Join(td, "live-target.txt")
	require.NoError(t, os.WriteFile(liveTarget, []byte("original"), 0o644))
	liveLink := filepath.Join(td, "live-link.txt")
	require.NoError(t, os.Symlink(liveTarget, liveLink))

	require.Error(t, CopyFile(src, liveLink))
	got, err := os.ReadFile(liveTarget)
	require.NoError(t, err)
	assert.Equal(t, "original", string(got))

	danglingTarget := filepath.Join(td, "dangling-target.txt")
	danglingLink := filepath.Join(td, "dangling-link.txt")
	require.NoError(t, os.Symlink(danglingTarget, danglingLink))

	require.Error(t, CopyFile(src, danglingLink))
	_, err = os.Lstat(danglingTarget)
	assert.True(t, os.IsNotExist(err), "CopyFile must not create target of dangling symlink")

	require.NoError(t, CopyFileForce(src, danglingLink))
	_, err = os.Lstat(danglingTarget)
	assert.True(t, os.IsNotExist(err), "CopyFileForce must unlink dangling symlink instead of creating target")
	fi, err := os.Lstat(danglingLink)
	require.NoError(t, err)
	assert.True(t, fi.Mode().IsRegular())
	got, err = os.ReadFile(danglingLink)
	require.NoError(t, err)
	assert.Equal(t, "new-content", string(got))

	require.NoError(t, CopyFileForce(src, liveLink))
	got, err = os.ReadFile(liveTarget)
	require.NoError(t, err)
	assert.Equal(t, "original", string(got))
	fi, err = os.Lstat(liveLink)
	require.NoError(t, err)
	assert.True(t, fi.Mode().IsRegular())
}

func TestFileContains(t *testing.T) {
	t.Parallel()

	td := t.TempDir()
	fn := filepath.Join(td, "lines.txt")
	longLine := strings.Repeat("a", 80*1024) + "NEEDLE" + strings.Repeat("b", 1024) + "\n"
	require.NoError(t, os.WriteFile(fn, []byte("hello\n"+longLine), 0o600))

	assert.True(t, FileContains(fn, "hello"))
	assert.True(t, FileContains(fn, "NEEDLE"))
	assert.False(t, FileContains(fn, "ABSENT"))
	assert.False(t, FileContains(filepath.Join(td, "missing"), "hello"))
}
