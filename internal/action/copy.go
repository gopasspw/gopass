package action

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/urfave/cli/v3"
)

// Copy the contents of a file to another one.
func (s *secretHandler) Copy(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	force := cmd.Bool("force")
	ctx = ctxutil.WithForce(ctx, force)

	if cmd.Args().Len() != 2 {
		return exit.Error(exit.Usage, nil, "Usage: %s cp <FROM> <TO>", s.Name)
	}

	from := cmd.Args().Get(0)
	to := cmd.Args().Get(1)

	if err := s.validateCopyMoveTarget(ctx, to); err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}

	// Check for custom commit message
	commitMsg := fmt.Sprintf("Copy %s to %s", from, to)
	if cmd.IsSet("commit-message") {
		commitMsg = cmd.String("commit-message")
	}
	if cmd.Bool("interactive-commit") {
		commitMsg = ""
	}
	ctx = ctxutil.WithCommitMessage(ctx, commitMsg)

	return s.copy(ctx, from, to, force)
}

func (s *secretHandler) copy(ctx context.Context, from, to string, force bool) error {
	if !s.Store.Exists(ctx, from) && !s.Store.IsDir(ctx, from) {
		return exit.Error(exit.NotFound, nil, "%s does not exist", from)
	}

	return s.copyRegular(ctx, from, to, force)
}

func (s *secretHandler) copyRegular(ctx context.Context, from, to string, force bool) error {
	if err := s.confirmOverwriteDest(ctx, from, to, force); err != nil {
		return err
	}

	if err := s.Store.Copy(ctx, from, to); err != nil {
		return exit.Error(exit.IO, err, "failed to copy from %q to %q", from, to)
	}

	return nil
}

func (s *secretHandler) validateCopyMoveTarget(ctx context.Context, to string) error {
	if to == "." || to == "/" {
		return nil
	}

	cleanTo := strings.TrimSuffix(to, "/")
	if cleanTo == "" {
		return fmt.Errorf("invalid destination %q", to)
	}

	// Moving/copying into a mount root (e.g. "gopass mv foo sub1" or "sub1/") is valid.
	if s.Store.MountPoint(cleanTo) == cleanTo && s.Store.IsDir(ctx, cleanTo) {
		return nil
	}

	return s.Store.ValidateSecretName(cleanTo)
}

func (s *secretHandler) confirmOverwriteDest(ctx context.Context, from, to string, force bool) error {
	if force {
		return nil
	}

	dstIsDir := s.Store.IsDir(ctx, to)
	if s.Store.Exists(ctx, to) && !dstIsDir {
		if !termio.AskForConfirmation(ctx, fmt.Sprintf("%s already exists. Overwrite it?", out.Untrusted(to))) {
			return exit.Error(exit.Aborted, nil, "not overwriting your current secret")
		}

		return nil
	}

	if !dstIsDir && to != "." && to != "/" {
		return nil
	}

	cleanTo := strings.TrimSuffix(to, "/")
	if to == "." || to == "/" {
		cleanTo = ""
	}

	srcIsDir := s.Store.IsDir(ctx, from) && !s.Store.Exists(ctx, from)
	if !srcIsDir {
		dst := path.Base(from)
		if cleanTo != "" {
			dst = path.Join(cleanTo, dst)
		}
		if s.Store.Exists(ctx, dst) {
			if !termio.AskForConfirmation(ctx, fmt.Sprintf("%s already exists. Overwrite it?", out.Untrusted(dst))) {
				return exit.Error(exit.Aborted, nil, "not overwriting your current secret")
			}
		}

		return nil
	}

	entries, err := s.Store.List(ctx, tree.INF)
	if err != nil {
		return nil
	}
	prefix := strings.TrimSuffix(from, "/") + "/"
	for _, src := range entries {
		if !strings.HasPrefix(src, prefix) {
			continue
		}
		// Moving or copying to the root drops the source folder from the
		// name, see computeMoveDestination in internal/store/root.
		dst := strings.TrimPrefix(src, prefix)
		if cleanTo != "" {
			dst = path.Join(cleanTo, src)
		}
		if s.Store.Exists(ctx, dst) {
			if !termio.AskForConfirmation(ctx, fmt.Sprintf("%s already exists. Overwrite existing entries in %s?", out.Untrusted(dst), out.Untrusted(to))) {
				return exit.Error(exit.Aborted, nil, "not overwriting your current secret")
			}

			return nil
		}
	}

	return nil
}
