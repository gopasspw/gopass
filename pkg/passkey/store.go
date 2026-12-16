package passkey

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
)

const (
	// SecretKey is the key of the lines of a secret that hold a credential.
	// A secret can have any number of such lines, each line is one
	// self-contained credential encoded as JSON.
	SecretKey = "passkey"
	// Folder is the name of the folder credentials are looked up in. The
	// secrets directly below "passkeys/<rp id>/" hold the credentials of the
	// Relying Party with that ID.
	Folder = "passkeys"
	// maxCandidatesPerRP caps the number of secret files decrypted for a
	// single Relying Party lookup to bound decryption work.
	maxCandidatesPerRP = 64
)

// SecretStore is the part of a password store that is needed to persist
// credentials. It is satisfied by gopass.Store.
//
// To allow writes to reuse a different secret path, a store can additionally
// implement SameRecipientScope(context.Context, string, string) bool and
// Exists(context.Context, string) bool. The scope check must verify that both
// paths would use the same mount and recipient file, even for a new secret.
type SecretStore interface {
	// List returns the names of all secrets.
	List(ctx context.Context) ([]string, error)
	// Get returns the decrypted secret with the given name.
	Get(ctx context.Context, name, revision string) (gopass.Secret, error)
	// Set creates or updates the secret with the given name.
	Set(ctx context.Context, name string, sec gopass.Byter) error
}

type scopedSecretStore interface {
	SameRecipientScope(ctx context.Context, a, b string) bool
	Exists(ctx context.Context, name string) bool
}

type pathStore interface {
	Path() string
}

// Entry is a credential and the name of the secret that holds it.
type Entry struct {
	// Name is the name of the secret.
	Name string
	// Credential is the credential.
	Credential *Credential
	// Warning is set by a ceremony that wrote the credential if the store
	// reported a failure after the credential was written, see
	// [ErrNotSynced]. The ceremony succeeded nevertheless.
	Warning error
}

// Store persists credentials in a password store.
//
// A credential is a line of the form "passkey: <json>" in a secret named
// "passkeys/<rp id>/<account>". The name of a secret is not encrypted, so the
// secrets that may hold a credential for a Relying Party can be found without
// decrypting anything. The credentials themselves, including the RP ID they
// are bound to, are only ever taken from the encrypted content.
//
// The folder may also live deeper in the tree, e.g. in a mounted store shared
// with a team: "team/passkeys/<rp id>/<account>" is found as well. New
// credentials are only ever written below the configured prefix. They are
// encrypted for whoever has access to that part of the password store.
//
// The password store offers no transactions. A Store reads a secret right
// before it changes it, but two processes changing the same secret at the
// very same time can still overwrite each other.
type Store struct {
	store             SecretStore
	prefix            string
	scope             scopedSecretStore
	discoverAllMounts bool
	mu                sync.RWMutex
}

// NewStore returns a Store that keeps credentials in s. New credentials are
// written below the folder configured as "passkey.prefix", or below
// "passkeys" if that is not set.
//
// The config keys of this package are only read from the configs the user
// controls, never from the config of a store: that is versioned with the
// store, and whoever can push to the store could otherwise redirect new
// credentials to another folder or claim user verification.
func NewStore(ctx context.Context, s SecretStore) *Store {
	scope, _ := s.(scopedSecretStore)

	return &Store{
		store:             s,
		prefix:            prefixFromConfig(ctx),
		scope:             scope,
		discoverAllMounts: DiscoverAllMountsEnabled(ctx),
	}
}

// DiscoverAllMountsEnabled reports whether passkeys outside the configured
// prefix (such as in shared mounted stores) are discovered automatically,
// according to the config key "passkey.discover-all-mounts". See [NewStore]
// for where the key is read from.
func DiscoverAllMountsEnabled(ctx context.Context) bool {
	return config.UserBool(ctx, "passkey.discover-all-mounts")
}

func (s *Store) lockStore() (func(), error) {
	s.mu.Lock()

	var storePath string
	if ps, ok := s.store.(pathStore); ok {
		storePath = ps.Path()
	}

	unlockFile, err := acquireStoreLock(storePath)
	if err != nil {
		s.mu.Unlock()

		return nil, err
	}

	return func() {
		unlockFile()
		s.mu.Unlock()
	}, nil
}

func prefixFromConfig(ctx context.Context) string {
	prefix := path.Clean("/" + config.UserString(ctx, "passkey.prefix"))[1:]
	if prefix == "" {
		return Folder
	}

	return prefix
}

// Prefix returns the folder new credentials are written to.
func (s *Store) Prefix() string {
	return s.prefix
}

// SignCounterEnabled reports whether new credentials should maintain a
// signature counter according to the config key "passkey.signcount". See
// [NewStore] for where the key is read from.
func SignCounterEnabled(ctx context.Context) bool {
	return config.UserBool(ctx, "passkey.signcount")
}

// get reads the secret with the given name as it is stored.
func (s *Store) get(ctx context.Context, name string) (gopass.Secret, error) {
	// A password that is a reference to another secret must not be resolved:
	// a secret that is written back would lose the reference.
	return s.store.Get(ctxutil.WithFollowRef(ctx, false), name, "latest") //nolint:wrapcheck
}

// UserVerificationEnabled reports whether a ceremony the user confirmed is
// reported as user verified, according to the config key
// "passkey.user-verification". See [ConsentByConfirmation], and [NewStore]
// for where the key is read from.
func UserVerificationEnabled(ctx context.Context) bool {
	return config.UserBool(ctx, "passkey.user-verification")
}

// rpIDOf returns the RP ID folder encoded in the name of a secret and whether
// the name denotes a secret that may hold credentials at all. Names are
// compared without regard to case, because not all file systems tell them
// apart.
func (s *Store) rpIDOf(name string) (string, bool) {
	// <parent>/<rp id>/<account>
	dir, account, found := cutLast(name)
	if !found || account == "" {
		return "", false
	}

	parent, rpID, found := cutLast(dir)
	if !found || rpID == "" {
		return "", false
	}

	if strings.EqualFold(parent, s.prefix) {
		return strings.ToLower(rpID), true
	}

	_, folder, _ := cutLast(parent)
	if s.discoverAllMounts && strings.EqualFold(folder, Folder) {
		return strings.ToLower(rpID), true
	}

	return "", false
}

// IsPasskeyName reports whether a name matches the passkey storage layout
// enabled for this store: <prefix>/<rp id>/<account>, and when
// passkey.discover-all-mounts is enabled, <any folder>/passkeys/<rp id>/<account>.
// It does not read the secret or check whether it contains a passkey.
func (s *Store) IsPasskeyName(name string) bool {
	_, ok := s.rpIDOf(name)

	return ok
}

// Owns reports whether a secret is in the exact configured prefix and has a
// canonical RP ID in its path.
func (s *Store) Owns(name string) bool {
	return name != "" && name == s.canonicalName(name)
}

// canonicalName returns the spelling used for new credentials. The account
// part is left alone because it is not an RP ID.
func (s *Store) canonicalName(name string) string {
	dir, account, _ := cutLast(name)
	parent, rpID, found := cutLast(dir)
	if !found || rpID == "" || account == "" || !strings.EqualFold(parent, s.prefix) {
		return ""
	}

	return s.secretName(strings.ToLower(rpID), account)
}

func (s *Store) secretName(rpID, account string) string {
	return s.prefix + "/" + rpIDFolder(rpID) + "/" + account
}

// rpIDFolder returns the safe folder name for an RP ID, escaping Windows
// reserved DOS device names so single-label or prefixed RP IDs like "con" or
// "nul.example" can be stored on every platform.
func rpIDFolder(rpID string) string {
	rpID = strings.ToLower(rpID)
	if isWindowsReservedName(rpID) {
		return "_" + rpID
	}

	return rpID
}

func (s *Store) sameWriteScope(ctx context.Context, a, b string) bool {
	return a == b || (s.scope != nil && s.scope.SameRecipientScope(ctx, a, b))
}

func (s *Store) isAccountPath(ctx context.Context, name string) bool {
	canonical := s.canonicalName(name)

	return canonical != "" && s.sameWriteScope(ctx, name, canonical)
}

// cutLast splits a secret name at its last separator.
func cutLast(name string) (string, string, bool) {
	i := strings.LastIndex(name, "/")
	if i < 0 {
		return "", name, false
	}

	return name[:i], name[i+1:], true
}

// Names returns the names of the secrets that may hold credentials for the
// Relying Party. All such secrets are returned if rpID is empty. Nothing is
// decrypted. Secrets below the prefix come first.
func (s *Store) Names(ctx context.Context, rpID string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.namesLocked(ctx, rpID)
}

func (s *Store) namesLocked(ctx context.Context, rpID string) ([]string, error) {
	rpID = strings.ToLower(rpID)
	wantDir := ""
	if rpID != "" {
		wantDir = rpIDFolder(rpID)
	}

	all, err := s.store.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list secrets: %w", err)
	}

	names := make([]string, 0, 8)
	for _, name := range all {
		id, ok := s.rpIDOf(name)
		if !ok {
			continue
		}

		if !s.discoverAllMounts && s.scope != nil && !s.isAccountPath(ctx, name) {
			continue
		}

		if rpID != "" && id != wantDir && id != rpID {
			continue
		}

		names = append(names, name)
	}

	priority := make(map[string]int, len(names))
	for _, name := range names {
		switch {
		case s.Owns(name):
			priority[name] = 0
		case s.isAccountPath(ctx, name):
			priority[name] = 1
		default:
			priority[name] = 2
		}
	}
	slices.SortFunc(names, func(a, b string) int {
		if a, b := priority[a], priority[b]; a != b {
			return a - b
		}

		return strings.Compare(a, b)
	})

	return names, nil
}

// List returns the credentials of a Relying Party, or all credentials if
// rpID is empty. The secrets holding them are decrypted.
//
// What can not be read or parsed does not make the call fail: it is skipped
// and reported in the returned error, together with the credentials that
// could be loaded.
func (s *Store) List(ctx context.Context, rpID string) ([]Entry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	names, err := s.namesLocked(ctx, rpID)
	if err != nil {
		return nil, err
	}

	return s.loadLocked(ctx, names, rpID)
}

// load decrypts the secrets with the given names, which must be names
// returned by [Store.Names], and returns their credentials. See [Store.List].
func (s *Store) load(ctx context.Context, names []string, filterRPID string) ([]Entry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.loadLocked(ctx, names, filterRPID)
}

func (s *Store) loadLocked(ctx context.Context, names []string, filterRPID string) ([]Entry, error) {
	filterRPID = strings.ToLower(filterRPID)

	var errs []error

	counts := make(map[string]int)
	capped := make(map[string]bool)

	entries := make([]Entry, 0, min(len(names), maxCandidatesPerRP))
	for _, name := range names {
		nameID, _ := s.rpIDOf(name)
		if counts[nameID] >= maxCandidatesPerRP {
			if !capped[nameID] {
				capped[nameID] = true
				errs = append(errs, fmt.Errorf("too many passkey secrets for %q: decrypted only the first %d", nameID, maxCandidatesPerRP))
			}

			continue
		}
		counts[nameID]++

		sec, err := s.get(ctx, name)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to read %q: %w", name, err))

			continue
		}

		creds, err := FromSecret(sec)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %q: %w", name, err))
		}

		for _, cred := range creds {
			// The name of a secret is only an index. What a credential is
			// bound to is decided by its encrypted content alone.
			if rpIDFolder(cred.RPID) != nameID && cred.RPID != nameID {
				errs = append(errs, fmt.Errorf("%w: %q holds a passkey for %q", ErrInvalidCredential, name, cred.RPID))

				continue
			}

			if filterRPID != "" && cred.RPID != filterRPID {
				continue
			}

			entries = append(entries, Entry{Name: name, Credential: cred})
		}
	}

	return entries, errors.Join(errs...)
}

// Load returns the credentials stored in the secret with the given name,
// wherever it is located. Only this secret is decrypted. A secret that holds
// no credentials results in neither entries nor an error.
//
// Unlike [Store.List], Load does not compare the RP ID of a credential with
// the name of the secret. The caller chose the secret, and a credential is
// bound to the RP ID it holds. Lines that can not be parsed are reported in
// the returned error, wrapping [ErrInvalidCredential], together with the
// credentials of the lines that could.
func (s *Store) Load(ctx context.Context, name string) ([]Entry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	sec, err := s.get(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("failed to read %q: %w", name, err)
	}

	creds, err := FromSecret(sec)

	entries := make([]Entry, 0, len(creds))
	for _, cred := range creds {
		entries = append(entries, Entry{Name: name, Credential: cred})
	}

	if err != nil {
		return entries, fmt.Errorf("failed to parse %q: %w", name, err)
	}

	return entries, nil
}

// FromSecret returns the credentials stored in a secret. Lines that can not
// be parsed are reported in the returned error, together with the
// credentials of the lines that could.
func FromSecret(sec gopass.Secret) ([]*Credential, error) {
	values, found := sec.Values(SecretKey)
	if !found {
		return nil, nil
	}

	var errs []error

	creds := make([]*Credential, 0, len(values))
	for _, v := range values {
		// A line without a value is not skipped: it is not understood, and
		// what is not understood must not be dropped when the secret is
		// written.
		cred, err := Decode([]byte(strings.TrimSpace(v)))
		if err != nil {
			errs = append(errs, err)

			continue
		}

		creds = append(creds, cred)
	}

	return creds, errors.Join(errs...)
}

// ToSecret replaces the credentials stored in a secret. Everything else in
// the secret is left alone.
func ToSecret(sec gopass.Secret, creds []*Credential) error {
	lines := make([]string, 0, len(creds))
	for _, cred := range creds {
		buf, err := cred.Encode()
		if err != nil {
			return err
		}

		lines = append(lines, string(buf))
	}

	sec.Del(SecretKey)

	if len(lines) == 0 {
		return nil
	}

	// Lines are appended. A secret that was not parsed but assembled may
	// lack the line break that keeps the first one apart from what is there.
	if buf := sec.Bytes(); len(buf) > 0 && buf[len(buf)-1] != '\n' {
		w, ok := sec.(io.Writer)
		if !ok {
			return fmt.Errorf("secret does not end with a line break")
		}

		if _, err := w.Write([]byte("\n")); err != nil {
			return fmt.Errorf("failed to add passkey to secret: %w", err)
		}
	}

	for _, line := range lines {
		if err := sec.Add(SecretKey, line); err != nil {
			return fmt.Errorf("failed to add passkey to secret: %w", err)
		}
	}

	return nil
}

// Put stores a credential and returns the name of the secret it was written
// to.
//
// All credentials of a user account are kept in one secret. A credential is
// added to the secret below the prefix that already holds credentials of its
// account, or to a new one named after the user. Credentials that are already
// there are never removed, with one exception: a credential with the same ID
// is replaced, so that storing a credential twice does not duplicate it.
//
// An error wrapping [ErrNotSynced] is returned together with the name if the
// credential was written but the store reported a failure afterwards.
func (s *Store) Put(ctx context.Context, cred *Credential) (string, error) {
	return s.put(ctx, cred, false)
}

// PutOverwrite stores a credential like [Store.Put], but allows replacing an
// existing credential with the same RP ID and credential ID even if its key,
// user handle, or signature counter differs.
func (s *Store) PutOverwrite(ctx context.Context, cred *Credential) (string, error) {
	return s.put(ctx, cred, true)
}

func (s *Store) put(ctx context.Context, cred *Credential, overwrite bool) (string, error) {
	if err := cred.validate(); err != nil {
		return "", err
	}

	unlock, err := s.lockStore()
	if err != nil {
		return "", err
	}
	defer unlock()

	names, err := s.namesLocked(ctx, cred.RPID)
	if err != nil {
		return "", err
	}
	existing := s.accountSecret(ctx, names, cred.RPID, cred.UserHandle)
	target, err := s.writeTargetLocked(ctx, names, cred, existing)
	if err != nil {
		return "", err
	}

	return s.putToLocked(ctx, cred, target, overwrite)
}

// writeTarget chooses the exact name before a registration prompts for consent.
func (s *Store) writeTarget(ctx context.Context, names []string, cred *Credential, existing string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.writeTargetLocked(ctx, names, cred, existing)
}

func (s *Store) writeTargetLocked(ctx context.Context, names []string, cred *Credential, existing string) (string, error) {
	baseAccount := accountName(cred)
	dest := s.secretName(cred.RPID, baseAccount)
	if existing != "" && s.sameWriteScope(ctx, existing, dest) {
		return existing, nil
	}

	target, collision, err := s.resolveCandidateTarget(ctx, names, cred, dest)
	if err != nil {
		return "", err
	}
	if !collision {
		return target, nil
	}

	// Another account already occupies this sanitized filename. Disambiguate
	// deterministically with a short hash of the user handle so distinct
	// accounts do not silently merge into one secret.
	disambiguated := s.secretName(cred.RPID, disambiguateAccountName(baseAccount, cred.UserHandle))
	target, collision, err = s.resolveCandidateTarget(ctx, names, cred, disambiguated)
	if err != nil {
		return "", err
	}
	if collision {
		return "", fmt.Errorf("cannot safely write %q: destination is occupied by another account", disambiguated)
	}

	return target, nil
}

func (s *Store) resolveCandidateTarget(ctx context.Context, names []string, cred *Credential, dest string) (string, bool, error) {
	var occupied string
	if slices.Contains(names, dest) {
		occupied = dest
	} else {
		for _, name := range names {
			if strings.EqualFold(name, dest) && s.sameWriteScope(ctx, name, dest) {
				occupied = name

				break
			}
			// A custom store without a scope or existence check might also
			// normalize spellings that EqualFold does not consider equivalent.
			if s.scope == nil && mayAlias(name, dest) {
				return "", false, fmt.Errorf("cannot safely reuse %q for %q without recipient scope information", name, dest)
			}
		}
	}

	if occupied == "" {
		if s.scope != nil && s.scope.Exists(ctx, dest) {
			return "", false, fmt.Errorf("cannot safely write %q: it aliases an existing secret", dest)
		}

		return dest, false, nil
	}

	sec, err := s.get(ctx, occupied)
	if err != nil {
		return "", false, fmt.Errorf("failed to read %q: %w", occupied, err)
	}

	creds, err := FromSecret(sec)
	if err != nil {
		return "", false, fmt.Errorf("failed to parse %q: %w", occupied, err)
	}

	// A secret with no passkeys (e.g. a password-only entry) or one already
	// belonging to the same user handle can be safely reused.
	if len(creds) == 0 || slices.ContainsFunc(creds, func(c *Credential) bool {
		return c.RPID == cred.RPID && bytes.Equal(c.UserHandle, cred.UserHandle)
	}) {
		return occupied, false, nil
	}

	return "", true, nil
}

func disambiguateAccountName(base string, handle []byte) string {
	sum := sha256.Sum256(handle)
	suffix := "-" + hex.EncodeToString(sum[:4])
	if len(base)+len(suffix) > maxNameLen {
		base = strings.ToValidUTF8(base[:maxNameLen-len(suffix)], "")
		base = strings.TrimRight(base, ". ")
	}
	if base == "" {
		return hex.EncodeToString(sum[:8])
	}

	return base + suffix
}

func mayAlias(a, b string) bool {
	// Some stores normalize paths with ToLower, which is not the same as
	// EqualFold (for example U+0130 and i).
	return strings.EqualFold(a, b) || strings.ToLower(a) == strings.ToLower(b) //nolint:staticcheck
}

// putTo writes only the path chosen by writeTarget, never a substitute.
func (s *Store) putTo(ctx context.Context, cred *Credential, target string) (string, error) {
	unlock, err := s.lockStore()
	if err != nil {
		return "", err
	}
	defer unlock()

	return s.putToLocked(ctx, cred, target, false)
}

func (s *Store) putToLocked(ctx context.Context, cred *Credential, target string, overwrite bool) (string, error) {
	encoded, err := cred.Encode()
	if err != nil {
		return "", err
	}

	dest := s.secretName(cred.RPID, accountName(cred))
	disambiguated := s.secretName(cred.RPID, disambiguateAccountName(accountName(cred), cred.UserHandle))
	if target != disambiguated && !s.sameWriteScope(ctx, target, dest) {
		return "", fmt.Errorf("recipient scope for %q changed before writing the passkey", target)
	}
	if target == disambiguated && s.scope != nil && !s.scope.SameRecipientScope(ctx, target, dest) {
		return "", fmt.Errorf("recipient scope for %q changed before writing the passkey", target)
	}

	return s.modifyLocked(ctx, target, true, func(creds []*Credential) ([]*Credential, bool, error) {
		var stored, changed bool
		// A credential takes the place of the one it replaces, so that
		// storing it again leaves the secret as it is, while refusing silent
		// replacement with a different key/handle or counter downgrade.
		for i, c := range creds {
			if c.RPID != cred.RPID || !bytes.Equal(c.ID, cred.ID) {
				continue
			}
			stored = true

			if !overwrite {
				if !sameCredential(c, cred) {
					return nil, false, fmt.Errorf("%w: secret %q already contains a different passkey with the same credential ID", ErrCredentialConflict, target)
				}
				if c.Counting() && cred.SignCount < c.SignCount {
					return nil, false, fmt.Errorf("%w: refusing to downgrade signature counter in %q from %d to %d", ErrCredentialConflict, target, c.SignCount, cred.SignCount)
				}
			}

			current, err := c.Encode()
			if err != nil {
				return nil, false, err
			}
			if !bytes.Equal(current, encoded) {
				creds[i] = cred
				changed = true
			}
		}

		if stored {
			return creds, changed, nil
		}

		return append(creds, cred), true, nil
	})
}

// AccountSecret returns the name of the secret below the prefix that holds
// the credentials of a user account, if there is one. It is the secret a new
// credential for the account is written to, see [Store.Put].
func (s *Store) AccountSecret(ctx context.Context, rpID string, userHandle []byte) (string, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rpID = strings.ToLower(rpID)
	names, err := s.namesLocked(ctx, rpID)
	if err != nil {
		return "", false, err
	}

	name := s.accountSecret(ctx, names, rpID, userHandle)

	return name, name != "", nil
}

func (s *Store) accountSecret(ctx context.Context, names []string, rpID string, userHandle []byte) string {
	for _, name := range names {
		// Only secrets below the prefix are candidates for an update.
		// Secrets in other folders may be shared with other people, who must
		// not end up with a credential that was created for this user alone.
		if !s.isAccountPath(ctx, name) {
			continue
		}

		sec, err := s.get(ctx, name)
		if err != nil {
			debug.Log("skipping unreadable passkey secret %s: %s", name, err)

			continue
		}

		creds, err := FromSecret(sec)
		if err != nil {
			debug.Log("skipping malformed passkeys in %s: %s", name, err)
		}

		if slices.ContainsFunc(creds, func(c *Credential) bool {
			return c.RPID == rpID && bytes.Equal(c.UserHandle, userHandle)
		}) {
			return name
		}
	}

	return ""
}

// accountIn returns the account secret of a user account among entries
// loaded by [Store.List]. It is what [Store.AccountSecret] returns for the
// same state of the store.
func (s *Store) accountIn(ctx context.Context, entries []Entry, rpID string, userHandle []byte) (string, bool) {
	for _, e := range entries {
		if e.Credential.RPID == rpID && bytes.Equal(e.Credential.UserHandle, userHandle) && s.isAccountPath(ctx, e.Name) {
			return e.Name, true
		}
	}

	return "", false
}

// FindUser returns a credential of the user account with the given name at
// a Relying Party, if one is stored in the secret below the prefix that is
// named after the user. That is the secret the credentials of a new account
// are written to, see [Store.Put]. Only this secret is decrypted.
func (s *Store) FindUser(ctx context.Context, rpID, userName string) (*Credential, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rpID = strings.ToLower(rpID)
	account := sanitizeName(userName)
	if account == "" {
		return nil, false
	}

	names, err := s.namesLocked(ctx, rpID)
	if err != nil {
		debug.Log("failed to list the passkeys of %s: %s", rpID, err)

		return nil, false
	}

	want := s.secretName(rpID, account)

	i := slices.Index(names, want)
	if i < 0 {
		i = slices.IndexFunc(names, func(n string) bool {
			return strings.EqualFold(n, want) && s.sameWriteScope(ctx, n, want)
		})
	}
	if i < 0 {
		return nil, false
	}

	entries, err := s.loadLocked(ctx, names[i:i+1], rpID)
	if err != nil {
		debug.Log("failed to read some passkeys in %q: %s", names[i], err)
	}

	for _, e := range entries {
		if e.Credential.UserName == userName {
			return e.Credential, true
		}
	}

	return nil, false
}

// Advance increments the signature counter of a credential in the secret
// with the given name, and returns the credential as it is stored now. The
// counter is read from the store right before it is written back, so that an
// assertion is never signed with a counter that was not persisted.
//
// The credential in the store must still be the given one: the same key for
// the same account. Otherwise nothing is written.
//
// An error wrapping [ErrNotSynced] is returned together with the credential
// if the counter was written but the store reported a failure afterwards.
func (s *Store) Advance(ctx context.Context, name string, cred *Credential) (*Credential, error) {
	unlock, err := s.lockStore()
	if err != nil {
		return nil, err
	}
	defer unlock()

	var stored *Credential

	_, err = s.modifyLocked(ctx, name, false, func(creds []*Credential) ([]*Credential, bool, error) {
		i := slices.IndexFunc(creds, func(c *Credential) bool { return bytes.Equal(c.ID, cred.ID) })
		if i < 0 {
			return nil, false, fmt.Errorf("%w in %q", ErrNoCredentials, name)
		}

		if !sameCredential(creds[i], cred) {
			return nil, false, fmt.Errorf("%w in %q: the passkey was replaced", ErrNoCredentials, name)
		}

		counting := creds[i].Counting()
		if err := creds[i].Advance(); err != nil {
			return nil, false, err
		}
		stored = creds[i]

		return creds, counting, nil
	})
	if err != nil && !errors.Is(err, ErrNotSynced) {
		return nil, err
	}

	return stored, err
}

// sameCredential reports whether two credentials are the same key of the
// same user account.
func sameCredential(a, b *Credential) bool {
	if a.RPID != b.RPID || !bytes.Equal(a.ID, b.ID) || !bytes.Equal(a.UserHandle, b.UserHandle) {
		return false
	}

	ka, errA := a.PublicKey()
	kb, errB := b.PublicKey()

	return errA == nil && errB == nil && bytes.Equal(ka, kb)
}

// Remove deletes the credential with the given ID from the secret with the
// given name and returns the number of credentials left in the secret. The
// secret itself is kept, even if no credential is left.
//
// An error wrapping [ErrNotSynced] is returned together with the number if
// the credential was removed but the store reported a failure afterwards.
func (s *Store) Remove(ctx context.Context, name string, id []byte) (int, error) {
	unlock, err := s.lockStore()
	if err != nil {
		return 0, err
	}
	defer unlock()

	left := 0

	_, err = s.modifyLocked(ctx, name, false, func(creds []*Credential) ([]*Credential, bool, error) {
		n := len(creds)
		creds = slices.DeleteFunc(creds, func(c *Credential) bool { return bytes.Equal(c.ID, id) })

		if len(creds) == n {
			return nil, false, fmt.Errorf("%w in %q", ErrNoCredentials, name)
		}
		left = len(creds)

		return creds, true, nil
	})
	if err != nil && !errors.Is(err, ErrNotSynced) {
		return 0, err
	}

	return left, err
}

// modifyLocked applies fn to the credentials of the secret with the given name
// and writes the result back. Callers must hold the store lock. Anything else
// the secret contains is kept. The secret is created if requested and it does
// not exist. The exact name is returned on success. It is also returned with
// an error wrapping ErrNotSynced. If fn reports no change, the secret is left
// byte for byte as it was.
func (s *Store) modifyLocked(ctx context.Context, name string, create bool, fn func([]*Credential) ([]*Credential, bool, error)) (string, error) {
	all, err := s.store.List(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to list secrets: %w", err)
	}

	// Whether the secret exists is decided by the list of secrets, not by
	// trying to read it: a secret that exists but can not be decrypted must
	// never be mistaken for a new one and overwritten. Also reject any
	// physical alias not represented by this exact name in List.
	sec := secrets.New()
	creds := []*Credential{}

	exists := slices.Contains(all, name)
	if !exists {
		if !create {
			return "", fmt.Errorf("%w in %q", ErrNoCredentials, name)
		}
		if s.scope != nil && s.scope.Exists(ctx, name) {
			return "", fmt.Errorf("cannot safely write %q: it aliases an existing secret", name)
		}
	}

	if exists {
		sec, err = s.get(ctx, name)
		if err != nil {
			return "", fmt.Errorf("failed to read %q: %w", name, err)
		}

		// Writing drops lines that could not be parsed. Refuse to change a
		// secret that is not fully understood.
		creds, err = FromSecret(sec)
		if err != nil {
			return "", fmt.Errorf("failed to parse %q: %w", name, err)
		}
	}

	creds, changed, err := fn(creds)
	if err != nil {
		return "", err
	}
	if !changed {
		return name, nil
	}

	before := bytes.Clone(sec.Bytes())

	if err := ToSecret(sec, creds); err != nil {
		return "", err
	}

	// Stores refuse to write a secret that did not change. Not having to
	// write is a success, e.g. when a credential is imported twice.
	if exists && bytes.Equal(before, sec.Bytes()) {
		return name, nil
	}

	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("not writing %q: %w", name, err)
	}

	if err := s.store.Set(ctx, name, sec); err != nil {
		// A store also reports what goes wrong after a secret was written,
		// like a push to a remote that is not reachable. That must not be
		// mistaken for a secret that was not stored: a passkey would be
		// thrown away, or created over and over again.
		if !s.holds(ctx, name, sec) {
			return "", fmt.Errorf("failed to write %q: %w", name, err)
		}

		return name, fmt.Errorf("%w: %q: %w", ErrNotSynced, name, err)
	}

	return name, nil
}

// holds reports whether the secret with the given name has the content of
// sec in the store.
func (s *Store) holds(ctx context.Context, name string, sec gopass.Byter) bool {
	// The context may be the reason the store gave up.
	stored, err := s.get(context.WithoutCancel(ctx), name)
	if err != nil {
		return false
	}

	return bytes.Equal(stored.Bytes(), sec.Bytes())
}

// accountName derives the last element of the name of a secret from the user
// account of a credential.
func accountName(cred *Credential) string {
	for _, candidate := range []string{cred.UserName, cred.UserDisplayName} {
		if name := sanitizeName(candidate); name != "" {
			return name
		}
	}

	// Credential IDs can be too long for a file name.
	if len(cred.ID) > credentialIDLen {
		sum := sha256.Sum256(cred.ID)

		return Base64URL(sum[:]).String()
	}

	return Base64URL(cred.ID).String()
}

// maxNameLen is the maximum length in bytes of a name derived from a user.
const maxNameLen = 100

// sanitizeName turns an arbitrary string into something that is safe to use
// as a single element of the name of a secret on every platform. An empty
// string is returned if nothing usable is left.
func sanitizeName(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '/' || r == '\\':
			return '_'
		case strings.ContainsRune(`<>:"|?*`, r):
			// reserved in file names on Windows
			return '_'
		case unicode.IsControl(r) || !unicode.IsPrint(r):
			return -1
		case unicode.IsSpace(r):
			return ' '
		default:
			return r
		}
	}, s)

	if len(s) > maxNameLen {
		s = strings.ToValidUTF8(s[:maxNameLen], "")
	}

	// Leading dots would hide the secret or, as "..", leave the folder.
	// Windows does not allow trailing dots and spaces.
	s = strings.TrimLeft(s, ". ")
	s = strings.TrimRight(s, ". ")

	// Windows reserves the names of devices, with any extension.
	if isWindowsReservedName(s) {
		s = "_" + s
	}

	return s
}

func isWindowsReservedName(s string) bool {
	device, _, _ := strings.Cut(strings.ToUpper(s), ".")
	switch strings.TrimRight(device, " ") {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$",
		"COM0", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"COM\u00b9", "COM\u00b2", "COM\u00b3",
		"LPT0", "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
		"LPT\u00b9", "LPT\u00b2", "LPT\u00b3":
		return true
	default:
		return false
	}
}
