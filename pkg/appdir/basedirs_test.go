package appdir

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSetBaseDirsPrecedenceAndReset(t *testing.T) {
	t.Cleanup(ResetBaseDirs)

	homeDir := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", homeDir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(homeDir, "xdg-config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(homeDir, "xdg-data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(homeDir, "xdg-cache"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(homeDir, "xdg-run"))

	sandbox := t.TempDir()
	cfgDir := filepath.Join(sandbox, "config")
	dataDir := filepath.Join(sandbox, "data")
	cacheDir := filepath.Join(sandbox, "cache")
	runDir := filepath.Join(sandbox, "runtime")

	sep := string(filepath.Separator)
	require.NoError(t, SetBaseDirs(BaseDirs{
		Config:  cfgDir + sep + sep,
		Data:    dataDir + sep,
		Cache:   cacheDir,
		Runtime: filepath.Join(sandbox, "run..dir"),
	}))

	assert.Equal(t, cfgDir, UserConfig())
	assert.Equal(t, dataDir, UserData())
	assert.Equal(t, cacheDir, UserCache())
	assert.Equal(t, filepath.Join(sandbox, "run..dir"), UserRuntime())
	assert.Equal(t, homeDir, UserHome())

	// Partial override: unset fields fall back to GOPASS_HOMEDIR.
	require.NoError(t, SetBaseDirs(BaseDirs{
		Config:  cfgDir,
		Runtime: runDir,
	}))

	assert.Equal(t, cfgDir, UserConfig())
	assert.Equal(t, filepath.Join(homeDir, ".local", "share", "gopass"), UserData())
	assert.Equal(t, filepath.Join(homeDir, ".cache", "gopass"), UserCache())
	assert.Equal(t, runDir, UserRuntime())

	// ResetBaseDirs restores GOPASS_HOMEDIR behavior.
	ResetBaseDirs()

	assert.Equal(t, filepath.Join(homeDir, ".config", "gopass"), UserConfig())
	assert.Equal(t, filepath.Join(homeDir, ".local", "share", "gopass"), UserData())
	assert.Equal(t, filepath.Join(homeDir, ".cache", "gopass"), UserCache())
	assert.Equal(t, filepath.Join(homeDir, ".run"), UserRuntime())

	// Setting an empty BaseDirs struct also clears overrides.
	require.NoError(t, SetBaseDirs(BaseDirs{Config: cfgDir}))
	assert.Equal(t, cfgDir, UserConfig())
	require.NoError(t, SetBaseDirs(BaseDirs{}))
	assert.Equal(t, filepath.Join(homeDir, ".config", "gopass"), UserConfig())
}

func TestSetBaseDirsValidationFailsClosed(t *testing.T) {
	t.Cleanup(ResetBaseDirs)

	sandbox := t.TempDir()
	initial := BaseDirs{
		Config:  filepath.Join(sandbox, "cfg"),
		Data:    filepath.Join(sandbox, "data"),
		Cache:   filepath.Join(sandbox, "cache"),
		Runtime: filepath.Join(sandbox, "run"),
	}
	require.NoError(t, SetBaseDirs(initial))

	badPaths := []struct {
		name string
		path string
	}{
		{name: "relative", path: "relative/dir"},
		{name: "dot", path: "."},
		{name: "dotdot", path: ".."},
		{name: "relative dot slash", path: "./config"},
		{name: "traversal middle slash", path: sandbox + "/sub/../escape"},
		{name: "traversal end slash", path: sandbox + "/.."},
		{name: "traversal backslash", path: sandbox + `\sub\..\escape`},
		{name: "nul byte", path: filepath.Join(sandbox, "cfg") + "\x00evil"},
		{name: "newline", path: filepath.Join(sandbox, "cfg\nline2")},
		{name: "carriage return", path: filepath.Join(sandbox, "cfg\r")},
		{name: "tab", path: filepath.Join(sandbox, "cfg\t")},
		{name: "escape", path: filepath.Join(sandbox, "cfg\x1b[31m")},
		{name: "del", path: filepath.Join(sandbox, "cfg\x7f")},
	}

	for _, tc := range badPaths {
		t.Run("config/"+tc.name, func(t *testing.T) {
			err := SetBaseDirs(BaseDirs{
				Config:  tc.path,
				Data:    filepath.Join(sandbox, "new-data"),
				Cache:   filepath.Join(sandbox, "new-cache"),
				Runtime: filepath.Join(sandbox, "new-run"),
			})
			require.Error(t, err)
			assert.Equal(t, initial.Config, UserConfig())
			assert.Equal(t, initial.Data, UserData())
			assert.Equal(t, initial.Cache, UserCache())
			assert.Equal(t, initial.Runtime, UserRuntime())
		})

		t.Run("data/"+tc.name, func(t *testing.T) {
			err := SetBaseDirs(BaseDirs{
				Config: filepath.Join(sandbox, "new-cfg"),
				Data:   tc.path,
			})
			require.Error(t, err)
			assert.Equal(t, initial.Config, UserConfig())
			assert.Equal(t, initial.Data, UserData())
		})

		t.Run("cache/"+tc.name, func(t *testing.T) {
			err := SetBaseDirs(BaseDirs{
				Config: filepath.Join(sandbox, "new-cfg"),
				Cache:  tc.path,
			})
			require.Error(t, err)
			assert.Equal(t, initial.Cache, UserCache())
		})

		t.Run("runtime/"+tc.name, func(t *testing.T) {
			err := SetBaseDirs(BaseDirs{
				Config:  filepath.Join(sandbox, "new-cfg"),
				Runtime: tc.path,
			})
			require.Error(t, err)
			assert.Equal(t, initial.Runtime, UserRuntime())
		})
	}
}

func TestAppdirInstanceIsolation(t *testing.T) {
	t.Cleanup(ResetBaseDirs)

	homeDir := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", homeDir)

	other := New("otherapp")
	customCfg := filepath.Join(t.TempDir(), "other-cfg")
	require.NoError(t, other.SetBaseDirs(BaseDirs{Config: customCfg}))

	assert.Equal(t, customCfg, other.UserConfig())
	assert.Equal(t, filepath.Join(homeDir, ".config", "gopass"), UserConfig())
}

func TestSetBaseDirsConcurrent(t *testing.T) {
	a := New("concurrent-test")
	rootA := t.TempDir()
	rootB := t.TempDir()

	dirsA := BaseDirs{
		Config:  filepath.Join(rootA, "cfg"),
		Data:    filepath.Join(rootA, "data"),
		Cache:   filepath.Join(rootA, "cache"),
		Runtime: filepath.Join(rootA, "run"),
	}
	dirsB := BaseDirs{
		Config:  filepath.Join(rootB, "cfg"),
		Data:    filepath.Join(rootB, "data"),
		Cache:   filepath.Join(rootB, "cache"),
		Runtime: filepath.Join(rootB, "run"),
	}
	require.NoError(t, a.SetBaseDirs(dirsA))

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range 200 {
				switch i % 3 {
				case 0:
					_ = a.SetBaseDirs(dirsA)
				case 1:
					_ = a.SetBaseDirs(dirsB)
				default:
					_ = a.SetBaseDirs(BaseDirs{Config: "relative/invalid"})
				}
			}
		})
	}
	for range 8 {
		wg.Go(func() {
			for range 200 {
				cfg := a.UserConfig()
				data := a.UserData()
				cache := a.UserCache()
				run := a.UserRuntime()
				assert.True(t, cfg == dirsA.Config || cfg == dirsB.Config)
				assert.True(t, data == dirsA.Data || data == dirsB.Data)
				assert.True(t, cache == dirsA.Cache || cache == dirsB.Cache)
				assert.True(t, run == dirsA.Runtime || run == dirsB.Runtime)
			}
		})
	}
	wg.Wait()

	a.ResetBaseDirs()
}
