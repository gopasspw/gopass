package action

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/cui"
	"github.com/gopasspw/gopass/internal/out"
	si "github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/urfave/cli/v3"
)

// RCSInit initializes a git repo including basic configuration.
func (s *setupHandler) RCSInit(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	store := cmd.String("store")
	un := termio.DetectName(ctx, cmd)
	ue := termio.DetectEmail(ctx, cmd)

	if cmd.IsSet("storage") {
		var err error
		ctx, err = backend.WithStorageBackendString(ctx, cmd.String("storage"))
		if err != nil {
			return exit.Error(exit.Unknown, err, "Failed to set storage backend: %s", err)
		}
	}

	// Resolve the storage backend with the full precedence: --storage flag >
	// GOPASS_GIT_BACKEND > storage.backend config > GitFS default. GitFS is
	// downgraded to the pure-Go go-git backend when no git binary is available.
	ctx = backend.WithStorageBackend(ctx, backend.ResolveGitBackend(ctx, backend.GitFS))

	if err := s.rcsInit(ctx, store, un, ue); err != nil {
		return exit.Error(exit.Git, err, "failed to initialize %s: %s", backend.StorageBackendName(backend.GetStorageBackend(ctx)), err)
	}

	return nil
}

func (s *setupHandler) rcsInit(ctx context.Context, store, un, ue string) error {
	be := backend.GetStorageBackend(ctx)
	// TODO this should rather ask s.Store if it HasRCSInit or something.
	if be == backend.FS {
		debug.V(1).Log("No RCS init for FS backend")

		return nil
	}

	bn := backend.StorageBackendName(be)
	userName, userEmail := s.getUserData(ctx, store, un, ue)
	debug.V(1).Log("Initializing RCS backend %s for %q with user %s / %s", bn, store, userName, userEmail)

	if err := s.Store.RCSInit(ctx, store, userName, userEmail); err != nil {
		if errors.Is(err, backend.ErrNotSupported) {
			debug.Log("RCSInit not supported for backend %s in %q", bn, store)

			return nil
		}

		if gtv := os.Getenv("GPG_TTY"); gtv == "" {
			out.Printf(ctx, "Git initialization failed. You may want to try to 'export GPG_TTY=$(tty)' and start over.")
		}

		return fmt.Errorf("failed to run RCS init: %w", err)
	}

	out.Printf(ctx, "Initialized %s repository (%s) for %s / %s...", be, bn, un, ue)

	return nil
}

func (s *setupHandler) getUserData(ctx context.Context, store, name, email string) (string, string) {
	if name != "" && email != "" {
		debug.Log("Username: %s, Email: %s (provided)", name, email)

		return name, email
	}

	// for convenience, set defaults to user-selected values from available private keys.
	// NB: discarding returned error since this is merely a best-effort look-up for convenience.
	userName, userEmail, _ := cui.AskForGitConfigUser(ctx, s.Store.Crypto(ctx, store))

	if name == "" {
		if userName == "" {
			userName = termio.DetectName(ctx, nil)
		}

		var err error
		name, err = termio.AskForString(ctx, color.CyanString("Please enter a user name for password store git config"), userName)
		if err != nil {
			out.Errorf(ctx, "Failed to ask for user input: %s", err)
		}
	}

	if email == "" {
		if userEmail == "" {
			userEmail = termio.DetectEmail(ctx, nil)
		}

		var err error
		email, err = termio.AskForString(ctx, color.CyanString("Please enter an email address for password store git config"), userEmail)
		if err != nil {
			out.Errorf(ctx, "Failed to ask for user input: %s", err)
		}
	}

	debug.Log("Username: %s, Email: %s (detected)", name, email)

	return name, email
}

// RCSAddRemote adds a new git remote.
func (s *setupHandler) RCSAddRemote(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	store := cmd.String("store")
	remote := cmd.Args().Get(0)
	url := cmd.Args().Get(1)

	if remote == "" || url == "" {
		return exit.Error(exit.Usage, nil, "Usage: %s git remote add <REMOTE> <URL>", s.Name)
	}
	if err := backend.ValidateRCSToken("remote", remote); err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}
	if err := backend.ValidateRCSArg("url", url); err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}

	return s.Store.RCSAddRemote(ctx, store, remote, url)
}

// RCSRemoveRemote removes a git remote.
func (s *setupHandler) RCSRemoveRemote(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	store := cmd.String("store")
	remote := cmd.Args().Get(0)

	if remote == "" {
		return exit.Error(exit.Usage, nil, "Usage: %s git remote rm <REMOTE>", s.Name)
	}
	if err := backend.ValidateRCSToken("remote", remote); err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}

	return s.Store.RCSRemoveRemote(ctx, store, remote)
}

// RCSPull pulls from a git remote.
func (s *setupHandler) RCSPull(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	store := cmd.String("store")
	origin := cmd.Args().Get(0)
	branch := cmd.Args().Get(1)

	if err := backend.ValidateOptionalRCSToken("remote", origin); err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}
	if err := backend.ValidateOptionalRCSToken("branch", branch); err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}

	return s.Store.RCSPull(ctx, store, origin, branch)
}

// RCSPush pushes to a git remote.
func (s *setupHandler) RCSPush(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	store := cmd.String("store")
	origin := cmd.Args().Get(0)
	branch := cmd.Args().Get(1)

	if err := backend.ValidateOptionalRCSToken("remote", origin); err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}
	if err := backend.ValidateOptionalRCSToken("branch", branch); err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}

	if err := s.Store.RCSPush(ctx, store, origin, branch); err != nil {
		if errors.Is(err, si.ErrGitNoRemote) {
			out.Noticef(ctx, "No Git remote. Not pushing")

			return nil
		}

		return exit.Error(exit.Git, err, "Failed to push to remote")
	}
	out.OKf(ctx, "Pushed to git remote")

	return nil
}

// RCSStatus prints the rcs status.
func (s *setupHandler) RCSStatus(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	store := cmd.String("store")

	return s.Store.RCSStatus(ctx, store)
}
