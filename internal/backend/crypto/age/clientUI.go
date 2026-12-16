package age

import (
	"context"
	"fmt"

	"filippo.io/age/plugin"
	"github.com/gopasspw/gopass/internal/cui"
	"github.com/gopasspw/gopass/internal/notify"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/termio"
)

var pluginTerminalUI = &plugin.ClientUI{
	DisplayMessage: func(name, message string) error {
		ctx := context.Background()
		safeName := out.Untrusted(name).String()
		safeMsg := out.Untrusted(message).String()
		// Stderr, so a message such as "touch your token" does not end up in the secret that show prints on stdout.
		out.Printf(out.ToStderr(ctx), "%s plugin: %s", safeName, safeMsg)
		// A caller without a terminal, such as a launcher menu, would otherwise never see the token ask for a touch.
		_ = notify.Notify(ctx, "gopass: age-plugin-"+safeName, safeMsg)

		return nil
	},
	RequestValue: func(name, message string, secret bool) (string, error) {
		safeName := out.Untrusted(name).String()
		safeMsg := out.Untrusted(message).String()
		var err error
		defer func() {
			if err != nil {
				out.Warningf(context.Background(), "could not read value for age-plugin-%s: %v", safeName, err)
			}
		}()
		var value string
		if secret {
			value, err = pluginSecret(context.Background(), safeName, safeMsg)
		} else {
			value, err = termio.AskForString(context.Background(), safeMsg, "")
		}

		return value, err
	},
	Confirm: func(name, message, yes, no string) (bool, error) {
		safeMsg := out.Untrusted(message).String()
		safeYes := out.Untrusted(yes).String()
		safeNo := out.Untrusted(no).String()
		choices := []string{safeYes}
		if safeNo != "" {
			choices = append(choices, safeNo)
		}
		action, idx := cui.GetSelection(context.Background(), safeMsg, choices)
		switch action {
		case "default":
			return idx == 0, nil
		case "aborted":
			return false, fmt.Errorf("plugin confirmation aborted")
		default:
			return false, fmt.Errorf("plugin confirmation unavailable: %s", action)
		}
	},

	WaitTimer: func(name string) {
		out.Warningf(context.Background(), "waiting on %s plugin...", out.Untrusted(name))
	},
}
