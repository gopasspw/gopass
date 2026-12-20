package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/gopasspw/gopass/internal/backend"
	agebackend "github.com/gopasspw/gopass/internal/backend/crypto/age"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	openpgpbackend "github.com/gopasspw/gopass/internal/backend/crypto/gpg/openpgp"
	"github.com/gopasspw/gopass/internal/backend/storage/gogit"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store/root"
	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/pkg/termio"
)

// ErrAlreadyInitialized is returned by Setup when the root password store is
// already initialized.
var ErrAlreadyInitialized = errors.New("password store is already initialized")

// SetupMode selects the high-level first-time onboarding workflow performed by Setup.
type SetupMode string

const (
	// SetupModeNew initializes a fresh local root password store with an optional
	// empty Git remote.
	SetupModeNew SetupMode = "new"
	// SetupModeClone clones an existing remote Git password store as the root store.
	SetupModeClone SetupMode = "clone"
	// SetupModeCreateTeam initializes a personal root store and creates a new
	// shared team submount (optionally pushed to an empty Git remote).
	SetupModeCreateTeam SetupMode = "create-team"
	// SetupModeJoinTeam initializes a personal root store and clones an existing
	// shared team repository as a submount.
	SetupModeJoinTeam SetupMode = "join-team"
)

// SetupBackendInfo describes a crypto or storage backend available during setup.
type SetupBackendInfo struct {
	Name        string `json:"name"`
	Available   bool   `json:"available"`
	Default     bool   `json:"default,omitempty"`
	Description string `json:"description,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// SetupIdentity describes an existing usable private key identity discovered for
// a crypto backend.
type SetupIdentity struct {
	ID        string `json:"id"`
	Formatted string `json:"formatted,omitempty"`
}

// SetupEnvironment summarizes the non-interactive host state before running Setup.
type SetupEnvironment struct {
	Initialized     bool               `json:"initialized"`
	DefaultPath     string             `json:"default_path"`
	DefaultName     string             `json:"default_name,omitempty"`
	DefaultEmail    string             `json:"default_email,omitempty"`
	CryptoBackends  []SetupBackendInfo `json:"crypto_backends"`
	StorageBackends []SetupBackendInfo `json:"storage_backends"`
	KeyringExists   map[string]bool    `json:"keyring_exists,omitempty"`
	KeyringLocked   map[string]bool    `json:"keyring_locked,omitempty"`
}

// SetupOptions configures non-interactive first-time vault initialization via Setup.
// Callers MUST invoke Zero() when finished to clear Passphrase from memory.
type SetupOptions struct {
	// Mode selects the onboarding workflow (defaults to SetupModeNew when empty).
	Mode SetupMode
	// CryptoBackend selects the encryption backend for newly initialized stores:
	// "age" (default), "openpgp", or "gpgcli". Ignored in SetupModeClone where
	// the cloned repository's crypto backend is auto-detected.
	CryptoBackend string
	// StorageBackend selects the storage backend: "gitfs", "gogit", or "fs".
	// Empty defaults to "gitfs" (downgraded to "gogit" when git is unavailable).
	StorageBackend string
	// Path overrides the root password store directory (defaults to config.PwStoreDir("")).
	Path string
	// ExistingKeyID selects an existing private key ID to initialize the store with.
	// Mutually exclusive with GenerateKey.
	ExistingKeyID string
	// GenerateKey generates a new private keypair for CryptoBackend before
	// initializing the store. Mutually exclusive with ExistingKeyID.
	GenerateKey bool
	// Name is the user's display name (used for OpenPGP/GPG key generation and Git author config).
	Name string
	// Email is the user's email address (required for OpenPGP/GPG key generation and Git author config).
	Email string
	// Passphrase protects a newly generated keypair or unlocks an existing
	// passphrase-protected keyring during setup. Cloned and zeroed by Setup.
	Passphrase []byte
	// RemoteURL is the optional empty remote for SetupModeNew/SetupModeCreateTeam,
	// or the required Git remote to clone for SetupModeClone/SetupModeJoinTeam.
	RemoteURL string
	// TeamAlias is the mount alias for SetupModeCreateTeam and SetupModeJoinTeam.
	TeamAlias string
	// TeamPath optionally overrides the local directory for the team submount.
	TeamPath string
	// CheckKeys runs post-clone JoinTeam processing (importing .public-keys/ with
	// HostCallbacks.ConfirmKeyImport, verifying decryption, or additively exporting
	// the user's public key) for SetupModeClone and SetupModeJoinTeam.
	CheckKeys bool
}

// Zero clears sensitive passphrase bytes in SetupOptions.
func (o *SetupOptions) Zero() {
	if o == nil {
		return
	}
	clear(o.Passphrase)
	o.Passphrase = nil
}

// SafeStr returns a redacted summary safe for debug logs and diagnostics.
func (o SetupOptions) SafeStr() string {
	return fmt.Sprintf(
		"SetupOptions{mode:%q, crypto:%q, storage:%q, generateKey:%t, hasExistingKey:%t, hasPassphrase:%t, hasRemote:%t, team:%q}",
		o.Mode,
		o.CryptoBackend,
		o.StorageBackend,
		o.GenerateKey,
		strings.TrimSpace(o.ExistingKeyID) != "",
		len(o.Passphrase) > 0,
		strings.TrimSpace(o.RemoteURL) != "",
		o.TeamAlias,
	)
}

// String implements fmt.Stringer using SafeStr so secret passphrases are never logged.
func (o SetupOptions) String() string {
	return o.SafeStr()
}

// SetupResult reports non-secret details produced by Setup.
type SetupResult struct {
	StorePath       string   `json:"store_path"`
	CryptoBackend   string   `json:"crypto_backend"`
	StorageBackend  string   `json:"storage_backend"`
	Recipients      []string `json:"recipients,omitempty"`
	GeneratedKeyID  string   `json:"generated_key_id,omitempty"`
	TeamAlias       string   `json:"team_alias,omitempty"`
	TeamPath        string   `json:"team_path,omitempty"`
	TeamKeyExported bool     `json:"team_key_exported,omitempty"`
	TeamCanDecrypt  bool     `json:"team_can_decrypt,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
}

// InspectSetup inspects the host environment without initializing a store or
// triggering any interactive passphrase prompt, pinentry, or hardware key touch.
func InspectSetup(ctx context.Context) (SetupEnvironment, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	cfg := config.New()
	st := root.New(cfg)
	inspectCtx := cfg.WithConfig(ctx)

	initialized, err := st.IsInitialized(inspectCtx)
	if err != nil {
		return SetupEnvironment{}, fmt.Errorf("failed to check store initialization: %w", err)
	}

	hasGPG := backend.HasGPGBinary(inspectCtx)
	hasGit := backend.HasGitBinary()

	gpgReason := ""
	if !hasGPG {
		gpgReason = "gpg binary not found in PATH"
	}

	gitReason := ""
	if !hasGit {
		gitReason = "git binary not found in PATH"
	}

	env := SetupEnvironment{
		Initialized:  initialized,
		DefaultPath:  config.PwStoreDir(""),
		DefaultName:  termio.DetectName(inspectCtx, nil),
		DefaultEmail: termio.DetectEmail(inspectCtx, nil),
		CryptoBackends: []SetupBackendInfo{
			{
				Name:        "age",
				Available:   true,
				Default:     true,
				Description: "Modern pure-Go encryption (post-quantum hybrid X25519+MLKEM768)",
			},
			{
				Name:        "openpgp",
				Available:   true,
				Description: "Pure-Go OpenPGP (pass-compatible .gpg files, no external gpg required)",
			},
			{
				Name:        "gpgcli",
				Available:   hasGPG,
				Description: "System GnuPG CLI (uses existing GPG keyring and smartcards)",
				Reason:      gpgReason,
			},
		},
		StorageBackends: []SetupBackendInfo{
			{
				Name:        "gitfs",
				Available:   hasGit,
				Default:     hasGit,
				Description: "Git CLI (recommended for history and remote sync)",
				Reason:      gitReason,
			},
			{
				Name:        "gogit",
				Available:   true,
				Default:     !hasGit,
				Description: "Pure-Go Git (built-in Git support without external git binary)",
			},
			{
				Name:        "fs",
				Available:   true,
				Description: "Local filesystem only (no Git history or remote sync)",
			},
		},
		KeyringExists: make(map[string]bool, 3),
		KeyringLocked: make(map[string]bool, 3),
	}

	inspectKeyringState(inspectCtx, &env, hasGPG)

	return env, nil
}

func inspectKeyringState(ctx context.Context, env *SetupEnvironment, hasGPG bool) {
	ageIDPath := filepath.Join(appdir.UserConfig(), "age", "identities")
	if fi, err := os.Stat(ageIDPath); err == nil && fi.Mode().IsRegular() {
		env.KeyringExists["age"] = true
		if a, aErr := agebackend.New(ctx, false, ""); aErr == nil {
			if st, stErr := a.UnlockStatus(ctx); stErr == nil {
				env.KeyringLocked["age"] = st.NeedsPassphrase && !st.Unlocked
			} else {
				env.KeyringLocked["age"] = true
			}
		}
	}

	openpgpSecPath := filepath.Join(appdir.UserConfig(), "openpgp", openpgpbackend.DefaultSecringFile)
	if fi, err := os.Stat(openpgpSecPath); err == nil && fi.Mode().IsRegular() {
		env.KeyringExists["openpgp"] = true
		if o, oErr := openpgpbackend.New(openpgpbackend.Config{}); oErr == nil {
			if st, stErr := o.UnlockStatus(ctx); stErr == nil {
				env.KeyringLocked["openpgp"] = st.NeedsPassphrase && !st.Unlocked
			}
		}
	}

	env.KeyringExists["gpgcli"] = hasGPG
	env.KeyringLocked["gpgcli"] = false
}

// ListSetupIdentities lists usable private key identities for the requested
// crypto backend ("age", "openpgp", or "gpgcli").
//
// For passphrase-protected keyrings (such as an existing encrypted age
// identities file), callers may supply passphrase (cloned and zeroed on return)
// or rely on HostCallbacks.PromptPassphrase via opts. When passphrase is empty
// and no callback is supplied, locked keyrings fail closed instead of prompting
// on a TTY.
func ListSetupIdentities(ctx context.Context, cryptoBackend string, passphrase []byte, opts ...Option) ([]SetupIdentity, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	pw := slices.Clone(passphrase)
	defer clear(pw)

	ao := parseAPIOptions(opts...)
	cfg := config.New()
	setupCtx := buildSetupContext(ctx, cfg, ao, nil)

	cryptoID, _, err := parseSetupCryptoBackend(setupCtx, cryptoBackend)
	if err != nil {
		return nil, err
	}

	crypto, err := backend.NewCrypto(setupCtx, cryptoID)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize %s backend: %w", cryptoBackend, err)
	}

	if len(pw) > 0 {
		if err := unlockCryptoIfNeeded(setupCtx, crypto, pw); err != nil {
			return nil, err
		}
	}

	ids, err := crypto.ListIdentities(setupCtx)
	if err != nil {
		if errors.Is(err, ErrInvalidPassphrase) {
			return nil, err
		}

		return nil, fmt.Errorf("failed to list %s identities: %w", cryptoBackend, err)
	}

	outIDs := make([]SetupIdentity, 0, len(ids))
	for _, id := range ids {
		formatted := strings.TrimSpace(crypto.FormatKey(setupCtx, id, ""))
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

type validatedSetup struct {
	mode          SetupMode
	cryptoID      backend.CryptoBackend
	cryptoName    string
	storageID     backend.StorageBackend
	storageName   string
	rootPath      string
	existingKeyID string
	generateKey   bool
	name          string
	email         string
	remoteURL     string
	teamAlias     string
	teamPath      string
	checkKeys     bool
}

// Setup initializes a brand-new password store (or clones an existing one, with
// optional team submount creation or joining) and returns a ready-to-use *Gopass
// instance along with a structured SetupResult.
//
// Setup fails with ErrAlreadyInitialized if a root store is already initialized,
// never allows the unencrypted "plain" backend, validates all paths, mount
// aliases, and remote URLs, and fails closed on any unconfigured HostCallbacks.
func Setup(ctx context.Context, setupOpts SetupOptions, apiOpts ...Option) (*Gopass, SetupResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	pw := slices.Clone(setupOpts.Passphrase)
	defer clear(pw)

	ao := parseAPIOptions(apiOpts...)
	cfg := config.New()
	probeCtx := buildSetupContext(ctx, cfg, ao, nil)

	probe := root.New(cfg)
	initialized, err := probe.IsInitialized(probeCtx)
	if err != nil {
		return nil, SetupResult{}, fmt.Errorf("failed to check store initialization: %w", err)
	}
	if initialized {
		return nil, SetupResult{}, ErrAlreadyInitialized
	}

	plan, err := validateSetupPlan(probeCtx, setupOpts, pw, ao)
	if err != nil {
		return nil, SetupResult{}, err
	}

	var result SetupResult
	switch plan.mode {
	case SetupModeNew:
		result, err = executeSetupNew(ctx, cfg, ao, plan, pw)
	case SetupModeClone:
		result, err = executeSetupClone(ctx, cfg, ao, plan)
	case SetupModeCreateTeam:
		result, err = executeSetupCreateTeam(ctx, cfg, ao, plan, pw)
	case SetupModeJoinTeam:
		result, err = executeSetupJoinTeam(ctx, cfg, ao, plan, pw)
	default:
		return nil, SetupResult{}, fmt.Errorf("unsupported setup mode %q", plan.mode)
	}
	if err != nil {
		return nil, SetupResult{}, err
	}

	// Re-open via NewWithOptions so the returned *Gopass holds standard
	// HostCallbacks (never any setup-scoped passphrase closure) and verifies
	// that the freshly initialized store loads cleanly from disk.
	gp, err := NewWithOptions(ctx, apiOpts...)
	if err != nil {
		return nil, result, fmt.Errorf("failed to open newly initialized store: %w", err)
	}

	// Warm the active in-process unlock cache when the caller just supplied a
	// passphrase during vault creation so the GUI does not immediately prompt a
	// second time. Lock() clears this session normally.
	if len(pw) > 0 && plan.mode != SetupModeClone {
		_ = gp.Unlock(ctx, pw)
	}

	enrichSetupResult(ctx, gp, &result)

	return gp, result, nil
}

func parseAPIOptions(opts ...Option) apiOptions {
	var ao apiOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&ao)
		}
	}

	return ao
}

// buildSetupContext creates a fail-closed setup context. When inlinePassphrase
// is non-empty, a scoped passphrase callback backed by that slice is attached
// solely for setupCtx (which is discarded before Setup returns).
func buildSetupContext(ctx context.Context, cfg *config.Config, ao apiOptions, inlinePassphrase []byte) context.Context {
	setupCtx := ctx
	if cfg != nil {
		setupCtx = cfg.WithConfig(setupCtx)
	}
	if ao.cloneDepth > 0 {
		setupCtx = gogit.WithCloneDepth(setupCtx, ao.cloneDepth)
	}

	// Always apply HostCallbacks (defaulting to an empty fail-closed struct) so
	// Setup never falls back to interactive TTY prompts or silent auto-approval.
	cb := HostCallbacks{}
	if ao.callbacks != nil {
		cb = *ao.callbacks
	}
	if len(inlinePassphrase) > 0 {
		cb.PromptPassphrase = func(_ context.Context, _ string, _ bool) ([]byte, error) {
			return slices.Clone(inlinePassphrase), nil
		}
	} else if !ao.requireKeyProviders && cb.PromptPassphrase == nil {
		// Attach an explicit fail-closed passphrase callback rather than leaving
		// PromptPassphrase nil so local keyring inspection (e.g. non-existent age
		// keyring or OpenPGP secret-key metadata) still operates without an
		// external mobile key provider, while any unexpected passphrase prompt
		// still fails closed with ErrCallbackNotConfigured.
		cb.PromptPassphrase = func(_ context.Context, _ string, _ bool) ([]byte, error) {
			return nil, fmt.Errorf("passphrase prompt: %w", ErrCallbackNotConfigured)
		}
	}

	setupCtx = applyHostCallbacks(setupCtx, &cb, ao.requireKeyProviders)
	setupCtx = agebackend.WithOnlyNative(setupCtx, true)
	setupCtx = gpg.WithAlwaysTrust(setupCtx, false)
	setupCtx = ctxutil.WithHidden(setupCtx, true)

	return setupCtx
}

func validateSetupPlan(ctx context.Context, opts SetupOptions, pw []byte, ao apiOptions) (validatedSetup, error) {
	mode := opts.Mode
	if mode == "" {
		mode = SetupModeNew
	}

	switch mode {
	case SetupModeNew, SetupModeClone, SetupModeCreateTeam, SetupModeJoinTeam:
	default:
		return validatedSetup{}, fmt.Errorf("invalid setup mode %q", mode)
	}

	remoteURL := strings.TrimSpace(opts.RemoteURL)
	if remoteURL != "" {
		if err := backend.ValidateRCSArg("remote", remoteURL); err != nil {
			return validatedSetup{}, fmt.Errorf("invalid git remote URL: %w", err)
		}
	}
	if (mode == SetupModeClone || mode == SetupModeJoinTeam) && remoteURL == "" {
		return validatedSetup{}, fmt.Errorf("git remote URL is required for %s setup", mode)
	}

	storageID, storageName, err := parseSetupStorageBackend(opts.StorageBackend, mode, remoteURL)
	if err != nil {
		return validatedSetup{}, err
	}

	rawRootPath := strings.TrimSpace(opts.Path)
	if rawRootPath == "" {
		rawRootPath = config.PwStoreDir("")
	}
	rootPath, err := validateMountTargetPath(rawRootPath, mode == SetupModeClone)
	if err != nil {
		return validatedSetup{}, fmt.Errorf("invalid store path: %w", err)
	}

	name := strings.TrimSpace(opts.Name)
	email := strings.TrimSpace(opts.Email)
	if err := validateSetupUserField("name", name, false); err != nil {
		return validatedSetup{}, err
	}
	if err := validateSetupUserField("email", email, false); err != nil {
		return validatedSetup{}, err
	}

	plan := validatedSetup{
		mode:        mode,
		storageID:   storageID,
		storageName: storageName,
		rootPath:    rootPath,
		name:        name,
		email:       email,
		remoteURL:   remoteURL,
		checkKeys:   opts.CheckKeys,
	}

	if mode != SetupModeClone {
		if err := populateSetupCryptoPlan(ctx, &plan, opts, pw, ao); err != nil {
			return validatedSetup{}, err
		}
	}

	if mode == SetupModeCreateTeam || mode == SetupModeJoinTeam {
		if err := populateSetupTeamPlan(&plan, opts); err != nil {
			return validatedSetup{}, err
		}
	}

	return plan, nil
}

func populateSetupCryptoPlan(ctx context.Context, plan *validatedSetup, opts SetupOptions, pw []byte, ao apiOptions) error {
	cryptoID, cryptoName, err := parseSetupCryptoBackend(ctx, opts.CryptoBackend)
	if err != nil {
		return err
	}

	plan.cryptoID = cryptoID
	plan.cryptoName = cryptoName
	plan.existingKeyID = strings.TrimSpace(opts.ExistingKeyID)
	plan.generateKey = opts.GenerateKey

	if plan.existingKeyID == "" && !plan.generateKey {
		return errors.New("either ExistingKeyID or GenerateKey must be specified")
	}
	if plan.existingKeyID != "" && plan.generateKey {
		return errors.New("ExistingKeyID and GenerateKey are mutually exclusive")
	}
	if plan.existingKeyID != "" {
		return validateSetupUserField("key ID", plan.existingKeyID, false)
	}

	return validateSetupKeygenInputs(ctx, cryptoID, plan.name, plan.email, pw, ao)
}

func populateSetupTeamPlan(plan *validatedSetup, opts SetupOptions) error {
	teamAlias := root.CleanMountAlias(strings.TrimSpace(opts.TeamAlias))
	if err := root.ValidateMountAlias(teamAlias); err != nil {
		return fmt.Errorf("invalid team mount alias %q: %w", opts.TeamAlias, err)
	}

	rawTeamPath := strings.TrimSpace(opts.TeamPath)
	if rawTeamPath == "" {
		rawTeamPath = config.PwStoreDir(teamAlias)
		if rawTeamPath == "" {
			return fmt.Errorf("failed to resolve default path for team mount %q", teamAlias)
		}
	}

	teamPath, err := validateMountTargetPath(rawTeamPath, plan.mode == SetupModeJoinTeam)
	if err != nil {
		return fmt.Errorf("invalid team store path: %w", err)
	}
	if canonicalNewPath(teamPath) == canonicalNewPath(plan.rootPath) {
		return errors.New("team store path must differ from root store path")
	}

	plan.teamAlias = teamAlias
	plan.teamPath = teamPath

	return nil
}

func parseSetupCryptoBackend(ctx context.Context, raw string) (backend.CryptoBackend, string, error) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if norm == "" {
		norm = "age"
	}

	switch norm {
	case "age":
		return backend.Age, "age", nil
	case "openpgp":
		return backend.OpenPGP, "openpgp", nil
	case "gpgcli", "gpg":
		if !backend.HasGPGBinary(ctx) {
			return backend.Plain, "", errors.New("gpg binary not found in PATH; choose 'age' or 'openpgp' instead")
		}

		return backend.GPGCLI, "gpgcli", nil
	case "plain":
		return backend.Plain, "", errors.New("unencrypted 'plain' backend is not permitted during setup")
	default:
		return backend.Plain, "", fmt.Errorf("unsupported crypto backend %q (supported: age, openpgp, gpgcli)", raw)
	}
}

func parseSetupStorageBackend(raw string, mode SetupMode, remoteURL string) (backend.StorageBackend, string, error) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	var be backend.StorageBackend
	switch norm {
	case "":
		if backend.HasGitBinary() {
			be = backend.GitFS
		} else {
			be = backend.GoGit
		}
	case "gitfs":
		if backend.HasGitBinary() {
			be = backend.GitFS
		} else {
			be = backend.GoGit
		}
	case "gogit":
		be = backend.GoGit
	case "fs":
		be = backend.FS
	default:
		return backend.FS, "", fmt.Errorf("unsupported storage backend %q (supported: gitfs, gogit, fs)", raw)
	}

	if be == backend.FS && (mode == SetupModeClone || mode == SetupModeJoinTeam || remoteURL != "") {
		return backend.FS, "", errors.New("filesystem-only storage ('fs') cannot be used with Git cloning or remote sync")
	}

	return be, backend.StorageBackendName(be), nil
}

func validateSetupKeygenInputs(ctx context.Context, cryptoID backend.CryptoBackend, name, email string, pw []byte, ao apiOptions) error {
	switch cryptoID {
	case backend.Age:
		hasProvider := ao.callbacks != nil && ao.callbacks.AgeIdentityProvider != nil
		hasKeyringRecipients := strings.TrimSpace(config.UserString(ctx, "age.keyring-recipients")) != ""
		if !hasProvider && !hasKeyringRecipients && len(pw) == 0 {
			return errors.New("a passphrase is required to protect the new age key")
		}
	case backend.OpenPGP:
		if err := validateSetupUserField("name", name, true); err != nil {
			return err
		}
		if err := validateSetupUserField("email", email, true); err != nil {
			return err
		}
		if name == "" && email == "" {
			return errors.New("name or email is required to generate an OpenPGP key")
		}
		hasProvider := ao.callbacks != nil && ao.callbacks.OpenPGPKeyProvider != nil
		if !hasProvider && len(pw) == 0 {
			return errors.New("a passphrase is required to protect the new OpenPGP key")
		}
	case backend.GPGCLI:
		if name == "" {
			return errors.New("name is required to generate a GPG key")
		}
		if email == "" {
			return errors.New("email is required to generate a GPG key")
		}
		if len(pw) == 0 {
			return errors.New("a passphrase is required to protect the new GPG key")
		}
		if bytes.ContainsAny(pw, "\r\n\x00") {
			return errors.New("GPG passphrase must not contain CR, LF, or NUL characters")
		}
	case backend.Plain:
		return errors.New("unencrypted 'plain' backend is not permitted")
	}

	return nil
}

func validateSetupUserField(field, val string, openpgpStrict bool) error {
	for _, r := range val {
		if unicode.IsControl(r) {
			return fmt.Errorf("invalid %s: control characters are not permitted", field)
		}
	}
	if openpgpStrict && strings.ContainsAny(val, "()<>") {
		return fmt.Errorf("invalid %s: characters '(', ')', '<', '>' are not permitted in OpenPGP user IDs", field)
	}

	return nil
}

func executeSetupNew(ctx context.Context, cfg *config.Config, ao apiOptions, plan validatedSetup, pw []byte) (SetupResult, error) {
	setupCtx := buildSetupContext(ctx, cfg, ao, pw)
	if plan.name != "" {
		setupCtx = ctxutil.WithUsername(setupCtx, plan.name)
	}
	if plan.email != "" {
		setupCtx = ctxutil.WithEmail(setupCtx, plan.email)
	}

	keyID, generatedKeyID, err := resolveOrGenerateSetupKey(setupCtx, plan, pw)
	if err != nil {
		return SetupResult{}, err
	}

	rootExistedBefore := pathExists(plan.rootPath)
	st := root.New(cfg)
	applyImportFunc(st, ao)

	if err := initStoreLocation(setupCtx, cfg, st, "", plan.rootPath, plan.cryptoID, plan.storageID, keyID, plan.name, plan.email); err != nil {
		rollbackStoreLocation(cfg, "", plan.rootPath, rootExistedBefore)

		return SetupResult{}, err
	}

	if plan.remoteURL != "" {
		if err := attachEmptyGitRemoteAndPush(setupCtx, st, "", plan.remoteURL); err != nil {
			rollbackStoreLocation(cfg, "", plan.rootPath, rootExistedBefore)

			return SetupResult{}, err
		}
	}

	return SetupResult{
		StorePath:      plan.rootPath,
		CryptoBackend:  plan.cryptoName,
		StorageBackend: plan.storageName,
		GeneratedKeyID: generatedKeyID,
	}, nil
}

func executeSetupClone(ctx context.Context, cfg *config.Config, ao apiOptions, plan validatedSetup) (SetupResult, error) {
	cloneCtx := buildSetupContext(ctx, cfg, ao, nil)
	if plan.name != "" {
		cloneCtx = ctxutil.WithUsername(cloneCtx, plan.name)
	}
	if plan.email != "" {
		cloneCtx = ctxutil.WithEmail(cloneCtx, plan.email)
	}

	existedBefore := pathExists(plan.rootPath)
	if err := ensureParentDir(plan.rootPath); err != nil {
		return SetupResult{}, fmt.Errorf("failed to create store parent directory: %w", err)
	}

	if _, err := backend.Clone(cloneCtx, plan.storageID, plan.remoteURL, plan.rootPath); err != nil {
		cleanupIfCreated(existedBefore, plan.rootPath)

		return SetupResult{}, fmt.Errorf("failed to clone repository %q: %w", backend.RedactURL(plan.remoteURL), err)
	}

	if err := cfg.SetPath(plan.rootPath); err != nil {
		cleanupIfCreated(existedBefore, plan.rootPath)

		return SetupResult{}, fmt.Errorf("failed to save root store path: %w", err)
	}
	if err := cfg.Set("", "storage.backend", plan.storageName); err != nil {
		cleanupIfCreated(existedBefore, plan.rootPath)

		return SetupResult{}, fmt.Errorf("failed to persist storage backend: %w", err)
	}

	st := root.New(cfg)
	applyImportFunc(st, ao)
	checkCtx := buildSetupContext(ctx, cfg, ao, nil)
	inited, err := st.IsInitialized(checkCtx)
	if err != nil {
		_ = cfg.Unset("", "mounts.path")
		cleanupIfCreated(existedBefore, plan.rootPath)

		return SetupResult{}, fmt.Errorf("failed to inspect cloned store: %w", err)
	}
	if !inited {
		_ = cfg.Unset("", "mounts.path")
		cleanupIfCreated(existedBefore, plan.rootPath)

		return SetupResult{}, errors.New("cloned repository is not an initialized password store; use 'Create new vault' with this remote for an empty repository")
	}

	if plan.name != "" || plan.email != "" {
		_ = st.RCSInitConfig(checkCtx, "", plan.name, plan.email)
	}

	res := SetupResult{
		StorePath:      plan.rootPath,
		StorageBackend: plan.storageName,
	}

	if plan.checkKeys {
		exported, joinErr := st.JoinTeam(checkCtx, "")
		if joinErr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("key check warning: %s", joinErr))
		} else {
			res.TeamKeyExported = exported
			res.TeamCanDecrypt = !exported
		}
	}

	return res, nil
}

func executeSetupCreateTeam(ctx context.Context, cfg *config.Config, ao apiOptions, plan validatedSetup, pw []byte) (SetupResult, error) {
	setupCtx := buildSetupContext(ctx, cfg, ao, pw)
	if plan.name != "" {
		setupCtx = ctxutil.WithUsername(setupCtx, plan.name)
	}
	if plan.email != "" {
		setupCtx = ctxutil.WithEmail(setupCtx, plan.email)
	}

	keyID, generatedKeyID, err := resolveOrGenerateSetupKey(setupCtx, plan, pw)
	if err != nil {
		return SetupResult{}, err
	}

	rootExistedBefore := pathExists(plan.rootPath)
	teamExistedBefore := pathExists(plan.teamPath)
	st := root.New(cfg)
	applyImportFunc(st, ao)

	if err := initStoreLocation(setupCtx, cfg, st, "", plan.rootPath, plan.cryptoID, plan.storageID, keyID, plan.name, plan.email); err != nil {
		rollbackStoreLocation(cfg, "", plan.rootPath, rootExistedBefore)

		return SetupResult{}, fmt.Errorf("failed to initialize personal root store: %w", err)
	}

	if err := initStoreLocation(setupCtx, cfg, st, plan.teamAlias, plan.teamPath, plan.cryptoID, plan.storageID, keyID, plan.name, plan.email); err != nil {
		rollbackStoreLocation(cfg, plan.teamAlias, plan.teamPath, teamExistedBefore)
		rollbackStoreLocation(cfg, "", plan.rootPath, rootExistedBefore)

		return SetupResult{}, fmt.Errorf("failed to initialize team store %q: %w", plan.teamAlias, err)
	}

	if plan.remoteURL != "" {
		if err := attachEmptyGitRemoteAndPush(setupCtx, st, plan.teamAlias, plan.remoteURL); err != nil {
			rollbackStoreLocation(cfg, plan.teamAlias, plan.teamPath, teamExistedBefore)
			rollbackStoreLocation(cfg, "", plan.rootPath, rootExistedBefore)

			return SetupResult{}, err
		}
	}

	return SetupResult{
		StorePath:      plan.rootPath,
		CryptoBackend:  plan.cryptoName,
		StorageBackend: plan.storageName,
		GeneratedKeyID: generatedKeyID,
		TeamAlias:      plan.teamAlias,
		TeamPath:       plan.teamPath,
		TeamCanDecrypt: true,
	}, nil
}

func executeSetupJoinTeam(ctx context.Context, cfg *config.Config, ao apiOptions, plan validatedSetup, pw []byte) (SetupResult, error) {
	setupCtx := buildSetupContext(ctx, cfg, ao, pw)
	if plan.name != "" {
		setupCtx = ctxutil.WithUsername(setupCtx, plan.name)
	}
	if plan.email != "" {
		setupCtx = ctxutil.WithEmail(setupCtx, plan.email)
	}

	keyID, generatedKeyID, err := resolveOrGenerateSetupKey(setupCtx, plan, pw)
	if err != nil {
		return SetupResult{}, err
	}

	// Clone the team repository first so an unreachable remote or declined SSH
	// host-key TOFU prompt aborts cleanly before initializing the personal root store.
	teamExistedBefore := pathExists(plan.teamPath)
	if err := ensureParentDir(plan.teamPath); err != nil {
		return SetupResult{}, fmt.Errorf("failed to create team store parent directory: %w", err)
	}

	// Clone without forcing a crypto backend so DetectCrypto auto-detects the
	// cloned team repository's backend (.age-recipients vs .gpg-id).
	cloneCtx := buildSetupContext(ctx, cfg, ao, pw)
	if plan.name != "" {
		cloneCtx = ctxutil.WithUsername(cloneCtx, plan.name)
	}
	if plan.email != "" {
		cloneCtx = ctxutil.WithEmail(cloneCtx, plan.email)
	}

	if _, err := backend.Clone(cloneCtx, plan.storageID, plan.remoteURL, plan.teamPath); err != nil {
		cleanupIfCreated(teamExistedBefore, plan.teamPath)

		return SetupResult{}, fmt.Errorf("failed to clone team repository %q: %w", backend.RedactURL(plan.remoteURL), err)
	}

	rootExistedBefore := pathExists(plan.rootPath)
	st := root.New(cfg)
	applyImportFunc(st, ao)

	if err := initStoreLocation(setupCtx, cfg, st, "", plan.rootPath, plan.cryptoID, plan.storageID, keyID, plan.name, plan.email); err != nil {
		cleanupIfCreated(teamExistedBefore, plan.teamPath)
		rollbackStoreLocation(cfg, "", plan.rootPath, rootExistedBefore)

		return SetupResult{}, fmt.Errorf("failed to initialize personal root store: %w", err)
	}

	if err := st.AddMount(cloneCtx, plan.teamAlias, plan.teamPath); err != nil {
		rollbackStoreLocation(cfg, plan.teamAlias, plan.teamPath, teamExistedBefore)
		rollbackStoreLocation(cfg, "", plan.rootPath, rootExistedBefore)

		return SetupResult{}, fmt.Errorf("failed to mount cloned team repository at %q: %w", plan.teamAlias, err)
	}

	_ = cfg.Set("", "store."+plan.teamAlias+".storage.backend", plan.storageName)
	if plan.name != "" || plan.email != "" {
		_ = st.RCSInitConfig(cloneCtx, plan.teamAlias, plan.name, plan.email)
	}

	res := SetupResult{
		StorePath:      plan.rootPath,
		CryptoBackend:  plan.cryptoName,
		StorageBackend: plan.storageName,
		GeneratedKeyID: generatedKeyID,
		TeamAlias:      plan.teamAlias,
		TeamPath:       plan.teamPath,
	}

	if plan.checkKeys {
		exported, joinErr := st.JoinTeam(cloneCtx, plan.teamAlias)
		if joinErr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("team key check warning: %s", joinErr))
		} else {
			res.TeamKeyExported = exported
			res.TeamCanDecrypt = !exported
		}
	}

	return res, nil
}

func resolveOrGenerateSetupKey(ctx context.Context, plan validatedSetup, pw []byte) (string, string, error) {
	crypto, err := backend.NewCrypto(ctx, plan.cryptoID)
	if err != nil {
		return "", "", fmt.Errorf("failed to initialize %s backend: %w", plan.cryptoName, err)
	}

	if plan.existingKeyID != "" {
		return resolveExistingSetupKey(ctx, crypto, plan, pw)
	}

	// If an existing passphrase-protected keyring is already present (e.g. an
	// existing age identities file), validate pw up front so a wrong passphrase
	// fails cleanly with ErrInvalidPassphrase before appending a new identity.
	if len(pw) > 0 {
		if err := unlockCryptoIfNeeded(ctx, crypto, pw); err != nil {
			return "", "", err
		}
	}

	var beforeIDs []string
	if plan.cryptoID == backend.GPGCLI {
		beforeIDs, _ = crypto.ListIdentities(gpg.WithUseCache(ctx, false))
	}

	keyID, err := crypto.GenerateIdentity(ctx, plan.name, plan.email, string(pw))
	if err != nil {
		return "", "", fmt.Errorf("failed to generate %s identity: %w", plan.cryptoName, err)
	}

	if keyID == "" {
		// gpgcli may omit the fingerprint from batch output; locate the newly
		// generated key by refreshing the key list.
		afterIDs, listErr := crypto.ListIdentities(gpg.WithUseCache(ctx, false))
		if listErr != nil || len(afterIDs) == 0 {
			return "", "", fmt.Errorf("generated %s key could not be located in keyring", plan.cryptoName)
		}
		for _, cand := range afterIDs {
			if !slices.Contains(beforeIDs, cand) {
				keyID = cand

				break
			}
		}
		if keyID == "" {
			keyID = afterIDs[0]
		}
	}

	return keyID, keyID, nil
}

func resolveExistingSetupKey(ctx context.Context, crypto backend.Crypto, plan validatedSetup, pw []byte) (string, string, error) {
	if len(pw) > 0 {
		if err := unlockCryptoIfNeeded(ctx, crypto, pw); err != nil {
			return "", "", err
		}
	}

	ids, err := crypto.FindIdentities(ctx, plan.existingKeyID)
	if err != nil {
		if errors.Is(err, ErrInvalidPassphrase) {
			return "", "", err
		}

		return "", "", fmt.Errorf("failed to verify existing key %q: %w", plan.existingKeyID, err)
	}
	if len(ids) == 0 {
		return "", "", fmt.Errorf("existing private key %q was not found in %s keyring", plan.existingKeyID, plan.cryptoName)
	}

	return plan.existingKeyID, "", nil
}

func initStoreLocation(
	ctx context.Context,
	cfg *config.Config,
	st *root.Store,
	alias string,
	path string,
	cryptoID backend.CryptoBackend,
	storageID backend.StorageBackend,
	keyID string,
	name string,
	email string,
) error {
	initCtx := backend.WithCryptoBackend(ctx, cryptoID)
	initCtx = backend.WithStorageBackend(initCtx, storageID)

	if err := st.Init(initCtx, alias, path, keyID); err != nil {
		return fmt.Errorf("failed to initialize store at %q: %w", path, err)
	}

	storageKey := "storage.backend"
	if alias != "" {
		storageKey = "store." + alias + ".storage.backend"
	}
	if err := cfg.Set("", storageKey, backend.StorageBackendName(storageID)); err != nil {
		return fmt.Errorf("failed to persist %s: %w", storageKey, err)
	}

	// Persist crypto.backend when pure-Go OpenPGP is explicitly selected so
	// subsequent openings do not allow gpgcli (higher detection priority) to
	// shadow the local OpenPGP keyring on machines that also have gpg installed.
	if cryptoID == backend.OpenPGP {
		if err := cfg.Set("", "crypto.backend", "openpgp"); err != nil {
			return fmt.Errorf("failed to persist crypto.backend: %w", err)
		}
	}

	if alias != "" {
		if err := st.AddMount(initCtx, alias, path); err != nil {
			return fmt.Errorf("failed to register mount %q: %w", alias, err)
		}
	}

	if storageID != backend.FS {
		if err := st.RCSInit(initCtx, alias, name, email); err != nil && !errors.Is(err, backend.ErrNotSupported) {
			return fmt.Errorf("failed to initialize git storage: %w", err)
		}
	}

	return nil
}

type setupRemoteBranchLister interface {
	ListRemoteBranches(ctx context.Context, remote string) ([]string, error)
}

func attachEmptyGitRemoteAndPush(ctx context.Context, st *root.Store, alias, remoteURL string) error {
	if err := st.RCSAddRemote(ctx, alias, "origin", remoteURL); err != nil {
		return fmt.Errorf("failed to add git remote: %w", err)
	}

	storage := st.Storage(ctx, alias)
	if lister, ok := storage.(setupRemoteBranchLister); ok {
		branches, err := lister.ListRemoteBranches(ctx, "origin")
		if err != nil {
			_ = st.RCSRemoveRemote(ctx, alias, "origin")

			return fmt.Errorf("failed to inspect git remote %q: %w", backend.RedactURL(remoteURL), err)
		}
		if len(branches) > 0 {
			_ = st.RCSRemoveRemote(ctx, alias, "origin")

			return fmt.Errorf(
				"git remote %q is not empty (found branch(es): %s); refusing to push unrelated history — clone this repository instead",
				backend.RedactURL(remoteURL),
				strings.Join(branches, ", "),
			)
		}
	}

	if err := st.RCSPush(ctx, alias, "origin", ""); err != nil {
		return fmt.Errorf("failed to push to git remote %q: %w", backend.RedactURL(remoteURL), err)
	}

	return nil
}

func unlockCryptoIfNeeded(ctx context.Context, crypto backend.Crypto, pw []byte) error {
	statusProv, okStatus := crypto.(backend.UnlockStatusProvider)
	unlocker, okUnlock := crypto.(backend.PassphraseUnlocker)
	if !okStatus || !okUnlock {
		return nil
	}

	st, err := statusProv.UnlockStatus(ctx)
	if err != nil {
		return err
	}
	if !st.NeedsPassphrase || st.Unlocked {
		return nil
	}

	if err := unlocker.UnlockWithPassphrase(ctx, pw); err != nil {
		if errors.Is(err, ErrInvalidPassphrase) {
			return err
		}

		return fmt.Errorf("failed to unlock %s keyring: %w", crypto.Name(), err)
	}

	return nil
}

func applyImportFunc(st *root.Store, ao apiOptions) {
	if ao.callbacks != nil && ao.callbacks.ConfirmKeyImport != nil {
		cb := ao.callbacks.ConfirmKeyImport
		st.SetImportFunc(func(callCtx context.Context, keyID string, names []string) bool {
			return cb(callCtx, keyID, slices.Clone(names))
		})

		return
	}

	st.SetImportFunc(func(_ context.Context, _ string, _ []string) bool {
		return false
	})
}

func enrichSetupResult(ctx context.Context, gp *Gopass, res *SetupResult) {
	if gp == nil || res == nil {
		return
	}

	enrichSetupResultFromMounts(ctx, gp, res)

	recpList, err := gp.Recipients(ctx, "")
	if err != nil || recpList == nil {
		return
	}

	recps := make([]string, 0, len(recpList.Recipients))
	for _, r := range recpList.Recipients {
		recps = append(recps, r.ID)
	}
	res.Recipients = recps
}

func enrichSetupResultFromMounts(ctx context.Context, gp *Gopass, res *SetupResult) {
	mounts, err := gp.Mounts(ctx)
	if err != nil {
		return
	}

	for _, m := range mounts {
		if !m.IsRoot {
			continue
		}
		if m.Path != "" {
			res.StorePath = m.Path
		}
		if m.Crypto != "" && res.CryptoBackend == "" {
			res.CryptoBackend = m.Crypto
		}
		if m.Storage != "" && res.StorageBackend == "" {
			res.StorageBackend = m.Storage
		}
	}
}

func pathExists(p string) bool {
	_, err := os.Lstat(p)

	return err == nil
}

func ensureParentDir(p string) error {
	parent := filepath.Dir(p)
	if fsutil.IsDir(parent) {
		return nil
	}

	return os.MkdirAll(parent, 0o700)
}

func cleanupIfCreated(existedBefore bool, p string) {
	if !existedBefore {
		_ = os.RemoveAll(p)

		return
	}

	// For clone destinations validated empty before cloning, clear any partial
	// files created inside the pre-existing empty directory so retries succeed.
	entries, err := os.ReadDir(p)
	if err != nil {
		return
	}
	for _, entry := range entries {
		_ = os.RemoveAll(filepath.Join(p, entry.Name()))
	}
}

func rollbackStoreLocation(cfg *config.Config, alias, path string, existedBefore bool) {
	if cfg != nil {
		if alias == "" {
			_ = cfg.Unset("", "mounts.path")
			_ = cfg.Unset("", "storage.backend")
		} else {
			_ = cfg.Unset("", "mounts."+alias+".path")
			_ = cfg.Unset("", "store."+alias+".storage.backend")
		}
	}

	if !existedBefore {
		_ = os.RemoveAll(path)

		return
	}

	// For a pre-existing directory, remove only store marker files we may have
	// created so a subsequent setup retry does not fail with ErrAlreadyInitialized.
	_ = os.Remove(filepath.Join(path, agebackend.IDFile))
	_ = os.Remove(filepath.Join(path, openpgpbackend.IDFile))
}
