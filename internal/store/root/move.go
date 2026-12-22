package root

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/termio"
)

// Copy will copy one entry to another location. Multi-store copies are
// supported. Each entry has to be decoded and encoded for the destination
// to make sure it's encrypted for the right set of recipients.
func (r *Store) Copy(ctx context.Context, from, to string) error {
	debug.Log("Copy %s to %s", from, to)

	return r.move(ctx, from, to, false)
}

// Move will move one entry from one location to another. Cross-store moves are
// supported. Moving an entry will decode it from the old location, encode it
// for the destination store with the right set of recipients and remove it
// from the old location afterwards.
func (r *Store) Move(ctx context.Context, from, to string) error {
	debug.Log("Move %s to %s", from, to)

	return r.move(ctx, from, to, true)
}

// move handles both copy and move operations. Since the only difference is
// deleting the source entry after the copy, we can reuse the same code.
func (r *Store) move(ctx context.Context, from, to string, del bool) error {
	subFrom, fromPrefix := r.getStore(from)
	subTo, toPrefix := r.getStore(to)
	if subFrom == nil || subTo == nil {
		return fmt.Errorf("store is not initialized")
	}

	if err := r.confirmCrossMountMove(ctx, subFrom, subTo, fromPrefix, toPrefix); err != nil {
		return err
	}

	if err := r.moveFromTo(ctx, subFrom, from, to, fromPrefix, del); err != nil {
		return err
	}

	if !ctxutil.IsGitCommit(ctx) {
		return nil
	}

	commitMsg := ctxutil.GetCommitMessage(ctx)
	if del || subFrom.Equals(subTo) {
		if err := subFrom.Storage().TryCommit(ctx, commitMsg); err != nil {
			return fmt.Errorf("failed to commit changes to git (%s): %w", subFrom.Alias(), err)
		}
	}

	if !subFrom.Equals(subTo) {
		if err := subTo.Storage().TryCommit(ctx, commitMsg); err != nil {
			return fmt.Errorf("failed to commit changes to git (%s): %w", subTo.Alias(), err)
		}
	}

	if del || subFrom.Equals(subTo) {
		if config.Bool(config.WithMount(ctx, subFrom.Alias()), "core.autopush") {
			if err := subFrom.Storage().TryPush(ctx, "", ""); err != nil {
				return fmt.Errorf("failed to push change to git remote: %w", err)
			}
		} else {
			debug.Log("not pushing %q to git remote, core.autopush is false", subFrom.Alias())
		}
	}

	if subFrom.Equals(subTo) {
		return nil
	}

	if config.Bool(config.WithMount(ctx, subTo.Alias()), "core.autopush") {
		if err := subTo.Storage().TryPush(ctx, "", ""); err != nil {
			return fmt.Errorf("failed to push change to git remote: %w", err)
		}
	} else {
		debug.Log("not pushing %q to git remote, core.autopush is false", subTo.Alias())
	}

	return nil
}

func (r *Store) confirmCrossMountMove(ctx context.Context, subFrom, subTo *leaf.Store, fromPrefix, toPrefix string) error {
	if subFrom.Equals(subTo) {
		return nil
	}

	fromCrypto := ""
	if subFrom.Crypto() != nil {
		fromCrypto = subFrom.Crypto().Name()
	}
	toCrypto := ""
	if subTo.Crypto() != nil {
		toCrypto = subTo.Crypto().Name()
	}

	if toCrypto == "plain" && fromCrypto != "plain" {
		out.Warningf(ctx, "Destination store %q uses the plaintext backend — secrets will NOT be encrypted!", subTo.Alias())
		if !ctxutil.IsForce(ctx) && !termio.AskForConfirmation(ctx, fmt.Sprintf("Continue moving/copying to plaintext store %q?", subTo.Alias())) {
			return fmt.Errorf("aborted: destination store %q uses plaintext backend", subTo.Alias())
		}

		return nil
	}

	fromRecps, errFrom := subFrom.GetRecipients(ctx, fromPrefix)
	toRecps, errTo := subTo.GetRecipients(ctx, toPrefix)
	if errFrom != nil || errTo != nil {
		return nil
	}

	fromSet := make(map[string]struct{}, len(fromRecps.IDs()))
	for _, id := range fromRecps.IDs() {
		key := id
		if subFrom.Crypto() != nil {
			if fp := subFrom.Crypto().Fingerprint(ctx, id); fp != "" {
				key = fp
			}
		}
		fromSet[key] = struct{}{}
	}

	var added []string
	for _, id := range toRecps.IDs() {
		key := id
		if subTo.Crypto() != nil {
			if fp := subTo.Crypto().Fingerprint(ctx, id); fp != "" {
				key = fp
			}
		}
		if _, exists := fromSet[key]; !exists {
			added = append(added, out.Untrusted(id).String())
		}
	}

	if len(added) == 0 && fromCrypto == toCrypto {
		return nil
	}

	out.Warningf(ctx, "Destination store %q has additional recipients (%v) not present in source store %q", subTo.Alias(), added, subFrom.Alias())
	if !ctxutil.IsForce(ctx) && !termio.AskForConfirmation(ctx, fmt.Sprintf("Continue moving/copying to store %q with broader recipients?", subTo.Alias())) {
		return fmt.Errorf("aborted: destination store %q broadens recipients", subTo.Alias())
	}

	return nil
}

func (r *Store) moveFromTo(ctx context.Context, subFrom *leaf.Store, from, to, fromPrefix string, del bool) error {
	ctx = ctxutil.WithGitCommit(ctx, false)

	// source is a directory and not a "shadowed" leaf
	srcIsDir := r.IsDir(ctx, from) && !r.Exists(ctx, from)
	dstIsDir := r.IsDir(ctx, to)

	if srcIsDir && r.Exists(ctx, to) && !dstIsDir {
		return fmt.Errorf("destination is a file")
	}

	entries := []string{from}
	// if the source is a directory we enumerate all it's children
	// and move them one by one.
	if srcIsDir {
		var err error

		entries, err = subFrom.List(ctx, fromPrefix+"/")
		if err != nil {
			return err
		}
	}

	if len(entries) < 1 {
		debug.Log("Subtree %q has no entries", from)

		return fmt.Errorf("no entries")
	}

	debug.Log("Moving (sub) tree %q to %q (entries: %+v)", from, to, entries)

	var moved uint
	for _, src := range entries {
		dst := computeMoveDestination(src, from, to, srcIsDir, dstIsDir)
		if src == dst {
			debug.Log("skipping %q. src eq dst", src)

			continue
		}
		debug.Log("Moving entry %q (%q) => %q (%q) (srcIsDir:%t, dstIsDir:%t, delete:%t)\n", src, from, dst, to, srcIsDir, dstIsDir, del)

		err := r.directMove(ctx, src, dst, del)
		if err == nil {
			moved++
			debug.Log("directly moved from %q to %q", src, dst)

			continue
		}

		debug.Log("direct move failed to move entry %q to %q: %s. Falling back to get and set", src, dst, err)

		// Copy a reference as is, like a direct move does. Resolving it would
		// write the referenced password to the recipients of the destination.
		content, err := r.GetRaw(ctx, src)
		if err != nil {
			return fmt.Errorf("source %s does not exist in source store %s: %w", from, subFrom.Alias(), err)
		}

		if err := r.Set(ctx, dst, plaintext(content)); err != nil {
			if !errors.Is(err, store.ErrMeaninglessWrite) {
				return fmt.Errorf("failed to save secret %q to store: %w", to, err)
			}
			out.Warningf(ctx, "No need to write: the secret is already there and with the right value")
		}

		if del {
			debug.Log("Deleting moved entry %q from source %q", from, src)

			if err := r.Delete(ctx, src); err != nil {
				return fmt.Errorf("failed to delete secret %q: %w", src, err)
			}
		}

		moved++
	}

	if moved < 1 {
		return fmt.Errorf("no entries moved")
	}

	debug.Log("Moved (sub) tree %q to %q", from, to)

	return nil
}

func (r *Store) directMove(ctx context.Context, from, to string, del bool) error {
	debug.Log("directMove from %q to %q", from, to)

	if err := r.ValidateSecretName(from); err != nil {
		return err
	}
	if err := r.ValidateSecretName(to); err != nil {
		return err
	}

	// will also remove the store prefix, if applicable
	subFrom, from := r.getStore(from)

	// we don't remove store prefix for destination, as it can be a new folder
	subTo, to := r.getStore(to)
	if subFrom == nil || subTo == nil {
		return fmt.Errorf("store is not initialized")
	}

	if !subFrom.Equals(subTo) {
		// Cross-store moves must go through Get+Set so the secret is
		// decrypted and then re-encrypted for the destination store's
		// recipients. Copying the raw ciphertext would leave the secret
		// encrypted only for the source store's key set.
		return fmt.Errorf("cross-store move requires re-encryption")
	}

	debug.Log("directMove from %q to %q: same store", from, to)

	if del {
		return subFrom.Move(ctx, from, to)
	}

	return subFrom.Copy(ctx, from, to)
}

type plaintext []byte

func (p plaintext) Bytes() []byte { return p }

func (p plaintext) SafeStr() string { return "(elided)" }

func computeMoveDestination(src, from, to string, srcIsDir, dstIsDir bool) string {
	// special case: moving up to the root
	if to == "." || to == "/" {
		dstIsDir = false
		to = ""
	}

	// are we moving into an existing directory? Then we just need to prepend
	// it's name to the source.
	// a -> b
	// - a/f1 -> b/a/f1
	// a -> b
	// - a -> b/a
	if dstIsDir {
		if !srcIsDir {
			return path.Join(to, path.Base(src))
		}

		return path.Join(to, src)
	}

	// are we moving a simple file? that's easy
	if !srcIsDir {
		// otherwise we just rename a file to another name
		return to
	}

	// move a/ b, where a is a directory with a trailing slash and b
	// does not exist, i.e. move a to b
	if strings.HasSuffix(from, "/") {
		return path.Join(to, strings.TrimPrefix(src, from))
	}

	// move a b, where a is a directory but not b, i.e. rename a to b.
	// this is applied to every child of a, so we need to remove the
	// old prefix (a) and add the new one (b).
	return path.Join(to, strings.TrimPrefix(src, from))
}

// Delete will remove an single entry from the store.
func (r *Store) Delete(ctx context.Context, name string) error {
	sub, sn := r.getStore(name)
	if sub == nil {
		return fmt.Errorf("store is not initialized")
	}
	if sn == "" {
		return fmt.Errorf("cannot delete a mount point. Use `gopass mounts remove %s`", sub.Alias())
	}

	return sub.Delete(ctx, sn)
}

// Prune will remove a subtree from the Store.
func (r *Store) Prune(ctx context.Context, tree string) error {
	cleanTree := strings.Trim(tree, "/")
	if cleanTree == "" || cleanTree == "." || cleanTree == ".." {
		return fmt.Errorf("cannot prune store root %q", tree)
	}

	for mp := range r.mounts {
		if mp == cleanTree || strings.HasPrefix(mp, cleanTree+"/") {
			return fmt.Errorf("cannot prune subtree with mounts. Unmount first: `gopass mounts remove %s`", mp)
		}
	}

	sub, sn := r.getStore(cleanTree)
	if sub == nil {
		return fmt.Errorf("store is not initialized")
	}
	if sn == "" {
		return fmt.Errorf("cannot prune mount point %q. Unmount first: `gopass mounts remove %s`", cleanTree, sub.Alias())
	}

	return sub.Prune(ctx, sn)
}
