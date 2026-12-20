package leaf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
)

func (s *Store) initCryptoBackend(ctx context.Context) error {
	ctx = config.WithMount(ctxutil.WithAlias(ctx, s.alias), s.alias)

	cb, err := backend.DetectCrypto(ctx, s.storage)
	if err != nil {
		if errors.Is(err, backend.ErrNoCryptoBackend) {
			debug.Log("no crypto backend detected for %s", s.path)

			return nil
		}

		return err
	}
	s.crypto = cb

	return nil
}

// Crypto returns the crypto backend.
func (s *Store) Crypto() backend.Crypto {
	return s.crypto
}

func validatePublicKeyFilename(id string) error {
	if id == "" || id == "." || id == ".." {
		return fmt.Errorf("invalid public key identifier %q", out.Untrusted(id))
	}
	if strings.HasPrefix(id, "-") {
		return fmt.Errorf("invalid public key identifier %q", out.Untrusted(id))
	}
	if strings.ContainsAny(id, "/\\") {
		return fmt.Errorf("invalid public key identifier %q: path separators are not allowed", out.Untrusted(id))
	}
	for _, r := range id {
		if unicode.IsControl(r) {
			return fmt.Errorf("invalid public key identifier %q: control characters are not allowed", out.Untrusted(id))
		}
	}
	if filepath.Base(id) != id {
		return fmt.Errorf("invalid public key identifier %q", out.Untrusted(id))
	}

	return nil
}

func publicKeyPath(dir, id string) (string, error) {
	if err := validatePublicKeyFilename(id); err != nil {
		return "", err
	}
	p := filepath.Join(dir, id)
	if filepath.Dir(p) != dir {
		return "", fmt.Errorf("invalid public key path for %q", out.Untrusted(id))
	}

	return p, nil
}

func normalizeHexID(id string) string {
	s := strings.TrimSpace(id)
	s = strings.TrimSuffix(s, "!")
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		s = s[2:]
	}
	s = strings.ToUpper(s)
	if len(s) == 0 {
		return ""
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'A' || c > 'F') {
			return ""
		}
	}

	return s
}

type publicKeyVerifier interface {
	VerifyPublicKey(ctx context.Context, recipient string, key []byte) (string, []string, error)
}

func (s *Store) verifyPublicKey(ctx context.Context, r string, pk []byte) (string, []string, error) {
	if s.crypto == nil {
		return "", nil, backend.ErrNoCryptoBackend
	}
	if v, ok := s.crypto.(publicKeyVerifier); ok {
		return v.VerifyPublicKey(ctx, r, pk)
	}

	fp, err := s.crypto.GetFingerprint(ctx, pk)
	if err != nil {
		return "", nil, fmt.Errorf("failed to get fingerprint for %q: %w", out.Untrusted(r), err)
	}
	names, err := s.crypto.ReadNamesFromKey(ctx, pk)
	if err != nil {
		return "", nil, fmt.Errorf("failed to read names from key %q: %w", out.Untrusted(r), err)
	}

	fpNorm := strings.ToUpper(strings.TrimSpace(fp))
	if _, hasMatcher := s.crypto.(keyMatcher); !hasMatcher {
		if hexID := normalizeHexID(r); len(hexID) >= 8 && fpNorm != "" {
			if fpNorm != hexID && !strings.HasSuffix(fpNorm, hexID) {
				return "", nil, fmt.Errorf("public key fingerprint %s does not match recipient %q", fpNorm, out.Untrusted(r))
			}
		}
	}

	return fpNorm, names, nil
}

// recipientCheck checks if a recipient is already present in the keyring and up-to-date.
// It returns true if the recipient is fine and the import can be skipped. A
// key the store copy revokes is imported again, see keyFileRevoked.
//
// Stage 4 (GH-1430): When FindRecipients returns empty (key expired / unusable
// in keyring) but the fingerprint matches a key in the store's .public-keys/,
// this returns false so ImportMissingPublicKeys can re-import the fresh key.
func (s *Store) recipientCheck(ctx context.Context, r string) bool {
	if s.crypto == nil {
		return true
	}
	if err := validatePublicKeyFilename(r); err != nil {
		return true
	}

	// check if this recipient is missing
	// we could list all keys outside the loop and just do the lookup here
	// but this way we ensure to use the exact same lookup logic as
	// gpg does on encryption
	kl, err := s.crypto.FindRecipients(ctx, r)
	if err != nil {
		// this is expected if we don't have the key
		debug.Log("Failed to get public key for %s: %s", r, err)
	}

	if len(kl) > 0 { //nolint:nestif
		debug.Log("Keyring contains %d public keys for %s", len(kl), r)
		if !IsPubkeyUpdate(ctx) {
			return !s.keyFileRevoked(ctx, r)
		}
		ex, ok := s.crypto.(keyExporter)
		if !ok {
			return true
		}
		pk, err := ex.ExportPublicKey(ctx, r)
		if err != nil {
			return true
		}
		pk2, err2 := s.getPublicKey(ctx, r)
		if err2 != nil {
			return true
		}
		if bytes.Equal(pk, pk2) {
			return true
		}
	} else {
		// Key not found in keyring (may be expired/unusable). Try to
		// look it up by fingerprint from the .public-keys/ copy.
		pk, err := s.getPublicKey(ctx, r)
		if err != nil {
			debug.Log("failed to get public key for %s: %s", r, err)

			return true
		}
		fp, _, err := s.verifyPublicKey(ctx, r, pk)
		if err != nil {
			debug.Log("failed to verify public key for %s: %s", r, err)

			return true
		}
		kl, err = s.crypto.FindRecipients(ctx, fp)
		if err != nil {
			debug.Log("failed to find recipients for %s: %s", fp, err)
		}

		if len(kl) > 0 {
			// Stage 4 (GH-1430): key found by fingerprint but
			// FindRecipients on the original ID returned empty
			// (e.g. expired). Re-import so the keyring gets the
			// fresh copy from .public-keys/.
			debug.Log("key %s with fingerprint %s found in keyring but original ID not usable (expired?); will re-import", r, fp)

			return false
		}
	}

	return false
}

type revocationReader interface {
	KeyRevoked(ctx context.Context, key []byte) (bool, error)
}

// keyFileRevoked reports whether the key file the store holds for r carries a
// revocation. The keyring copy has to learn about it, or gopass keeps
// encrypting to a key its owner gave up.
func (s *Store) keyFileRevoked(ctx context.Context, r string) bool {
	rr, ok := s.crypto.(revocationReader)
	if !ok {
		return false
	}

	pk, err := s.getPublicKey(ctx, r)
	if err != nil {
		return false
	}

	revoked, err := rr.KeyRevoked(ctx, pk)
	if err != nil {
		debug.Log("failed to read the key file for %s: %s", r, err)

		return false
	}

	return revoked
}

// ImportMissingPublicKeys will try to import any missing public keys from the
// .public-keys folder in the password store.
func (s *Store) ImportMissingPublicKeys(ctx context.Context, newrs ...string) error {
	if s.crypto == nil {
		return backend.ErrNoCryptoBackend
	}

	// only import public keys for backends that manage a separate keyring
	if !s.crypto.NeedsPublicKeyImport() {
		debug.Log("not importing public keys for %s (not needed by this backend)", s.crypto.Name())

		return nil
	}

	rs, err := s.GetRecipients(ctx, "")
	if err != nil {
		return fmt.Errorf("failed to get recipients: %w", err)
	}

	im, canImport := s.crypto.(keyImporter)

	ids := append(rs.IDs(), newrs...)
	for _, r := range ids {
		debug.Log("Checking recipients %s ...", r)
		if err := validatePublicKeyFilename(r); err != nil {
			out.Errorf(ctx, "Refusing invalid recipient identifier %q: %s", out.Untrusted(r), err)

			continue
		}
		if s.recipientCheck(ctx, r) {
			continue
		}

		pk, err := s.getPublicKey(ctx, r)
		if err != nil {
			out.Errorf(ctx, "Failed to read public key %s: %s", out.Untrusted(r), out.Untrusted(err.Error()))

			continue
		}

		// verify key blob (single public key, no secret key, fingerprint/identity matches r)
		fp, names, err := s.verifyPublicKey(ctx, r, pk)
		if err != nil {
			out.Errorf(ctx, "Refusing public key %s: %s", out.Untrusted(r), out.Untrusted(err.Error()))

			continue
		}

		// ensure the key file matches r and does not add a second key for a short ID / email
		if err := s.checkKeyFile(ctx, r, pk); err != nil {
			out.Errorf(ctx, "Refusing public key %s: %s", out.Untrusted(r), out.Untrusted(err.Error()))

			continue
		}

		safeNames := make([]string, len(names))
		for i, n := range names {
			safeNames[i] = out.Untrusted(n).String()
		}
		displayKey := out.Untrusted(r).String()
		if fp != "" && !strings.EqualFold(r, fp) {
			displayKey = fmt.Sprintf("%s (fingerprint %s)", out.Untrusted(r), fp)
		}

		// Require user confirmation before importing untrusted key material
		// unless core.autoimport is explicitly enabled in user config.
		// Fail closed if no import callback is registered.
		if !config.UserBool(ctx, "core.autoimport") {
			if s.importCallback == nil {
				debug.Log("Refusing to import public key %q: no import callback configured and core.autoimport is false", r)
				out.Warningf(ctx, "Refusing to auto-import public key %q without interactive confirmation", displayKey)

				continue
			}
			if !s.importCallback(ctx, displayKey, safeNames) {
				continue
			}
		}

		debug.Log("Public Key %s not found in keyring, importing", r)

		if !canImport {
			debug.Log("importing public keys not supported by %T", s.crypto)

			continue
		}

		if err := im.ImportPublicKey(ctx, pk); err != nil {
			out.Errorf(ctx, "Failed to import public key for %s: %s", out.Untrusted(r), out.Untrusted(err.Error()))

			continue
		}

		// Stage 4 (GH-1430): distinguish fresh import from update.
		// If the key was already in the keyring (FindRecipients returned
		// empty but fingerprint matched — expired), say "updated".
		kl, _ := s.crypto.FindRecipients(ctx, r)
		if len(kl) == 0 {
			out.Printf(ctx, "Imported public key for %s into Keyring", out.Untrusted(r))
		} else {
			out.Printf(ctx, "Updated public key for %s in Keyring", out.Untrusted(r))
		}
	}

	return nil
}

// describeKeyFile returns r together with the fingerprint of the key the
// store holds for it.
func (s *Store) describeKeyFile(ctx context.Context, r string) string {
	pk, err := s.getPublicKey(ctx, r)
	if err != nil {
		return r
	}

	fp, err := s.crypto.GetFingerprint(ctx, pk)
	if err != nil || fp == "" || strings.EqualFold(fp, r) {
		return r
	}

	return fmt.Sprintf("%s, fingerprint %s", r, fp)
}

// export an ASCII armored public key.
func (s *Store) exportPublicKey(ctx context.Context, exp keyExporter, r string) (string, error) {
	filename, err := publicKeyPath(keyDir, r)
	if err != nil {
		return "", err
	}

	// do not overwrite existing keys, unless forced
	if !IsPubkeyUpdate(ctx) && s.storage.Exists(ctx, filename) {
		debug.Log("leaving existing key for %s at %s alone", r, filename)

		return "", nil
	}

	pk, err := exp.ExportPublicKey(ctx, r)
	if err != nil {
		return "", fmt.Errorf("failed to export public key: %w", err)
	}

	// ECC keys are at least 700 byte, RSA should be a lot bigger
	if len(pk) < 32 {
		return "", fmt.Errorf("exported key too small")
	}

	if err := s.storage.Set(ctx, filename, pk); err != nil {
		if !errors.Is(err, store.ErrMeaninglessWrite) {
			return "", fmt.Errorf("failed to write exported public key to store: %w", err)
		}
		debug.Log("No need to write exported public key %s: already stored", r)
	}

	debug.Log("exported public keys for %s to %s", r, filename)

	return filename, nil
}

type keyImporter interface {
	ImportPublicKey(ctx context.Context, key []byte) error
}
type keyExporter interface {
	ExportPublicKey(ctx context.Context, id string) ([]byte, error)
}

func (s *Store) getPublicKey(ctx context.Context, r string) ([]byte, error) {
	for _, kd := range []string{keyDir, oldKeyDir} {
		filename, err := publicKeyPath(kd, r)
		if err != nil {
			return nil, err
		}
		if !s.storage.Exists(ctx, filename) {
			debug.Log("Public Key %s not found at %s", r, filename)

			continue
		}
		pk, err := s.storage.Get(ctx, filename)

		return pk, err
	}

	return nil, fmt.Errorf("public key not found in store")
}

// import an public key into the default keyring.
func (s *Store) importPublicKey(ctx context.Context, r string) error {
	im, ok := s.crypto.(keyImporter)
	if !ok {
		debug.Log("importing public keys not supported by %T", s.crypto)

		return nil
	}

	pk, err := s.getPublicKey(ctx, r)
	if err != nil {
		return err
	}

	if _, _, err := s.verifyPublicKey(ctx, r, pk); err != nil {
		return err
	}

	if err := s.checkKeyFile(ctx, r, pk); err != nil {
		return err
	}

	return im.ImportPublicKey(ctx, pk)
}

type keyMatcher interface {
	KeyMatches(ctx context.Context, key []byte, id string) (bool, error)
}

// checkKeyFile returns an error unless pk, the key file the store holds for
// the recipient r, may be imported for r. The file name alone proves nothing:
// the key in it must be one that r selects. If r is a name, an email or a
// short key ID, several keys can match it, so the file must not add a second
// key next to one the keyring already holds for r.
func (s *Store) checkKeyFile(ctx context.Context, r string, pk []byte) error {
	km, ok := s.crypto.(keyMatcher)
	if !ok {
		return nil
	}

	match, err := km.KeyMatches(ctx, pk, r)
	if err != nil {
		return err
	}
	if !match {
		return fmt.Errorf("the key the store holds for %q is a different key", r)
	}

	if isLongKeyID(r) || s.crypto.Fingerprint(ctx, r) == "" {
		return nil
	}

	fp, err := s.crypto.GetFingerprint(ctx, pk)
	if err != nil {
		return err
	}
	if s.crypto.Fingerprint(ctx, fp) == "" {
		return fmt.Errorf("the keyring already holds another key for %q. If you trust the key %s from the store as well, import it with gpg", r, fp)
	}

	return nil
}

// isLongKeyID reports whether id is a key ID or fingerprint of at least 16 hex
// digits, which names one key.
func isLongKeyID(id string) bool {
	id = strings.TrimSuffix(strings.TrimSpace(id), "!")
	id = strings.TrimPrefix(strings.TrimPrefix(id, "0x"), "0X")
	if len(id) < 16 {
		return false
	}

	for _, c := range id {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}

	return true
}

// isFingerprint reports whether id is a full key fingerprint. A trailing "!",
// which makes gpg use exactly that key, is allowed.
func isFingerprint(id string) bool {
	hex := strings.TrimSuffix(strings.TrimSpace(id), "!")
	hex = strings.TrimPrefix(strings.TrimPrefix(hex, "0x"), "0X")

	return isLongKeyID(id) && (len(hex) == 40 || len(hex) == 64)
}

type locker interface {
	Lock()
}

// Lock clears the credential caches of all supported backends.
func (s *Store) Lock() error {
	f, ok := s.crypto.(locker)
	if !ok {
		debug.Log("locking not supported by %T in %q", s.crypto, s.alias)
	}

	if f == nil {
		debug.Log("backend %q invalid", s.alias)

		return nil
	}

	f.Lock()
	debug.Log("locked backend %T for %q", s.crypto, s.alias)

	return nil
}

// UnlockStatus reports the non-interactive passphrase requirement and unlock
// state of this store's crypto backend.
func (s *Store) UnlockStatus(ctx context.Context) (backend.UnlockStatus, error) {
	if s == nil || s.crypto == nil {
		return backend.UnlockStatus{Unlocked: true}, nil
	}

	if p, ok := s.crypto.(backend.UnlockStatusProvider); ok {
		return p.UnlockStatus(ctx)
	}

	name := strings.ToLower(strings.TrimSpace(s.crypto.Name()))

	return backend.UnlockStatus{
		Backend:         name,
		NeedsPassphrase: false,
		Unlocked:        true,
	}, nil
}

// Unlock attempts to unlock this store's crypto backend using passphrase
// without falling back to any interactive prompt.
func (s *Store) Unlock(ctx context.Context, passphrase []byte) error {
	if s == nil || s.crypto == nil {
		return nil
	}

	u, ok := s.crypto.(backend.PassphraseUnlocker)
	if !ok {
		return nil
	}

	return u.UnlockWithPassphrase(ctx, passphrase)
}
