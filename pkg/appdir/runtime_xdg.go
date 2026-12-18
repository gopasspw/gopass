//go:build !windows

package appdir

import (
	"os"
	"path/filepath"
)

// UserRuntime returns the users runtime dir.
func (a *Appdir) UserRuntime() string {
	if d := a.baseRuntime(); d != "" {
		return d
	}

	if hd := os.Getenv("GOPASS_HOMEDIR"); hd != "" {
		return filepath.Join(hd, ".run")
	}

	return filepath.Join(envDir("XDG_RUNTIME_DIR", ".run"), a.name)
}

// UserRuntime returns the users runtime dir.
func UserRuntime() string {
	return DefaultAppdir.UserRuntime()
}
