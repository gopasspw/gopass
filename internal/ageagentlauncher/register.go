// Package ageagentlauncher wires the standalone gopass CLI's age-agent launcher
// into the age backend.
//
// Only the standalone gopass binary owns the `age agent start` subcommand, so
// the self-re-exec that starts the agent lives here (CLI side), not in
// the age backend. The backend must stay embeddable as a library: a consumer
// that does not register a launcher gets graceful degradation (no autostart,
// per-operation password prompt) instead of a fork bomb. See
// internal/backend/crypto/age.WithAgentLauncher.
package ageagentlauncher

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/gopasspw/gopass/internal/backend/crypto/age"
)

// Test hooks allowing unit tests to substitute binary resolution, command
// construction, and background reaping without spawning a real agent.
var (
	execCommand  = exec.Command
	osExecutable = os.Executable
	reapChild    = defaultReapChild
)

// allowedAgentEnvVars is the minimal set of environment variables inherited
// by the detached age-agent daemon. Secret-bearing variables such as
// GOPASS_AGE_PASSWORD and GOPASS_DEBUG_LOG_SECRETS are intentionally excluded.
var allowedAgentEnvVars = map[string]struct{}{
	"APPDATA":                  {},
	"COMSPEC":                  {},
	"DBUS_SESSION_BUS_ADDRESS": {},
	"DISPLAY":                  {},
	"GOPASS_CONFIG":            {},
	"GOPASS_CONFIG_NOSYSTEM":   {},
	"GOPASS_DEBUG":             {},
	"GOPASS_DEBUG_FILES":       {},
	"GOPASS_DEBUG_FUNCS":       {},
	"GOPASS_DEBUG_LOG":         {},
	"GOPASS_DEBUG_VERBOSE":     {},
	"GOPASS_HOMEDIR":           {},
	"GOPASS_NO_COLOR":          {},
	"GOPASS_NO_NOTIFY":         {},
	"HOME":                     {},
	"HOMEDRIVE":                {},
	"HOMEPATH":                 {},
	"LANG":                     {},
	"LC_ALL":                   {},
	"LC_CTYPE":                 {},
	"LOCALAPPDATA":             {},
	"LOGNAME":                  {},
	"NO_COLOR":                 {},
	"PATH":                     {},
	"PATHEXT":                  {},
	"PREFIX":                   {},
	"SSH_AUTH_SOCK":            {},
	"SYSTEMROOT":               {},
	"TEMP":                     {},
	"TERMUX_VERSION":           {},
	"TMP":                      {},
	"TMPDIR":                   {},
	"USER":                     {},
	"USERDOMAIN":               {},
	"USERNAME":                 {},
	"USERPROFILE":              {},
	"WAYLAND_DISPLAY":          {},
	"WINDIR":                   {},
	"XAUTHORITY":               {},
	"XDG_CACHE_HOME":           {},
	"XDG_CONFIG_HOME":          {},
	"XDG_DATA_HOME":            {},
	"XDG_RUNTIME_DIR":          {},
	"XDG_SESSION_TYPE":         {},
}

func resolveExecutable() (string, error) {
	exe, err := osExecutable()
	if err != nil {
		return "", fmt.Errorf("failed to resolve executable path: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved, nil
	}

	return exe, nil
}

func filteredAgentEnv(environ []string) []string {
	env := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			continue
		}
		upper := strings.ToUpper(key)
		if upper == strings.ToUpper(age.SpawnGuardEnv) {
			continue
		}
		if _, allowed := allowedAgentEnvVars[upper]; !allowed {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, age.SpawnGuardEnv+"=1")

	return env
}

func defaultReapChild(cmd *exec.Cmd) {
	go func() {
		_ = cmd.Wait()
	}()
}

// Register installs the CLI's age-agent launcher into ctx so the age backend
// can auto-start the agent when needed. Call once during CLI startup (e.g. from
// main.initContext); it covers every age.New call site because the top-level
// ctx propagates to every command action.
func Register(ctx context.Context) context.Context {
	return age.WithAgentLauncher(ctx, launch)
}
