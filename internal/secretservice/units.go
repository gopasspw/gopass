//go:build linux

package secretservice

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/gopasspw/gopass/pkg/appdir"
)

// binaryPlaceholder is replaced with the absolute path of the running gopass
// binary when the unit/activation templates are installed.
const binaryPlaceholder = "@GOPASS@"

// Unit and activation file names.
const (
	systemdUnitName = "gopass-secret-service.service"
	dbusServiceName = "org.freedesktop.secrets.service"
)

// systemdUnitTemplate is the systemd user unit. It is kept byte-identical to
// contrib/secret-service/gopass-secret-service.service; a unit test enforces
// this.
const systemdUnitTemplate = `[Unit]
Description=gopass Secret Service D-Bus daemon
Documentation=https://github.com/gopasspw/gopass/blob/master/docs/commands/secret-service.md
After=graphical-session.target
PartOf=graphical-session.target

[Service]
Type=dbus
BusName=org.freedesktop.secrets
ExecStart=` + binaryPlaceholder + ` secret-service serve
Restart=on-failure
UMask=0077
NoNewPrivileges=yes
LockPersonality=yes

[Install]
WantedBy=graphical-session.target
`

// dbusActivationTemplate is the D-Bus session activation file. It is kept
// byte-identical to contrib/secret-service/org.freedesktop.secrets.service; a
// unit test enforces this.
const dbusActivationTemplate = `[D-BUS Service]
Name=org.freedesktop.secrets
Exec=` + binaryPlaceholder + ` secret-service serve
SystemdService=` + systemdUnitName + `
`

// InstallPaths are the XDG locations used by Install and Uninstall.
type InstallPaths struct {
	// SystemdUnit is the path of the systemd user unit.
	SystemdUnit string
	// DBusActivation is the path of the D-Bus session activation file.
	DBusActivation string
}

// DefaultInstallPaths returns the per-user paths used for installation. They
// honor XDG_CONFIG_HOME / XDG_DATA_HOME (and GOPASS_HOMEDIR) via pkg/appdir so
// tests can redirect them.
func DefaultInstallPaths() InstallPaths {
	configBase := filepath.Dir(appdir.UserConfig())
	dataBase := filepath.Dir(appdir.UserData())

	return InstallPaths{
		SystemdUnit:    filepath.Join(configBase, "systemd", "user", systemdUnitName),
		DBusActivation: filepath.Join(dataBase, "dbus-1", "services", dbusServiceName),
	}
}

// validateUnitBinary verifies that binary is a safe absolute path suitable for
// embedding in systemd and D-Bus unit files.
func validateUnitBinary(binary string) error {
	if binary == "" {
		return fmt.Errorf("binary path must not be empty")
	}
	if !filepath.IsAbs(binary) {
		return fmt.Errorf("binary path %q must be absolute", binary)
	}
	for _, r := range binary {
		if unicode.IsControl(r) {
			return fmt.Errorf("binary path must not contain control characters")
		}
	}
	if strings.HasSuffix(binary, " (deleted)") {
		return fmt.Errorf("binary path %q refers to a deleted executable", binary)
	}

	return nil
}

// Install writes the systemd user unit and the D-Bus session activation file
// for the Secret Service daemon. It returns the paths it wrote.
func Install(paths InstallPaths, binary string) ([]string, error) {
	if binary == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("determine gopass binary: %w", err)
		}
		binary = exe
	}

	if err := validateUnitBinary(binary); err != nil {
		return nil, err
	}

	written := make([]string, 0, 2)
	for _, f := range []struct {
		path    string
		content string
	}{
		{paths.SystemdUnit, renderSystemdTemplate(systemdUnitTemplate, binary)},
		{paths.DBusActivation, renderDBusTemplate(dbusActivationTemplate, binary)},
	} {
		if f.path == "" {
			continue
		}
		if err := writeUnitFileAtomically(f.path, []byte(f.content)); err != nil {
			return written, err
		}
		written = append(written, f.path)
	}

	return written, nil
}

// writeUnitFileAtomically writes content to path using a 0o700 parent directory
// and an atomic 0o600 temp-file + rename, refusing to overwrite a symlink.
func writeUnitFileAtomically(path string, content []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to overwrite symlink %s", path)
	}

	tmp, err := os.CreateTemp(dir, ".gopass-unit-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpName)
	}

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()

		return fmt.Errorf("chmod temp file %s: %w", tmpName, err)
	}
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		cleanup()

		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()

		return fmt.Errorf("sync %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()

		return fmt.Errorf("close %s: %w", path, err)
	}

	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		cleanup()

		return fmt.Errorf("refusing to overwrite symlink %s", path)
	}

	if err := os.Rename(tmpName, path); err != nil {
		cleanup()

		return fmt.Errorf("install %s: %w", path, err)
	}

	return nil
}

// Uninstall removes the systemd user unit and the D-Bus session activation
// file. It returns the paths it removed. Missing files are not an error.
func Uninstall(paths InstallPaths) ([]string, error) {
	removed := make([]string, 0, 2)
	for _, p := range []string{paths.SystemdUnit, paths.DBusActivation} {
		if p == "" {
			continue
		}
		if err := os.Remove(p); err != nil {
			if os.IsNotExist(err) {
				continue
			}

			return removed, fmt.Errorf("remove %s: %w", p, err)
		}
		removed = append(removed, p)
	}

	return removed, nil
}

// renderSystemdTemplate substitutes binaryPlaceholder using systemd ExecStart
// quoting and specifier escaping.
func renderSystemdTemplate(tmpl, binary string) string {
	return strings.ReplaceAll(tmpl, binaryPlaceholder, quoteSystemdArg(binary))
}

// renderDBusTemplate substitutes binaryPlaceholder using D-Bus Exec= quoting
// (which does not interpret systemd's %% or $$ escapes).
func renderDBusTemplate(tmpl, binary string) string {
	return strings.ReplaceAll(tmpl, binaryPlaceholder, quoteDBusArg(binary))
}

// quoteSystemdArg escapes systemd % specifiers and $ variable expansions and
// double-quotes the argument if it contains whitespace, quotes, backslashes,
// semicolons, or a leading systemd command prefix (@, -, +, !, :).
func quoteSystemdArg(arg string) string {
	escaped := strings.ReplaceAll(arg, "%", "%%")
	escaped = strings.ReplaceAll(escaped, "$", "$$")

	needsQuote := escaped == "" ||
		strings.ContainsAny(escaped, " \t\"'\\;") ||
		strings.ContainsRune("@-+!:", rune(escaped[0]))
	if !needsQuote {
		return escaped
	}

	escaped = strings.ReplaceAll(escaped, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)

	return `"` + escaped + `"`
}

// quoteDBusArg quotes a single command argument for D-Bus .service Exec=
// parsing without altering literal % or $ characters.
func quoteDBusArg(arg string) string {
	if arg != "" && !strings.ContainsAny(arg, " \t\"'\\;") {
		return arg
	}

	escaped := strings.ReplaceAll(arg, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)

	return `"` + escaped + `"`
}
