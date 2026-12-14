package action

import (
	"context"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
)

// displayName returns a store-supplied name or value for stdout. A terminal
// gets it without control characters. A pipe or a file gets the exact bytes,
// because scripts pass names back to gopass.
func displayName(ctx context.Context, name string) string {
	if !ctxutil.IsTerminal(ctx) {
		return name
	}

	return out.Untrusted(name).String()
}

// displayText is displayName for multi-line content: it keeps newlines and tabs.
func displayText(ctx context.Context, text string) string {
	if !ctxutil.IsTerminal(ctx) {
		return text
	}

	return out.UntrustedText(text).String()
}
