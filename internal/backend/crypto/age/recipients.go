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

// FindRecipients returns a list of usable, validated recipient key IDs matching
// the search strings.
// For native age keys this validates the encoding (since the ID is the full key).
// For SSH keys and GitHub indirections, every returned key is validated.
func (a *Age) FindRecipients(ctx context.Context, search ...string) ([]string, error) {
	if p := a.identityProvider(ctx); p != nil && len(search) == 0 {
		recps, err := p.Recipients(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to get recipients from provider: %w", err)
		}
		search = recps
	}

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

			for _, pk := range pks {
				if _, err := agessh.ParseRecipient(pk); err != nil {
					debug.Log("ignoring invalid GitHub SSH key for %s: %s", key, err)

					continue
				}
				rs.Add(pk)
			}
		case strings.HasPrefix(key, "ssh-"):
			if _, err := agessh.ParseRecipient(key); err != nil {
				debug.Log("ignoring invalid SSH recipient: %s", err)

				continue
			}
			rs.Add(key)
		case strings.HasPrefix(key, "age1"):
			if _, err := a.parseSingleRecipient(ctx, key); err != nil {
				debug.Log("ignoring invalid age recipient %q: %s", out.Secret(key), err)

				continue
			}
			rs.Add(key)
		default:
			debug.Log("ignoring unknown key: %s", out.Secret(key))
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

func (a *Age) parseSingleRecipient(ctx context.Context, r string) ([]age.Recipient, error) {
	switch {
	case strings.HasPrefix(r, "age1tag1") || strings.HasPrefix(r, "age1tagpq1"):
		id, err := tag.ParseRecipient(r)
		if err != nil {
			return nil, fmt.Errorf("failed to parse tag recipient %q: %w", r, err)
		}

		return []age.Recipient{id}, nil

	case strings.HasPrefix(r, "age1pq1"):
		id, err := age.ParseHybridRecipient(r)
		if err != nil {
			return nil, fmt.Errorf("failed to parse hybrid recipient %q: %w", r, err)
		}

		return []age.Recipient{id}, nil

	case strings.HasPrefix(r, "age1") && strings.Count(r, "1") > 1:
		if a.identityProvider(ctx) != nil {
			return nil, fmt.Errorf("age plugin recipients are not supported when an identity provider is active")
		}
		pid, err := plugin.NewRecipient(r, pluginTerminalUI)
		if err != nil {
			return nil, fmt.Errorf("failed to parse plugin recipient: %w", err)
		}

		return []age.Recipient{&wrappedRecipient{rec: pid, encoding: r}}, nil

	case strings.HasPrefix(r, "age1"):
		id, err := age.ParseX25519Recipient(r)
		if err != nil {
			return nil, fmt.Errorf("failed to parse X25519 recipient %q: %w", r, err)
		}

		return []age.Recipient{id}, nil

	case strings.HasPrefix(r, "ssh-"):
		id, err := agessh.ParseRecipient(r)
		if err != nil {
			return nil, fmt.Errorf("failed to parse SSH recipient: %w", err)
		}

		return []age.Recipient{id}, nil

	case strings.HasPrefix(r, "github:"):
		out.Warning(ctx, "github recipient support has been removed from age, consider switching to native keys")
		pks, err := a.ghCache.ListKeys(ctx, strings.TrimPrefix(r, "github:"))
		if err != nil {
			return nil, err
		}
		ret := make([]age.Recipient, 0, len(pks))
		for _, pk := range pks {
			id, err := agessh.ParseRecipient(pk)
			if err != nil {
				return nil, fmt.Errorf("failed to parse GitHub recipient key for %q: %w", r, err)
			}
			ret = append(ret, id)
		}
		if len(ret) == 0 {
			return nil, fmt.Errorf("no usable SSH keys found for %q", r)
		}

		return ret, nil

	// a special case to support the case where plugin users decided to use the plugin identity itself as a recipient
	// when running the `gopass age identities add` command.
	case strings.HasPrefix(r, "AGE-PLUGIN"):
		if a.identityProvider(ctx) != nil {
			return nil, fmt.Errorf("age plugin recipients are not supported when an identity provider is active")
		}
		pid, err := plugin.NewIdentity(r, pluginTerminalUI)
		if err != nil {
			return nil, fmt.Errorf("failed to parse plugin identity recipient: %w", err)
		}

		return []age.Recipient{&wrappedRecipient{rec: pid.Recipient(), encoding: r}}, nil

	default:
		return nil, fmt.Errorf("unknown age recipient format")
	}
}

func (a *Age) parseRecipients(ctx context.Context, recipients []string) ([]age.Recipient, error) {
	ret := make([]age.Recipient, 0, len(recipients))
	for _, r := range recipients {
		parsed, err := a.parseSingleRecipient(ctx, r)
		if err != nil {
			debug.Log("Failed to parse recipient %q: %s", out.Secret(r), err)

			return nil, err
		}
		ret = append(ret, parsed...)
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
