package audit

import (
	"context"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/muesli/crunchy"
)

// Single runs a password strength audit on a single password.
func Single(ctx context.Context, password string) {
	validator := crunchy.NewValidator()
	if err := validator.Check(password); err != nil {
		out.Printf(ctx, "Warning: %s", err)
	}
}
