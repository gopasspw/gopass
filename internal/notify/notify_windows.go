//go:build windows

package notify

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"

	"github.com/gopasspw/gopass/internal/config"
	"golang.org/x/sys/windows"
)

// Notify displays a desktop notification through msg scoped to the current
// Windows session.
func Notify(ctx context.Context, subj, msg string) error {
	if os.Getenv("GOPASS_NO_NOTIFY") != "" || !config.UserBool(ctx, "core.notifications") {
		return nil
	}
	winmsg, err := exec.LookPath("msg")
	if err != nil {
		return err
	}

	// msg * would show the message in every session on the host.
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		return fmt.Errorf("failed to find the current session: %w", err)
	}

	cmd := exec.Command(
		winmsg,
		strconv.FormatUint(uint64(session), 10),
		"/TIME:3",
		stripControlChars(subj, false)+"\n\n"+stripControlChars(msg, true),
	)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()

	return nil
}
