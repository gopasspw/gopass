package action

import (
	"context"
	"os"
	"time"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/clipboard"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/urfave/cli/v3"
)

const maxUnclipTimeout = 86400 // 24 hours

// Unclip tries to erase the content of the clipboard.
func (s *miscHandler) Unclip(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	force := cmd.Bool("force")
	timeout := clampUnclipTimeout(cmd.Int("timeout"))
	name := os.Getenv("GOPASS_UNCLIP_NAME")
	checksum := os.Getenv("GOPASS_UNCLIP_CHECKSUM")
	token := os.Getenv("GOPASS_UNCLIP_TOKEN")

	_ = os.Unsetenv("GOPASS_UNCLIP_NAME")
	_ = os.Unsetenv("GOPASS_UNCLIP_CHECKSUM")
	_ = os.Unsetenv("GOPASS_UNCLIP_TOKEN")

	if token != "" {
		defer clipboard.RemoveUnclipPIDFile(token)
	}

	if timeout > 0 {
		timer := time.NewTimer(time.Second * time.Duration(timeout))
		defer timer.Stop()

		select {
		case <-timer.C:
		case <-ctx.Done():
			return nil
		}
	} else if ctx.Err() != nil {
		return nil
	}

	if !force && !clipboard.IsCurrentUnclipToken(token) {
		return nil
	}

	mp := s.Store.MountPoint(name)
	ctx = config.WithMount(ctx, mp)

	if err := clipboard.Clear(ctx, name, checksum, force); err != nil {
		return exit.Error(exit.IO, err, "Failed to clear clipboard: %s", err)
	}

	return nil
}

func clampUnclipTimeout(timeout int) int {
	if timeout < 0 {
		return 0
	}
	if timeout > maxUnclipTimeout {
		return maxUnclipTimeout
	}

	return timeout
}
