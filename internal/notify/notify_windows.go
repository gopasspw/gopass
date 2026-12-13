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

// Notify displays a desktop notification through msg
func Notify(ctx context.Context, subj, msg string) error {
	if os.Getenv("GOPASS_NO_NOTIFY") != "" || !config.Bool(ctx, "core.notifications") {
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

	return exec.Command(
		winmsg,
		strconv.FormatUint(uint64(session), 10),
		"/TIME:3",
		subj+"\n\n"+msg,
	).Start()
}
