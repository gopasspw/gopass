// Package openpgp implements a pure-Go OpenPGP crypto backend backed by
// github.com/ProtonMail/go-crypto/openpgp.
//
// It provides format and recipients-pin parity with internal/backend/crypto/gpg/cli
// (Name() == "gpg", Ext() == "gpg", IDFile() == ".gpg-id", NeedsPublicKeyImport() == true)
// without requiring a gpg binary or CGo.
package openpgp

import (
	"context"
	"crypto/ecdsa"
	"crypto/rsa"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/ecdh"
	"github.com/ProtonMail/go-crypto/openpgp/ed25519"
	"github.com/ProtonMail/go-crypto/openpgp/ed448"
	"github.com/ProtonMail/go-crypto/openpgp/eddsa"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/ProtonMail/go-crypto/openpgp/x25519"
	"github.com/ProtonMail/go-crypto/openpgp/x448"
	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/debug"
)

const (
	// Ext is the file extension used by this backend (identical to gpg/cli).
	Ext = "gpg"
	// IDFile is the name of the recipients file used by this backend (identical to gpg/cli).
	IDFile = ".gpg-id"
	// Name is the backend name used in recipients.check v2: pins (identical to gpg/cli).
	Name = "gpg"

	// DefaultPubringFile is the filename of the local public keyring.
	DefaultPubringFile = "pubring.gpg"
	// DefaultSecringFile is the filename of the desktop fallback secret keyring.
	DefaultSecringFile = "secring.gpg"

	// MaxKeySize is the maximum accepted byte length for a single untrusted
	// public key blob (e.g. from .public-keys/).
	MaxKeySize = 512 << 10
	// MaxKeyringSize is the maximum accepted byte length for a local keyring file.
	MaxKeyringSize = 16 << 20
	// MaxKeyPackets is the maximum number of OpenPGP packets allowed in a
	// single untrusted public key blob.
	MaxKeyPackets = 256
	// MaxKeyringPackets is the maximum number of OpenPGP packets allowed when
	// loading a local keyring file.
	MaxKeyringPackets = 16384
	// MaxIdentitiesPerKey bounds the number of user IDs accepted on a single key.
	MaxIdentitiesPerKey = 64
	// MaxSubkeysPerKey bounds the number of subkeys accepted on a single key.
	MaxSubkeysPerKey = 64

	// MinRSABitsEncrypt is the minimum RSA modulus size permitted when
	// encrypting to a recipient key. Legacy keys remain decryptable.
	MinRSABitsEncrypt = 2048
	// MinElGamalBitsEncrypt is the minimum ElGamal key size permitted when
	// encrypting to a recipient key.
	MinElGamalBitsEncrypt = 2048

	// MaxCiphertextSize is the maximum accepted byte length for an untrusted
	// OpenPGP ciphertext input to Decrypt or RecipientIDs.
	MaxCiphertextSize = 512 << 20
	// MaxOutput is the maximum plaintext or decompressed message byte length
	// accepted by Decrypt (matching gpg/cli.MaxOutput).
	MaxOutput = 512 << 20
	// MaxMessageHeaderPackets bounds the number of outer header packets
	// (PKESK, SKESK, Marker, Padding, etc.) scanned before the encrypted data
	// packet in Decrypt and RecipientIDs.
	MaxMessageHeaderPackets = 1024
	// MaxInnerPackets bounds the number of decrypted inner packets inspected
	// before locating the LiteralData packet.
	MaxInnerPackets = 64
	// MaxCompressionDepth bounds nested OpenPGP compressed data packets inside
	// a decrypted message to defend against compression bombs.
	MaxCompressionDepth = 3
)

var (
	// ErrKeyNotFound is returned when a requested key does not exist in the keyring.
	ErrKeyNotFound = errors.New("key not found")
	// ErrInvalidKey is returned when an untrusted key blob fails structural or
	// cryptographic validation.
	ErrInvalidKey = errors.New("invalid OpenPGP key")
	// ErrKeyExpired is returned when a key or its binding signature has expired.
	ErrKeyExpired = errors.New("OpenPGP key is expired")
	// ErrKeyRevoked is returned when a key, subkey, or primary identity is revoked.
	ErrKeyRevoked = errors.New("OpenPGP key is revoked")
	// ErrKeyDisabled is returned when a key has been marked disabled/deactivated.
	ErrKeyDisabled = errors.New("OpenPGP key is disabled")
	// ErrNoEncryptionKey is returned when an entity has no usable encryption key or subkey.
	ErrNoEncryptionKey = errors.New("OpenPGP key has no usable encryption capability")
	// ErrWeakKey is returned when a key does not meet minimum encryption strength.
	ErrWeakKey = errors.New("OpenPGP key does not meet minimum encryption strength")
	// ErrKeyUntrusted is returned when gpg.always-trust is false and a key lacks
	// local trust certification.
	ErrKeyUntrusted = errors.New("OpenPGP key is not trusted")
	// ErrUnauthenticatedMessage is returned when Decrypt encounters an
	// unencrypted or MDC-less (non-integrity-protected) OpenPGP message.
	ErrUnauthenticatedMessage = errors.New("OpenPGP message is not integrity protected")
	// ErrMessageTooLarge is returned when a ciphertext, decompressed stream,
	// or plaintext exceeds the configured size bound.
	ErrMessageTooLarge = errors.New("OpenPGP message exceeds maximum allowed size")
	// ErrNoDecryptionKey is returned when no available software key or
	// ExternalDecrypter can decrypt any PKESK in the message.
	ErrNoDecryptionKey = errors.New("no usable OpenPGP decryption key found")

	_ backend.Crypto = (*OpenPGP)(nil)
)

// Config configures a pure-Go OpenPGP backend instance.
type Config struct {
	// Dir is the directory holding pubring.gpg and optional secring.gpg.
	// Defaults to filepath.Join(appdir.UserConfig(), "openpgp").
	Dir string
	// KeyProvider optionally supplies private keys from an external custody
	// layer (e.g., iOS Secure Enclave / Android StrongBox). A context-injected
	// OpenPGPKeyProvider takes precedence over this field.
	KeyProvider OpenPGPKeyProvider
	// ExternalDecrypter optionally delegates PKESK session-key decryption to a
	// hardware token. A context-injected ExternalDecrypter takes precedence.
	ExternalDecrypter ExternalDecrypter
	// PassphrasePrompter optionally prompts for passphrases protecting local
	// secring.gpg keys. A context-injected prompter takes precedence.
	PassphrasePrompter PassphrasePrompter
	// DisabledFingerprints optionally marks specific uppercase hex fingerprints
	// as disabled/deactivated so they are always rejected even under
	// gpg.always-trust=true.
	DisabledFingerprints map[string]bool
	// Now optionally overrides the clock for deterministic testing.
	Now func() time.Time
}

// OpenPGP is a pure-Go OpenPGP crypto backend.
type OpenPGP struct {
	dir                string
	pubringPath        string
	secringPath        string
	keyProvider        OpenPGPKeyProvider
	externalDecrypter  ExternalDecrypter
	passphrasePrompter PassphrasePrompter
	disabled           map[string]bool
	nowFn              func() time.Time

	mu           sync.RWMutex
	pubEntities  openpgp.EntityList
	pubLoaded    bool
	secEntities  openpgp.EntityList
	secLoaded    bool
	unlockedSecs map[string]*openpgp.Entity
	maxOutput    int // overrides MaxOutput in tests
}

// New creates a new pure-Go OpenPGP backend.
func New(cfg Config) (*OpenPGP, error) {
	dir := strings.TrimSpace(cfg.Dir)
	if dir == "" {
		dir = filepath.Join(appdir.UserConfig(), "openpgp")
	}
	dir = filepath.Clean(dir)

	// Refuse symlinked keyring directories to preserve TB-2/TB-5 path hygiene.
	if fi, err := os.Lstat(dir); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("openpgp keyring directory %q must not be a symlink", dir)
		}
		if !fi.IsDir() {
			return nil, fmt.Errorf("openpgp keyring path %q is not a directory", dir)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("failed to inspect openpgp keyring directory %q: %w", dir, err)
	}

	disabled := make(map[string]bool, len(cfg.DisabledFingerprints))
	for fp, isDis := range cfg.DisabledFingerprints {
		if isDis {
			disabled[normalizeFingerprintHex(fp)] = true
		}
	}

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &OpenPGP{
		dir:                dir,
		pubringPath:        filepath.Join(dir, DefaultPubringFile),
		secringPath:        filepath.Join(dir, DefaultSecringFile),
		keyProvider:        cfg.KeyProvider,
		externalDecrypter:  cfg.ExternalDecrypter,
		passphrasePrompter: cfg.PassphrasePrompter,
		disabled:           disabled,
		nowFn:              nowFn,
		unlockedSecs:       make(map[string]*openpgp.Entity),
	}, nil
}

// Name returns "gpg" so recipients.check v2: pins match internal/backend/crypto/gpg/cli.
func (o *OpenPGP) Name() string {
	return Name
}

// Ext returns "gpg".
func (o *OpenPGP) Ext() string {
	return Ext
}

// IDFile returns ".gpg-id".
func (o *OpenPGP) IDFile() string {
	return IDFile
}

// NeedsPublicKeyImport returns true because OpenPGP manages public keys in a
// local keyring (pubring.gpg) populated via verified imports.
func (o *OpenPGP) NeedsPublicKeyImport() bool {
	return true
}

// Concurrency returns 1 to serialize passphrase prompts and hardware-token
// interactions cleanly.
func (o *OpenPGP) Concurrency() int {
	return 1
}

// Initialized always returns nil; keyrings are created lazily on write.
func (o *OpenPGP) Initialized(_ context.Context) error {
	return nil
}

// Version returns the version of the github.com/ProtonMail/go-crypto module.
func (o *OpenPGP) Version(_ context.Context) semver.Version {
	return debug.ModuleVersion("github.com/ProtonMail/go-crypto")
}

// String implements fmt.Stringer.
func (o *OpenPGP) String() string {
	if o == nil {
		return "openpgp(<nil>)"
	}

	return fmt.Sprintf("openpgp(dir:%s)", o.dir)
}

// Dir returns the keyring directory path.
func (o *OpenPGP) Dir() string {
	if o == nil {
		return ""
	}

	return o.dir
}

// PubringPath returns the path to pubring.gpg.
func (o *OpenPGP) PubringPath() string {
	if o == nil {
		return ""
	}

	return o.pubringPath
}

// SecringPath returns the path to secring.gpg.
func (o *OpenPGP) SecringPath() string {
	if o == nil {
		return ""
	}

	return o.secringPath
}

// Lock clears and zeroes cached decrypted private key material and locks any
// configured OpenPGPKeyProvider.
func (o *OpenPGP) Lock() {
	if o == nil {
		return
	}

	o.mu.Lock()
	for fp, e := range o.unlockedSecs {
		zeroEntityPrivateKeys(e)
		delete(o.unlockedSecs, fp)
	}
	for _, e := range o.secEntities {
		zeroEntityPrivateKeys(e)
	}
	o.secEntities = nil
	o.secLoaded = false
	o.mu.Unlock()

	if o.keyProvider != nil {
		if err := o.keyProvider.Lock(); err != nil {
			debug.Log("openpgp: failed to lock key provider: %s", err)
		}
	}
}

// RefreshRecipients clears the cached keyring entities so subsequent operations
// reload pubring.gpg and secring.gpg from disk.
func (o *OpenPGP) RefreshRecipients() {
	if o == nil {
		return
	}

	o.mu.Lock()
	o.pubLoaded = false
	o.pubEntities = nil
	o.secLoaded = false
	o.mu.Unlock()
}

func (o *OpenPGP) maxOutputBytes() int {
	if o != nil && o.maxOutput > 0 {
		return o.maxOutput
	}

	return MaxOutput
}

func (o *OpenPGP) now() time.Time {
	if o != nil && o.nowFn != nil {
		return o.nowFn()
	}

	return time.Now()
}

func (o *OpenPGP) effectiveKeyProvider(ctx context.Context) OpenPGPKeyProvider {
	if p := KeyProviderFromContext(ctx); p != nil {
		return p
	}

	return o.keyProvider
}

func (o *OpenPGP) effectiveExternalDecrypter(ctx context.Context) ExternalDecrypter {
	if d := ExternalDecrypterFromContext(ctx); d != nil {
		return d
	}

	return o.externalDecrypter
}

func (o *OpenPGP) effectivePassphrasePrompter(ctx context.Context) PassphrasePrompter {
	if fn := PassphrasePrompterFromContext(ctx); fn != nil {
		return fn
	}

	return o.passphrasePrompter
}

// zeroBytes overwrites a byte slice in place with zeros.
func zeroBytes(b []byte) {
	clear(b)
}

// zeroBigInt overwrites the backing words of a big.Int in place where possible.
func zeroBigInt(n *big.Int) {
	if n == nil {
		return
	}
	words := n.Bits()
	clear(words)
	n.SetInt64(0)
}

// zeroPrivateKey clears secret scalar material held by a packet.PrivateKey on
// a best-effort basis.
func zeroPrivateKey(pk *packet.PrivateKey) {
	if pk == nil || pk.PrivateKey == nil {
		return
	}

	switch k := pk.PrivateKey.(type) {
	case *rsa.PrivateKey:
		zeroBigInt(k.D)
		for _, p := range k.Primes {
			zeroBigInt(p)
		}
		zeroBigInt(k.Precomputed.Dp)
		zeroBigInt(k.Precomputed.Dq)
		zeroBigInt(k.Precomputed.Qinv)
	case *ecdsa.PrivateKey:
		zeroBigInt(k.D)
	case *ecdh.PrivateKey:
		zeroBytes(k.D)
	case *eddsa.PrivateKey:
		zeroBytes(k.D)
	case *x25519.PrivateKey:
		zeroBytes(k.Secret)
	case *x448.PrivateKey:
		zeroBytes(k.Secret)
	case *ed25519.PrivateKey:
		zeroBytes(k.Key)
	case *ed448.PrivateKey:
		zeroBytes(k.Key)
	}

	pk.PrivateKey = nil
}

// zeroEntityPrivateKeys clears private key material attached to an entity and
// all of its subkeys.
func zeroEntityPrivateKeys(e *openpgp.Entity) {
	if e == nil {
		return
	}
	zeroPrivateKey(e.PrivateKey)
	for i := range e.Subkeys {
		zeroPrivateKey(e.Subkeys[i].PrivateKey)
	}
}
