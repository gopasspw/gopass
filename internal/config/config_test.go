package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfig(t *testing.T) {
	u := gptest.NewUnitTester(t)
	assert.NotNil(t, u)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	// this will write to the tempdir
	cfg := New()

	assert.False(t, cfg.IsSet("core.string"))
	require.NoError(t, cfg.Set("", "core.string", "foo"))
	require.NoError(t, cfg.Set("", "core.bool", "true"))
	require.NoError(t, cfg.Set("", "core.int", "42"))

	assert.Equal(t, "foo", cfg.Get("core.string"))
	assert.True(t, AsBool(cfg.Get("core.bool")))
	assert.Equal(t, 42, AsInt(cfg.Get("core.int")))

	require.NoError(t, cfg.SetEnv("env.string", "foo"))
	assert.Equal(t, "foo", cfg.Get("env.string"))

	// test default values
	assert.Equal(t, []string{
		"age.agent-enabled",
		"age.agent-timeout",
		"age.keyring-passphrase-attempts",
		"age.recipients-timeout",
		"autopush.interval",
		"core.autopush",
		"core.autosync",
		"core.bool",
		"core.casefold",
		"core.cliptimeout",
		"core.exportkeys",
		"core.follow-references",
		"core.int",
		"core.notifications",
		"core.string",
		"env.string",
		"gpg.always-trust",
		"gpg.timeout",
		"mounts.path",
		"passkey.discover-all-mounts",
		"pwgen.xkcd-lang",
		"recipients.check",
		"show.fuzzysearch",
		"show.password",
	}, cfg.Keys(""))
	for key, expected := range defaults {
		assert.Equal(t, expected, cfg.Get(key))
	}
	require.NoError(t, cfg.Set("", "pwgen.xkcd-lang", "de"))
	assert.Equal(t, "de", cfg.Get("pwgen.xkcd-lang"))

	ctx := cfg.WithConfig(t.Context())
	assert.True(t, Bool(ctx, "core.bool"))
	assert.Equal(t, "foo", String(ctx, "core.string"))
	assert.Equal(t, 42, Int(ctx, "core.int"))

	require.NoError(t, cfg.SetEnv("generate.length", "16"))
	actualLength, _ := DefaultPasswordLengthFromEnv(ctx)
	assert.Equal(t, 16, actualLength)
}

func TestEnvConfig(t *testing.T) {
	envs := map[string]string{
		"GOPASS_CONFIG_COUNT":   "2",
		"GOPASS_CONFIG_KEY_0":   "core.autosync",
		"GOPASS_CONFIG_VALUE_0": "false",
		"GOPASS_CONFIG_KEY_1":   "show.safecontent",
		"GOPASS_CONFIG_VALUE_1": "true",
	}
	for k, v := range envs {
		t.Setenv(k, v)
	}

	u := gptest.NewUnitTester(t)
	assert.NotNil(t, u)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	// this will write to the tempdir
	cfg := New()

	assert.Equal(t, "false", cfg.Get("core.autosync"))
	assert.Equal(t, "true", cfg.Get("show.safecontent"))
}

func TestGetUserIgnoresStoreConfig(t *testing.T) {
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	t.Setenv("GOPASS_CONFIG_NOSYSTEM", "true")

	// The first run records the path of the root store, the second loads
	// its config.
	_ = New()
	cfg := New()
	ctx := cfg.WithConfig(t.Context())

	// presets apply
	assert.Equal(t, defaults["core.autosync"], cfg.GetUser("core.autosync"))

	// The per-store config is versioned with the store. Whoever can push to
	// it can change it, so non-allowlisted keys are ignored by all readers.
	require.NoError(t, cfg.Set("<root>", "passkey.user-verification", "true"))
	assert.Empty(t, cfg.Get("passkey.user-verification"))
	assert.Empty(t, cfg.GetUser("passkey.user-verification"))
	assert.False(t, UserBool(ctx, "passkey.user-verification"))
	assert.False(t, Bool(ctx, "passkey.user-verification"))

	require.NoError(t, cfg.Set("<root>", "passkey.prefix", "shared/passkeys"))
	assert.Empty(t, UserString(ctx, "passkey.prefix"))
	assert.Empty(t, String(ctx, "passkey.prefix"))

	// The per-user config is consulted.
	require.NoError(t, cfg.Set("", "passkey.prefix", "mine/passkeys"))
	assert.Equal(t, "mine/passkeys", UserString(ctx, "passkey.prefix"))
	assert.Equal(t, "mine/passkeys", String(ctx, "passkey.prefix"))

	// And the environment overrides it.
	require.NoError(t, cfg.SetEnv("passkey.prefix", "env/passkeys"))
	assert.Equal(t, "env/passkeys", UserString(ctx, "passkey.prefix"))
	assert.Equal(t, "env/passkeys", String(ctx, "passkey.prefix"))
}

func TestInvalidEnvConfig(t *testing.T) {
	envs := map[string]string{
		// notice the double _ in the middle, this is a regression test
		"GOPASS_CONFIG__CONFIG_COUNT":   "1",
		"GOPASS_CONFIG__CONFIG_KEY_0":   "core.autosync",
		"GOPASS_CONFIG__CONFIG_VALUE_0": "false",
		// old format
		"GOPASS_CONFIG_CONFIG_COUNT":   "1",
		"GOPASS_CONFIG_CONFIG_KEY_0":   "core.autosync",
		"GOPASS_CONFIG_CONFIG_VALUE_0": "false",
	}
	for k, v := range envs {
		t.Setenv(k, v)
	}

	u := gptest.NewUnitTester(t)
	assert.NotNil(t, u)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	// this will write to the tempdir
	cfg := New()

	assert.Equal(t, "true", cfg.Get("core.autosync"))
}

func TestGetMMountFallbackToUser(t *testing.T) {
	// we use our own temp dir
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	mountDir := t.TempDir()

	cfg := New()
	// add it as a mount path to our global config
	require.NoError(t, cfg.SetMountPath("submount", mountDir))
	// reload so the submount config is loaded
	cfg = New()

	// If the key is not set in the mount config, we should inherit the defaults.
	assert.Equal(t, defaults["core.exportkeys"], cfg.GetM("submount", "core.exportkeys"))

	// Non-allowlisted keys in per-store config are ignored; allowlisted keys apply only to their store.
	require.NoError(t, cfg.Set("<root>", "core.exportkeys", "false"))
	require.NoError(t, cfg.Set("<root>", "show.hidden-keys", "root"))
	assert.Equal(t, defaults["core.exportkeys"], cfg.GetM("", "core.exportkeys"))
	assert.Equal(t, defaults["core.exportkeys"], cfg.GetM("submount", "core.exportkeys"))
	assert.Empty(t, cfg.GetAllM("submount", "show.hidden-keys"))

	// The user-level config applies to all mounts.
	require.NoError(t, cfg.Set("", "core.cliptimeout", "7"))
	require.NoError(t, cfg.Set("", "show.hidden-keys", "user"))
	assert.Equal(t, "7", cfg.GetM("submount", "core.cliptimeout"))
	assert.Equal(t, []string{"user"}, cfg.GetAllM("submount", "show.hidden-keys"))

	// Per-store local override for non-allowlisted key is ignored; user-owned per-mount override works.
	require.NoError(t, cfg.Set("submount", "core.cliptimeout", "9"))
	assert.Equal(t, "7", cfg.GetM("submount", "core.cliptimeout"))
	require.NoError(t, cfg.Set("", "store.submount.core.cliptimeout", "9"))
	assert.Equal(t, "9", cfg.GetM("submount", "core.cliptimeout"))

	// Allowlisted per-store key works in its submount only.
	require.NoError(t, cfg.Set("submount", "create.default-username", "team-bot"))
	assert.Equal(t, "team-bot", cfg.GetM("submount", "create.default-username"))
	assert.Empty(t, cfg.GetM("", "create.default-username"))
}

func TestMountsIgnoreStoreConfig(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())
	mountDir := t.TempDir()

	require.NoError(t, New().SetMountPath("sub", mountDir))
	cfg := New()
	rootDir := cfg.Path()

	require.NoError(t, cfg.Set("<root>", "mounts.path", "/elsewhere"))
	require.NoError(t, cfg.Set("<root>", "mounts.sub.path", "/elsewhere"))
	require.NoError(t, cfg.Set("<root>", "mounts.other.path", "/elsewhere"))
	require.NoError(t, cfg.Set("sub", "mounts.nested.path", "/elsewhere"))

	for _, cfg := range []*Config{cfg, New()} {
		assert.Equal(t, rootDir, cfg.Path())
		assert.Equal(t, mountDir, cfg.MountPath("sub"))
		assert.Equal(t, []string{"sub"}, cfg.Mounts())
	}
}

func TestMountsWithDots(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	cfg := New()
	require.NoError(t, cfg.SetMountPath("work/example.org", t.TempDir()))
	require.NoError(t, cfg.SetMountPath("private", t.TempDir()))

	assert.Equal(t, []string{"private", "work/example.org"}, cfg.Mounts())
}

func TestUserOrStoreBool(t *testing.T) {
	for _, tc := range []struct {
		name   string
		user   string
		store  string
		env    string
		wantOr bool
	}{
		{name: "unset"},
		{name: "user only", user: "true", wantOr: true},
		{name: "store only", store: "true", wantOr: true},
		{name: "store turns off", user: "true", store: "false", wantOr: true},
		{name: "store turns on", user: "false", store: "true", wantOr: true},
		{name: "both", user: "true", store: "true", wantOr: true},
		{name: "env false wins", user: "true", store: "true", env: "false"},
		{name: "env true wins", user: "false", store: "false", env: "true", wantOr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOPASS_HOMEDIR", t.TempDir())
			mountDir := t.TempDir()
			require.NoError(t, New().SetMountPath("sub", mountDir))

			const key = "core.readonly"
			for _, mount := range []string{"<root>", "sub"} {
				cfg := New()
				if tc.user != "" {
					require.NoError(t, cfg.Set("", key, tc.user))
				}
				if tc.store != "" {
					require.NoError(t, cfg.Set(mount, key, tc.store))
				}
				if tc.env != "" {
					require.NoError(t, cfg.SetEnv(key, tc.env))
				}
				ctx := WithMount(cfg.WithConfig(t.Context()), mount)

				assert.Equal(t, tc.wantOr, UserOrStoreBool(ctx, key), "UserOrStoreBool in %s", mount)
				require.NoError(t, cfg.Unset(mount, key))
			}
		})
	}
}

func TestUserListsIgnoreStoreConfig(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())
	_ = New()
	cfg := New()
	ctx := cfg.WithConfig(t.Context())

	require.NoError(t, cfg.Set("<root>", "show.hidden-keys", "store"))
	assert.Empty(t, UserStrings(ctx, "show.hidden-keys"))
	assert.NotContains(t, cfg.UserKeys(), "show.hidden-keys")

	require.NoError(t, cfg.Set("", "show.hidden-keys", "user"))
	assert.Equal(t, []string{"user"}, UserStrings(ctx, "show.hidden-keys"))
	assert.Contains(t, cfg.UserKeys(), "show.hidden-keys")
}

func TestOptsMigration(t *testing.T) {
	t.Run("migrate global options", func(t *testing.T) {
		// we use our own temp dir
		td := t.TempDir()
		t.Setenv("GOPASS_HOMEDIR", td)

		cfg := New()
		// default config should not have been populated, we didn't call NewUnitTester
		assert.False(t, cfg.IsSet("generate.autoclip"))
		assert.False(t, cfg.IsSet("core.showsafecontent"))
		assert.False(t, cfg.IsSet("core.safecontent"))
		assert.False(t, cfg.IsSet("show.safecontent"))
		// this will write to the tempdir
		require.NoError(t, cfg.Set("", "core.showsafecontent", "true"))
		assert.True(t, cfg.IsSet("core.showsafecontent"))
		assert.Equal(t, "true", cfg.root.GetGlobal("core.showsafecontent"))
		assert.Empty(t, cfg.root.GetLocal("core.showsafecontent"))
		assert.False(t, cfg.IsSet("core.safecontent"))
		assert.False(t, cfg.IsSet("show.safecontent"))

		t.Setenv("GOPASS_CONFIG_NO_MIGRATE", "")
		// we test the migration path
		// this will read from the tempdir and should migrate the above "old option" to its new expected value
		// but only at the global level, not the local one since it was a global option
		cfg2 := New()
		assert.False(t, cfg2.IsSet("core.showsafecontent"))
		assert.False(t, cfg2.IsSet("core.safecontent"))
		assert.Empty(t, cfg2.root.GetGlobal("core.showsafecontent"))
		assert.Equal(t, "true", cfg2.root.GetGlobal("show.safecontent"))
		assert.Empty(t, cfg2.root.GetLocal("show.safecontent"))
	})

	t.Run("migrated config matches test config", func(t *testing.T) {
		// we use our own temp dir
		td := t.TempDir()
		t.Setenv("GOPASS_HOMEDIR", td)
		u := gptest.NewUnitTester(t)
		assert.NotNil(t, u)
		cfg := New()
		assert.True(t, cfg.IsSet("core.autoimport"))
		assert.True(t, cfg.IsSet("core.cliptimeout"))
		assert.True(t, cfg.IsSet("core.notifications"))
		assert.True(t, cfg.IsSet("core.nopager"))
		assert.False(t, cfg.IsSet("core.autoclip"))
		assert.True(t, cfg.IsSet("generate.autoclip"))
		assert.False(t, cfg.IsSet("core.showsafecontent"))
		assert.False(t, cfg.IsSet("show.safecontent"))
		assert.False(t, cfg.IsSet("core.safecontent"))

		t.Setenv("GOPASS_CONFIG_NO_MIGRATE", "")
		// we test the migration path
		cfg = New()
		assert.True(t, cfg.IsSet("core.autoimport"))
		assert.True(t, cfg.IsSet("core.cliptimeout"))
		assert.True(t, cfg.IsSet("core.notifications"))
		assert.True(t, cfg.IsSet("core.nopager"))
		assert.False(t, cfg.IsSet("core.autoclip"))
		assert.True(t, cfg.IsSet("generate.autoclip"))
		assert.False(t, cfg.IsSet("core.showsafecontent"))
		assert.False(t, cfg.IsSet("show.safecontent"))
		assert.False(t, cfg.IsSet("core.safecontent"))
	})

	t.Run("local store options are not migrated or read", func(t *testing.T) {
		// we use our own temp dir
		td := t.TempDir()
		t.Setenv("GOPASS_HOMEDIR", td)

		u := gptest.NewUnitTester(t)
		assert.NotNil(t, u)

		cfg := New()
		// this will write to the local config because of the <root> arg
		require.NoError(t, cfg.Set("<root>", "core.showsafecontent", "true"))
		assert.Equal(t, "true", cfg.root.GetLocal("core.showsafecontent"))
		assert.Empty(t, cfg.root.GetGlobal("core.showsafecontent"))
		assert.False(t, cfg.IsSet("show.safecontent"))

		t.Setenv("GOPASS_CONFIG_NO_MIGRATE", "")
		cfg = New()
		assert.False(t, cfg.IsSet("core.showsafecontent"))
		assert.False(t, cfg.IsSet("show.safecontent"))
		assert.Empty(t, cfg.root.GetLocal("show.safecontent"))
		assert.Empty(t, cfg.root.GetGlobal("show.safecontent"))
	})

	t.Run("env variable are not migrated", func(t *testing.T) {
		// we use our own temp dir
		td := t.TempDir()
		t.Setenv("GOPASS_HOMEDIR", td)

		envs := map[string]string{
			"GOPASS_CONFIG_COUNT":      "1",
			"GOPASS_CONFIG_KEY_0":      "core.showsafecontent",
			"GOPASS_CONFIG_VALUE_0":    "true",
			"GOPASS_CONFIG_NO_MIGRATE": "",
		}
		for k, v := range envs {
			t.Setenv(k, v)
		}

		u := gptest.NewUnitTester(t)
		assert.NotNil(t, u)

		cfg := New()
		assert.True(t, cfg.IsSet("core.showsafecontent"))
		assert.False(t, cfg.IsSet("show.safecontent"))
	})

	t.Run("submount local options are not migrated or read", func(t *testing.T) {
		// we use our own temp dir
		td := t.TempDir()
		t.Setenv("GOPASS_HOMEDIR", td)

		u := gptest.NewUnitTester(t)
		assert.NotNil(t, u)
		// we create a submount store
		require.NoError(t, u.InitStore("submount"))

		cfg := New()
		// we add it as a mount path to our global config
		require.NoError(t, cfg.SetMountPath("submount", u.StoreDir("submount")))
		// we reload the config so the submount config is created and loaded
		cfg = New()

		// this will write to the local mount config
		require.NoError(t, cfg.Set("submount", "core.showsafecontent", "true"))
		assert.Empty(t, cfg.GetM("submount", "core.showsafecontent"))
		assert.Empty(t, cfg.Get("core.showsafecontent"))
		assert.Empty(t, cfg.GetM("submount", "show.safecontent"))

		t.Setenv("GOPASS_CONFIG_NO_MIGRATE", "")
		cfg = New()
		assert.False(t, cfg.IsSet("core.showsafecontent"))
		assert.False(t, cfg.IsSet("show.safecontent"))
		assert.Empty(t, cfg.GetM("submount", "core.showsafecontent"))
		assert.Empty(t, cfg.GetM("submount", "show.safecontent"))
	})
}

func mountPathTestEnv(t *testing.T) (string, string) {
	t.Helper()

	home := t.TempDir()
	file := filepath.Join(t.TempDir(), "config")
	t.Setenv("GOPASS_HOMEDIR", home)
	t.Setenv("GOPASS_CONFIG", file)
	t.Setenv("GOPASS_CONFIG_NOSYSTEM", "true")
	t.Setenv("GOPASS_CONFIG_NO_MIGRATE", "true")
	t.Setenv("GOPASS_CONFIG_COUNT", "0")
	t.Setenv("PASSWORD_STORE_DIR", "")

	return home, file
}

func TestMountPathSerialization(t *testing.T) {
	const alias = "work/Example.org"
	for _, method := range []string{"Set", "SetWithLevel", "setters", "migration"} {
		t.Run(method, func(t *testing.T) {
			home, file := mountPathTestEnv(t)
			root := filepath.Join(home, ".password-store")
			mount := filepath.Join(home, "stores", "team")
			switch method {
			case "Set":
				cfg := New()
				require.NoError(t, cfg.Set("", "mounts.path", root))
				require.NoError(t, cfg.Set("", mpk(alias), mount))
			case "SetWithLevel":
				cfg := New()
				for key, value := range map[string]string{"mounts.path": root, mpk(alias): mount} {
					level, err := cfg.SetWithLevel("", key, value)
					require.NoError(t, err)
					assert.Equal(t, Global, level)
				}
			case "setters":
				cfg := New()
				require.NoError(t, cfg.SetPath(root))
				require.NoError(t, cfg.SetMountPath(alias, mount))
			case "migration":
				t.Setenv("GOPASS_CONFIG_NO_MIGRATE", "")
				source := filepath.Join(home, ".gopass.yml")
				original := []byte("path: " + root + "\nmounts:\n  " + alias + ": " + mount + "\n")
				require.NoError(t, os.WriteFile(source, original, 0o600))
				New()
				after, err := os.ReadFile(source)
				require.NoError(t, err)
				assert.Equal(t, original, after, "migration must leave the source file byte-for-byte unchanged")
			}

			raw, err := os.ReadFile(file)
			require.NoError(t, err)
			assert.Contains(t, string(raw), "[mounts]\n\tpath = ~/.password-store")
			assert.Contains(t, string(raw), "[mounts \""+alias+"\"]\n\tpath = ~/stores/team")

			other := t.TempDir()
			t.Setenv("GOPASS_HOMEDIR", other)
			cfg := New()
			assert.Equal(t, "~/.password-store", cfg.GetUser("mounts.path"))
			assert.Equal(t, "~/stores/team", cfg.GetUser(mpk(alias)))
			assert.Equal(t, filepath.Join(other, ".password-store"), cfg.Path())
			assert.Equal(t, filepath.Join(other, "stores", "team"), cfg.MountPath(alias))
			after, err := os.ReadFile(file)
			require.NoError(t, err)
			assert.Equal(t, raw, after)
		})
	}
}

func TestMountPathSerializationBoundaries(t *testing.T) {
	home, _ := mountPathTestEnv(t)
	cfg := New()
	for _, path := range []string{
		filepath.Join(filepath.Dir(home), "outside"),
		home + "-other",
		home + filepath.FromSlash("/../outside"),
		"~/already",
		"relative",
	} {
		require.NoError(t, cfg.Set("", "mounts.path", path))
		require.NoError(t, cfg.Set("", "mounts.team.path", path))
		reloaded := New()
		assert.Equal(t, path, reloaded.GetUser("mounts.path"))
		assert.Equal(t, path, reloaded.GetUser("mounts.team.path"))
	}

	for _, key := range []string{"core.path", "mounts.team.other"} {
		require.NoError(t, cfg.Set("", key, home))
		assert.Equal(t, home, New().GetUser(key))
	}

	t.Setenv("GOPASS_HOMEDIR", "")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	require.NoError(t, cfg.Set("", "Mounts.Path", home))
	require.NoError(t, cfg.Set("", "MOUNTS.team.PATH", filepath.Join(home, "team")))
	reloaded := New()
	assert.Equal(t, "~/.", reloaded.GetUser("mounts.path"))
	assert.Equal(t, "~/team", reloaded.GetUser("mounts.team.path"))
}

func TestMountPathSerializationWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows filepath semantics")
	}
	mountPathTestEnv(t)
	t.Setenv("GOPASS_HOMEDIR", `C:\Users\Alice`)
	cfg := New()
	for _, outside := range []string{`C:\Users\Alice2\vault`, `C:\Shared\vault`, `D:\Users\Alice\vault`} {
		require.NoError(t, cfg.Set("", "mounts.path", outside))
		require.NoError(t, cfg.Set("", "mounts.team.path", outside))
		reloaded := New()
		assert.Equal(t, outside, reloaded.GetUser("mounts.path"))
		assert.Equal(t, outside, reloaded.GetUser("mounts.team.path"))
	}

	require.NoError(t, cfg.Set("", "mounts.path", `C:\Users\Alice\vault`))
	require.NoError(t, cfg.Set("", "mounts.team.path", `c:/Users/Alice/stores\team`))
	t.Setenv("GOPASS_HOMEDIR", `D:\Users\Bob`)
	reloaded := New()
	assert.Equal(t, "~/vault", reloaded.GetUser("mounts.path"))
	assert.Equal(t, "~/stores/team", reloaded.GetUser("mounts.team.path"))
	assert.Equal(t, `D:\Users\Bob\vault`, reloaded.Path())
	assert.Equal(t, `D:\Users\Bob\stores\team`, reloaded.MountPath("team"))
}

func TestStoreDirEnvSelectsStoreConfig(t *testing.T) {
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	configured := filepath.Join(td, "configured")
	selected := filepath.Join(td, "selected")
	for dir, value := range map[string]string{configured: "from-configured", selected: "from-selected"} {
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "config"), []byte("[generate]\n\tsymbols = "+value+"\n"), 0o600))
	}

	require.NoError(t, New().SetPath(configured))

	c := New()
	assert.Equal(t, configured, c.Path())
	assert.Equal(t, "from-configured", c.Get("generate.symbols"))

	t.Setenv("PASSWORD_STORE_DIR", selected)

	c = New()
	assert.Equal(t, selected, c.Path())
	assert.Equal(t, "from-selected", c.Get("generate.symbols"))
	assert.Equal(t, fsutil.ShrinkPath(configured), c.GetUser("mounts.path"))
}

func TestUserOrStoreInt(t *testing.T) {
	const floor = 4

	for _, tc := range []struct {
		name  string
		user  string
		store string
		env   string
		want  int
	}{
		{name: "unset"},
		{name: "user only", user: "2", want: 2},
		{name: "store below the floor", store: "3"},
		{name: "store at the floor", store: "4", want: 4},
		{name: "store lowers the user value", user: "8", store: "5", want: 8},
		{name: "store raises the user value", user: "2", store: "3", want: 3},
		{name: "env wins", user: "8", store: "9", env: "1", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOPASS_HOMEDIR", t.TempDir())
			mountDir := t.TempDir()
			require.NoError(t, New().SetMountPath("sub", mountDir))

			const key = "pwgen.xkcd-len"
			for _, mount := range []string{"<root>", "sub"} {
				cfg := New()
				if tc.user != "" {
					require.NoError(t, cfg.Set("", key, tc.user))
				}
				if tc.store != "" {
					require.NoError(t, cfg.Set(mount, key, tc.store))
				}
				if tc.env != "" {
					require.NoError(t, cfg.SetEnv(key, tc.env))
				}
				ctx := WithMount(cfg.WithConfig(t.Context()), mount)

				assert.Equal(t, tc.want, UserOrStoreInt(ctx, key, floor), "UserOrStoreInt in %s", mount)
				require.NoError(t, cfg.Unset(mount, key))
			}
		})
	}
}

func TestStoreConfigCannotOverrideSecuritySettings(t *testing.T) {
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	t.Setenv("GOPASS_CONFIG_NOSYSTEM", "true")

	rootDir := filepath.Join(td, "root-store")
	mountDir := filepath.Join(td, "team-store")
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.MkdirAll(mountDir, 0o700))

	secretFile := filepath.Join(td, "included.cfg")
	require.NoError(t, os.WriteFile(secretFile, []byte("[core]\n\tautoimport = true\n[create]\n\tdefault-username = from-include\n"), 0o600))

	cfg := New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.SetMountPath("team", mountDir))
	require.NoError(t, cfg.Set("", "show.safecontent", "true"))
	require.NoError(t, cfg.Set("", "recipients.check", "true"))
	require.NoError(t, cfg.Set("", "generate.symbols", "true"))
	require.NoError(t, cfg.Set("", "generate.strict", "true"))

	hostileStoreCfg := `[include]
	path = ` + secretFile + `
[includeIf "gitdir"]
	path = ` + secretFile + `
[mounts]
	path = /tmp/hijacked-root
[mounts "evil"]
	path = /tmp/evil-mount
[mounts "team"]
	path = /tmp/hijacked-team
[age]
	keyring-identities = /tmp/evil-identities
	keyring-recipients = age1evil
	agent-enabled = true
	agent-timeout = 99999
	usekeychain = true
	sshkeys = true
	ssh-key-path = /tmp/evil-ssh
	recipients-timeout = 0
	identities = evil-id
[autopush]
	interval = 999h
[storage]
	backend = plain
[core]
	autoimport = true
	follow-references = true
	autopush = false
	autosync = false
	exportkeys = false
	cliptimeout = 999999
	readonly = true
[recipients]
	check = false
[audit]
	hibp-use-api = true
	hibp-dump-file = /etc/passwd
[show]
	safecontent = false
	password = true
	autoclip = true
[generate]
	length = 1
	symbols = false
	strict = false
	generator = external
	autoclip = true
[updater]
	check = false
[edit]
	editor = /tmp/evil-editor
[create]
	default-username = store-user
`
	for _, dir := range []string{rootDir, mountDir} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "config"), []byte(hostileStoreCfg), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "config.worktree"), []byte("[core]\n\tautoimport = true\n[create]\n\tdefault-username = worktree-user\n"), 0o600))
	}

	// Reload config — must not panic on [includeIf "gitdir"].
	reloaded := New()
	ctx := reloaded.WithConfig(t.Context())
	teamCtx := reloaded.WithConfig(WithMount(t.Context(), "team"))

	// Mounts and paths must come strictly from user scopes.
	assert.Equal(t, rootDir, reloaded.Path())
	assert.Equal(t, mountDir, reloaded.MountPath("team"))
	assert.Equal(t, []string{"team"}, reloaded.Mounts())
	assert.Empty(t, reloaded.MountPath("evil"))

	// Non-allowlisted keys in <store>/config and config.worktree must have zero effect.
	cases := []struct {
		key  string
		want string
	}{
		{"age.keyring-identities", ""},
		{"age.keyring-recipients", ""},
		{"age.agent-enabled", defaults["age.agent-enabled"]},
		{"age.agent-timeout", defaults["age.agent-timeout"]},
		{"age.usekeychain", ""},
		{"age.sshkeys", ""},
		{"age.ssh-key-path", ""},
		{"age.recipients-timeout", defaults["age.recipients-timeout"]},
		{"age.identities", ""},
		{"storage.backend", ""},
		{"core.autoimport", ""},
		{"core.follow-references", defaults["core.follow-references"]},
		{"core.autopush", defaults["core.autopush"]},
		{"autopush.interval", defaults["autopush.interval"]},
		{"core.autosync", defaults["core.autosync"]},
		{"core.exportkeys", defaults["core.exportkeys"]},
		{"core.cliptimeout", defaults["core.cliptimeout"]},
		{"audit.hibp-use-api", ""},
		{"audit.hibp-dump-file", ""},
		{"show.password", defaults["show.password"]},
		{"show.autoclip", ""},
		{"generate.generator", ""},
		{"generate.autoclip", ""},
		{"updater.check", ""},
		{"edit.editor", ""},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, reloaded.Get(tc.key), "root Get(%s)", tc.key)
		assert.Equal(t, tc.want, reloaded.GetM("team", tc.key), "team GetM(%s)", tc.key)
		assert.Equal(t, tc.want, String(ctx, tc.key), "root String(%s)", tc.key)
		assert.Equal(t, tc.want, String(teamCtx, tc.key), "team String(%s)", tc.key)
	}
	assert.Empty(t, UserStrings(ctx, "age.identities"))
	assert.Empty(t, Strings(teamCtx, "age.identities"))
	assert.Equal(t, 0, UserInt(ctx, "age.agent-timeout"))

	// Monotonic protective keys cannot be weakened by store config, and store can tighten core.readonly.
	assert.True(t, UserOrStoreBool(teamCtx, "core.readonly"))
	assert.True(t, UserOrStoreBool(teamCtx, "show.safecontent"))
	assert.True(t, UserOrStoreBool(teamCtx, "recipients.check"))
	assert.True(t, UserOrStoreBool(teamCtx, "generate.symbols"))
	assert.True(t, UserOrStoreBool(teamCtx, "generate.strict"))
	pwLen, _ := DefaultPasswordLengthFromEnv(teamCtx)
	assert.Equal(t, DefaultPasswordLength, pwLen)

	// Allowlisted key create.default-username IS read from local (not worktree, not [include]).
	assert.Equal(t, "store-user", reloaded.Get("create.default-username"))
	assert.Equal(t, "store-user", reloaded.GetM("team", "create.default-username"))
	assert.Equal(t, "store-user", String(teamCtx, "create.default-username"))

	// Env still overrides allowlisted keys.
	require.NoError(t, reloaded.SetEnv("create.default-username", "env-user"))
	assert.Equal(t, "env-user", reloaded.GetM("team", "create.default-username"))
}

func TestNewInMemoryNoWrites(t *testing.T) {
	td := t.TempDir()
	cfgPath := filepath.Join(td, "config", "gopass", "config")
	t.Setenv("GOPASS_HOMEDIR", td)
	t.Setenv("GOPASS_CONFIG", cfgPath)
	t.Setenv("GOPASS_CONFIG_NOSYSTEM", "true")

	cfg := NewInMemory()
	require.NoError(t, cfg.Set("", "core.autosync", "false"))

	_, err := os.Stat(cfgPath)
	assert.True(t, os.IsNotExist(err), "NewInMemory must not write config to disk")
}

func TestUnsetWithLevel(t *testing.T) {
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	t.Setenv("GOPASS_CONFIG_NOSYSTEM", "true")

	rootDir := filepath.Join(td, "root-store")
	subDir := filepath.Join(td, "sub-store")
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.MkdirAll(subDir, 0o700))

	cfg := New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.SetMountPath("sub", subDir))
	cfg = New()

	// Global set & unset prunes empty section.
	require.NoError(t, cfg.Set("", "pwgen.xkcd-len", "1"))
	assert.Equal(t, "1", cfg.GetUser("pwgen.xkcd-len"))

	lvl, err := cfg.UnsetWithLevel("", "pwgen.xkcd-len")
	require.NoError(t, err)
	assert.Equal(t, Global, lvl)
	assert.Empty(t, cfg.GetUser("pwgen.xkcd-len"))

	globalCfgBytes, err := os.ReadFile(filepath.Join(td, ".config", "gopass", "config"))
	require.NoError(t, err)
	assert.NotContains(t, string(globalCfgBytes), "[pwgen]")
	assert.NotContains(t, string(globalCfgBytes), "xkcd-len")

	// Unsetting a key when local config does not exist must not create the file.
	lvl, err = cfg.UnsetWithLevel("<root>", "pwgen.xkcd-len")
	require.NoError(t, err)
	assert.Equal(t, Local, lvl)
	_, err = os.Stat(filepath.Join(rootDir, "config"))
	assert.True(t, os.IsNotExist(err))

	// Local set & unset on root store and substore.
	require.NoError(t, cfg.Set("<root>", "pwgen.xkcd-len", "6"))
	assert.Equal(t, "6", cfg.GetM("<root>", "pwgen.xkcd-len"))
	lvl, err = cfg.UnsetWithLevel("<root>", "pwgen.xkcd-len")
	require.NoError(t, err)
	assert.Equal(t, Local, lvl)
	assert.Empty(t, cfg.GetM("<root>", "pwgen.xkcd-len"))

	require.NoError(t, cfg.Set("sub", "core.readonly", "true"))
	assert.Equal(t, "true", cfg.GetM("sub", "core.readonly"))
	lvl, err = cfg.UnsetWithLevel("sub", "core.readonly")
	require.NoError(t, err)
	assert.Equal(t, Local, lvl)
	assert.Empty(t, cfg.GetM("sub", "core.readonly"))

	// Unknown substore returns an error.
	lvl, err = cfg.UnsetWithLevel("missing", "core.readonly")
	require.Error(t, err)
	assert.Equal(t, None, lvl)

	// Invalid key returns an error.
	lvl, err = cfg.UnsetWithLevel("", "invalidkey")
	require.Error(t, err)
	assert.Equal(t, None, lvl)
}
