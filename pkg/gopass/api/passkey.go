package api

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/gopasspw/gopass/pkg/passkey"
)

// PasskeyInfo describes non-secret metadata for a WebAuthn passkey stored in
// the password store. Private key material is never exposed in this DTO.
type PasskeyInfo struct {
	Name            string     `json:"name"`
	Mount           string     `json:"mount,omitempty"`
	CredentialID    string     `json:"credential_id"`
	RPID            string     `json:"rp_id"`
	UserHandle      string     `json:"user_handle,omitempty"`
	UserName        string     `json:"user_name,omitempty"`
	UserDisplayName string     `json:"user_display_name,omitempty"`
	Label           string     `json:"label"`
	Algorithm       string     `json:"algorithm,omitempty"`
	SignCount       uint32     `json:"sign_count"`
	BackupEligible  bool       `json:"backup_eligible"`
	BackupState     bool       `json:"backup_state"`
	Created         *time.Time `json:"created,omitempty"`
}

// PasskeyStore returns a *passkey.Store backed by this Gopass instance with
// its configured store context and HostCallbacks applied.
func (g *Gopass) PasskeyStore(ctx context.Context) (*passkey.Store, error) {
	dctx, err := g.decoratedPasskeyContext(ctx)
	if err != nil {
		return nil, err
	}

	return passkey.NewStore(dctx, g), nil
}

// PasskeyAuthenticator returns a *passkey.Authenticator backed by this Gopass
// instance using consent to authorize every WebAuthn ceremony.
func (g *Gopass) PasskeyAuthenticator(ctx context.Context, consent passkey.ConsentFunc) (*passkey.Authenticator, error) {
	ps, err := g.PasskeyStore(ctx)
	if err != nil {
		return nil, err
	}

	return passkey.NewAuthenticator(ps, consent), nil
}

// Passkeys returns non-secret metadata for stored WebAuthn passkeys.
//
// Pass no rpID arguments (or an empty string) to list all discoverable
// passkeys, or pass one or more Relying Party IDs to filter the result.
// Private key material is never included in the returned PasskeyInfo slice.
//
// As with passkey.Store.List, malformed or unreadable passkey entries are
// skipped and reported in the returned error alongside any valid entries that
// could be loaded.
func (g *Gopass) Passkeys(ctx context.Context, rpID ...string) ([]PasskeyInfo, error) {
	dctx, err := g.decoratedPasskeyContext(ctx)
	if err != nil {
		return nil, err
	}

	ps := passkey.NewStore(dctx, g)

	// Normalize requested RP IDs: empty/no args means list all.
	targets := make([]string, 0, max(len(rpID), 1))
	if len(rpID) == 0 {
		targets = append(targets, "")
	} else {
		listAll := false
		seenRP := make(map[string]struct{}, len(rpID))
		for _, id := range rpID {
			norm := strings.ToLower(strings.TrimSpace(id))
			if norm == "" {
				listAll = true

				break
			}
			if _, dup := seenRP[norm]; dup {
				continue
			}
			seenRP[norm] = struct{}{}
			targets = append(targets, norm)
		}
		if listAll {
			targets = []string{""}
		}
	}

	var (
		allEntries []passkey.Entry
		errs       []error
	)
	for _, target := range targets {
		entries, listErr := ps.List(dctx, target)
		if listErr != nil {
			errs = append(errs, listErr)
		}
		allEntries = append(allEntries, entries...)
	}

	type dedupKey struct {
		name   string
		credID string
	}
	seen := make(map[dedupKey]struct{}, len(allEntries))
	infos := make([]PasskeyInfo, 0, len(allEntries))

	g.mu.RLock()
	if g.rs == nil {
		g.mu.RUnlock()

		return nil, ErrNotInitialized
	}
	for _, entry := range allEntries {
		if entry.Credential == nil {
			continue
		}
		cred := entry.Credential
		credID := passkey.Base64URL(cred.ID).String()
		dk := dedupKey{name: entry.Name, credID: credID}
		if _, dup := seen[dk]; dup {
			continue
		}
		seen[dk] = struct{}{}

		info := PasskeyInfo{
			Name:            entry.Name,
			Mount:           g.rs.MountPoint(entry.Name),
			CredentialID:    credID,
			RPID:            cred.RPID,
			UserHandle:      passkey.Base64URL(cred.UserHandle).String(),
			UserName:        cred.UserName,
			UserDisplayName: cred.UserDisplayName,
			Label:           cred.Label(),
			Algorithm:       cred.Algorithm().String(),
			SignCount:       cred.SignCount,
			BackupEligible:  cred.BackupEligible,
			BackupState:     cred.BackupState,
		}
		if !cred.Created.IsZero() {
			created := cred.Created.UTC()
			info.Created = &created
		}
		infos = append(infos, info)
	}
	g.mu.RUnlock()

	slices.SortFunc(infos, func(a, b PasskeyInfo) int {
		if c := strings.Compare(a.RPID, b.RPID); c != 0 {
			return c
		}
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}

		return strings.Compare(a.CredentialID, b.CredentialID)
	})

	return infos, errors.Join(errs...)
}

func (g *Gopass) decoratedPasskeyContext(ctx context.Context) (context.Context, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return nil, ErrNotInitialized
	}

	return g.decorateContext(ctx), nil
}
