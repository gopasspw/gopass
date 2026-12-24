package leaf

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/cache"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/xhit/go-str2duration/v2"
)

// DefaultAutoPushInterval is the default minimum time between automatic pushes
// to a store's remote.
const DefaultAutoPushInterval = time.Minute

var (
	autoPushMu  sync.Mutex
	autoPushNow = time.Now
)

// ParseAutoPushInterval parses the value of autopush.interval.
// An empty string returns DefaultAutoPushInterval. A plain integer is
// interpreted as seconds (0 disables throttling), and duration strings such as
// "30s", "1m", "5m", or "1h" are parsed with str2duration.
func ParseAutoPushInterval(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return DefaultAutoPushInterval, nil
	}

	if secs, err := strconv.ParseInt(s, 10, 64); err == nil {
		if secs < 0 {
			return DefaultAutoPushInterval, fmt.Errorf("autopush.interval must not be negative: %q", raw)
		}
		const maxSeconds = math.MaxInt64 / int64(time.Second)
		if secs > maxSeconds {
			return time.Duration(math.MaxInt64), nil
		}

		return time.Duration(secs) * time.Second, nil
	}

	d, err := str2duration.ParseDuration(s)
	if err != nil {
		return DefaultAutoPushInterval, fmt.Errorf("invalid autopush.interval %q: %w", raw, err)
	}
	if d < 0 {
		return DefaultAutoPushInterval, fmt.Errorf("autopush.interval must not be negative: %q", raw)
	}

	return d, nil
}

// AutoPush pushes storage to its default remote and branch when core.autopush
// is enabled, respecting autopush.interval to avoid pushing on every call in
// tight loops. Missing repositories, missing remotes, and unsupported backends
// are ignored without recording a push timestamp.
func AutoPush(ctx context.Context, storage backend.Storage, alias string) error {
	if storage == nil {
		return nil
	}

	ctx = config.WithMount(ctx, alias)
	if !config.Bool(ctx, "core.autopush") {
		debug.Log("not pushing to git remote, core.autopush is false")

		return nil
	}

	if ctxutil.IsNoNetwork(ctx) {
		debug.Log("Skipping network ops. NoNetwork=true")

		return nil
	}

	interval := resolveAutoPushInterval(ctx, true)
	key := autoPushCacheKey(storage.Path())
	if interval > 0 && key != "" {
		if last, ok := readLastAutoPush(key); ok {
			elapsed := currentTime().Sub(last)
			if elapsed >= 0 && elapsed < interval {
				name := displayMount(alias)
				intervalStr := formatAutoPushDuration(interval, interval)
				remaining := formatAutoPushDuration(interval-elapsed, interval)
				debug.Log("skipping auto-push for %s (last push attempt %s ago; interval %s)", name, elapsed, interval)
				out.Noticef(out.ToStderr(ctx), "Skipping auto-push for %s (throttled by autopush.interval=%s; next push in %s). Run 'gopass sync' to push now.", out.Untrusted(name), intervalStr, remaining)

				return nil
			}
		}
	}

	debug.Log("pushing to remote ...")

	err := storage.Push(ctx, "", "")
	if isIgnoredPushError(err) {
		return nil
	}

	// Record real push attempts (including remote errors such as offline or
	// rate-limit responses) so repeated writes in a loop do not keep stalling
	// on or hammering the remote.
	if interval > 0 && key != "" {
		writeLastAutoPush(key, currentTime())
	}

	if err != nil {
		return err
	}

	debug.Log("pushed to remote")

	return nil
}

// RecordAutoPush records the current time as the last push for storage when
// autopush throttling is enabled. Cache write errors are logged and ignored so
// a successful push never fails because of local cache state.
func RecordAutoPush(ctx context.Context, storage backend.Storage) {
	if storage == nil || ctxutil.IsNoNetwork(ctx) {
		return
	}

	if resolveAutoPushInterval(ctx, false) <= 0 {
		return
	}

	key := autoPushCacheKey(storage.Path())
	if key == "" {
		return
	}

	writeLastAutoPush(key, currentTime())
}

func resolveAutoPushInterval(ctx context.Context, warn bool) time.Duration {
	raw := config.UserMountString(ctx, "autopush.interval")
	interval, err := ParseAutoPushInterval(raw)
	if err != nil {
		if warn {
			out.Warningf(ctx, "Failed to parse autopush.interval %q: %s (using default %s)", out.Untrusted(raw), err, DefaultAutoPushInterval)
		} else {
			debug.Log("failed to parse autopush.interval %q: %s", raw, err)
		}
	}

	return interval
}

func isIgnoredPushError(err error) bool {
	switch {
	case errors.Is(err, store.ErrGitNotInit):
		debug.Log("Git not initialized. Ignoring.")

		return true
	case errors.Is(err, store.ErrGitNoRemote):
		debug.Log("Git has no remote. Ignoring.")

		return true
	case errors.Is(err, backend.ErrNotSupported):
		debug.Log("Push not supported by storage backend. Ignoring.")

		return true
	default:
		return false
	}
}

func currentTime() time.Time {
	autoPushMu.Lock()
	fn := autoPushNow
	autoPushMu.Unlock()

	return fn()
}

func autoPushCacheKey(storagePath string) string {
	if strings.TrimSpace(storagePath) == "" {
		return ""
	}
	p := fsutil.CleanPath(storagePath)
	if p == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}

	return filepath.Clean(p)
}

func readLastAutoPush(key string) (time.Time, bool) {
	autoPushMu.Lock()
	defer autoPushMu.Unlock()

	c, err := cache.NewOnDisk("autopush", 0)
	if err != nil {
		debug.Log("failed to init autopush cache: %s", err)

		return time.Time{}, false
	}

	res, err := c.Get(key)
	if err != nil || len(res) < 1 {
		return time.Time{}, false
	}

	ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(res[0]))
	if err != nil {
		debug.Log("failed to parse autopush timestamp %q: %s", res[0], err)

		return time.Time{}, false
	}

	return ts, true
}

func writeLastAutoPush(key string, ts time.Time) {
	autoPushMu.Lock()
	defer autoPushMu.Unlock()

	c, err := cache.NewOnDisk("autopush", 0)
	if err != nil {
		debug.Log("failed to init autopush cache: %s", err)

		return
	}

	if err := c.Set(key, []string{ts.UTC().Format(time.RFC3339Nano)}); err != nil {
		debug.Log("failed to record autopush timestamp: %s", err)
	}
}

func formatAutoPushDuration(d, interval time.Duration) string {
	if interval < time.Second {
		r := d.Round(time.Millisecond)
		if r < time.Millisecond {
			return "<1ms"
		}

		return r.String()
	}

	r := d.Round(time.Second)
	if r < time.Second {
		return "<1s"
	}

	return r.String()
}

func displayMount(alias string) string {
	if alias == "" {
		return "<root>"
	}

	return alias
}
