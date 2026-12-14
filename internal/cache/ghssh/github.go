// Package ghssh provides a cache for github ssh keys.
// It fetches the keys from github and caches them on disk.
package ghssh

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

var httpClient = &http.Client{
	Transport: &http.Transport{
		TLSClientConfig: &tls.Config{
			// enforce TLS 1.3
			MinVersion: tls.VersionTLS13,
		},
	},
}

var baseURL = "https://github.com"

// maxKeysSize is the most bytes read from a key list response.
const maxKeysSize = 1 << 20

// userRE matches a GitHub user name. Anything else must not reach the URL or
// the cache file name.
var userRE = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}$`)

// ListKeys returns the public keys for a github user. It will
// cache results up to a configurable amount of time (default: 6h).
//
// The first key list seen for a user is accepted as it is. Keys that GitHub
// adds later are only returned once Confirm accepts them. A key that GitHub no
// longer lists is dropped at the next fetch.
func (c *Cache) ListKeys(ctx context.Context, user string) ([]string, error) {
	if !userRE.MatchString(user) {
		return nil, fmt.Errorf("invalid GitHub user name %q", user)
	}

	pk, err := c.disk.Get(user)
	if err != nil {
		debug.Log("failed to fetch %s from cache: %s", user, err)
	}

	if !c.stale(user) {
		if len(pk) > 0 {
			return pk, nil
		}
		if err := c.failure(user); err != nil {
			return nil, err
		}
	}

	keys, err := c.update(ctx, user, pk)
	c.failed(user, err)

	return keys, err
}

// update fetches the keys of the user and stores the accepted ones. pk are the
// cached keys, which it returns if the fetch fails.
func (c *Cache) update(ctx context.Context, user string, pk []string) ([]string, error) {
	keys, err := c.fetchKeys(ctx, user)
	// Also after a failure, so that a run without network asks once per user.
	c.fetched(user)
	if err != nil {
		if len(pk) > 0 {
			out.Warningf(ctx, "Failed to fetch the SSH keys of %s from GitHub, using the cached keys: %s", user, err)

			return pk, nil
		}

		return nil, err
	}

	if len(keys) < 1 {
		_ = c.disk.Remove(user)

		return nil, fmt.Errorf("key not found")
	}

	keys, added := c.acceptedKeys(ctx, user, keys)
	if len(keys) < 1 {
		_ = c.disk.Remove(user)

		return nil, fmt.Errorf("GitHub lists none of the accepted SSH keys of %s", user)
	}
	_ = c.disk.Set(user, keys)
	if len(added) > 0 {
		_ = c.pending.Set(user, added)
	} else {
		_ = c.pending.Remove(user)
	}

	return keys, nil
}

// acceptedKeys returns the accepted keys among keys, and the ones that were
// not accepted.
func (c *Cache) acceptedKeys(ctx context.Context, user string, keys []string) ([]string, []string) {
	var pending []string
	if old, err := c.accepted.Get(user); err == nil {
		var added, kept []string
		for _, k := range keys {
			switch {
			case k == "":
			case slices.Contains(old, k):
				kept = append(kept, k)
			default:
				added = append(added, k)
			}
		}

		if len(added) > 0 && (c.Confirm == nil || !c.Confirm(ctx, user, added)) {
			out.Warningf(ctx, "GitHub lists %d new SSH key(s) for %s. Not encrypting to them until you accept them: run a command that encrypts for github:%s in a terminal, or pass --yes.", len(added), user, user)

			keys, pending = kept, added
		}
	}

	if len(keys) < 1 {
		return nil, pending
	}
	if err := c.accepted.Set(user, keys); err != nil {
		debug.Log("failed to remember accepted keys for %s: %s", user, err)
	}

	return keys, pending
}

// fetchKeys returns the public keys for a github user.
func (c *Cache) fetchKeys(ctx context.Context, user string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	url := fmt.Sprintf("%s/%s.keys", baseURL, user)
	debug.Log("fetching public keys for %s from github: %s", user, url)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to fetch keys from %s: %s", url, resp.Status)
	}

	out := make([]string, 0, 5)
	scanner := bufio.NewScanner(io.LimitReader(resp.Body, maxKeysSize))

	for scanner.Scan() {
		out = append(out, strings.TrimSpace(scanner.Text()))
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("failed to read keys from %s: %w", url, err)
	}

	return out, nil
}
