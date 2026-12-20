package age

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"filippo.io/age"
	"filippo.io/age/plugin"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/termio"
)

// pluginName returns the name of the age plugin that handles the recipient r,
// or "" if r needs no plugin.
func pluginName(r string) string {
	var (
		name string
		err  error
	)

	switch {
	case strings.HasPrefix(r, "age1tag1"), strings.HasPrefix(r, "age1tagpq1"), strings.HasPrefix(r, "age1pq1"):
		return ""
	case strings.HasPrefix(r, "age1") && strings.Count(r, "1") > 1:
		name, _, err = plugin.ParseRecipient(r)
	case strings.HasPrefix(r, "AGE-PLUGIN"):
		name, _, err = plugin.ParseIdentity(r)
	}
	if err != nil {
		return ""
	}

	return strings.ToLower(name)
}

// checkPlugins returns an error if one of recipients needs an age plugin the
// user did not allow. Encrypting to such a recipient runs age-plugin-<name>
// from PATH, and the recipients come from the store. A plugin is allowed if
// one of the user's own identities uses it or if age.plugins in the user
// config lists it.
func (a *Age) checkPlugins(ctx context.Context, recipients []string, own []age.Recipient) error {
	if a.identityProvider(ctx) != nil {
		for _, r := range recipients {
			if name := pluginName(r); name != "" {
				return fmt.Errorf("age plugin %q is not supported when an identity provider is active", name)
			}
		}

		return nil
	}

	a.pluginMu.Lock()
	defer a.pluginMu.Unlock()

	listed := strings.FieldsFunc(config.UserString(ctx, "age.plugins"), func(r rune) bool {
		return r == ',' || unicode.IsSpace(r)
	})

	allowed := make(map[string]bool, len(listed)+len(own))
	for _, name := range listed {
		allowed[strings.ToLower(name)] = true
	}
	for _, r := range own {
		if s, ok := r.(fmt.Stringer); ok {
			allowed[pluginName(s.String())] = true
		}
	}

	for _, r := range recipients {
		name := pluginName(r)
		if name == "" || allowed[name] {
			continue
		}

		listed = append(listed, name)
		value := strings.Join(listed, ",")
		if !confirmPlugin(ctx, name) {
			return fmt.Errorf("a recipient needs the age plugin %q, which runs the program age-plugin-%s. To allow it, run: gopass config age.plugins %s", name, name, value)
		}

		allowed[name] = true
		cfg, _ := config.FromContext(ctx)
		if err := cfg.Set("", "age.plugins", value); err != nil {
			debug.Log("failed to save age.plugins: %s", err)
		}
	}

	return nil
}

func confirmPlugin(ctx context.Context, name string) bool {
	if !ctxutil.IsAlwaysYes(ctx) && !ctxutil.IsInteractive(ctx) {
		return false
	}

	return termio.AskForConfirmation(ctx, fmt.Sprintf("A recipient of this store needs the age plugin %q. Encrypting to it runs the program age-plugin-%s from your PATH. Allow this plugin from now on?", name, name))
}
