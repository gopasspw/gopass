package age

import (
	"context"
	"fmt"
	"strings"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"filippo.io/age/plugin"
	"filippo.io/age/tag"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/set"
	"github.com/gopasspw/gopass/pkg/termio"
)

// FindRecipients returns all list of usable recipient key IDs matching the search strings.
// For native age keys this is a no-op since they are self-contained (i.e. the ID is the full key already).
// But for SSH keys, especially GitHub indirections, an extra step is necessary.
func (a *Age) FindRecipients(ctx context.Context, search ...string) ([]string, error) {
	rs := set.New[string]()

	for _, key := range search {
		switch {
		case strings.HasPrefix(key, "github:"):
			// look up any "github:<username>" style public SSH keys
			pks, err := a.ghCache.ListKeys(ctx, strings.TrimPrefix(key, "github:"))
			if err != nil {
				debug.Log("Failed to get key %s from github: %s", key, err)

				continue
			}

			rs.Add(pks...)
		case strings.HasPrefix(key, "ssh-"):
			// add ssh public keys as-is
			rs.Add(key)
		case strings.HasPrefix(key, "age1"):
			// add any regular age public keys as-is
			rs.Add(key)
		default:
			debug.Log("ignoring unknown key: %s", key)
		}
	}

	debug.Log("found usable keys for %q: %q ", search, rs)

	return rs.Elements(), nil
}

// NamesKeySet reports whether id names the SSH keys of a GitHub user.
func (a *Age) NamesKeySet(id string) bool {
	return strings.HasPrefix(id, "github:")
}

// RefreshRecipients makes the next lookup of each github: recipient fetch its
// keys again instead of using the cached list.
func (a *Age) RefreshRecipients() {
	a.ghCache.Refresh()
}

func (a *Age) parseRecipients(ctx context.Context, recipients []string) ([]age.Recipient, error) {
	ret := make([]age.Recipient, 0, len(recipients))
	for _, r := range recipients {
		switch {
		case strings.HasPrefix(r, "age1tag1") || strings.HasPrefix(r, "age1tagpq1"):
			id, err := tag.ParseRecipient(r)
			if err != nil {
				debug.Log("Failed to parse recipient %q as tag: %s", r, err)

				continue
			}
			ret = append(ret, id)

		case strings.HasPrefix(r, "age1pq1"):
			id, err := age.ParseHybridRecipient(r)
			if err != nil {
				debug.Log("Failed to parse recipient %q as Hybrid: %s", r, err)

				continue
			}
			ret = append(ret, id)

		case strings.HasPrefix(r, "age1") && strings.Count(r, "1") > 1:
			pid, err := plugin.NewRecipient(r, pluginTerminalUI)
			if err != nil {
				debug.Log("Failed to parse recipient %q as an age plugin: %s", out.Secret(r), err)

				continue
			}
			ret = append(ret, &wrappedRecipient{rec: pid, encoding: r})

		case strings.HasPrefix(r, "age1"):
			id, err := age.ParseX25519Recipient(r)
			if err != nil {
				debug.Log("Failed to parse recipient %q as X25519: %s", r, err)

				continue
			}
			ret = append(ret, id)

		case strings.HasPrefix(r, "ssh-"):
			id, err := agessh.ParseRecipient(r)
			if err != nil {
				debug.Log("Failed to parse recipient %q as SSH: %s", r, err)

				continue
			}
			ret = append(ret, id)

		case strings.HasPrefix(r, "github:"):
			out.Warning(ctx, "github recipient support has been removed from age, consider switching to native keys")
			pks, err := a.ghCache.ListKeys(ctx, strings.TrimPrefix(r, "github:"))
			if err != nil {
				return ret, err
			}
			for _, pk := range pks {
				id, err := agessh.ParseRecipient(pk)
				if err != nil {
					debug.Log("Failed to parse GitHub recipient %q for key %q: %s", r, pk, err)

					continue
				}
				ret = append(ret, id)
			}

		// a special case to support the case where plugin users decided to use the plugin identity itself as a recipient
		// when running the `gopass age identities add` command.
		case strings.HasPrefix(r, "AGE-PLUGIN"):
			pid, err := plugin.NewIdentity(r, pluginTerminalUI)
			if err != nil {
				debug.Log("Failed to parse identity as an age plugin: %s", err)

				continue
			}
			ret = append(ret, &wrappedRecipient{rec: pid.Recipient(), encoding: r})

		default:
			debug.Log("Unknown age recipient %q failed parsing", out.Secret(r))
		}
	}

	return ret, nil
}

// confirmGitHubKeys asks whether keys that GitHub newly lists for a user may
// become recipients. Without a terminal the answer is no.
func confirmGitHubKeys(ctx context.Context, user string, added []string) bool {
	if !ctxutil.IsAlwaysYes(ctx) && !ctxutil.IsInteractive(ctx) {
		return false
	}

	var keys strings.Builder
	for _, key := range added {
		fmt.Fprintln(&keys, out.Untrusted(key))
	}

	return termio.AskForConfirmation(ctx, fmt.Sprintf("GitHub lists new SSH keys for %s:\n%sEncrypt to them from now on?", out.Untrusted(user), &keys))
}
