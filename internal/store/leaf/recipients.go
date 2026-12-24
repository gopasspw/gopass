package leaf

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/recipients"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/set"
	"github.com/gopasspw/gopass/pkg/termio"
)

const (
	keyDir    = ".public-keys"
	oldKeyDir = ".gpg-keys"
)

// ErrInvalidHash indicates an outdated value of `recipients.hash`.
var ErrInvalidHash = fmt.Errorf("recipients.hash invalid")

// ErrAmbiguousRecipient indicates a recipient ID that more than one key matches.
var ErrAmbiguousRecipient = fmt.Errorf("ambiguous recipient")

// InvalidRecipientsError is a custom error type that contains a
// list of invalid recipients with their check failures.
type InvalidRecipientsError struct {
	Invalid map[string]error
}

func (e InvalidRecipientsError) Error() string {
	var sb strings.Builder

	sb.WriteString("Invalid Recipients: ")
	for _, k := range set.SortedKeys(e.Invalid) {
		sb.WriteString(k)
		sb.WriteString(": ")
		sb.WriteString(e.Invalid[k].Error())
		sb.WriteString(", ")
	}

	return sb.String()
}

// IsError returns true if this multi error contains any underlying errors.
func (e InvalidRecipientsError) IsError() bool {
	return len(e.Invalid) > 0
}

// Recipients returns the list of recipients of this store.
func (s *Store) Recipients(ctx context.Context) []string {
	rs, err := s.GetRecipients(ctx, "")
	if err != nil {
		out.Errorf(ctx, "Failed to read recipient list: %s", err)
		out.Notice(ctx, "Please review the recipients list and confirm any changes with 'gopass recipients ack'")
	}

	return rs.IDs()
}

// RecipientsTree returns a mapping of secrets to recipients.
// Note: Usually that is one set of recipients per store, but we
// offer limited support of different recipients per sub-directory
// so this is why we are here.
func (s *Store) RecipientsTree(ctx context.Context) map[string][]string {
	idfs := s.idFiles(ctx)
	res := make(map[string][]string, len(idfs))

	root := s.Recipients(ctx)
	res[""] = root
	for _, idf := range idfs {
		if isRootIDFile(idf) {
			continue
		}
		srs, err := s.getRecipients(ctx, idf)
		if err != nil {
			out.Errorf(ctx, "Failed to read recipient list for %s: %s", out.Untrusted(idf), err)
			if errors.Is(err, ErrInvalidHash) {
				out.Notice(ctx, "Please review the recipients list and confirm any changes with 'gopass recipients ack'")
			}

			continue
		}
		if slices.Equal(root, srs.IDs()) {
			debug.Log("root recipients equal secret recipients from %s", idf)

			continue
		}
		dir := filepath.Dir(idf)
		debug.Log("adding recipients %+v for %s", srs, dir)
		res[dir] = srs.IDs()
	}

	return res
}

// AllRecipients returns a list of all recipients of this store,
// including all sub-stores.
func (s *Store) AllRecipients(ctx context.Context) *recipients.Recipients {
	rs := recipients.New()
	for _, recs := range s.RecipientsTree(ctx) {
		for _, r := range recs {
			rs.Add(r)
		}
	}

	return rs
}

// JoinTeam is the unified join/clone post-processing step. It imports all
// recipient keys that are already in .public-keys/, checks whether the
// current user can decrypt the store, and — if not — exports only the
// user's own public key additively (never removing other recipients).
//
// Returns a boolean indicating whether the user's key was newly exported.
func (s *Store) JoinTeam(ctx context.Context) (bool, error) {
	if s.crypto == nil {
		return false, backend.ErrNoCryptoBackend
	}

	// 1. Import every recipient key that the store already ships.
	if err := s.ImportMissingPublicKeys(ctx); err != nil {
		return false, fmt.Errorf("failed to import missing public keys: %w", err)
	}

	// 2. Can we decrypt?
	if s.hasDecryptionKey(ctx) {
		debug.Log("JoinTeam: user can already decrypt this store")

		return false, nil
	}

	// 3. No access yet: export ONLY our own key, additively.
	if err := s.checkReadOnly(ctx); err != nil {
		return false, err
	}
	ourIDs, err := s.crypto.FindIdentities(ctx)
	if err != nil || len(ourIDs) == 0 {
		return false, fmt.Errorf("cannot find own encryption keys: %w", err)
	}

	ourID := ourIDs[0]
	debug.Log("JoinTeam: exporting our own key %q to .public-keys/", ourID)

	// Write our public key to .public-keys/<ourID> if it does not exist.
	exp, ok := s.crypto.(keyExporter)
	if !ok {
		return false, fmt.Errorf("crypto backend %T cannot export public keys", s.crypto)
	}

	pubKeyPath, err := s.exportPublicKey(ctx, exp, ourID)
	if err != nil {
		return false, fmt.Errorf("failed to export own public key: %w", err)
	}

	// Stage the new key file in git.
	if pubKeyPath == "" {
		if p, pErr := publicKeyPath(keyDir, ourID); pErr == nil {
			pubKeyPath = p
		}
	}
	if pubKeyPath != "" {
		if err := s.storage.TryAdd(ctx, pubKeyPath); err != nil {
			debug.Log("JoinTeam: failed to stage %s: %s", pubKeyPath, err)
		}
	}

	return true, nil
}

// hasDecryptionKey returns true when at least one of the local keyring's
// identities matches a recipient in the .gpg-id list.
func (s *Store) hasDecryptionKey(ctx context.Context) bool {
	if s.crypto == nil {
		return false
	}

	recp := s.Recipients(ctx)
	if len(recp) == 0 {
		return false
	}

	ids, err := s.crypto.FindIdentities(ctx, recp...)

	return err == nil && len(ids) > 0
}

// GuardPartialViewWrite ensures the operator can resolve all current
// recipients (either via the local keyring or via .public-keys/) before a
// write that regenerates the exported key set. If some recipients are
// unresolvable, it imports them from .public-keys/; if that still fails, it
// returns an error and prints actionable guidance instead of silently
// pushing a reduced set.
func (s *Store) GuardPartialViewWrite(ctx context.Context) error {
	if s.crypto == nil {
		return backend.ErrNoCryptoBackend
	}

	rs, err := s.GetRecipients(ctx, "")
	if err != nil {
		return fmt.Errorf("failed to read recipient list: %w", err)
	}

	var unresolved []string
	for _, id := range rs.IDs() {
		kl, findErr := s.crypto.FindRecipients(ctx, id)
		keyringOK := findErr == nil && len(kl) > 0

		pubkeyPath, pathErr := publicKeyPath(keyDir, id)
		pubkeyExists := pathErr == nil && s.storage.Exists(ctx, pubkeyPath)

		if !keyringOK && !pubkeyExists {
			unresolved = append(unresolved, id)

			continue
		}

		if !keyringOK && pubkeyExists {
			// Try to import from .public-keys/.
			debug.Log("GuardPartialViewWrite: importing %s from .public-keys/", id)
		}
	}

	// Try importing from .public-keys/ for all recipients not in the keyring.
	if err := s.ImportMissingPublicKeys(ctx); err != nil {
		debug.Log("GuardPartialViewWrite: ImportMissingPublicKeys failed: %s", err)
	}

	// Re-check after import.
	unresolved = unresolved[:0]
	for _, id := range rs.IDs() {
		kl, findErr := s.crypto.FindRecipients(ctx, id)
		keyringOK := findErr == nil && len(kl) > 0

		if !keyringOK {
			unresolved = append(unresolved, id)
		}
	}

	if len(unresolved) > 0 {
		return fmt.Errorf("cannot resolve all recipients locally and cannot import them from .public-keys/; "+
			"unresolved: %v. Run 'gopass sync' to fetch missing keys, or ask a team owner to add your key with 'gopass recipients add <your-key>'", unresolved)
	}

	return nil
}

// RecipientDiagnosticLevel encodes the severity of a recipient finding.
type RecipientDiagnosticLevel int

const (
	// DiagInfo is an informational note (already canonical, key is fine).
	DiagInfo RecipientDiagnosticLevel = iota
	// DiagWarning is a non-fatal issue (non-canonical ID, key only in
	// .public-keys, expired key in keyring).
	DiagWarning
	// DiagError is a critical issue (recipient unresolvable anywhere).
	DiagError
)

// String returns a one-word label for the diagnostic level.
func (l RecipientDiagnosticLevel) String() string {
	switch l {
	case DiagError:
		return "ERROR"
	case DiagWarning:
		return "WARN"
	case DiagInfo:
		return "INFO"
	}

	return "INFO"
}

// Diagnostic reason codes for RecipientDiagnostic.Code.
const (
	DiagCodeOK           = "ok"
	DiagCodeMissing      = "missing"
	DiagCodePubkeyOnly   = "pubkey_only"
	DiagCodeExpired      = "expired"
	DiagCodeRevoked      = "revoked"
	DiagCodeDisabled     = "disabled"
	DiagCodeUnusable     = "unusable"
	DiagCodeAmbiguous    = "ambiguous"
	DiagCodeNonCanonical = "non_canonical"
	DiagCodeError        = "error"
)

type publicKeyInspector interface {
	PublicKeys(ctx context.Context, needle string) (gpg.KeyList, error)
}

// RecipientDiagnostic describes a single finding about a store recipient.
type RecipientDiagnostic struct {
	Level     RecipientDiagnosticLevel
	Code      string    // machine-readable ADR A-13 diagnostic code
	Recipient string    // the ID as stored in .gpg-id
	Store     string    // mount alias (empty for root store)
	Message   string    // human-readable description
	ExpiresAt time.Time // optional key expiration timestamp when known
}

// RecipientDiagnostics is a sorted list of recipient findings.
type RecipientDiagnostics []RecipientDiagnostic

// HasErrors returns true when at least one finding is at Error level.
func (rd RecipientDiagnostics) HasErrors() bool {
	for _, d := range rd {
		if d.Level == DiagError {
			return true
		}
	}

	return false
}

// DiagnoseRecipients performs a read-only diagnostic of the recipient list
// for this store. It checks for non-canonical IDs (GH-2762), unresolvable
// recipients, key-expiry/revocation/usability/ambiguity state (ADR A-13),
// and the .public-keys/ file availability. This does not require decryption.
func (s *Store) DiagnoseRecipients(ctx context.Context) RecipientDiagnostics {
	storeLabel := s.alias
	if s.crypto == nil {
		return RecipientDiagnostics{{
			Level:   DiagError,
			Code:    DiagCodeError,
			Store:   storeLabel,
			Message: backend.ErrNoCryptoBackend.Error(),
		}}
	}

	rs, err := s.GetRecipients(ctx, "")
	if err != nil {
		return RecipientDiagnostics{{
			Level:   DiagError,
			Code:    DiagCodeError,
			Store:   storeLabel,
			Message: fmt.Sprintf("cannot read recipient list: %s", err),
		}}
	}

	inspector, _ := s.crypto.(publicKeyInspector)
	alwaysTrust := gpg.IsAlwaysTrust(ctx)
	now := time.Now().UTC()
	diags := make(RecipientDiagnostics, 0, len(rs.IDs())*2)

	for _, rawID := range rs.IDs() {
		diags = append(diags, s.diagnoseRecipient(ctx, storeLabel, rawID, inspector, alwaysTrust, now)...)
	}

	return diags
}

func (s *Store) diagnoseRecipient(ctx context.Context, storeLabel, rawID string, inspector publicKeyInspector, alwaysTrust bool, now time.Time) RecipientDiagnostics {
	var diags RecipientDiagnostics

	// 1. Check whether the ID is canonical or ambiguous.
	canon, _, canonErr := s.canonicalID(ctx, rawID)
	ambiguousReported := false
	if canonErr != nil {
		if errors.Is(canonErr, ErrAmbiguousRecipient) || errors.Is(canonErr, backend.ErrAmbiguousRecipient) {
			ambiguousReported = true
			diags = append(diags, RecipientDiagnostic{
				Level:     DiagError,
				Code:      DiagCodeAmbiguous,
				Recipient: rawID,
				Store:     storeLabel,
				Message:   canonErr.Error() + "; replace it with the fingerprint of the intended key",
			})
		} else {
			diags = append(diags, RecipientDiagnostic{
				Level:     DiagWarning,
				Code:      DiagCodeError,
				Recipient: rawID,
				Store:     storeLabel,
				Message:   canonErr.Error() + "; replace it with the fingerprint of the intended key",
			})
		}
	}
	if canon != rawID {
		diags = append(diags, RecipientDiagnostic{
			Level:     DiagWarning,
			Code:      DiagCodeNonCanonical,
			Recipient: rawID,
			Store:     storeLabel,
			Message:   fmt.Sprintf("non-canonical ID (canonical is %q); run 'gopass recipients canonicalize' to migrate", canon),
		})
	}

	// 2. Check keyring availability.
	kl, findErr := s.crypto.FindRecipients(ctx, rawID)
	if errors.Is(findErr, backend.ErrAmbiguousRecipient) || len(kl) > 1 {
		if !ambiguousReported {
			msg := fmt.Sprintf("ambiguous recipient %q matches multiple keys; replace it with the fingerprint of the intended key", out.Untrusted(rawID))
			if findErr != nil {
				msg = findErr.Error() + "; replace it with the fingerprint of the intended key"
			}
			diags = append(diags, RecipientDiagnostic{
				Level:     DiagError,
				Code:      DiagCodeAmbiguous,
				Recipient: rawID,
				Store:     storeLabel,
				Message:   msg,
			})
		}

		return diags
	}
	if ambiguousReported {
		return diags
	}

	if findErr == nil && len(kl) > 0 {
		var exp time.Time
		if inspector != nil {
			if rawKeys, inspectErr := inspector.PublicKeys(ctx, kl[0]); inspectErr == nil && len(rawKeys) > 0 {
				exp = effectiveKeyExpiry(rawKeys[0], rawID)
			}
		}
		if canon == rawID {
			diags = append(diags, RecipientDiagnostic{
				Level:     DiagInfo,
				Code:      DiagCodeOK,
				Recipient: rawID,
				Store:     storeLabel,
				Message:   "key is in local keyring",
				ExpiresAt: exp,
			})
		}

		return diags
	}

	// 3. Key is not usable in keyring; inspect raw keyring entries (ADR A-13)
	// before falling back to .public-keys/ or missing diagnostics.
	if inspector != nil {
		if rawKeys, inspectErr := inspector.PublicKeys(ctx, rawID); inspectErr == nil && len(rawKeys) > 0 {
			code, msg, exp := classifyUnusablePublicKeys(rawKeys, rawID, alwaysTrust, now)
			diags = append(diags, RecipientDiagnostic{
				Level:     DiagError,
				Code:      code,
				Recipient: rawID,
				Store:     storeLabel,
				Message:   msg,
				ExpiresAt: exp,
			})

			return diags
		}
	}

	pubkeyPath, pathErr := publicKeyPath(keyDir, rawID)
	if pathErr == nil && s.storage.Exists(ctx, pubkeyPath) {
		return append(diags, s.diagnosePubkeyOnly(ctx, storeLabel, rawID))
	}

	return append(diags, RecipientDiagnostic{
		Level:     DiagError,
		Code:      DiagCodeMissing,
		Recipient: rawID,
		Store:     storeLabel,
		Message:   "key not found in keyring and not in .public-keys/; cannot encrypt for this recipient",
	})
}

func (s *Store) diagnosePubkeyOnly(ctx context.Context, storeLabel, rawID string) RecipientDiagnostic {
	// Key not in (usable) keyring, but present in .public-keys/.
	// Check if the fingerprint matches a key in the keyring
	// (expiry / staleness detection, ADR A-13 R-4).
	pk, pkErr := s.getPublicKey(ctx, rawID)
	code := DiagCodePubkeyOnly
	expiredMsg := "key only available via .public-keys/ (not in local keyring); run 'gopass sync' to import it"
	if pkErr == nil && len(pk) > 0 {
		fp, fpErr := s.crypto.GetFingerprint(ctx, pk)
		if fpErr == nil && fp != "" {
			fpKL, fpFindErr := s.crypto.FindRecipients(ctx, fp)
			if fpFindErr == nil && len(fpKL) > 0 {
				// Key is in keyring by fingerprint but not
				// usable by direct ID lookup — expired.
				code = DiagCodeExpired
				expiredMsg = "key in keyring appears expired or unusable; run 'gopass recipients update' to refresh it in the store, then run 'gopass sync'"
			}
		}
	}

	return RecipientDiagnostic{
		Level:     DiagWarning,
		Code:      code,
		Recipient: rawID,
		Store:     storeLabel,
		Message:   expiredMsg,
	}
}

func classifyUnusablePublicKeys(kl gpg.KeyList, rawID string, alwaysTrust bool, now time.Time) (string, string, time.Time) {
	if strings.HasSuffix(rawID, "!") {
		for _, k := range kl {
			if sk, ok := k.MatchSubKey(rawID); ok {
				if code, msg, exp, bad := classifyPrimaryKeyFailure(k, now); bad {
					return code, msg, exp
				}

				return classifySubKeyFailure(sk, alwaysTrust, now)
			}
		}
	}

	for _, k := range kl {
		if code, msg, exp, bad := classifyPrimaryKeyFailure(k, now); bad {
			return code, msg, exp
		}
		if !k.Caps.Encrypt {
			return classifySubKeysWithoutEncryption(k, now)
		}
		if !alwaysTrust && k.Validity != "m" && k.Validity != "f" && k.Validity != "u" {
			return DiagCodeUnusable, "key in keyring is not trusted (gpg.always-trust is false); cannot encrypt for this recipient", k.ExpirationDate
		}
	}

	return DiagCodeUnusable, "key in keyring is unusable; cannot encrypt for this recipient", time.Time{}
}

func classifyPrimaryKeyFailure(k gpg.Key, now time.Time) (string, string, time.Time, bool) {
	switch {
	case k.Validity == "r":
		return DiagCodeRevoked, "key in keyring is revoked; cannot encrypt for this recipient", k.ExpirationDate, true
	case k.Validity == "e" || (!k.ExpirationDate.IsZero() && k.ExpirationDate.Before(now)):
		return DiagCodeExpired, "key in keyring is expired; cannot encrypt for this recipient", k.ExpirationDate, true
	case k.Validity == "d" || k.Caps.Deactivated:
		return DiagCodeDisabled, "key in keyring is disabled; cannot encrypt for this recipient", k.ExpirationDate, true
	case k.Validity == "i":
		return DiagCodeUnusable, "key in keyring is invalid; cannot encrypt for this recipient", k.ExpirationDate, true
	default:
		return "", "", time.Time{}, false
	}
}

func classifySubKeyFailure(sk gpg.SubKey, alwaysTrust bool, now time.Time) (string, string, time.Time) {
	switch {
	case sk.Validity == "r":
		return DiagCodeRevoked, "forced subkey in keyring is revoked; cannot encrypt for this recipient", sk.ExpirationDate
	case sk.Validity == "e" || (!sk.ExpirationDate.IsZero() && sk.ExpirationDate.Before(now)):
		return DiagCodeExpired, "forced subkey in keyring is expired; cannot encrypt for this recipient", sk.ExpirationDate
	case sk.Validity == "d" || sk.Caps.Deactivated:
		return DiagCodeDisabled, "forced subkey in keyring is disabled; cannot encrypt for this recipient", sk.ExpirationDate
	case !sk.Caps.Encrypt:
		return DiagCodeUnusable, "forced subkey in keyring has no encryption capability; cannot encrypt for this recipient", sk.ExpirationDate
	case sk.Validity == "i":
		return DiagCodeUnusable, "forced subkey in keyring is invalid; cannot encrypt for this recipient", sk.ExpirationDate
	case !alwaysTrust && sk.Validity != "m" && sk.Validity != "f" && sk.Validity != "u":
		return DiagCodeUnusable, "forced subkey in keyring is not trusted (gpg.always-trust is false); cannot encrypt for this recipient", sk.ExpirationDate
	default:
		return DiagCodeUnusable, "forced subkey in keyring is unusable; cannot encrypt for this recipient", sk.ExpirationDate
	}
}

func classifySubKeysWithoutEncryption(k gpg.Key, now time.Time) (string, string, time.Time) {
	var (
		hasRevoked  bool
		hasDisabled bool
		expiredAt   time.Time
	)
	for _, sk := range k.SubKeyList {
		if !sk.Caps.Encrypt {
			continue
		}
		switch {
		case sk.Validity == "r":
			hasRevoked = true
		case sk.Validity == "e" || (!sk.ExpirationDate.IsZero() && sk.ExpirationDate.Before(now)):
			if expiredAt.IsZero() || sk.ExpirationDate.After(expiredAt) {
				expiredAt = sk.ExpirationDate
			}
		case sk.Validity == "d" || sk.Caps.Deactivated:
			hasDisabled = true
		}
	}

	switch {
	case !expiredAt.IsZero():
		return DiagCodeExpired, "encryption subkey in keyring is expired; cannot encrypt for this recipient", expiredAt
	case hasRevoked:
		return DiagCodeRevoked, "encryption subkey in keyring is revoked; cannot encrypt for this recipient", time.Time{}
	case hasDisabled:
		return DiagCodeDisabled, "encryption subkey in keyring is disabled; cannot encrypt for this recipient", time.Time{}
	default:
		return DiagCodeUnusable, "key in keyring has no usable encryption capability; cannot encrypt for this recipient", k.ExpirationDate
	}
}

func effectiveKeyExpiry(k gpg.Key, rawID string) time.Time {
	if strings.HasSuffix(rawID, "!") {
		if sk, ok := k.MatchSubKey(rawID); ok && !sk.ExpirationDate.IsZero() {
			return sk.ExpirationDate
		}
	}

	return k.ExpirationDate
}

// CheckRecipients makes sure all existing recipients across root and
// subdirectory recipient files are valid and match their pinned hashes.
func (s *Store) CheckRecipients(ctx context.Context) error {
	if s.crypto == nil {
		return backend.ErrNoCryptoBackend
	}

	idfs := s.idFiles(ctx)
	rootIDF := s.idFile(ctx, "")
	if !slices.Contains(idfs, rootIDF) {
		idfs = append([]string{rootIDF}, idfs...)
	}

	er := InvalidRecipientsError{
		Invalid: make(map[string]error, 4),
	}
	checked := make(map[string]bool)
	for _, idf := range idfs {
		rs, err := s.getRecipients(ctx, idf)
		if err != nil {
			return fmt.Errorf("failed to read recipient list %q: %w", idf, err)
		}

		for _, k := range rs.IDs() {
			if checked[k] {
				continue
			}
			checked[k] = true

			validKeys, err := s.crypto.FindRecipients(ctx, k)
			if err != nil {
				debug.Log("no GPG key info (unexpected) for %s: %s", k, err)
				er.Invalid[k] = err

				continue
			}

			if len(validKeys) < 1 {
				debug.Log("no valid keys (expired?) for %s", k)
				er.Invalid[k] = fmt.Errorf("no valid keys (expired?)")

				continue
			}

			debug.Log("valid keys found for %s", k)
		}
	}

	if er.IsError() {
		return er
	}

	return nil
}

// canonicalizeRecipient resolves a raw recipient identifier (email, short key
// ID, or fingerprint) to its canonical form (full fingerprint) by querying
// the crypto backend. The canonical form is stored in .gpg-id and used as the
// .public-keys/ filename so that both are always consistent (GH-2762).
//
// Resolution order:
//  1. crypto.FindRecipients — if exactly one key matches, use its fingerprint.
//  2. .public-keys/ store copy — verify the key blob against id and return its
//     fingerprint with fromStoreKey=true so mutating callers can confirm it.
//  3. Fall back to the input unchanged so that the plain test backend and
//     --force operations continue to work.
//
// If multiple keys match, it returns id and an error that wraps both
// ErrAmbiguousRecipient and backend.ErrAmbiguousRecipient.
// An ID that names a set of keys, see backend.NamesKeySet, is returned as is.
func (s *Store) canonicalizeRecipient(ctx context.Context, id string) (string, bool, error) {
	if s.crypto == nil {
		return "", false, backend.ErrNoCryptoBackend
	}
	if backend.NamesKeySet(s.crypto, id) {
		return id, false, nil
	}

	kl, err := s.crypto.FindRecipients(ctx, id)
	if err != nil {
		if errors.Is(err, backend.ErrAmbiguousRecipient) {
			return id, false, fmt.Errorf("%w: %w", ErrAmbiguousRecipient, err)
		}
		debug.Log("canonicalizeRecipient: FindRecipients(%q) error: %s", id, err)
	}

	switch len(kl) {
	case 1:
		debug.Log("canonicalizeRecipient: %q -> %q", id, kl[0])

		return kl[0], false, nil
	case 0:
		// Key not in local keyring; try to read and verify the fingerprint
		// from the .public-keys/ copy inside the store.
		pk, err := s.getPublicKey(ctx, id)
		if err != nil {
			debug.Log("canonicalizeRecipient: no .public-keys entry for %q, using as-is", id)

			return id, false, nil
		}

		fp, _, err := s.verifyPublicKey(ctx, id, pk)
		if err != nil || fp == "" {
			debug.Log("canonicalizeRecipient: verifyPublicKey(%q) error or empty: %v, using as-is", id, err)

			// If the key blob itself is mismatched against id, surface the mismatch.
			if km, ok := s.crypto.(keyMatcher); ok {
				if match, matchErr := km.KeyMatches(ctx, pk, id); matchErr != nil || !match {
					return id, false, fmt.Errorf("the key the store holds for %q is a different key", out.Untrusted(id))
				}
			}

			return id, false, nil
		}

		// The file name alone does not make the key in it the key of id.
		if km, ok := s.crypto.(keyMatcher); ok {
			if match, err := km.KeyMatches(ctx, pk, id); err != nil || !match {
				return id, false, fmt.Errorf("the key the store holds for %q is a different key (%s)", out.Untrusted(id), fp)
			}
		}

		debug.Log("canonicalizeRecipient: %q -> %q (via .public-keys/)", id, fp)

		return fp, true, nil
	default:
		return id, false, fmt.Errorf("%w: %q matches %d keys (%s): %w", ErrAmbiguousRecipient, out.Untrusted(id), len(kl), strings.Join(kl, ", "), backend.ErrAmbiguousRecipient)
	}
}

// canonicalID is canonicalizeRecipient for an ID the store already lists. A
// full fingerprint stays as it is: no shorter form names the key as exactly.
func (s *Store) canonicalID(ctx context.Context, id string) (string, bool, error) {
	if isFingerprint(id) {
		return id, false, nil
	}

	return s.canonicalizeRecipient(ctx, id)
}

// AddRecipient adds a new recipient to the list.
func (s *Store) AddRecipient(ctx context.Context, id string) error {
	if s.crypto == nil {
		return backend.ErrNoCryptoBackend
	}
	if err := s.checkReadOnly(ctx); err != nil {
		return err
	}

	// Resolve the user-supplied identifier to its canonical form (full
	// fingerprint) before storing it. This ensures that the .gpg-id entry
	// and the .public-keys/<id> filename always match and are unambiguous.
	// See GH-2762.
	canonID, fromStoreKey, err := s.canonicalizeRecipient(ctx, id)
	if err != nil {
		return fmt.Errorf("%w. Use the fingerprint of the key to add", err)
	}
	if fromStoreKey && canonID != id {
		if !termio.AskForConfirmation(ctx, fmt.Sprintf("Resolved %q to fingerprint %s from store .public-keys/. Do you want to trust this fingerprint?", out.Untrusted(id), canonID)) {
			return fmt.Errorf("aborted adopting untrusted .public-keys/ fingerprint for %q", out.Untrusted(id))
		}
	}
	if canonID != id {
		out.Printf(ctx, "Resolved %q to canonical key ID %q", out.Untrusted(id), canonID)
	}

	rs, err := s.GetRecipients(ctx, "")
	if err != nil {
		return fmt.Errorf("failed to read recipient list: %w", err)
	}

	debug.Log("new recipient: %q (canonical: %q) - existing: %+v", id, canonID, rs)

	idAlreadyInStore := rs.Has(canonID)
	if idAlreadyInStore {
		if !termio.AskForConfirmation(ctx, fmt.Sprintf("key %q already in store. Do you want to re-encrypt with public key? This is useful if you changed your public key (e.g. added subkeys).", canonID)) {
			return nil
		}

		s.refreshExportedPublicKey(ctx, canonID)
	} else {
		if !rs.Add(canonID) {
			return fmt.Errorf("invalid recipient %q", id)
		}

		if err := s.saveRecipients(ctx, rs, "Add Recipient "+canonID); err != nil {
			return fmt.Errorf("failed to save recipients: %w", err)
		}
	}

	out.Printf(ctx, "Reencrypting existing secrets. This may take some time ...")

	commitMsg := "Recipient " + canonID
	if idAlreadyInStore {
		commitMsg = "Re-encrypt Store for " + commitMsg
	} else {
		commitMsg = "Add " + commitMsg
	}

	return s.reencrypt(ctxutil.WithCommitMessage(ctx, commitMsg))
}

func (s *Store) refreshExportedPublicKey(ctx context.Context, canonID string) {
	cfg, _ := config.FromContext(ctx)
	if !config.AsBool(cfg.GetM(s.alias, "core.exportkeys")) {
		return
	}

	exp, ok := s.crypto.(keyExporter)
	if !ok {
		return
	}

	path, err := s.exportPublicKey(WithPubkeyUpdate(ctx, true), exp, canonID)
	if err != nil {
		out.Warningf(ctx, "Failed to update exported public key for %q: %s", canonID, err)

		return
	}
	if path == "" {
		return
	}

	if err := s.storage.TryAdd(ctx, path); err != nil {
		debug.Log("AddRecipient: failed to stage %s: %s", path, err)
	}
}

// SaveRecipients persists the current recipients on disk. Setting ack to true
// will acknowledge an invalid hash and update local hash pins for all ID files
// in this store.
func (s *Store) SaveRecipients(ctx context.Context, ack bool) error {
	if s.crypto == nil {
		return backend.ErrNoCryptoBackend
	}

	if ack {
		return s.AckRecipients(ctx)
	}

	if err := s.checkReadOnly(ctx); err != nil {
		return err
	}

	rs, err := s.GetRecipients(ctx, "")
	if err != nil {
		return fmt.Errorf("failed to get recipients: %w", err)
	}

	return s.saveRecipients(ctx, rs, "Save Recipients")
}

// MigrateAgeToPQC atomically replaces an age store's root recipients with the
// provided post-quantum age recipients (age1pq1... / age1tagpq1...) and
// re-encrypts all secrets in the store.
//
// Because filippo.io/age forbids mixing post-quantum and classical recipients
// in the same file, incremental AddRecipient/RemoveRecipient cannot transition
// a classical store to post-quantum. This method validates all target
// recipients, runs an in-memory encrypt+decrypt round-trip probe and checks that
// every existing secret can be decrypted before mutating any file on disk,
// updates .age-recipients and its v2 pin, and re-encrypts the store (rolling
// back .age-recipients if re-encryption fails). The result is pushed once, at
// the end, so a failing remote cannot interrupt the migration half way.
func (s *Store) MigrateAgeToPQC(ctx context.Context, newRecipients []string) error {
	if s.crypto == nil {
		return backend.ErrNoCryptoBackend
	}
	if s.crypto.Name() != "age" {
		return fmt.Errorf("post-quantum recipient migration is only supported for age stores (this store uses %q): %w", s.crypto.Name(), backend.ErrNotSupported)
	}
	if err := s.checkReadOnly(ctx); err != nil {
		return err
	}

	oldRs, err := s.GetRecipients(ctx, "")
	if err != nil {
		return fmt.Errorf("failed to read current recipient list: %w", err)
	}

	cleanRecps := make([]string, 0, len(newRecipients))
	seen := make(map[string]struct{}, len(newRecipients))
	for _, raw := range newRecipients {
		r := strings.TrimSpace(raw)
		if r == "" {
			continue
		}
		if !isPostQuantumAgeRecipient(r) {
			return fmt.Errorf("recipient %q is not a post-quantum age recipient (expected age1pq1... or age1tagpq1...)", out.Untrusted(r))
		}
		if _, dup := seen[r]; dup {
			continue
		}
		found, findErr := s.crypto.FindRecipients(ctx, r)
		if findErr != nil || len(found) == 0 {
			return fmt.Errorf("invalid post-quantum age recipient %q", out.Untrusted(r))
		}
		seen[r] = struct{}{}
		cleanRecps = append(cleanRecps, found[0])
	}
	if len(cleanRecps) == 0 {
		return fmt.Errorf("at least one post-quantum age recipient is required")
	}

	// Pre-flight probe: prove we can encrypt to all target PQ recipients and
	// (unless --force) decrypt the probe back with a local identity BEFORE
	// modifying .age-recipients on disk.
	const probePayload = "gopass-pqc-migration-probe"
	probeCT, err := s.crypto.Encrypt(ctx, []byte(probePayload), cleanRecps)
	if err != nil {
		return fmt.Errorf("pre-flight post-quantum encryption probe failed: %w", err)
	}
	if !ctxutil.IsForce(ctx) {
		probePT, err := s.crypto.Decrypt(ctx, probeCT)
		if err != nil {
			return fmt.Errorf("pre-flight post-quantum decryption probe failed (ensure your new post-quantum identity is in your age keyring): %w", err)
		}
		if string(probePT) != probePayload {
			return fmt.Errorf("pre-flight post-quantum decryption probe returned unexpected plaintext")
		}
	}

	newRs := recipients.New()
	for _, r := range cleanRecps {
		newRs.Add(r)
	}

	// An entry that cannot be decrypted would fail the re-encryption after the
	// others have been written for the new recipients only.
	out.Printf(ctx, "Checking that all existing secrets can be decrypted ...")
	if err := s.checkAllDecrypt(ctx); err != nil {
		return fmt.Errorf("refusing to migrate, nothing was changed: %w", err)
	}

	// Stay offline until both the recipients and the secrets are updated.
	pushCtx := ctx
	ctx = ctxutil.WithNoNetwork(ctx, true)

	if err := s.saveRecipients(ctx, newRs, "Migrate age recipients to post-quantum hybrid"); err != nil {
		return fmt.Errorf("failed to save post-quantum recipients: %w", err)
	}

	out.Printf(ctx, "Reencrypting existing secrets for post-quantum age recipients. This may take some time ...")
	if err := s.reencrypt(ctxutil.WithCommitMessage(ctx, "Re-encrypt store for post-quantum age recipients")); err != nil {
		// Best-effort rollback of .age-recipients and pin so the store is not
		// left with recipients that do not match partially re-encrypted entries.
		if rbErr := s.saveRecipients(ctx, oldRs, "Rollback failed post-quantum migration"); rbErr != nil {
			debug.Log("MigrateAgeToPQC: failed to rollback recipients file: %s", rbErr)
		}

		return fmt.Errorf("failed to re-encrypt store for post-quantum recipients (previous recipients restored): %w", err)
	}

	// The local store is fully migrated here, so a failed push is not a failed migration.
	if err := s.reencryptGitPush(pushCtx); err != nil {
		out.Warningf(ctx, "The store was migrated, but the changes were not pushed. Run 'gopass sync' to push them: %s", out.UntrustedText(err.Error()))
	}

	return nil
}

// checkAllDecrypt returns an error naming every entry that cannot be decrypted.
func (s *Store) checkAllDecrypt(ctx context.Context) error {
	entries, err := s.List(ctx, "")
	if err != nil {
		return fmt.Errorf("failed to list store: %w", err)
	}

	var errs []error
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.alias != "" {
			e = strings.TrimPrefix(e, s.alias+Sep)
		}
		if _, err := s.getPlaintext(ctx, e); err != nil {
			errs = append(errs, fmt.Errorf("failed to read %s: %w", out.Untrusted(e), err))
		}
	}

	return errors.Join(errs...)
}

func isPostQuantumAgeRecipient(r string) bool {
	trimmed := strings.TrimSpace(r)

	return strings.HasPrefix(trimmed, "age1pq1") || strings.HasPrefix(trimmed, "age1tagpq1")
}

// SetRecipients will update the stored recipients.
func (s *Store) SetRecipients(ctx context.Context, rs *recipients.Recipients) error {
	if err := s.checkReadOnly(ctx); err != nil {
		return err
	}

	return s.saveRecipients(ctx, rs, "Set Recipients")
}

// RemoveRecipient will remove the given recipient from the store
// but if this key is not available on this machine we
// just try to remove it literally.
//
// Stage 3 (GH-2620): After removing the recipient from .gpg-id, this
// method performs recipient-scoped cleanup of the corresponding
// .public-keys/ and legacy .gpg-keys/ files. Only the explicitly
// removed recipient's key files are deleted — never an unrelated key.
func (s *Store) RemoveRecipient(ctx context.Context, key string) error {
	if s.crypto == nil {
		return backend.ErrNoCryptoBackend
	}
	if err := s.checkReadOnly(ctx); err != nil {
		return err
	}

	rs, err := s.GetRecipients(ctx, "")
	if err != nil {
		return fmt.Errorf("failed to read recipient list: %w", err)
	}

	removedIDs := s.removeMatching(ctx, rs, key)

	folders, err := s.folderRemovals(ctx, key)
	if err != nil {
		return err
	}

	if len(removedIDs)+len(folders) < 1 {
		return fmt.Errorf("recipient not in store")
	}

	if len(removedIDs) > 0 {
		if err := s.saveRecipients(ctx, rs, "Remove Recipient "+key); err != nil {
			return fmt.Errorf("failed to save recipients: %w", err)
		}
	}

	// Stage 3 (GH-2620): recipient-scoped key file cleanup.
	// Only delete the .public-keys/ and legacy .gpg-keys/ files for the
	// explicitly removed recipient. This replaces the old blanket
	// removeExtraKeys which could delete unrelated key files.
	s.deleteRemovedPublicKeys(ctx, removedIDs)

	// The commit of the re-encryption includes these files.
	cfg, _ := config.FromContext(ctx)
	for _, idf := range set.SortedKeys(folders) {
		buf := folders[idf].Marshal()
		if err := s.storage.Set(ctx, idf, buf); err != nil {
			return fmt.Errorf("failed to write recipients file %q: %w", idf, err)
		}
		if err := s.storage.TryAdd(ctx, idf); err != nil {
			return fmt.Errorf("failed to add file %q to git: %w", idf, err)
		}
		s.pinIDFile(ctx, cfg, idf, buf, folders[idf].IDs())
		out.Printf(ctx, "Removed %s from %s", out.Untrusted(key), out.Untrusted(idf))
	}

	return s.reencrypt(ctxutil.WithCommitMessage(ctx, "Remove Recipient "+key))
}

func (s *Store) deleteRemovedPublicKeys(ctx context.Context, removedIDs []string) {
	for _, id := range removedIDs {
		for _, dir := range []string{keyDir, oldKeyDir} {
			p, err := publicKeyPath(dir, id)
			if err != nil || !s.storage.Exists(ctx, p) {
				continue
			}
			if err := s.storage.Delete(ctx, p); err != nil {
				debug.Log("RemoveRecipient: failed to delete %s: %s", p, err)

				continue
			}
			debug.Log("RemoveRecipient: deleted %s", p)
			if err := s.storage.TryAdd(ctx, p); err != nil {
				debug.Log("RemoveRecipient: failed to stage deletion of %s: %s", p, err)
			}
		}
	}
}

// folderRemovals returns, by file name, the remaining recipients of every
// recipients file of a sub-folder that names key. Secrets below such a folder
// are encrypted to its file, not to the one of the store.
func (s *Store) folderRemovals(ctx context.Context, key string) (map[string]*recipients.Recipients, error) {
	root := s.idFile(ctx, "")
	changed := make(map[string]*recipients.Recipients)

	for _, idf := range s.idFiles(ctx) {
		if idf == root {
			continue
		}

		rs, err := s.getRecipients(ctx, idf)
		// The acknowledged list is the one of the store, so a folder with
		// another list fails the check. Such a file is left as it is.
		if errors.Is(err, ErrInvalidHash) {
			out.Warningf(ctx, "Not changing %s: %s", out.Untrusted(idf), out.Untrusted(err.Error()))

			continue
		}
		if err != nil {
			return nil, err
		}
		if len(s.removeMatching(ctx, rs, key)) < 1 {
			continue
		}
		if rs.Len() < 1 {
			return nil, fmt.Errorf("%q is the only recipient in %q. Add another recipient to this file or delete it", key, idf)
		}

		changed[idf] = rs
	}

	return changed, nil
}

// removeMatching removes every ID from rs that is key or names the same key,
// and returns the removed IDs.
func (s *Store) removeMatching(ctx context.Context, rs *recipients.Recipients, key string) []string {
	var removedIDs []string
RECIPIENTS:
	for _, k := range rs.IDs() { //nolint:whitespace
		debug.V(1).Log("testing key: %q", k)
		// First lets try a simple match of the stored ids
		if k == key {
			debug.Log("removing recipient based on id match %s", k)
			if rs.Remove(k) {
				removedIDs = append(removedIDs, k)
			}

			continue RECIPIENTS
		}

		// If we don't match immediately, we may need to loop through the recipient keys to try and match.
		// To do this though, we need to ensure that we also do a FindRecipients on the id name from the stored ids.
		recipientIds, err := s.crypto.FindRecipients(ctx, k)
		if err != nil {
			out.Warningf(ctx, "Warning: Failed to get GPG Key Info for %s: %s", k, err)
		}
		debug.Log("returned the following ids for recipient %s: %s", k, recipientIds)

		// if the key is available locally we can also match the id against
		// the fingerprint or failing that we can try against the recipientIds
		if strings.HasSuffix(key, k) || slices.Contains(recipientIds, key) {
			debug.Log("removing recipient based on id suffix or recipient id match: %s %s", key, k)
			if rs.Remove(k) {
				removedIDs = append(removedIDs, k)
			}

			continue RECIPIENTS
		}

		if fp := s.crypto.Fingerprint(ctx, k); fp != "" && fp == key {
			debug.Log("removing recipient based on fingerprint match %s", fp)
			if rs.Remove(k) {
				removedIDs = append(removedIDs, k)
			}
		}
	}

	return removedIDs
}

func (s *Store) ensureOurKeyID(ctx context.Context, recp []string) []string {
	if s.crypto == nil {
		return recp
	}

	kl, _ := s.crypto.FindIdentities(ctx, recp...)
	if len(kl) > 0 {
		debug.Log("one of our key is already in the recipient list, not changing it")

		return recp
	}

	ourID := s.OurKeyID(ctx)
	if ourID == "" {
		debug.Log("no owner key found, couldn't add it to the recipients list")

		return recp
	}
	debug.Log("adding our key to the recipient list")
	recp = append(recp, ourID)

	return recp
}

// OurKeyID returns the key fingprint this user can use to access the store
// (if any).
func (s *Store) OurKeyID(ctx context.Context) string {
	if s.crypto == nil {
		return ""
	}

	recp := s.Recipients(ctx)

	debug.Log("getting our key ID from store for recipients %v", recp)

	kl, err := s.crypto.FindIdentities(ctx, recp...)
	if err != nil || len(kl) < 1 {
		debug.Log("WARNING: no owner key found in %v", recp)
		out.Warning(ctx, "No owner key found. Make sure your key is fully trusted.")

		return ""
	}

	// Preserve forced subkey syntax ("!") when the store explicitly pins one of our subkeys.
	for _, r := range recp {
		if !strings.HasSuffix(r, "!") {
			continue
		}
		if sk, err := s.crypto.FindIdentities(ctx, r); err == nil && len(sk) > 0 {
			return r
		}
	}

	return kl[0]
}

// GetRecipients will load all Recipients from the .gpg-id file for the given
// secret path.
func (s *Store) GetRecipients(ctx context.Context, name string) (*recipients.Recipients, error) {
	return s.getRecipients(ctx, s.idFile(ctx, name))
}

// SameRecipientScope reports whether writes to two names use the same recipient file.
func (s *Store) SameRecipientScope(ctx context.Context, a, b string) bool {
	return s.crypto != nil && s.idFile(ctx, a) == s.idFile(ctx, b)
}

func (s *Store) getRecipients(ctx context.Context, idf string) (*recipients.Recipients, error) {
	if s.crypto == nil {
		return recipients.New(), backend.ErrNoCryptoBackend
	}

	buf, err := s.storage.Get(ctx, idf)
	if err != nil {
		return recipients.New(), fmt.Errorf("failed to get recipients from IDFile %q: %w", idf, err)
	}

	return s.checkRecipients(ctx, idf, buf)
}

// checkRecipients parses the content of the recipients file idf. If
// recipients.check is on, it returns an empty recipient list and ErrInvalidHash
// unless the content matches the pinned v2 hash stored in user config.
func (s *Store) checkRecipients(ctx context.Context, idf string, buf []byte) (*recipients.Recipients, error) {
	if s.crypto == nil {
		return recipients.New(), backend.ErrNoCryptoBackend
	}

	rs := recipients.Unmarshal(buf)
	if err := rs.Err(); err != nil {
		return recipients.New(), fmt.Errorf("failed to parse recipients from IDFile %q: %w", idf, err)
	}

	// A store config can turn the check on, but not off.
	if !config.UserOrStoreBool(config.WithMount(ctx, s.alias), "recipients.check") {
		return rs, nil
	}

	if err := s.checkPin(ctx, idf, buf, rs); err != nil {
		return recipients.New(), err
	}

	return rs, nil
}

// checkPin returns ErrInvalidHash unless buf, read from the recipients file
// idf, matches the v2 hash pin in user config (or is pinned via TOFU on first
// use of a never-before-pinned store).
func (s *Store) checkPin(ctx context.Context, idf string, buf []byte, rs *recipients.Recipients) error {
	cfg, _ := config.FromContext(ctx)
	pinKey := s.rhKeyFor(idf)
	pin := s.recipientsPin(idf, buf)
	cfgHash := cfg.GetGlobal(pinKey)
	isRoot := isRootIDFile(idf)

	if cfgHash == "" {
		// Store-level Trust-On-First-Use (TOFU): if this store has never been
		// pinned yet (root pin is empty), pin all existing ID files in the store.
		// If the root pin already exists, a newly appearing unpinned subdirectory
		// ID file must fail closed until reviewed via 'gopass recipients ack'.
		rootHash := cfg.GetGlobal(s.rhKeyFor(s.crypto.IDFile()))
		if isRoot || rootHash == "" {
			s.pinIDFile(ctx, cfg, idf, buf, rs.IDs())
			s.pinAllIDFiles(ctx, cfg)

			return nil
		}

		return s.reviewAndAckPins(ctx, fmt.Errorf("unpinned subdirectory recipients file %q (run 'gopass recipients ack' to review and trust): %w", idf, ErrInvalidHash))
	}

	if cfgHash == pin {
		return nil
	}

	// Legacy v1 root hash migration: accept a matching legacy v1 hash on a
	// non-plain root ID file (when any recorded recipients.idfile matches)
	// and upgrade it in-place to the backend-bound v2 pin.
	if isRoot && !strings.HasPrefix(cfgHash, "v2:") && s.crypto.Name() != "plain" && cfgHash == rs.Hash() {
		if name := cfg.GetGlobal(s.pinKey("idfile")); name == "" || name == filepath.Base(idf) {
			s.pinIDFile(ctx, cfg, idf, buf, rs.IDs())

			return nil
		}
	}

	return s.reviewAndAckPins(ctx, fmt.Errorf("config hash %q = %q - Recipients file %q = %q: %w", pinKey, cfgHash, idf, pin, ErrInvalidHash))
}

// reviewAndAckPins invokes any context-supplied RecipientPinReviewFunc on a pin
// mismatch. When no reviewer is configured, or when review rejects or fails, it
// fails closed returning an error wrapping ErrInvalidHash. On explicit approval
// it acknowledges pins via AckRecipients with TOCTOU verification against the
// reviewed snapshot.
func (s *Store) reviewAndAckPins(ctx context.Context, mismatchErr error) error {
	reviewer := RecipientPinReviewFuncFromContext(ctx)
	if reviewer == nil {
		return mismatchErr
	}

	statuses, err := s.RecipientPinStatuses(ctx)
	if err != nil {
		return fmt.Errorf("failed to inspect recipient pins for review (%w): %w", err, ErrInvalidHash)
	}

	approved, err := reviewer(ctx, statuses)
	if err != nil {
		return fmt.Errorf("recipient pin review failed (%w): %w", err, ErrInvalidHash)
	}
	if !approved {
		return mismatchErr
	}

	return s.AckRecipients(ctx, statuses...)
}

// RecipientPinStatus describes the pinned vs. current state of a single
// recipients ID file (root or subdirectory) in a leaf store.
type RecipientPinStatus struct {
	Store      string
	Crypto     string
	IDFile     string
	PinKey     string
	OldHash    string
	NewHash    string
	OldIDs     []string
	NewIDs     []string
	HasChanges bool
}

// RecipientPinStatuses inspects all recipient ID files in the store (root and
// subdirectories) and reports their current vs. locally pinned state.
func (s *Store) RecipientPinStatuses(ctx context.Context) ([]RecipientPinStatus, error) {
	if s.crypto == nil {
		return nil, backend.ErrNoCryptoBackend
	}

	cfg, _ := config.FromContext(ctx)
	idfs := s.idFiles(ctx)
	rootIDF := s.idFile(ctx, "")
	if !slices.Contains(idfs, rootIDF) && s.storage.Exists(ctx, rootIDF) {
		idfs = append([]string{rootIDF}, idfs...)
	}

	statuses := make([]RecipientPinStatus, 0, len(idfs))
	for _, idf := range idfs {
		buf, err := s.storage.Get(ctx, idf)
		if err != nil {
			return nil, fmt.Errorf("failed to read recipients file %q: %w", idf, err)
		}
		rs := recipients.Unmarshal(buf)
		if err := rs.Err(); err != nil {
			return nil, fmt.Errorf("failed to parse recipients file %q: %w", idf, err)
		}

		pinKey := s.rhKeyFor(idf)
		oldHash := cfg.GetGlobal(pinKey)
		newHash := s.recipientsPin(idf, buf)
		oldIDs := parsePinnedIDs(cfg.GetGlobal(s.pinnedKeyFor(idf)))
		newIDs := rs.IDs()

		statuses = append(statuses, RecipientPinStatus{
			Store:      s.alias,
			Crypto:     s.crypto.Name(),
			IDFile:     idf,
			PinKey:     pinKey,
			OldHash:    oldHash,
			NewHash:    newHash,
			OldIDs:     oldIDs,
			NewIDs:     newIDs,
			HasChanges: oldHash != newHash,
		})
	}

	return statuses, nil
}

// VerifyRecipientPins checks that every recipient ID file in this store (root
// and subdirectories) matches its pinned v2 hash when recipients.check is
// enabled. On a store that has never been pinned yet, checking the root ID
// file performs store-level TOFU pinning across all existing ID files.
func (s *Store) VerifyRecipientPins(ctx context.Context) error {
	if s.crypto == nil {
		return backend.ErrNoCryptoBackend
	}
	if !config.UserOrStoreBool(config.WithMount(ctx, s.alias), "recipients.check") {
		return nil
	}

	cfg, _ := config.FromContext(ctx)
	rootIDF := s.idFile(ctx, "")
	idfs := s.idFiles(ctx)

	// Check the root ID file first so a never-before-pinned store performs
	// store-level TOFU before checking subdirectory ID files. Also check
	// rootIDF if a pin already exists even when the file disappeared.
	ordered := make([]string, 0, len(idfs)+1)
	if s.storage.Exists(ctx, rootIDF) || cfg.GetGlobal(s.rhKeyFor(rootIDF)) != "" {
		ordered = append(ordered, rootIDF)
	}
	for _, idf := range idfs {
		if idf == rootIDF {
			continue
		}
		ordered = append(ordered, idf)
	}

	for _, idf := range ordered {
		if _, err := s.getRecipients(ctx, idf); err != nil {
			return fmt.Errorf("failed to verify recipients in %q: %w", idf, err)
		}
	}

	return nil
}

// AckRecipients updates the local user-global recipient hash pins for all
// recipient ID files in this store (root and subdirectories). When expected
// statuses are provided (from RecipientPinStatuses), it verifies that no
// recipients file was added, removed, or modified while the user was reviewing
// the diff, returning ErrInvalidHash on mismatch.
func (s *Store) AckRecipients(ctx context.Context, expected ...RecipientPinStatus) error {
	if s.crypto == nil {
		return backend.ErrNoCryptoBackend
	}

	cfg, _ := config.FromContext(ctx)
	idfs := s.idFiles(ctx)
	rootIDF := s.idFile(ctx, "")
	if !slices.Contains(idfs, rootIDF) && s.storage.Exists(ctx, rootIDF) {
		idfs = append([]string{rootIDF}, idfs...)
	}
	if len(idfs) == 0 {
		return fmt.Errorf("no recipients file found in store %q", s.alias)
	}

	var expectedByFile map[string]string
	if len(expected) > 0 {
		expectedByFile = make(map[string]string, len(expected))
		for _, st := range expected {
			expectedByFile[filepath.ToSlash(filepath.Clean(st.IDFile))] = st.NewHash
		}
		if len(idfs) != len(expectedByFile) {
			return fmt.Errorf("the recipients files changed while they were shown: %w", ErrInvalidHash)
		}
	}

	type pendingPin struct {
		idf string
		buf []byte
		ids []string
		pin string
	}
	toPin := make([]pendingPin, 0, len(idfs))

	for _, idf := range idfs {
		buf, err := s.storage.Get(ctx, idf)
		if err != nil {
			return fmt.Errorf("failed to read recipients file %q: %w", idf, err)
		}
		rs := recipients.Unmarshal(buf)
		if err := rs.Err(); err != nil {
			return fmt.Errorf("failed to parse recipients file %q: %w", idf, err)
		}
		pin := s.recipientsPin(idf, buf)
		if expectedByFile != nil {
			wantPin, ok := expectedByFile[filepath.ToSlash(filepath.Clean(idf))]
			if !ok || wantPin != pin {
				return fmt.Errorf("the recipients changed while they were shown: %w", ErrInvalidHash)
			}
		}
		toPin = append(toPin, pendingPin{
			idf: idf,
			buf: buf,
			ids: rs.IDs(),
			pin: pin,
		})
	}

	for _, p := range toPin {
		if err := cfg.Set("", s.rhKeyFor(p.idf), p.pin); err != nil {
			return fmt.Errorf("failed to update %s: %w", s.rhKeyFor(p.idf), err)
		}
		if err := cfg.Set("", s.pinnedKeyFor(p.idf), formatPinnedIDs(p.ids)); err != nil {
			debug.Log("failed to update %s: %s", s.pinnedKeyFor(p.idf), err)
		}
		if isRootIDFile(p.idf) {
			if err := cfg.Set("", s.pinKey("idfile"), filepath.Base(p.idf)); err != nil {
				debug.Log("failed to update %s: %s", s.pinKey("idfile"), err)
			}
		}
	}

	return nil
}

// checkedRecipients returns the recipients of every recipients file that
// passes checkRecipients. Unlike AllRecipients it skips a file whose hash does
// not match, so that such a file cannot name keys to export.
func (s *Store) checkedRecipients(ctx context.Context) map[string]bool {
	ids := make(map[string]bool)
	for _, idf := range append(s.idFiles(ctx), s.idFile(ctx, "")) {
		rs, err := s.getRecipients(ctx, idf)
		if err != nil {
			debug.Log("not exporting keys for the recipients in %s: %s", idf, err)

			continue
		}
		for _, r := range rs.IDs() {
			ids[r] = true
		}
	}

	return ids
}

// UpdateExportedPublicKeys will export any possibly missing public keys to the
// stores .public-keys directory. This operation is strictly additive: it never
// removes key files. Cleanup is the responsibility of RemoveRecipient (Stage 3).
func (s *Store) UpdateExportedPublicKeys(ctx context.Context) (bool, error) {
	if s.crypto == nil {
		return false, backend.ErrNoCryptoBackend
	}
	if err := s.checkReadOnly(ctx); err != nil {
		return false, err
	}

	exp, ok := s.crypto.(keyExporter)
	if !ok {
		debug.Log("not exporting public keys for %T", s.crypto)

		return false, nil
	}

	recipients := s.checkedRecipients(ctx)

	// add any missing keys
	failed, exported := s.addMissingKeys(ctx, exp, recipients)

	// NOTE(GH-2620): removeExtraKeys was disabled by default and is now
	// removed entirely. Key cleanup will move to explicit recipient-scoped
	// removal in RemoveRecipient (Stage 3).

	if exported && ctxutil.IsGitCommit(ctx) {
		if err := s.storage.TryCommit(ctx, "Update exported Public Keys"); err != nil {
			failed = true

			out.Errorf(ctx, "Failed to git commit: %s", err)
		}
	}

	if failed {
		return exported, fmt.Errorf("some keys failed")
	}

	return exported, nil
}

// UpdateRecipientKeys re-exports the named recipients' public keys from the
// local keyring into .public-keys/, overwriting stale copies. If no IDs are
// provided, the current user's own identity is used. This is the command
// backing 'gopass recipients update' (Stage 4 / GH-1430).
//
// The context must carry the PubkeyUpdate flag (via WithPubkeyUpdate) so
// exportPublicKey overwrites existing files rather than skipping them.
func (s *Store) UpdateRecipientKeys(ctx context.Context, ids []string) error {
	if s.crypto == nil {
		return backend.ErrNoCryptoBackend
	}
	if err := s.checkReadOnly(ctx); err != nil {
		return err
	}

	exp, ok := s.crypto.(keyExporter)
	if !ok {
		return fmt.Errorf("crypto backend %T cannot export public keys", s.crypto)
	}

	// Default to our own identity (preferring matching store recipients, e.g. forced subkeys).
	if len(ids) == 0 {
		var err error
		ids, err = s.defaultUpdateRecipientIDs(ctx)
		if err != nil {
			return err
		}
	}

	listed := s.checkedRecipients(ctx)

	canonIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		canon, err := s.keyFileID(ctx, exp, id, listed)
		if err != nil {
			return err
		}
		if canon != id {
			out.Printf(ctx, "Resolved %q to canonical key ID %q", id, canon)
		}
		canonIDs = append(canonIDs, canon)
	}

	// Force overwrite in exportPublicKey.
	ctx = WithPubkeyUpdate(ctx, true)

	var failed bool
	exported := make([]string, 0, len(canonIDs))
	for _, id := range canonIDs {
		path, err := s.exportPublicKey(ctx, exp, id)
		if err != nil {
			out.Errorf(ctx, "Failed to update public key for %q: %s", id, err)
			failed = true

			continue
		}
		if path == "" {
			out.Printf(ctx, "Public key for %q is already up-to-date.", id)

			continue
		}

		out.Printf(ctx, "Updated public key for %q.", id)
		exported = append(exported, path)

		if err := s.storage.TryAdd(ctx, path); err != nil {
			debug.Log("UpdateRecipientKeys: failed to stage %s: %s", path, err)
		}
	}

	if len(exported) > 0 && ctxutil.IsGitCommit(ctx) {
		if err := s.storage.TryCommit(ctx, "Update recipient public keys"); err != nil {
			out.Errorf(ctx, "Failed to git commit: %s", err)
			failed = true
		}
	}

	if failed {
		return fmt.Errorf("some key updates failed")
	}

	return nil
}

// keyFileID returns the ID the key file of id is named after. That is the ID
// a recipients file lists for the key: other users read the file of that
// name, e.g. to learn that the key was revoked, and the keyring here may no
// longer resolve such a key. Any other ID is canonicalized.
func (s *Store) keyFileID(ctx context.Context, exp keyExporter, id string, listed map[string]bool) (string, error) {
	if listed[id] && isLongKeyID(id) {
		return id, nil
	}
	if listed[id] {
		// A name or an email address must still select one key here.
		_, _, err := s.canonicalizeRecipient(ctx, id)

		return id, err
	}

	canon, _, err := s.canonicalizeRecipient(ctx, id)
	if err != nil || listed[canon] {
		return canon, err
	}

	km, ok := s.crypto.(keyMatcher)
	if !ok {
		return canon, nil
	}
	pk, err := exp.ExportPublicKey(ctx, canon)
	if err != nil {
		// exportPublicKey reports it.
		return canon, nil
	}

	// A name or an email address can select another key as well.
	for _, l := range slices.Sorted(maps.Keys(listed)) {
		if !isLongKeyID(l) {
			continue
		}
		if match, err := km.KeyMatches(ctx, pk, l); err == nil && match {
			return l, nil
		}
	}

	return canon, nil
}

func (s *Store) defaultUpdateRecipientIDs(ctx context.Context) ([]string, error) {
	var ids []string
	for _, r := range s.Recipients(ctx) {
		if kl, err := s.crypto.FindIdentities(ctx, r); err == nil && len(kl) > 0 {
			ids = append(ids, r)
		}
	}
	if len(ids) > 0 {
		return ids, nil
	}

	ourIDs, err := s.crypto.FindIdentities(ctx)
	if err != nil {
		return nil, fmt.Errorf("cannot find own identities: %w", err)
	}
	if len(ourIDs) == 0 {
		return nil, fmt.Errorf("no local identities found; provide explicit recipient IDs to update")
	}

	return ourIDs, nil
}

func (s *Store) addMissingKeys(ctx context.Context, exp keyExporter, recipients map[string]bool) (bool, bool) {
	var failed, exported bool

	for r := range recipients {
		if r == "" {
			continue
		}
		path, err := s.exportPublicKey(ctx, exp, r)
		if err != nil {
			failed = true

			out.Errorf(ctx, "Failed to export public key for %q: %s", r, err)

			continue
		}
		if path == "" {
			continue
		}
		// at least one key has been exported
		exported = true
		if err := s.storage.TryAdd(ctx, path); err != nil {
			failed = true

			out.Errorf(ctx, "Failed to add public key for %q to git: %s", r, err)

			continue
		}
	}

	return failed, exported
}

type recipientMarshaler interface {
	IDs() []string
	Marshal() []byte
	Hash() string
}

// Save all Recipients in memory to the recipients file on disk.
func (s *Store) saveRecipients(ctx context.Context, rs recipientMarshaler, msg string) error {
	if s.crypto == nil {
		return backend.ErrNoCryptoBackend
	}
	if err := s.checkReadOnly(ctx); err != nil {
		return err
	}
	if rs == nil {
		return fmt.Errorf("need valid recipients")
	}
	if len(rs.IDs()) < 1 {
		return fmt.Errorf("cannot remove all recipients")
	}

	idf := s.idFile(ctx, "")
	oldBuf, errOld := s.storage.Get(ctx, idf)

	buf := rs.Marshal()
	s.savingHash = rs.Hash()
	errSet := s.storage.Set(ctx, idf, buf)
	s.savingHash = ""
	if errSet != nil && !errors.Is(errSet, store.ErrMeaninglessWrite) {
		return fmt.Errorf("failed to write recipients file: %w", errSet)
	}

	if !errors.Is(errSet, store.ErrMeaninglessWrite) {
		if err := s.storage.TryAdd(ctx, idf); err != nil {
			s.rollbackRecipientsFile(ctx, idf, oldBuf, errOld)

			return fmt.Errorf("failed to add file %q to git: %w", idf, err)
		}

		if err := s.storage.TryCommit(ctx, msg); err != nil {
			s.rollbackRecipientsFile(ctx, idf, oldBuf, errOld)

			return fmt.Errorf("failed to commit changes to git: %w", err)
		}
	} else {
		debug.Log("no need to overwrite recipient file: ErrMeaninglessWrite")
	}

	// always save recipients hash pin to user global config
	pinBuf := buf
	if errors.Is(errSet, store.ErrMeaninglessWrite) && errOld == nil {
		pinBuf = oldBuf
	}
	cfg, _ := config.FromContext(ctx)
	s.pinIDFile(ctx, cfg, idf, pinBuf, rs.IDs())
	if err := cfg.Set("", s.pinKey("idfile"), filepath.Base(idf)); err != nil {
		out.Errorf(ctx, "Failed to update %s: %s", s.pinKey("idfile"), err)
	}

	// save all recipients public keys to the repo if wanted
	if config.AsBool(cfg.GetM(s.alias, "core.exportkeys")) {
		debug.Log("updating exported keys")
		if _, err := s.UpdateExportedPublicKeys(ctx); err != nil {
			out.Errorf(ctx, "Failed to export missing public keys: %s", err)
		}
	} else {
		debug.Log("updating exported keys not requested")
	}

	if errors.Is(errSet, store.ErrMeaninglessWrite) {
		return nil
	}

	if !config.Bool(config.WithMount(ctx, s.alias), "core.autopush") {
		debug.Log("not pushing to git remote, core.autopush is false")

		return nil
	}

	// push to remote repo
	debug.Log("pushing changes to git remote")
	if err := s.storage.Push(ctx, "", ""); err != nil {
		if errors.Is(err, store.ErrGitNotInit) {
			return nil
		}

		if errors.Is(err, store.ErrGitNoRemote) {
			msg := "Warning: git has no remote. Ignoring auto-push option\n" +
				"Run: gopass git remote add origin ..."
			debug.Log(msg)

			return nil
		}

		return fmt.Errorf("failed to push changes to git: %w", err)
	}

	RecordAutoPush(config.WithMount(ctx, s.alias), s.storage)

	debug.Log("recipients saved")

	return nil
}

func (s *Store) rollbackRecipientsFile(ctx context.Context, idf string, oldBuf []byte, errOld error) {
	if errOld == nil {
		if err := s.storage.Set(ctx, idf, oldBuf); err != nil && !errors.Is(err, store.ErrMeaninglessWrite) {
			debug.Log("failed to restore recipients file %q: %s", idf, err)
		}
	} else if errors.Is(errOld, os.ErrNotExist) {
		if err := s.storage.Delete(ctx, idf); err != nil {
			debug.Log("failed to delete recipients file %q during rollback: %s", idf, err)
		}
	} else {
		debug.Log("not deleting recipients file %q during rollback after read error: %s", idf, errOld)
	}

	if err := s.storage.TryAdd(ctx, idf); err != nil {
		debug.Log("failed to restore %q in git index: %s", idf, err)
	}
}

// CanonicalizeRecipients rewrites the .gpg-id file so that every recipient
// ID is in its canonical (full-fingerprint) form and renames the corresponding
// .public-keys/ files to match. This migration is safe: it does not change
// which keys the secrets are encrypted to, it only makes the identifiers
// unambiguous. It should be run once on stores that contain non-canonical IDs
// (e.g. email addresses or short key IDs). After running this command, use
// 'gopass sync' to publish the changes.
func (s *Store) CanonicalizeRecipients(ctx context.Context) error {
	if s.crypto == nil {
		return backend.ErrNoCryptoBackend
	}
	if err := s.checkReadOnly(ctx); err != nil {
		return err
	}

	rs, err := s.GetRecipients(ctx, "")
	if err != nil {
		return fmt.Errorf("failed to get recipients: %w", err)
	}

	renames := map[string]string{}

	for _, id := range rs.IDs() {
		canon, _, err := s.canonicalID(ctx, id)
		switch {
		case err != nil:
			out.Warningf(ctx, "  %s (kept: %s)", out.Untrusted(id), out.Untrusted(err.Error()))
		case canon == id:
			out.Printf(ctx, "  %s (already canonical)", out.Untrusted(id))
		default:
			out.Printf(ctx, "  %s -> %s", out.Untrusted(id), out.Untrusted(canon))
			renames[id] = canon
		}
	}

	if len(renames) == 0 {
		out.Printf(ctx, "All recipients are already in canonical form.")

		return nil
	}

	// Saving acknowledges the new list, so the user has to accept it first.
	if !termio.AskForConfirmation(ctx, "Do you want to replace these recipient IDs?") {
		return fmt.Errorf("recipient IDs not replaced: %w", termio.ErrAborted)
	}

	newRS := recipients.New()
	changed := false

	for _, id := range rs.IDs() {
		canon, ok := renames[id]
		if !ok {
			newRS.Add(id)

			continue
		}

		// Rename .public-keys/<id> -> .public-keys/<canon> so that the
		// filename is consistent with the new .gpg-id entry.
		if err := s.renamePublicKeyFile(ctx, id, canon, keyDir); err != nil {
			out.Errorf(ctx, "Failed to rename public key file for %s: %s. Keeping original ID.", out.Untrusted(id), err)
			newRS.Add(id) // revert: keep original to avoid ID/file mismatch

			continue
		}

		// Also handle the legacy .gpg-keys/ directory, best-effort.
		_ = s.renamePublicKeyFile(ctx, id, canon, oldKeyDir)

		newRS.Add(canon)
		changed = true
	}

	if !changed {
		return nil
	}

	return s.saveRecipients(ctx, newRS, "Canonicalize recipient IDs")
}

// renamePublicKeyFile moves the key file from dir/<oldID> to dir/<newID> and
// stages both the new file (add) and the old path (deletion) in git.
// It is a no-op when the source file does not exist.
func (s *Store) renamePublicKeyFile(ctx context.Context, oldID, newID, dir string) error {
	oldPath, err := publicKeyPath(dir, oldID)
	if err != nil {
		return err
	}
	if !s.storage.Exists(ctx, oldPath) {
		return nil
	}

	newPath, err := publicKeyPath(dir, newID)
	if err != nil {
		return err
	}

	pk, err := s.storage.Get(ctx, oldPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", oldPath, err)
	}

	if err := s.storage.Set(ctx, newPath, pk); err != nil {
		if !errors.Is(err, store.ErrMeaninglessWrite) {
			return fmt.Errorf("write %s: %w", newPath, err)
		}
	}

	if err := s.storage.Delete(ctx, oldPath); err != nil {
		return fmt.Errorf("delete %s: %w", oldPath, err)
	}

	// Stage new file and old path (removal) for git.
	if err := s.storage.TryAdd(ctx, newPath); err != nil {
		debug.Log("renamePublicKeyFile: failed to stage %s: %s", newPath, err)
	}

	if err := s.storage.TryAdd(ctx, oldPath); err != nil {
		debug.Log("renamePublicKeyFile: failed to stage deletion of %s: %s", oldPath, err)
	}

	return nil
}

func (s *Store) pinIDFile(ctx context.Context, cfg *config.Config, idf string, buf []byte, ids []string) {
	if cfg == nil {
		return
	}
	pinKey := s.rhKeyFor(idf)
	if err := cfg.Set("", pinKey, s.recipientsPin(idf, buf)); err != nil {
		debug.Log("Failed to update %s: %s", pinKey, err)
	}
	pinnedKey := s.pinnedKeyFor(idf)
	if err := cfg.Set("", pinnedKey, formatPinnedIDs(ids)); err != nil {
		debug.Log("Failed to update %s: %s", pinnedKey, err)
	}
}

func (s *Store) pinAllIDFiles(ctx context.Context, cfg *config.Config) {
	if cfg == nil || s.crypto == nil {
		return
	}
	for _, f := range s.idFiles(ctx) {
		if cfg.GetGlobal(s.rhKeyFor(f)) != "" {
			continue
		}
		buf, err := s.storage.Get(ctx, f)
		if err != nil {
			debug.Log("TOFU: failed to read %s: %s", f, err)

			continue
		}
		rs := recipients.Unmarshal(buf)
		if rs.Err() != nil {
			debug.Log("TOFU: failed to parse %s: %s", f, rs.Err())

			continue
		}
		s.pinIDFile(ctx, cfg, f, buf, rs.IDs())
	}
}

func (s *Store) recipientsPin(idf string, rawBuf []byte) string {
	cleanIDF := filepath.ToSlash(filepath.Clean(idf))
	cryptoName := ""
	if s.crypto != nil {
		cryptoName = s.crypto.Name()
	}

	h := sha256.New()
	_, _ = h.Write([]byte("v2\x00"))
	_, _ = h.Write([]byte(cryptoName))
	_, _ = h.Write([]byte("\x00"))
	_, _ = h.Write([]byte(cleanIDF))
	_, _ = h.Write([]byte("\x00"))
	_, _ = h.Write(recipients.NormalizeContent(rawBuf))

	return "v2:" + hex.EncodeToString(h.Sum(nil))
}

func isRootIDFile(idf string) bool {
	clean := filepath.ToSlash(filepath.Clean(idf))

	return !strings.Contains(clean, "/")
}

func shortDirHash(dir string) string {
	sum := sha256.Sum256([]byte(filepath.ToSlash(filepath.Clean(dir))))

	return hex.EncodeToString(sum[:8])
}

func (s *Store) rhKeyFor(idf string) string {
	if isRootIDFile(idf) {
		return s.rhKey()
	}
	tag := shortDirHash(filepath.Dir(filepath.Clean(idf)))
	if s.alias == "" {
		return "recipients.hash-" + tag
	}

	return fmt.Sprintf("recipients.%s.hash-%s", s.alias, tag)
}

func (s *Store) pinnedKeyFor(idf string) string {
	if isRootIDFile(idf) {
		if s.alias == "" {
			return "recipients.pinned"
		}

		return fmt.Sprintf("recipients.%s.pinned", s.alias)
	}
	tag := shortDirHash(filepath.Dir(filepath.Clean(idf)))
	if s.alias == "" {
		return "recipients.pinned-" + tag
	}

	return fmt.Sprintf("recipients.%s.pinned-%s", s.alias, tag)
}

func formatPinnedIDs(ids []string) string {
	cleaned := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || strings.ContainsAny(id, "\r\n,") {
			continue
		}
		cleaned = append(cleaned, id)
	}

	return strings.Join(cleaned, ",")
}

func parsePinnedIDs(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	ids := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			ids = append(ids, p)
		}
	}

	return ids
}

func (s *Store) rhKey() string {
	return s.pinKey("hash")
}

// pinKey returns the user config key that holds the named part of the
// acknowledged recipients of this store.
func (s *Store) pinKey(name string) string {
	if s.alias == "" {
		return "recipients." + name
	}

	return fmt.Sprintf("recipients.%s.%s", s.alias, name)
}
