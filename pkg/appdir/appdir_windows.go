package appdir

import (
	"os"
	"path/filepath"
)

// UserConfig returns the user's config directory.
// It uses the APPDATA environment variable on Windows.
// The GOPASS_HOMEDIR environment variable can be used to override the base path.
func (a *Appdir) UserConfig() string {
	if d := a.baseConfig(); d != "" {
		return d
	}

	if hd := os.Getenv("GOPASS_HOMEDIR"); hd != "" {
		return filepath.Join(hd, ".config", a.name)
	}

	return filepath.Join(envDir("APPDATA", "AppData", "Roaming"), a.name)
}

// UserCache returns the user's cache directory.
// It uses the LOCALAPPDATA environment variable on Windows.
// The GOPASS_HOMEDIR environment variable can be used to override the base path.
func (a *Appdir) UserCache() string {
	if d := a.baseCache(); d != "" {
		return d
	}

	if hd := os.Getenv("GOPASS_HOMEDIR"); hd != "" {
		return filepath.Join(hd, ".cache", a.name)
	}

	return filepath.Join(envDir("LOCALAPPDATA", "AppData", "Local"), a.name)
}

// UserData returns the user's data directory.
// It uses the LOCALAPPDATA environment variable on Windows.
// The GOPASS_HOMEDIR environment variable can be used to override the base path.
func (a *Appdir) UserData() string {
	if d := a.baseData(); d != "" {
		return d
	}

	if hd := os.Getenv("GOPASS_HOMEDIR"); hd != "" {
		return filepath.Join(hd, ".local", "share", a.name)
	}

	return filepath.Join(envDir("LOCALAPPDATA", "AppData", "Local"), a.name)
}
