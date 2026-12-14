package action

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBinaryExtractSecurity(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)

	var outBuf bytes.Buffer
	ctx = out.WithWriter(ctx, &outBuf, &outBuf)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	payload := []byte("top-secret-binary-payload")
	sec, err := secFromBytes("bin/item", "item.bin", payload)
	require.NoError(t, err)
	require.NoError(t, act.Store.Set(ctx, "bin/item", sec))

	t.Run("refuses pre-existing symlink destination", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks require elevated privileges on Windows")
		}
		td := t.TempDir()
		victim := filepath.Join(td, "victim.txt")
		require.NoError(t, os.WriteFile(victim, []byte("original"), 0o600))
		link := filepath.Join(td, "extract-link")
		require.NoError(t, os.Symlink(victim, link))

		err := act.binary.binaryCopyFromStoreToFile(ctx, "bin/item", link, false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "symlink")

		got, err := os.ReadFile(victim)
		require.NoError(t, err)
		assert.Equal(t, "original", string(got))
	})

	t.Run("tightens pre-existing loose file permissions to 0600", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX file permissions are not enforced on Windows")
		}
		td := t.TempDir()
		dst := filepath.Join(td, "existing.bin")
		require.NoError(t, os.WriteFile(dst, []byte("old"), 0o644))
		require.NoError(t, os.Chmod(dst, 0o644))

		require.NoError(t, act.binary.binaryCopyFromStoreToFile(ctx, "bin/item", dst, false))

		fi, err := os.Stat(dst)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

		got, err := os.ReadFile(dst)
		require.NoError(t, err)
		assert.Equal(t, payload, got)
	})

	t.Run("binaryValidateFile detects on-disk corruption", func(t *testing.T) {
		td := t.TempDir()
		dst := filepath.Join(td, "disk.bin")
		require.NoError(t, os.WriteFile(dst, []byte("corrupted-on-disk"), 0o600))

		err := binaryValidateFile(dst, payload)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "hashsum mismatch")

		require.NoError(t, os.WriteFile(dst, payload, 0o600))
		require.NoError(t, binaryValidateFile(dst, payload))
	})

	t.Run("fsmove refuses to move and shred symlink source", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks require elevated privileges on Windows")
		}
		td := t.TempDir()
		target := filepath.Join(td, "real.txt")
		require.NoError(t, os.WriteFile(target, []byte("preserve-me"), 0o600))
		link := filepath.Join(td, "link.txt")
		require.NoError(t, os.Symlink(target, link))

		err := act.binary.binaryCopyFromFileToStore(ctx, link, "bin/from-link", true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "symlink")

		got, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Equal(t, "preserve-me", string(got))
	})

	t.Run("matchStorePath resolves symlinks pointing inside store", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks require elevated privileges on Windows")
		}
		td := t.TempDir()
		linkToStore := filepath.Join(td, "store-alias")
		require.NoError(t, os.Symlink(u.StoreDir(""), linkToStore))

		assert.True(t, act.binary.isInStore(filepath.Join(linkToStore, "nested-file.txt")))
	})

	t.Run("safeExtractBasename neutralizes Windows backslash traversal", func(t *testing.T) {
		assert.Equal(t, "evil.exe", safeExtractBasename(`team/..\..\evil.exe`))
		assert.Equal(t, "file.bin", safeExtractBasename(`a\b\file.bin`))
		assert.Empty(t, safeExtractBasename(`team/..`))
		assert.Empty(t, safeExtractBasename(`team/.`))
		assert.Empty(t, safeExtractBasename("bad\x00name"))
	})

	t.Run("secFromBytes sanitizes Content-Disposition filename", func(t *testing.T) {
		s, err := secFromBytes("bin/hdr", "evil\"\r\ninjected: yes.bin", []byte("abc"))
		require.NoError(t, err)
		cd, ok := s.Get("Content-Disposition")
		require.True(t, ok)
		assert.NotContains(t, cd, "\r")
		assert.NotContains(t, cd, "\n")
		assert.Equal(t, `attachment; filename="evilinjected: yes.bin"`, cd)
	})

	t.Run("fscopy and fsmove register --force flag", func(t *testing.T) {
		for _, cmdName := range []string{"fscopy", "fsmove"} {
			var found bool
			for _, c := range act.GetCommands() {
				if c.Name != cmdName {
					continue
				}
				for _, f := range c.Flags {
					if f.Names()[0] == "force" {
						found = true
					}
				}
			}
			assert.True(t, found, "command %s must register --force flag", cmdName)
		}
	})
}
