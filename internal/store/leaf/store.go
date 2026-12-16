// Package leaf provides the leaf store implementation for gopass.
// It implements the gopass.Store interface and provides methods to
// interact with the password store.
package leaf

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/pkg/set"
)

// Store is a password store.
type Store struct {
	alias          string
	path           string
	crypto         backend.Crypto
	storage        backend.Storage
	importCallback store.ImportCallback
	// savingHash is the hash of the recipients saveRecipients is writing, so
	// that storageRecipients accepts them before the pinned hash is updated.
	savingHash string
}

// SetImportFunc sets the callback used to ask the user for confirmation before
// importing a public key into the keyring. If not set, all keys are imported
// silently (the same default as ctxutil.GetImportFunc).
func (s *Store) SetImportFunc(fn store.ImportCallback) {
	s.importCallback = fn
}

// Init initializes this sub store.
func Init(ctx context.Context, alias, path string) (*Store, error) {
	debug.Log("Initializing %s at %s", alias, path)

	s := &Store{
		alias: alias,
		path:  path,
	}

	st, err := backend.InitStorage(ctx, backend.GetStorageBackend(ctx), path)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize storage for %s at %s: %w", alias, path, err)
	}

	s.setStorage(st)
	debug.Log("Storage for %s => %s initialized as %s", alias, path, st.Name())

	crypto, err := backend.NewCrypto(ctx, backend.GetCryptoBackend(ctx))
	if err != nil {
		return nil, fmt.Errorf("failed to initialize crypto for %s at %s: %w", alias, path, err)
	}

	s.crypto = crypto
	debug.Log("Crypto for %q => %q initialized as %s", alias, path, crypto.Name())

	return s, nil
}

// New creates a new store.
func New(ctx context.Context, alias, path string) (*Store, error) {
	debug.Log("Instantiating %q at %q", alias, path)

	s := &Store{
		alias: alias,
		path:  path,
	}

	// init storage and rcs backend
	if err := s.initStorageBackend(ctx); err != nil {
		return nil, fmt.Errorf("failed to init storage backend: %w", err)
	}

	debug.Log("Storage for %q (%q) initialized as %s", alias, path, s.storage)

	// init crypto backend
	if err := s.initCryptoBackend(ctx); err != nil {
		return nil, fmt.Errorf("failed to init crypto backend: %w", err)
	}

	debug.Log("Crypto for %q (%q) initialized as %s", alias, path, s.crypto)

	return s, nil
}

// idFile returns the path to the recipient list for this store
// it walks up from the secret's parent directory until it finds a directory
// containing an ID file or reaches the root of storage.
func (s *Store) idFile(ctx context.Context, name string) string {
	if s.crypto == nil {
		return ""
	}

	if name == "" || name == "." || name == Sep {
		return s.crypto.IDFile()
	}

	fn := filepath.Dir(filepath.Clean(filepath.FromSlash(name)))

	for fn != "" && fn != "." && fn != Sep && fn != string(filepath.Separator) {
		gfn := filepath.Join(fn, s.crypto.IDFile())
		if s.storage.Exists(ctx, gfn) {
			return gfn
		}

		next := filepath.Dir(fn)
		if next == fn {
			break
		}
		fn = next
	}

	return s.crypto.IDFile()
}

// idFiles returns the path to all id files in this store.
func (s *Store) idFiles(ctx context.Context) []string {
	if s == nil || s.crypto == nil {
		return nil
	}

	files, err := s.storage.List(ctx, "")
	if err != nil {
		debug.Log("failed to list files: %s", err)

		return nil
	}

	idfs := make([]string, 0, len(files))
	for _, file := range files {
		if !strings.HasSuffix(file, s.crypto.IDFile()) {
			continue
		}
		if filepath.Base(file) != s.crypto.IDFile() {
			continue
		}
		idfs = append(idfs, file)
	}

	debug.Log("idFiles: %q", idfs)

	return set.Sorted(idfs)
}

// Equals returns true if this storage has the same on-disk path as the other.
func (s *Store) Equals(other *Store) bool {
	if other == nil {
		return false
	}

	return s.Path() == other.Path()
}

// IsDir returns true if the entry is folder inside the store.
func (s *Store) IsDir(ctx context.Context, name string) bool {
	return s.storage.IsDir(ctx, name)
}

// Exists checks the existence of a single entry.
func (s *Store) Exists(ctx context.Context, name string) bool {
	if s == nil || s.storage == nil || s.crypto == nil {
		return false
	}

	return s.storage.Exists(ctx, s.passfile(ctx, name))
}

func (s *Store) useableKeys(ctx context.Context, name string) ([]string, error) {
	if s.crypto == nil {
		return nil, backend.ErrNoCryptoBackend
	}

	rs, err := s.GetRecipients(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("failed to get recipients: %w", err)
	}

	kl, err := s.crypto.FindRecipients(ctx, rs.IDs()...)
	if err != nil {
		debug.Log("failed to find useableKeys: %s", err)

		return nil, fmt.Errorf("failed to find useable keys: %w", err)
	}

	if len(kl) == 0 {
		return nil, fmt.Errorf("crypto backend had no useable keys for recipients %v", rs.IDs())
	}

	// Warn explicitly about any recipient whose key is expired or otherwise
	// unusable. Without this check the recipient is silently dropped from the
	// encryption target list, making newly-written secrets unreadable to them
	// without any indication that this happened.
	for _, r := range rs.IDs() {
		validKeys, err := s.crypto.FindRecipients(ctx, r)
		if err != nil || len(validKeys) < 1 {
			out.Warningf(ctx, "Recipient %q has no useable key (key may be expired or untrusted). This secret will NOT be encrypted for %q.", out.Untrusted(r), out.Untrusted(r))
		}
		// Any key added to the keyring since, e.g. one imported from another
		// store, can carry the same name or email: it must not become a recipient.
		if len(validKeys) > 1 && s.crypto.NeedsPublicKeyImport() {
			return nil, fmt.Errorf("%w: %q in %s matches %d keys (%s). List the key you mean by its fingerprint instead",
				ErrAmbiguousRecipient, out.Untrusted(r), s.idFile(ctx, name), len(validKeys), strings.Join(validKeys, ", "))
		}
	}

	debug.Log("useableKeys: %v", kl)

	return kl, nil
}

// Passfile returns the name of gpg file on disk, for the given key/name.
func (s *Store) Passfile(name string) string {
	if s == nil || s.crypto == nil {
		return strings.TrimPrefix(name, "/")
	}

	return strings.TrimPrefix(name+"."+s.crypto.Ext(), "/")
}

// passfile is the context-aware version of Passfile. If core.casefold is
// enabled in the config, the name is normalized via fsutil.NormalizeSecretName
// before constructing the path. On case-sensitive platforms
// NormalizeSecretName is a no-op regardless of the config setting.
func (s *Store) passfile(ctx context.Context, name string) string {
	if config.Bool(ctx, "core.casefold") {
		name = fsutil.NormalizeSecretName(name)
	}

	return s.Passfile(name)
}

// checkReadOnly returns an error if writes to this store are disabled via
// core.readonly in user or store configuration.
func (s *Store) checkReadOnly(ctx context.Context) error {
	if config.UserOrStoreBool(config.WithMount(ctx, s.alias), "core.readonly") {
		return fmt.Errorf("writing to %s is disabled by `core.readonly`", s.alias)
	}

	return nil
}

// String implement fmt.Stringer.
func (s *Store) String() string {
	return fmt.Sprintf("Store(Alias: %s, Path: %s)", s.alias, s.path)
}

// Path returns the value of path.
func (s *Store) Path() string {
	return s.path
}

// Alias returns the value of alias.
func (s *Store) Alias() string {
	return s.alias
}

// Storage returns the storage backend used by this store.
func (s *Store) Storage() backend.Storage {
	return s.storage
}

// Valid returns true if this store is not nil.
func (s *Store) Valid() bool {
	return s != nil
}

// Concurrency returns the number of concurrent operations allowed
// by this stores crypto implementation (e.g. usually 1 for GPG).
func (s *Store) Concurrency() int {
	if s == nil || s.crypto == nil {
		return 1
	}

	return s.Crypto().Concurrency()
}
