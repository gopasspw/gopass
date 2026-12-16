package action

import (
	"context"
	"fmt"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/urfave/cli/v3"
)

// Link creates a symlink.
func (s *secretHandler) Link(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	from := cmd.Args().Get(0)
	to := cmd.Args().Get(1)

	if from == "" || to == "" {
		return exit.Error(exit.Usage, nil, "Usage: link <from> <to>")
	}

	if err := s.Store.ValidateSecretName(from); err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}
	if err := s.Store.ValidateSecretName(to); err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}

	if s.Store.Exists(ctx, to) && !termio.AskForConfirmation(ctx, fmt.Sprintf("%s already exists. Overwrite it?", out.Untrusted(to))) {
		return exit.Error(exit.Aborted, nil, "not overwriting your current secret")
	}

	return s.Store.Link(ctx, from, to)
}
