package action

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/blang/semver/v4"
	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func TestMounts(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
		stdout = os.Stdout
	}()

	t.Run("print mounts", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.MountsPrint(ctx, gptest.CliCtx(ctx, t)))
		assert.Equal(t, "No mounts\n", buf.String())
	})

	t.Run("print mounts long without sub-mounts", func(t *testing.T) {
		defer buf.Reset()
		origNoColor := color.NoColor
		color.NoColor = true
		defer func() { color.NoColor = origNoColor }()

		require.NoError(t, act.MountsPrint(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"long": "true"})))
		assert.Equal(t, "gopass ("+u.StoreDir("")+") [storage: fs, crypto: plain, recipients: 1]\n\n", buf.String())
	})

	t.Run("complete mounts", func(t *testing.T) {
		defer buf.Reset()
		act.MountsComplete(ctx, gptest.CliCtx(ctx, t))
		assert.Empty(t, buf.String())
	})

	t.Run("remove no non-existing mount", func(t *testing.T) {
		defer buf.Reset()
		require.Error(t, act.MountRemove(ctx, gptest.CliCtx(ctx, t)))
	})

	t.Run("remove non-existing mount", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.MountRemove(ctx, gptest.CliCtx(ctx, t, "foo")))
	})

	t.Run("add non-existing mount", func(t *testing.T) {
		defer buf.Reset()
		require.Error(t, act.MountAdd(ctx, gptest.CliCtx(ctx, t, "foo", filepath.Join(u.Dir, "mount1"))))
	})

	t.Run("add some mounts", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, u.InitStore("mount1"))
		require.NoError(t, u.InitStore("mount2"))
		require.NoError(t, act.Store.AddMount(ctx, "mount1", u.StoreDir("mount1")))
		require.NoError(t, act.Store.AddMount(ctx, "mount2", u.StoreDir("mount2")))
	})

	t.Run("print mounts", func(t *testing.T) {
		defer buf.Reset()
		origNoColor := color.NoColor
		color.NoColor = false
		defer func() { color.NoColor = origNoColor }()

		require.NoError(t, act.MountsPrint(ctx, gptest.CliCtx(ctx, t)))
		got := buf.String()
		assert.NotContains(t, got, "[32m", "must not leak broken ANSI green sequence")
		assert.NotContains(t, strings.ReplaceAll(got, "\x1b[", ""), "[0m", "must not leak bare ANSI reset sequence")
		assert.Contains(t, got, "gopass ("+u.StoreDir("")+")")
		assert.Contains(t, got, "mount1 ("+u.StoreDir("mount1")+")")
		assert.Contains(t, got, "mount2 ("+u.StoreDir("mount2")+")")
	})

	t.Run("print mounts long", func(t *testing.T) {
		defer buf.Reset()
		origNoColor := color.NoColor
		color.NoColor = true
		defer func() { color.NoColor = origNoColor }()

		require.NoError(t, act.Store.AddRecipient(ctx, "mount2", "000000000000000000000000FEEDBEEF"))
		buf.Reset()

		require.NoError(t, act.MountsPrint(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"long": "true"})))
		want := "gopass (" + u.StoreDir("") + ") [storage: fs, crypto: plain, recipients: 1]\n" +
			"├── mount1 (" + u.StoreDir("mount1") + ") [storage: fs, crypto: plain, recipients: 1]\n" +
			"└── mount2 (" + u.StoreDir("mount2") + ") [storage: fs, crypto: plain, recipients: 2]\n\n"
		assert.Equal(t, want, buf.String())
	})

	t.Run("reject invalid mount aliases", func(t *testing.T) {
		defer buf.Reset()
		for _, bad := range []string{"..", "<root>", "a//b", "-bad", "a\\b"} {
			require.Error(t, act.MountAdd(ctx, gptest.CliCtx(ctx, t, bad, u.StoreDir("mount1"))), "alias=%s", bad)
		}
	})
}

func TestMountRemoveFailure(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("cannot make the config file unwritable")
	}

	u := gptest.NewUnitTester(t)

	cfgDir := t.TempDir()
	cfgFile := filepath.Join(cfgDir, "gopass.cfg")
	t.Setenv("GOPASS_CONFIG", cfgFile)
	t.Setenv("GOPASS_CONFIG_NO_MIGRATE", "true")

	cfg := config.New()
	ctx := ctxutil.WithAlwaysYes(cfg.WithConfig(context.Background()), true)
	ctx = ctxutil.WithTerminal(ctx, false)
	require.NoError(t, cfg.SetPath(u.StoreDir("")))

	act, err := newAction(cfg, semver.Version{}, false)
	require.NoError(t, err)
	ctx = backend.WithCryptoBackend(ctx, backend.Plain)
	ctx = backend.WithStorageBackend(ctx, backend.GitFS)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
	}()

	require.NoError(t, u.InitStore("mount1"))
	require.NoError(t, act.Store.AddMount(ctx, "mount1", u.StoreDir("mount1")))

	// make the config unwritable so that removing the mount from it fails
	require.NoError(t, os.Chmod(cfgFile, 0o400))
	require.NoError(t, os.Chmod(cfgDir, 0o500))
	defer func() { _ = os.Chmod(cfgDir, 0o700) }()

	err = act.MountRemove(ctx, gptest.CliCtx(ctx, t, "mount1"))
	require.Error(t, err)
	var ec cli.ExitCoder
	require.ErrorAs(t, err, &ec)
	assert.Equal(t, exit.Mount, ec.ExitCode())
	assert.NotContains(t, buf.String(), "umounted")
}
