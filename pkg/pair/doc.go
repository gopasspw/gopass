// Package pair implements the offline, zero-network gopass-pair-v1 QR device
// pairing codec for onboarding mobile devices to .age and .gpg password stores.
//
// Two pairing modes are supported, both requiring zero desktop camera, zero
// listening TCP ports, and zero external relay servers:
//
//   - Mode A (default, [ProvisionBundle]): Desktop generates fresh, dedicated,
//     revocable mobile keypairs in RAM, bundles them with selected mount
//     configs and pinned recipient hashes, compresses with gzip, and seals the
//     payload using filippo.io/age scrypt under a one-time transfer passphrase.
//   - Mode B (opt-in high-assurance, [PairRequest] and [PairResponse]): The
//     mobile device generates its keys locally and exports a compact public-key
//     request ([EncodePairRequestURI] / [MarshalPairRequest]) with a 16-byte
//     random nonce. Desktop authorizes selected mounts and seals a keyless
//     [PairResponse] strictly to the device's age public key (post-quantum
//     hybrid MLKEM768-X25519 "age1pq1..." or classical X25519 "age1...").
//
// Large ciphertexts are split into deterministic QR-alphanumeric frames of the
// form "GP1:<idx>/<total>:<base45>" (RFC 9285 Base45) via [SplitFrames] and
// reassembled out of order via [FrameAssembler].
//
// # Security
//
// All decoded inputs are treated as untrusted (TB-1 / TB-3 / TB-4): hard wire
// payload caps (64 KiB), bounded gzip decompression (256 KiB), bounded scrypt
// work factors, expiry and future-clock-skew checks, constant-time nonce
// verification, mount alias and remote URL allowlisting, and strict rejection
// of C0/C1 control characters and Unicode Bidi overrides.
//
// # Stability
//
// This package is best-effort stable per ADR A-12 (docs/adr/A-12-pkg-api-stability.md).
package pair

import (
	"errors"
	"time"
)

const (
	// ProtocolVersion identifies the overall pairing protocol family.
	ProtocolVersion = "gopass-pair-v1"
	// ProvisionBundleVersion identifies Mode A provisioned key bundles.
	ProvisionBundleVersion = "gopass-pair-provision-v1"
	// PairRequestVersion identifies Mode B device pairing requests.
	PairRequestVersion = "gopass-pair-req-v1"
	// PairResponseVersion identifies Mode B desktop pairing responses.
	PairResponseVersion = "gopass-pair-res-v1"

	// PairRequestURIScheme is the URI prefix for compact Mode B requests.
	PairRequestURIScheme = "gopass-pair-req://"
	// FramePrefix is the header prefix for chunked QR pairing frames.
	FramePrefix = "GP1:"

	// MaxPayloadBytes is the hard 64 KiB cap on compressed/ciphertext wire payloads.
	MaxPayloadBytes = 64 * 1024
	// MaxUncompressedBytes is the hard 256 KiB cap on gunzipped JSON payloads
	// to defeat decompression bombs.
	MaxUncompressedBytes = 256 * 1024
	// MaxRequestURILen is the hard 16 KiB cap on Mode B request URIs and JSON files.
	MaxRequestURILen = 16 * 1024

	// MaxFrames is the maximum number of QR frames accepted in one pairing transfer.
	MaxFrames = 64
	// DefaultMaxFrameChars is the default Base45 chunk length per QR frame.
	// It is a multiple of 3 chosen so "GP1:64/64:<111 chars>" (121 QR-alphanumeric
	// characters) renders as a Version 5-M compact QR code (45x23) fitting inside
	// a standard 80x24 terminal.
	DefaultMaxFrameChars = 111
	// MinFrameChars is the minimum allowed Base45 chunk size per frame.
	MinFrameChars = 15
	// MaxFrameChars is the maximum allowed Base45 chunk size per frame.
	MaxFrameChars = 2048

	// NonceSize is the exact byte length of the Mode B session nonce.
	NonceSize = 16

	// DefaultTTL is the recommended short expiry lifetime for a pairing bundle.
	DefaultTTL = 10 * time.Minute
	// MaxTTL is the maximum permitted duration between CreatedAt and ExpiresAt.
	MaxTTL = 24 * time.Hour
	// MaxClockSkew is the maximum tolerated future skew on CreatedAt timestamps.
	MaxClockSkew = 5 * time.Minute

	// MinScryptWorkFactor is the minimum scrypt logN (2^14 = 16 MiB) allowed when sealing.
	MinScryptWorkFactor = 14
	// DefaultScryptWorkFactor is the default scrypt logN (2^15 = 32 MiB) used when sealing.
	DefaultScryptWorkFactor = 15
	// MaxScryptWorkFactor is the maximum scrypt logN (2^18 = 256 MiB) accepted when
	// sealing or opening untrusted Mode A payloads.
	MaxScryptWorkFactor = 18

	// MaxMounts is the maximum number of mounts permitted in a single pairing bundle.
	MaxMounts = 32
	// MaxDeviceNameLen is the maximum byte length of DeviceName.
	MaxDeviceNameLen = 128
	// MaxAliasLen is the maximum byte length of a mount alias.
	MaxAliasLen = 256
	// MaxURLLen is the maximum byte length of a Git remote URL.
	MaxURLLen = 2048
	// MaxPinsPerMount is the maximum number of recipient pins per mount.
	MaxPinsPerMount = 64
	// MaxFingerprintsPerMount is the maximum number of SSH host fingerprints per mount.
	MaxFingerprintsPerMount = 16
	// MaxPublicKeysPerMount is the maximum number of .public-keys/ blobs per mount.
	MaxPublicKeysPerMount = 64
	// MaxPublicKeyBlobBytes is the maximum byte size of a single .public-keys/ blob.
	MaxPublicKeyBlobBytes = 32 * 1024
	// MaxSSHPubKeyLen is the maximum byte length of a Mode B SSH public key line.
	MaxSSHPubKeyLen = 4096
	// MaxOpenPGPPubKeyB64Len is the maximum length of base64-encoded OpenPGP pubkey data.
	MaxOpenPGPPubKeyB64Len = 16 * 1024
)

var (
	// ErrPayloadTooLarge is returned when a wire payload exceeds MaxPayloadBytes or MaxRequestURILen.
	ErrPayloadTooLarge = errors.New("pair: payload exceeds maximum allowed size")
	// ErrUncompressedTooLarge is returned when gunzipped data exceeds MaxUncompressedBytes.
	ErrUncompressedTooLarge = errors.New("pair: decompressed payload exceeds maximum allowed size")
	// ErrInvalidVersion is returned when a payload carries an unsupported version tag.
	ErrInvalidVersion = errors.New("pair: unsupported payload version")
	// ErrExpired is returned when now >= expires_at.
	ErrExpired = errors.New("pair: payload has expired")
	// ErrFutureTimestamp is returned when created_at exceeds now + MaxClockSkew.
	ErrFutureTimestamp = errors.New("pair: payload timestamp is too far in the future")
	// ErrNonceMismatch is returned when a Mode B response nonce does not match the expected session nonce.
	ErrNonceMismatch = errors.New("pair: session nonce mismatch")
	// ErrInvalidBase45 is returned on malformed RFC 9285 Base45 input.
	ErrInvalidBase45 = errors.New("pair: invalid base45 encoding")
	// ErrInvalidFrame is returned on malformed GP1 frame syntax or bounds violations.
	ErrInvalidFrame = errors.New("pair: invalid pairing frame")
	// ErrFrameConflict is returned when frames disagree on total count or duplicate index content.
	ErrFrameConflict = errors.New("pair: conflicting pairing frame")
	// ErrTooManyFrames is returned when a payload requires or declares more than MaxFrames frames.
	ErrTooManyFrames = errors.New("pair: frame count exceeds maximum")
	// ErrIncompleteFrames is returned when Bytes is called before all frames have arrived.
	ErrIncompleteFrames = errors.New("pair: not all frames received")
	// ErrInvalidInput is returned when any field fails structural or security validation.
	ErrInvalidInput = errors.New("pair: invalid input")
	// ErrDecryptFailed is returned when age decryption fails.
	ErrDecryptFailed = errors.New("pair: decryption failed")
	// ErrEmptyPassphrase is returned when a Mode A scrypt passphrase is empty.
	ErrEmptyPassphrase = errors.New("pair: passphrase must not be empty")
	// ErrWorkFactorOutOfBounds is returned when a scrypt work factor is outside allowed limits.
	ErrWorkFactorOutOfBounds = errors.New("pair: scrypt work factor out of bounds")
)
