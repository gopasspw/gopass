//go:build !windows

package gitfs

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shortTempDir returns a temp dir short enough to hold a control socket.
// t.TempDir is too long for that, and so is the default TMPDIR on macOS.
func shortTempDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("/tmp", "gp") //nolint:usetesting // t.TempDir is too long for a socket path
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = os.RemoveAll(dir)
	})

	return dir
}

func TestGitSSHCommandFor(t *testing.T) {
	t.Parallel()

	base := shortTempDir(t)
	regularFile := filepath.Join(base, "not-a-dir")
	require.NoError(t, os.WriteFile(regularFile, []byte("x"), 0o600))
	openDir := filepath.Join(base, "open")
	require.NoError(t, os.Mkdir(openDir, 0o777)) //nolint:gosec // the test needs a directory others can write
	require.NoError(t, os.Chmod(openDir, 0o777)) //nolint:gosec // see above
	roDir := filepath.Join(base, "ro")
	require.NoError(t, os.Mkdir(roDir, 0o500))

	for _, tc := range []struct {
		name   string
		goos   string
		termux string
		dirs   []string
		want   string
	}{
		{name: "new dir", goos: "linux", dirs: []string{filepath.Join(base, "a", "ssh")}, want: sshCommandPrefix + filepath.Join(base, "a", "ssh") + "/%C"},
		{name: "second dir", goos: "linux", dirs: []string{regularFile, filepath.Join(base, "b")}, want: sshCommandPrefix + filepath.Join(base, "b") + "/%C"},
		{name: "open dir is made private", goos: "darwin", dirs: []string{openDir}, want: sshCommandPrefix + openDir + "/%C"},
		{name: "android", goos: "android", dirs: []string{filepath.Join(base, "c")}},
		{name: "termux", goos: "linux", termux: "0.118.0", dirs: []string{filepath.Join(base, "c")}},
		{name: "no dir"},
		{name: "relative dir", goos: "linux", dirs: []string{"ssh"}},
		{name: "file as dir", goos: "linux", dirs: []string{regularFile}},
		{name: "too long for a socket", goos: "linux", dirs: []string{filepath.Join(base, strings.Repeat("x", maxControlDirLen))}},
		{name: "needs quoting", goos: "linux", dirs: []string{filepath.Join(base, "a b")}},
		{name: "expanded by ssh", goos: "linux", dirs: []string{filepath.Join(base, "%h")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, gitSSHCommandFor(tc.goos, tc.termux, tc.dirs...))
		})
	}

	t.Run("read-only dir", func(t *testing.T) {
		t.Parallel()

		if os.Geteuid() == 0 {
			t.Skip("root can write to read-only directories")
		}

		assert.Empty(t, gitSSHCommandFor("linux", "", roDir))
	})

	t.Run("dir is private", func(t *testing.T) {
		t.Parallel()

		for _, dir := range []string{openDir, filepath.Join(base, "p", "ssh")} {
			require.NotEmpty(t, gitSSHCommandFor("linux", "", dir))

			fi, err := os.Stat(dir)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm(), dir)
		}
	})
}

func TestRestoreControlDir(t *testing.T) {
	t.Parallel()

	base := shortTempDir(t)
	dir := filepath.Join(base, "ssh")

	for _, cmd := range append([]string{"ssh -i /custom/key", sshCommandPrefix + dir + "/other"}, legacySSHCommands...) {
		restoreControlDir(cmd)
		assert.NoDirExists(t, dir, cmd)
	}

	restoreControlDir(sshCommandPrefix + dir + "/%C")
	assert.DirExists(t, dir)
}

func TestGitConfigSSHCommand(t *testing.T) {
	setupEnv := func(t *testing.T, termuxVersion string) string {
		t.Helper()

		home := shortTempDir(t)
		t.Setenv("HOME", home)
		t.Setenv("GOPASS_HOMEDIR", home)
		t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "empty-gitconfig"))
		t.Setenv("GIT_CONFIG_SYSTEM", filepath.Join(home, "empty-sysconfig"))
		t.Setenv("TERMUX_VERSION", termuxVersion)

		return sshCommandPrefix + filepath.Join(home, ".cache", "gopass", "ssh") + "/%C"
	}

	initRepo := func(t *testing.T, baseDir string) *Git {
		t.Helper()

		gitdir := filepath.Join(baseDir, "git")
		require.NoError(t, os.Mkdir(gitdir, 0o755))

		ctx := config.NewContextInMemory()
		ctx = ctxutil.WithAlwaysYes(ctx, true)

		buf := &bytes.Buffer{}
		prevOut := out.Stdout
		out.Stdout = buf
		t.Cleanup(func() {
			out.Stdout = prevOut
		})

		git, err := Init(ctx, gitdir, "Dead Beef", "dead.beef@example.org")
		require.NoError(t, err)

		return git
	}

	t.Run("sets private ControlPath and preserves user override", func(t *testing.T) {
		wantCmd := setupEnv(t, "")
		git := initRepo(t, t.TempDir())
		ctx := config.NewContextInMemory()

		got, err := git.ConfigGet(ctx, "core.sshCommand")
		require.NoError(t, err)
		assert.Equal(t, wantCmd, got)

		const customCmd = "ssh -i /custom/key"
		require.NoError(t, git.ConfigSet(ctx, "core.sshCommand", customCmd))
		require.NoError(t, git.InitConfig(ctx, "Dead Beef", "dead.beef@example.org"))

		got, err = git.ConfigGet(ctx, "core.sshCommand")
		require.NoError(t, err)
		assert.Equal(t, customCmd, got)
	})

	t.Run("replaces earlier defaults", func(t *testing.T) {
		wantCmd := setupEnv(t, "")
		git := initRepo(t, t.TempDir())
		ctx := config.NewContextInMemory()

		for _, legacy := range legacySSHCommands {
			require.NoError(t, git.ConfigSet(ctx, "core.sshCommand", legacy))
			git.fixSSHCommand(ctx, false)

			got, err := git.ConfigGet(ctx, "core.sshCommand")
			require.NoError(t, err)
			assert.Equal(t, wantCmd, got)
		}
	})

	t.Run("drops earlier defaults without a private directory", func(t *testing.T) {
		setupEnv(t, "0.118.0")
		git := initRepo(t, t.TempDir())
		ctx := config.NewContextInMemory()

		require.NoError(t, git.ConfigSet(ctx, "core.sshCommand", legacySSHCommands[0]))
		git.fixSSHCommand(ctx, false)

		got, err := git.ConfigGet(ctx, "core.sshCommand")
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("sets an unset command only on request", func(t *testing.T) {
		wantCmd := setupEnv(t, "")
		git := initRepo(t, t.TempDir())
		ctx := config.NewContextInMemory()

		require.NoError(t, git.cfg.UnsetLocal("core.sshCommand"))
		git.cfg.Reload()
		git.fixSSHCommand(ctx, false)

		got, err := git.ConfigGet(ctx, "core.sshCommand")
		require.NoError(t, err)
		assert.Empty(t, got)

		git.fixSSHCommand(ctx, true)

		got, err = git.ConfigGet(ctx, "core.sshCommand")
		require.NoError(t, err)
		assert.Equal(t, wantCmd, got)
	})

	t.Run("skips sshCommand on Termux", func(t *testing.T) {
		setupEnv(t, "0.118.0")
		git := initRepo(t, t.TempDir())
		ctx := config.NewContextInMemory()

		got, err := git.ConfigGet(ctx, "core.sshCommand")
		require.NoError(t, err)
		assert.Empty(t, got)
	})
}
