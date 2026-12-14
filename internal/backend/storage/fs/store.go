// Package fs implement a password-store compatible on disk storage layout
// with unencrypted paths.
package fs

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
)

// Store is a fs based store.
type Store struct {
	path    string
	version semver.Version
}

// New creates a new store.
func New(dir string) *Store {
	dir = fsutil.ExpandHomedir(dir)
	if d, err := filepath.EvalSymlinks(dir); err == nil {
		dir = d
	}

	return &Store{
		path:    filepath.Clean(dir),
		version: debug.ModuleVersion("github.com/gopasspw/gopass/internal/backend/storage/fs"),
	}
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isASCIIHex(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

var windowsReservedDevices = map[string]struct{}{
	"con":  {},
	"prn":  {},
	"aux":  {},
	"nul":  {},
	"com1": {}, "com2": {}, "com3": {}, "com4": {}, "com5": {},
	"com6": {}, "com7": {}, "com8": {}, "com9": {},
	"lpt1": {}, "lpt2": {}, "lpt3": {}, "lpt4": {}, "lpt5": {},
	"lpt6": {}, "lpt7": {}, "lpt8": {}, "lpt9": {},
}

func rejectWindowsReservedDevice(name string) error {
	clean := path.Clean(strings.ReplaceAll(filepath.ToSlash(name), "\\", "/"))
	clean = strings.TrimPrefix(clean, "./")
	for _, part := range strings.Split(clean, "/") {
		base := part
		if i := strings.IndexByte(base, ':'); i >= 0 {
			base = base[:i]
		}
		base = strings.TrimRight(base, ". ")
		if i := strings.IndexByte(base, '.'); i >= 0 {
			base = base[:i]
		}
		if _, reserved := windowsReservedDevices[strings.ToLower(base)]; reserved {
			return fmt.Errorf("refusing reserved Windows device name in path %q", name)
		}
	}

	return nil
}

// safePath validates that name resolves to a path under the store root,
// returning an error if a path traversal is detected. Both lexical traversal
// (e.g. "../foo") and symlinks that point outside the store root are rejected.
// Paths that would write into a VCS metadata directory (.git, .jj) are rejected
// as well, so a malicious remote tree can never plant a hook or config file.
func (s *Store) safePath(name string) (string, error) {
	resolved, realRel, err := s.resolvePath(name)
	if err != nil {
		return "", err
	}

	// A link inside the store can still resolve into .git or .jj.
	if err := rejectVCSDir(realRel); err != nil {
		return "", err
	}

	return resolved, nil
}

// resolvePath applies the lexical checks of safePath and returns the path
// below the store root, plus the real location of its existing part relative
// to the root.
func (s *Store) resolvePath(name string) (string, string, error) {
	resolved, err := s.lexicalPath(name)
	if err != nil {
		return "", "", err
	}

	// The lexical check does not resolve symlinks. A symlink inside the
	// store whose target lives outside the root would pass it, so resolve the
	// path and verify the real location stays within the store as well.
	realRel, err := s.checkSymlinkEscape(resolved)
	if err != nil {
		return "", "", err
	}

	return resolved, realRel, nil
}

// lexicalPath returns the path of name below the store root, without looking
// at the disk.
func (s *Store) lexicalPath(name string) (string, error) {
	if strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("invalid path %q: contains NUL byte", name)
	}
	if (len(name) >= 2 && isASCIIAlpha(name[0]) && name[1] == ':') || filepath.VolumeName(name) != "" {
		return "", fmt.Errorf("path traversal detected: %q contains drive or volume prefix", name)
	}
	if err := rejectWindowsReservedDevice(name); err != nil {
		return "", err
	}
	if err := rejectVCSDir(name); err != nil {
		return "", err
	}

	resolved := filepath.Join(s.path, filepath.Clean(name))
	if resolved != s.path && !strings.HasPrefix(resolved, s.path+string(filepath.Separator)) {
		return "", fmt.Errorf("path traversal detected: %q escapes store root", name)
	}

	return resolved, nil
}

// entryPath resolves name for an operation that removes or replaces the entry.
// A link at name is not followed, so it can be removed even if its target is
// missing or outside the store. A symlinked parent directory is refused: the
// entry below it belongs to another name.
func (s *Store) entryPath(name string) (string, error) {
	resolved, err := s.lexicalPath(name)
	if err != nil {
		return "", err
	}

	if resolved == s.path {
		return resolved, nil
	}

	if _, err := s.checkSymlinkEscape(filepath.Dir(resolved)); err != nil {
		return "", err
	}

	if err := s.checkSymlinkLeadingPath(resolved); err != nil {
		return "", err
	}

	return resolved, nil
}

// rejectVCSDir returns an error if any component of name refers to a VCS
// metadata directory (.git, .jj, .fslckout, _FOSSIL_). This is a defence-in-depth
// guard: the store must never write into VCS metadata, otherwise a crafted remote
// tree could plant a hook or rewrite the repository config.
func rejectVCSDir(name string) error {
	clean := path.Clean(strings.ReplaceAll(filepath.ToSlash(name), "\\", "/"))
	clean = strings.TrimPrefix(clean, "./")
	for _, part := range strings.Split(clean, "/") {
		if IsVCSDirName(part) {
			return fmt.Errorf("refusing to write to VCS metadata path %q", name)
		}
	}

	return nil
}

// IsVCSDirName reports whether a single path component names a VCS metadata
// directory (.git, .jj, .fslckout, _FOSSIL_). The comparison is case-insensitive
// and also covers the Windows aliases that resolve to .git: trailing dots/spaces,
// 8.3 short names (GIT~1..GIT~9, GIxxxx~1, JJ~1..JJ~9), and NTFS alternate data
// streams (.git::$INDEX_ALLOCATION). Callers must pass the slashed form:
// filepath.Clean would turn the slashes back into backslashes on Windows, so
// the ".git/" prefix would never match.
func IsVCSDirName(name string) bool {
	if i := strings.IndexByte(name, ':'); i >= 0 {
		name = name[:i]
	}
	name = strings.TrimRight(name, ". ")
	lower := strings.ToLower(name)

	switch lower {
	case ".git", ".jj", ".fslckout", "_fossil_":
		return true
	}

	n := len(lower)
	if n < 4 || lower[n-2] != '~' || lower[n-1] < '1' || lower[n-1] > '9' {
		return false
	}
	if lower[:n-2] == "git" || lower[:n-2] == "jj" {
		return true
	}
	if n >= 5 && n <= 8 && strings.HasPrefix(lower, "gi") {
		for i := 2; i < n-2; i++ {
			if !isASCIIHex(lower[i]) {
				return false
			}
		}

		return true
	}

	return false
}

// checkSymlinkLeadingPath refuses to write through a symlinked path component.
// safePath resolves the longest existing prefix and rejects escapes, but a
// symlink that points inside the store (e.g. evil -> .git/config) passes that
// check; writing through it would let a remote tree plant files in .git. This
// mirrors git's has_symlink_leading_path.
func (s *Store) checkSymlinkLeadingPath(path string) error {
	link, err := s.linkOnPath(filepath.Dir(path))
	if err != nil {
		return err
	}
	if link != "" {
		return fmt.Errorf("refusing to write through symlinked path component %q", link)
	}

	return nil
}

// linkOnPath returns the first existing component of path below the store
// root that is a symlink, or an empty string if there is none.
func (s *Store) linkOnPath(path string) (string, error) {
	rel, err := filepath.Rel(s.path, path)
	if err != nil {
		return "", err
	}

	if rel == "." {
		// The root itself is not a component below the root.
		return "", nil
	}

	cur := s.path
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)

		fi, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				// The remaining components do not exist yet.
				return "", nil
			}

			return "", err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return cur, nil
		}
	}

	return "", nil
}

// checkSymlinkEscape resolves the longest existing prefix of path and verifies
// that it does not escape the store root. This catches symlinked store entries
// (including intermediate directory symlinks) while still allowing paths whose
// trailing components do not exist yet, e.g. when creating a new secret. It
// returns the real location of that prefix relative to the root.
func (s *Store) checkSymlinkEscape(path string) (string, error) {
	root, err := filepath.EvalSymlinks(s.path)
	if err != nil {
		// The store root itself cannot be resolved. Fall back to the
		// configured path so we do not reject every operation.
		root = s.path
	}

	// Walk up until we find a component that exists on disk. The trailing
	// components of a path that is about to be created do not exist yet.
	existing := path
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}

		parent := filepath.Dir(existing)
		if parent == existing {
			// Reached the filesystem root without finding anything.
			return ".", nil
		}

		existing = parent
	}

	realPath, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", fmt.Errorf("failed to resolve path %q: %w", path, err)
	}

	if realPath != root && !strings.HasPrefix(realPath, root+string(filepath.Separator)) {
		return "", fmt.Errorf("path traversal detected: %q escapes store root", path)
	}

	return filepath.Rel(root, realPath)
}

// writePath resolves name for an operation that creates or replaces the entry.
// It refuses symlinked parent directories and removes a symlink at the
// destination, so the write replaces the link (e.g. evil -> .git/config) and
// never follows it.
func (s *Store) writePath(name string) (string, error) {
	filename, err := s.entryPath(name)
	if err != nil {
		return "", err
	}

	if fi, err := os.Lstat(filename); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(filename); err != nil {
			return "", err
		}
	}

	return filename, nil
}

// Get retrieves the named content.
func (s *Store) Get(ctx context.Context, name string) ([]byte, error) {
	if runtime.GOOS == "windows" {
		name = filepath.FromSlash(name)
	}

	path, err := s.safePath(name)
	if err != nil {
		return nil, err
	}
	debug.V(3).Log("Reading %s from %s", name, path)

	return os.ReadFile(path)
}

// Set writes the given content.
func (s *Store) Set(ctx context.Context, name string, value []byte) error {
	if runtime.GOOS == "windows" {
		name = filepath.FromSlash(name)
	}

	filename, err := s.writePath(name)
	if err != nil {
		return err
	}

	filedir := filepath.Dir(filename)

	if !fsutil.IsDir(filedir) {
		if err := os.MkdirAll(filedir, 0o700); err != nil {
			return err
		}
	}
	debug.V(3).Log("Writing %s to %q", name, filename)

	// if we ever try to write a secret that is identical (in ciphertext) to the secret in store,
	// we might want to act differently
	// (for instance, by not adding/committing/pushing the secret in git,
	//  or by panicking in the case of password generation)
	oldvalue, err := os.ReadFile(filename)
	if err == nil && bytes.Equal(oldvalue, value) {
		return store.ErrMeaninglessWrite
	}

	perm := os.FileMode(0o600) &^ os.FileMode(fsutil.Umask())

	return writeFileAtomic(filename, value, perm)
}

// writeFileAtomic writes value to filename atomically via a temporary file in
// the same directory so crashes never truncate secrets and permissions are
// restricted from creation.
func writeFileAtomic(filename string, value []byte, perm os.FileMode) error {
	dir := filepath.Dir(filename)
	tmp, err := os.CreateTemp(dir, ".gopass-tmp-*")
	if err != nil {
		return err
	}

	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(value); err != nil {
		_ = tmp.Close()

		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()

		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()

		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, filename); err != nil {
		return err
	}

	cleanup = false

	return nil
}

// Move moves the named entity to the new location.
func (s *Store) Move(ctx context.Context, from, to string, del bool) error {
	if runtime.GOOS == "windows" {
		from = filepath.FromSlash(from)
		to = filepath.FromSlash(to)
	}

	// A move removes from, a copy only reads it.
	resolve := s.safePath
	if del {
		resolve = s.entryPath
	}
	fromFn, err := resolve(from)
	if err != nil {
		return err
	}
	toFn, err := s.writePath(to)
	if err != nil {
		return err
	}
	toDir := filepath.Dir(toFn)

	if !fsutil.IsDir(toDir) {
		if err := os.MkdirAll(toDir, 0o700); err != nil {
			return fmt.Errorf("failed to create directory %q: %w", toDir, err)
		}
	}
	debug.V(3).Log("Copying %q (%q) to %q (%q)", from, fromFn, to, toFn)

	if del {
		if err := os.Rename(fromFn, toFn); err != nil {
			return fmt.Errorf("failed to copy %q to %q: %w", from, to, err)
		}

		return s.removeEmptyParentDirectories(fromFn)
	}

	return fsutil.CopyFile(fromFn, toFn)
}

// Delete removes the named entity.
func (s *Store) Delete(ctx context.Context, name string) error {
	if runtime.GOOS == "windows" {
		name = filepath.FromSlash(name)
	}
	path, err := s.entryPath(name)
	if err != nil {
		return err
	}
	if path == s.path {
		return fmt.Errorf("refusing to delete store root %q", s.path)
	}
	debug.V(3).Log("Deleting %s from %s", name, path)

	if err := os.Remove(path); err != nil {
		return err
	}

	return s.removeEmptyParentDirectories(path)
}

// Deletes all empty parent directories up to the store root.
func (s *Store) removeEmptyParentDirectories(path string) error {
	if runtime.GOOS == "windows" {
		path = filepath.FromSlash(path)
	}
	parent := filepath.Dir(path)

	if relpath, err := filepath.Rel(s.path, parent); err != nil {
		return err
	} else if strings.HasPrefix(relpath, ".") {
		return nil
	}

	debug.V(1).Log("removing empty parent dir: %q", parent)
	err := os.Remove(parent)
	switch {
	case err == nil:
		return s.removeEmptyParentDirectories(parent)
	case notEmptyErr(err):
		// ignore when directory is non-empty.
		return nil
	default:
		return err
	}
}

// Exists checks if the named entity exists.
func (s *Store) Exists(ctx context.Context, name string) bool {
	if runtime.GOOS == "windows" {
		name = filepath.FromSlash(name)
	}
	path, err := s.safePath(name)
	if err != nil {
		return false
	}
	found := fsutil.IsFile(path)
	debug.V(2).Log("Checking if '%s' exists at %s: %t", name, path, found)

	return found
}

// List returns a list of all entities
// e.g. foo, far/bar baz/.bang
// directory separator are normalized using `/`.
func (s *Store) List(ctx context.Context, prefix string) ([]string, error) {
	prefix = strings.TrimPrefix(prefix, "/")
	debug.V(2).Log("Listing %s/%s", s.path, prefix)

	files := make([]string, 0, 100)
	if err := walkSymlinks(s.path, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		relPath := strings.TrimPrefix(path, s.path+string(filepath.Separator)) + string(filepath.Separator)
		if runtime.GOOS == "windows" {
			relPath = filepath.ToSlash(relPath)
		}
		if info.IsDir() && strings.HasPrefix(info.Name(), ".") && path != s.path && !strings.HasPrefix(prefix, relPath) && filepath.Base(path) != filepath.Base(prefix) {
			debug.V(3).Log("skipping dot dir (relPath: %s, prefix: %s)", relPath, prefix)

			return filepath.SkipDir
		}
		if info.IsDir() {
			return nil
		}
		if path == s.path {
			return nil
		}
		name := strings.TrimPrefix(path, s.path+string(filepath.Separator))
		if runtime.GOOS == "windows" {
			name = filepath.ToSlash(name)
		}
		if !strings.HasPrefix(name, prefix) {
			return nil
		}

		files = append(files, name)

		return nil
	}); err != nil {
		return nil, err
	}
	sort.Strings(files)

	return files, nil
}

// IsDir returns true if the named entity is a directory.
func (s *Store) IsDir(ctx context.Context, name string) bool {
	if runtime.GOOS == "windows" {
		name = filepath.FromSlash(name)
	}
	path, err := s.safePath(name)
	if err != nil {
		debug.V(2).Log("%s: %s", name, err)

		return false
	}
	isDir := fsutil.IsDir(path)
	debug.V(2).Log("%s at %s is a directory? %t", name, path, isDir)

	return isDir
}

// Prune removes a named directory.
func (s *Store) Prune(ctx context.Context, prefix string) error {
	path, err := s.entryPath(prefix)
	if err != nil {
		return err
	}
	if path == s.path {
		return fmt.Errorf("refusing to prune store root %q", s.path)
	}
	debug.Log("Purning %s from %s", prefix, path)

	if err := os.RemoveAll(path); err != nil {
		return err
	}

	return s.removeEmptyParentDirectories(path)
}

// SetSymlink creates (or replaces) a symlink at name pointing at target. It is
// used to materialise symlinked secrets from a remote tree. Any existing file
// or link at name is removed first. Only relative targets that stay inside the
// store root and outside .git are accepted, so a crafted remote tree cannot
// plant a link that escapes the store or points into the git metadata. A
// symlinked parent directory of name is refused.
func (s *Store) SetSymlink(_ context.Context, name, target string) error {
	if runtime.GOOS == "windows" {
		name = filepath.FromSlash(name)
	}

	path, err := s.entryPath(name)
	if err != nil {
		return err
	}

	if err := s.validateSymlinkTarget(path, target); err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	if _, err := os.Lstat(path); err == nil {
		if err := os.Remove(path); err != nil {
			return err
		}
	}

	return os.Symlink(target, path)
}

// validateSymlinkTarget applies ValidateLinkTarget and then resolves the
// existing part of the target on disk, so a target that passes through another
// link cannot leave the store root or reach the VCS metadata either.
func (s *Store) validateSymlinkTarget(linkPath, target string) error {
	rel, err := filepath.Rel(s.path, linkPath)
	if err != nil {
		return err
	}
	if err := ValidateLinkTarget(filepath.ToSlash(rel), target); err != nil {
		return err
	}

	realRel, err := s.checkSymlinkEscape(filepath.Join(filepath.Dir(linkPath), filepath.FromSlash(target)))
	if err != nil {
		return err
	}

	return rejectVCSDir(realRel)
}

// ValidateLinkTarget reports whether a symlink at the slash-separated store
// path name may point at target. It rejects targets that are empty or
// absolute, that leave the store root, or that lead into a VCS metadata
// directory. A ".." after a named component is rejected as well: the named
// component may itself be a link, and then the lexical result is wrong.
func ValidateLinkTarget(name, target string) error {
	if target == "" {
		return fmt.Errorf("refusing empty symlink target")
	}
	// On Windows a target like \dir is relative to the root of the drive, and
	// filepath.IsAbs does not report it.
	slashed := filepath.ToSlash(target)
	if filepath.IsAbs(target) || path.IsAbs(slashed) || filepath.VolumeName(target) != "" {
		return fmt.Errorf("refusing absolute symlink target %q", target)
	}

	named := false
	for _, part := range strings.Split(slashed, "/") {
		switch part {
		case "", ".":
		case "..":
			if named {
				return fmt.Errorf("refusing symlink target %q with a parent reference after a name", target)
			}
		default:
			named = true
		}
	}

	resolved := path.Join(path.Dir(name), slashed)
	if resolved == ".." || strings.HasPrefix(resolved, "../") {
		return fmt.Errorf("refusing symlink target %q escaping the store root", target)
	}

	return rejectVCSDir(resolved)
}

// Name returns the name of this backend.
func (s *Store) Name() string {
	return "fs"
}

// Version returns the version of this backend.
func (s *Store) Version(context.Context) semver.Version {
	return s.version
}

// String implements fmt.Stringer.
func (s *Store) String() string {
	return fmt.Sprintf("fs(%s,path:%s)", s.version.String(), s.path)
}

// Path returns the path to this storage.
func (s *Store) Path() string {
	return s.path
}
