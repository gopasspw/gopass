//go:build darwin

package notify

import (
	"context"
	"os"
	"os/exec"

	"github.com/gopasspw/gopass/internal/config"
)

const (
	terminalNotifier string = "terminal-notifier"
	osascript        string = "osascript"
)

var (
	execCommand  = exec.Command
	execLookPath = exec.LookPath
)

// Notify displays a desktop notification using terminal-notifier or osascript.
func Notify(ctx context.Context, subj, msg string) error {
	if os.Getenv("GOPASS_NO_NOTIFY") != "" || !config.UserBool(ctx, "core.notifications") {
		return nil
	}

	// check if terminal-notifier was installed else use the applescript fallback
	tn, _ := executableExists(terminalNotifier)
	if tn {
		return tnNotification(ctx, msg, subj)
	}

	return osaNotification(msg, subj)
}

// display notification with osascript.
func osaNotification(msg string, subj string) error {
	_, err := executableExists(osascript)
	if err != nil {
		return err
	}
	args := []string{
		"-e", "on run argv",
		"-e", "display notification (item 1 of argv) with title (item 2 of argv)",
		"-e", "end run",
		"--", msg, subj,
	}

	return execNotification(osascript, args)
}

// exec notification program with passed arguments.
func execNotification(executable string, args []string) error {
	cmd := execCommand(executable, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()

	return nil
}

// display notification with terminal-notifier.
func tnNotification(ctx context.Context, msg string, subj string) error {
	return execNotification(terminalNotifier, buildTerminalNotifierArgs(msg, subj, iconURI(ctx)))
}

// check if executable exists.
func executableExists(executable string) (bool, error) {
	_, err := execLookPath(executable)
	if err != nil {
		return false, err
	}

	return true, nil
}
