package action

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/audit"
	"github.com/gopasspw/gopass/internal/editor"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/queue"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/urfave/cli/v3"
)

type mergeEntry struct {
	name string
	raw  []byte
}

// Merge implements the merge subcommand that allows merging multiple entries.
func (s *secretHandler) Merge(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	to := cmd.Args().First()
	from := cmd.Args().Tail()

	if to == "" || len(from) < 1 {
		return exit.Error(exit.Usage, nil, "usage: %s merge <to> <from> [<from>]", s.Name)
	}

	if err := s.Store.ValidateSecretName(to); err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}

	if err := s.Store.CheckRecipients(ctx, s.Store.MountPoint(to)); err != nil {
		return exit.Error(exit.Recipients, err, "failed to verify recipients for %q: %s", to, err)
	}

	if err := s.confirmCrossMountMerge(ctx, to, from); err != nil {
		return err
	}

	entries, err := s.loadMergeEntries(ctx, cmd.Args().Slice())
	if err != nil {
		return err
	}

	newContent, unchanged, err := s.prepareMergedContent(ctx, cmd, entries)
	if err != nil {
		return err
	}
	if unchanged {
		return nil
	}

	nSec := secrets.ParseAKV(newContent)

	// if the secret has a password, we check its strength
	if pw := nSec.Password(); pw != "" && !cmd.Bool("force") {
		audit.Single(ctx, pw)
	}

	// write result (back) to store
	if err := s.Store.Set(ctxutil.WithCommitMessage(ctx, fmt.Sprintf("Merge %+v", cmd.Args().Slice())), to, nSec); err != nil {
		if !errors.Is(err, store.ErrMeaninglessWrite) {
			return exit.Error(exit.Encrypt, err, "failed to encrypt secret %s: %s", to, err)
		}
		out.Warningf(ctx, "No need to write: the secret is already there and with the right value")

		return nil
	}

	if !cmd.Bool("delete") {
		return nil
	}

	return s.deleteMergedSources(ctx, to, from)
}

func (s *secretHandler) confirmCrossMountMerge(ctx context.Context, to string, from []string) error {
	toMP := s.Store.MountPoint(to)
	cleanTo := strings.Trim(to, "/")
	seen := make(map[string]struct{}, len(from))

	for _, src := range from {
		cleanSrc := strings.Trim(src, "/")
		if cleanSrc == cleanTo || !s.Store.Exists(ctx, src) {
			continue
		}
		if _, dup := seen[cleanSrc]; dup {
			continue
		}
		seen[cleanSrc] = struct{}{}

		srcMP := s.Store.MountPoint(src)
		if srcMP == toMP && s.Store.SameRecipientScope(ctx, src, to) {
			continue
		}

		out.Warningf(ctx, "Merging %q (mount %q) into %q (mount %q) crosses mount or recipient boundaries and may broaden access.",
			out.Untrusted(src), out.Untrusted(doctorStoreLabel(srcMP)), out.Untrusted(to), out.Untrusted(doctorStoreLabel(toMP)))
		if !termio.AskForConfirmation(ctx, fmt.Sprintf("Continue merging %q into %q?", out.Untrusted(src), out.Untrusted(to))) {
			return exit.Error(exit.Aborted, nil, "user aborted cross-mount merge")
		}
	}

	return nil
}

func (s *secretHandler) loadMergeEntries(ctx context.Context, names []string) ([]mergeEntry, error) {
	rawCtx := ctxutil.WithFollowRef(ctxutil.WithShowParsing(ctx, false), false)
	seen := make(map[string]struct{}, len(names))
	entries := make([]mergeEntry, 0, len(names))

	for _, k := range names {
		cleanK := strings.Trim(k, "/")
		if _, dup := seen[cleanK]; dup {
			continue
		}
		seen[cleanK] = struct{}{}

		if !s.Store.Exists(ctx, k) {
			continue
		}
		sec, err := s.Store.Get(rawCtx, k)
		if err != nil {
			return nil, exit.Error(exit.Decrypt, err, "failed to decrypt: %s: %s", k, err)
		}
		entries = append(entries, mergeEntry{name: k, raw: sec.Bytes()})
	}

	return entries, nil
}

func (s *secretHandler) prepareMergedContent(ctx context.Context, cmd *cli.Command, entries []mergeEntry) ([]byte, bool, error) {
	if cmd.Bool("force") {
		return formatForcedMerge(entries), false, nil
	}

	content := &bytes.Buffer{}
	for _, e := range entries {
		if _, err := content.WriteString("\n# Secret: " + e.name + "\n"); err != nil {
			return nil, false, exit.Error(exit.Unknown, err, "failed to write: %s", err)
		}
		if _, err := content.Write(e.raw); err != nil {
			return nil, false, exit.Error(exit.Unknown, err, "failed to write: %s", err)
		}
	}

	ed := editor.Path(ctx, cmd)
	newContent, err := editor.Invoke(ctx, ed, content.Bytes())
	if err != nil {
		return nil, false, exit.Error(exit.Unknown, err, "failed to invoke editor: %s", err)
	}
	if bytes.Equal(content.Bytes(), newContent) {
		return nil, true, nil
	}

	return newContent, false, nil
}

// formatForcedMerge preserves the first non-empty password on line 1 instead
// of prepending a leading blank line/comment that would erase the password.
func formatForcedMerge(entries []mergeEntry) []byte {
	var buf bytes.Buffer

	pwIdx := -1
	var pwLine string
	var pwRest []byte
	for i, e := range entries {
		first, rest, hasNL := bytes.Cut(e.raw, []byte("\n"))
		candidate := strings.TrimRight(string(first), "\r")
		if candidate != "" {
			pwIdx = i
			pwLine = candidate
			if hasNL {
				pwRest = rest
			}

			break
		}
	}

	if pwIdx >= 0 {
		buf.WriteString(pwLine)
		buf.WriteByte('\n')
	}

	for i, e := range entries {
		if i > 0 || pwIdx < 0 {
			if buf.Len() > 0 && !bytes.HasSuffix(buf.Bytes(), []byte("\n")) {
				buf.WriteByte('\n')
			}
			if i > 0 {
				buf.WriteByte('\n')
			}
		}
		buf.WriteString("# Secret: " + e.name + "\n")
		if i == pwIdx {
			buf.Write(pwRest)
		} else {
			buf.Write(e.raw)
		}
	}

	return buf.Bytes()
}

func (s *secretHandler) deleteMergedSources(ctx context.Context, to string, from []string) error {
	// wait until the previous commit is done
	// This wouldn't be necessary if we could handle merging and deleting
	// in a single commit, but then we'd need to expose additional implementation
	// details of the underlying VCS. Or create some kind of transaction on top
	// of the Git wrapper.
	if err := queue.GetQueue(ctx).Idle(time.Minute); err != nil {
		return err
	}

	cleanTo := strings.Trim(to, "/")
	deleted := make(map[string]struct{}, len(from))
	for _, old := range from {
		cleanOld := strings.Trim(old, "/")
		if cleanOld == cleanTo {
			debug.Log("skipping deletion of destination %s repeated in source list", old)

			continue
		}
		if _, dup := deleted[cleanOld]; dup {
			continue
		}
		deleted[cleanOld] = struct{}{}

		if !s.Store.Exists(ctx, old) {
			continue
		}
		debug.Log("deleting merged entry %s", old)
		if err := s.Store.Delete(ctx, old); err != nil {
			return exit.Error(exit.Unknown, err, "failed to delete %s: %s", old, err)
		}
	}

	return nil
}
