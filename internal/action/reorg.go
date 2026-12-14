package action

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"path"
	"sort"
	"strings"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/editor"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/urfave/cli/v3"
)

// Reorg is the action that allows to reorganize a part of the store.
func (s *miscHandler) Reorg(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	prefix := cmd.Args().Get(0)

	// list secrets
	secrets, err := s.Store.List(ctx, -1)
	if err != nil {
		return exit.Error(exit.List, err, "failed to list secrets: %s", err)
	}

	// filter by prefix
	var initialSecrets []string
	if prefix != "" {
		for _, secret := range secrets {
			if strings.HasPrefix(secret, prefix) {
				initialSecrets = append(initialSecrets, secret)
			}
		}
	} else {
		initialSecrets = secrets
	}

	if len(initialSecrets) == 0 {
		out.Printf(ctx, "No secrets found to reorganize.")

		return nil
	}

	// get initial content
	initialContent := []byte(strings.Join(initialSecrets, "\n") + "\n")

	// open editor
	if !ctxutil.IsInteractive(ctx) {
		return exit.Error(exit.Unsupported, nil, "reorg is not supported in non-interactive mode")
	}
	editorPath := editor.Path(ctx, cmd)
	modifiedContent, err := editor.Invoke(ctx, editorPath, initialContent)
	if err != nil {
		return exit.Error(exit.Unknown, err, "failed to invoke editor: %s", err)
	}

	// parse modified secrets
	var modifiedSecrets []string
	scanner := bufio.NewScanner(bytes.NewReader(modifiedContent))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" {
			modifiedSecrets = append(modifiedSecrets, line)
		}
	}
	if err := scanner.Err(); err != nil {
		return exit.Error(exit.IO, err, "failed to parse modified secrets: %s", err)
	}

	return s.ReorgAfterEdit(ctx, initialSecrets, modifiedSecrets)
}

type reorgStep struct {
	from string
	to   string
}

// ReorgAfterEdit performs the reorganization after the user has edited the list of secrets.
func (s *miscHandler) ReorgAfterEdit(ctx context.Context, initialSecrets, modifiedSecrets []string) error {
	if len(initialSecrets) != len(modifiedSecrets) {
		return exit.Error(exit.Usage, nil, "number of secrets must not be changed. Aborting.")
	}

	// calculate moves
	moves := make(map[string]string)
	for i, oldSecret := range initialSecrets {
		newSecret := modifiedSecrets[i]
		if oldSecret != newSecret {
			moves[oldSecret] = newSecret
		}
	}

	if len(moves) == 0 {
		out.Printf(ctx, "No changes detected.")

		return nil
	}

	// validate moves
	if err := s.validateMoves(ctx, moves); err != nil {
		return exit.Error(exit.Usage, err, "failed to validate moves: %s", err)
	}

	// display diff in deterministic order and ask for confirmation
	sortedFroms := make([]string, 0, len(moves))
	for from := range moves {
		sortedFroms = append(sortedFroms, from)
	}
	sort.Strings(sortedFroms)

	out.Printf(ctx, "The following moves will be performed:")
	for _, from := range sortedFroms {
		out.Printf(ctx, "  - %q -> %q", out.Untrusted(from), out.Untrusted(moves[from]))
	}

	if !termio.AskForConfirmation(ctx, "Do you want to proceed?") {
		return exit.Error(exit.Aborted, nil, "user aborted")
	}

	steps, err := planReorgMoves(moves, func(name string) bool {
		return s.Store.Exists(ctx, name)
	})
	if err != nil {
		return exit.Error(exit.Unknown, err, "failed to plan reorganization moves: %s", err)
	}

	// disable automatic commits while executing the batch
	ctx = ctxutil.WithGitCommit(ctx, false)

	// execute moves in safe topological/cycle-staged order
	for _, step := range steps {
		if err := s.Store.Move(ctx, step.from, step.to); err != nil {
			return exit.Error(exit.Unknown, err, "failed to move %q to %q: %s", step.from, step.to, err)
		}
		out.Printf(ctx, "Moved %q to %q", out.Untrusted(step.from), out.Untrusted(step.to))
	}

	// commit every modified mount
	mountSamples := make(map[string]string)
	for _, from := range sortedFroms {
		mp := s.Store.MountPoint(from)
		if _, seen := mountSamples[mp]; !seen {
			mountSamples[mp] = from
		}
	}
	mounts := make([]string, 0, len(mountSamples))
	for mp := range mountSamples {
		mounts = append(mounts, mp)
	}
	sort.Strings(mounts)

	for _, mp := range mounts {
		storage := s.Store.Storage(ctx, mountSamples[mp])
		if storage == nil {
			return exit.Error(exit.Git, nil, "failed to get storage backend for mount %q", mp)
		}
		if err := storage.TryCommit(ctx, "Reorganize secrets"); err != nil {
			return exit.Error(exit.Git, err, "failed to commit changes for mount %q: %s", mp, err)
		}
	}

	out.Printf(ctx, "Successfully reorganized secrets.")

	return nil
}

func (s *miscHandler) validateMoves(ctx context.Context, moves map[string]string) error {
	destinations := make(map[string]string, len(moves))
	for from, to := range moves {
		if err := s.Store.ValidateSecretName(to); err != nil {
			return fmt.Errorf("invalid destination %q: %w", to, err)
		}

		// check for duplicate destinations
		if existingFrom, found := destinations[to]; found {
			return fmt.Errorf("duplicate destination %q for %q and %q", to, from, existingFrom)
		}
		destinations[to] = from

		// check for collisions with existing secrets not being moved away
		if _, isMoved := moves[to]; !isMoved && s.Store.Exists(ctx, to) {
			return fmt.Errorf("destination %q already exists", to)
		}

		// check for cross-mount moves
		fromMount := s.Store.MountPoint(from)
		toMount := s.Store.MountPoint(to)
		if fromMount != toMount {
			return fmt.Errorf("moving secrets across mounts is not supported: %s (%s) -> %s (%s)", from, fromMount, to, toMount)
		}
	}

	return nil
}

// planReorgMoves orders move chains so destinations are vacated before being
// written, and stages cycles (such as a -> b, b -> a) through a temporary
// entry in the same directory so no secret is overwritten.
func planReorgMoves(moves map[string]string, existsFn func(string) bool) ([]reorgStep, error) {
	remaining := maps.Clone(moves)
	reserved := make(map[string]struct{}, len(moves)*2)
	for from, to := range moves {
		reserved[from] = struct{}{}
		reserved[to] = struct{}{}
	}

	steps := make([]reorgStep, 0, len(moves)+2)

	drainChains := func() {
		for {
			var ready []string
			for from, to := range remaining {
				if _, blocked := remaining[to]; !blocked {
					ready = append(ready, from)
				}
			}
			if len(ready) == 0 {
				return
			}
			sort.Strings(ready)
			for _, from := range ready {
				steps = append(steps, reorgStep{from: from, to: remaining[from]})
				delete(remaining, from)
			}
		}
	}

	drainChains()

	for len(remaining) > 0 {
		// Every remaining entry participates in a cycle; pick the smallest key
		// deterministically and break its cycle via a temporary staging name.
		keys := make([]string, 0, len(remaining))
		for k := range remaining {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		start := keys[0]
		target := remaining[start]

		tmp, err := uniqueReorgTempName(start, existsFn, reserved)
		if err != nil {
			return nil, err
		}
		reserved[tmp] = struct{}{}

		steps = append(steps, reorgStep{from: start, to: tmp})
		delete(remaining, start)

		drainChains()

		steps = append(steps, reorgStep{from: tmp, to: target})
	}

	return steps, nil
}

func uniqueReorgTempName(base string, existsFn func(string) bool, reserved map[string]struct{}) (string, error) {
	dir := path.Dir(base)
	for range 32 {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		name := "reorg-tmp-" + hex.EncodeToString(b[:])
		if dir != "." && dir != "/" {
			name = path.Join(dir, name)
		}
		if _, used := reserved[name]; used {
			continue
		}
		if existsFn != nil && existsFn(name) {
			continue
		}

		return name, nil
	}

	return "", fmt.Errorf("failed to allocate temporary staging name for %q", base)
}
