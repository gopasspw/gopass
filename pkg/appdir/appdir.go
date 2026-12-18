// Package appdir implements a customized lookup pattern for application paths
// like config, cache and data dirs. On Linux this uses the XDG specification,
// on MacOS and Windows the platform defaults.
package appdir

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
)

// DefaultAppdir is the default appdir for gopass.
var DefaultAppdir = New("gopass")

// BaseDirs configures explicit sandbox/container base directories for config,
// data, cache, and runtime files. Non-empty fields take precedence over
// GOPASS_HOMEDIR, XDG/APPDATA environment variables, and OS defaults.
// Empty fields leave the corresponding directory lookup unchanged.
type BaseDirs struct {
	Config  string
	Data    string
	Cache   string
	Runtime string
}

// Appdir is a helper struct to generate paths for config, cache and data dirs.
type Appdir struct {
	// Name is used in the final path of the generated path.
	name string

	mu       sync.RWMutex
	baseDirs BaseDirs
}

// New returns a new Appdir for the given application name.
// The name is used to construct the paths to the application's
// directories.
func New(name string) *Appdir {
	return &Appdir{
		name: name,
	}
}

// Name returns the name of the appdir.
func (a *Appdir) Name() string {
	return a.name
}

// SetBaseDirs configures explicit base directories on DefaultAppdir.
// Non-empty fields must be absolute paths without control characters or ".."
// traversal segments. If any field is invalid, SetBaseDirs returns an error
// and leaves the active configuration unchanged.
func SetBaseDirs(dirs BaseDirs) error {
	return DefaultAppdir.SetBaseDirs(dirs)
}

// ResetBaseDirs clears any base directory overrides previously configured on
// DefaultAppdir, restoring default environment and OS directory lookup.
func ResetBaseDirs() {
	DefaultAppdir.ResetBaseDirs()
}

// SetBaseDirs configures explicit base directories on this Appdir instance.
// Non-empty fields must be absolute paths without control characters or ".."
// traversal segments. If any field is invalid, SetBaseDirs returns an error
// and leaves the active configuration unchanged.
func (a *Appdir) SetBaseDirs(dirs BaseDirs) error {
	validated, err := validateBaseDirs(dirs)
	if err != nil {
		return err
	}

	a.mu.Lock()
	a.baseDirs = validated
	a.mu.Unlock()

	return nil
}

// ResetBaseDirs clears any base directory overrides on this Appdir instance.
func (a *Appdir) ResetBaseDirs() {
	a.mu.Lock()
	a.baseDirs = BaseDirs{}
	a.mu.Unlock()
}

func (a *Appdir) baseConfig() string {
	a.mu.RLock()
	d := a.baseDirs.Config
	a.mu.RUnlock()

	return d
}

func (a *Appdir) baseData() string {
	a.mu.RLock()
	d := a.baseDirs.Data
	a.mu.RUnlock()

	return d
}

func (a *Appdir) baseCache() string {
	a.mu.RLock()
	d := a.baseDirs.Cache
	a.mu.RUnlock()

	return d
}

func (a *Appdir) baseRuntime() string {
	a.mu.RLock()
	d := a.baseDirs.Runtime
	a.mu.RUnlock()

	return d
}

func validateBaseDirs(dirs BaseDirs) (BaseDirs, error) {
	var (
		out BaseDirs
		err error
	)

	if out.Config, err = validateBaseDir("config", dirs.Config); err != nil {
		return BaseDirs{}, err
	}
	if out.Data, err = validateBaseDir("data", dirs.Data); err != nil {
		return BaseDirs{}, err
	}
	if out.Cache, err = validateBaseDir("cache", dirs.Cache); err != nil {
		return BaseDirs{}, err
	}
	if out.Runtime, err = validateBaseDir("runtime", dirs.Runtime); err != nil {
		return BaseDirs{}, err
	}

	return out, nil
}

func validateBaseDir(field, dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	if strings.ContainsFunc(dir, unicode.IsControl) {
		return "", fmt.Errorf("appdir: %s base dir contains control characters", field)
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("appdir: %s base dir must be an absolute path", field)
	}
	if hasTraversalSegment(dir) {
		return "", fmt.Errorf("appdir: %s base dir must not contain path traversal segments", field)
	}

	cleaned := filepath.Clean(dir)
	if !filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("appdir: %s base dir is not an absolute path after cleaning", field)
	}

	return cleaned, nil
}

func hasTraversalSegment(path string) bool {
	for _, seg := range strings.FieldsFunc(path, func(r rune) bool {
		return r == '/' || r == '\\'
	}) {
		if seg == ".." {
			return true
		}
	}

	return false
}

// UserConfig returns the user's config dir for gopass.
// See a.UserConfig() for more details.
func UserConfig() string {
	return DefaultAppdir.UserConfig()
}

// UserCache returns the user's cache dir for gopass.
// See a.UserCache() for more details.
func UserCache() string {
	return DefaultAppdir.UserCache()
}

// UserData returns the user's data dir for gopass.
// See a.UserData() for more details.
func UserData() string {
	return DefaultAppdir.UserData()
}

// UserHome returns the user's home directory.
//
// If GOPASS_HOMEDIR is set it overrides the OS home dir lookup. This variable
// exists to allow hermetic test environments and CI runs to redirect all gopass
// data paths without modifying the real user profile. It should not be set in
// normal production use; doing so silently redirects every config, cache, and
// data path to the specified directory.
//
// UserHome panics if it can not find an absolute home directory, because a
// relative one would resolve against the current working directory.
func UserHome() string {
	if hd := os.Getenv("GOPASS_HOMEDIR"); hd != "" {
		return hd
	}

	return mustHome()
}

func mustHome() string {
	dir, err := home()
	if err != nil {
		panic(fmt.Sprintf("appdir: can not determine the home directory, set HOME or GOPASS_HOMEDIR: %s", err))
	}

	return dir
}

// home returns the absolute home directory from the environment or, failing
// that, from the user database.
func home() (string, error) {
	if dir, err := os.UserHomeDir(); err == nil && filepath.IsAbs(dir) {
		return dir, nil
	}

	u, err := user.Current()
	if err != nil {
		return "", err
	}

	if !filepath.IsAbs(u.HomeDir) {
		return "", fmt.Errorf("home directory %q of user %s is not an absolute path", u.HomeDir, u.Username)
	}

	return u.HomeDir, nil
}

// envDir returns the directory named by the environment variable key, or
// fallback joined to the home directory if the variable holds no absolute path.
func envDir(key string, fallback ...string) string {
	if dir := os.Getenv(key); filepath.IsAbs(dir) {
		return dir
	}

	return filepath.Join(append([]string{mustHome()}, fallback...)...)
}
