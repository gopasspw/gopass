package api

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/ctxutil"
)

// ConflictChoice selects how ResolveConflict resolves a materialized Git merge
// conflict (<name>.conflict-<shortsha>).
type ConflictChoice string

const (
	// ConflictKeepLocal keeps the local entry as-is and deletes the conflict file.
	ConflictKeepLocal ConflictChoice = "local"
	// ConflictKeepRemote replaces the local entry with the raw decrypted bytes
	// of the conflict file and deletes the conflict file.
	ConflictKeepRemote ConflictChoice = "remote"
	// ConflictKeepBoth preserves both versions by saving the conflict file's
	// raw decrypted bytes under <name>-remote-<shortsha> and removing the
	// .conflict-<shortsha> file.
	ConflictKeepBoth ConflictChoice = "both"
)

// Conflict describes a materialized Git merge conflict file
// (<name>.conflict-<shortsha>) in the store.
type Conflict struct {
	Name         string `json:"name"`
	ConflictPath string `json:"conflict_path"`
	Mount        string `json:"mount,omitempty"`
	ShortSHA     string `json:"short_sha"`
}

// rawSecretBytes implements gopass.Byter and SafeStr so raw decrypted bytes
// pass through Set unchanged without normalization or debug-log exposure.
type rawSecretBytes []byte

func (r rawSecretBytes) Bytes() []byte   { return r }
func (r rawSecretBytes) SafeStr() string { return "(elided)" }

// ListConflicts scans all loaded mounts for materialized Git merge conflict
// entries matching <name>.conflict-<shortsha>.
func (g *Gopass) ListConflicts(ctx context.Context) ([]Conflict, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return nil, ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)

	entries, err := g.rs.List(ctx, tree.INF)
	if err != nil {
		return nil, err //nolint:wrapcheck
	}

	var conflicts []Conflict
	for _, entry := range entries {
		origName, shortSHA, ok := parseConflictEntry(entry)
		if !ok {
			continue
		}
		conflicts = append(conflicts, Conflict{
			Name:         origName,
			ConflictPath: entry,
			Mount:        g.rs.MountPoint(entry),
			ShortSHA:     shortSHA,
		})
	}

	slices.SortFunc(conflicts, func(a, b Conflict) int {
		return strings.Compare(a.ConflictPath, b.ConflictPath)
	})

	return conflicts, nil
}

// ResolveConflict resolves a materialized Git merge conflict file
// (<name>.conflict-<shortsha>) using choice (ConflictKeepLocal,
// ConflictKeepRemote, or ConflictKeepBoth).
//
// It enforces store.ValidateSecretName, recipient-scope matching,
// core.readonly, and non-destructive raw byte handling (the conflict file is
// never deleted unless replacement/preservation succeeds first).
func (g *Gopass) ResolveConflict(ctx context.Context, name, conflictPath string, choice ConflictChoice) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return ErrNotInitialized
	}

	if err := g.rs.ValidateSecretName(name); err != nil {
		return err //nolint:wrapcheck
	}
	if err := g.rs.ValidateSecretName(conflictPath); err != nil {
		return err //nolint:wrapcheck
	}

	origName, shortSHA, ok := parseConflictEntry(conflictPath)
	if !ok || origName != name {
		return fmt.Errorf("%q is not a valid conflict entry for %q", conflictPath, name)
	}

	ctx = g.decorateContext(ctx)

	if !g.rs.SameRecipientScope(ctx, name, conflictPath) {
		return fmt.Errorf("refusing to resolve conflict %q for %q across different recipient scopes", conflictPath, name)
	}

	mount := g.rs.MountPoint(name)
	if config.UserOrStoreBool(config.WithMount(ctx, mount), "core.readonly") {
		return fmt.Errorf("writing to %s is disabled by `core.readonly`", mount)
	}

	if !g.rs.Exists(ctx, conflictPath) {
		return fmt.Errorf("conflict entry %q does not exist", conflictPath)
	}

	switch choice {
	case ConflictKeepLocal:
		if !g.rs.Exists(ctx, name) {
			return fmt.Errorf("local entry %q does not exist; refusing to delete only conflict copy %q", name, conflictPath)
		}

		delCtx := ctxutil.WithCommitMessage(ctx, fmt.Sprintf("Resolve conflict %s: keep local", name))

		return g.rs.Delete(delCtx, conflictPath) //nolint:wrapcheck

	case ConflictKeepRemote:
		raw, err := g.rs.GetRaw(ctx, conflictPath)
		if err != nil {
			return fmt.Errorf("failed to read conflict entry %q: %w", conflictPath, err)
		}

		setCtx := ctxutil.WithCommitMessage(ctx, fmt.Sprintf("Resolve conflict %s: keep remote (%s)", name, shortSHA))
		if err := g.rs.Set(setCtx, name, rawSecretBytes(raw)); err != nil && !errors.Is(err, store.ErrMeaninglessWrite) {
			return fmt.Errorf("failed to write resolved secret %q: %w", name, err)
		}

		delCtx := ctxutil.WithCommitMessage(ctx, fmt.Sprintf("Remove resolved conflict %s", conflictPath))

		return g.rs.Delete(delCtx, conflictPath) //nolint:wrapcheck

	case ConflictKeepBoth:
		keepName := name + "-remote-" + shortSHA
		if err := g.rs.ValidateSecretName(keepName); err != nil {
			return fmt.Errorf("invalid target name %q: %w", keepName, err)
		}
		if g.rs.Exists(ctx, keepName) {
			return fmt.Errorf("target entry %q already exists", keepName)
		}

		raw, err := g.rs.GetRaw(ctx, conflictPath)
		if err != nil {
			return fmt.Errorf("failed to read conflict entry %q: %w", conflictPath, err)
		}

		setCtx := ctxutil.WithCommitMessage(ctx, fmt.Sprintf("Resolve conflict %s: preserve remote copy as %s", name, keepName))
		if err := g.rs.Set(setCtx, keepName, rawSecretBytes(raw)); err != nil && !errors.Is(err, store.ErrMeaninglessWrite) {
			return fmt.Errorf("failed to preserve remote copy %q: %w", keepName, err)
		}

		delCtx := ctxutil.WithCommitMessage(ctx, fmt.Sprintf("Remove resolved conflict %s", conflictPath))

		return g.rs.Delete(delCtx, conflictPath) //nolint:wrapcheck

	default:
		return fmt.Errorf("invalid conflict resolution choice %q", choice)
	}
}

const conflictMarker = ".conflict-"

// parseConflictEntry parses a secret path of the form <name>.conflict-<shortsha>
// where <shortsha> is 7..40 lowercase hexadecimal characters matching gogit's
// materialized conflict naming convention.
func parseConflictEntry(entry string) (string, string, bool) {
	dir, base := path.Split(entry)
	idx := strings.LastIndex(base, conflictMarker)
	if idx <= 0 {
		return "", "", false
	}

	origBase := base[:idx]
	sha := base[idx+len(conflictMarker):]
	if !isHexSHA(sha) {
		return "", "", false
	}

	return dir + origBase, sha, true
}

func isHexSHA(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}
