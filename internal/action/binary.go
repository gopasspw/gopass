package action

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/urfave/cli/v3"
)

var binstdin = os.Stdin

// Cat prints to or reads from STDIN/STDOUT.
// If the content is piped to stdin, it is written to the secret.
// Otherwise, the secret content is printed to stdout.
func (s *binaryHandler) Cat(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	name := cmd.Args().First()
	if name == "" {
		return exit.Error(exit.NoName, nil, "Usage: %s cat <NAME>", cmd.Root().Name)
	}

	// handle pipe to stdin.
	info, err := binstdin.Stat()
	if err != nil {
		return exit.Error(exit.IO, err, "failed to stat stdin: %s", err)
	}

	// if content is piped to stdin, read and save it.
	if info.Mode()&os.ModeCharDevice == 0 {
		if err := s.Store.ValidateSecretName(name); err != nil {
			return exit.Error(exit.Usage, err, "%s", err)
		}

		debug.Log("Reading from STDIN ...")
		content := &bytes.Buffer{}

		if written, err := io.Copy(content, binstdin); err != nil {
			return exit.Error(exit.IO, err, "Failed to copy after %d bytes: %s", written, err)
		}

		sec, err := secFromBytes(name, "STDIN", content.Bytes())
		if err != nil {
			return exit.Error(exit.IO, err, "Failed to parse secret from STDIN: %v", err)
		}
		if err = s.Store.Set(
			ctxutil.WithCommitMessage(ctx, "Read secret from STDIN"),
			name,
			sec,
		); err != nil {
			return exit.Error(exit.Unknown, err, "Failed to write secret from STDIN: %v", err)
		}

		return nil
	}

	buf, err := s.binaryGet(ctx, name)
	if err != nil {
		return exit.Error(exit.Decrypt, err, "failed to read secret: %s", err)
	}
	debug.Log("read %d decoded bytes from secret %s", len(buf), name)

	fmt.Fprint(stdout, displayText(ctx, string(buf)))

	return nil
}

func sanitizeHeaderFilename(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '"' || unicode.IsControl(r) {
			return -1
		}

		return r
	}, name)
}

func secFromBytes(dst, src string, in []byte) (gopass.Secret, error) {
	debug.Log("Read %d bytes from %s to %s", len(in), src, dst)

	sec := secrets.NewAKV()
	filename := sanitizeHeaderFilename(filepath.Base(src))
	if err := sec.Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", filename)); err != nil {
		debug.Log("Failed to set Content-Disposition: %q", err)
	}
	if err := sec.Set("Content-Transfer-Encoding", "Base64"); err != nil {
		debug.Log("Failed to set Content-Transfer-Encoding: %q", err)
	}

	var written int
	encoder := base64.NewEncoder(base64.StdEncoding, sec)
	n, err := encoder.Write(in)
	if err != nil {
		debug.Log("Failed to write to base64 encoder: %v", err)

		return sec, err
	}
	written += n

	if err := encoder.Close(); err != nil {
		debug.Log("Failed to finalize base64 payload: %v", err)

		return sec, err
	}
	n, err = sec.Write([]byte("\n"))
	if err != nil {
		debug.Log("Failed to write to secret: %v", err)

		return sec, err
	}
	written += n

	debug.Log("Wrote %d bytes of Base64 encoded bytes to secret", written)

	return sec, nil
}

// BinaryCopy copies either from the filesystem to the store or from the store
// to the filesystem.
func (s *binaryHandler) BinaryCopy(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	from := cmd.Args().Get(0)
	to := cmd.Args().Get(1)

	// argument checking is in s.binaryCopy.
	if err := s.binaryCopy(ctx, cmd, from, to, false); err != nil {
		return exit.Error(exit.Unknown, err, "%s", err)
	}

	return nil
}

// BinaryMove works like Copy but will remove (shred/wipe) the source
// after a successful copy. Mostly useful for securely moving secrets into
// the store if they are no longer needed / wanted on disk afterwards.
func (s *binaryHandler) BinaryMove(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	from := cmd.Args().Get(0)
	to := cmd.Args().Get(1)

	// argument checking is in s.binaryCopy.
	if err := s.binaryCopy(ctx, cmd, from, to, true); err != nil {
		return exit.Error(exit.Unknown, err, "%s", err)
	}

	return nil
}

// isFilePath returns true if the given string is likely a file path.
func isFilePath(s string) bool {
	// this heuristic tries to detect filepaths that are not valid secret names.
	// this should trigger in case a file and secret names are mixed up.
	if filepath.IsAbs(s) || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") ||
		strings.HasPrefix(s, `.\`) || strings.HasPrefix(s, `..\`) {
		return true
	}

	return fsutil.IsFile(s)
}

// isInStore returns true if the given file is in the store or a mounted substore.
func (s *binaryHandler) isInStore(fn string) bool {
	_, _, ok := s.matchStorePath(fn)

	return ok
}

// canonicalPath returns the absolute, symlink-resolved path for p. When p does
// not yet exist on disk, it resolves the deepest existing ancestor directory
// and re-appends the remaining path components.
func canonicalPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	dir := filepath.Dir(abs)
	base := filepath.Base(abs)
	if dir == abs {
		return abs, nil
	}
	if resolvedDir, err := canonicalPath(dir); err == nil {
		return filepath.Join(resolvedDir, base), nil
	}

	return abs, nil
}

// matchStorePath checks whether fn resolves to a path inside the root store or
// any mounted substore. Mounted substores are checked longest-path-first so
// mounts nested under the root store match their mount alias.
func (s *binaryHandler) matchStorePath(fn string) (string, string, bool) {
	fp, err := canonicalPath(fn)
	if err != nil {
		return "", "", false
	}

	type mountEntry struct {
		alias string
		path  string
	}
	mounts := s.Store.Mounts()
	entries := make([]mountEntry, 0, len(mounts))
	for alias, mp := range mounts {
		absMP, err := canonicalPath(mp)
		if err != nil {
			continue
		}
		entries = append(entries, mountEntry{alias: alias, path: absMP})
	}
	sort.Slice(entries, func(i, j int) bool {
		if len(entries[i].path) != len(entries[j].path) {
			return len(entries[i].path) > len(entries[j].path)
		}

		return entries[i].alias < entries[j].alias
	})

	for _, e := range entries {
		if isSubpath(e.path, fp) {
			rel, err := filepath.Rel(e.path, fp)
			if err != nil {
				return e.alias, "", true
			}
			if rel == "." {
				rel = ""
			}

			return e.alias, filepath.ToSlash(rel), true
		}
	}

	if rootPath := s.Store.Path(); isSubpath(rootPath, fp) {
		absRoot, err := canonicalPath(rootPath)
		if err != nil {
			return "", "", true
		}
		rel, err := filepath.Rel(absRoot, fp)
		if err != nil {
			return "", "", true
		}
		if rel == "." {
			rel = ""
		}

		return "", filepath.ToSlash(rel), true
	}

	return "", "", false
}

// storeFSPathSuggestion checks whether to is a filesystem path pointing inside
// the root store or a mounted substore. If so, it returns a suggested
// store-relative secret name and true.
//
// When the current working directory is already inside a store, bare relative
// names (e.g. "foo" or "sub/foo") are treated as normal store-relative secret
// names rather than filesystem paths.
func (s *binaryHandler) storeFSPathSuggestion(from, to string) (string, bool) {
	if !filepath.IsAbs(to) && s.isInStore(".") {
		return "", false
	}

	alias, rel, ok := s.matchStorePath(to)
	if !ok {
		return "", false
	}

	if rel == "" {
		rel = filepath.Base(from)
	}
	if alias != "" {
		return path.Join(alias, rel), true
	}

	return rel, true
}

// resolveStoreDestination expands a directory destination in the store to
// "<to>/<basename(from)>" when to ends with "/" or refers to an existing store
// directory (including a mount point) that is not itself a secret.
func (s *binaryHandler) resolveStoreDestination(ctx context.Context, from, to string) string {
	base := filepath.Base(from)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return to
	}

	if strings.HasSuffix(to, "/") {
		trimmed := strings.TrimSuffix(to, "/")
		if store.ValidateSecretName(trimmed) == nil {
			return path.Join(trimmed, base)
		}

		return to
	}

	if store.ValidateSecretName(to) == nil && s.Store.IsDir(ctx, to) && !s.Store.Exists(ctx, to) {
		return path.Join(to, base)
	}

	return to
}

// isSubpath returns true if target is base itself or located below it.
// Only whole path elements are compared, so "/a/b-backup" is not below "/a/b".
func isSubpath(base, target string) bool {
	if base == "" {
		return false
	}
	absBase, err := canonicalPath(base)
	if err != nil {
		return false
	}
	absTarget, err := canonicalPath(target)
	if err != nil {
		return false
	}
	if absTarget == absBase {
		return true
	}
	if !strings.HasSuffix(absBase, string(filepath.Separator)) {
		absBase += string(filepath.Separator)
	}

	return strings.HasPrefix(absTarget, absBase)
}

// binaryCopy implements the control flow for copy and move. We support two
// workflows:.
// 1. From the filesystem to the store.
// 2. From the store to the filesystem.
//
// Copying secrets in the store must be done through the regular copy command.
func (s *binaryHandler) binaryCopy(ctx context.Context, cmd *cli.Command, from, to string, deleteSource bool) error {
	if from == "" || to == "" {
		op := "copy"
		if deleteSource {
			op = "move"
		}

		return fmt.Errorf("usage: %s fs%s from to", cmd.Root().Name, op)
	}

	// The direction is determined by the source: if "from" is a real file on
	// disk we copy from the filesystem into the store, otherwise we copy from
	// the store out to the filesystem. We deliberately key off "from" so that a
	// destination which happens to share a name with a file in the current
	// directory (e.g. "gopass fscopy test test") is still treated as a store
	// entry. fscopy does not support copying between two files, so once the
	// source is known the destination side is unambiguous. See #3340.
	switch {
	case isFilePath(from):
		// the source is a file on disk, so the destination is a store entry,
		// even if a same-named file happens to exist in the working directory.
		if s.isInStore(from) {
			out.Warningf(ctx, "Ambiguity detected. Source %q is in the store. Use --force if intended", from)
			if !cmd.Bool("force") {
				return fmt.Errorf("ambiguity detected. Source is in the store")
			}
		}

		return s.binaryCopyFromFileToStore(ctx, from, to, deleteSource)
	case s.Store.Exists(ctx, from) && s.Store.Exists(ctx, to):
		// the source is not a file but both names resolve to secrets, so we
		// cannot tell which one is meant to be the file. Copying from one
		// secret to another is not supported here; use cp instead.
		return fmt.Errorf("ambiguity detected. Either from or to must be a file. Use gopass cp to copy between secrets")
	case s.Store.Exists(ctx, from):
		// the source is a store entry, so the destination is a file on disk.
		if s.isInStore(to) {
			out.Warningf(ctx, "Ambiguity detected. Destination %q is in the store. Use --force if intended", to)
			if !cmd.Bool("force") {
				return fmt.Errorf("ambiguity detected. Destination is in the store")
			}
		}

		return s.binaryCopyFromStoreToFile(ctx, from, to, deleteSource)
	default:
		// the source is neither a file on disk nor an existing secret.
		return fmt.Errorf("%q is neither a file nor a secret in the store", from)
	}
}

func (s *binaryHandler) binaryCopyFromFileToStore(ctx context.Context, from, to string, deleteSource bool) error {
	if suggestion, ok := s.storeFSPathSuggestion(from, to); ok {
		return fmt.Errorf("destination %q is a filesystem path inside the password store; use a store-relative secret name instead (e.g. %q)", to, suggestion)
	}

	to = s.resolveStoreDestination(ctx, from, to)

	if err := s.Store.ValidateSecretName(to); err != nil {
		return err
	}

	if deleteSource {
		fi, err := os.Lstat(from)
		if err != nil {
			return fmt.Errorf("failed to inspect source file %q: %w", from, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to move/shred symlink %q", from)
		}
	}

	// if the source is a file the destination must not to avoid ambiguities.
	// if necessary this can be resolved by using a absolute path for the file
	// and a relative one for the secret.

	// copy from FS to store.
	buf, err := os.ReadFile(from)
	if err != nil {
		return fmt.Errorf("failed to read file from %q: %w", from, err)
	}

	sec, err := secFromBytes(to, from, buf)
	if err != nil {
		return fmt.Errorf("failed to parse secret from input: %w", err)
	}
	if err := s.Store.Set(
		ctxutil.WithCommitMessage(ctx, fmt.Sprintf("Copy data from %s to %s", from, to)), to, sec,
	); err != nil {
		return fmt.Errorf("failed to save buffer to store: %w", err)
	}

	if !deleteSource {
		return nil
	}

	// it's important that we return if the validation fails, because
	// in that case we don't want to shred our (only) copy of this data!.
	if err := s.binaryValidate(ctx, buf, to); err != nil {
		return fmt.Errorf("failed to validate written data: %w", err)
	}
	if err := fsutil.Shred(from, 8); err != nil {
		return fmt.Errorf("failed to shred data: %w", err)
	}

	return nil
}

func safeExtractBasename(from string) string {
	normalized := strings.ReplaceAll(from, "\\", "/")
	base := path.Base(normalized)
	if base == "" || base == "." || base == ".." || strings.ContainsAny(base, "/\\") {
		return ""
	}
	for _, r := range base {
		if unicode.IsControl(r) {
			return ""
		}
	}

	return base
}

func binaryValidateFile(to string, expected []byte) error {
	lfi, err := os.Lstat(to)
	if err != nil {
		return fmt.Errorf("failed to stat written file %q: %w", to, err)
	}
	if lfi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to validate symlink %q", to)
	}
	if !lfi.Mode().IsRegular() {
		return fmt.Errorf("written path %q is not a regular file", to)
	}

	f, err := os.Open(to)
	if err != nil {
		return fmt.Errorf("failed to read written file %q: %w", to, err)
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return fmt.Errorf("failed to hash written file %q: %w", to, err)
	}

	expectedSum := sha256.Sum256(expected)
	diskSum := hex.EncodeToString(h.Sum(nil))
	wantSum := hex.EncodeToString(expectedSum[:])

	debug.Log("disk: %s (%d bytes), expected: %s (%d bytes)", diskSum, n, wantSum, len(expected))

	if n != int64(len(expected)) || diskSum != wantSum {
		return fmt.Errorf("hashsum mismatch (disk: %s, expected: %s)", diskSum, wantSum)
	}

	return nil
}

func (s *binaryHandler) binaryCopyFromStoreToFile(ctx context.Context, from, to string, deleteSource bool) error {
	// if the source is no file we assume it's a secret and to is a filename
	// (which may already exist or not).

	// copy from store to FS.
	buf, err := s.binaryGet(ctx, from)
	if err != nil {
		return fmt.Errorf("failed to read data from %q: %w", from, err)
	}
	if fsutil.IsDir(to) {
		base := safeExtractBasename(from)
		if base == "" {
			return fmt.Errorf("invalid destination filename derived from %q", from)
		}
		to = filepath.Join(to, base)
	}
	if err := fsutil.WritePrivateFile(to, buf); err != nil {
		return fmt.Errorf("failed to write data to %q: %w", to, err)
	}

	if !deleteSource {
		return nil
	}

	// as before: if validation of the written on-disk file fails, we MUST NOT
	// delete the (only) source in the store.
	if err := binaryValidateFile(to, buf); err != nil {
		return fmt.Errorf("failed to validate the written data: %w", err)
	}
	if err := s.Store.Delete(ctx, from); err != nil {
		return fmt.Errorf("failed to delete %q from the store: %w", from, err)
	}

	return nil
}

func (s *binaryHandler) binaryValidate(ctx context.Context, buf []byte, name string) error {
	h := sha256.New()
	_, _ = h.Write(buf)
	fileSum := hex.EncodeToString(h.Sum(nil))
	h.Reset()

	debug.Log("in: %s (%d bytes)", fileSum, len(buf))

	var err error
	buf, err = s.binaryGet(ctx, name)
	if err != nil {
		return fmt.Errorf("failed to read %q from the store: %w", name, err)
	}
	_, _ = h.Write(buf)
	storeSum := hex.EncodeToString(h.Sum(nil))

	debug.Log("store: %s (%d bytes)", storeSum, len(buf))

	if fileSum != storeSum {
		return fmt.Errorf("hashsum mismatch (file: %s, store: %s)", fileSum, storeSum)
	}

	return nil
}

func isBase64Encoded(sec gopass.Secret) bool {
	for _, k := range []string{
		"Content-Transfer-Encoding",
		"content-transfer-encoding",
	} {
		cte, _ := sec.Get(k)
		if strings.ToLower(cte) == "base64" {
			return true
		}
	}

	return false
}

func (s *binaryHandler) binaryGet(ctx context.Context, name string) ([]byte, error) {
	sec, err := s.Store.Get(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("failed to read %q from the store: %w", name, err)
	}

	if !isBase64Encoded(sec) {
		debug.Log("handling non-base64 secret")

		// need to use sec.Bytes() otherwise the first line is missing.
		return sec.Bytes(), nil
	}

	debug.Log("decoding Base64 encoded secret")
	body := sec.Body()
	buf, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return nil, fmt.Errorf("failed to encode to base64: %w", err)
	}

	debug.Log("decoded %d Base64 chars into %d bytes", len(body), len(buf))
	if len(buf) < 1 {
		debug.Log("decoded empty body (%d Base64 chars)", len(body))
	}

	return buf, nil
}

// Sum decodes binary content and computes the SHA256 checksum.
// It prints the checksum to stdout.
func (s *binaryHandler) Sum(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	name := cmd.Args().First()
	if name == "" {
		return exit.Error(exit.Usage, nil, "Usage: %s sha256 name", cmd.Root().Name)
	}

	buf, err := s.binaryGet(ctx, name)
	if err != nil {
		return exit.Error(exit.Decrypt, err, "failed to read secret: %s", err)
	}

	h := sha256.New()
	_, _ = h.Write(buf)
	out.Printf(ctx, "%x", h.Sum(nil))

	return nil
}
