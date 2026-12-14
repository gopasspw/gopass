// Package cryptfs implements a filename encrypting storage backend.
package cryptfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/age"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/debug"
)

const (
	name = "cryptfs"
	// mappingFile is the file that contains the name mapping.
	mappingFile = ".gopass-mapping"
	// commitMessage replaces every commit message, see Commit.
	commitMessage = "Update store"
)

// Crypt is a storage backend that encrypts filenames.
type Crypt struct {
	sub      backend.Storage
	crypto   *age.Age
	path     string
	mux      sync.RWMutex
	mappings map[string]string
	// check parses a recipients file and returns its IDs, or an error if the
	// store that owns this storage does not accept the file.
	check func(ctx context.Context, content []byte) ([]string, error)
}

// SetRecipientsCheck sets the function that decides whether the content of the
// recipients file may be used to encrypt the name mapping. Call it before the
// storage is used.
func (c *Crypt) SetRecipientsCheck(check func(ctx context.Context, content []byte) ([]string, error)) {
	c.check = check
}

// newCrypt creates a new cryptfs backend.
func newCrypt(ctx context.Context, sub backend.Storage) (*Crypt, error) {
	a, err := age.New(ctx, false, "")
	if err != nil {
		return nil, err
	}

	c := &Crypt{
		sub:      sub,
		crypto:   a,
		path:     sub.Path(),
		mappings: make(map[string]string),
	}

	// Without its mapping the store would look empty and fsck would remove
	// every file.
	if err := c.loadMappings(ctx); err != nil {
		return nil, fmt.Errorf("failed to load the name mapping of %s: %w", c.path, err)
	}
	debug.Log("Loaded %d mappings", len(c.mappings))

	return c, nil
}

func (c *Crypt) hash(s string) string {
	h := sha256.New()
	h.Write([]byte(s))

	return hex.EncodeToString(h.Sum(nil))
}

func (c *Crypt) loadMappings(ctx context.Context) error {
	if !c.sub.Exists(ctx, mappingFile) {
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

	return json.Unmarshal(plaintext, &c.mappings)
}

func (c *Crypt) saveMappings(ctx context.Context) error {
	plaintext, err := json.MarshalIndent(c.mappings, "", "  ")
	if err != nil {
		return err
	}

	recipients, err := c.mappingRecipients(ctx)
	if err != nil {
		return err
	}

	ciphertext, err := c.crypto.Encrypt(ctx, plaintext, recipients)
	if err != nil {
		return err
	}

	return c.sub.Set(ctx, mappingFile, ciphertext)
}

// mappingRecipients returns the recipients of the name mapping. It reads the
// file the store reads its own recipients from, which is the mapped file if
// there is one. The caller must hold c.mux.
func (c *Crypt) mappingRecipients(ctx context.Context) ([]string, error) {
	recipientsFile := c.crypto.IDFile()
	name := recipientsFile
	if h, ok := c.mappings[recipientsFile]; ok {
		name = h
	}

	content, err := c.sub.Get(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("failed to read recipients file %s: %w", recipientsFile, err)
	}

	var recipients []string
	if c.check != nil {
		recipients, err = c.check(ctx, content)
		if err != nil {
			return nil, fmt.Errorf("not encrypting the name mapping to the recipients in %s: %w", recipientsFile, err)
		}
	} else {
		recipients = strings.Split(strings.TrimSpace(string(content)), "\n")
	}

	if len(recipients) == 0 || (len(recipients) == 1 && recipients[0] == "") {
		return nil, fmt.Errorf("no recipients found in %s", recipientsFile)
	}

	return recipients, nil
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

	if h == c.hash(name) {
		return "", false, nil
	}

	for candidate, candidateHash := range c.mappings {
		if candidateHash == h && candidate != name && c.hash(candidate) == h {
			return candidate, true, nil
		}
	}

	for candidate, candidateHash := range c.mappings {
		if candidateHash == h && candidate != name {
			return candidate, true, nil
		}
	}

	return "", true, nil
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
	mappedHashes := make(map[string]struct{})
	for _, h := range c.mappings {
		mappedHashes[h] = struct{}{}
	}

	// find orphans and delete them
	for _, file := range allFiles {
		if file == mappingFile {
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

func (c *Crypt) Prune(ctx context.Context, prefix string) error {
	return c.sub.Prune(ctx, prefix)
}

// Link creates a symlink.
func (c *Crypt) Link(ctx context.Context, from, to string) error {
	c.mux.RLock()
	defer c.mux.RUnlock()

	h, ok := c.mappings[from]
	if !ok {
		return os.ErrNotExist
	}
	if _, ok := c.mappings[to]; ok {
		return fmt.Errorf("destination %s already exists", to)
	}

	c.mappings[to] = h

	return c.saveMappings(ctx)
}

// rcs methods.
func (c *Crypt) getCryptoExt(ctx context.Context) string {
	cryptoID := backend.GetCryptoBackend(ctx)
	loader, err := backend.CryptoRegistry.Get(cryptoID)
	if err != nil {
		// fallback to gpg
		return ".gpg"
	}
	crypto, err := loader.New(ctx)
	if err != nil {
		// fallback to gpg
		return ".gpg"
	}

	return crypto.Ext()
}

func (c *Crypt) pathToName(ctx context.Context, p string) (string, error) {
	rel, err := filepath.Rel(c.path, p)
	if err != nil {
		return "", fmt.Errorf("failed to get relative path for %s: %w", p, err)
	}

	ext := c.getCryptoExt(ctx)
	rel = strings.TrimSuffix(rel, ext)

	return filepath.ToSlash(rel), nil
}

func (c *Crypt) Add(ctx context.Context, files ...string) error {
	c.mux.Lock()
	defer c.mux.Unlock()

	hashedFiles := make([]string, 0, len(files))
	for _, file := range files {
		name, err := c.pathToName(ctx, file)
		if err != nil {
			// not in our store?
			debug.Log("Failed to get name for %s: %s", file, err)

			name = file
		}

		debug.Log("Mapping file %s to name %s", file, name)

		h, ok := c.mappings[name]
		if !ok {
			// could be a directory or a path that git understands (like '.')
			// pass it through and hope for the best.
			// This is not perfect, but should work for the common cases.
			hashedFiles = append(hashedFiles, file)

			debug.Log("No mapping for %s found, passing through", name)

			continue
		}

		debug.Log("Mapping name %s to hash %s found", name, h)
		hashedFile := filepath.Join(c.path, h)
		hashedFiles = append(hashedFiles, hashedFile)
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
	var hashes []string
	for _, path := range paths {
		h, ok := c.mappings[path]
		if !ok {
			h = c.hash(path)
			if c.sub.Exists(ctx, h) {
				return fmt.Errorf("unmapped cryptfs ciphertext exists for %q", path)
			}
		}
		hashes = append(hashes, h)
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
	return c.sub.Pull(ctx, remote, branch)
}

func (c *Crypt) TryPush(ctx context.Context, remote, branch string) error {
	return c.sub.TryPush(ctx, remote, branch)
}

func (c *Crypt) Revisions(ctx context.Context, name string) ([]backend.Revision, error) {
	c.mux.RLock()
	defer c.mux.RUnlock()

	h, ok := c.mappings[name]
	if !ok {
		return nil, os.ErrNotExist
	}

	return c.sub.Revisions(ctx, h)
}

func (c *Crypt) GetRevision(ctx context.Context, name, revision string) ([]byte, error) {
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
	c.mux.RLock()
	defer c.mux.RUnlock()

	for k := range c.mappings {
		if strings.HasPrefix(k, name+"/") {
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

// Get returns the content of a secret.
func (c *Crypt) Get(ctx context.Context, name string) ([]byte, error) {
	c.mux.RLock()
	defer c.mux.RUnlock()

	h, ok := c.mappings[name]
	if !ok {
		if c.sub.Exists(ctx, name) {
			return c.sub.Get(ctx, name)
		}

		return nil, os.ErrNotExist
	}

	debug.Log("Reading content for %s from %s", name, h)

	return c.sub.Get(ctx, h)
}

// Set sets the content of a secret.
func (c *Crypt) Set(ctx context.Context, name string, value []byte) error {
	c.mux.Lock()
	defer c.mux.Unlock()

	h, ok := c.mappings[name]
	if !ok {
		h = c.hash(name)
		c.mappings[name] = h

		debug.Log("New mapping: %s -> %s", name, h)
	}

	debug.Log("Writing content for %s to %s", name, h)
	if err := c.sub.Set(ctx, h, value); err != nil {
		return err
	}

	return c.saveMappings(ctx)
}

// Delete removes a secret.
func (c *Crypt) Delete(ctx context.Context, name string) error {
	c.mux.Lock()
	defer c.mux.Unlock()

	h, ok := c.mappings[name]
	if !ok {
		return os.ErrNotExist
	}
	if err := c.sub.Delete(ctx, h); err != nil {
		return err
	}
	delete(c.mappings, name)

	return c.saveMappings(ctx)
}

// Exists returns true if a secret exists.
func (c *Crypt) Exists(ctx context.Context, name string) bool {
	if c.sub.Exists(ctx, name) {
		return true
	}

	c.mux.RLock()
	defer c.mux.RUnlock()

	_, ok := c.mappings[name]

	return ok
}

// Move moves a secret.
func (c *Crypt) Move(ctx context.Context, from, to string, del bool) error {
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

	// set new
	toH := c.hash(to)
	if err := c.sub.Set(ctx, toH, content); err != nil {
		return err
	}

	// update mapping
	delete(c.mappings, from)
	c.mappings[to] = toH
	if err := c.saveMappings(ctx); err != nil {
		// try to rollback
		c.mappings[from] = fromH
		delete(c.mappings, to)

		return err
	}

	// delete old
	if err := c.sub.Delete(ctx, fromH); err != nil {
		// this is not ideal, we have two copies now.
		// Fsck should detect this.
		out.Warningf(ctx, "Failed to delete old file %s after move: %s", fromH, err)
	}

	return nil
}
