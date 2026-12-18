package ageagent

import (
	"context"

	"github.com/gopasspw/gopass/internal/backend/crypto/age/agent"
)

// Serve runs the age agent in the foreground until SIGINT, SIGTERM or a client
// quit. It writes the startup notice to stderr, leaving stdout free for the host.
// Embedders using [WithSelfLauncher] must expose Serve as `age agent start`.
func Serve(ctx context.Context) error {
	return agent.Serve(ctx)
}
