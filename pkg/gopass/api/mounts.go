package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store/root"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/fsutil"
)

// MountInfo describes a configured password store mount, including the root
// store and any configured submounts that failed to load.
type MountInfo struct {
	Alias     string `json:"alias"`
	Path      string `json:"path"`
	IsRoot    bool   `json:"is_root"`
	Crypto    string `json:"crypto,omitempty"`
	Storage   string `json:"storage,omitempty"`
	ReadOnly  bool   `json:"read_only"`
	Available bool   `json:"available"`
	Error     string `json:"error,omitempty"`
}

// Mounts returns metadata for the root store and all configured submounts
// (including unavailable mounts, which are reported with Available=false and
// never fall through to the root store).
func (g *Gopass) Mounts(ctx context.Context) ([]MountInfo, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return nil, ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)

	loaded := g.rs.Mounts()
	unavailable := g.rs.UnavailableMounts()

	mounts := make([]MountInfo, 0, 1+len(loaded)+len(unavailable))

	rootSub, err := g.rs.GetSubStore("")
	if err != nil {
		return nil, fmt.Errorf("failed to inspect root store: %w", err)
	}
	mounts = append(mounts, buildMountInfo(ctx, "", rootSub.Path(), true, rootSub, nil))

	aliases := make([]string, 0, len(loaded)+len(unavailable))
	for alias := range loaded {
		aliases = append(aliases, alias)
	}
	for alias := range unavailable {
		if _, exists := loaded[alias]; !exists {
			aliases = append(aliases, alias)
		}
	}
	slices.Sort(aliases)

	for _, alias := range aliases {
		if _, ok := loaded[alias]; ok {
			sub, subErr := g.rs.GetSubStore(alias)
			if subErr != nil {
				mounts = append(mounts, buildMountInfo(ctx, alias, g.rs.MountPathFromConfig(alias), false, nil, subErr))

				continue
			}
			mounts = append(mounts, buildMountInfo(ctx, alias, sub.Path(), false, sub, nil))

			continue
		}

		mounts = append(mounts, buildMountInfo(ctx, alias, g.rs.MountPathFromConfig(alias), false, nil, unavailable[alias]))
	}

	return mounts, nil
}

func buildMountInfo(ctx context.Context, alias, storePath string, isRoot bool, sub interface {
	Crypto() backend.Crypto
	Storage() backend.Storage
}, loadErr error,
) MountInfo {
	mctx := config.WithMount(ctx, alias)
	info := MountInfo{
		Alias:     alias,
		Path:      storePath,
		IsRoot:    isRoot,
		ReadOnly:  config.UserOrStoreBool(mctx, "core.readonly"),
		Available: loadErr == nil && sub != nil,
	}
	if loadErr != nil {
		info.Error = loadErr.Error()
	}
	if sub != nil {
		if c := sub.Crypto(); c != nil {
			info.Crypto = c.Name()
		}
		if s := sub.Storage(); s != nil {
			info.Storage = s.Name()
		}
	}

	return info
}

// AddMount mounts an existing (or, when keys are provided, newly initialized)
// password store at alias. It enforces root.ValidateMountAlias, rejects symlink
// mount targets and duplicate canonical paths, and never falls through to the
// root store.
func (g *Gopass) AddMount(ctx context.Context, alias, path string, keys ...string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return ErrNotInitialized
	}

	if err := root.ValidateMountAlias(alias); err != nil {
		return fmt.Errorf("invalid mount alias %q: %w", alias, err)
	}

	fullPath, err := validateMountTargetPath(path, false)
	if err != nil {
		return err
	}

	if err := g.rs.CheckMountPath(alias, fullPath); err != nil {
		return err
	}

	ctx = g.decorateContext(ctx)

	return g.rs.AddMount(ctx, alias, fullPath, keys...) //nolint:wrapcheck
}

// RemoveMount unmounts an existing (loaded or unavailable) submount alias.
// Removing the root store is not permitted.
func (g *Gopass) RemoveMount(ctx context.Context, alias string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return ErrNotInitialized
	}

	if err := root.ValidateMountAlias(alias); err != nil {
		return fmt.Errorf("invalid mount alias %q: %w", alias, err)
	}

	loaded := g.rs.Mounts()
	unavailable := g.rs.UnavailableMounts()
	_, isLoaded := loaded[alias]
	_, isUnavailable := unavailable[alias]
	if !isLoaded && !isUnavailable {
		return fmt.Errorf("mount %q not found", alias)
	}

	ctx = g.decorateContext(ctx)

	return g.rs.RemoveMount(ctx, alias) //nolint:wrapcheck
}

// CloneMount clones a remote Git repository at repoURL into path (or the
// default mount directory under the store directory when path is empty) and
// mounts it at alias. It enforces root.ValidateMountAlias, RCS argument
// validation, symlink/canonical path checks, and never falls through to the
// root store.
func (g *Gopass) CloneMount(ctx context.Context, alias, repoURL, path string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return ErrNotInitialized
	}

	if err := root.ValidateMountAlias(alias); err != nil {
		return fmt.Errorf("invalid mount alias %q: %w", alias, err)
	}

	if err := backend.ValidateRCSArg("repo", repoURL); err != nil {
		return fmt.Errorf("invalid repository %q: %w", backend.RedactURL(repoURL), err)
	}

	loaded := g.rs.Mounts()
	unavailable := g.rs.UnavailableMounts()
	if _, exists := loaded[alias]; exists {
		return fmt.Errorf("mount %q is already mounted", alias)
	}
	if _, exists := unavailable[alias]; exists {
		return fmt.Errorf("mount %q is already configured (unavailable)", alias)
	}

	if path == "" {
		path = config.PwStoreDir(alias)
		if path == "" {
			return fmt.Errorf("failed to resolve default path for mount %q", alias)
		}
	}

	fullPath, err := validateMountTargetPath(path, true)
	if err != nil {
		return err
	}

	if err := g.rs.CheckMountPath(alias, fullPath); err != nil {
		return err
	}

	existedBefore := false
	if _, statErr := os.Lstat(fullPath); statErr == nil {
		existedBefore = true
	}

	if parentPath := filepath.Dir(fullPath); !fsutil.IsDir(parentPath) {
		if err := os.MkdirAll(parentPath, 0o700); err != nil {
			return fmt.Errorf("failed to create parent directory for mount %q: %w", alias, err)
		}
	}

	ctx = g.decorateContext(ctx)
	sb := resolveCloneStorageBackend(ctx, repoURL)

	if _, err := backend.Clone(ctx, sb, repoURL, fullPath); err != nil {
		if !existedBefore {
			_ = os.RemoveAll(fullPath)
		}

		return fmt.Errorf("failed to clone repository %q: %w", backend.RedactURL(repoURL), err)
	}

	if err := g.rs.AddMount(ctx, alias, fullPath); err != nil {
		if !existedBefore {
			_ = os.RemoveAll(fullPath)
		}

		return fmt.Errorf("failed to mount cloned repository at %q: %w", alias, err)
	}

	if username, email := ctxutil.GetUsername(ctx), ctxutil.GetEmail(ctx); username != "" || email != "" {
		_ = g.rs.RCSInitConfig(ctx, alias, username, email)
	}

	return nil
}

func resolveCloneStorageBackend(ctx context.Context, repoURL string) backend.StorageBackend {
	if be := backend.GetStorageBackend(ctx); be != backend.FS {
		return backend.ResolveStorageBackend(ctx, be)
	}
	if strings.HasSuffix(repoURL, ".fossil") {
		return backend.FossilFS
	}

	return backend.GitBackendFromEnvOrConfig(ctx, backend.GitFS)
}

func validateMountTargetPath(rawPath string, forClone bool) (string, error) {
	if strings.TrimSpace(rawPath) == "" {
		return "", fmt.Errorf("mount path must not be empty")
	}
	for _, r := range rawPath {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("mount path must not contain control characters")
		}
	}

	fullPath := fsutil.CleanPath(rawPath)
	if fullPath == "" {
		return "", fmt.Errorf("mount path must not be empty")
	}

	fi, err := os.Lstat(fullPath)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("failed to inspect mount path %q: %w", fullPath, err)
		}

		// Check whether an existing parent symlink canonicalizes to a duplicate
		// path when combined with the leaf name.
		return canonicalNewPath(fullPath), nil
	}

	if fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("mount path %q must not be a symlink", fullPath)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("mount path %q must be a directory", fullPath)
	}

	if forClone {
		entries, readErr := os.ReadDir(fullPath)
		if readErr != nil {
			return "", fmt.Errorf("failed to inspect clone destination %q: %w", fullPath, readErr)
		}
		if len(entries) > 0 {
			return "", fmt.Errorf("clone destination %q is not empty", fullPath)
		}
	}

	return fullPath, nil
}

// canonicalNewPath resolves symlinks in the closest existing ancestor of p so
// canonical duplicate checks match even before the leaf directory exists.
func canonicalNewPath(p string) string {
	parent := filepath.Dir(p)
	base := filepath.Base(p)
	if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
		return filepath.Join(resolvedParent, base)
	}

	return p
}
