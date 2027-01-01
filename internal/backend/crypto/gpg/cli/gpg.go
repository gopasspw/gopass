// Package cli implements a GPG CLI crypto backend.
package cli

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg/gpgconf"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/debug"
	lru "github.com/hashicorp/golang-lru/v2"
)

var (
	// defaultArgs contains the default GPG args for non-interactive use. Note: Do not use '--batch'
	// as this will disable (necessary) passphrase questions!
	defaultArgs = []string{"--quiet", "--yes", "--compress-algo=none", "--no-encrypt-to", "--no-auto-check-trustdb", "--auto-key-locate=local"}
	// Ext is the file extension used by this backend.
	Ext = "gpg"
	// IDFile is the name of the recipients file used by this backend.
	IDFile = ".gpg-id"
	// Name is the name of this backend.
	Name = "gpg"
	// Timeout is the time allow for gpg invocations to complete.
	Timeout = time.Minute
	// MaxOutput is the most bytes gopass accepts from a single gpg invocation.
	// Compressed input can expand without bound.
	MaxOutput = 512 << 20
)

// GPG is a gpg wrapper.
type GPG struct {
	binary    string
	args      []string
	userArgs  []string
	keysMu    sync.RWMutex
	pubKeys   gpg.KeyList
	privKeys  gpg.KeyList
	listCache *lru.TwoQueueCache[string, gpg.KeyList]
	throwKids bool
	maxOutput int // overrides MaxOutput, for tests
}

// maxGPGTimeoutSeconds is the largest number of seconds that can be multiplied
// by time.Second without overflowing int64 (time.Duration).
const maxGPGTimeoutSeconds = math.MaxInt64 / int64(time.Second)

// timeoutFromContext returns the maximum duration a gpg invocation may take.
// It defaults to Timeout and can be overridden with the user-scoped gpg.timeout
// config option, in seconds. A value of zero (or less) disables the deadline,
// so slow passphrase entry is never cut short. Values that would overflow
// time.Duration are clamped to math.MaxInt64.
func timeoutFromContext(ctx context.Context) time.Duration {
	raw := strings.TrimSpace(config.UserString(ctx, "gpg.timeout"))
	if raw == "" {
		return Timeout
	}

	secs, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) && !strings.HasPrefix(raw, "-") {
			return time.Duration(math.MaxInt64)
		}

		return Timeout
	}
	if secs <= 0 {
		return 0
	}
	if secs > maxGPGTimeoutSeconds {
		return time.Duration(math.MaxInt64)
	}

	return time.Duration(secs) * time.Second
}

// withTimeout bounds the given context by the configured gpg.timeout. A zero
// timeout leaves the context without its own deadline.
func withTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return context.WithCancel(ctx)
	}

	return context.WithTimeout(ctx, timeout)
}

// Config is the gpg wrapper config.
type Config struct {
	Binary string
	Args   []string
	Umask  int
}

// New creates a new GPG wrapper.
func New(ctx context.Context, cfg Config) (*GPG, error) {
	// File permissions are enforced atomically per file in storage backends
	// rather than mutating the process-wide umask (which is not thread-safe
	// in library/daemon callers).

	// make sure GPG_TTY is set (if possible)
	if gt := os.Getenv("GPG_TTY"); gt == "" {
		if t := gpgconf.TTY(); t != "" {
			_ = os.Setenv("GPG_TTY", t)
		}
	}

	gcfg, err := gpgconf.Config()
	if err != nil {
		debug.Log("failed to read GPG config: %s", err)
	}
	_, hasThrowKids := gcfg["throw-keyids"]

	args := make([]string, 0, len(defaultArgs)+len(cfg.Args))
	args = append(args, defaultArgs...)
	args = append(args, cfg.Args...)

	g := &GPG{
		binary:    "gpg",
		args:      args,
		userArgs:  slices.Clone(cfg.Args),
		throwKids: hasThrowKids,
	}

	cache, err := lru.New2Q[string, gpg.KeyList](1024)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize the LRU cache: %w", err)
	}
	g.listCache = cache

	bin, err := gpgconf.Binary(ctx, cfg.Binary)
	if err != nil {
		return nil, fmt.Errorf("failed to detect binary: %w", err)
	}

	g.binary = bin
	debug.Log("binary detected as %s", bin)

	return g, nil
}

// Initialized always returns nil.
func (g *GPG) Initialized(ctx context.Context) error {
	return nil
}

// Name returns gpg.
func (g *GPG) Name() string {
	return Name
}

// Ext returns gpg.
func (g *GPG) Ext() string {
	return Ext
}

// IDFile returns .gpg-id.
func (g *GPG) IDFile() string {
	return IDFile
}

// Concurrency returns 1 to avoid concurrency issues
// with many GPG setups.
func (g *GPG) Concurrency() int {
	return 1
}

// NeedsPublicKeyImport returns true because GPG manages public keys in a
// local keyring that must be populated by importing keys.
func (g *GPG) NeedsPublicKeyImport() bool {
	return true
}

// Binary returns the GPG binary location.
func (g *GPG) Binary() string {
	if g == nil {
		return ""
	}

	return g.binary
}

// String implements fmt.Stringer.
func (g *GPG) String() string {
	var sb strings.Builder
	sb.WriteString("gpgcli(")
	if g == nil {
		sb.WriteString("<nil>)")

		return sb.String()
	}
	sb.WriteString("binary:")
	sb.WriteString(g.binary)
	sb.WriteString(",args: [")
	sb.WriteString(strings.Join(g.args, " "))
	sb.WriteString("])")

	return sb.String()
}
