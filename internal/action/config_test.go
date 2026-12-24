package action

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func TestConfig(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithInteractive(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		stdout = os.Stdout
	}()

	t.Run("display config", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtx(ctx, t)
		require.NoError(t, act.Config(ctx, c))
		want := `age.agent-enabled = false
age.agent-timeout = 0
age.keyring-passphrase-attempts = 3
age.recipients-timeout = 108000
autopush.interval = 1m
core.autoimport = true
core.autopush = true
core.autosync = true
core.casefold = false
core.cliptimeout = 45
core.exportkeys = true
core.follow-references = false
core.nopager = true
core.notifications = true
generate.autoclip = true
gpg.always-trust = true
gpg.timeout = 60
`
		want += "mounts.path = " + fsutil.ShrinkPath(u.StoreDir("")) + "\n" +
			"passkey.discover-all-mounts = false\n" +
			"pwgen.xkcd-lang = en\n" +
			"recipients.check = true\n" +
			"show.fuzzysearch = true\n" +
			"show.password = false\n"
		assert.Equal(t, want, buf.String())
	})

	t.Run("set valid config value", func(t *testing.T) {
		defer buf.Reset()

		require.NoError(t, act.setConfigValue(ctx, "", "core.nopager", "true"))

		// should print accepted config value
		assert.Equal(t, "true", strings.TrimSpace(buf.String()), "action.setConfigValue")
	})

	t.Run("set invalid config value", func(t *testing.T) {
		defer buf.Reset()

		require.Error(t, act.setConfigValue(ctx, "", "foobar", "true"))
	})

	t.Run("print single config value", func(t *testing.T) {
		defer buf.Reset()

		act.printConfigValues(ctx, "", "core.nopager")

		want := "true"
		assert.Equal(t, want, strings.TrimSpace(buf.String()), "action.printConfigValues")
	})

	t.Run("print all config values", func(t *testing.T) {
		defer buf.Reset()

		act.printConfigValues(ctx, "")
		want := `age.agent-enabled = false
age.agent-timeout = 0
age.keyring-passphrase-attempts = 3
age.recipients-timeout = 108000
autopush.interval = 1m
core.autoimport = true
core.autopush = true
core.autosync = true
core.casefold = false
core.cliptimeout = 45
core.exportkeys = true
core.follow-references = false
core.nopager = true
core.notifications = true
generate.autoclip = true
gpg.always-trust = true
gpg.timeout = 60
`
		want += "mounts.path = " + fsutil.ShrinkPath(u.StoreDir("")) + "\n" +
			"passkey.discover-all-mounts = false\n" +
			"pwgen.xkcd-lang = en\n" +
			"recipients.check = true\n" +
			"show.fuzzysearch = true\n" +
			"show.password = false\n"

		assert.Equal(t, want, buf.String(), "action.printConfigValues")
	})

	t.Run("show autoimport value", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtx(ctx, t, "core.autoimport")
		require.NoError(t, act.Config(ctx, c))
		assert.Equal(t, "true", strings.TrimSpace(buf.String()))
	})

	t.Run("disable autoimport", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtx(ctx, t, "core.autoimport", "false")
		require.NoError(t, act.Config(ctx, c))
		assert.Equal(t, "false", strings.TrimSpace(buf.String()))
	})

	t.Run("complete config items", func(t *testing.T) {
		defer buf.Reset()

		act.ConfigComplete(ctx, gptest.CliCtx(ctx, t))
		want := `age.agent-enabled
age.agent-timeout
age.keyring-passphrase-attempts
age.recipients-timeout
autopush.interval
core.autoimport
core.autopush
core.autosync
core.casefold
core.cliptimeout
core.exportkeys
core.follow-references
core.nopager
core.notifications
generate.autoclip
gpg.always-trust
gpg.timeout
mounts.path
passkey.discover-all-mounts
pwgen.xkcd-lang
recipients.check
show.fuzzysearch
show.password
`
		assert.Equal(t, want, buf.String())
	})

	t.Run("set autoimport to invalid value", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtx(ctx, t, "autoimport", "false", "42")
		require.Error(t, act.Config(ctx, c))
	})

	t.Run("passkey settings must be per-user", func(t *testing.T) {
		defer buf.Reset()

		// Git config keys are case-insensitive, including the section name.
		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"store": "<root>"}, "Passkey.Prefix", "shared/passkeys")
		require.ErrorContains(t, act.Config(ctx, c), "must be set in the per-user config (without --store)")
		assert.Empty(t, buf.String())
		assert.Empty(t, act.cfg.GetM("<root>", "passkey.prefix"))

		c = gptest.CliCtx(ctx, t, "passkey.prefix", "personal/passkeys")
		require.NoError(t, act.Config(ctx, c))
		assert.Equal(t, "personal/passkeys", act.cfg.GetUser("passkey.prefix"))
	})

	t.Run("display only effective passkey settings", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.cfg.Set("<root>", "passkey.prefix", "shared/passkeys"))
		require.NoError(t, act.cfg.Set("<root>", "passkey.signcount", "true"))

		c := gptest.CliCtx(ctx, t, "passkey.prefix", "mine/passkeys")
		require.NoError(t, act.Config(ctx, c))
		assert.Equal(t, "mine/passkeys\n", buf.String(), "setting confirmation")

		for _, flags := range []map[string]string{nil, {"store": "<root>"}} {
			buf.Reset()
			c = gptest.CliCtxWithFlags(ctx, t, flags, "Passkey.Prefix")
			require.NoError(t, act.Config(ctx, c))
			assert.Equal(t, "mine/passkeys\n", buf.String(), "single-key lookup")

			buf.Reset()
			c = gptest.CliCtxWithFlags(ctx, t, flags, "passkey.signcount")
			require.NoError(t, act.Config(ctx, c))
			assert.Empty(t, buf.String(), "ignore local-only keys")

			buf.Reset()
			c = gptest.CliCtxWithFlags(ctx, t, flags)
			require.NoError(t, act.Config(ctx, c))
			assert.Contains(t, buf.String(), "passkey.prefix = mine/passkeys")
			assert.NotContains(t, buf.String(), "passkey.signcount")
			assert.NotContains(t, buf.String(), "shared/passkeys")
		}
	})

	t.Run("edit.editor must be per-user", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtxWithFlags(ctx, t, map[string]string{"store": "<root>"}, "Edit.Editor", "nano")
		require.ErrorContains(t, act.Config(ctx, c), "must be set in the per-user config (without --store)")
		assert.Empty(t, buf.String())
		assert.Empty(t, act.cfg.GetM("<root>", "edit.editor"))

		c = gptest.CliCtx(ctx, t, "edit.editor", "vim")
		require.NoError(t, act.Config(ctx, c))
		assert.Equal(t, "vim", act.cfg.GetUser("edit.editor"))
		assert.Equal(t, "vim\n", buf.String())

		require.NoError(t, act.cfg.Set("<root>", "edit.editor", "nano"))
		for _, flags := range []map[string]string{nil, {"store": "<root>"}} {
			buf.Reset()
			c = gptest.CliCtxWithFlags(ctx, t, flags, "Edit.Editor")
			require.NoError(t, act.Config(ctx, c))
			assert.Equal(t, "vim\n", buf.String())

			buf.Reset()
			c = gptest.CliCtxWithFlags(ctx, t, flags)
			require.NoError(t, act.Config(ctx, c))
			assert.Contains(t, buf.String(), "edit.editor = vim")
			assert.NotContains(t, buf.String(), "edit.editor = nano")
		}
	})

	t.Run("unset via --unset flag", func(t *testing.T) {
		defer buf.Reset()

		c := gptest.CliCtx(ctx, t, "pwgen.xkcd-len", "1")
		require.NoError(t, act.Config(ctx, c))
		assert.Equal(t, "1", act.cfg.GetUser("pwgen.xkcd-len"))

		buf.Reset()
		c = gptest.CliCtxWithFlags(ctx, t, map[string]string{"unset": "true"}, "pwgen.xkcd-len")
		require.NoError(t, act.Config(ctx, c))
		assert.Empty(t, buf.String())
		assert.Empty(t, act.cfg.GetUser("pwgen.xkcd-len"))

		// Unsetting a key with a preset restores the preset value.
		require.NoError(t, act.Config(ctx, gptest.CliCtx(ctx, t, "core.autopush", "false")))
		assert.Equal(t, "false", act.cfg.GetUser("core.autopush"))
		buf.Reset()
		require.NoError(t, act.Config(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"unset": "true"}, "core.autopush")))
		assert.Equal(t, "true", act.cfg.GetUser("core.autopush"))

		// Invalid arg counts and invalid key name.
		require.Error(t, act.Config(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"unset": "true"})))
		require.Error(t, act.Config(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"unset": "true"}, "pwgen.xkcd-len", "1")))
		require.Error(t, act.Config(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"unset": "true"}, "invalidkey")))
	})
}

func TestConfigUnset(t *testing.T) {
	u := gptest.NewUnitTester(t)

	cfg := config.New()
	require.NoError(t, cfg.SetPath(u.StoreDir("")))
	cfg = config.New()

	ctx := cfg.WithConfig(t.Context())
	ctx = ctxutil.WithInteractive(ctx, false)
	ctx = backend.WithCryptoBackend(ctx, backend.Plain)
	ctx = backend.WithStorageBackend(ctx, backend.FS)

	act, err := newAction(cfg, semver.Version{}, false)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	ctx = out.WithWriter(ctx, buf, buf)

	runConfig := func(args ...string) error {
		app := &cli.Command{
			Name: "gopass",
			ExitErrHandler: func(_ context.Context, _ *cli.Command, _ error) {
			},
			Commands: act.GetCommands(),
		}

		return app.Run(ctx, append([]string{"gopass", "config"}, args...))
	}

	// User config via `gopass config unset <key>`.
	require.NoError(t, runConfig("pwgen.xkcd-len", "7"))
	assert.Equal(t, "7", act.cfg.GetUser("pwgen.xkcd-len"))

	buf.Reset()
	require.NoError(t, runConfig("unset", "pwgen.xkcd-len"))
	assert.Empty(t, buf.String())
	assert.Empty(t, act.cfg.GetUser("pwgen.xkcd-len"))

	globalCfgBytes, err := os.ReadFile(u.GPConfig())
	require.NoError(t, err)
	assert.NotContains(t, string(globalCfgBytes), "xkcd-len")

	// User config via `gopass config --unset <key>`.
	require.NoError(t, runConfig("pwgen.xkcd-len", "5"))
	assert.Equal(t, "5", act.cfg.GetUser("pwgen.xkcd-len"))
	require.NoError(t, runConfig("--unset", "pwgen.xkcd-len"))
	assert.Empty(t, act.cfg.GetUser("pwgen.xkcd-len"))

	// Unsetting a store key when <store>/config doesn't exist yet succeeds cleanly.
	require.NoError(t, runConfig("--store", "<root>", "--unset", "pwgen.xkcd-len"))

	// Store config via `--store <root> unset <key>`.
	require.NoError(t, runConfig("--store", "<root>", "pwgen.xkcd-len", "6"))
	assert.Equal(t, "6", act.cfg.GetM("<root>", "pwgen.xkcd-len"))
	require.NoError(t, runConfig("--store", "<root>", "unset", "pwgen.xkcd-len"))
	assert.Empty(t, act.cfg.GetM("<root>", "pwgen.xkcd-len"))

	storeCfgBytes, err := os.ReadFile(filepath.Join(u.StoreDir(""), "config"))
	require.NoError(t, err)
	assert.NotContains(t, string(storeCfgBytes), "xkcd-len")

	// Store config via `unset --store <root> <key>`.
	require.NoError(t, runConfig("--store", "<root>", "pwgen.xkcd-len", "6"))
	assert.Equal(t, "6", act.cfg.GetM("<root>", "pwgen.xkcd-len"))
	require.NoError(t, runConfig("unset", "--store", "<root>", "pwgen.xkcd-len"))
	assert.Empty(t, act.cfg.GetM("<root>", "pwgen.xkcd-len"))

	// Store config via `--store <root> --unset <key>`.
	require.NoError(t, runConfig("--store", "<root>", "pwgen.xkcd-len", "6"))
	require.NoError(t, runConfig("--store", "<root>", "--unset", "pwgen.xkcd-len"))
	assert.Empty(t, act.cfg.GetM("<root>", "pwgen.xkcd-len"))

	// Subcommand usage and validation errors.
	require.Error(t, runConfig("unset"))
	require.Error(t, runConfig("unset", "pwgen.xkcd-len", "1"))
	require.Error(t, runConfig("unset", "invalidkey"))
	require.Error(t, runConfig("unset", "--store", "nonexistent", "pwgen.xkcd-len"))
}

func TestIsUserConfigKey(t *testing.T) {
	for key, want := range map[string]bool{
		"Core.AutoImport":                 true,
		"core.cliptimeout":                true,
		"core.follow-references":          true,
		"cryptfs.substorage":              true,
		"age.keyring-recipients":          true,
		"age.plugins":                     true,
		"gpg.always-trust":                true,
		"templates.read-all-secrets":      true,
		"recipients.hash":                 true,
		"recipients.work.idfile":          true,
		"store.0123456789abcdef.storage":  true,
		"recipients.check":                false,
		"audit.hibp-use-api":              true,
		"domain-alias.real.com.insteadof": true,
		"gogit.allow-unsigned-commits":    true,
		"mounts.path":                     true,
		"mounts.work.path":                true,
		"core.readonly":                   false,
		"show.safecontent":                false,
		"storage.backend":                 true,
		"age.sshkeys":                     true,
		"gpg.timeout":                     true,
		"core.autosync":                   true,
		"autopush.interval":               true,
		"create.default-username":         false,
	} {
		assert.Equal(t, want, isUserConfigKey(key), key)
	}
}
