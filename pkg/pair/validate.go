package pair

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"filippo.io/age"
	gossh "golang.org/x/crypto/ssh"
)

// hasUnsafeRunes reports whether s is invalid UTF-8 or contains any C0/C1
// control character, Unicode Bidi override/isolate control character, or
// Unicode line/paragraph separator.
func hasUnsafeRunes(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
			return true
		}
	}

	return false
}

// ValidateDeviceName checks that name is a safe, bounded, single-line label
// free of control and Unicode Bidi override characters.
func ValidateDeviceName(name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("%w: device_name must not be empty", ErrInvalidInput)
	}
	if len(name) > MaxDeviceNameLen {
		return fmt.Errorf("%w: device_name exceeds %d bytes", ErrInvalidInput, MaxDeviceNameLen)
	}
	if hasUnsafeRunes(name) {
		return fmt.Errorf("%w: device_name contains control or bidi characters", ErrInvalidInput)
	}

	return nil
}

// ValidateMountAlias checks that alias is either "" (the root store) or a
// safe gopass submount alias free of path traversal, gitconfig syntax,
// reserved VCS names, whitespace, control, and Unicode Bidi characters.
func ValidateMountAlias(alias string) error {
	if alias == "" {
		return nil
	}
	if len(alias) > MaxAliasLen {
		return fmt.Errorf("%w: mount alias exceeds %d bytes", ErrInvalidInput, MaxAliasLen)
	}
	if hasUnsafeRunes(alias) {
		return fmt.Errorf("%w: mount alias contains control or bidi characters", ErrInvalidInput)
	}
	if strings.HasPrefix(alias, "/") || strings.HasSuffix(alias, "/") || strings.ContainsRune(alias, '\\') {
		return fmt.Errorf("%w: invalid mount alias path syntax", ErrInvalidInput)
	}
	if strings.EqualFold(alias, "<root>") {
		return fmt.Errorf("%w: mount alias must not be <root>", ErrInvalidInput)
	}

	for _, r := range alias {
		if unicode.IsSpace(r) {
			return fmt.Errorf("%w: mount alias must not contain whitespace", ErrInvalidInput)
		}
		switch r {
		case '"', '[', ']', '#', ';':
			return fmt.Errorf("%w: mount alias contains forbidden character %q", ErrInvalidInput, r)
		}
	}

	for seg := range strings.SplitSeq(alias, "/") {
		if err := validatePathSegment(seg, "mount alias"); err != nil {
			return err
		}
	}

	return nil
}

func validatePathSegment(seg, field string) error {
	if seg == "" || seg == "." || seg == ".." {
		return fmt.Errorf("%w: %s contains invalid path segment %q", ErrInvalidInput, field, seg)
	}
	if strings.HasPrefix(seg, "-") {
		return fmt.Errorf("%w: %s segment must not start with '-'", ErrInvalidInput, field)
	}
	lower := strings.ToLower(seg)
	switch lower {
	case ".git", ".jj", ".fslckout", "_fossil_":
		return fmt.Errorf("%w: %s contains reserved VCS segment", ErrInvalidInput, field)
	}
	base, _, _ := strings.Cut(lower, ".")
	switch base {
	case "con", "prn", "aux", "nul",
		"com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9",
		"lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9":
		return fmt.Errorf("%w: %s contains reserved Windows device name", ErrInvalidInput, field)
	}

	return nil
}

// ValidateCryptoBackend verifies that backend is an allowlisted encryption
// backend ("age", "gpg", or "openpgp"). Plaintext ("plain") is always rejected.
func ValidateCryptoBackend(backend string) error {
	switch backend {
	case "age", "gpg", "openpgp":
		return nil
	default:
		return fmt.Errorf("%w: unsupported crypto_backend %q", ErrInvalidInput, sanitizeForLog(backend))
	}
}

// ValidateRemoteURL verifies that rawURL is a safe remote Git URL using HTTPS
// or SSH transport only (including standard SCP-like user@host:path syntax).
// Plaintext HTTP, git://, file://, ext::, fd::, local paths, embedded URL
// passwords, leading dashes, whitespace, control, and Bidi characters are rejected.
func ValidateRemoteURL(rawURL string) error {
	if rawURL == "" {
		return fmt.Errorf("%w: remote_url must not be empty", ErrInvalidInput)
	}
	if len(rawURL) > MaxURLLen {
		return fmt.Errorf("%w: remote_url exceeds %d bytes", ErrInvalidInput, MaxURLLen)
	}
	if hasUnsafeRunes(rawURL) {
		return fmt.Errorf("%w: remote_url contains control or bidi characters", ErrInvalidInput)
	}
	for _, r := range rawURL {
		if unicode.IsSpace(r) {
			return fmt.Errorf("%w: remote_url must not contain whitespace", ErrInvalidInput)
		}
	}
	if strings.HasPrefix(rawURL, "-") {
		return fmt.Errorf("%w: remote_url must not start with '-'", ErrInvalidInput)
	}
	if strings.Contains(rawURL, "::") {
		return fmt.Errorf("%w: remote_url must not use remote helper syntax", ErrInvalidInput)
	}

	if strings.Contains(rawURL, "://") {
		return validateSchemeRemoteURL(rawURL)
	}

	return validateSCPRemoteURL(rawURL)
}

func validateSchemeRemoteURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("%w: malformed remote_url", ErrInvalidInput)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "ssh" {
		return fmt.Errorf("%w: remote_url scheme %q is not allowed (only https and ssh)", ErrInvalidInput, sanitizeForLog(scheme))
	}
	if u.Host == "" || u.Hostname() == "" || strings.HasPrefix(u.Hostname(), "-") {
		return fmt.Errorf("%w: remote_url missing valid host", ErrInvalidInput)
	}
	if u.User != nil {
		if _, hasPass := u.User.Password(); hasPass {
			return fmt.Errorf("%w: remote_url must not embed passwords", ErrInvalidInput)
		}
	}
	if u.Fragment != "" {
		return fmt.Errorf("%w: remote_url must not contain a fragment", ErrInvalidInput)
	}
	if scheme == "ssh" && (u.Path == "" || u.Path == "/") {
		return fmt.Errorf("%w: ssh remote_url must include a repository path", ErrInvalidInput)
	}

	return nil
}

func validateSCPRemoteURL(rawURL string) error {
	colon := strings.IndexByte(rawURL, ':')
	if colon <= 1 {
		// Reject missing colon, leading colon, or single-letter Windows drive (e.g. C:foo).
		return fmt.Errorf("%w: remote_url must use https://, ssh://, or SCP-like host:path syntax", ErrInvalidInput)
	}

	left := rawURL[:colon]
	right := rawURL[colon+1:]
	if right == "" || strings.HasPrefix(right, "-") || strings.ContainsRune(right, '\\') {
		return fmt.Errorf("%w: invalid SCP remote_url repository path", ErrInvalidInput)
	}
	if strings.ContainsAny(left, `/\`) {
		return fmt.Errorf("%w: invalid SCP remote_url host", ErrInvalidInput)
	}

	host := left
	if at := strings.IndexByte(left, '@'); at >= 0 {
		user := left[:at]
		host = left[at+1:]
		if user == "" || strings.HasPrefix(user, "-") || strings.ContainsRune(host, '@') {
			return fmt.Errorf("%w: invalid SCP remote_url user", ErrInvalidInput)
		}
	}

	if host == "" || strings.HasPrefix(host, "-") || strings.Contains(host, "..") {
		return fmt.Errorf("%w: invalid SCP remote_url host", ErrInvalidInput)
	}
	// Reject bare scheme-like prefixes (e.g. "http:foo", "file:foo", "javascript:foo").
	switch strings.ToLower(host) {
	case "http", "https", "file", "git", "ftp", "ftps", "ssh", "ext", "fd", "javascript", "data":
		return fmt.Errorf("%w: disallowed scheme in remote_url", ErrInvalidInput)
	}

	return nil
}

// ValidateSSHHostFingerprints checks that all entries are canonical OpenSSH
// SHA-256 host-key fingerprints ("SHA256:<43-char raw std base64>").
func ValidateSSHHostFingerprints(fps []string) error {
	if len(fps) > MaxFingerprintsPerMount {
		return fmt.Errorf("%w: too many ssh_host_fingerprints (%d > %d)", ErrInvalidInput, len(fps), MaxFingerprintsPerMount)
	}
	for _, fp := range fps {
		if err := validateSSHHostFingerprint(fp); err != nil {
			return err
		}
	}

	return nil
}

func validateSSHHostFingerprint(fp string) error {
	if fp == "" || len(fp) > 128 || hasUnsafeRunes(fp) {
		return fmt.Errorf("%w: invalid ssh host fingerprint", ErrInvalidInput)
	}
	suffix, ok := strings.CutPrefix(fp, "SHA256:")
	if !ok {
		return fmt.Errorf("%w: ssh host fingerprint missing %q prefix", ErrInvalidInput, "SHA256:")
	}
	raw, err := base64.RawStdEncoding.DecodeString(suffix)
	if err != nil || len(raw) != 32 || base64.RawStdEncoding.EncodeToString(raw) != suffix {
		return fmt.Errorf("%w: ssh host fingerprint is not canonical SHA-256 base64", ErrInvalidInput)
	}

	return nil
}

// ValidateRecipientPins verifies that every recipient pin entry maps a safe
// relative ID file path to a canonical "v2:<64 lowercase hex>" digest.
func ValidateRecipientPins(pins map[string]string) error {
	if len(pins) > MaxPinsPerMount {
		return fmt.Errorf("%w: too many recipient_pins (%d > %d)", ErrInvalidInput, len(pins), MaxPinsPerMount)
	}
	for idf, pin := range pins {
		if err := validateIDFilePath(idf); err != nil {
			return err
		}
		if err := validatePinDigest(pin); err != nil {
			return err
		}
	}

	return nil
}

func validateIDFilePath(idf string) error {
	if idf == "" || len(idf) > 512 || hasUnsafeRunes(idf) {
		return fmt.Errorf("%w: invalid recipient pin path", ErrInvalidInput)
	}
	if strings.HasPrefix(idf, "/") || strings.HasSuffix(idf, "/") || strings.ContainsRune(idf, '\\') {
		return fmt.Errorf("%w: recipient pin path must be relative with forward slashes", ErrInvalidInput)
	}
	for seg := range strings.SplitSeq(idf, "/") {
		if err := validatePathSegment(seg, "recipient pin path"); err != nil {
			return err
		}
	}

	return nil
}

func validatePinDigest(pin string) error {
	if hasUnsafeRunes(pin) {
		return fmt.Errorf("%w: recipient pin contains control or bidi characters", ErrInvalidInput)
	}
	hexPart, ok := strings.CutPrefix(pin, "v2:")
	if !ok || len(hexPart) != 64 {
		return fmt.Errorf("%w: recipient pin must have format v2:<64 lowercase hex>", ErrInvalidInput)
	}
	for i := range len(hexPart) {
		c := hexPart[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return fmt.Errorf("%w: recipient pin contains non-lowercase-hex character", ErrInvalidInput)
		}
	}

	return nil
}

// ValidatePublicKeys checks that every .public-keys/ entry uses a safe single
// filename and a bounded non-empty blob.
func ValidatePublicKeys(pks map[string][]byte) error {
	if len(pks) > MaxPublicKeysPerMount {
		return fmt.Errorf("%w: too many public_keys (%d > %d)", ErrInvalidInput, len(pks), MaxPublicKeysPerMount)
	}
	for name, blob := range pks {
		if name == "" || len(name) > 256 || hasUnsafeRunes(name) {
			return fmt.Errorf("%w: invalid public key filename", ErrInvalidInput)
		}
		if strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "-") {
			return fmt.Errorf("%w: public key filename must be a plain filename", ErrInvalidInput)
		}
		for _, r := range name {
			if unicode.IsSpace(r) {
				return fmt.Errorf("%w: public key filename must not contain whitespace", ErrInvalidInput)
			}
		}
		if len(blob) == 0 || len(blob) > MaxPublicKeyBlobBytes {
			return fmt.Errorf("%w: public key blob size out of bounds", ErrInvalidInput)
		}
	}

	return nil
}

// IsPostQuantumAgeRecipient reports whether s uses a post-quantum age recipient
// prefix ("age1pq1..." or "age1tagpq1...").
func IsPostQuantumAgeRecipient(s string) bool {
	trimmed := strings.TrimSpace(s)

	return strings.HasPrefix(trimmed, "age1pq1") || strings.HasPrefix(trimmed, "age1tagpq1")
}

// ParseAgeRecipient parses and validates a canonical native age recipient:
// either a post-quantum MLKEM768-X25519 hybrid recipient ("age1pq1...") or a
// classical X25519 recipient ("age1..."), free of control, Bidi, and whitespace
// characters.
func ParseAgeRecipient(s string) (age.Recipient, error) {
	if s == "" || hasUnsafeRunes(s) {
		return nil, fmt.Errorf("%w: invalid age_recipient", ErrInvalidInput)
	}
	if strings.HasPrefix(s, "age1pq1") {
		rec, err := age.ParseHybridRecipient(s)
		if err != nil || rec.String() != s {
			return nil, fmt.Errorf("%w: malformed age post-quantum hybrid recipient", ErrInvalidInput)
		}

		return rec, nil
	}
	rec, err := age.ParseX25519Recipient(s)
	if err != nil || rec.String() != s {
		return nil, fmt.Errorf("%w: malformed age recipient", ErrInvalidInput)
	}

	return rec, nil
}

// ValidateAgeRecipient verifies that s is a canonical native age recipient
// ("age1pq1..." or "age1...") free of control, Bidi, and whitespace characters.
func ValidateAgeRecipient(s string) error {
	_, err := ParseAgeRecipient(s)

	return err
}

// ParseAgeIdentity parses and validates a canonical native age identity:
// either a post-quantum MLKEM768-X25519 hybrid identity ("AGE-SECRET-KEY-PQ-1...")
// or a classical X25519 identity ("AGE-SECRET-KEY-1...").
func ParseAgeIdentity(s string) (age.Identity, error) {
	if len(s) == 0 || len(s) > 256 {
		return nil, fmt.Errorf("%w: age_identity missing or invalid length", ErrInvalidInput)
	}
	if hasUnsafeRunes(s) {
		return nil, fmt.Errorf("%w: age_identity contains control or bidi characters", ErrInvalidInput)
	}
	if strings.HasPrefix(s, "AGE-SECRET-KEY-PQ-1") {
		id, err := age.ParseHybridIdentity(s)
		if err != nil || id.String() != s {
			return nil, fmt.Errorf("%w: malformed age post-quantum hybrid identity", ErrInvalidInput)
		}

		return id, nil
	}
	id, err := age.ParseX25519Identity(s)
	if err != nil || id.String() != s {
		return nil, fmt.Errorf("%w: malformed age identity", ErrInvalidInput)
	}

	return id, nil
}

// FormatAgeRecipientShort returns a sanitized compact display form of an age
// recipient suitable for terminal summaries and confirmation modals. Short
// recipients (such as 62-char X25519 keys) are returned verbatim; long
// post-quantum hybrid recipients (1,959 chars) are abbreviated as prefix…suffix.
func FormatAgeRecipientShort(s string) string {
	clean := sanitizeForLog(strings.TrimSpace(s))
	const maxFullLen = 80
	if len(clean) <= maxFullLen {
		return clean
	}

	return clean[:24] + "..." + clean[len(clean)-16:]
}

func validateAgeIdentity(raw []byte) error {
	if len(raw) == 0 || len(raw) > 256 {
		return fmt.Errorf("%w: age_identity missing or invalid length", ErrInvalidInput)
	}
	_, err := ParseAgeIdentity(string(raw))

	return err
}

func validateOpenPGPFingerprint(fp string) error {
	if fp == "" {
		return nil
	}
	if len(fp) != 40 || hasUnsafeRunes(fp) {
		return fmt.Errorf("%w: openpgp_fingerprint must be 40 hex characters", ErrInvalidInput)
	}
	for i := range len(fp) {
		c := fp[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return fmt.Errorf("%w: openpgp_fingerprint contains non-hex character", ErrInvalidInput)
		}
	}

	return nil
}

func validateOpenPGPPubKeyB64(b64 string) error {
	if b64 == "" {
		return nil
	}
	if len(b64) > MaxOpenPGPPubKeyB64Len || hasUnsafeRunes(b64) {
		return fmt.Errorf("%w: openpgp_pubkey_b64 invalid or too large", ErrInvalidInput)
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) == 0 {
		return fmt.Errorf("%w: openpgp_pubkey_b64 is not valid base64", ErrInvalidInput)
	}

	return nil
}

func validateSSHPubKey(pub string) error {
	if pub == "" {
		return nil
	}
	if len(pub) > MaxSSHPubKeyLen || hasUnsafeRunes(pub) {
		return fmt.Errorf("%w: ssh_pubkey invalid or too large", ErrInvalidInput)
	}
	_, _, opts, rest, err := gossh.ParseAuthorizedKey([]byte(pub))
	if err != nil || len(opts) != 0 || len(strings.TrimSpace(string(rest))) != 0 {
		return fmt.Errorf("%w: malformed ssh_pubkey", ErrInvalidInput)
	}

	return nil
}

func validateNonce(nonce []byte) error {
	if len(nonce) != NonceSize {
		return fmt.Errorf("%w: nonce must be exactly %d bytes", ErrInvalidInput, NonceSize)
	}
	var allZero byte
	for _, b := range nonce {
		allZero |= b
	}
	if allZero == 0 {
		return fmt.Errorf("%w: nonce must not be all zeros", ErrInvalidInput)
	}

	return nil
}

// ValidateTimestamps verifies CreatedAt and ExpiresAt against now:
// both must be non-zero, ExpiresAt > CreatedAt, TTL <= MaxTTL,
// CreatedAt <= now + MaxClockSkew (rejects future-skewed timestamps),
// and now < ExpiresAt (rejects expired payloads).
func ValidateTimestamps(createdAt, expiresAt, now time.Time) error {
	if createdAt.IsZero() || expiresAt.IsZero() {
		return fmt.Errorf("%w: created_at and expires_at are required", ErrInvalidInput)
	}
	if !expiresAt.After(createdAt) {
		return fmt.Errorf("%w: expires_at must be after created_at", ErrInvalidInput)
	}
	if expiresAt.Sub(createdAt) > MaxTTL {
		return fmt.Errorf("%w: payload TTL exceeds maximum %s", ErrInvalidInput, MaxTTL)
	}
	if createdAt.After(now.Add(MaxClockSkew)) {
		return fmt.Errorf("%w: created_at is ahead of current time by more than %s", ErrFutureTimestamp, MaxClockSkew)
	}
	if !now.Before(expiresAt) {
		return fmt.Errorf("%w: payload expired at %s", ErrExpired, expiresAt.UTC().Format(time.RFC3339))
	}

	return nil
}

// Validate checks all structural and security invariants on a MountConfig.
func (m *MountConfig) Validate() error {
	if m == nil {
		return fmt.Errorf("%w: nil mount config", ErrInvalidInput)
	}
	if err := ValidateMountAlias(m.Alias); err != nil {
		return err
	}
	if err := ValidateCryptoBackend(m.CryptoBackend); err != nil {
		return err
	}
	if err := ValidateRemoteURL(m.RemoteURL); err != nil {
		return err
	}
	if err := ValidateSSHHostFingerprints(m.SSHHostFingerprints); err != nil {
		return err
	}
	if err := ValidateRecipientPins(m.RecipientPins); err != nil {
		return err
	}
	if err := ValidatePublicKeys(m.PublicKeys); err != nil {
		return err
	}
	if len(m.HTTPSToken) > 0 && hasUnsafeRunes(string(m.HTTPSToken)) {
		return fmt.Errorf("%w: https_token contains control or bidi characters", ErrInvalidInput)
	}

	return nil
}

func validateMounts(mounts []MountConfig) error {
	if len(mounts) == 0 {
		return fmt.Errorf("%w: at least one mount is required", ErrInvalidInput)
	}
	if len(mounts) > MaxMounts {
		return fmt.Errorf("%w: mount count %d exceeds maximum %d", ErrInvalidInput, len(mounts), MaxMounts)
	}
	seen := make(map[string]struct{}, len(mounts))
	for i := range mounts {
		if err := mounts[i].Validate(); err != nil {
			return fmt.Errorf("mount[%d]: %w", i, err)
		}
		if _, dup := seen[mounts[i].Alias]; dup {
			return fmt.Errorf("%w: duplicate mount alias %q", ErrInvalidInput, sanitizeForLog(mounts[i].Alias))
		}
		seen[mounts[i].Alias] = struct{}{}
	}

	return nil
}

// ValidateAt verifies all structural, timestamp, and security invariants on a
// ProvisionBundle evaluated at now.
func (b *ProvisionBundle) ValidateAt(now time.Time) error {
	if b == nil {
		return fmt.Errorf("%w: nil provision bundle", ErrInvalidInput)
	}
	if b.Version != ProvisionBundleVersion {
		return fmt.Errorf("%w: got %q, want %q", ErrInvalidVersion, sanitizeForLog(b.Version), ProvisionBundleVersion)
	}
	if err := ValidateDeviceName(b.DeviceName); err != nil {
		return err
	}
	if err := ValidateTimestamps(b.CreatedAt, b.ExpiresAt, now); err != nil {
		return err
	}
	if err := validateAgeIdentity(b.AgeIdentity); err != nil {
		return err
	}
	if len(b.OpenPGPPrivateKey) > MaxPayloadBytes {
		return fmt.Errorf("%w: openpgp_private_key exceeds maximum size", ErrPayloadTooLarge)
	}
	if len(b.SSHPrivateKey) > MaxPayloadBytes {
		return fmt.Errorf("%w: ssh_private_key exceeds maximum size", ErrPayloadTooLarge)
	}

	return validateMounts(b.Mounts)
}

// ValidateAt verifies all structural, clock-skew, and security invariants on a
// PairRequest evaluated at now.
func (r *PairRequest) ValidateAt(now time.Time) error {
	if err := r.validateStructure(); err != nil {
		return err
	}
	if r.CreatedAt.After(now.Add(MaxClockSkew)) {
		return fmt.Errorf("%w: request created_at is ahead of current time by more than %s", ErrFutureTimestamp, MaxClockSkew)
	}

	return nil
}

func (r *PairRequest) validateStructure() error {
	if r == nil {
		return fmt.Errorf("%w: nil pair request", ErrInvalidInput)
	}
	if r.Version != PairRequestVersion {
		return fmt.Errorf("%w: got %q, want %q", ErrInvalidVersion, sanitizeForLog(r.Version), PairRequestVersion)
	}
	if err := ValidateDeviceName(r.DeviceName); err != nil {
		return err
	}
	if err := ValidateAgeRecipient(r.AgeRecipient); err != nil {
		return err
	}
	if err := validateOpenPGPFingerprint(r.OpenPGPFingerprint); err != nil {
		return err
	}
	if err := validateOpenPGPPubKeyB64(r.OpenPGPPubKeyB64); err != nil {
		return err
	}
	if err := validateSSHPubKey(r.SSHPubKey); err != nil {
		return err
	}
	if err := validateNonce(r.Nonce); err != nil {
		return err
	}
	if r.CreatedAt.IsZero() {
		return fmt.Errorf("%w: created_at is required", ErrInvalidInput)
	}

	return nil
}

// ValidateAt verifies all structural, timestamp, and security invariants on a
// PairResponse evaluated at now.
func (r *PairResponse) ValidateAt(now time.Time) error {
	if r == nil {
		return fmt.Errorf("%w: nil pair response", ErrInvalidInput)
	}
	if r.Version != PairResponseVersion {
		return fmt.Errorf("%w: got %q, want %q", ErrInvalidVersion, sanitizeForLog(r.Version), PairResponseVersion)
	}
	if err := validateNonce(r.Nonce); err != nil {
		return err
	}
	if err := ValidateTimestamps(r.CreatedAt, r.ExpiresAt, now); err != nil {
		return err
	}

	return validateMounts(r.Mounts)
}
