package pair

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

// MountConfig describes a single password store mount included in a pairing
// payload (Mode A ProvisionBundle or Mode B PairResponse).
type MountConfig struct {
	// Alias is the gopass mount alias ("" for the root store).
	Alias string `json:"alias"`
	// CryptoBackend is the store encryption backend ("age", "gpg", or "openpgp").
	CryptoBackend string `json:"crypto_backend"`
	// RemoteURL is the Git remote URL for syncing this mount (HTTPS or SSH only).
	RemoteURL string `json:"remote_url"`
	// SSHHostFingerprints holds pinned OpenSSH SHA-256 host-key fingerprints ("SHA256:...").
	SSHHostFingerprints []string `json:"ssh_host_fingerprints,omitempty"`
	// RecipientPins maps relative ID file paths (for example ".age-recipients" or
	// ".gpg-id") to their canonical "v2:<64-hex>" recipient hash pins.
	RecipientPins map[string]string `json:"recipient_pins,omitempty"`
	// ReadOnly marks the mount as read-only on the paired device.
	ReadOnly bool `json:"readonly,omitempty"`
	// HTTPSToken is an optional scoped HTTPS Personal Access Token for Git sync.
	// Sensitive: call Zero() once sealed into host secure storage.
	HTTPSToken []byte `json:"https_token,omitempty"`
	// PublicKeys maps filenames under .public-keys/ to their raw public key blobs.
	PublicKeys map[string][]byte `json:"public_keys,omitempty"`
}

// Zero overwrites sensitive token bytes in-place.
func (m *MountConfig) Zero() {
	if m == nil {
		return
	}
	clear(m.HTTPSToken)
	m.HTTPSToken = nil
}

// SafeStr returns a redacted summary safe for debug logs and error messages.
func (m *MountConfig) SafeStr() string {
	if m == nil {
		return "<nil>"
	}
	alias := sanitizeForLog(m.Alias)
	if alias == "" {
		alias = "<root>"
	}

	return fmt.Sprintf("MountConfig{alias:%q, crypto:%q, readonly:%t, hasHTTPSToken:%t, pins:%d, sshFingerprints:%d, publicKeys:%d}",
		alias, sanitizeForLog(m.CryptoBackend), m.ReadOnly, len(m.HTTPSToken) > 0,
		len(m.RecipientPins), len(m.SSHHostFingerprints), len(m.PublicKeys))
}

// String implements fmt.Stringer using SafeStr so secret fields are never
// leaked by accidental formatting.
func (m *MountConfig) String() string {
	return m.SafeStr()
}

// ProvisionBundle is the Mode A (desktop-provisioned ephemeral key) pairing
// payload. It carries freshly generated, dedicated, revocable mobile private
// key material alongside selected mount configurations.
//
// Callers MUST invoke Zero() immediately after sealing the keys into
// hardware-backed storage (Secure Enclave / StrongBox) or discarding the bundle.
type ProvisionBundle struct {
	// Version must equal ProvisionBundleVersion ("gopass-pair-provision-v1").
	Version string `json:"version"`
	// DeviceName is the human-readable label for the paired device.
	DeviceName string `json:"device_name"`
	// CreatedAt is the UTC creation timestamp.
	CreatedAt time.Time `json:"created_at"`
	// ExpiresAt is the UTC expiration timestamp after which the bundle is rejected.
	ExpiresAt time.Time `json:"expires_at"`

	// AgeIdentity holds the ephemeral mobile age identity
	// ("AGE-SECRET-KEY-PQ-1..." post-quantum hybrid or legacy "AGE-SECRET-KEY-1...").
	// Required in Mode A.
	AgeIdentity []byte `json:"age_identity"`
	// OpenPGPPrivateKey holds an optional ephemeral Curve25519 OpenPGP private key.
	OpenPGPPrivateKey []byte `json:"openpgp_private_key,omitempty"`
	// SSHPrivateKey holds an optional dedicated ephemeral Ed25519 SSH deploy key (PEM).
	SSHPrivateKey []byte `json:"ssh_private_key,omitempty"`

	// Mounts lists the selected password store mounts to configure on the device.
	Mounts []MountConfig `json:"mounts"`
}

// Zero overwrites all sensitive key and token byte buffers in-place.
func (b *ProvisionBundle) Zero() {
	if b == nil {
		return
	}
	clear(b.AgeIdentity)
	b.AgeIdentity = nil
	clear(b.OpenPGPPrivateKey)
	b.OpenPGPPrivateKey = nil
	clear(b.SSHPrivateKey)
	b.SSHPrivateKey = nil
	for i := range b.Mounts {
		b.Mounts[i].Zero()
	}
}

// SafeStr returns a redacted summary safe for debug logs and error messages.
func (b *ProvisionBundle) SafeStr() string {
	if b == nil {
		return "<nil>"
	}

	return fmt.Sprintf("ProvisionBundle{version:%q, device:%q, hasAgeKey:%t, hasOpenPGPKey:%t, hasSSHKey:%t, mounts:%d, expires:%s}",
		sanitizeForLog(b.Version), sanitizeForLog(b.DeviceName),
		len(b.AgeIdentity) > 0, len(b.OpenPGPPrivateKey) > 0, len(b.SSHPrivateKey) > 0,
		len(b.Mounts), b.ExpiresAt.UTC().Format(time.RFC3339))
}

// String implements fmt.Stringer using SafeStr so private keys and tokens are
// never leaked by accidental formatting.
func (b *ProvisionBundle) String() string {
	return b.SafeStr()
}

// PairRequest is the Mode B (device-generated keys) pairing request exported
// by the mobile device as a compact gopass-pair-req:// URI or JSON file.
// It carries only public keys and a random session nonce — never private keys.
type PairRequest struct {
	// Version must equal PairRequestVersion ("gopass-pair-req-v1").
	Version string `json:"version"`
	// DeviceName is the human-readable label for the requesting device.
	DeviceName string `json:"device_name"`
	// AgeRecipient is the device's canonical age public key
	// ("age1pq1..." post-quantum hybrid or legacy "age1..." X25519).
	AgeRecipient string `json:"age_recipient"`
	// OpenPGPFingerprint is the optional 40-hex-character OpenPGP key fingerprint.
	OpenPGPFingerprint string `json:"openpgp_fingerprint,omitempty"`
	// OpenPGPPubKeyB64 is the optional standard-base64 encoded OpenPGP public key blob.
	OpenPGPPubKeyB64 string `json:"openpgp_pubkey_b64,omitempty"`
	// SSHPubKey is the optional OpenSSH authorized_keys public key line.
	SSHPubKey string `json:"ssh_pubkey,omitempty"`
	// Nonce is a 16-byte cryptographically random session nonce.
	Nonce []byte `json:"nonce"`
	// CreatedAt is the UTC creation timestamp.
	CreatedAt time.Time `json:"created_at"`
}

// SafeStr returns a safe summary for debug logs and diagnostics.
func (r *PairRequest) SafeStr() string {
	if r == nil {
		return "<nil>"
	}

	return fmt.Sprintf("PairRequest{version:%q, device:%q, hasAgeRecipient:%t, hasOpenPGP:%t, hasSSHPubKey:%t, nonceLen:%d}",
		sanitizeForLog(r.Version), sanitizeForLog(r.DeviceName),
		r.AgeRecipient != "", r.OpenPGPFingerprint != "" || r.OpenPGPPubKeyB64 != "",
		r.SSHPubKey != "", len(r.Nonce))
}

// String implements fmt.Stringer using SafeStr.
func (r *PairRequest) String() string {
	return r.SafeStr()
}

// PairResponse is the Mode B pairing response encrypted strictly to the
// requesting device's age public key (PairRequest.AgeRecipient).
//
// It carries NO private keys — only the echoed session nonce, expiry, and
// selected mount configurations.
type PairResponse struct {
	// Version must equal PairResponseVersion ("gopass-pair-res-v1").
	Version string `json:"version"`
	// Nonce echoes PairRequest.Nonce and is verified in constant time on open.
	Nonce []byte `json:"nonce"`
	// CreatedAt is the UTC creation timestamp.
	CreatedAt time.Time `json:"created_at"`
	// ExpiresAt is the UTC expiration timestamp after which the response is rejected.
	ExpiresAt time.Time `json:"expires_at"`
	// Mounts lists the authorized password store mounts to configure on the device.
	Mounts []MountConfig `json:"mounts"`
}

// Zero overwrites sensitive mount token buffers in-place.
func (r *PairResponse) Zero() {
	if r == nil {
		return
	}
	for i := range r.Mounts {
		r.Mounts[i].Zero()
	}
}

// SafeStr returns a redacted summary safe for debug logs and error messages.
func (r *PairResponse) SafeStr() string {
	if r == nil {
		return "<nil>"
	}

	return fmt.Sprintf("PairResponse{version:%q, nonceLen:%d, mounts:%d, expires:%s}",
		sanitizeForLog(r.Version), len(r.Nonce), len(r.Mounts),
		r.ExpiresAt.UTC().Format(time.RFC3339))
}

// String implements fmt.Stringer using SafeStr so mount tokens are never leaked.
func (r *PairResponse) String() string {
	return r.SafeStr()
}

func sanitizeForLog(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}

		return r
	}, s)
}
