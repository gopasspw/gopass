//go:build !windows

package appdir

import (
	"testing"

	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
)

func TestUserConfig(t *testing.T) {
	ov := gptest.UnsetVars("GOPASS_HOMEDIR", "XDG_CONFIG_HOME", "HOME")
	defer ov()

	t.Run("gopass homedir", func(t *testing.T) {
		t.Setenv("GOPASS_HOMEDIR", "/foo/bar")
		assert.Equal(t, "/foo/bar/.config/gopass", UserConfig())
	})

	t.Run("xdg_config_home", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "/foo/baz/myconfig")
		assert.Equal(t, "/foo/baz/myconfig/gopass", UserConfig())
	})

	t.Run("default", func(t *testing.T) {
		t.Setenv("HOME", "/home/gopass")
		assert.Equal(t, "/home/gopass/.config/gopass", UserConfig())
	})
}

func TestUserCache(t *testing.T) {
	ov := gptest.UnsetVars("GOPASS_HOMEDIR", "XDG_CACHE_HOME", "HOME")
	defer ov()

	t.Run("gopass homedir", func(t *testing.T) {
		t.Setenv("GOPASS_HOMEDIR", "/foo/bar")
		assert.Equal(t, "/foo/bar/.cache/gopass", UserCache())
	})

	t.Run("xdg_cache_home", func(t *testing.T) {
		t.Setenv("XDG_CACHE_HOME", "/foo/baz/mycache")
		assert.Equal(t, "/foo/baz/mycache/gopass", UserCache())
	})

	t.Run("default", func(t *testing.T) {
		t.Setenv("HOME", "/home/gopass")
		assert.Equal(t, "/home/gopass/.cache/gopass", UserCache())
	})
}

func TestUserData(t *testing.T) {
	ov := gptest.UnsetVars("GOPASS_HOMEDIR", "XDG_DATA_HOME", "HOME")
	defer ov()

	t.Run("gopass homedir", func(t *testing.T) {
		t.Setenv("GOPASS_HOMEDIR", "/foo/bar")
		assert.Equal(t, "/foo/bar/.local/share/gopass", UserData())
	})

	t.Run("xdg_data_home", func(t *testing.T) {
		t.Setenv("XDG_DATA_HOME", "/foo/baz/mydata")
		assert.Equal(t, "/foo/baz/mydata/gopass", UserData())
	})

	t.Run("default", func(t *testing.T) {
		t.Setenv("HOME", "/home/gopass")
		assert.Equal(t, "/home/gopass/.local/share/gopass", UserData())
	})
}

func TestRelativeXDGDirsAreIgnored(t *testing.T) {
	ov := gptest.UnsetVars("GOPASS_HOMEDIR")
	defer ov()

	t.Setenv("HOME", "/home/gopass")

	for _, tc := range []struct {
		env  string
		fn   func() string
		want string
	}{
		{env: "XDG_CONFIG_HOME", fn: UserConfig, want: "/home/gopass/.config/gopass"},
		{env: "XDG_CACHE_HOME", fn: UserCache, want: "/home/gopass/.cache/gopass"},
		{env: "XDG_DATA_HOME", fn: UserData, want: "/home/gopass/.local/share/gopass"},
		{env: "XDG_RUNTIME_DIR", fn: UserRuntime, want: "/home/gopass/.run/gopass"},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Setenv(tc.env, "relative/dir")
			assert.Equal(t, tc.want, tc.fn(), "%s=relative/dir", tc.env)
		})
	}
}
