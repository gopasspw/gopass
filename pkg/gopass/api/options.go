package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"

	"filippo.io/age"
	goopenpgp "github.com/ProtonMail/go-crypto/openpgp"
	agebackend "github.com/gopasspw/gopass/internal/backend/crypto/age"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	openpgpbackend "github.com/gopasspw/gopass/internal/backend/crypto/gpg/openpgp"
	"github.com/gopasspw/gopass/internal/backend/storage/gogit"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/internal/store/root"
	"github.com/gopasspw/gopass/pkg/ctxutil"
)

// ErrCallbackNotConfigured is returned when a security-sensitive or credential
// host callback is invoked on an instance initialized with HostCallbacks where
// the corresponding callback field was left nil.
var ErrCallbackNotConfigured = errors.New("host callback not configured")

// HostKeyDecision specifies how gogit should handle an SSH server host key
// presented to TransportProvider.VerifySSHHostKey.
type HostKeyDecision int

const (
	// HostKeyReject rejects the SSH host key and aborts the connection.
	HostKeyReject HostKeyDecision = iota
	// HostKeyAcceptOnce accepts the SSH host key for the current connection
	// only without persisting it to ssh_known_hosts.
	HostKeyAcceptOnce
	// HostKeyAcceptAndPin accepts the SSH host key and atomically persists it
	// to <configDir>/ssh_known_hosts.
	HostKeyAcceptAndPin
)

// GitCredentials holds per-remote authentication material supplied by a
// TransportProvider (for example from an OS Keychain or mobile Keystore).
//
// Byte-slice secret fields (SSHPrivateKeyPEM and SSHPassphrase) are zeroed
// immediately after constructing the SSH signer.
type GitCredentials struct {
	// SSHUsername overrides the username extracted from the SSH remote URL when non-empty.
	SSHUsername string `json:"ssh_username,omitempty"`
	// SSHPrivateKeyPEM holds a PEM-encoded SSH private key. Zeroed after signer construction.
	SSHPrivateKeyPEM []byte `json:"ssh_private_key_pem,omitempty"`
	// SSHPassphrase holds the optional passphrase decrypting SSHPrivateKeyPEM. Zeroed after signer construction.
	SSHPassphrase []byte `json:"ssh_passphrase,omitempty"`

	// HTTPUsername holds the username for HTTP Basic authentication.
	HTTPUsername string `json:"http_username,omitempty"`
	// HTTPPassword holds the password or Personal Access Token (PAT) for HTTP(S).
	// When HTTPUsername is empty and HTTPPassword is non-empty, TokenAuth is used.
	HTTPPassword string `json:"http_password,omitempty"`
}

// Zero overwrites mutable secret byte buffers in-place.
func (c *GitCredentials) Zero() {
	if c == nil {
		return
	}
	clear(c.SSHPrivateKeyPEM)
	clear(c.SSHPassphrase)
}

// SafeStr returns a redacted summary safe for debug logs and diagnostics.
func (c *GitCredentials) SafeStr() string {
	if c == nil {
		return "<nil>"
	}

	return fmt.Sprintf("GitCredentials{hasSSHKey:%t, hasSSHPassphrase:%t, hasHTTPUser:%t, hasHTTPPass:%t}",
		len(c.SSHPrivateKeyPEM) > 0, len(c.SSHPassphrase) > 0, c.HTTPUsername != "", c.HTTPPassword != "")
}

// TransportProvider supplies pluggable Git transport credentials and SSH
// host-key TOFU verification callbacks for non-CLI hosts (desktop GUI and mobile).
type TransportProvider interface {
	// CredentialsForURL returns credentials for the given remote URL from host
	// custody. Returning (nil, nil) indicates no provider-managed credentials
	// are configured for this URL.
	CredentialsForURL(ctx context.Context, rawURL string) (*GitCredentials, error)

	// VerifySSHHostKey is invoked when an SSH server presents a host key that
	// is unknown (knownMismatch == false) or conflicts with an already-pinned
	// entry (knownMismatch == true).
	//
	// Returning an error or HostKeyReject aborts the connection. When
	// knownMismatch is true, gogit always fails closed regardless of the
	// returned decision.
	VerifySSHHostKey(ctx context.Context, hostname, keyType, fingerprintSHA256 string, knownMismatch bool) (HostKeyDecision, error)
}

// AgeIdentityProvider supplies age identities and their corresponding public
// recipients from an external custody layer (such as iOS Secure Enclave or
// Android StrongBox) so private keys are never stored unencrypted on disk and
// desktop agent, SSH, and plugin paths are bypassed.
type AgeIdentityProvider interface {
	// Identities returns the available age identities for decryption.
	Identities(ctx context.Context) ([]age.Identity, error)
	// Recipients returns the public age recipient strings corresponding to the
	// provider's identities (e.g. "age1..." or "age1pq1...").
	Recipients(ctx context.Context) ([]string, error)
	// Lock releases and zeroes any cached unwrapped identity material held by
	// the provider.
	Lock() error
}

// OpenPGPKeyProvider supplies OpenPGP private key entities from an external
// custody layer (such as iOS Secure Enclave or Android StrongBox) so private
// keys are never stored unencrypted on disk.
type OpenPGPKeyProvider interface {
	// Entities returns the available OpenPGP private key entities for identity
	// discovery and decryption.
	Entities(ctx context.Context) (goopenpgp.EntityList, error)
	// StoreEntity persists a newly generated or imported private key entity
	// into the custody layer.
	StoreEntity(ctx context.Context, entity *goopenpgp.Entity) error
	// Lock releases and zeroes any cached private key material held by the
	// provider.
	Lock() error
}

// RecipientPinStatus describes the pinned versus current state of a single
// recipients ID file (root or subdirectory) in a store mount.
type RecipientPinStatus struct {
	Store      string   `json:"store"`
	Crypto     string   `json:"crypto"`
	IDFile     string   `json:"id_file"`
	PinKey     string   `json:"pin_key"`
	OldHash    string   `json:"old_hash"`
	NewHash    string   `json:"new_hash"`
	OldIDs     []string `json:"old_ids,omitempty"`
	NewIDs     []string `json:"new_ids,omitempty"`
	HasChanges bool     `json:"has_changes"`
}

// HostCallbacks configures host-supplied security, credential, and custody
// callbacks for non-CLI consumers such as gopass-gui and gopass-mobile.
//
// Every nil callback fails closed when invoked — it never falls back to TTY
// prompts, pinentry, or silent auto-approval.
type HostCallbacks struct {
	// PromptPassphrase requests a passphrase to unlock a local encrypted
	// keyring (e.g. age identity file or desktop fallback OpenPGP secring.gpg).
	PromptPassphrase func(ctx context.Context, reason string, confirm bool) ([]byte, error)

	// ConfirmKeyImport asks the host to approve importing an untrusted public
	// key from a repository's .public-keys/ directory into the local keyring.
	ConfirmKeyImport func(ctx context.Context, keyID string, names []string) bool

	// ReviewRecipientPins asks the host to review and approve changed or newly
	// appearing unpinned recipient ID files when recipients.check is enabled.
	// Returning (true, nil) authorizes TOCTOU-checked acknowledgement of the
	// reviewed snapshot.
	ReviewRecipientPins func(ctx context.Context, statuses []RecipientPinStatus) (bool, error)

	// ReviewKeyringRecipients asks the host to review and approve changes to
	// the recipient list protecting the local age identity keyring before
	// writing it to disk.
	ReviewKeyringRecipients func(ctx context.Context, current, previous []string) (bool, error)

	// TransportProvider supplies Git transport credentials and SSH host-key
	// TOFU verification callbacks to gogit.
	TransportProvider TransportProvider

	// AgeIdentityProvider supplies age identities and recipients from an
	// external custody layer, bypassing local identity files, age-agent,
	// ~/.ssh, and external age-plugin-* helpers.
	AgeIdentityProvider AgeIdentityProvider

	// OpenPGPKeyProvider supplies OpenPGP private key entities from an external
	// custody layer, suppressing local secring.gpg reads.
	OpenPGPKeyProvider OpenPGPKeyProvider
}

type apiOptions struct {
	callbacks           *HostCallbacks
	requireKeyProviders bool
	cloneDepth          int
}

// Option configures NewWithOptions.
type Option func(*apiOptions)

// WithHostCallbacks attaches host-supplied security, credential, and custody
// callbacks to the Gopass instance. Every nil callback field fails closed.
func WithHostCallbacks(cb HostCallbacks) Option {
	return func(o *apiOptions) {
		copied := cb
		o.callbacks = &copied
	}
}

// WithRequireKeyProviders enforces that external AgeIdentityProvider and
// OpenPGPKeyProvider custody seams fail closed whenever nil, even if
// PromptPassphrase is provided. Mobile hosts should enable this so local
// desktop identity files, age-agent, ~/.ssh, and secring.gpg are never used.
func WithRequireKeyProviders(require bool) Option {
	return func(o *apiOptions) {
		o.requireKeyProviders = require
	}
}

// WithCloneDepth configures the shallow clone/fetch depth used by gogit
// operations (e.g. 1 for mobile bandwidth/RAM efficiency). Values <= 0 request
// full history.
func WithCloneDepth(depth int) Option {
	return func(o *apiOptions) {
		if depth < 0 {
			depth = 0
		}
		o.cloneDepth = depth
	}
}

// NewWithOptions initializes an existing password store with optional host
// callbacks and runtime options and returns a new Gopass instance.
//
// Calling NewWithOptions(ctx) with no options preserves the exact behavior of
// New(ctx).
func NewWithOptions(ctx context.Context, opts ...Option) (*Gopass, error) {
	var ao apiOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&ao)
		}
	}

	cfg := config.New()
	st := root.New(cfg)

	g := &Gopass{
		rs:                  st,
		callbacks:           ao.callbacks,
		requireKeyProviders: ao.requireKeyProviders,
		cloneDepth:          ao.cloneDepth,
	}

	// Non-interactive API callers fail closed on unapproved public-key imports
	// unless core.autoimport is explicitly enabled in user configuration or
	// HostCallbacks.ConfirmKeyImport approves the import.
	if g.callbacks != nil && g.callbacks.ConfirmKeyImport != nil {
		cb := g.callbacks.ConfirmKeyImport
		st.SetImportFunc(func(callCtx context.Context, keyID string, names []string) bool {
			return cb(callCtx, keyID, slices.Clone(names))
		})
	} else {
		st.SetImportFunc(func(_ context.Context, _ string, _ []string) bool {
			return false
		})
	}

	initCtx := g.decorateContext(ctx)

	initialized, err := st.IsInitialized(initCtx)
	if err != nil {
		return nil, fmt.Errorf("failed to check initialization: %w", err)
	}

	if !initialized {
		return nil, ErrNotInitialized
	}

	return g, nil
}

// decorateContext attaches the store config, configured HostCallbacks seams,
// and transport options to ctx.
func (g *Gopass) decorateContext(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if g.rs != nil {
		ctx = g.rs.WithStoreConfig(ctx)
	}
	if !gpg.HasAlwaysTrust(ctx) {
		ctx = gpg.WithAlwaysTrust(ctx, config.UserBool(ctx, "gpg.always-trust"))
	}
	if g.cloneDepth > 0 {
		ctx = gogit.WithCloneDepth(ctx, g.cloneDepth)
	}
	if g.callbacks == nil {
		return ctx
	}

	return applyHostCallbacks(ctx, g.callbacks, g.requireKeyProviders)
}

func applyHostCallbacks(ctx context.Context, cb *HostCallbacks, requireKeyProviders bool) context.Context {
	// 1. PromptPassphrase -> age (ctxutil.PasswordCallback) + openpgp (PassphrasePrompter).
	if cb.PromptPassphrase != nil {
		promptFn := cb.PromptPassphrase
		// age.New captures ctxutil.PasswordCallback for subsequent calls, so
		// avoid tying the stored adapter to a potentially short-lived init ctx.
		baseCtx := context.WithoutCancel(ctx)
		ctx = ctxutil.WithPasswordCallback(ctx, func(reason string, confirm bool) ([]byte, error) {
			return promptFn(baseCtx, reason, confirm)
		})
		ctx = openpgpbackend.WithPassphrasePrompter(ctx, func(callCtx context.Context, keyDesc string) ([]byte, error) {
			return promptFn(callCtx, keyDesc, false)
		})
	} else {
		ctx = ctxutil.WithPasswordCallback(ctx, func(string, bool) ([]byte, error) {
			return nil, fmt.Errorf("passphrase prompt: %w", ErrCallbackNotConfigured)
		})
		ctx = openpgpbackend.WithPassphrasePrompter(ctx, func(context.Context, string) ([]byte, error) {
			return nil, fmt.Errorf("passphrase prompt: %w", ErrCallbackNotConfigured)
		})
	}

	// 2. ReviewRecipientPins -> leaf.RecipientPinReviewFunc.
	if cb.ReviewRecipientPins != nil {
		reviewFn := cb.ReviewRecipientPins
		ctx = leaf.WithRecipientPinReviewFunc(ctx, func(callCtx context.Context, statuses []leaf.RecipientPinStatus) (bool, error) {
			return reviewFn(callCtx, convertPinStatuses(statuses))
		})
	} else {
		ctx = leaf.WithRecipientPinReviewFunc(ctx, func(context.Context, []leaf.RecipientPinStatus) (bool, error) {
			return false, fmt.Errorf("recipient pin review: %w", ErrCallbackNotConfigured)
		})
	}

	// 3. ReviewKeyringRecipients -> age.KeyringRecipientsReviewer.
	if cb.ReviewKeyringRecipients != nil {
		reviewFn := cb.ReviewKeyringRecipients
		ctx = agebackend.WithKeyringRecipientsReviewer(ctx, func(callCtx context.Context, current, previous []string) (bool, error) {
			return reviewFn(callCtx, slices.Clone(current), slices.Clone(previous))
		})
	} else {
		ctx = agebackend.WithKeyringRecipientsReviewer(ctx, func(context.Context, []string, []string) (bool, error) {
			return false, fmt.Errorf("keyring recipients review: %w", ErrCallbackNotConfigured)
		})
	}

	// 4. TransportProvider -> gogit.TransportProvider.
	if cb.TransportProvider != nil {
		ctx = gogit.WithTransportProvider(ctx, gogitTransportAdapter{p: cb.TransportProvider})
	} else {
		ctx = gogit.WithTransportProvider(ctx, failClosedTransportProvider{})
	}

	// 5. AgeIdentityProvider -> age.IdentityProvider.
	if cb.AgeIdentityProvider != nil {
		ctx = agebackend.WithIdentityProvider(ctx, cb.AgeIdentityProvider)
	} else if requireKeyProviders || cb.PromptPassphrase == nil {
		ctx = agebackend.WithIdentityProvider(ctx, failClosedAgeIdentityProvider{})
	}

	// 6. OpenPGPKeyProvider -> openpgp.OpenPGPKeyProvider.
	if cb.OpenPGPKeyProvider != nil {
		ctx = openpgpbackend.WithKeyProvider(ctx, cb.OpenPGPKeyProvider)
	} else if requireKeyProviders || cb.PromptPassphrase == nil {
		ctx = openpgpbackend.WithKeyProvider(ctx, failClosedOpenPGPKeyProvider{})
	}

	return ctx
}

func convertPinStatuses(in []leaf.RecipientPinStatus) []RecipientPinStatus {
	out := make([]RecipientPinStatus, 0, len(in))
	for _, st := range in {
		out = append(out, RecipientPinStatus{
			Store:      st.Store,
			Crypto:     st.Crypto,
			IDFile:     st.IDFile,
			PinKey:     st.PinKey,
			OldHash:    st.OldHash,
			NewHash:    st.NewHash,
			OldIDs:     slices.Clone(st.OldIDs),
			NewIDs:     slices.Clone(st.NewIDs),
			HasChanges: st.HasChanges,
		})
	}

	return out
}

type gogitTransportAdapter struct {
	p TransportProvider
}

func (a gogitTransportAdapter) CredentialsForURL(ctx context.Context, rawURL string) (*gogit.GitCredentials, error) {
	creds, err := a.p.CredentialsForURL(ctx, rawURL)
	if creds != nil {
		defer creds.Zero()
	}
	if err != nil {
		return nil, err
	}
	if creds == nil {
		return nil, nil //nolint:nilnil // nil credentials with nil error signals no provider-managed creds
	}

	return &gogit.GitCredentials{
		SSHUsername:      creds.SSHUsername,
		SSHPrivateKeyPEM: bytes.Clone(creds.SSHPrivateKeyPEM),
		SSHPassphrase:    bytes.Clone(creds.SSHPassphrase),
		HTTPUsername:     creds.HTTPUsername,
		HTTPPassword:     creds.HTTPPassword,
	}, nil
}

func (a gogitTransportAdapter) VerifySSHHostKey(ctx context.Context, hostname, keyType, fingerprintSHA256 string, knownMismatch bool) (gogit.HostKeyDecision, error) {
	dec, err := a.p.VerifySSHHostKey(ctx, hostname, keyType, fingerprintSHA256, knownMismatch)
	if err != nil {
		return gogit.HostKeyReject, err
	}

	switch dec {
	case HostKeyAcceptOnce:
		return gogit.HostKeyAcceptOnce, nil
	case HostKeyAcceptAndPin:
		return gogit.HostKeyAcceptAndPin, nil
	case HostKeyReject:
		return gogit.HostKeyReject, nil
	default:
		return gogit.HostKeyReject, nil
	}
}

type failClosedTransportProvider struct{}

func (failClosedTransportProvider) CredentialsForURL(_ context.Context, _ string) (*gogit.GitCredentials, error) {
	return nil, fmt.Errorf("transport credentials: %w", ErrCallbackNotConfigured)
}

func (failClosedTransportProvider) VerifySSHHostKey(_ context.Context, _, _, _ string, _ bool) (gogit.HostKeyDecision, error) {
	return gogit.HostKeyReject, fmt.Errorf("ssh host key verification: %w", ErrCallbackNotConfigured)
}

type failClosedAgeIdentityProvider struct{}

func (failClosedAgeIdentityProvider) Identities(_ context.Context) ([]age.Identity, error) {
	return nil, fmt.Errorf("age identity provider: %w", ErrCallbackNotConfigured)
}

func (failClosedAgeIdentityProvider) Recipients(_ context.Context) ([]string, error) {
	return nil, fmt.Errorf("age identity provider: %w", ErrCallbackNotConfigured)
}

func (failClosedAgeIdentityProvider) Lock() error {
	return nil
}

type failClosedOpenPGPKeyProvider struct{}

func (failClosedOpenPGPKeyProvider) Entities(_ context.Context) (goopenpgp.EntityList, error) {
	return nil, fmt.Errorf("openpgp key provider: %w", ErrCallbackNotConfigured)
}

func (failClosedOpenPGPKeyProvider) StoreEntity(_ context.Context, _ *goopenpgp.Entity) error {
	return fmt.Errorf("openpgp key provider: %w", ErrCallbackNotConfigured)
}

func (failClosedOpenPGPKeyProvider) Lock() error {
	return nil
}
