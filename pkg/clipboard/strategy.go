package clipboard

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// UnclipRequest carries the non-secret parameters required to schedule
// automatic clipboard clearing after CopyTo.
// Checksum is the Argon2id hash of the copied value (never the raw secret).
type UnclipRequest struct {
	Name     string
	Checksum string
	Timeout  int
}

// SafeStr returns a log-safe representation of the request with the checksum
// redacted.
func (r UnclipRequest) SafeStr() string {
	return fmt.Sprintf("UnclipRequest{Name: %q, Checksum: (elided), Timeout: %d}", r.Name, r.Timeout)
}

// UnclipStrategy schedules automatic clipboard clearing after CopyTo.
// Implementations receive the Argon2id checksum of the copied value (never
// the raw secret) and should invoke Clear(ctx, req.Name, req.Checksum, false)
// once req.Timeout seconds have elapsed.
type UnclipStrategy interface {
	ScheduleUnclip(ctx context.Context, req UnclipRequest) error
}

// UnclipStrategyFunc adapts a function to the UnclipStrategy interface.
type UnclipStrategyFunc func(ctx context.Context, req UnclipRequest) error

// ScheduleUnclip invokes f(ctx, req).
func (f UnclipStrategyFunc) ScheduleUnclip(ctx context.Context, req UnclipRequest) error {
	return f(ctx, req)
}

// UnclipArgsFunc builds the command-line arguments passed to os.Executable()
// by ScheduleDetachedUnclip for the given timeout (in seconds).
// Returning an empty slice or an error aborts spawning the helper.
type UnclipArgsFunc func(timeout int) ([]string, error)

type contextKey int

const (
	ctxKeyUnclipStrategy contextKey = iota
	ctxKeyUnclipArgs
)

var (
	defaultUnclipStrategyMu sync.RWMutex
	defaultUnclipStrategy   UnclipStrategy
)

// WithUnclipStrategy returns a child context that delegates automatic
// clipboard clearing in CopyTo to strategy instead of the default detached
// CLI `unclip` subprocess. Passing nil clears the context-level override.
func WithUnclipStrategy(ctx context.Context, strategy UnclipStrategy) context.Context {
	return context.WithValue(ctx, ctxKeyUnclipStrategy, strategy)
}

// WithUnclipArgs returns a child context that customizes the command-line
// arguments passed to os.Executable() by ScheduleDetachedUnclip (for example,
// `[]string{"--unclip", "--timeout", strconv.Itoa(timeout)}` in a non-CLI
// host binary). Passing nil restores the default CLI arguments
// (`[]string{"unclip", "--timeout", strconv.Itoa(timeout)}`).
//
// If a custom UnclipStrategy is active (via WithUnclipStrategy or
// SetDefaultUnclipStrategy), that strategy takes precedence unless it calls
// ScheduleDetachedUnclip itself.
func WithUnclipArgs(ctx context.Context, fn UnclipArgsFunc) context.Context {
	return context.WithValue(ctx, ctxKeyUnclipArgs, fn)
}

// SetDefaultUnclipStrategy configures the package-wide fallback UnclipStrategy
// used by CopyTo when no per-context strategy is attached via WithUnclipStrategy.
// Passing nil restores the default detached CLI `unclip` subprocess strategy.
func SetDefaultUnclipStrategy(strategy UnclipStrategy) {
	defaultUnclipStrategyMu.Lock()
	defaultUnclipStrategy = strategy
	defaultUnclipStrategyMu.Unlock()
}

func resolveUnclipStrategy(ctx context.Context) UnclipStrategy {
	if s, ok := ctx.Value(ctxKeyUnclipStrategy).(UnclipStrategy); ok && s != nil {
		return s
	}

	defaultUnclipStrategyMu.RLock()
	s := defaultUnclipStrategy
	defaultUnclipStrategyMu.RUnlock()

	return s
}

func resolveUnclipArgs(ctx context.Context, timeout int) ([]string, error) {
	if fn, ok := ctx.Value(ctxKeyUnclipArgs).(UnclipArgsFunc); ok && fn != nil {
		args, err := fn(timeout)
		if err != nil {
			return nil, fmt.Errorf("failed to build unclip arguments: %w", err)
		}
		if len(args) == 0 {
			return nil, fmt.Errorf("unclip arguments must not be empty")
		}
		copied := make([]string, len(args))
		for i, a := range args {
			if strings.ContainsFunc(a, unicode.IsControl) {
				return nil, fmt.Errorf("unclip argument %d contains control characters", i)
			}
			copied[i] = a
		}

		return copied, nil
	}

	return []string{"unclip", "--timeout", strconv.Itoa(timeout)}, nil
}
