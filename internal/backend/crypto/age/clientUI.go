package age

import (
	"context"

	"filippo.io/age/plugin"
	"github.com/gopasspw/gopass/internal/cui"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/termio"
)

var pluginTerminalUI = &plugin.ClientUI{
	DisplayMessage: func(name, message string) error {
		// Stderr, so a message such as "touch your token" does not end up in the secret that show prints on stdout.
		out.Printf(out.ToStderr(context.Background()), "%s plugin: %s", name, message)

		return nil
	},
	RequestValue: func(name, message string, secret bool) (string, error) {
		var err error
		defer func() {
			if err != nil {
				out.Warningf(context.Background(), "could not read value for age-plugin-%s: %v", name, err)
			}
		}()
		var value string
		if secret {
			value, err = pluginSecret(context.Background(), name, message)
		} else {
			value, err = termio.AskForString(context.Background(), message, "")
		}

		return value, err
	},
	Confirm: func(name, message, yes, no string) (bool, error) {
		rep, _ := cui.GetSelection(context.Background(), message, []string{yes, no})
		if rep == yes {
			return true, nil
		}

		return false, nil
	},

	WaitTimer: func(name string) {
		out.Warningf(context.Background(), "waiting on %s plugin...", name)
	},
}
