package action

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/internal/store/root"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/set"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/urfave/cli/v3"
)

// MountRemove removes an existing mount.
func (s *mountHandler) MountRemove(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	if cmd.Args().Len() != 1 {
		return exit.Error(exit.Usage, nil, "Usage: %s mount remove [alias]", s.Name)
	}

	if err := s.Store.RemoveMount(ctx, cmd.Args().Get(0)); err != nil {
		return exit.Error(exit.Mount, err, "Failed to remove mount: %s", err)
	}

	out.Printf(ctx, "Password Store %s umounted", cmd.Args().Get(0))

	return nil
}

// MountsPrint prints all existing mounts.
func (s *mountHandler) MountsPrint(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	long := cmd.Bool("long")
	if !long && len(s.Store.Mounts()) < 1 {
		out.Printf(ctx, "No mounts")

		return nil
	}

	root := tree.New(fmt.Sprintf("gopass (%s)", s.Store.Path()))
	if long {
		root.SetMeta(s.mountDetails(ctx, ""))
	}
	mounts := s.Store.Mounts()
	mps := s.Store.MountPoints()
	sort.Sort(store.ByPathLen(mps))
	for _, alias := range mps {
		path := mounts[alias]
		var err error
		if long {
			err = root.AddMountWithMeta(alias, path, s.mountDetails(ctx, alias))
		} else {
			err = root.AddMount(alias, path)
		}
		if err != nil {
			out.Errorf(ctx, "Failed to add mount to tree: %s", err)
		}
	}
	debug.Log("MountsPrint - %+v - %+v", mounts, mps)

	fmt.Fprintln(stdout, root.Format(tree.INF))

	return nil
}

func (s *mountHandler) mountDetails(ctx context.Context, alias string) string {
	storageName := "<none>"
	cryptoName := "<none>"
	recps := "?"

	if sub, err := s.Store.GetSubStore(alias); err == nil {
		if st := sub.Storage(); st != nil {
			storageName = st.Name()
		}
		if cr := sub.Crypto(); cr != nil {
			cryptoName = cr.Name()
		}
		if rs, err := sub.GetRecipients(ctx, ""); err == nil {
			recps = strconv.Itoa(len(rs.IDs()))
		} else {
			debug.Log("failed to read recipients for %q: %s", alias, err)
		}
	}

	return fmt.Sprintf("[storage: %s, crypto: %s, recipients: %s]", storageName, cryptoName, recps)
}

// MountsComplete will print a list of existings mount points for bash
// completion.
func (s *mountHandler) MountsComplete(ctx context.Context, cmd *cli.Command) {
	for alias := range s.Store.Mounts() {
		writeCompletionCandidate(alias)
	}
}

// MountAdd adds a new mount.
func (s *mountHandler) MountAdd(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	var alias, localPath string
	switch cmd.Args().Len() {
	case 0:
		return exit.Error(exit.Usage, nil, "usage: %s mounts add <local path> OR %s mounts add <alias> <local path>", s.Name, s.Name)
	case 1:
		localPath = cmd.Args().Get(0)
		alias = filepath.Base(localPath)
	default:
		alias = cmd.Args().Get(0)
		localPath = cmd.Args().Get(1)
	}

	if err := root.ValidateMountAlias(alias); err != nil {
		return exit.Error(exit.Usage, err, "invalid mount alias %q: %s", alias, err)
	}

	if s.Store.Exists(ctx, alias) {
		out.Warningf(ctx, "shadowing %s entry", alias)
	}

	if s.Store.IsDir(ctx, alias) && !set.New(alias).IsSubset(set.New(s.Store.MountPoints()...)) {
		out.Warningf(ctx, "mounting %q will shadow an existing folder in the store", alias)
		if !termio.AskForConfirmation(ctx, fmt.Sprintf("Folder %q already exists in the store and will be shadowed by this mount. Continue?", alias)) {
			return exit.Error(exit.Aborted, termio.ErrAborted, "Aborted")
		}
	}

	if cmd.Bool("create") && !set.New(alias).IsSubset(set.New(s.Store.MountPoints()...)) {
		debug.Log("creating new mount %s at %s", alias, localPath)

		return s.initFn(ctx, alias, localPath)
	}

	if err := s.Store.AddMount(ctx, alias, localPath); err != nil {
		var aerr *root.AlreadyMountedError
		if errors.As(err, &aerr) {
			out.Printf(ctx, "Store is already mounted")

			return nil
		}
		var nerr *root.NotInitializedError
		if errors.As(err, &nerr) {
			out.Printf(ctx, "Mount %s is not yet initialized. Please use 'gopass init --store %s' instead", nerr.Alias(), nerr.Alias())

			return nerr
		}

		return exit.Error(exit.Mount, err, "failed to add mount %q to %q: %s", alias, localPath, err)
	}

	out.Printf(ctx, "Mounted %s as %s", alias, localPath)

	return nil
}

// MountsVersions prints the backend versions for each mount.
func (s *mountHandler) MountsVersions(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	cryptoVer := versionInfo(ctx, s.Store.Crypto(ctx, ""))
	storageVer := versionInfo(ctx, s.Store.Storage(ctx, ""))

	tpl := "%-10s - %10s - %10s\n"
	fmt.Fprintf(stdout, tpl, "<root>", cryptoVer, storageVer)

	// report all used crypto, sync and fs backends.
	for _, mp := range s.Store.MountPoints() {
		cv := versionInfo(ctx, s.Store.Crypto(ctx, mp))
		sv := versionInfo(ctx, s.Store.Storage(ctx, mp))

		fmt.Fprintf(stdout, tpl, mp, cv, sv)
	}

	fmt.Fprintln(stdout)
	fmt.Fprintf(stdout, "Available Crypto Backends: %s\n", strings.Join(backend.CryptoRegistry.BackendNames(), ", "))
	fmt.Fprintf(stdout, "Available Storage Backends: %s\n", strings.Join(backend.StorageRegistry.BackendNames(), ", "))

	return nil
}

type versioner interface {
	Name() string
	Version(context.Context) semver.Version
}

func versionInfo(ctx context.Context, v versioner) string {
	if v == nil {
		return "<none>"
	}

	return fmt.Sprintf("%s %s", v.Name(), v.Version(ctx))
}
