package ageagent

import (
	"context"

	"github.com/gopasspw/gopass/internal/backend/crypto/age/agent"
)

// Serve runs the age agent in the foreground. It returns nil on SIGINT,
// SIGTERM or a client quit, and ctx.Err() if context cancellation stops it.
// If the host also cancels ctx on SIGINT or SIGTERM (e.g. with signal.NotifyContext),
// Serve may return either nil or context.Canceled, whichever is handled first.
// It writes the startup notice to stderr, leaving stdout free for the host.
// Embedders using [WithSelfLauncher] must expose Serve as `age agent start`.
func Serve(ctx context.Context) error {
	return agent.Serve(ctx)
}
