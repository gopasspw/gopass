// Package cryptfs implements a filename encrypting storage backend.
package cryptfs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/age"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/recipients"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/debug"
)

const (
	name = "cryptfs"
	// mappingFile is the file that contains the name mapping.
	mappingFile = ".gopass-mapping"
	// commitMessage replaces every commit message so secret paths never leak in git history.
	commitMessage = "Update store"
)

// Crypt is a storage backend that encrypts filenames.
type Crypt struct {
	sub            backend.Storage
	crypto         *age.Age
	path           string
	mux            sync.RWMutex
	mappings       map[string]string
	pendingDeleted map[string]string
	check          func(ctx context.Context, content []byte) ([]string, error)
}

// SetRecipientsCheck sets the function that decides whether the content of the
// recipients file may be used to encrypt the name mapping. Call it before the
// storage is used.
func (c *Crypt) SetRecipientsCheck(check func(ctx context.Context, content []byte) ([]string, error)) {
	c.mux.Lock()
	defer c.mux.Unlock()
	c.check = check
}

// newCrypt creates a new cryptfs backend.
func newCrypt(ctx context.Context, sub backend.Storage) (*Crypt, error) {
	a, err := age.New(ctx, false, "")
	if err != nil {
		return nil, err
	}

	c := &Crypt{
		sub:            sub,
		crypto:         a,
		path:           sub.Path(),
		mappings:       make(map[string]string),
		pendingDeleted: make(map[string]string),
	}

	if err := c.loadMappings(ctx); err != nil {
		return nil, fmt.Errorf("failed to load mappings: %w", err)
	}
	debug.Log("Loaded %d mappings", len(c.mappings))

	return c, nil
}

// legacyHash computes the deterministic SHA-256 hex digest previously used for
// filenames. It is retained solely for read/link compatibility with existing
// stores; newly created entries use CSPRNG 256-bit random object IDs.
func legacyHash(s string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(s))

	return hex.EncodeToString(h.Sum(nil))
}

func newObjectID() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("failed to generate random object ID: %w", err)
	}

	return hex.EncodeToString(b[:]), nil
}

func (c *Crypt) newUniqueObjectIDLocked(ctx context.Context) (string, error) {
	for range 8 {
		id, err := newObjectID()
		if err != nil {
			return "", err
		}
		if !c.isHashReferencedLocked(id) && !c.sub.Exists(ctx, id) {
			return id, nil
		}
	}

	return "", fmt.Errorf("failed to allocate unique random object ID")
}

func isValidObjectID(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		ch := s[i]
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}

	return true
}

func cleanStoragePath(p string) string {
	clean := path.Clean(strings.ReplaceAll(filepath.ToSlash(p), "\\", "/"))

	return strings.TrimPrefix(clean, "./")
}

func isReservedMappingFile(p string) bool {
	return cleanStoragePath(p) == mappingFile
}

// isMetadataFile reports whether p is a store metadata file that must be stored
// unhashed in the underlying storage and preserved during Fsck.
func isMetadataFile(p string) bool {
	clean := cleanStoragePath(p)
	base := path.Base(clean)
	switch base {
	case ".age-recipients", ".gpg-id", ".plain-id":
		return true
	}
	switch clean {
	case ".gitattributes", ".gitignore":
		return true
	}
	if strings.HasPrefix(clean, ".public-keys/") || strings.HasPrefix(clean, ".gpg-keys/") {
		return true
	}

	return false
}

func validateMappingKey(k string) error {
	if k == "" {
		return fmt.Errorf("empty secret name")
	}
	if strings.ContainsRune(k, '\x00') {
		return fmt.Errorf("secret name contains NUL byte")
	}
	if strings.HasPrefix(k, "/") || strings.HasPrefix(k, "\\") {
		return fmt.Errorf("secret name must be relative")
	}
	clean := cleanStoragePath(k)
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("secret name escapes store root")
	}
	if isReservedMappingFile(k) {
		return fmt.Errorf("secret name conflicts with internal mapping file %q", mappingFile)
	}
	if isMetadataFile(k) {
		return fmt.Errorf("secret name conflicts with store metadata file %q", k)
	}

	return nil
}

func (c *Crypt) loadMappings(ctx context.Context) error {
	if !c.sub.Exists(ctx, mappingFile) {
		c.mappings = make(map[string]string)

		return nil
	}

	ciphertext, err := c.sub.Get(ctx, mappingFile)
	if err != nil {
		return err
	}

	plaintext, err := c.crypto.Decrypt(ctx, ciphertext)
	if err != nil {
		return err
	}

	loaded, err := parseMappings(plaintext)
	if err != nil {
		return err
	}

	c.mappings = loaded

	return nil
}

func parseMappings(plaintext []byte) (map[string]string, error) {
	loaded := make(map[string]string)
	if err := json.Unmarshal(plaintext, &loaded); err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", mappingFile, err)
	}

	for k, v := range loaded {
		if err := validateMappingKey(k); err != nil {
			return nil, fmt.Errorf("invalid mapping key %q in %s: %w", k, mappingFile, err)
		}
		if !isValidObjectID(v) {
			return nil, fmt.Errorf("invalid mapping target %q for %q in %s", v, k, mappingFile)
		}
	}

	return loaded, nil
}

func (c *Crypt) saveMappings(ctx context.Context) error {
	recipientsFile := c.crypto.IDFile()
	content, err := c.sub.Get(ctx, recipientsFile)
	if err != nil {
		return fmt.Errorf("failed to read recipients file %s: %w", recipientsFile, err)
	}

	var ids []string
	if c.check != nil {
		ids, err = c.check(ctx, content)
		if err != nil {
			return fmt.Errorf("not encrypting the name mapping to the recipients in %s: %w", recipientsFile, err)
		}
	} else {
		rs := recipients.Unmarshal(content)
		if err := rs.Err(); err != nil {
			return fmt.Errorf("failed to parse recipients file %s: %w", recipientsFile, err)
		}
		if err := c.verifyRecipientsPin(ctx, recipientsFile, content, rs); err != nil {
			return err
		}
		ids = rs.IDs()
	}

	return c.writeEncryptedMappings(ctx, recipientsFile, ids)
}

func (c *Crypt) saveMappingsForRecipients(ctx context.Context, content []byte) error {
	recipientsFile := c.crypto.IDFile()

	var ids []string
	var err error
	if c.check != nil {
		ids, err = c.check(ctx, content)
		if err != nil {
			return fmt.Errorf("not encrypting the name mapping to the recipients in %s: %w", recipientsFile, err)
		}
	} else {
		rs := recipients.Unmarshal(content)
		if err := rs.Err(); err != nil {
			return fmt.Errorf("failed to parse recipients file %s: %w", recipientsFile, err)
		}
		ids = rs.IDs()
	}

	return c.writeEncryptedMappings(ctx, recipientsFile, ids)
}

func (c *Crypt) writeEncryptedMappings(ctx context.Context, recipientsFile string, ids []string) error {
	if len(ids) == 0 {
		return fmt.Errorf("no recipients found in %s", recipientsFile)
	}

	plaintext, err := json.MarshalIndent(c.mappings, "", "  ")
	if err != nil {
		return err
	}

	ciphertext, err := c.crypto.Encrypt(ctx, plaintext, ids)
	if err != nil {
		return err
	}

	if err := c.sub.Set(ctx, mappingFile, ciphertext); err != nil && !errors.Is(err, store.ErrMeaninglessWrite) {
		return err
	}

	return nil
}

func (c *Crypt) verifyRecipientsPin(ctx context.Context, recipientsFile string, rawBuf []byte, rs *recipients.Recipients) error {
	if !config.UserBool(ctx, "recipients.check") {
		return nil
	}

	cfg, _ := config.FromContext(ctx)
	if cfg == nil {
		return nil
	}

	pinKey := c.recipientsHashKey(cfg)
	cfgHash := cfg.GetGlobal(pinKey)
	if cfgHash == "" {
		return nil
	}

	pin := computeRecipientsPin(c.crypto.Name(), recipientsFile, rawBuf)
	if cfgHash == pin {
		return nil
	}

	if !strings.HasPrefix(cfgHash, "v2:") && cfgHash == rs.Hash() {
		return nil
	}

	return fmt.Errorf("recipients file %q failed hash verification against %q (run 'gopass recipients ack' to review and trust)", recipientsFile, pinKey)
}

func (c *Crypt) recipientsHashKey(cfg *config.Config) string {
	cleanPath := canonicalPath(c.path)
	for _, alias := range cfg.Mounts() {
		if canonicalPath(cfg.MountPath(alias)) == cleanPath {
			return fmt.Sprintf("recipients.%s.hash", alias)
		}
	}

	return "recipients.hash"
}

func canonicalPath(p string) string {
	if p == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}

	return filepath.Clean(p)
}

func computeRecipientsPin(cryptoName, idf string, rawBuf []byte) string {
	cleanIDF := filepath.ToSlash(filepath.Clean(idf))

	h := sha256.New()
	_, _ = h.Write([]byte("v2\x00"))
	_, _ = h.Write([]byte(cryptoName))
	_, _ = h.Write([]byte("\x00"))
	_, _ = h.Write([]byte(cleanIDF))
	_, _ = h.Write([]byte("\x00"))
	_, _ = h.Write(recipients.NormalizeContent(rawBuf))

	return "v2:" + hex.EncodeToString(h.Sum(nil))
}

func (c *Crypt) isHashReferencedLocked(h string) bool {
	for _, v := range c.mappings {
		if v == h {
			return true
		}
	}

	return false
}

func (c *Crypt) recordPendingDeletedLocked(name, h string) {
	if c.pendingDeleted == nil {
		c.pendingDeleted = make(map[string]string)
	}
	c.pendingDeleted[name] = h
}

// String implements fmt.Stringer.
func (c *Crypt) String() string {
	return name
}

// Name returns the name of the backend.
func (c *Crypt) Name() string {
	return name
}

// Path returns the path of the backend.
func (c *Crypt) Path() string {
	return c.path
}

// LinkTarget returns the target of a linked secret, if it can be determined.
func (c *Crypt) LinkTarget(_ context.Context, name string) (string, bool, error) {
	c.mux.RLock()
	defer c.mux.RUnlock()

	h, ok := c.mappings[name]
	if !ok {
		return "", false, nil
	}

	var others []string
	for candidate, candidateHash := range c.mappings {
		if candidateHash == h && candidate != name {
			others = append(others, candidate)
		}
	}
	if len(others) == 0 {
		return "", false, nil
	}

	// Preserve canonical target detection for legacy SHA-256 mappings.
	if h == legacyHash(name) {
		return "", false, nil
	}
	slices.Sort(others)
	for _, candidate := range others {
		if legacyHash(candidate) == h {
			return candidate, true, nil
		}
	}

	// For random object IDs, pick the lexicographically first alias as canonical
	// so linked entries form a deterministic acyclic reference.
	if name < others[0] {
		return "", false, nil
	}

	return others[0], true, nil
}

// Version returns the version of the backend.
func (c *Crypt) Version(ctx context.Context) semver.Version {
	return semver.Version{Major: 1}
}

// Fsck performs a consistency check on the backend.
func (c *Crypt) Fsck(ctx context.Context) error {
	c.mux.RLock()
	defer c.mux.RUnlock()

	// list all files in sub-storage
	allFiles, err := c.sub.List(ctx, "")
	if err != nil {
		return err
	}

	// create a set of mapped hashes
	mappedHashes := make(map[string]struct{}, len(c.mappings))
	for _, h := range c.mappings {
		mappedHashes[h] = struct{}{}
	}

	// find orphans and delete them, preserving mapping and store metadata files
	for _, file := range allFiles {
		if isReservedMappingFile(file) || isMetadataFile(file) {
			continue
		}
		if c.sub.IsDir(ctx, file) {
			continue
		}
		if _, ok := mappedHashes[file]; !ok {
			if err := c.sub.Delete(ctx, file); err != nil {
				out.Warningf(ctx, "Failed to prune orphaned file %s: %s", file, err)
			}
		}
	}

	return c.sub.Fsck(ctx)
}

// Prune removes all secrets under the given prefix and deletes unreferenced blobs.
func (c *Crypt) Prune(ctx context.Context, prefix string) error {
	clean := strings.Trim(cleanStoragePath(prefix), "/")
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("refusing to prune store root or invalid prefix %q", prefix)
	}

	c.mux.Lock()
	defer c.mux.Unlock()

	removed := make(map[string]string)
	for k, h := range c.mappings {
		if k == clean || strings.HasPrefix(k, clean+"/") {
			removed[k] = h
		}
	}
	if len(removed) == 0 {
		return nil
	}

	for k := range removed {
		delete(c.mappings, k)
	}

	if err := c.saveMappings(ctx); err != nil {
		for k, h := range removed {
			c.mappings[k] = h
		}

		return err
	}

	deletedBlobs := make(map[string]struct{}, len(removed))
	for k, h := range removed {
		if c.isHashReferencedLocked(h) {
			continue
		}
		if _, already := deletedBlobs[h]; already {
			continue
		}
		deletedBlobs[h] = struct{}{}
		if err := c.sub.Delete(ctx, h); err != nil && !errors.Is(err, os.ErrNotExist) {
			out.Warningf(ctx, "Failed to delete pruned blob %s: %s", h, err)

			continue
		}
		c.recordPendingDeletedLocked(k, h)
	}

	return nil
}

// Link creates a symlink alias sharing the underlying encrypted object.
func (c *Crypt) Link(ctx context.Context, from, to string) error {
	if err := validateMappingKey(to); err != nil {
		return fmt.Errorf("invalid link destination %q: %w", to, err)
	}

	c.mux.Lock()
	defer c.mux.Unlock()

	h, ok := c.mappings[from]
	if !ok {
		return os.ErrNotExist
	}
	if _, ok := c.mappings[to]; ok {
		return fmt.Errorf("destination %s already exists", to)
	}

	c.mappings[to] = h
	if err := c.saveMappings(ctx); err != nil {
		delete(c.mappings, to)

		return err
	}

	return nil
}

func relWithinBase(base, p string) (string, bool) {
	rel, err := filepath.Rel(base, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}

	return rel, true
}

// resolveExistingPrefix resolves symlinks on the longest existing ancestor of p
// and reattaches any non-existent trailing path components. This lets pathToName
// match virtual secret paths (which do not exist on disk under their plaintext
// names) when the store root or a parent directory is accessed via a symlink
// (for example /var -> /private/var on macOS).
func resolveExistingPrefix(p string) string {
	cur := filepath.Clean(p)
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}

			return filepath.Join(parts...)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(p)
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// pathToName converts a storage path (relative or absolute under c.path) to its
// canonical slash-separated mapping key without stripping crypto extensions.
func (c *Crypt) pathToName(p string) string {
	if filepath.IsAbs(p) && c.path != "" {
		if rel, ok := relWithinBase(c.path, p); ok {
			return cleanStoragePath(rel)
		}
		if rel, ok := relWithinBase(canonicalPath(c.path), resolveExistingPrefix(p)); ok {
			return cleanStoragePath(rel)
		}
	}

	return cleanStoragePath(p)
}

func (c *Crypt) Add(ctx context.Context, files ...string) error {
	c.mux.Lock()
	defer c.mux.Unlock()

	hashedFiles := make([]string, 0, len(files)+1)
	for _, file := range files {
		name := c.pathToName(file)
		debug.Log("Mapping file %s to name %s", file, name)

		if h, ok := c.mappings[name]; ok {
			debug.Log("Mapping name %s to hash %s found", name, h)
			hashedFiles = append(hashedFiles, filepath.Join(c.path, h))

			continue
		}

		if h, ok := c.pendingDeleted[name]; ok {
			debug.Log("Staging deleted hash %s for %s", h, name)
			hashedFiles = append(hashedFiles, filepath.Join(c.path, h))
			delete(c.pendingDeleted, name)

			continue
		}

		// Could be a metadata file (e.g. .age-recipients), a directory, or a path
		// that git understands (like '.' or c.path). Pass it through.
		hashedFiles = append(hashedFiles, file)
		debug.Log("No mapping for %s found, passing through", name)
	}

	// always add the mapping file
	hashedFiles = append(hashedFiles, filepath.Join(c.path, mappingFile))

	debug.Log("Adding files to the git index: %+v", hashedFiles)

	return c.sub.Add(ctx, hashedFiles...)
}

// Commit commits the staged changes. The history of the sub-storage is as
// readable as its file names, so msg, which names secrets, is not recorded.
func (c *Crypt) Commit(ctx context.Context, _ string) error {
	return c.sub.Commit(ctx, commitMessage)
}

func (c *Crypt) TryAdd(ctx context.Context, files ...string) error {
	err := c.Add(ctx, files...)
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrGitNotInit) {
		debug.Log("Git not initialized. Ignoring.")

		return nil
	}

	return err
}

// CheckImport requires the shared mapping to be clean before the first
// write. It does not reconstruct a mapping left by a failed import.
func (c *Crypt) CheckImport(ctx context.Context, paths ...string) error {
	checker, ok := c.sub.(backend.ImportChecker)
	if !ok {
		return fmt.Errorf("cryptfs substorage %q cannot check for pending import changes: %w", c.sub.Name(), backend.ErrNotSupported)
	}
	if len(paths) == 0 {
		if err := checker.CheckImport(ctx); err != nil {
			return err
		}

		return checker.CheckImport(ctx, mappingFile)
	}

	c.mux.RLock()
	defer c.mux.RUnlock()
	hashes := make([]string, 0, len(paths))
	for _, p := range paths {
		if isMetadataFile(p) {
			hashes = append(hashes, p)

			continue
		}
		h, ok := c.mappings[p]
		if !ok {
			lh := legacyHash(p)
			if c.sub.Exists(ctx, lh) {
				return fmt.Errorf("unmapped cryptfs ciphertext exists for %q", p)
			}

			continue
		}
		hashes = append(hashes, h)
	}
	if len(hashes) == 0 {
		return nil
	}

	return checker.CheckImport(ctx, hashes...)
}

// TryCommit is like Commit, but ignores a sub-storage without version control.
func (c *Crypt) TryCommit(ctx context.Context, _ string) error {
	return c.sub.TryCommit(ctx, commitMessage)
}

func (c *Crypt) Push(ctx context.Context, remote, branch string) error {
	return c.sub.Push(ctx, remote, branch)
}

func (c *Crypt) Pull(ctx context.Context, remote, branch string) error {
	if err := c.sub.Pull(ctx, remote, branch); err != nil {
		return err
	}

	c.mux.Lock()
	defer c.mux.Unlock()

	return c.loadMappings(ctx)
}

func (c *Crypt) TryPush(ctx context.Context, remote, branch string) error {
	return c.sub.TryPush(ctx, remote, branch)
}

func (c *Crypt) Revisions(ctx context.Context, name string) ([]backend.Revision, error) {
	if isMetadataFile(name) {
		return c.sub.Revisions(ctx, name)
	}

	c.mux.RLock()
	defer c.mux.RUnlock()

	h, ok := c.mappings[name]
	if !ok {
		return nil, os.ErrNotExist
	}

	return c.sub.Revisions(ctx, h)
}

func (c *Crypt) GetRevision(ctx context.Context, name, revision string) ([]byte, error) {
	if isMetadataFile(name) {
		return c.sub.GetRevision(ctx, name, revision)
	}

	c.mux.RLock()
	defer c.mux.RUnlock()

	h, ok := c.mappings[name]
	if !ok {
		return nil, os.ErrNotExist
	}

	return c.sub.GetRevision(ctx, h, revision)
}

func (c *Crypt) Status(ctx context.Context) ([]byte, error) {
	return c.sub.Status(ctx)
}

func (c *Crypt) Compact(ctx context.Context) error {
	return c.sub.Compact(ctx)
}

func (c *Crypt) InitConfig(ctx context.Context, name, email string) error {
	return c.sub.InitConfig(ctx, name, email)
}

func (c *Crypt) AddRemote(ctx context.Context, remote, url string) error {
	return c.sub.AddRemote(ctx, remote, url)
}

func (c *Crypt) RemoveRemote(ctx context.Context, remote string) error {
	return c.sub.RemoveRemote(ctx, remote)
}

// IsDir returns true if the given path is a directory.
func (c *Crypt) IsDir(ctx context.Context, name string) bool {
	clean := cleanStoragePath(name)
	if isMetadataFile(name) || clean == ".public-keys" || clean == ".gpg-keys" {
		return c.sub.IsDir(ctx, name)
	}

	c.mux.RLock()
	defer c.mux.RUnlock()

	prefix := strings.TrimSuffix(clean, "/") + "/"
	for k := range c.mappings {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}

	return false
}

// List returns a list of all secrets.
func (c *Crypt) List(ctx context.Context, prefix string) ([]string, error) {
	c.mux.RLock()
	defer c.mux.RUnlock()

	list := make([]string, 0, len(c.mappings))

	if !strings.HasSuffix(prefix, "/") && prefix != "" {
		prefix += "/"
	}

	for k := range c.mappings {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		list = append(list, k)
	}
	sort.Strings(list)

	return list, nil
}

// Get returns the content of a secret or store metadata file.
func (c *Crypt) Get(ctx context.Context, name string) ([]byte, error) {
	if isReservedMappingFile(name) {
		return nil, os.ErrNotExist
	}
	if isMetadataFile(name) {
		return c.sub.Get(ctx, name)
	}

	c.mux.RLock()
	defer c.mux.RUnlock()

	h, ok := c.mappings[name]
	if !ok {
		return nil, os.ErrNotExist
	}

	debug.Log("Reading content for %s from %s", name, h)

	return c.sub.Get(ctx, h)
}

// Set sets the content of a secret or store metadata file.
func (c *Crypt) Set(ctx context.Context, name string, value []byte) error {
	if isReservedMappingFile(name) {
		return fmt.Errorf("refusing to directly modify internal mapping file %q", mappingFile)
	}

	c.mux.Lock()
	defer c.mux.Unlock()

	if isMetadataFile(name) {
		if err := c.sub.Set(ctx, name, value); err != nil {
			return err
		}
		// When updating the root recipients file in an initialized store, immediately
		// re-encrypt .gopass-mapping to the updated recipient set so revoked recipients
		// are dropped even if no secrets are re-encrypted.
		if cleanStoragePath(name) == c.crypto.IDFile() && c.sub.Exists(ctx, mappingFile) {
			return c.saveMappingsForRecipients(ctx, value)
		}

		return nil
	}

	if err := validateMappingKey(name); err != nil {
		return fmt.Errorf("invalid secret name %q: %w", name, err)
	}

	h, existed := c.mappings[name]
	if !existed {
		var err error
		h, err = c.newUniqueObjectIDLocked(ctx)
		if err != nil {
			return err
		}

		debug.Log("New mapping: %s -> %s", name, h)
	}

	debug.Log("Writing content for %s to %s", name, h)
	if err := c.sub.Set(ctx, h, value); err != nil {
		return err
	}

	if !existed {
		c.mappings[name] = h
		delete(c.pendingDeleted, name)
	}

	if err := c.saveMappings(ctx); err != nil {
		if !existed {
			delete(c.mappings, name)
			_ = c.sub.Delete(ctx, h)
		}

		return err
	}

	return nil
}

// Delete removes a secret or store metadata file.
func (c *Crypt) Delete(ctx context.Context, name string) error {
	if isReservedMappingFile(name) {
		return fmt.Errorf("refusing to delete internal mapping file %q", mappingFile)
	}
	if isMetadataFile(name) {
		return c.sub.Delete(ctx, name)
	}

	c.mux.Lock()
	defer c.mux.Unlock()

	h, ok := c.mappings[name]
	if !ok {
		return os.ErrNotExist
	}

	delete(c.mappings, name)
	if err := c.saveMappings(ctx); err != nil {
		c.mappings[name] = h

		return err
	}

	if !c.isHashReferencedLocked(h) {
		if err := c.sub.Delete(ctx, h); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		c.recordPendingDeletedLocked(name, h)
	}

	return nil
}

// Exists returns true if a secret or store metadata file exists.
func (c *Crypt) Exists(ctx context.Context, name string) bool {
	if isReservedMappingFile(name) {
		return false
	}
	if isMetadataFile(name) {
		return c.sub.Exists(ctx, name)
	}

	c.mux.RLock()
	defer c.mux.RUnlock()

	_, ok := c.mappings[name]

	return ok
}

// Move moves or copies (when del is false) a secret.
func (c *Crypt) Move(ctx context.Context, from, to string, del bool) error {
	if isReservedMappingFile(from) || isReservedMappingFile(to) {
		return fmt.Errorf("refusing to move internal mapping file %q", mappingFile)
	}
	if isMetadataFile(from) && isMetadataFile(to) {
		return c.sub.Move(ctx, from, to, del)
	}
	if isMetadataFile(from) || isMetadataFile(to) {
		return fmt.Errorf("refusing to move between metadata file and secret (%q -> %q)", from, to)
	}
	if err := validateMappingKey(to); err != nil {
		return fmt.Errorf("invalid destination %q: %w", to, err)
	}

	c.mux.Lock()
	defer c.mux.Unlock()

	fromH, ok := c.mappings[from]
	if !ok {
		return os.ErrNotExist
	}
	if _, ok := c.mappings[to]; ok {
		return fmt.Errorf("destination %s already exists", to)
	}

	// get content
	content, err := c.sub.Get(ctx, fromH)
	if err != nil {
		return err
	}

	// allocate a fresh random object ID for destination
	toH, err := c.newUniqueObjectIDLocked(ctx)
	if err != nil {
		return err
	}
	if err := c.sub.Set(ctx, toH, content); err != nil {
		return err
	}

	// update mapping
	if del {
		delete(c.mappings, from)
	}
	c.mappings[to] = toH
	if err := c.saveMappings(ctx); err != nil {
		// rollback mapping and orphan blob
		if del {
			c.mappings[from] = fromH
		}
		delete(c.mappings, to)
		_ = c.sub.Delete(ctx, toH)

		return err
	}

	// delete old blob only on move and only when no other alias references it
	if del && !c.isHashReferencedLocked(fromH) {
		if err := c.sub.Delete(ctx, fromH); err != nil {
			// this is not ideal, we have two copies now.
			// Fsck should detect this.
			out.Warningf(ctx, "Failed to delete old file %s after move: %s", fromH, err)
		} else {
			c.recordPendingDeletedLocked(from, fromH)
		}
	}

	return nil
}
