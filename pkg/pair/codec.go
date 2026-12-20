package pair

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"filippo.io/age"
)

type codecOptions struct {
	now                 func() time.Time
	scryptWorkFactor    int
	maxScryptWorkFactor int
	workFactorSet       bool
	maxWorkFactorSet    bool
}

func resolveOptions(opts []Option) (codecOptions, error) {
	cfg := codecOptions{
		now:                 time.Now,
		scryptWorkFactor:    DefaultScryptWorkFactor,
		maxScryptWorkFactor: MaxScryptWorkFactor,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.workFactorSet && (cfg.scryptWorkFactor < MinScryptWorkFactor || cfg.scryptWorkFactor > MaxScryptWorkFactor) {
		return cfg, fmt.Errorf("%w: work factor %d must be in [%d, %d]", ErrWorkFactorOutOfBounds, cfg.scryptWorkFactor, MinScryptWorkFactor, MaxScryptWorkFactor)
	}
	if cfg.maxWorkFactorSet && (cfg.maxScryptWorkFactor < 1 || cfg.maxScryptWorkFactor > MaxScryptWorkFactor) {
		return cfg, fmt.Errorf("%w: max work factor %d must be in [1, %d]", ErrWorkFactorOutOfBounds, cfg.maxScryptWorkFactor, MaxScryptWorkFactor)
	}

	return cfg, nil
}

// Option customizes sealing, opening, and parsing operations.
type Option func(*codecOptions)

// WithNow overrides the clock function used for timestamp, expiry, and skew
// checks (defaults to time.Now).
func WithNow(fn func() time.Time) Option {
	return func(o *codecOptions) {
		o.now = fn
	}
}

// WithScryptWorkFactor sets the scrypt logN work factor used by
// SealProvisionBundle. Must lie in [MinScryptWorkFactor, MaxScryptWorkFactor].
func WithScryptWorkFactor(logN int) Option {
	return func(o *codecOptions) {
		o.scryptWorkFactor = logN
		o.workFactorSet = true
	}
}

// WithMaxScryptWorkFactor sets the maximum scrypt logN work factor accepted by
// OpenProvisionBundle. Must lie in [1, MaxScryptWorkFactor].
func WithMaxScryptWorkFactor(logN int) Option {
	return func(o *codecOptions) {
		o.maxScryptWorkFactor = logN
		o.maxWorkFactorSet = true
	}
}

// SealProvisionBundle validates, gzip-compresses, and encrypts a Mode A
// ProvisionBundle under a one-time transfer passphrase using filippo.io/age
// scrypt with a bounded work factor.
//
// Intermediate plaintext and compressed buffers are zeroed before returning.
// The caller remains responsible for calling bundle.Zero() and zeroing
// passphrase once no longer needed.
func SealProvisionBundle(bundle *ProvisionBundle, passphrase []byte, opts ...Option) ([]byte, error) {
	cfg, err := resolveOptions(opts)
	if err != nil {
		return nil, err
	}
	if len(passphrase) == 0 {
		return nil, ErrEmptyPassphrase
	}
	if bundle == nil {
		return nil, fmt.Errorf("%w: nil provision bundle", ErrInvalidInput)
	}

	// Copy header struct so empty Version can default without mutating caller.
	cp := *bundle
	if cp.Version == "" {
		cp.Version = ProvisionBundleVersion
	}

	now := cfg.now().UTC()
	if err := cp.ValidateAt(now); err != nil {
		return nil, err
	}

	plaintext, err := json.Marshal(&cp)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal provision bundle: %w", err)
	}
	defer clear(plaintext)

	if len(plaintext) > MaxUncompressedBytes {
		return nil, fmt.Errorf("%w: marshaled bundle %d bytes exceeds %d", ErrUncompressedTooLarge, len(plaintext), MaxUncompressedBytes)
	}

	compressed, err := gzipCompress(plaintext)
	if err != nil {
		return nil, fmt.Errorf("failed to compress provision bundle: %w", err)
	}
	defer clear(compressed)

	recip, err := age.NewScryptRecipient(string(passphrase))
	if err != nil {
		return nil, fmt.Errorf("failed to initialize scrypt recipient: %w", err)
	}
	recip.SetWorkFactor(cfg.scryptWorkFactor)

	ciphertext, err := ageEncrypt(compressed, recip)
	if err != nil {
		return nil, fmt.Errorf("failed to encrypt provision bundle: %w", err)
	}
	if len(ciphertext) > MaxPayloadBytes {
		return nil, fmt.Errorf("%w: sealed bundle %d bytes exceeds %d", ErrPayloadTooLarge, len(ciphertext), MaxPayloadBytes)
	}

	return ciphertext, nil
}

// OpenProvisionBundle decrypts, bounded-gunzips, unmarshals, and strictly
// validates a Mode A ProvisionBundle ciphertext.
//
// Enforces MaxPayloadBytes, MaxScryptWorkFactor, MaxUncompressedBytes,
// expiry (now < expires_at), future clock-skew, and TB-1 string/mount checks.
// On any error, partially decoded key material is zeroed before returning.
func OpenProvisionBundle(ciphertext, passphrase []byte, opts ...Option) (*ProvisionBundle, error) {
	cfg, err := resolveOptions(opts)
	if err != nil {
		return nil, err
	}
	if len(passphrase) == 0 {
		return nil, ErrEmptyPassphrase
	}
	if len(ciphertext) == 0 {
		return nil, fmt.Errorf("%w: empty ciphertext", ErrInvalidInput)
	}
	if len(ciphertext) > MaxPayloadBytes {
		return nil, fmt.Errorf("%w: ciphertext %d bytes exceeds %d", ErrPayloadTooLarge, len(ciphertext), MaxPayloadBytes)
	}

	id, err := age.NewScryptIdentity(string(passphrase))
	if err != nil {
		return nil, fmt.Errorf("%w: failed to initialize scrypt identity", ErrDecryptFailed)
	}
	id.SetMaxWorkFactor(cfg.maxScryptWorkFactor)

	compressed, err := ageDecryptBounded(ciphertext, id, MaxPayloadBytes)
	if err != nil {
		return nil, err
	}
	defer clear(compressed)

	plaintext, err := boundedGunzip(compressed, MaxUncompressedBytes)
	if err != nil {
		return nil, err
	}
	defer clear(plaintext)

	var bundle ProvisionBundle
	if err := decodeStrictJSON(plaintext, &bundle); err != nil {
		bundle.Zero()

		return nil, err
	}

	now := cfg.now().UTC()
	if err := bundle.ValidateAt(now); err != nil {
		bundle.Zero()

		return nil, err
	}

	return &bundle, nil
}

// NewPairRequest builds a Mode B PairRequest with a fresh 16-byte
// cryptographically random session nonce and current UTC timestamp.
func NewPairRequest(deviceName, ageRecipient string, opts ...Option) (*PairRequest, error) {
	cfg, err := resolveOptions(opts)
	if err != nil {
		return nil, err
	}

	nonce := make([]byte, NonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("failed to generate session nonce: %w", err)
	}

	req := &PairRequest{
		Version:      PairRequestVersion,
		DeviceName:   deviceName,
		AgeRecipient: ageRecipient,
		Nonce:        nonce,
		CreatedAt:    cfg.now().UTC(),
	}

	if err := req.validateStructure(); err != nil {
		return nil, err
	}

	return req, nil
}

// EncodePairRequestURI serializes a Mode B PairRequest into its compact
// "gopass-pair-req://<base64url(gzip(json))>" URI form.
func EncodePairRequestURI(req *PairRequest) (string, error) {
	if req == nil {
		return "", fmt.Errorf("%w: nil pair request", ErrInvalidInput)
	}

	cp := *req
	if cp.Version == "" {
		cp.Version = PairRequestVersion
	}
	if err := cp.validateStructure(); err != nil {
		return "", err
	}

	raw, err := json.Marshal(&cp)
	if err != nil {
		return "", fmt.Errorf("failed to marshal pair request: %w", err)
	}

	compressed, err := gzipCompress(raw)
	if err != nil {
		return "", fmt.Errorf("failed to compress pair request: %w", err)
	}

	uri := PairRequestURIScheme + base64.RawURLEncoding.EncodeToString(compressed)
	if len(uri) > MaxRequestURILen {
		return "", fmt.Errorf("%w: pair request URI %d bytes exceeds %d", ErrPayloadTooLarge, len(uri), MaxRequestURILen)
	}

	return uri, nil
}

// ParsePairRequestURI parses and validates a compact "gopass-pair-req://..."
// URI, enforcing MaxRequestURILen, bounded gzip decompression, strict JSON
// decoding, clock skew, and TB-1 field validation.
func ParsePairRequestURI(uri string, opts ...Option) (*PairRequest, error) {
	cfg, err := resolveOptions(opts)
	if err != nil {
		return nil, err
	}
	if len(uri) == 0 {
		return nil, fmt.Errorf("%w: empty pair request URI", ErrInvalidInput)
	}
	if len(uri) > MaxRequestURILen {
		return nil, fmt.Errorf("%w: pair request URI %d bytes exceeds %d", ErrPayloadTooLarge, len(uri), MaxRequestURILen)
	}
	if hasUnsafeRunes(uri) {
		return nil, fmt.Errorf("%w: pair request URI contains control or bidi characters", ErrInvalidInput)
	}

	encoded, ok := strings.CutPrefix(uri, PairRequestURIScheme)
	if !ok || encoded == "" {
		return nil, fmt.Errorf("%w: pair request URI must start with %q", ErrInvalidInput, PairRequestURIScheme)
	}

	compressed, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid base64url in pair request URI", ErrInvalidInput)
	}
	if len(compressed) > MaxRequestURILen {
		return nil, fmt.Errorf("%w: compressed pair request exceeds %d bytes", ErrPayloadTooLarge, MaxRequestURILen)
	}

	raw, err := boundedGunzip(compressed, MaxUncompressedBytes)
	if err != nil {
		return nil, err
	}

	var req PairRequest
	if err := decodeStrictJSON(raw, &req); err != nil {
		return nil, err
	}

	now := cfg.now().UTC()
	if err := req.ValidateAt(now); err != nil {
		return nil, err
	}

	return &req, nil
}

// MarshalPairRequest encodes a Mode B PairRequest as canonical JSON for file
// transfer (for example a .gopass-pair-req file).
func MarshalPairRequest(req *PairRequest) ([]byte, error) {
	if req == nil {
		return nil, fmt.Errorf("%w: nil pair request", ErrInvalidInput)
	}

	cp := *req
	if cp.Version == "" {
		cp.Version = PairRequestVersion
	}
	if err := cp.validateStructure(); err != nil {
		return nil, err
	}

	data, err := json.Marshal(&cp)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal pair request: %w", err)
	}
	if len(data) > MaxRequestURILen {
		return nil, fmt.Errorf("%w: pair request JSON %d bytes exceeds %d", ErrPayloadTooLarge, len(data), MaxRequestURILen)
	}

	return data, nil
}

// UnmarshalPairRequest decodes and validates a Mode B PairRequest from JSON
// bytes (for example a .gopass-pair-req file).
func UnmarshalPairRequest(data []byte, opts ...Option) (*PairRequest, error) {
	cfg, err := resolveOptions(opts)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: empty pair request", ErrInvalidInput)
	}
	if len(data) > MaxRequestURILen {
		return nil, fmt.Errorf("%w: pair request %d bytes exceeds %d", ErrPayloadTooLarge, len(data), MaxRequestURILen)
	}

	var req PairRequest
	if err := decodeStrictJSON(data, &req); err != nil {
		return nil, err
	}

	now := cfg.now().UTC()
	if err := req.ValidateAt(now); err != nil {
		return nil, err
	}

	return &req, nil
}

// ParsePairRequest accepts either a compact "gopass-pair-req://..." URI or
// JSON bytes (trimming outer whitespace) and returns the validated PairRequest.
func ParsePairRequest(raw []byte, opts ...Option) (*PairRequest, error) {
	if len(raw) > MaxRequestURILen {
		return nil, fmt.Errorf("%w: pair request %d bytes exceeds %d", ErrPayloadTooLarge, len(raw), MaxRequestURILen)
	}
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, PairRequestURIScheme) {
		return ParsePairRequestURI(trimmed, opts...)
	}

	return UnmarshalPairRequest([]byte(trimmed), opts...)
}

// SealPairResponse validates req and resp, ensures resp echoes req.Nonce,
// gzip-compresses resp, and encrypts it strictly to req.AgeRecipient via
// filippo.io/age (post-quantum hybrid MLKEM768-X25519 or X25519; no private
// keys in payload).
func SealPairResponse(req *PairRequest, resp *PairResponse, opts ...Option) ([]byte, error) {
	cfg, err := resolveOptions(opts)
	if err != nil {
		return nil, err
	}
	if req == nil {
		return nil, fmt.Errorf("%w: nil pair request", ErrInvalidInput)
	}
	if resp == nil {
		return nil, fmt.Errorf("%w: nil pair response", ErrInvalidInput)
	}

	now := cfg.now().UTC()
	if err := req.ValidateAt(now); err != nil {
		return nil, err
	}

	recip, err := ParseAgeRecipient(req.AgeRecipient)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid age_recipient", ErrInvalidInput)
	}

	cp := *resp
	if cp.Version == "" {
		cp.Version = PairResponseVersion
	}
	if len(cp.Nonce) == 0 {
		cp.Nonce = append([]byte(nil), req.Nonce...)
	} else if subtle.ConstantTimeCompare(cp.Nonce, req.Nonce) != 1 {
		return nil, ErrNonceMismatch
	}

	if err := cp.ValidateAt(now); err != nil {
		return nil, err
	}

	plaintext, err := json.Marshal(&cp)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal pair response: %w", err)
	}
	defer clear(plaintext)

	if len(plaintext) > MaxUncompressedBytes {
		return nil, fmt.Errorf("%w: marshaled response %d bytes exceeds %d", ErrUncompressedTooLarge, len(plaintext), MaxUncompressedBytes)
	}

	compressed, err := gzipCompress(plaintext)
	if err != nil {
		return nil, fmt.Errorf("failed to compress pair response: %w", err)
	}
	defer clear(compressed)

	ciphertext, err := ageEncrypt(compressed, recip)
	if err != nil {
		return nil, fmt.Errorf("failed to encrypt pair response: %w", err)
	}
	if len(ciphertext) > MaxPayloadBytes {
		return nil, fmt.Errorf("%w: sealed response %d bytes exceeds %d", ErrPayloadTooLarge, len(ciphertext), MaxPayloadBytes)
	}

	return ciphertext, nil
}

// OpenPairResponse decrypts a Mode B PairResponse with the device's asymmetric
// age.Identity, performs bounded gunzip and strict JSON decoding, verifies the
// echoed session nonce in constant time, and checks expiry, clock skew, and
// TB-1 field constraints.
func OpenPairResponse(ciphertext, expectedNonce []byte, identity age.Identity, opts ...Option) (*PairResponse, error) {
	cfg, err := resolveOptions(opts)
	if err != nil {
		return nil, err
	}
	if identity == nil {
		return nil, fmt.Errorf("%w: nil age identity", ErrInvalidInput)
	}
	if _, isScrypt := identity.(*age.ScryptIdentity); isScrypt {
		return nil, fmt.Errorf("%w: mode B requires an asymmetric age identity", ErrInvalidInput)
	}
	if err := validateNonce(expectedNonce); err != nil {
		return nil, err
	}
	if len(ciphertext) == 0 {
		return nil, fmt.Errorf("%w: empty ciphertext", ErrInvalidInput)
	}
	if len(ciphertext) > MaxPayloadBytes {
		return nil, fmt.Errorf("%w: ciphertext %d bytes exceeds %d", ErrPayloadTooLarge, len(ciphertext), MaxPayloadBytes)
	}

	compressed, err := ageDecryptBounded(ciphertext, identity, MaxPayloadBytes)
	if err != nil {
		return nil, err
	}
	defer clear(compressed)

	plaintext, err := boundedGunzip(compressed, MaxUncompressedBytes)
	if err != nil {
		return nil, err
	}
	defer clear(plaintext)

	var resp PairResponse
	if err := decodeStrictJSON(plaintext, &resp); err != nil {
		resp.Zero()

		return nil, err
	}

	if resp.Version != PairResponseVersion {
		resp.Zero()

		return nil, fmt.Errorf("%w: got %q, want %q", ErrInvalidVersion, sanitizeForLog(resp.Version), PairResponseVersion)
	}

	if subtle.ConstantTimeCompare(resp.Nonce, expectedNonce) != 1 {
		resp.Zero()

		return nil, ErrNonceMismatch
	}

	now := cfg.now().UTC()
	if err := resp.ValidateAt(now); err != nil {
		resp.Zero()

		return nil, err
	}

	return &resp, nil
}

func ageEncrypt(plaintext []byte, recip age.Recipient) ([]byte, error) {
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, recip)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(plaintext); err != nil {
		_ = w.Close()

		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

func ageDecryptBounded(ciphertext []byte, id age.Identity, maxBytes int) ([]byte, error) {
	r, err := age.Decrypt(bytes.NewReader(ciphertext), id)
	if err != nil {
		return nil, fmt.Errorf("%w", ErrDecryptFailed)
	}
	out, err := io.ReadAll(io.LimitReader(r, int64(maxBytes)+1))
	if err != nil {
		clear(out)

		return nil, fmt.Errorf("%w", ErrDecryptFailed)
	}
	if len(out) > maxBytes {
		clear(out)

		return nil, fmt.Errorf("%w: decrypted stream exceeds %d bytes", ErrPayloadTooLarge, maxBytes)
	}

	return out, nil
}

func gzipCompress(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := gz.Write(raw); err != nil {
		_ = gz.Close()

		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

func boundedGunzip(compressed []byte, maxBytes int) ([]byte, error) {
	br := bytes.NewReader(compressed)
	gz, err := gzip.NewReader(br)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid gzip stream", ErrInvalidInput)
	}
	gz.Multistream(false)

	out, err := io.ReadAll(io.LimitReader(gz, int64(maxBytes)+1))
	if err != nil {
		clear(out)
		_ = gz.Close()

		return nil, fmt.Errorf("%w: failed to decompress gzip stream", ErrInvalidInput)
	}
	if len(out) > maxBytes {
		clear(out)
		_ = gz.Close()

		return nil, fmt.Errorf("%w: decompressed data exceeds %d bytes", ErrUncompressedTooLarge, maxBytes)
	}
	if err := gz.Close(); err != nil {
		clear(out)

		return nil, fmt.Errorf("%w: corrupt gzip trailer", ErrInvalidInput)
	}
	if br.Len() != 0 {
		clear(out)

		return nil, fmt.Errorf("%w: unexpected trailing data after gzip stream", ErrInvalidInput)
	}

	return out, nil
}

func decodeStrictJSON(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: invalid JSON payload", ErrInvalidInput)
	}
	// Reject trailing tokens after the single top-level JSON value.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: unexpected trailing JSON content", ErrInvalidInput)
	}

	return nil
}
