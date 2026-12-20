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
	agebackend "github.com/gopasspw/gopass/internal/backend/crypto/age"
	openpgpbackend "github.com/gopasspw/gopass/internal/backend/crypto/gpg/openpgp"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store/root"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/pkg/termio"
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

// DefaultMountPath returns the default local store directory for a submount
// alias (e.g. <XDG_DATA_HOME>/gopass/stores/<alias>, with nested '/' separators
// normalized to '-'), or "" if alias is empty or invalid.
func DefaultMountPath(alias string) string {
	alias = strings.TrimSpace(alias)
	if alias == "" {
		return ""
	}
	if err := root.ValidateMountAlias(alias); err != nil {
		return ""
	}

	return config.PwStoreDir(alias)
}

// AddMountOptions configures mounting an existing local password store or
// creating and initializing a new local password store at Alias.
type AddMountOptions struct {
	// Alias is the submount alias (required; validated via root.ValidateMountAlias).
	Alias string
	// Path is the local directory path for the mount. When empty, defaults to
	// DefaultMountPath(Alias) (<XDG_DATA_HOME>/gopass/stores/<alias>).
	Path string
	// Create initializes a new password store at Path using CryptoBackend,
	// StorageBackend, and Keys instead of requiring an already-initialized store.
	Create bool
	// CryptoBackend selects the encryption backend ("age", "openpgp", "gpgcli",
	// or "" for auto-detection when Create is false / "age" when Create is true).
	// Unencrypted "plain" is never permitted.
	CryptoBackend string
	// StorageBackend selects the storage backend ("gitfs", "gogit", "fs", or ""
	// for auto-detection when Create is false / default Git backend when Create is true).
	StorageBackend string
	// Keys are the recipient/private key IDs used to initialize a newly created
	// store when Create is true.
	Keys []string
	// Name is the optional Git author name used when initializing Git storage.
	Name string
	// Email is the optional Git author email used when initializing Git storage.
	Email string
}

// SafeStr returns a redacted summary safe for debug logs and diagnostics.
func (o AddMountOptions) SafeStr() string {
	return fmt.Sprintf(
		"AddMountOptions{alias:%q, create:%t, crypto:%q, storage:%q, keys:%d}",
		o.Alias,
		o.Create,
		o.CryptoBackend,
		o.StorageBackend,
		len(o.Keys),
	)
}

// String implements fmt.Stringer using SafeStr.
func (o AddMountOptions) String() string {
	return o.SafeStr()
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

// AddMountWithOptions mounts an existing local password store or initializes
// and mounts a brand-new local password store with explicit storage and crypto
// backend choices. It enforces root.ValidateMountAlias, rejects symlink mount
// targets and duplicate canonical paths, refuses the unencrypted "plain"
// backend, and persists explicit per-mount backend choices strictly in user
// configuration.
func (g *Gopass) AddMountWithOptions(ctx context.Context, opts AddMountOptions) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return ErrNotInitialized
	}

	alias := strings.TrimSpace(opts.Alias)
	if err := root.ValidateMountAlias(alias); err != nil {
		return fmt.Errorf("invalid mount alias %q: %w", alias, err)
	}

	loaded := g.rs.Mounts()
	unavailable := g.rs.UnavailableMounts()
	if _, exists := loaded[alias]; exists {
		return fmt.Errorf("mount %q is already mounted", alias)
	}
	if _, exists := unavailable[alias]; exists {
		return fmt.Errorf("mount %q is already configured (unavailable)", alias)
	}

	rawPath := strings.TrimSpace(opts.Path)
	if rawPath == "" {
		rawPath = config.PwStoreDir(alias)
		if rawPath == "" {
			return fmt.Errorf("failed to resolve default path for mount %q", alias)
		}
	}

	fullPath, err := validateMountTargetPath(rawPath, false)
	if err != nil {
		return err
	}

	if err := g.rs.CheckMountPath(alias, fullPath); err != nil {
		return err
	}

	if err := validateSetupUserField("name", strings.TrimSpace(opts.Name), false); err != nil {
		return err
	}
	if err := validateSetupUserField("email", strings.TrimSpace(opts.Email), false); err != nil {
		return err
	}

	ctx = g.decorateContext(ctx)
	cfg, _ := config.FromContext(ctx)

	if !opts.Create {
		return g.addExistingMountLocked(ctx, cfg, alias, fullPath, opts)
	}

	return g.createAndAddMountLocked(ctx, cfg, alias, fullPath, opts)
}

func (g *Gopass) addExistingMountLocked(
	ctx context.Context,
	cfg *config.Config,
	alias, fullPath string,
	opts AddMountOptions,
) error {
	fi, err := os.Lstat(fullPath)
	if err != nil {
		return fmt.Errorf("mount directory %q does not exist: %w", fullPath, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("mount path %q must not be a symlink", fullPath)
	}
	if !fi.IsDir() {
		return fmt.Errorf("mount path %q must be a directory", fullPath)
	}

	mountCtx := ctx
	storageID, storageName, hasStorage, err := resolveExistingMountStorage(mountCtx, opts.StorageBackend, fullPath)
	if err != nil {
		return err
	}
	if hasStorage {
		mountCtx = backend.WithStorageBackend(mountCtx, storageID)
	}

	cryptoName := ""
	if rawCrypto := strings.TrimSpace(opts.CryptoBackend); rawCrypto != "" {
		cryptoID, name, err := parseSetupCryptoBackend(mountCtx, rawCrypto)
		if err != nil {
			return err
		}
		cryptoName = name
		mountCtx = backend.WithCryptoBackend(mountCtx, cryptoID)
	}

	if err := g.rs.AddMount(mountCtx, alias, fullPath); err != nil {
		return err //nolint:wrapcheck
	}

	if cfg != nil && storageName != "" {
		if err := cfg.Set("", "store."+alias+".storage.backend", storageName); err != nil {
			_ = g.rs.RemoveMount(ctx, alias)

			return fmt.Errorf("failed to persist store.%s.storage.backend: %w", alias, err)
		}
	}

	if cfg != nil && cryptoName != "" {
		if err := cfg.Set("", "store."+alias+".crypto.backend", cryptoName); err != nil {
			_ = g.rs.RemoveMount(ctx, alias)
			if storageName != "" {
				_ = cfg.Unset("", "store."+alias+".storage.backend")
			}

			return fmt.Errorf("failed to persist store.%s.crypto.backend: %w", alias, err)
		}
	}

	return nil
}

func (g *Gopass) createAndAddMountLocked(
	ctx context.Context,
	cfg *config.Config,
	alias, fullPath string,
	opts AddMountOptions,
) error {
	if hasExistingStoreMarker(fullPath) {
		return fmt.Errorf("mount path %q already contains an initialized password store; mount it as an existing store instead", fullPath)
	}

	cryptoID, cryptoName, err := parseSetupCryptoBackend(ctx, opts.CryptoBackend)
	if err != nil {
		return err
	}

	storageID, storageName, err := parseMountStorageBackend(opts.StorageBackend, true)
	if err != nil {
		return err
	}

	keys := make([]string, 0, len(opts.Keys))
	for _, k := range opts.Keys {
		trimmed := strings.TrimSpace(k)
		if trimmed == "" {
			continue
		}
		if err := validateSetupUserField("key ID", trimmed, false); err != nil {
			return err
		}
		keys = append(keys, trimmed)
	}
	if len(keys) == 0 {
		return errors.New("at least one key ID is required to initialize a new mount")
	}

	existedBefore := pathExists(fullPath)
	if err := ensureParentDir(fullPath); err != nil {
		return fmt.Errorf("failed to create parent directory for mount %q: %w", alias, err)
	}

	initCtx := backend.WithCryptoBackend(ctx, cryptoID)
	initCtx = backend.WithStorageBackend(initCtx, storageID)

	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = termio.DetectName(initCtx, nil)
	}
	email := strings.TrimSpace(opts.Email)
	if email == "" {
		email = termio.DetectEmail(initCtx, nil)
	}
	if name != "" {
		initCtx = ctxutil.WithUsername(initCtx, name)
	}
	if email != "" {
		initCtx = ctxutil.WithEmail(initCtx, email)
	}

	rollback := func(mounted bool) {
		if mounted {
			_ = g.rs.RemoveMount(ctx, alias)
		}
		rollbackStoreLocation(cfg, alias, fullPath, existedBefore)
		if cfg != nil {
			_ = cfg.Unset("", "store."+alias+".crypto.backend")
		}
	}

	if err := g.rs.Init(initCtx, alias, fullPath, keys...); err != nil {
		rollback(false)

		return fmt.Errorf("failed to initialize mount %q at %q: %w", alias, fullPath, err)
	}

	if cfg != nil {
		if err := cfg.Set("", "store."+alias+".storage.backend", storageName); err != nil {
			rollback(false)

			return fmt.Errorf("failed to persist store.%s.storage.backend: %w", alias, err)
		}
		if err := cfg.Set("", "store."+alias+".crypto.backend", cryptoName); err != nil {
			rollback(false)

			return fmt.Errorf("failed to persist store.%s.crypto.backend: %w", alias, err)
		}
	}

	if err := g.rs.AddMount(initCtx, alias, fullPath); err != nil {
		rollback(false)

		return fmt.Errorf("failed to register mount %q: %w", alias, err)
	}

	if storageID != backend.FS {
		if err := g.rs.RCSInit(initCtx, alias, name, email); err != nil && !errors.Is(err, backend.ErrNotSupported) {
			rollback(true)

			return fmt.Errorf("failed to initialize %s storage for mount %q: %w", storageName, alias, err)
		}
	}

	return nil
}

// ListIdentities lists usable private key identities for the requested crypto
// backend ("age", "openpgp", or "gpgcli"). When an already-loaded mount in g
// uses cryptoBackend, its initialized backend instance is reused so an already
// unlocked keyring does not prompt again.
func (g *Gopass) ListIdentities(ctx context.Context, cryptoBackend string) ([]SetupIdentity, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return nil, ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)

	cryptoID, cryptoName, err := parseSetupCryptoBackend(ctx, cryptoBackend)
	if err != nil {
		return nil, err
	}

	crypto := g.loadedCryptoForBackendLocked(cryptoID)
	if crypto == nil {
		crypto, err = backend.NewCrypto(ctx, cryptoID)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize %s backend: %w", cryptoName, err)
		}
	}

	ids, err := crypto.ListIdentities(ctx)
	if err != nil {
		if errors.Is(err, ErrInvalidPassphrase) {
			return nil, err
		}

		return nil, fmt.Errorf("failed to list %s identities: %w", cryptoName, err)
	}

	outIDs := make([]SetupIdentity, 0, len(ids))
	for _, id := range ids {
		formatted := strings.TrimSpace(crypto.FormatKey(ctx, id, ""))
		if formatted == "" {
			formatted = id
		}
		outIDs = append(outIDs, SetupIdentity{
			ID:        id,
			Formatted: formatted,
		})
	}

	return outIDs, nil
}

func (g *Gopass) loadedCryptoForBackendLocked(cryptoID backend.CryptoBackend) backend.Crypto {
	if g.rs == nil {
		return nil
	}

	aliases := append([]string{""}, g.rs.MountPoints()...)
	for _, alias := range aliases {
		sub, err := g.rs.GetSubStore(alias)
		if err != nil || sub == nil {
			continue
		}
		c := sub.Crypto()
		if c == nil {
			continue
		}
		if cryptoMatchesBackendID(c, cryptoID) {
			return c
		}
	}

	return nil
}

func resolveExistingMountStorage(ctx context.Context, rawStorage, fullPath string) (backend.StorageBackend, string, bool, error) {
	trimmed := strings.TrimSpace(rawStorage)
	if trimmed == "" {
		return backend.FS, "", false, nil
	}

	storageID, name, err := parseMountStorageBackend(trimmed, false)
	if err != nil {
		return backend.FS, "", false, err
	}

	if storageID == backend.FS {
		return storageID, name, true, nil
	}

	be, regErr := backend.StorageRegistry.Get(storageID)
	if regErr != nil {
		return backend.FS, "", false, fmt.Errorf("storage backend %q is not available: %w", name, regErr)
	}
	if hErr := be.Handles(ctx, fullPath); hErr != nil {
		return backend.FS, "", false, fmt.Errorf("directory %q does not use %s storage: %w", fullPath, name, hErr)
	}

	return storageID, name, true, nil
}

func cryptoMatchesBackendID(c backend.Crypto, id backend.CryptoBackend) bool {
	switch id {
	case backend.Age:
		_, ok := c.(*agebackend.Age)

		return ok
	case backend.OpenPGP:
		_, ok := c.(*openpgpbackend.OpenPGP)

		return ok
	case backend.GPGCLI:
		if _, isOpenPGP := c.(*openpgpbackend.OpenPGP); isOpenPGP {
			return false
		}

		return c.Name() == "gpg"
	case backend.Plain:
		return false
	default:
		return false
	}
}

func parseMountStorageBackend(raw string, allowEmptyDefault bool) (backend.StorageBackend, string, error) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	switch norm {
	case "":
		if !allowEmptyDefault {
			return backend.FS, "", nil
		}
		if backend.HasGitBinary() {
			return backend.GitFS, backend.StorageBackendName(backend.GitFS), nil
		}

		return backend.GoGit, backend.StorageBackendName(backend.GoGit), nil
	case "gitfs":
		if !backend.HasGitBinary() {
			return backend.FS, "", errors.New("git binary not found in PATH; choose 'gogit' or 'fs' instead")
		}

		return backend.GitFS, backend.StorageBackendName(backend.GitFS), nil
	case "gogit":
		return backend.GoGit, backend.StorageBackendName(backend.GoGit), nil
	case "fs":
		return backend.FS, backend.StorageBackendName(backend.FS), nil
	default:
		return backend.FS, "", fmt.Errorf("unsupported storage backend %q (supported: gitfs, gogit, fs)", raw)
	}
}

func hasExistingStoreMarker(dir string) bool {
	for _, marker := range []string{agebackend.IDFile, openpgpbackend.IDFile, ".plain-id"} {
		if _, err := os.Lstat(filepath.Join(dir, marker)); err == nil {
			return true
		}
	}

	return false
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
