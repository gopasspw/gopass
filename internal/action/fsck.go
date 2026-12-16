package action

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/internal/store/root"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/urfave/cli/v3"
)

// Fsck checks the store integrity.
func (s *auditHandler) Fsck(ctx context.Context, cmd *cli.Command) error {
	_ = s.rem.Reset("fsck")

	store := cmd.String("store")
	filter := cmd.Args().First()

	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	if cmd.IsSet("decrypt") {
		ctx = leaf.WithFsckDecrypt(ctx, cmd.Bool("decrypt"))
	}

	out.Printf(ctx, "Checking password store integrity ...")

	// clean up any migrated legacy YAML config files without ever touching
	// the active GOPASS_CONFIG or current gitconfig file.
	cleanupLegacyConfigs(ctx)

	// display progress bar.
	pwList, err := s.fsckEntries(ctx, store, filter)
	if err != nil {
		return err
	}

	bar := termio.NewProgressBar(int64(len(pwList)) + 1)
	bar.Hidden = ctxutil.IsHidden(ctx)
	progress := ctxutil.ProgressCallback(func() {
		bar.Inc()
	})
	ctx = out.AddPrefix(ctx, "\n")

	// the main work in done by the sub stores.
	if err := s.Store.Fsck(ctx, store, filter, progress); err != nil {
		return exit.Error(exit.Fsck, err, "fsck found errors: %s", err)
	}
	bar.Done()

	return nil
}

func (s *auditHandler) fsckEntries(ctx context.Context, store, filter string) ([]string, error) {
	if store != "" {
		return s.fsckEntriesForStore(ctx, store, filter)
	}

	t, err := s.Store.Tree(ctx)
	if err != nil {
		return nil, exit.Error(exit.Unknown, err, "failed to list stores: %s", err)
	}

	cleanFilter := strings.Trim(filter, "/")
	if cleanFilter == "" {
		return t.List(tree.INF), nil
	}

	if s.Store.Exists(ctx, cleanFilter) {
		return []string{cleanFilter}, nil
	}

	// We restrict ourselves to the filter.
	t, err = t.FindFolder(cleanFilter)
	if err != nil {
		if _, subErr := s.Store.GetSubStore(cleanFilter); subErr == nil {
			return nil, nil
		}

		return nil, exit.Error(exit.NotFound, nil, "Entry %q not found", filter)
	}

	return t.List(tree.INF), nil
}

func (s *auditHandler) fsckEntriesForStore(ctx context.Context, store, filter string) ([]string, error) {
	subAlias := ""
	if store != "<root>" {
		subAlias = root.CleanMountAlias(store)
		if subAlias == "" {
			return nil, exit.Error(exit.NotFound, nil, "mount %q not found", store)
		}
	}

	sub, err := s.Store.GetSubStore(subAlias)
	if err != nil {
		return nil, exit.Error(exit.NotFound, err, "mount %q not found: %s", store, err)
	}

	if sub == nil {
		return nil, exit.Error(exit.NotInitialized, nil, "store %q is not initialized", store)
	}

	cleanFilter := normalizeStoreFilter(ctx, sub, subAlias, filter)
	if cleanFilter != "" && !sub.Exists(ctx, cleanFilter) && !sub.IsDir(ctx, cleanFilter) {
		return nil, exit.Error(exit.NotFound, nil, "Entry %q not found", filter)
	}

	entries, err := sub.List(ctx, cleanFilter)
	if err != nil {
		return nil, exit.Error(exit.Unknown, err, "failed to list store %q: %s", store, err)
	}

	return entries, nil
}

func normalizeStoreFilter(ctx context.Context, sub *leaf.Store, subAlias, filter string) string {
	cleanFilter := strings.Trim(filter, "/")
	if subAlias == "" || cleanFilter == "" {
		return cleanFilter
	}

	if cleanFilter == subAlias {
		return ""
	}

	if sub.Exists(ctx, cleanFilter) || sub.IsDir(ctx, cleanFilter) {
		return cleanFilter
	}

	if after, ok := strings.CutPrefix(cleanFilter, subAlias+"/"); ok {
		return after
	}

	return cleanFilter
}

func canonicalConfigPath(p string) string {
	if p == "" {
		return ""
	}
	cleaned := fsutil.CleanPath(p)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return resolved
	}

	return cleaned
}

func cleanupLegacyConfigs(ctx context.Context) {
	// Only remove legacy YAML configs once a modern global config exists.
	if !config.HasGlobalConfig() {
		return
	}

	activePaths := make(map[string]struct{}, 2)
	for _, p := range []string{
		os.Getenv("GOPASS_CONFIG"),
		filepath.Join(appdir.UserConfig(), "config"),
	} {
		if cp := canonicalConfigPath(p); cp != "" {
			activePaths[cp] = struct{}{}
		}
	}

	candidates := []string{
		filepath.Join(appdir.UserConfig(), "config.yml"),
		filepath.Join(appdir.UserHome(), ".config", "gopass", "config.yml"),
		filepath.Join(appdir.UserHome(), ".gopass.yml"),
	}

	seen := make(map[string]struct{}, len(candidates))
	for _, oldCfg := range candidates {
		ext := strings.ToLower(filepath.Ext(oldCfg))
		if ext != ".yml" && ext != ".yaml" {
			continue
		}

		cp := canonicalConfigPath(oldCfg)
		if cp == "" {
			continue
		}
		if _, dup := seen[cp]; dup {
			continue
		}
		seen[cp] = struct{}{}

		if _, isActive := activePaths[cp]; isActive {
			continue
		}

		info, err := os.Lstat(oldCfg)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}

		if err := os.Remove(oldCfg); err != nil {
			out.Errorf(ctx, "Failed to remove old gopass config %s: %s", out.Untrusted(oldCfg), err)
		}
	}
}
