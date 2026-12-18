//go:build !windows

package appdir

import (
	"os"
	"path/filepath"

	"github.com/gopasspw/gopass/pkg/debug"
)

// UserConfig returns the user's config directory.
// It follows the XDG Base Directory Specification.
// The GOPASS_HOMEDIR environment variable can be used to override the base path.
// See: https://specifications.freedesktop.org/basedir-spec/basedir-spec-latest.html
func (a *Appdir) UserConfig() string {
	if d := a.baseConfig(); d != "" {
		return d
	}

	if hd := os.Getenv("GOPASS_HOMEDIR"); hd != "" {
		debug.V(3).Log("GOPASS_HOMEDIR is set to %s", hd)

		return filepath.Join(hd, ".config", a.name)
	}

	return filepath.Join(envDir("XDG_CONFIG_HOME", ".config"), a.name)
}

// UserCache returns the user's cache directory.
// It follows the XDG Base Directory Specification.
// The GOPASS_HOMEDIR environment variable can be used to override the base path.
// See: https://specifications.freedesktop.org/basedir-spec/basedir-spec-latest.html
func (a *Appdir) UserCache() string {
	if d := a.baseCache(); d != "" {
		return d
	}

	if hd := os.Getenv("GOPASS_HOMEDIR"); hd != "" {
		return filepath.Join(hd, ".cache", a.name)
	}

	return filepath.Join(envDir("XDG_CACHE_HOME", ".cache"), a.name)
}

// UserData returns the user's data directory.
// It follows the XDG Base Directory Specification.
// The GOPASS_HOMEDIR environment variable can be used to override the base path.
// See: https://specifications.freedesktop.org/basedir-spec/basedir-spec-latest.html
func (a *Appdir) UserData() string {
	if d := a.baseData(); d != "" {
		return d
	}

	if hd := os.Getenv("GOPASS_HOMEDIR"); hd != "" {
		return filepath.Join(hd, ".local", "share", a.name)
	}

	return filepath.Join(envDir("XDG_DATA_HOME", ".local", "share"), a.name)
}
