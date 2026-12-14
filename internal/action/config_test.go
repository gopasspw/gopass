package action

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
		"create.default-username":         false,
	} {
		assert.Equal(t, want, isUserConfigKey(key), key)
	}
}
