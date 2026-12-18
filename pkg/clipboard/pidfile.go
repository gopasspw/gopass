package clipboard

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/pwschemes/argon2id"
	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/debug"
)

var (
	osExecutable = os.Executable
	execCommand  = exec.Command
	waitProcess  = func(cmd *exec.Cmd) {
		go func() {
			_ = cmd.Wait()
		}()
	}
)

// allowedUnclipEnvVars is the minimal set of environment variables inherited
// by the detached unclip helper process. Secret-bearing variables such as
// GOPASS_AGE_PASSWORD and GOPASS_DEBUG_LOG_SECRETS are intentionally excluded.
var allowedUnclipEnvVars = map[string]struct{}{
	"APPDATA":                    {},
	"COMSPEC":                    {},
	"DBUS_SESSION_BUS_ADDRESS":   {},
	"DISPLAY":                    {},
	"GOPASS_CLIPBOARD_CLEAR_CMD": {},
	"GOPASS_CONFIG":              {},
	"GOPASS_DEBUG":               {},
	"GOPASS_DEBUG_FILES":         {},
	"GOPASS_DEBUG_FUNCS":         {},
	"GOPASS_DEBUG_LOG":           {},
	"GOPASS_DEBUG_VERBOSE":       {},
	"GOPASS_DISABLE_ENCRYPTION":  {},
	"GOPASS_HOMEDIR":             {},
	"GOPASS_NO_COLOR":            {},
	"GOPASS_NO_NOTIFY":           {},
	"HOME":                       {},
	"HOMEDRIVE":                  {},
	"HOMEPATH":                   {},
	"LANG":                       {},
	"LC_ALL":                     {},
	"LC_CTYPE":                   {},
	"LOCALAPPDATA":               {},
	"LOGNAME":                    {},
	"NO_COLOR":                   {},
	"PASSWORD_STORE_DIR":         {},
	"PATH":                       {},
	"PATHEXT":                    {},
	"PREFIX":                     {},
	"SYSTEMROOT":                 {},
	"TEMP":                       {},
	"TMP":                        {},
	"TMPDIR":                     {},
	"USER":                       {},
	"USERDOMAIN":                 {},
	"USERNAME":                   {},
	"USERPROFILE":                {},
	"WAYLAND_DISPLAY":            {},
	"WINDIR":                     {},
	"XAUTHORITY":                 {},
	"XDG_CACHE_HOME":             {},
	"XDG_CONFIG_HOME":            {},
	"XDG_CURRENT_DESKTOP":        {},
	"XDG_DATA_HOME":              {},
	"XDG_RUNTIME_DIR":            {},
	"XDG_SESSION_TYPE":           {},
}

// clearClip schedules automatic clearing of the clipboard after timeout seconds.
// By default it spawns a detached copy of gopass via ScheduleDetachedUnclip;
// non-CLI hosts may override this with WithUnclipStrategy or
// SetDefaultUnclipStrategy.
func clearClip(ctx context.Context, name string, content []byte, timeout int) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	hash, err := argon2id.Generate(string(content), 0)
	if err != nil {
		return fmt.Errorf("failed to generate checksum: %w", err)
	}

	req := UnclipRequest{
		Name:     name,
		Checksum: hash,
		Timeout:  timeout,
	}

	if strategy := resolveUnclipStrategy(ctx); strategy != nil {
		return strategy.ScheduleUnclip(ctx, req)
	}

	return ScheduleDetachedUnclip(ctx, req)
}

// ScheduleDetachedUnclip spawns a detached copy of the current executable that
// waits until req.Timeout expires and then compares the contents of the
// clipboard and erases it if it still matches req.Checksum. The secret name,
// Argon2id checksum, and PID-file token are passed strictly via a filtered
// environment (never argv).
//
// Non-CLI host binaries can customize the executable's CLI flags via
// WithUnclipArgs.
func ScheduleDetachedUnclip(ctx context.Context, req UnclipRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if req.Timeout < 0 {
		return fmt.Errorf("unclip timeout must be non-negative: %d", req.Timeout)
	}
	if req.Checksum == "" {
		return fmt.Errorf("unclip checksum must not be empty")
	}

	args, err := resolveUnclipArgs(ctx, req.Timeout)
	if err != nil {
		return err
	}

	exe, err := osExecutable()
	if err != nil {
		return fmt.Errorf("failed to resolve executable path: %w", err)
	}

	pidPath := unclipPIDFile()
	oldPID, _, err := readUnclipPIDFile(pidPath)
	if err != nil && !os.IsNotExist(err) {
		debug.Log("ignoring unreadable unclip pid file %s: %s", pidPath, err)
	}

	token, err := generateUnclipToken()
	if err != nil {
		return fmt.Errorf("failed to generate unclip token: %w", err)
	}

	pidFileTracked := true
	if err := writeUnclipPIDFile(pidPath, 0, token); err != nil {
		debug.Log("failed to write unclip pid file %s: %s", pidPath, err)
		pidFileTracked = false
		token = ""
	}

	cmd := execCommand(exe, args...)
	setDetachedSysProcAttr(cmd)
	cmd.Env = unclipEnv(ctx, os.Environ(), req.Name, req.Checksum, token)

	if err := cmd.Start(); err != nil {
		if pidFileTracked {
			RemoveUnclipPIDFile(token)
		}

		return fmt.Errorf("failed to invoke unclip: %w", err)
	}

	newPID := cmd.Process.Pid
	if pidFileTracked {
		if _, curTok, err := readUnclipPIDFile(pidPath); err == nil && curTok == token {
			if err := writeUnclipPIDFile(pidPath, newPID, token); err != nil {
				debug.Log("failed to update unclip pid file %s: %s", pidPath, err)
			}
		}
	}

	// Reap the detached child if the parent stays alive (e.g. REPL mode)
	// without keeping the child bound to the parent's lifetime on CLI exit.
	waitProcess(cmd)

	if oldPID > 0 && oldPID != os.Getpid() && oldPID != newPID {
		terminatePredecessor(oldPID)
	}

	return nil
}

func unclipEnv(ctx context.Context, baseEnv []string, name, hash, token string) []string {
	env := make([]string, 0, len(baseEnv)+4)
	disableNotify := !config.UserBool(ctx, "core.notifications")

	for _, entry := range baseEnv {
		k, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(k)
		if _, allowed := allowedUnclipEnvVars[upper]; !allowed {
			continue
		}
		if disableNotify && upper == "GOPASS_NO_NOTIFY" {
			continue
		}
		env = append(env, entry)
	}

	env = append(env,
		"GOPASS_UNCLIP_NAME="+name,
		"GOPASS_UNCLIP_CHECKSUM="+hash,
	)
	if token != "" {
		env = append(env, "GOPASS_UNCLIP_TOKEN="+token)
	}
	if disableNotify {
		env = append(env, "GOPASS_NO_NOTIFY=true")
	}

	return env
}

func unclipPIDFile() string {
	return filepath.Join(appdir.UserRuntime(), "unclip.pid")
}

func generateUnclipToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}

	return hex.EncodeToString(b), nil
}

func ensurePrivateDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return fmt.Errorf("refusing to use non-directory or symlink runtime path %s", dir)
		}

		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}

	return os.MkdirAll(dir, 0o700)
}

func rejectSymlink(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}

		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to follow symlink %s", path)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("refusing to use non-regular file %s", path)
	}

	return nil
}

func readUnclipPIDFile(path string) (int, string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return 0, "", fmt.Errorf("refusing to read non-regular or symlink file %s", path)
	}

	fh, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer func() {
		_ = fh.Close()
	}()

	data, err := io.ReadAll(io.LimitReader(fh, 256))
	if err != nil {
		return 0, "", err
	}

	fields := strings.Fields(string(data))
	if len(fields) != 2 {
		return 0, "", fmt.Errorf("malformed unclip pid file")
	}

	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid < 0 {
		return 0, "", fmt.Errorf("invalid pid in unclip pid file")
	}

	return pid, fields[1], nil
}

func writeUnclipPIDFile(path string, pid int, token string) error {
	dir := filepath.Dir(path)
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	if err := rejectSymlink(path); err != nil {
		return err
	}

	fh, err := os.CreateTemp(dir, ".unclip.pid-*")
	if err != nil {
		return err
	}
	tmpName := fh.Name()
	committed := false
	defer func() {
		if !committed {
			_ = fh.Close()
			_ = os.Remove(tmpName)
		}
	}()

	if err := fh.Chmod(0o600); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(fh, "%d %s\n", pid, token); err != nil {
		return err
	}
	if err := fh.Sync(); err != nil {
		return err
	}
	if err := fh.Close(); err != nil {
		return err
	}

	if err := rejectSymlink(path); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	committed = true

	return nil
}

// IsCurrentUnclipToken reports whether token matches the active unclip process
// recorded in the user's runtime PID file. An empty token (direct manual
// invocation) always returns true.
func IsCurrentUnclipToken(token string) bool {
	if token == "" {
		return true
	}

	_, currentToken, err := readUnclipPIDFile(unclipPIDFile())
	if err != nil {
		debug.Log("failed to read unclip pid file: %s", err)

		return false
	}

	return currentToken == token
}

// RemoveUnclipPIDFile removes the user's runtime unclip PID file if it still
// belongs to token.
func RemoveUnclipPIDFile(token string) {
	if token == "" {
		return
	}

	pidPath := unclipPIDFile()
	_, currentToken, err := readUnclipPIDFile(pidPath)
	if err != nil || currentToken != token {
		return
	}

	_ = os.Remove(pidPath)
}
