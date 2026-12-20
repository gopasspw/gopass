package gogit

import (
	"context"
	"fmt"
)

type contextKey int

const (
	ctxKeyTransportProvider contextKey = iota
	ctxKeyCloneDepth
)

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
// TransportProvider (e.g. from iOS Keychain or Android Keystore).
//
// Byte-slice secret fields (SSHPrivateKeyPEM and SSHPassphrase) are zeroed
// in-place by gogit immediately after constructing the SSH signer.
type GitCredentials struct {
	// SSHUsername overrides the username extracted from the SSH remote URL when non-empty.
	SSHUsername string
	// SSHPrivateKeyPEM holds a PEM-encoded SSH private key. Zeroed after signer construction.
	SSHPrivateKeyPEM []byte
	// SSHPassphrase holds the optional passphrase decrypting SSHPrivateKeyPEM. Zeroed after signer construction.
	SSHPassphrase []byte

	// HTTPUsername holds the username for HTTP Basic authentication.
	HTTPUsername string
	// HTTPPassword holds the password or Personal Access Token (PAT) for HTTP(S).
	// When HTTPUsername is empty and HTTPPassword is non-empty, TokenAuth is used.
	HTTPPassword string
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
// host-key verification callbacks for non-CLI hosts (desktop GUI and mobile).
type TransportProvider interface {
	// CredentialsForURL returns credentials for the given remote URL from host
	// custody (e.g. OS Keychain/Keystore). Returning (nil, nil) indicates no
	// provider-managed credentials are configured for this URL.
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

// WithTransportProvider attaches a TransportProvider to ctx.
func WithTransportProvider(ctx context.Context, p TransportProvider) context.Context {
	return context.WithValue(ctx, ctxKeyTransportProvider, p)
}

// TransportProviderFromContext returns the TransportProvider stored in ctx, or nil.
func TransportProviderFromContext(ctx context.Context) TransportProvider {
	if ctx == nil {
		return nil
	}

	p, _ := ctx.Value(ctxKeyTransportProvider).(TransportProvider)

	return p
}

// WithCloneDepth configures the shallow clone/fetch depth on ctx (e.g. 1 for
// mobile bandwidth/RAM efficiency). Values <= 0 request full history.
func WithCloneDepth(ctx context.Context, depth int) context.Context {
	if depth < 0 {
		depth = 0
	}

	return context.WithValue(ctx, ctxKeyCloneDepth, depth)
}

// CloneDepthFromContext returns the configured clone depth from ctx, or 0 for
// full history.
func CloneDepthFromContext(ctx context.Context) int {
	if ctx == nil {
		return 0
	}

	d, _ := ctx.Value(ctxKeyCloneDepth).(int)
	if d < 0 {
		return 0
	}

	return d
}
