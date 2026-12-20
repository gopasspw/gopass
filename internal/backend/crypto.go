package backend

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg/gpgconf"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

// ErrNoCryptoBackend is returned when no crypto backend can be detected for a store.
var ErrNoCryptoBackend = fmt.Errorf("no crypto backend detected")

// ErrAmbiguousRecipient is returned when a single recipient identifier matches
// more than one usable key.
var ErrAmbiguousRecipient = fmt.Errorf("ambiguous recipient")

// CryptoBackend is a cryptographic backend.
type CryptoBackend int

const (
	// Plain is a no-op crypto backend.
	Plain CryptoBackend = iota
	// GPGCLI is a gpg-cli based crypto backend.
	GPGCLI
	// Age - age-encryption.org.
	Age
	// OpenPGP is a pure-Go OpenPGP crypto backend using ProtonMail/go-crypto.
	OpenPGP
)

func (c CryptoBackend) String() string {
	if be, err := CryptoRegistry.BackendName(c); err == nil {
		return be
	}

	return ""
}

// envGPGBackend returns the raw value of the GOPASS_GPG_BACKEND environment
// variable. It is a thin wrapper so TestEnvVarsInDocs sees the
// os.Getenv("GOPASS_GPG_BACKEND") call.
func envGPGBackend() string {
	return os.Getenv("GOPASS_GPG_BACKEND")
}

// GPGBackendFromEnv returns the OpenPGP crypto backend named by the
// GOPASS_GPG_BACKEND environment variable, if any. It accepts "openpgp" for
// the pure-Go backend and "gpgcli"/"gpg"/"cli" for the gpg CLI backend.
func GPGBackendFromEnv() (CryptoBackend, bool) {
	switch strings.ToLower(strings.TrimSpace(envGPGBackend())) {
	case "openpgp":
		return OpenPGP, true
	case "gpgcli", "gpg", "cli":
		return GPGCLI, true
	default:
		return Plain, false
	}
}

func isGPGFamily(be CryptoBackend) bool {
	return be == GPGCLI || be == OpenPGP
}

// HasGPGBinary reports whether a gpg binary is available via GOPASS_GPG_BINARY,
// PATH, or gpgconf.
func HasGPGBinary(ctx context.Context) bool {
	return hasGPGBinary(ctx)
}

func hasGPGBinary(ctx context.Context) bool {
	if os.Getenv("GOPASS_GPG_BINARY") != "" {
		return true
	}
	if _, err := exec.LookPath("gpg"); err == nil {
		return true
	}
	_, err := gpgconf.Binary(ctx, "")

	return err == nil
}

// ResolveCryptoBackend downgrades a requested GPGCLI backend to the pure-Go
// OpenPGP backend when no gpg binary is available. Any other requested backend
// is returned unchanged.
//
// It is intentionally quiet because it is called per mount during detection;
// user-facing fallback warnings are emitted by ResolveGPGBackend on init paths.
func ResolveCryptoBackend(ctx context.Context, requested CryptoBackend) CryptoBackend {
	if requested != GPGCLI {
		return requested
	}

	if !hasGPGBinary(ctx) {
		if _, err := CryptoRegistry.Get(OpenPGP); err == nil {
			debug.Log("gpg binary not found; falling back to pure-Go openpgp backend")

			return OpenPGP
		}
	}

	return requested
}

// ResolveGPGBackend applies the full backend precedence for OpenPGP operations:
// an explicit backend in the context (e.g. the --crypto flag) wins over
// GOPASS_GPG_BACKEND, which wins over the user-only crypto.backend config,
// which wins over def. GPGCLI is downgraded to OpenPGP when no gpg binary is
// available, emitting a one-line warning.
func ResolveGPGBackend(ctx context.Context, def CryptoBackend) CryptoBackend {
	requested := def
	if HasCryptoBackend(ctx) {
		requested = GetCryptoBackend(ctx)
	} else if envBE, ok := GPGBackendFromEnv(); ok {
		requested = envBE
	} else if name := strings.TrimSpace(config.UserMountString(ctx, "crypto.backend")); name != "" {
		if key, err := CryptoRegistry.Backend(name); err == nil && isGPGFamily(key) {
			requested = key
		}
	}

	resolved := ResolveCryptoBackend(ctx, requested)
	if resolved != requested {
		out.Warningf(ctx, "gpg binary not found in PATH, falling back to the pure-Go openpgp backend")
	}

	return resolved
}

// Keyring is a public/private key manager.
type Keyring interface {
	ListRecipients(ctx context.Context) ([]string, error)
	ListIdentities(ctx context.Context) ([]string, error)

	FindRecipients(ctx context.Context, needles ...string) ([]string, error)
	FindIdentities(ctx context.Context, needles ...string) ([]string, error)

	Fingerprint(ctx context.Context, id string) string
	FormatKey(ctx context.Context, id, tpl string) string
	FormatKeys(ctx context.Context, ids []string) map[string]string
	ReadNamesFromKey(ctx context.Context, buf []byte) ([]string, error)
	GetFingerprint(ctx context.Context, key []byte) (string, error)

	GenerateIdentity(ctx context.Context, name, email, passphrase string) (string, error)
}

// Crypto is a crypto backend.
type Crypto interface {
	Keyring

	Encrypt(ctx context.Context, plaintext []byte, recipients []string) ([]byte, error)
	Decrypt(ctx context.Context, ciphertext []byte) ([]byte, error)
	RecipientIDs(ctx context.Context, ciphertext []byte) ([]string, error)

	Name() string
	Version(context.Context) semver.Version
	Initialized(ctx context.Context) error
	Ext() string    // filename extension.
	IDFile() string // recipient IDs.
	Concurrency() int
	// NeedsPublicKeyImport reports whether this backend manages public keys in a
	// separate keyring that must be populated via import. GPG-style backends
	// return true; backends such as age, where the public key IS the recipient
	// identifier, return false.
	NeedsPublicKeyImport() bool
}

// NamesKeySet reports whether id names a set of keys in the crypto backend c
// and not one key, like github:user of the age backend. Which keys the set
// holds changes over time, so such an ID is stored as it is.
func NamesKeySet(c Crypto, id string) bool {
	ks, ok := c.(interface{ NamesKeySet(id string) bool })

	return ok && ks.NamesKeySet(id)
}

// NewCrypto instantiates a new crypto backend.
func NewCrypto(ctx context.Context, id CryptoBackend) (Crypto, error) {
	if be, err := CryptoRegistry.Get(id); err == nil {
		return be.New(ctx)
	}

	return nil, fmt.Errorf("unknown backend %d: %w", id, ErrNotFound)
}

// DetectCrypto tries to detect the crypto backend used.
// If a backend is explicitly requested via the context and cannot be found,
// an error is returned. Otherwise GOPASS_GPG_BACKEND and user-only
// crypto.backend are checked (only if the selected backend handles the store,
// so an age store is never mis-opened as GPG), followed by prioritized
// auto-detection. If no backend is requested and none can be detected from the
// storage (i.e. the store is uninitialized), ErrNoCryptoBackend is returned.
func DetectCrypto(ctx context.Context, storage Storage) (Crypto, error) {
	if HasCryptoBackend(ctx) {
		requested := ResolveCryptoBackend(ctx, GetCryptoBackend(ctx))
		be, err := CryptoRegistry.Get(requested)
		if err == nil {
			return be.New(ctx)
		}

		// An explicit backend was requested but is not registered.
		return nil, fmt.Errorf("no crypto backend found for %s: %w", storage, ErrNotFound)
	}

	if envBE, ok := GPGBackendFromEnv(); ok {
		if c, ok := detectCryptoByBackend(ctx, envBE, storage); ok {
			debug.Log("Using %s for %s (from GOPASS_GPG_BACKEND)", c, storage)

			return c, nil
		}
	}

	// User-only crypto.backend config (never read from per-store config: TB-1).
	if name := strings.TrimSpace(config.UserMountString(ctx, "crypto.backend")); name != "" {
		if key, err := CryptoRegistry.Backend(name); err == nil {
			if c, ok := detectCryptoByBackend(ctx, key, storage); ok {
				debug.Log("Using %s for %s (from crypto.backend)", c, storage)

				return c, nil
			}
		}
	}

	for _, be := range CryptoRegistry.Prioritized() {
		debug.Log("Trying %s for %s", be, storage)
		if err := be.Handles(ctx, storage); err != nil {
			debug.Log("failed to use crypto %s for %s", be, storage)

			continue
		}
		debug.Log("Using %s for %s", be, storage)

		return be.New(ctx)
	}

	// No backend could be auto-detected. The store is likely uninitialized.
	debug.Log("No valid crypto provider found for %s", storage)

	return nil, ErrNoCryptoBackend
}

func detectCryptoByBackend(ctx context.Context, key CryptoBackend, storage Storage) (Crypto, bool) {
	resolved := ResolveCryptoBackend(ctx, key)
	be, err := CryptoRegistry.Get(resolved)
	if err != nil {
		return nil, false
	}
	if err := be.Handles(ctx, storage); err != nil {
		debug.Log("configured crypto backend %q does not handle %s: %s", resolved, storage, err)

		return nil, false
	}
	c, err := be.New(ctx)
	if err != nil {
		debug.Log("failed to instantiate crypto backend %q for %s: %s", resolved, storage, err)

		return nil, false
	}

	return c, true
}
