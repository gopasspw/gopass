package leaf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/cui"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/queue"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/pkg/termio"
)

// Convert will convert an existing store to a new store with possibly
// different set of crypto and storage backends. Please note that it
// will happily convert to the same set of backends if requested.
func (s *Store) Convert(ctx context.Context, cryptoBe backend.CryptoBackend, storageBe backend.StorageBackend, move bool) error { //nolint:cyclop
	bDir := filepath.Join(filepath.Dir(s.path), filepath.Base(s.path)+"-backup")
	if move {
		// an existing backup may be the only copy of the store before an earlier conversion
		if _, err := os.Lstat(bDir); err == nil {
			return fmt.Errorf("backup %s already exists, move it away or convert without --move", bDir)
		}
	}

	// use a temp queue so we can flush it before removing the old store
	q := queue.New(ctx)
	ctx = queue.WithQueue(ctx, q)

	// remove any previous attempts
	if pDir := filepath.Join(filepath.Dir(s.path), filepath.Base(s.path)+"-autoconvert"); fsutil.IsDir(pDir) {
		if err := os.RemoveAll(pDir); err != nil {
			return fmt.Errorf("failed to remove previous attempt %q: %w", pDir, err)
		}
	}

	// create temp path
	tmpPath := s.path + "-autoconvert"
	if err := os.MkdirAll(tmpPath, 0o700); err != nil {
		return fmt.Errorf("failed to create temporary conversion directory %s: %w", tmpPath, err)
	}

	debug.Log("create temporary store path for conversion: %s", tmpPath)

	// init new store at temp path
	st, err := backend.InitStorage(ctx, storageBe, tmpPath)
	if err != nil {
		return fmt.Errorf("failed to initialize new storage backend %s: %w", storageBe.String(), err)
	}

	debug.Log("initialized storage %s at %s", st, tmpPath)

	crypto, err := backend.NewCrypto(ctx, cryptoBe)
	if err != nil {
		return fmt.Errorf("failed to initialize new crypto backend %s: %w", cryptoBe.String(), err)
	}

	debug.Log("initialized Crypto %s", crypto)

	tmpStore := &Store{
		alias:   s.alias,
		path:    tmpPath,
		crypto:  crypto,
		storage: st,
	}

	// init new store
	key, err := cui.AskForPrivateKey(ctx, crypto, "Please select a private key")
	if err != nil {
		return fmt.Errorf("failed to ask for the private key for %v: %w", crypto, err)
	}

	if err := tmpStore.Init(ctx, tmpPath, key); err != nil {
		return fmt.Errorf("failed to init new store at %s: %w", tmpPath, err)
	}

	// copy everything from old to temp, including all revisions
	entries, err := s.List(ctx, "")
	if err != nil {
		return fmt.Errorf("failed to list entries of the old store: %w", err)
	}

	out.Printf(ctx, "Converting store ...")
	bar := termio.NewProgressBar(int64(len(entries)))
	bar.Hidden = ctxutil.IsHidden(ctx)
	if !ctxutil.IsTerminal(ctx) || ctxutil.IsHidden(ctx) {
		bar = nil
	}

	// Avoid network operations slowing down the bulk conversion.
	// We will sync with the remote later.
	ctx = ctxutil.WithNoNetwork(ctx, true)
	for _, e := range entries {
		e = strings.TrimPrefix(e, s.alias+Sep)
		debug.Log("converting %s", e)
		revs, err := s.ListRevisions(ctx, e)
		if err != nil {
			// the fs backend does not support revisions. but we can still convert the "latest" (only) revision.
			if !errors.Is(err, backend.ErrNotSupported) || len(revs) < 1 {
				return fmt.Errorf("failed to list revision of %s: %w", e, err)
			}
		}
		// Backends list revisions newest first. Reverse that order instead of
		// sorting by date: dates have one-second resolution and sort.Sort is
		// not stable, so the newest revision might not be written last.
		slices.Reverse(revs)

		skipped := 0
		var last []byte
		for _, r := range revs {
			debug.Log("converting %s@%s", e, r.Hash)
			content, err := s.getRevisionPlaintext(ctx, e, r.Hash)
			if err != nil {
				debug.Log("failed to convert revision %s of %s: %s", r.Hash, e, err)
				// An old revision that cannot be read, such as a deletion commit,
				// is skipped quietly; only one that does not decrypt is reported.
				if errors.Is(err, store.ErrDecrypt) {
					skipped++
				}

				continue
			}

			msg := fmt.Sprintf(
				"%s\n%s\nCommitted as: %s\nDate: %s\nAuthor: %s <%s>",
				r.Subject,
				r.Body,
				r.Hash,
				r.Date.Format(time.RFC3339),
				r.AuthorName,
				r.AuthorEmail,
			)
			ctx := ctxutil.WithCommitMessage(ctx, msg)
			ctx = ctxutil.WithCommitTimestamp(ctx, r.Date)
			if err := tmpStore.Set(ctx, e, plaintext(content)); err != nil {
				debug.Log("failed to write converted revision %s of %s to the new store: %s", r.Hash, e, err)
				skipped++

				continue
			}
			last = content
		}
		if skipped > 0 {
			out.Warningf(ctx, "Skipped %d old revision(s) of %s that could not be decrypted or written", skipped, e)
		}

		// The history may not end at the current value (equal timestamps, merges in
		// some backends), so the current entry is written last when it differs.
		head, err := s.getPlaintext(ctx, e)
		if err != nil {
			return fmt.Errorf("failed to read the current version of %s: %w", e, err)
		}
		if last == nil || !bytes.Equal(last, head) {
			msg := "Convert the current version of " + e + " (it differs from the last revision in history)"
			if err := tmpStore.Set(ctxutil.WithCommitMessage(ctx, msg), e, plaintext(head)); err != nil {
				return fmt.Errorf("failed to write the current version of %s to the new store: %w", e, err)
			}
		}
		bar.Inc()
	}
	bar.Done()

	// flush queue
	_ = q.Close(ctx)

	if !move {
		out.Noticef(ctx, "The store at %s is unchanged. The converted copy is at %s", s.path, tmpPath)

		return nil
	}

	// rename old to backup
	if err := os.Rename(s.path, bDir); err != nil {
		return fmt.Errorf("failed to rename old store from %s to backup at %s: %w", s.path, bDir, err)
	}

	// rename temp to old
	if err := os.Rename(tmpPath, s.path); err != nil {
		return fmt.Errorf("failed to rename temp store %s to old %s: %w", tmpPath, s.path, err)
	}

	// the converted store is now the one at s.path
	tmpStore.path = s.path
	tmpStore.recordBackends(ctx, st.Name())
	ForgetBackends(ctx, tmpPath)

	return nil
}
