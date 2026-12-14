package cache

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOnDisk(t *testing.T) {
	t.Parallel()

	td := t.TempDir()

	odc, err := NewOnDiskWithDir("test", td, time.Hour)
	require.NoError(t, err)

	require.NoError(t, odc.Set("foo", []string{"bar"}))
	res, err := odc.Get("foo")
	require.NoError(t, err)
	assert.Equal(t, []string{"bar"}, res)

	require.Error(t, odc.Remove("bar"))
	require.NoError(t, odc.Remove("foo"))
	require.NoError(t, odc.Purge())
}

func TestOnDiskExpiry(t *testing.T) {
	t.Parallel()

	td := t.TempDir()

	odc, err := NewOnDiskWithDir("test", td, time.Second)
	require.NoError(t, err)
	require.NoError(t, odc.Set("foo", []string{"bar"}))
	res, err := odc.Get("foo")
	require.NoError(t, err)
	assert.Equal(t, []string{"bar"}, res)

	time.Sleep(time.Second + 100*time.Millisecond)
	res, err = odc.Get("foo")
	require.Error(t, err)
	assert.NotEqual(t, []string{"bar"}, res)
}

func TestOnDiskNoExpiry(t *testing.T) {
	t.Parallel()

	for name, ttl := range map[string]time.Duration{"success_zero_ttl": 0, "success_negative_ttl": -time.Second} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// Arrange
			td := t.TempDir()
			odc, err := NewOnDiskWithDir("test", td, ttl)
			require.NoError(t, err)
			require.NoError(t, odc.Set("foo", []string{"bar"}))
			fn, err := odc.keyPath("foo")
			require.NoError(t, err)
			old := time.Now().Add(-365 * 24 * time.Hour)
			require.NoError(t, os.Chtimes(fn, old, old))

			// Act
			res, err := odc.Get("foo")

			// Assert
			require.NoError(t, err)
			assert.Equal(t, []string{"bar"}, res)
		})
	}
}

func TestOnDiskSecurity(t *testing.T) {
	t.Parallel()

	t.Run("enforces 0o700 dir and 0o600 file modes", func(t *testing.T) {
		t.Parallel()

		if runtime.GOOS == "windows" {
			t.Skip("unix permissions")
		}

		td := filepath.Join(t.TempDir(), "cache")
		require.NoError(t, os.MkdirAll(td, 0o755))
		require.NoError(t, os.Chmod(td, 0o755))

		odc, err := NewOnDiskWithDir("test", td, time.Hour)
		require.NoError(t, err)

		dirInfo, err := os.Lstat(td)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

		require.NoError(t, odc.Set("secret-key", []string{"value"}))
		fn, err := odc.keyPath("secret-key")
		require.NoError(t, err)

		fileInfo, err := os.Lstat(fn)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fileInfo.Mode().Perm())
	})

	t.Run("rejects empty dot and dotdot keys", func(t *testing.T) {
		t.Parallel()

		td := t.TempDir()
		odc, err := NewOnDiskWithDir("test", td, time.Hour)
		require.NoError(t, err)

		for _, bad := range []string{"", ".", ".."} {
			require.Error(t, odc.Set(bad, []string{"val"}), "Set(%q) must fail", bad)
			_, err := odc.Get(bad)
			require.Error(t, err, "Get(%q) must fail", bad)
			require.Error(t, odc.Remove(bad), "Remove(%q) must fail", bad)
			assert.True(t, odc.ModTime(bad).IsZero(), "ModTime(%q) must be zero", bad)
		}
	})

	t.Run("no collisions between punctuation-differing keys", func(t *testing.T) {
		t.Parallel()

		td := t.TempDir()
		odc, err := NewOnDiskWithDir("test", td, time.Hour)
		require.NoError(t, err)

		require.NoError(t, odc.Set("alice", []string{"key-alice"}))
		require.NoError(t, odc.Set("alice?", []string{"key-alice-query"}))
		require.NoError(t, odc.Set("alice#", []string{"key-alice-frag"}))

		got1, err := odc.Get("alice")
		require.NoError(t, err)
		assert.Equal(t, []string{"key-alice"}, got1)

		got2, err := odc.Get("alice?")
		require.NoError(t, err)
		assert.Equal(t, []string{"key-alice-query"}, got2)

		got3, err := odc.Get("alice#")
		require.NoError(t, err)
		assert.Equal(t, []string{"key-alice-frag"}, got3)
	})

	t.Run("refuses symlinks on Set and Get", func(t *testing.T) {
		t.Parallel()

		if runtime.GOOS == "windows" {
			t.Skip("unix symlinks")
		}

		parent := t.TempDir()
		td := filepath.Join(parent, "cache")
		odc, err := NewOnDiskWithDir("test", td, time.Hour)
		require.NoError(t, err)

		outside := filepath.Join(parent, "outside.txt")
		require.NoError(t, os.WriteFile(outside, []byte("original"), 0o600))

		fn, err := odc.keyPath("victim")
		require.NoError(t, err)
		require.NoError(t, os.Symlink(outside, fn))

		_, err = odc.Get("victim")
		require.Error(t, err)
		assert.True(t, odc.ModTime("victim").IsZero())

		err = odc.Set("victim", []string{"overwritten"})
		require.Error(t, err)

		content, err := os.ReadFile(outside)
		require.NoError(t, err)
		assert.Equal(t, "original", string(content), "symlink target must not be modified")
	})

	t.Run("empty file returns cache miss", func(t *testing.T) {
		t.Parallel()

		td := t.TempDir()
		odc, err := NewOnDiskWithDir("test", td, time.Hour)
		require.NoError(t, err)

		fn, err := odc.keyPath("empty")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(fn, nil, 0o600))

		res, err := odc.Get("empty")
		require.Error(t, err)
		assert.Nil(t, res)
	})
}
