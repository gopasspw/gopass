// Package config provides a way to manage the configuration of gopass.
// It handles the loading and saving of configuration files,
// as well as the management of environment variables.
package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/gopasspw/gitconfig"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/pkg/set"
)

const (
	DefaultPasswordLength = 24
	DefaultXKCDLength     = 4
)

var (
	envPrefix    = "GOPASS_CONFIG"
	systemConfig = "/etc/gopass/config"
)

type Level int

const (
	None Level = iota
	Env
	Worktree
	Local
	Global
	System
	Preset
)

func newGitconfig() *gitconfig.Configs {
	c := gitconfig.New()
	c.Name = "gopass"
	c.EnvPrefix = envPrefix
	c.GlobalConfig = os.Getenv("GOPASS_CONFIG")
	c.SystemConfig = systemConfig

	return c
}

var defaults = map[string]string{
	"age.agent-enabled":               "false",
	"age.agent-timeout":               "0",
	"age.keyring-passphrase-attempts": "3",
	"age.recipients-timeout":          "108000",
	"core.autopush":                   "true",
	"core.autosync":                   "true",
	"core.casefold":                   "false",
	"core.cliptimeout":                "45",
	"core.exportkeys":                 "true",
	"core.notifications":              "true",
	"core.follow-references":          "false",
	"gpg.timeout":                     "60",
	"pwgen.xkcd-lang":                 "en",
	"show.fuzzysearch":                "true",
	"show.password":                   "false",
}

// Config is a gopass config handler.
type Config struct {
	root *gitconfig.Configs
	cfgs map[string]*gitconfig.Configs
}

// migrationOpts is a list of config options that were used by gopass
// and need to be migrated to a new name, it maps old name -> new name
// the keys are used in our documentation test to spot legacy options
// that are still used in our codebase.
var migrationOpts = map[string]string{
	// migration done in v1.15.9
	"core.showsafecontent": "show.safecontent",
	"core.autoclip":        "generate.autoclip",
	"core.showautoclip":    "show.autoclip",
}

// New initializes a new gopass config. It will handle legacy configs as well and legacy option names, migrating
// them to their new location and names on a best effort basis. Any system level config or env variables options are
// not migrated.
func New() *Config {
	c := newWithOptions(false)
	// we only migrate options when we are allowed to write them
	c.migrateOptions(migrationOpts)

	return c
}

// NewInMemory initializes a new config that does not allow writes. For use in tests.
// This does not migrate legacy option names to their correct config section.
func NewInMemory() *Config {
	return newWithOptions(true)
}

// NewContextInMemory returns a context with a read-only config.
func NewContextInMemory() context.Context {
	return NewInMemory().WithConfig(context.Background())
}

func newWithOptions(noWrites bool) *Config {
	c := &Config{
		cfgs: make(map[string]*gitconfig.Configs, 42),
	}

	// if there is no per-user gitconfig we try to migrate
	// an existing config. But we will leave it around for
	// gopass fsck to (optionally) clean it up.
	if nm := os.Getenv("GOPASS_CONFIG_NO_MIGRATE"); !HasGlobalConfig() && nm == "" {
		if err := migrateConfigs(); err != nil {
			debug.Log("failed to migrate from old config: %s", err)
		}
	}

	// load the global config to get the root path
	c.root = newGitconfig().LoadAll("")
	c.root.NoWrites = noWrites

	rootPath := c.GetUser("mounts.path")
	if rootPath == "" {
		if err := c.SetPath(PwStoreDir("")); err != nil {
			debug.Log("failed to set path: %s", err)
		}
	}
	// load again, this might add a per-store config from the root store
	// expand ~ in rootPath before passing to LoadAll since the gitconfig
	// library does not perform tilde expansion
	if rootPath != "" || os.Getenv(storeDirEnv) != "" {
		c.root.LoadAll(c.Path())
	} else {
		c.root.LoadAll("")
	}
	c.root.NoWrites = noWrites

	if rootPath := c.GetUser("mounts.path"); rootPath == "" {
		if err := c.SetPath(PwStoreDir("")); err != nil {
			debug.Log("failed to set path: %s", err)
		}
	}

	// set global defaults
	c.root.Preset = gitconfig.NewFromMap(defaults)

	for _, m := range c.Mounts() {
		c.cfgs[m] = newGitconfig().LoadAll(c.MountPath(m))
		c.cfgs[m].NoWrites = noWrites
	}

	return c
}

// HasGlobalConfig returns true if there is an existing global config.
func HasGlobalConfig() bool {
	return newGitconfig().HasGlobalConfig()
}

// IsSet returns true if the key is set in the root config.
func (c *Config) IsSet(key string) bool {
	return c.root.IsSet(key)
}

// IsSetM returns true if the key is set in the mount or the root config if mount is empty.
func (c *Config) IsSetM(mount, key string) bool {
	if mount == "" || mount == "<root>" {
		return c.root.IsSet(key)
	}

	if cfg := c.cfgs[mount]; cfg != nil {
		return cfg.IsSet(key)
	}

	return false
}

// Get returns the given key from the root config.
func (c *Config) Get(key string) string {
	return c.root.Get(key)
}

// GetAll returns all values for the given key.
func (c *Config) GetAll(key string) []string {
	return c.root.GetAll(key)
}

// GetAllM returns all values for the given key, preferring the mount config over root.
// If the mount config has no values for the key, it falls back to the user-level config.
func (c *Config) GetAllM(mount, key string) []string {
	if mount == "" || mount == "<root>" {
		return c.root.GetAll(key)
	}

	if cfg := c.cfgs[mount]; cfg != nil {
		if v := cfg.GetAll(key); len(v) > 0 {
			return v
		}
	}

	return c.GetAllUser(key)
}

// GetGlobal returns the given key from the root global config.
// This is typically used to prevent a local config override of sensitive config items, e.g. used for integrity checks.
func (c *Config) GetGlobal(key string) string {
	return c.root.GetGlobal(key)
}

// userScopes are the config scopes only the user of this machine controls,
// in the order of their precedence.
var userScopes = []string{"env", "global", "system", "preset"}

// GetUser returns the given key from the configs only the user of this
// machine controls: the environment, the per-user (global) and the system
// config, and the presets. The per-store configs (local and worktree) are
// skipped. They live in the store and anyone who can push to its remote can
// change them. Use this for settings that must not be changed that way.
func (c *Config) GetUser(key string) string {
	v, _ := c.LookupUser(key)

	return v
}

// LookupUser is like GetUser but distinguishes an empty value from an unset key.
func (c *Config) LookupUser(key string) (string, bool) {
	for _, scope := range userScopes {
		if v, found := c.root.GetFrom(key, scope); found {
			return v, true
		}
	}

	return "", false
}

// GetAllUser is like GetUser but returns all values for the given key.
func (c *Config) GetAllUser(key string) []string {
	for _, scope := range userScopes {
		if cfg, ok := c.root.Scope(scope); ok {
			if vs, found := cfg.GetAll(key); found {
				return vs
			}
		}
	}

	return nil
}

// UserKeys returns all keys set in the configs GetUser reads.
func (c *Config) UserKeys() []string {
	var keys []string
	for _, scope := range userScopes {
		if cfg, ok := c.root.Scope(scope); ok {
			keys = append(keys, cfg.Keys()...)
		}
	}

	return set.Sorted(keys)
}

// GetM returns the given key from the mount or the root config if mount is empty.
func (c *Config) GetM(mount, key string) string {
	// env vars always win
	if sv, found := c.root.GetFrom(key, "env"); found && sv != "" {
		return sv
	}

	if mount == "" || mount == "<root>" {
		return c.root.Get(key)
	}

	if cfg := c.cfgs[mount]; cfg != nil {
		if v := cfg.Get(key); v != "" {
			return v
		}
	}

	// Sub-stores inherit the user-level settings and the defaults, but not the
	// per-store config of the root store: that one only applies to the root store.
	return c.GetUser(key)
}

// Set tries to set the key to the given value.
// The mount option is necessary to discern between
// the per-user (global) and possible per-directory (local)
// config files.
//
//   - If mount is empty the setting will be written to the per-user config (global)
//   - If mount has the special value "<root>" the setting will be written to the per-directory config of the root store (local)
//   - If mount has any other value we will attempt to write the setting to the per-directory config of this mount.
//   - If the mount point does not exist we will return nil.
func (c *Config) Set(mount, key, value string) error {
	_, err := c.SetWithLevel(mount, key, value)

	return err
}

// SetWithLevel is the same as Set, but it also returns the level at which the config was set.
// It currently only supports global and local configs.
func (c *Config) SetWithLevel(mount, key, value string) (Level, error) {
	if mount == "" {
		return Global, c.root.SetGlobal(key, value)
	}

	if mount == "<root>" {
		return Local, c.root.SetLocal(key, value)
	}

	if cfg, ok := c.cfgs[mount]; !ok {
		return None, fmt.Errorf("substore %q is not initialized or doesn't exist", mount)
	} else if cfg != nil {
		return Local, cfg.SetLocal(key, value)
	}

	return None, nil
}

// SetEnv overrides a key in the non-persistent layer.
func (c *Config) SetEnv(key, value string) error {
	return c.root.SetEnv(key, value)
}

// storeDirEnv names the environment variable that overrides the root store path.
const storeDirEnv = "PASSWORD_STORE_DIR"

// Path returns the root store path. Like all mounts it is only read from the
// user-level config, see GetUser, unless PASSWORD_STORE_DIR overrides it. The
// per-store config of the root store is loaded from the same directory.
func (c *Config) Path() string {
	if d := os.Getenv(storeDirEnv); d != "" {
		return fsutil.CleanPath(d)
	}

	return fsutil.CleanPath(c.GetUser("mounts.path"))
}

// MountPath returns the mount store path.
func (c *Config) MountPath(mountPoint string) string {
	return fsutil.CleanPath(c.GetUser(mpk(mountPoint)))
}

// SetPath is a shortcut to set the root store path.
func (c *Config) SetPath(path string) error {
	return c.Set("", "mounts.path", fsutil.ShrinkPath(path))
}

// SetMountPath is a shortcut to set a mount to a path.
func (c *Config) SetMountPath(mount, path string) error {
	return c.Set("", mpk(mount), fsutil.ShrinkPath(path))
}

// mpk for mountPathKey.
func mpk(mount string) string {
	return fmt.Sprintf("mounts.%s.path", mount)
}

// Mounts returns all mount points from the user-level config.
// Note: Any mounts in per-store configs are ignored.
func (c *Config) Mounts() []string {
	mounts := set.New[string]()
	for _, k := range c.UserKeys() {
		// mounts.<alias>.<key>, the alias may contain dots
		rest, ok := strings.CutPrefix(k, "mounts.")
		if !ok {
			continue
		}
		if i := strings.LastIndex(rest, "."); i > 0 {
			mounts.Add(rest[:i])
		}
	}

	return mounts.Elements()
}

// Unset deletes the key from the given config.
func (c *Config) Unset(mount, key string) error {
	if mount == "" {
		return c.root.UnsetGlobal(key)
	}

	if mount == "<root>" {
		return c.root.UnsetLocal(key)
	}

	if cfg := c.cfgs[mount]; cfg != nil {
		return cfg.UnsetLocal(key)
	}

	return nil
}

// Keys returns all keys in the given config.
func (c *Config) Keys(mount string) []string {
	if mount == "" || mount == "<root>" {
		return c.root.Keys()
	}

	if cfg := c.cfgs[mount]; cfg != nil {
		return cfg.Keys()
	}

	return nil
}

// migrateOptions is a best effort migration tool for when we introduce new options. It does not necessarily
// handle worktree and env level options very well.
func (c *Config) migrateOptions(migrations map[string]string) {
	if nm := os.Getenv("GOPASS_CONFIG_NO_MIGRATE"); nm != "" {
		return
	}
	var errs []error
	debug.V(2).Log("migrateOptions running")
	for oldK, newK := range migrations {
		found := false
		if val := c.root.GetGlobal(oldK); val != "" {
			debug.V(2).Log("migrating option in root global store: %s -> %s ", oldK, newK)
			errs = append(errs, c.root.SetGlobal(newK, val))
			errs = append(errs, c.root.UnsetGlobal(oldK))
			found = true
		}
		if val := c.root.GetLocal(oldK); val != "" {
			debug.V(2).Log("migrating option in <root> local store: %s -> %s ", oldK, newK)
			errs = append(errs, c.root.SetLocal(newK, val))
			errs = append(errs, c.root.UnsetLocal(oldK))
			found = true
		}
		for _, m := range c.Mounts() {
			if cfg := c.cfgs[m]; cfg != nil {
				if val := cfg.GetLocal(oldK); val != "" {
					debug.V(2).Log("migrating option in local store %s: %s -> %s ", m, oldK, newK)
					errs = append(errs, cfg.SetLocal(newK, val))
					errs = append(errs, cfg.UnsetLocal(oldK))
					found = true
				}
				if val := cfg.Get(oldK); !found && val != "" {
					debug.V(2).Log("Found old option %s = %s in config, probably at the worktree or env level, "+
						"or maybe at the system level cannot migrate it.", oldK, val)
				}
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		debug.Log("Errors encountered while migrating old options: {%v}", err)
	}
}

// DefaultPasswordLengthFromEnv will determine the password length from the env variable
// GOPASS_PW_DEFAULT_LENGTH or fallback to the hard-coded default length.
// If the env variable is set by the user and is valid, the boolean return value
// will be true, otherwise it will be false.
func DefaultPasswordLengthFromEnv(ctx context.Context) (int, bool) {
	def := DefaultPasswordLength

	// A store config can raise the default length, but not lower it.
	if l := UserOrStoreInt(ctx, "generate.length", DefaultPasswordLength); l > 0 {
		def = l
	}

	lengthStr, isSet := os.LookupEnv("GOPASS_PW_DEFAULT_LENGTH")
	if !isSet {
		return def, false
	}
	length, err := strconv.Atoi(lengthStr)
	if err != nil || length < 1 {
		return def, false
	}

	return length, true
}
