//go:build !windows

package gitfs

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/fsutil"
)

const (
	sshCommandPrefix = "ssh -oControlMaster=auto -oControlPersist=600 -oControlPath="
	// %C is a hash of the connection parameters, 40 hex characters long.
	controlSocket = "/%C"
	// maxControlDirLen keeps the socket path within the 104 bytes of sun_path
	// on macOS and the BSDs: controlSocket expanded, the 17 byte suffix ssh
	// appends while it binds the socket and the terminating NUL.
	maxControlDirLen = 104 - 41 - 17 - 1
)

// legacySSHCommands are the defaults of earlier versions. They kept the control
// socket in a directory shared with other users.
var legacySSHCommands = []string{
	sshCommandPrefix + "${TMPDIR:-/tmp}/.ssh-%C",
	sshCommandPrefix + "/tmp/.ssh-%C",
}

// gitSSHCommand returns a SSH command instructing git to use SSH
// with persistent connections through a custom socket.
// See https://linux.die.net/man/5/ssh_config and
// https://git-scm.com/docs/git-config#Documentation/git-config.txt-coresshCommand
//
// Note: Setting GIT_SSH_COMMAND, possibly to an empty string, will take
// precedence over this setting.
//
// The socket lives in a directory only the user can access: the cache directory
// or else the runtime directory. On Android/Termux or when neither directory is
// usable, persistent SSH connections are disabled.
func gitSSHCommand() string {
	return gitSSHCommandFor(runtime.GOOS, os.Getenv("TERMUX_VERSION"), filepath.Join(appdir.UserCache(), "ssh"), appdir.UserRuntime())
}

func gitSSHCommandFor(goos, termuxVersion string, dirs ...string) string {
	if goos == "android" || termuxVersion != "" {
		return ""
	}

	for _, dir := range dirs {
		if isControlDir(dir) {
			return sshCommandPrefix + dir + controlSocket
		}
	}

	return ""
}

// isLegacySSHCommand reports whether cmd is a default set by an earlier version.
func isLegacySSHCommand(cmd string) bool {
	return slices.Contains(legacySSHCommands, cmd)
}

// restoreControlDir recreates the socket directory of a command that
// gitSSHCommand returned. ssh exits when the directory is missing, for example
// after the cache was cleared.
func restoreControlDir(sshCommand string) {
	if isLegacySSHCommand(sshCommand) {
		return
	}

	dir, ok := strings.CutPrefix(sshCommand, sshCommandPrefix)
	if !ok {
		return
	}
	if dir, ok = strings.CutSuffix(dir, controlSocket); ok {
		isControlDir(dir)
	}
}

// isControlDir creates dir for the user only, if needed, and reports whether
// ssh can keep its control socket there.
func isControlDir(dir string) bool {
	// git passes the command to a shell, and ssh expands %, ~ and ${} itself.
	if !filepath.IsAbs(dir) || len(dir) > maxControlDirLen || strings.ContainsAny(dir, " \t\r\n\"'`$%\\~;&|<>()*?[]{}#!") {
		return false
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false
	}

	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return false
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: directory requires 0700 traverse bit
			return false
		}
	}

	return isWritableDir(dir)
}

func isWritableDir(dir string) bool {
	if !fsutil.IsDir(dir) {
		return false
	}

	f, err := os.CreateTemp(dir, ".gopass-ssh-check-*")
	if err != nil {
		return false
	}

	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)

	return true
}
