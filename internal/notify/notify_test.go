package notify

import (
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNotify(t *testing.T) {
	ctx := config.NewContextInMemory()

	t.Setenv("GOPASS_NO_NOTIFY", "true")
	require.NoError(t, Notify(ctx, "foo", "bar"))
}

func TestIcon(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	fn := strings.TrimPrefix(iconURI(ctx), "file://")
	require.NoError(t, os.Remove(fn))
	_ = iconURI(ctx)
	fh, err := os.Open(fn)
	require.NoError(t, err)

	defer func() {
		require.NoError(t, fh.Close())
	}()

	require.NotNil(t, fh)
	_, err = png.Decode(fh)
	require.NoError(t, err)
}

func TestSanitizeDBusText(t *testing.T) {
	t.Parallel()

	assert.Equal(t,
		"&lt;a href=&#34;https://evil.example&#34;&gt;click&lt;/a&gt; &amp; &lt;b&gt;bold&lt;/b&gt;[31m",
		sanitizeDBusText("<a href=\"https://evil.example\">click</a> & <b>bold</b>\x1b[31m", true),
	)
	assert.Equal(t, "line1\nline2", sanitizeDBusText("line1\nline2\r\x00", true))
	assert.Equal(t, "subj&lt;b&gt;x&lt;/b&gt;", sanitizeDBusText("subj\n<b>x</b>\x1b\x00", false))
}

func TestWindowsNotifyTarget(t *testing.T) {
	t.Parallel()

	for _, rejected := range []string{
		"",
		"   ",
		"*",
		" * ",
		"-flag",
		"/SERVER:evil",
		"user*name",
		"user?name",
		"user name",
		"user\tname",
		"user\x00name",
		"user\nname",
	} {
		assert.Empty(t, windowsNotifyTarget(rejected), "target %q must be rejected", rejected)
	}

	assert.Equal(t, "alice", windowsNotifyTarget("alice"))
	assert.Equal(t, "alice.smith", windowsNotifyTarget("  alice.smith  "))
}

func TestBuildTerminalNotifierArgs(t *testing.T) {
	t.Parallel()

	t.Run("escapes leading dash and omits empty appIcon", func(t *testing.T) {
		args := buildTerminalNotifierArgs("-execute /bin/sh", "-title-spoof\x1b[31m", "")
		assert.Equal(t, []string{
			"-title", "Gopass",
			"-message", `\-execute /bin/sh`,
			"-subtitle", `\-title-spoof[31m`,
		}, args)
	})

	t.Run("includes appIcon when non-empty", func(t *testing.T) {
		args := buildTerminalNotifierArgs("Copied secret", "gopass - clipboard", "file:///tmp/icon.png")
		assert.Equal(t, []string{
			"-title", "Gopass",
			"-message", "Copied secret",
			"-subtitle", "gopass - clipboard",
			"-appIcon", "file:///tmp/icon.png",
		}, args)
	})
}

func TestIconAtomicAndSymlinkSafe(t *testing.T) {
	t.Run("creates private dir and 0600 png atomically", func(t *testing.T) {
		homeDir := t.TempDir()
		t.Setenv("GOPASS_HOMEDIR", homeDir)

		ctx := config.NewContextInMemory()
		uri := iconURI(ctx)
		require.True(t, strings.HasPrefix(uri, "file://"))

		iconFN := strings.TrimPrefix(uri, "file://")
		if runtime.GOOS != "windows" {
			dirInfo, err := os.Lstat(filepath.Dir(iconFN))
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

			fileInfo, err := os.Lstat(iconFN)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), fileInfo.Mode().Perm())
		}

		fh, err := os.Open(iconFN)
		require.NoError(t, err)
		defer func() { _ = fh.Close() }()
		_, err = png.Decode(fh)
		require.NoError(t, err)
	})

	t.Run("refuses symlink at icon path", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation requires elevated privileges on Windows")
		}

		homeDir := t.TempDir()
		t.Setenv("GOPASS_HOMEDIR", homeDir)

		ctx := config.NewContextInMemory()
		cacheDir := filepath.Join(homeDir, ".cache", "gopass")
		require.NoError(t, os.MkdirAll(cacheDir, 0o700))

		victim := filepath.Join(t.TempDir(), "victim.txt")
		require.NoError(t, os.WriteFile(victim, []byte("untouched"), 0o600))
		require.NoError(t, os.Symlink(victim, filepath.Join(cacheDir, "gopass-logo-small.png")))

		assert.Empty(t, iconURI(ctx))
		got, err := os.ReadFile(victim)
		require.NoError(t, err)
		assert.Equal(t, "untouched", string(got))
	})

	t.Run("refuses symlink at cache dir", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation requires elevated privileges on Windows")
		}

		homeDir := t.TempDir()
		t.Setenv("GOPASS_HOMEDIR", homeDir)

		targetDir := t.TempDir()
		cacheParent := filepath.Join(homeDir, ".cache")
		require.NoError(t, os.MkdirAll(cacheParent, 0o700))
		require.NoError(t, os.Symlink(targetDir, filepath.Join(cacheParent, "gopass")))

		ctx := config.NewContextInMemory()
		assert.Empty(t, iconURI(ctx))

		entries, err := os.ReadDir(targetDir)
		require.NoError(t, err)
		assert.Empty(t, entries)
	})

	t.Run("concurrent iconURI writes safely", func(t *testing.T) {
		homeDir := t.TempDir()
		t.Setenv("GOPASS_HOMEDIR", homeDir)
		ctx := config.NewContextInMemory()

		var wg sync.WaitGroup
		uris := make([]string, 8)
		for i := range uris {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				uris[idx] = iconURI(ctx)
			}(i)
		}
		wg.Wait()

		for _, u := range uris {
			require.True(t, strings.HasPrefix(u, "file://"))
		}

		fh, err := os.Open(strings.TrimPrefix(uris[0], "file://"))
		require.NoError(t, err)
		defer func() { _ = fh.Close() }()
		_, err = png.Decode(fh)
		require.NoError(t, err)
	})
}
