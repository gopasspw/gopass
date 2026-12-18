package api

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/internal/store/root"
	"github.com/gopasspw/gopass/pkg/ctxutil"
)

// ErrInvalidRecipientPin is returned when a store's recipient ID files do not
// match their pinned v2 hashes or changed between review (RecipientPinStatuses)
// and acknowledgement (AckRecipients).
var ErrInvalidRecipientPin = leaf.ErrInvalidHash

// RecipientInfo describes a single recipient entry in a store's recipient ID file.
type RecipientInfo struct {
	ID           string `json:"id"`
	Fingerprint  string `json:"fingerprint,omitempty"`
	Formatted    string `json:"formatted,omitempty"`
	KeyAvailable bool   `json:"key_available"`
}

// SubdirRecipients describes a subdirectory recipient override file (e.g. "team/.gpg-id").
type SubdirRecipients struct {
	Dir        string          `json:"dir"`
	IDFile     string          `json:"id_file"`
	Recipients []RecipientInfo `json:"recipients"`
}

// RecipientList describes the structured recipients configuration of a single
// store mount, including its root recipient list and any subdirectory overrides.
type RecipientList struct {
	Mount      string             `json:"mount"`
	Crypto     string             `json:"crypto"`
	IDFile     string             `json:"id_file"`
	Recipients []RecipientInfo    `json:"recipients"`
	Subdirs    []SubdirRecipients `json:"subdirs,omitempty"`
}

// RecipientDiagnosticLevel describes the severity of a recipient diagnostic finding.
type RecipientDiagnosticLevel string

const (
	// RecipientDiagInfo indicates a healthy or informational diagnostic entry.
	RecipientDiagInfo RecipientDiagnosticLevel = "info"
	// RecipientDiagWarning indicates a non-fatal recipient warning (e.g. non-canonical ID or key only in .public-keys/).
	RecipientDiagWarning RecipientDiagnosticLevel = "warning"
	// RecipientDiagError indicates a critical recipient error (missing, expired, revoked, disabled, unusable, or ambiguous key).
	RecipientDiagError RecipientDiagnosticLevel = "error"
)

// RecipientDiagnosticCode classifies the specific ADR A-13 diagnostic condition.
type RecipientDiagnosticCode string

const (
	// RecipientDiagOK indicates the recipient key is usable in the local keyring.
	RecipientDiagOK RecipientDiagnosticCode = "ok"
	// RecipientDiagMissing indicates the key is absent from both the local keyring and .public-keys/.
	RecipientDiagMissing RecipientDiagnosticCode = "missing"
	// RecipientDiagPubkeyOnly indicates the key exists in .public-keys/ but has not been imported locally.
	RecipientDiagPubkeyOnly RecipientDiagnosticCode = "pubkey_only"
	// RecipientDiagExpired indicates the recipient key or its encryption subkey has expired.
	RecipientDiagExpired RecipientDiagnosticCode = "expired"
	// RecipientDiagRevoked indicates the recipient key or its encryption subkey has been revoked.
	RecipientDiagRevoked RecipientDiagnosticCode = "revoked"
	// RecipientDiagDisabled indicates the recipient key has been disabled or deactivated.
	RecipientDiagDisabled RecipientDiagnosticCode = "disabled"
	// RecipientDiagUnusable indicates the recipient key is invalid, lacks encryption capability, or is untrusted.
	RecipientDiagUnusable RecipientDiagnosticCode = "unusable"
	// RecipientDiagAmbiguous indicates the recipient ID matches more than one usable key.
	RecipientDiagAmbiguous RecipientDiagnosticCode = "ambiguous"
	// RecipientDiagNonCanonical indicates the recipient ID is not stored in canonical fingerprint form.
	RecipientDiagNonCanonical RecipientDiagnosticCode = "non_canonical"
	// RecipientDiagErrorCode indicates an operational error while inspecting recipients.
	RecipientDiagErrorCode RecipientDiagnosticCode = "error"
)

// RecipientDiagnostic describes a single ADR A-13 diagnostic finding for a
// store recipient.
type RecipientDiagnostic struct {
	Level     RecipientDiagnosticLevel `json:"level"`
	Code      RecipientDiagnosticCode  `json:"code"`
	Recipient string                   `json:"recipient,omitempty"`
	Store     string                   `json:"store"`
	Message   string                   `json:"message"`
	ExpiresAt *time.Time               `json:"expires_at,omitempty"`
}

// resolveMountStore normalizes mount ("" or "<root>" for the root store, or a
// configured mount alias), validates the mount alias, rejects unavailable
// mounts without falling through to the root store, and returns the resolved
// leaf store. Caller must hold g.mu (RLock or Lock).
func (g *Gopass) resolveMountStore(mount string) (string, *leaf.Store, error) {
	if g.rs == nil {
		return "", nil, ErrNotInitialized
	}

	mp := mount
	if mp == "<root>" {
		mp = ""
	}
	if mp != "" {
		if err := root.ValidateMountAlias(mp); err != nil {
			return "", nil, fmt.Errorf("invalid mount alias %q: %w", mount, err)
		}
		if uErr, unavailable := g.rs.UnavailableMounts()[mp]; unavailable {
			return "", nil, fmt.Errorf("mount %q is not available: %w", mp, uErr)
		}
	}

	sub, err := g.rs.GetSubStore(mp)
	if err != nil {
		return "", nil, err //nolint:wrapcheck
	}

	return mp, sub, nil
}

func validateRecipientID(id string) (string, error) {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return "", fmt.Errorf("recipient id must not be empty")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("recipient id must not contain control characters")
		}
	}

	return trimmed, nil
}

// Recipients returns the structured recipient list and any subdirectory
// recipient overrides for mount ("" or "<root>" for the root store, or a
// configured mount alias).
//
// It validates the mount alias, never falls through on unavailable mounts, and
// enforces recipients.check v2 hash pinning (returning ErrInvalidRecipientPin
// if an unacknowledged recipient change is present and not approved via
// HostCallbacks.ReviewRecipientPins).
func (g *Gopass) Recipients(ctx context.Context, mount string) (*RecipientList, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	mp, sub, err := g.resolveMountStore(mount)
	if err != nil {
		return nil, err
	}

	ctx = g.decorateContext(ctx)
	if err := sub.VerifyRecipientPins(ctx); err != nil {
		return nil, err //nolint:wrapcheck
	}

	statuses, err := sub.RecipientPinStatuses(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck
	}

	crypto := sub.Crypto()
	if crypto == nil {
		return nil, backend.ErrNoCryptoBackend
	}

	// Collect all unique recipient IDs across root and subdirectory ID files so
	// FormatKeys runs in a single batch.
	seen := make(map[string]struct{})
	uniqueIDs := make([]string, 0)
	for _, st := range statuses {
		for _, id := range st.NewIDs {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			uniqueIDs = append(uniqueIDs, id)
		}
	}

	formatted := crypto.FormatKeys(ctx, uniqueIDs)
	infoByID := make(map[string]RecipientInfo, len(uniqueIDs))
	for _, id := range uniqueIDs {
		kl, findErr := crypto.FindRecipients(ctx, id)
		available := findErr == nil && (len(kl) == 1 || (len(kl) > 1 && backend.NamesKeySet(crypto, id)))
		fp := ""
		if len(kl) == 1 {
			fp = kl[0]
		} else if f := crypto.Fingerprint(ctx, id); f != "" {
			fp = f
		}
		infoByID[id] = RecipientInfo{
			ID:           id,
			Fingerprint:  fp,
			Formatted:    formatted[id],
			KeyAvailable: available,
		}
	}

	res := &RecipientList{
		Mount:  mp,
		Crypto: crypto.Name(),
		IDFile: crypto.IDFile(),
	}

	for _, st := range statuses {
		cleanIDF := filepath.ToSlash(filepath.Clean(st.IDFile))
		recs := make([]RecipientInfo, 0, len(st.NewIDs))
		for _, id := range st.NewIDs {
			recs = append(recs, infoByID[id])
		}

		if !strings.Contains(cleanIDF, "/") {
			res.IDFile = cleanIDF
			res.Recipients = recs

			continue
		}

		res.Subdirs = append(res.Subdirs, SubdirRecipients{
			Dir:        filepath.ToSlash(filepath.Dir(cleanIDF)),
			IDFile:     cleanIDF,
			Recipients: recs,
		})
	}

	slices.SortFunc(res.Subdirs, func(a, b SubdirRecipients) int {
		return strings.Compare(a.Dir, b.Dir)
	})

	return res, nil
}

// AddRecipient adds recipient id to mount ("" or "<root>" for the root store,
// or a configured mount alias) and re-encrypts existing secrets in that mount
// while preserving raw decrypted secret bytes unchanged.
//
// It validates the mount alias, rejects unavailable mounts, and enforces
// monotonic core.readonly.
func (g *Gopass) AddRecipient(ctx context.Context, mount, id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	mp, sub, err := g.resolveMountStore(mount)
	if err != nil {
		return err
	}

	cleanID, err := validateRecipientID(id)
	if err != nil {
		return err
	}

	ctx = g.decorateContext(ctx)
	if config.UserOrStoreBool(config.WithMount(ctx, mp), "core.readonly") {
		return fmt.Errorf("writing to %s is disabled by `core.readonly`", mp)
	}

	if err := drainQueue(ctx); err != nil {
		return err
	}

	// Non-interactive API callers fail closed instead of blocking on stdin prompts.
	if !ctxutil.HasInteractive(ctx) {
		ctx = ctxutil.WithInteractive(ctx, false)
	}
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = out.WithWriter(ctx, io.Discard, io.Discard)

	return sub.AddRecipient(ctx, cleanID) //nolint:wrapcheck
}

// RemoveRecipient removes recipient id from mount ("" or "<root>" for the root
// store, or a configured mount alias) and re-encrypts remaining secrets in that
// mount while preserving raw decrypted secret bytes unchanged.
//
// It validates the mount alias, rejects unavailable mounts, and enforces
// monotonic core.readonly.
func (g *Gopass) RemoveRecipient(ctx context.Context, mount, id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	mp, sub, err := g.resolveMountStore(mount)
	if err != nil {
		return err
	}

	cleanID, err := validateRecipientID(id)
	if err != nil {
		return err
	}

	ctx = g.decorateContext(ctx)
	if config.UserOrStoreBool(config.WithMount(ctx, mp), "core.readonly") {
		return fmt.Errorf("writing to %s is disabled by `core.readonly`", mp)
	}

	if err := drainQueue(ctx); err != nil {
		return err
	}

	if !ctxutil.HasInteractive(ctx) {
		ctx = ctxutil.WithInteractive(ctx, false)
	}
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = out.WithWriter(ctx, io.Discard, io.Discard)

	return sub.RemoveRecipient(ctx, cleanID) //nolint:wrapcheck
}

// DiagnoseRecipients performs a read-only ADR A-13 diagnostic of all recipients
// in mount ("" or "<root>" for the root store, or a configured mount alias),
// reporting missing, expired, revoked, disabled, unusable, ambiguous, and
// non-canonical recipient keys without decrypting any secrets.
func (g *Gopass) DiagnoseRecipients(ctx context.Context, mount string) ([]RecipientDiagnostic, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	_, sub, err := g.resolveMountStore(mount)
	if err != nil {
		return nil, err
	}

	ctx = g.decorateContext(ctx)
	raw := sub.DiagnoseRecipients(ctx)

	diags := make([]RecipientDiagnostic, 0, len(raw))
	for _, d := range raw {
		diag := RecipientDiagnostic{
			Level:     convertDiagnosticLevel(d.Level),
			Code:      convertDiagnosticCode(d.Code),
			Recipient: d.Recipient,
			Store:     d.Store,
			Message:   d.Message,
		}
		if !d.ExpiresAt.IsZero() {
			exp := d.ExpiresAt.UTC()
			diag.ExpiresAt = &exp
		}
		diags = append(diags, diag)
	}

	return diags, nil
}

func convertDiagnosticLevel(l leaf.RecipientDiagnosticLevel) RecipientDiagnosticLevel {
	switch l {
	case leaf.DiagError:
		return RecipientDiagError
	case leaf.DiagWarning:
		return RecipientDiagWarning
	case leaf.DiagInfo:
		return RecipientDiagInfo
	default:
		return RecipientDiagInfo
	}
}

func convertDiagnosticCode(code string) RecipientDiagnosticCode {
	switch code {
	case leaf.DiagCodeOK:
		return RecipientDiagOK
	case leaf.DiagCodeMissing:
		return RecipientDiagMissing
	case leaf.DiagCodePubkeyOnly:
		return RecipientDiagPubkeyOnly
	case leaf.DiagCodeExpired:
		return RecipientDiagExpired
	case leaf.DiagCodeRevoked:
		return RecipientDiagRevoked
	case leaf.DiagCodeDisabled:
		return RecipientDiagDisabled
	case leaf.DiagCodeUnusable:
		return RecipientDiagUnusable
	case leaf.DiagCodeAmbiguous:
		return RecipientDiagAmbiguous
	case leaf.DiagCodeNonCanonical:
		return RecipientDiagNonCanonical
	default:
		return RecipientDiagErrorCode
	}
}

// RecipientPinStatuses inspects every recipient ID file (root and
// subdirectories) in mount ("" or "<root>" for the root store, or a configured
// mount alias) and returns its locally pinned vs. current v2 hash state.
func (g *Gopass) RecipientPinStatuses(ctx context.Context, mount string) ([]RecipientPinStatus, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	_, sub, err := g.resolveMountStore(mount)
	if err != nil {
		return nil, err
	}

	ctx = g.decorateContext(ctx)
	statuses, err := sub.RecipientPinStatuses(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck
	}

	return convertPinStatuses(statuses), nil
}

// AckRecipients updates the local user-global v2 recipient hash pins for mount
// ("" or "<root>" for the root store, or a configured mount alias).
//
// Callers should pass the snapshot previously returned by RecipientPinStatuses
// as expected so AckRecipients performs full TOCTOU verification and fails with
// ErrInvalidRecipientPin if any recipient ID file was added, removed, or
// modified concurrently during user review.
func (g *Gopass) AckRecipients(ctx context.Context, mount string, expected ...RecipientPinStatus) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	mp, sub, err := g.resolveMountStore(mount)
	if err != nil {
		return err
	}

	leafExpected := make([]leaf.RecipientPinStatus, 0, len(expected))
	seenFiles := make(map[string]struct{}, len(expected))
	for _, st := range expected {
		if st.Store != "" && st.Store != mp {
			return fmt.Errorf("recipient pin status belongs to mount %q, expected %q: %w", st.Store, mp, ErrInvalidRecipientPin)
		}
		cleanIDF := filepath.ToSlash(filepath.Clean(st.IDFile))
		if cleanIDF == "" || cleanIDF == "." || st.NewHash == "" {
			return fmt.Errorf("invalid expected recipient pin status for %q: %w", st.IDFile, ErrInvalidRecipientPin)
		}
		if _, dup := seenFiles[cleanIDF]; dup {
			return fmt.Errorf("duplicate expected recipient pin status for %q: %w", cleanIDF, ErrInvalidRecipientPin)
		}
		seenFiles[cleanIDF] = struct{}{}

		leafExpected = append(leafExpected, leaf.RecipientPinStatus{
			Store:      mp,
			Crypto:     st.Crypto,
			IDFile:     cleanIDF,
			PinKey:     st.PinKey,
			OldHash:    st.OldHash,
			NewHash:    st.NewHash,
			OldIDs:     slices.Clone(st.OldIDs),
			NewIDs:     slices.Clone(st.NewIDs),
			HasChanges: st.HasChanges,
		})
	}

	ctx = g.decorateContext(ctx)

	return sub.AckRecipients(ctx, leafExpected...) //nolint:wrapcheck
}
