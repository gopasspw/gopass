package leaf

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/termio"
)

// nolint:ifshort
// reencrypt will re-encrypt all entries for the current recipients.
func (s *Store) reencrypt(ctx context.Context) error {
	if s.crypto == nil {
		return backend.ErrNoCryptoBackend
	}

	s.refreshRecipients()

	entries, err := s.List(ctx, "")
	if err != nil {
		return fmt.Errorf("failed to list store: %w", err)
	}

	// Strip mount alias prefix upfront so both workers and batch git-add use the
	// exact same paths.
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if s.alias != "" {
			e = strings.TrimPrefix(e, s.alias+Sep)
		}
		e = strings.TrimPrefix(e, Sep)
		names = append(names, e)
	}

	// Most gnupg setups don't work well with concurrency > 1, but
	// for other backends - e.g. age - this could very well be > 1.
	conc := s.crypto.Concurrency()

	var (
		errMu      sync.Mutex
		workerErrs []error
		succeeded  []string
	)

	// save original value of auto push
	{
		// shadow ctx in this block only
		ctx := ctxutil.WithGitCommit(ctx, false)

		// progress bar
		bar := termio.NewProgressBar(int64(len(names)))
		bar.Hidden = !ctxutil.IsTerminal(ctx) || ctxutil.IsHidden(ctx)

		var wg sync.WaitGroup
		jobs := make(chan string)
		out.Print(ctx, "Starting reencrypt")

		for i := range conc {
			wg.Add(1) // we start a new job
			go func(workerID int) {
				defer wg.Done() // report the job as finished

				// the workers are fed through an unbuffered channel
				for e := range jobs {
					content, err := s.getPlaintext(ctx, e)
					if err != nil {
						errMu.Lock()
						workerErrs = append(workerErrs, fmt.Errorf("worker %d: failed to get current value for %s: %w", workerID, out.Untrusted(e), err))
						errMu.Unlock()

						continue
					}
					if err := s.Set(WithNoGitOps(ctx, conc > 1), e, plaintext(content)); err != nil {
						if !errors.Is(err, store.ErrMeaninglessWrite) {
							errMu.Lock()
							workerErrs = append(workerErrs, fmt.Errorf("worker %d: failed to write %s: %w", workerID, out.Untrusted(e), err))
							errMu.Unlock()

							continue
						}
						debug.Log("Worker %d: Writing secret %s is not needed", workerID, out.Untrusted(e))
					}

					errMu.Lock()
					succeeded = append(succeeded, e)
					errMu.Unlock()
				}
			}(i)
		}

		for _, e := range names {
			// check for context cancellation
			select {
			case <-ctx.Done():
				// We close the channel, so the worker will terminate
				close(jobs)
				// we wait for all workers to have finished
				wg.Wait()

				return fmt.Errorf("context canceled")
			default:
			}

			if bar != nil {
				bar.Inc()
			}

			jobs <- e
		}
		// We close the channel, so the workers will terminate
		close(jobs)
		// we wait for all workers to have finished
		wg.Wait()
		bar.Done()
	}

	for _, werr := range workerErrs {
		out.Errorf(ctx, "%s", out.Untrusted(werr.Error()))
	}

	// if we are working concurrently, we cannot git add during the process
	// to avoid a race condition on git .index.lock file, so we do it now.
	if conc > 1 {
		for _, name := range succeeded {
			p := s.passfile(ctx, name)
			if err := s.storage.TryAdd(ctx, p); err != nil {
				return fmt.Errorf("failed to add %q to git: %w", p, err)
			}

			debug.Log("added %s to git", p)
		}
	}

	if len(succeeded) > 0 || len(workerErrs) == 0 {
		if err := s.storage.TryCommit(ctx, ctxutil.GetCommitMessage(ctx)); err != nil {
			return fmt.Errorf("failed to commit changes to git: %w", err)
		}
	}

	if len(workerErrs) > 0 {
		return fmt.Errorf("failed to re-encrypt %d entr(y/ies): %w", len(workerErrs), errors.Join(workerErrs...))
	}

	return s.reencryptGitPush(ctx)
}

func (s *Store) reencryptGitPush(ctx context.Context) error {
	ctx = config.WithMount(ctx, s.alias)
	if !config.Bool(ctx, "core.autopush") {
		debug.Log("not pushing to git remote, core.autopush is false")

		return nil
	}

	err := s.storage.Push(ctx, "", "")
	if isIgnoredPushError(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to push change to git remote: %w", err)
	}

	RecordAutoPush(ctx, s.storage)

	return nil
}

// refreshRecipients asks a crypto backend that caches the keys of its
// recipients to look them up again.
func (s *Store) refreshRecipients() {
	if r, ok := s.crypto.(interface{ RefreshRecipients() }); ok {
		r.RefreshRecipients()
	}
}
