package tests

import (
	"strings"
	"testing"

	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBaseConfig(t *testing.T) {
	ts := newTester(t)
	defer ts.teardown()

	out, err := ts.run("config")
	require.NoError(t, err)

	wanted := `age.agent-enabled = false
age.agent-timeout = 0
age.keyring-passphrase-attempts = 3
age.recipients-timeout = 108000
autopush.interval = 1m
core.autopush = true
core.autosync = true
core.casefold = false
core.cliptimeout = 45
core.exportkeys = false
core.follow-references = false
core.notifications = true
gpg.always-trust = true
gpg.timeout = 60
`
	wanted += "mounts.path = " + ts.storeDir("root") + "\n" +
		`passkey.discover-all-mounts = false
pwgen.xkcd-lang = en
recipients.check = true
show.fuzzysearch = true
show.password = false`

	assert.Equal(t, wanted, out)

	invertables := []string{
		"core.autoimport",
		"show.safecontent",
	}

	for _, invert := range invertables {
		t.Run("invert "+invert, func(t *testing.T) {
			arg := "config " + invert + " false"
			out, err = ts.run(arg)
			require.NoError(t, err, "Running gopass "+arg)
			assert.Equal(t, "false", out, "Output of gopass "+arg)

			arg = "config " + invert
			out, err = ts.run(arg)
			require.NoError(t, err, "Running gopass "+arg)
			assert.Equal(t, "false", out, "Output of gopass "+arg)
		})
	}

	t.Run("cliptimeout", func(t *testing.T) {
		out, err = ts.run("config core.cliptimeout 120")
		require.NoError(t, err)
		assert.Equal(t, "120", out)

		out, err = ts.run("config core.cliptimeout")
		require.NoError(t, err)
		assert.Equal(t, "120", out)

		// Unset restores built-in default.
		out, err = ts.run("config --unset core.cliptimeout")
		require.NoError(t, err)
		assert.Empty(t, out)

		out, err = ts.run("config core.cliptimeout")
		require.NoError(t, err)
		assert.Equal(t, "45", out)
	})

	t.Run("unset custom key", func(t *testing.T) {
		out, err = ts.run("config pwgen.xkcd-len 1")
		require.NoError(t, err)
		assert.Equal(t, "1", out)

		out, err = ts.run("config --unset pwgen.xkcd-len")
		require.NoError(t, err)
		assert.Empty(t, out)

		out, err = ts.run("config pwgen.xkcd-len")
		require.NoError(t, err)
		assert.Empty(t, out)

		out, err = ts.run("config pwgen.xkcd-len 6")
		require.NoError(t, err)
		assert.Equal(t, "6", out)

		out, err = ts.run("config unset pwgen.xkcd-len")
		require.NoError(t, err)
		assert.Empty(t, out)

		out, err = ts.run("config pwgen.xkcd-len")
		require.NoError(t, err)
		assert.Empty(t, out)
	})
}

func TestMountConfig(t *testing.T) {
	ts := newTester(t)
	defer ts.teardown()

	// we add a mount:
	_, err := ts.run("init --store mnt/m1 --path " + ts.storeDir("m1") + " --storage=fs " + keyID)
	require.NoError(t, err)

	_, err = ts.run("config")
	require.NoError(t, err)

	wanted := `age.agent-enabled = false
age.agent-timeout = 0
age.keyring-passphrase-attempts = 3
age.recipients-timeout = 108000
autopush.interval = 1m
core.autopush = true
core.autosync = true
core.casefold = false
core.cliptimeout = 45
core.exportkeys = false
core.follow-references = false
core.notifications = true
gpg.always-trust = true
gpg.timeout = 60
`
	wanted += "mounts.mnt/m1.path = " + fsutil.ShrinkPath(ts.storeDir("m1")) + "\n"
	wanted += "mounts.path = " + ts.storeDir("root") + "\n"
	wanted += "passkey.discover-all-mounts = false\n"
	wanted += "pwgen.xkcd-lang = en\n"
	wanted += "recipients.check = true\n"
	wanted += "recipients.mnt/m1.hash = v2:83bd2701697e88e39a743d113837d9cbd79b3f4eb20e63d6ab6cc30e6b395df8\n"
	wanted += "recipients.mnt/m1.idfile = .gpg-id\n"
	wanted += "recipients.mnt/m1.pinned = AB919DBF9BF0DE74896397F282EBD945BE73F104\n"
	wanted += "show.fuzzysearch = true\n"
	wanted += "show.password = false\n"
	wanted += "store.mnt/m1.storage.backend = fs\n"

	out, err := ts.run("config")
	require.NoError(t, err)
	assert.Equal(t, strings.TrimSpace(wanted), out)
}
