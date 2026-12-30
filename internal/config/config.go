// Package config provides a way to manage the configuration of gopass.
// It handles the loading and saving of configuration files,
// as well as the management of environment variables.
package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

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
	c.NoLocalIncludes = true

	return c
}

// allowedStoreConfigKeys is the explicit allowlist of configuration keys that
// may be read from or written to a repository-tracked per-store <store>/config
// file. All other keys are read exclusively from user-controlled scopes
// (env > global > system > preset).
//
// Protective keys in this allowlist are read via monotonic helpers
// (UserOrStoreBool, UserOrStoreInt, or additive union for show.hidden-keys) so
// a per-store config can only tighten, never weaken, user-level protections.
var allowedStoreConfigKeys = map[string]bool{
	"core.readonly":           true,
	"create.default-username": true,
	"generate.length":         true,
	"generate.strict":         true,
	"generate.symbols":        true,
	"pwgen.xkcd-len":          true,
	"recipients.check":        true,
	"show.hidden-keys":        true,
	"show.safecontent":        true,
}

// IsStoreConfigAllowed reports whether key is permitted in a per-store
// <store>/config file.
func IsStoreConfigAllowed(key string) bool {
	return allowedStoreConfigKeys[strings.ToLower(key)]
}

func mountConfigKey(mount, key string) string {
	return "store." + mount + "." + key
}

var defaults = map[string]string{
	"age.agent-enabled":               "false",
	"age.agent-timeout":               "0",
	"age.keyring-passphrase-attempts": "3",
	"age.recipients-timeout":          "108000",
	"autopush.interval":               "1m",
	"core.autopush":                   "true",
	"core.autosync":                   "true",
	"core.casefold":                   "false",
	"core.cliptimeout":                "45",
	"core.exportkeys":                 "true",
	"core.notifications":              "true",
	"core.follow-references":          "false",
	"gpg.always-trust":                "true",
	"gpg.timeout":                     "60",
	"passkey.discover-all-mounts":     "false",
	"pwgen.xkcd-lang":                 "en",
	"recipients.check":                "true",
	"show.fuzzysearch":                "true",
	"show.password":                   "false",
}

// Config is a gopass config handler.
type Config struct {
	mu   sync.RWMutex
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
	if !noWrites {
		if nm := os.Getenv("GOPASS_CONFIG_NO_MIGRATE"); !HasGlobalConfig() && nm == "" {
			if err := migrateConfigs(); err != nil {
				debug.Log("failed to migrate from old config: %s", err)
			}
		}
	}

	// load the global config to get the root path
	c.root = newGitconfig()
	c.root.NoWrites = noWrites
	if noWrites && os.Getenv("GOPASS_CONFIG") == "" && os.Getenv("GOPASS_HOMEDIR") == "" {
		// Isolate in-memory test configs from the host user's real ~/.config/gopass/config
		// and /etc/gopass/config when no explicit test config path/homedir is set.
		c.root.GlobalConfig = filepath.Join(os.TempDir(), "gopass-inmemory-nonexistent-config")
		c.root.SystemConfig = ""
	}
	c.root.LoadAll("")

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

	if rootPath := c.GetUser("mounts.path"); rootPath == "" {
		if err := c.SetPath(PwStoreDir("")); err != nil {
			debug.Log("failed to set path: %s", err)
		}
	}

	// set global defaults
	c.root.Preset = gitconfig.NewFromMap(defaults)

	for _, m := range c.Mounts() {
		mc := newGitconfig()
		mc.NoWrites = noWrites
		if noWrites && os.Getenv("GOPASS_CONFIG") == "" && os.Getenv("GOPASS_HOMEDIR") == "" {
			mc.GlobalConfig = c.root.GlobalConfig
			mc.SystemConfig = ""
		}
		c.cfgs[m] = mc.LoadAll(c.MountPath(m))
	}

	return c
}

// HasGlobalConfig returns true if there is an existing global config.
func HasGlobalConfig() bool {
	return newGitconfig().HasGlobalConfig()
}

func lookupScopes(cs *gitconfig.Configs, key string, scopes []string) (string, bool) {
	for _, scope := range scopes {
		if v, found := cs.GetFrom(key, scope); found {
			return v, true
		}
	}

	return "", false
}

func getAllScopes(cs *gitconfig.Configs, key string, scopes []string) ([]string, bool) {
	for _, scope := range scopes {
		sc, ok := cs.Scope(scope)
		if !ok {
			continue
		}
		if vs, found := sc.GetAll(key); found && len(vs) > 0 {
			return vs, true
		}
	}

	return nil, false
}

func isSetScopes(cs *gitconfig.Configs, key string, scopes []string) bool {
	for _, scope := range scopes {
		sc, ok := cs.Scope(scope)
		if !ok {
			continue
		}
		if sc.IsSet(key) {
			return true
		}
	}

	return false
}

func (c *Config) localConfig(mount string) *gitconfig.Configs {
	if mount == "" || mount == "<root>" {
		return c.root
	}

	return c.cfgs[mount]
}

// IsSet returns true if the key is set in the root config.
func (c *Config) IsSet(key string) bool {
	return c.IsSetM("", key)
}

// IsSetM returns true if the key is set in the mount or the root config if mount is empty.
// Repository-tracked per-store configs are only consulted for keys in allowedStoreConfigKeys.
func (c *Config) IsSetM(mount, key string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if mount != "" && mount != "<root>" && isSetScopes(c.root, mountConfigKey(mount, key), userScopes) {
		return true
	}
	if IsStoreConfigAllowed(key) {
		if cfg := c.localConfig(mount); cfg != nil && isSetScopes(cfg, key, []string{"local"}) {
			return true
		}
	}

	return isSetScopes(c.root, key, userScopes)
}

// Get returns the given key from the root config.
// Repository-tracked per-store configs are only consulted for keys in allowedStoreConfigKeys.
func (c *Config) Get(key string) string {
	return c.GetM("", key)
}

// GetAll returns all values for the given key.
// Repository-tracked per-store configs are only consulted for keys in allowedStoreConfigKeys.
func (c *Config) GetAll(key string) []string {
	return c.GetAllM("", key)
}

// GetAllM returns all values for the given key, preferring user-owned per-mount
// overrides over root user config. Repository-tracked per-store configs are only
// consulted for keys in allowedStoreConfigKeys.
func (c *Config) GetAllM(mount, key string) []string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if vs, found := getAllScopes(c.root, key, []string{"env"}); found {
		return vs
	}

	if mount != "" && mount != "<root>" {
		if vs, found := getAllScopes(c.root, mountConfigKey(mount, key), userScopes); found {
			return vs
		}
	}

	if IsStoreConfigAllowed(key) {
		if cfg := c.localConfig(mount); cfg != nil {
			if vs, found := getAllScopes(cfg, key, []string{"local"}); found {
				return vs
			}
		}
	}

	vs, _ := getAllScopes(c.root, key, userScopes)

	return vs
}

// GetGlobal returns the given key from the root global config.
// This is typically used to prevent a local config override of sensitive config items, e.g. used for integrity checks.
func (c *Config) GetGlobal(key string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()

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
	c.mu.RLock()
	defer c.mu.RUnlock()

	return lookupScopes(c.root, key, userScopes)
}

// LookupUserM is like LookupUser, additionally checking user-controlled
// per-mount overrides in the user's config when mount is a submount alias.
func (c *Config) LookupUserM(mount, key string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if sv, found := c.root.GetFrom(key, "env"); found {
		return sv, true
	}

	if mount != "" && mount != "<root>" {
		if v, found := lookupScopes(c.root, mountConfigKey(mount, key), userScopes); found {
			return v, true
		}
	}

	return lookupScopes(c.root, key, userScopes)
}

// GetAllUser is like GetUser but returns all values for the given key.
func (c *Config) GetAllUser(key string) []string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	vs, _ := getAllScopes(c.root, key, userScopes)

	return vs
}

// GetAllUserAndStore returns the additive union of all values for key from
// user-controlled scopes (env, per-mount user override, global/system/preset)
// and, if key is allowlisted by IsStoreConfigAllowed, the repository-tracked
// per-store <store>/config file. A per-store config can only append entries,
// never remove user-configured ones.
func (c *Config) GetAllUserAndStore(mount, key string) []string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	var combined []string
	if vs, found := getAllScopes(c.root, key, userScopes); found {
		combined = append(combined, vs...)
	}
	if mount != "" && mount != "<root>" {
		if vs, found := getAllScopes(c.root, mountConfigKey(mount, key), userScopes); found {
			combined = append(combined, vs...)
		}
	}
	if IsStoreConfigAllowed(key) {
		if cfg := c.localConfig(mount); cfg != nil {
			if vs, found := getAllScopes(cfg, key, []string{"local"}); found {
				combined = append(combined, vs...)
			}
		}
	}

	return combined
}

// LoadMount loads the per-store local config for a dynamically added mount so
// allowlisted protective settings in <mount>/config take effect immediately.
func (c *Config) LoadMount(mount, path string) {
	if mount == "" || mount == "<root>" || path == "" {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.cfgs == nil {
		c.cfgs = make(map[string]*gitconfig.Configs)
	}
	mc := newGitconfig()
	if c.root != nil {
		mc.NoWrites = c.root.NoWrites
		if c.root.NoWrites && os.Getenv("GOPASS_CONFIG") == "" && os.Getenv("GOPASS_HOMEDIR") == "" {
			mc.GlobalConfig = c.root.GlobalConfig
			mc.SystemConfig = ""
		}
	}
	c.cfgs[mount] = mc.LoadAll(fsutil.CleanPath(path))
}

// UnloadMount removes the cached per-store local config for a removed mount.
func (c *Config) UnloadMount(mount string) {
	if mount == "" || mount == "<root>" {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.cfgs, mount)
}

// UserKeys returns all keys set in the configs GetUser reads.
func (c *Config) UserKeys() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	var keys []string
	for _, scope := range userScopes {
		if cfg, ok := c.root.Scope(scope); ok {
			keys = append(keys, cfg.Keys()...)
		}
	}

	return set.Sorted(keys)
}

// GetM returns the given key from user-controlled scopes (including per-mount
// user overrides in global config), consulting repository-tracked <store>/config
// only for keys explicitly listed in allowedStoreConfigKeys.
func (c *Config) GetM(mount, key string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	// env vars always win
	if sv, found := c.root.GetFrom(key, "env"); found && sv != "" {
		return sv
	}

	if mount != "" && mount != "<root>" {
		if v, found := lookupScopes(c.root, mountConfigKey(mount, key), userScopes); found && v != "" {
			return v
		}
	}

	if IsStoreConfigAllowed(key) {
		if cfg := c.localConfig(mount); cfg != nil {
			if v, found := lookupScopes(cfg, key, []string{"local"}); found && v != "" {
				return v
			}
		}
	}

	v, _ := lookupScopes(c.root, key, userScopes)

	return v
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
	c.mu.Lock()
	defer c.mu.Unlock()

	if mount == "" {
		return Global, setGlobal(c.root, key, value)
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

// setGlobal keeps store paths portable for both explicit writes and legacy imports.
func setGlobal(cfg *gitconfig.Configs, key, value string) error {
	if filepath.IsAbs(value) && isMountPathKey(key) {
		value = fsutil.ShrinkPath(value)
	}

	return cfg.SetGlobal(key, value)
}

func isMountPathKey(key string) bool {
	rest, ok := strings.CutPrefix(strings.ToLower(key), "mounts.")
	if !ok {
		return false
	}

	// A mount alias can itself contain dots. Preserve the original key on write.
	alias, hasPath := strings.CutSuffix(rest, ".path")

	return rest == "path" || (hasPath && alias != "")
}

// SetEnv overrides a key in the non-persistent layer.
func (c *Config) SetEnv(key, value string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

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
	p := c.GetUser(mpk(mountPoint))
	if p == "" {
		return ""
	}

	return fsutil.CleanPath(p)
}

// SetPath is a shortcut to set the root store path.
func (c *Config) SetPath(path string) error {
	return c.Set("", "mounts.path", path)
}

// SetMountPath is a shortcut to set a mount to a path.
func (c *Config) SetMountPath(mount, path string) error {
	return c.Set("", mpk(mount), path)
}

// mpk for mountPathKey.
func mpk(mount string) string {
	return fmt.Sprintf("mounts.%s.path", mount)
}

// Mounts returns all mount points from the user-level config.
// Note: Any mounts in per-store configs are ignored.
func (c *Config) Mounts() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return c.root.ListSubsectionsFrom("mounts", userScopes...)
}

// Unset deletes the key from the given config.
func (c *Config) Unset(mount, key string) error {
	_, err := c.UnsetWithLevel(mount, key)

	return err
}

func unsetScope(cs *gitconfig.Configs, scope, key string) error {
	var err error
	switch scope {
	case "global":
		err = cs.UnsetGlobal(key)
	case "local":
		err = cs.UnsetLocal(key)
	default:
		return fmt.Errorf("unsupported config scope %q", scope)
	}
	if err != nil {
		return err
	}

	if sc, ok := cs.Scope(scope); ok {
		return sc.PruneEmptySections()
	}

	return nil
}

// UnsetWithLevel is the same as Unset, but it also returns the level at which the config was unset.
// It currently only supports global and local configs.
func (c *Config) UnsetWithLevel(mount, key string) (Level, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if mount == "" {
		if err := unsetScope(c.root, "global", key); err != nil {
			return None, err
		}

		return Global, nil
	}

	if mount == "<root>" {
		if err := unsetScope(c.root, "local", key); err != nil {
			return None, err
		}

		return Local, nil
	}

	cfg, ok := c.cfgs[mount]
	if !ok {
		return None, fmt.Errorf("substore %q is not initialized or doesn't exist", mount)
	}
	if cfg == nil {
		return None, nil
	}
	if err := unsetScope(cfg, "local", key); err != nil {
		return None, err
	}

	return Local, nil
}

// Keys returns all keys in the given config from user-controlled scopes,
// plus any allowlisted per-store keys set in the store's local config.
func (c *Config) Keys(mount string) []string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	keySet := set.New[string]()
	for _, scope := range userScopes {
		sc, ok := c.root.Scope(scope)
		if !ok {
			continue
		}
		for _, k := range sc.Keys() {
			if mount != "" && mount != "<root>" {
				prefix := "store." + mount + "."
				if rest, ok := strings.CutPrefix(k, prefix); ok && rest != "" {
					keySet.Add(rest)
				}
			}
			keySet.Add(k)
		}
	}

	if cfg := c.localConfig(mount); cfg != nil {
		if sc, ok := cfg.Scope("local"); ok {
			for _, k := range sc.Keys() {
				if IsStoreConfigAllowed(k) {
					keySet.Add(k)
				}
			}
		}
	}

	keys := keySet.Elements()
	slices.Sort(keys)

	return keys
}

// migrateOptions is a best effort migration tool for when we introduce new options.
// It only migrates the user's global config so repository-tracked per-store configs
// are never modified implicitly.
func (c *Config) migrateOptions(migrations map[string]string) {
	if nm := os.Getenv("GOPASS_CONFIG_NO_MIGRATE"); nm != "" {
		return
	}
	var errs []error
	debug.V(2).Log("migrateOptions running")
	for oldK, newK := range migrations {
		if val := c.root.GetGlobal(oldK); val != "" {
			debug.V(2).Log("migrating option in root global store: %s -> %s ", oldK, newK)
			errs = append(errs, c.root.SetGlobal(newK, val))
			errs = append(errs, c.root.UnsetGlobal(oldK))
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
