package root

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
)

// ValidateMountAlias verifies that a mount alias is safe to use as a store
// path prefix and as a gitconfig subsection name.
func ValidateMountAlias(alias string) error {
	if alias == "" {
		return fmt.Errorf("alias must not be empty")
	}
	if strings.HasSuffix(alias, "/") {
		return fmt.Errorf("alias must not end with '/'")
	}
	if strings.HasSuffix(alias, string(filepath.Separator)) {
		return fmt.Errorf("alias must not end with '%s'", string(filepath.Separator))
	}
	if strings.HasPrefix(alias, "/") {
		return fmt.Errorf("alias must not start with '/'")
	}
	if strings.ContainsRune(alias, '\\') {
		return fmt.Errorf("alias must not contain '\\'")
	}
	if strings.EqualFold(alias, "<root>") {
		return fmt.Errorf("alias must not be %q", "<root>")
	}
	for _, r := range alias {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return fmt.Errorf("alias must not contain whitespace or control characters")
		}
		switch r {
		case '"', '[', ']', '#', ';':
			return fmt.Errorf("alias must not contain %q", r)
		}
	}
	for seg := range strings.SplitSeq(alias, "/") {
		if seg == "" {
			return fmt.Errorf("alias must not contain empty path segments")
		}
		if seg == "." || seg == ".." {
			return fmt.Errorf("alias must not contain %q segments", seg)
		}
		if strings.HasPrefix(seg, "-") {
			return fmt.Errorf("alias segment must not start with '-'")
		}
	}

	return nil
}

// AddMount adds a new mount.
func (r *Store) AddMount(ctx context.Context, alias, path string, keys ...string) error {
	if err := r.addMount(ctx, alias, path, true, keys...); err != nil {
		return fmt.Errorf("failed to add mount: %w", err)
	}

	// check for duplicate mounts
	return r.checkMounts()
}

// addMount adds a mount to the root store. If persist is true the mount path is
// written to the config. Existing mounts that are loaded on startup must not be
// persisted, both to avoid needless writes and to keep gopass working with a
// read-only config.
func (r *Store) addMount(ctx context.Context, alias, path string, persist bool, keys ...string) error {
	if err := ValidateMountAlias(alias); err != nil {
		return err
	}

	alias = CleanMountAlias(alias)
	if err := ValidateMountAlias(alias); err != nil {
		return err
	}

	if r.mounts == nil {
		r.mounts = make(map[string]*leaf.Store, 1)
	}

	if _, found := r.mounts[alias]; found {
		return AlreadyMountedError(alias)
	}

	fullPath := fsutil.CleanPath(path)
	debug.Log("addMount - Path: %s - Full: %s", path, fullPath)

	// Verify the mount path does not duplicate the root store or an existing
	// mount before initializing, mutating r.mounts, or persisting to config.
	if err := r.checkMountPath(alias, fullPath); err != nil {
		return err
	}

	// initialize sub store
	s, err := r.initSub(ctx, alias, fullPath, keys)
	if err != nil {
		return fmt.Errorf("failed to init sub store %q at %q: %w", alias, fullPath, err)
	}

	r.mounts[alias] = s
	delete(r.unavailable, alias)
	if persist {
		if err := r.cfg.SetMountPath(alias, path); err != nil {
			delete(r.mounts, alias)

			return fmt.Errorf("failed to set mount path: %w", err)
		}
		r.cfg.LoadMount(alias, fullPath)
	}

	debug.Log("Added mount %s -> %s (%s)", alias, path, fullPath)

	return nil
}

func (r *Store) initSub(ctx context.Context, alias, path string, keys []string) (*leaf.Store, error) {
	alias = CleanMountAlias(alias)
	// init regular sub store
	s, err := leaf.New(ctx, alias, path)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize store %q at %q: %w", alias, path, err)
	}

	if r.importCallback != nil {
		s.SetImportFunc(r.importCallback)
	}

	if s.IsInitialized(ctx) {
		return s, nil
	}

	debug.Log("[%s] Mount %s is not initialized", alias, path)

	if len(keys) < 1 {
		debug.Log("[%s] No keys available", alias)

		return s, NotInitializedError{alias, path}
	}

	debug.Log("[%s] Trying to initialize at %s for %+v", alias, path, keys)

	if err := s.Init(ctx, path, keys...); err != nil {
		return s, fmt.Errorf("failed to initialize store %q at %q: %w", alias, path, err)
	}

	out.Printf(ctx, "Password store %s initialized for:", path)

	for _, r := range s.Recipients(ctx) {
		out.Noticef(ctx, "  %s", r)
	}

	return s, nil
}

// RemoveMount removes and existing mount.
func (r *Store) RemoveMount(ctx context.Context, alias string) error {
	if _, found := r.mounts[alias]; !found {
		out.Warningf(ctx, "%s is not mounted", alias)
	}

	delete(r.mounts, alias)
	delete(r.unavailable, alias)
	r.cfg.UnloadMount(alias)
	if err := r.cfg.Unset("", "mounts."+alias+".path"); err != nil {
		return err
	}

	return nil
}

// UnavailableMounts returns a copy of the configured mounts that failed to
// load during initialization, mapped from mount alias to load error.
func (r *Store) UnavailableMounts() map[string]error {
	out := make(map[string]error, len(r.unavailable))
	for alias, err := range r.unavailable {
		out[alias] = err
	}

	return out
}

// MountPathFromConfig returns the configured path for a mount alias from user
// configuration, even if the mount failed to load.
func (r *Store) MountPathFromConfig(alias string) string {
	if r == nil || r.cfg == nil {
		return ""
	}

	return r.cfg.MountPath(alias)
}

// CheckMountPath verifies that fullPath (after canonical symlink resolution)
// does not collide with the root store or any currently mounted store.
func (r *Store) CheckMountPath(alias, fullPath string) error {
	return r.checkMountPath(alias, fsutil.CleanPath(fullPath))
}

// Mounts returns a map of mounts with their paths.
func (r *Store) Mounts() map[string]string {
	m := make(map[string]string, len(r.mounts))
	for alias, sub := range r.mounts {
		m[alias] = sub.Path()
	}

	return m
}

// MountPoints returns a sorted list of mount points. It encodes the logic that
// the longer a mount point the more specific it is. This allows to "shadow" a
// shorter mount point by a longer one.
func (r *Store) MountPoints() []string {
	mps := make([]string, 0, len(r.mounts))
	for k := range r.mounts {
		mps = append(mps, k)
	}

	sort.Sort(sort.Reverse(store.ByPathLen(mps)))

	return mps
}

// MountPoint returns the most-specific mount point for the given key.
func (r *Store) MountPoint(name string) string {
	name = strings.Trim(name, "/")
	for _, mp := range r.MountPoints() {
		if strings.HasPrefix(name+"/", mp+"/") {
			return mp
		}
	}

	return ""
}

// UnlockStatus aggregates the non-interactive unlock state across the root
// store and all loaded mounted sub-stores.
type UnlockStatus struct {
	NeedsPassphrase    bool
	Unlocked           bool
	Backends           []string
	PassphraseBackends []string
}

type mountedStore struct {
	alias string
	sub   *leaf.Store
}

func (r *Store) loadedStores() []mountedStore {
	if r == nil {
		return nil
	}

	stores := make([]mountedStore, 0, 1+len(r.mounts))
	if r.store != nil {
		stores = append(stores, mountedStore{alias: "", sub: r.store})
	}

	aliases := make([]string, 0, len(r.mounts))
	for alias, sub := range r.mounts {
		if sub != nil {
			aliases = append(aliases, alias)
		}
	}
	slices.Sort(aliases)

	for _, alias := range aliases {
		stores = append(stores, mountedStore{alias: alias, sub: r.mounts[alias]})
	}

	return stores
}

// UnlockStatus inspects the root store and all loaded sub-mounts without
// triggering any interactive passphrase prompts, pinentry, or hardware touch.
func (r *Store) UnlockStatus(ctx context.Context) (UnlockStatus, error) {
	status := UnlockStatus{
		Unlocked: true,
	}

	seenBackends := make(map[string]struct{})
	seenPassBackends := make(map[string]struct{})

	for _, entry := range r.loadedStores() {
		mctx := config.WithMount(ctx, entry.alias)
		st, err := entry.sub.UnlockStatus(mctx)
		if err != nil {
			if entry.alias == "" {
				return UnlockStatus{}, fmt.Errorf("failed to inspect root store unlock status: %w", err)
			}

			return UnlockStatus{}, fmt.Errorf("failed to inspect mount %q unlock status: %w", entry.alias, err)
		}

		name := strings.ToLower(strings.TrimSpace(st.Backend))
		if name != "" {
			if _, ok := seenBackends[name]; !ok {
				seenBackends[name] = struct{}{}
				status.Backends = append(status.Backends, name)
			}
		}

		if st.NeedsPassphrase {
			status.NeedsPassphrase = true
			if name != "" {
				if _, ok := seenPassBackends[name]; !ok {
					seenPassBackends[name] = struct{}{}
					status.PassphraseBackends = append(status.PassphraseBackends, name)
				}
			}
			if !st.Unlocked {
				status.Unlocked = false
			}
		}
	}

	slices.Sort(status.Backends)
	slices.Sort(status.PassphraseBackends)

	return status, nil
}

// Unlock validates passphrase against all mounted passphrase-protected crypto
// backends and warms their active session or in-process key cache without
// falling back to interactive prompts.
func (r *Store) Unlock(ctx context.Context, passphrase []byte) error {
	buf := slices.Clone(passphrase)
	defer clear(buf)

	type unlockTarget struct {
		mountedStore
		wasUnlocked bool
	}

	stores := r.loadedStores()
	var targets []unlockTarget
	for _, entry := range stores {
		mctx := config.WithMount(ctx, entry.alias)
		st, err := entry.sub.UnlockStatus(mctx)
		if err != nil {
			if entry.alias == "" {
				return fmt.Errorf("failed to inspect root store unlock status: %w", err)
			}

			return fmt.Errorf("failed to inspect mount %q unlock status: %w", entry.alias, err)
		}
		if st.NeedsPassphrase {
			targets = append(targets, unlockTarget{
				mountedStore: entry,
				wasUnlocked:  st.Unlocked,
			})
		}
	}

	if len(targets) == 0 {
		return nil
	}
	if len(buf) == 0 {
		return backend.ErrInvalidPassphrase
	}

	newlyUnlocked := make([]*leaf.Store, 0, len(targets))
	for _, entry := range targets {
		mctx := config.WithMount(ctx, entry.alias)
		if err := entry.sub.Unlock(mctx, buf); err != nil {
			for _, sub := range newlyUnlocked {
				_ = sub.Lock()
			}

			return err
		}
		if !entry.wasUnlocked {
			newlyUnlocked = append(newlyUnlocked, entry.sub)
		}
	}

	return nil
}

// Lock drops all cached credentials, if any. Mostly only useful
// for the gopass REPL.
func (r *Store) Lock() error {
	var errs []error
	for _, sub := range r.mounts {
		if sub == nil {
			continue
		}
		if err := sub.Lock(); err != nil {
			errs = append(errs, err)
		}
	}

	if r.store != nil {
		if err := r.store.Lock(); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// getStore returns the Store object at the most-specific mount point for the
// given key. returns sub store reference, truncated path to secret.
func (r *Store) getStore(name string) (*leaf.Store, string) {
	trimmed := strings.TrimSuffix(name, "/")
	mp := r.MountPoint(trimmed)

	if sub, found := r.mounts[mp]; found {
		normalized := strings.Trim(trimmed, "/")

		return sub, strings.TrimPrefix(strings.TrimPrefix(normalized, sub.Alias()), "/")
	}

	return r.store, trimmed
}

// checkMountAvailable returns an error if name belongs to a configured mount
// that failed to load. getStore resolves such a name to a less specific
// store, which has other recipients, so nothing must be written there.
func (r *Store) checkMountAvailable(name string) error {
	name = strings.Trim(name, "/")
	loaded := r.MountPoint(name)

	for alias, err := range r.unavailable {
		if len(alias) > len(loaded) && strings.HasPrefix(name+"/", alias+"/") {
			return fmt.Errorf("%q belongs to the mount %q, which is not available: %w", name, alias, err)
		}
	}

	return nil
}

// GetSubStore returns an exact match for a mount point or an error if this
// mount point does not exist.
func (r *Store) GetSubStore(name string) (*leaf.Store, error) {
	if name == "" {
		if r.store == nil {
			return nil, fmt.Errorf("root store is not initialized")
		}

		return r.store, nil
	}

	if sub, found := r.mounts[name]; found {
		return sub, nil
	}

	debug.Log("mounts available: %+v", r.mounts)

	return nil, fmt.Errorf("no such mount point %q", name)
}

func canonicalMountPath(p string) string {
	cleaned := fsutil.CleanPath(p)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}

	return filepath.Clean(cleaned)
}

func (r *Store) checkMountPath(alias, fullPath string) error {
	canon := canonicalMountPath(fullPath)
	if r.store != nil && canonicalMountPath(r.store.Path()) == canon {
		return fmt.Errorf("doubly mounted path at %s: %s (matches root store)", fullPath, alias)
	}
	for k, v := range r.mounts {
		if canonicalMountPath(v.Path()) == canon {
			return fmt.Errorf("doubly mounted path at %s: %s (matches mount %s)", fullPath, alias, k)
		}
	}

	return nil
}

// checkMounts performs some sanity checks on our mounts. At the moment it
// only checks if some path is mounted twice (including against the root store
// and across symlink aliases).
func (r *Store) checkMounts() error {
	paths := make(map[string]string, len(r.mounts)+1)
	if r.store != nil {
		paths[canonicalMountPath(r.store.Path())] = "<root>"
	}
	for k, v := range r.mounts {
		canon := canonicalMountPath(v.Path())
		if existing, found := paths[canon]; found {
			return fmt.Errorf("doubly mounted path at %s: %s (matches %s)", v.Path(), k, existing)
		}

		paths[canon] = k
	}

	return nil
}

// CleanMountAlias removes all leading and trailing slashes from a mount alias.
// Note: Slashes inside the alias are valid and will be kept.
func CleanMountAlias(alias string) string {
	return strings.Trim(alias, "/\\")
}
