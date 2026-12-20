package age

import (
	"context"

	"filippo.io/age"
)

type contextKey int

const (
	ctxKeyOnlyNative contextKey = iota
	ctxKeyAgentLauncher
	ctxKeyIdentityProvider
	ctxKeyKeyringRecipientsReviewer
)

// KeyringRecipientsReviewer reviews and approves changes to the recipient list
// protecting the local age identity keyring before writing it to disk.
// Returning (false, nil) or a non-nil error cancels the write without modifying
// the existing keyring.
type KeyringRecipientsReviewer func(ctx context.Context, current, previous []string) (bool, error)

// WithKeyringRecipientsReviewer attaches a KeyringRecipientsReviewer to ctx.
// When present, reviewKeyringRecipients delegates approval to fn instead of
// prompting an interactive terminal.
func WithKeyringRecipientsReviewer(ctx context.Context, fn KeyringRecipientsReviewer) context.Context {
	return context.WithValue(ctx, ctxKeyKeyringRecipientsReviewer, fn)
}

// KeyringRecipientsReviewerFromContext returns the KeyringRecipientsReviewer
// stored in ctx, or nil.
func KeyringRecipientsReviewerFromContext(ctx context.Context) KeyringRecipientsReviewer {
	if ctx == nil {
		return nil
	}

	fn, _ := ctx.Value(ctxKeyKeyringRecipientsReviewer).(KeyringRecipientsReviewer)

	return fn
}

// IdentityProvider supplies age identities and their corresponding public
// recipients from an external custody layer (such as iOS Secure Enclave or
// Android StrongBox) so private keys are never stored unencrypted on disk and
// desktop agent, SSH, and plugin paths are bypassed.
type IdentityProvider interface {
	// Identities returns the available age identities for decryption.
	Identities(ctx context.Context) ([]age.Identity, error)
	// Recipients returns the public age recipient strings corresponding to the
	// provider's identities (e.g. "age1..." or "age1pq1..."). Implementations
	// should return public recipients without requiring private-key unwrap
	// when possible.
	Recipients(ctx context.Context) ([]string, error)
	// Lock releases and zeroes any cached unwrapped identity material held by
	// the provider.
	Lock() error
}

// WithIdentityProvider attaches an IdentityProvider to ctx. When present, the
// age backend uses it for decryption and identity discovery instead of reading
// local identity files, starting or contacting age-agent, scanning ~/.ssh, or
// executing external age-plugin-* binaries.
func WithIdentityProvider(ctx context.Context, p IdentityProvider) context.Context {
	return context.WithValue(ctx, ctxKeyIdentityProvider, p)
}

// IdentityProviderFromContext returns the IdentityProvider stored in ctx, or nil.
func IdentityProviderFromContext(ctx context.Context) IdentityProvider {
	if ctx == nil {
		return nil
	}

	p, _ := ctx.Value(ctxKeyIdentityProvider).(IdentityProvider)

	return p
}

// WithOnlyNative will return a context with the flag for only native set.
func WithOnlyNative(ctx context.Context, at bool) context.Context {
	return context.WithValue(ctx, ctxKeyOnlyNative, at)
}

// IsOnlyNative will return the value of the only native flag or the default
// (false).
func IsOnlyNative(ctx context.Context) bool {
	bv, ok := ctx.Value(ctxKeyOnlyNative).(bool)
	if !ok {
		return false
	}

	return bv
}

// WithAgentLauncher registers a launcher that starts the age agent process.
// Only callers that own the `age agent start` subcommand (the standalone
// gopass CLI) should register one; library embedders leave it unset so
// tryStartAgent skips autostart instead of fork-bombing. Mirrors the
// leaf.WithFsckFunc callback-in-context pattern.
func WithAgentLauncher(ctx context.Context, l func(context.Context) error) context.Context {
	return context.WithValue(ctx, ctxKeyAgentLauncher, l)
}

// GetAgentLauncher returns the registered agent launcher, or nil if none was
// set.
func GetAgentLauncher(ctx context.Context) func(context.Context) error {
	l, _ := ctx.Value(ctxKeyAgentLauncher).(func(context.Context) error)

	return l
}
