package openpgp

import (
	"context"

	goopenpgp "github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

type contextKey int

const (
	ctxKeyProvider contextKey = iota
	ctxKeyExternalDecrypter
	ctxKeyPassphrasePrompter
)

// OpenPGPKeyProvider supplies OpenPGP private key entities from an external
// custody layer (such as iOS Secure Enclave or Android StrongBox) so private
// keys are never stored unencrypted on disk.
type OpenPGPKeyProvider interface {
	// Entities returns the available OpenPGP private key entities for identity
	// discovery and decryption.
	Entities(ctx context.Context) (goopenpgp.EntityList, error)
	// StoreEntity persists a newly generated or imported private key entity
	// into the custody layer. Read-only providers may return backend.ErrNotSupported.
	StoreEntity(ctx context.Context, entity *goopenpgp.Entity) error
	// Lock releases and zeroes any cached private key material held by the
	// provider.
	Lock() error
}

// SessionKeyRequest describes a Public-Key Encrypted Session Key (PKESK) packet
// to be decrypted by an external hardware token or smartcard.
type SessionKeyRequest struct {
	Version        int
	KeyID          uint64
	KeyFingerprint []byte
	Algorithm      packet.PublicKeyAlgorithm
	// RawPacket is the serialized RFC 4880/9580 PKESK packet so external
	// decrypters can parse algorithm-specific fields (RSA ciphertext, ECDH
	// ephemeral point + wrapped key, X25519 ephemeral key, etc.) without
	// depending on unexported go-crypto fields.
	RawPacket []byte
}

// SessionKeyResult holds the symmetric cipher and decrypted session key
// returned by an ExternalDecrypter. Callers must zero Key after use.
type SessionKeyResult struct {
	CipherFunc packet.CipherFunction
	Key        []byte
}

// ExternalDecrypter offloads OpenPGP PKESK session-key decryption to an
// external hardware token (such as an NFC or USB-C OpenPGP smartcard).
type ExternalDecrypter interface {
	DecryptSessionKey(ctx context.Context, req SessionKeyRequest) (*SessionKeyResult, error)
}

// PassphrasePrompter requests the passphrase protecting an encrypted secret key
// in the local desktop fallback keyring (secring.gpg). Callers must zero the
// returned slice after use.
type PassphrasePrompter func(ctx context.Context, keyDesc string) ([]byte, error)

// WithKeyProvider attaches an OpenPGPKeyProvider to ctx. When present it takes
// precedence over any provider set in Config and suppresses local secring.gpg
// reads.
func WithKeyProvider(ctx context.Context, p OpenPGPKeyProvider) context.Context {
	return context.WithValue(ctx, ctxKeyProvider, p)
}

// KeyProviderFromContext returns the OpenPGPKeyProvider stored in ctx, or nil.
func KeyProviderFromContext(ctx context.Context) OpenPGPKeyProvider {
	if ctx == nil {
		return nil
	}

	p, _ := ctx.Value(ctxKeyProvider).(OpenPGPKeyProvider)

	return p
}

// WithExternalDecrypter attaches an ExternalDecrypter to ctx for hardware token
// or smartcard session-key decryption.
func WithExternalDecrypter(ctx context.Context, d ExternalDecrypter) context.Context {
	return context.WithValue(ctx, ctxKeyExternalDecrypter, d)
}

// ExternalDecrypterFromContext returns the ExternalDecrypter stored in ctx, or nil.
func ExternalDecrypterFromContext(ctx context.Context) ExternalDecrypter {
	if ctx == nil {
		return nil
	}

	d, _ := ctx.Value(ctxKeyExternalDecrypter).(ExternalDecrypter)

	return d
}

// WithPassphrasePrompter attaches a PassphrasePrompter to ctx for unlocking
// encrypted secret keys in the desktop fallback secring.gpg.
func WithPassphrasePrompter(ctx context.Context, fn PassphrasePrompter) context.Context {
	return context.WithValue(ctx, ctxKeyPassphrasePrompter, fn)
}

// PassphrasePrompterFromContext returns the PassphrasePrompter stored in ctx, or nil.
func PassphrasePrompterFromContext(ctx context.Context) PassphrasePrompter {
	if ctx == nil {
		return nil
	}

	fn, _ := ctx.Value(ctxKeyPassphrasePrompter).(PassphrasePrompter)

	return fn
}
