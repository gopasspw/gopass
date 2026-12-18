// Package ageagent lets programs that embed gopass as a library self-host
// the gopass age agent.
//
// The age backend auto-starts the agent by re-executing the host binary with
// the arguments `age agent start`. That only works if the host (a) registers
// a launcher on the context before initializing a store and (b) actually
// provides an `age agent start` command whose action is Serve. Hosts that do
// neither get graceful degradation: no autostart and a per-operation identity
// passphrase prompt instead of a fork bomb. See
// internal/backend/crypto/age.WithAgentLauncher.
//
// # Stability
//
// This package is best-effort stable. Additive changes (new exported symbols,
// new functional-option parameters) may appear in any release. Breaking changes
// (removal or signature change of an exported symbol, change of interface method
// sets or error semantics) require a [PKG-BREAK] entry in CHANGELOG.md and a
// minimum deprecation window of two minor releases or three months before the
// old symbol is removed. See docs/adr/A-12-pkg-api-stability.md for the full
// policy.
package ageagent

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

// WithSelfLauncher registers an agent launcher that re-executes the current
// binary as `<executable> age agent start` and detaches it. Use it if (and only if)
// the calling program provides an `age agent start` command backed by Serve;
// call it once during startup, before any store is initialized, so every
// age.New call site sees it.
func WithSelfLauncher(ctx context.Context) context.Context {
	return WithLauncher(ctx, launch)
}

// WithLauncher registers a custom agent launcher. Prefer this over
// WithSelfLauncher when the agent is started by a separate executable instead
// of a re-exec of the host binary.
func WithLauncher(ctx context.Context, l func(context.Context) error) context.Context {
	return age.WithAgentLauncher(ctx, l)
}
