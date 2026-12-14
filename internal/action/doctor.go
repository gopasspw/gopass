package action

import (
	"context"
	"fmt"
	"os"
	"os/exec"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/backend/storage/gitfs"
	"github.com/gopasspw/gopass/internal/backend/storage/gogit"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/urfave/cli/v3"
)

// Doctor checks the gopass installation for common issues and prints a
// diagnostic report. It exits with a non-zero status if any check fails.
// With --recipients, it performs a detailed recipient consistency check
// across all stores and reports non-canonical IDs, unresolvable recipients,
// and .public-keys/ status.
func (s *miscHandler) Doctor(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	verbose := cmd.Bool("verbose")

	// --recipients mode: detailed recipient diagnostic (Stage 0 / GH-2762).
	if cmd.Bool("recipients") {
		return s.doctorRecipientsDiagnostic(ctx, verbose)
	}

	type check struct {
		name string
		fn   func(context.Context) error
	}

	checks := []check{
		{"GPG binary", s.doctorCheckGPG},
		{"git binary", s.doctorCheckGit},
		{"git identity", s.doctorCheckGitIdentity},
		{"store permissions", s.doctorCheckStorePermissions},
		{"recipient keys", s.doctorCheckRecipients},
	}

	failed := 0
	for _, ch := range checks {
		if err := ch.fn(ctx); err != nil {
			out.Errorf(ctx, "%s: %s", ch.name, err)
			failed++
		} else if verbose {
			out.OKf(ctx, "%s", ch.name)
		}
	}

	// Remote check is advisory — warns but does not fail the command.
	s.doctorCheckGitRemote(ctx)

	if failed > 0 {
		return exit.Error(exit.Doctor, nil, "doctor found %d failing check(s)", failed)
	}

	out.OKf(ctx, "All checks passed")

	return nil
}

// doctorRecipientsDiagnostic runs a detailed recipient consistency check
// across all stores and prints findings to stdout. It returns a non-zero
// exit code if any error-level findings are present.
func (s *miscHandler) doctorRecipientsDiagnostic(ctx context.Context, verbose bool) error {
	if verbose {
		out.Printf(ctx, "Recipient consistency diagnostic — checking all stores ...")
		out.Printf(ctx, "")
	}

	foundAny := false
	hasErrors := false
	var totalWarn, totalErr, totalInfo int

	for _, mp := range s.doctorMountPoints() {
		diags := s.Store.DiagnoseRecipients(ctx, mp)
		if len(diags) == 0 {
			continue
		}

		if !foundAny {
			foundAny = true
		}

		for _, d := range diags {
			label := out.Untrusted(doctorStoreLabel(mp)).String()
			prefix := fmt.Sprintf("[%s] %s:", label, out.Untrusted(d.Recipient))
			msg := out.Untrusted(d.Message)

			switch d.Level {
			case leaf.DiagError:
				out.Errorf(ctx, "%s %s", prefix, msg)
				hasErrors = true
				totalErr++
			case leaf.DiagWarning:
				out.Warningf(ctx, "%s %s", prefix, msg)
				totalWarn++
			case leaf.DiagInfo:
				if !verbose {
					continue
				}

				out.Printf(ctx, "%s %s", prefix, msg)
				totalInfo++
			}
		}
	}

	if !foundAny {
		out.OKf(ctx, "All recipient IDs are canonical and resolvable.")

		return nil
	}

	out.Printf(ctx, "")
	out.Printf(ctx, "Summary: %d error(s), %d warning(s), %d info (use --verbose for all details)",
		totalErr, totalWarn, totalInfo)

	if hasErrors {
		out.Warningf(ctx, "Run 'gopass recipients canonicalize' to fix non-canonical IDs.")
		out.Warningf(ctx, "Run 'gopass sync' to import missing recipient keys from remote.")

		return exit.Error(exit.Recipients, nil, "recipient diagnostic found %d error(s)", totalErr)
	}

	return nil
}

// doctorMountPoints returns the root mount ("") followed by all sub-store mount points.
func (s *miscHandler) doctorMountPoints() []string {
	return append([]string{""}, s.Store.MountPoints()...)
}

// doctorCheckGPG fails if any store uses GPG encryption but the gpg binary is not found.
func (s *miscHandler) doctorCheckGPG(_ context.Context) error {
	for _, mp := range s.doctorMountPoints() {
		sub, err := s.Store.GetSubStore(mp)
		if err != nil || sub == nil {
			continue
		}

		if sub.Crypto() == nil {
			return fmt.Errorf("no crypto backend initialized for store %q", doctorStoreLabel(mp))
		}

		if sub.Crypto().Name() == "gpg" {
			if _, err := exec.LookPath("gpg"); err != nil {
				return fmt.Errorf("gpg binary not found in PATH (required by store %q)", doctorStoreLabel(mp))
			}

			return nil
		}
	}

	return nil
}

// doctorCheckGit fails if any store uses the git CLI storage backend but the
// git binary is not found. Stores using the pure-Go go-git backend pass (with
// an informational note) since they do not need the git binary.
func (s *miscHandler) doctorCheckGit(ctx context.Context) error {
	for _, mp := range s.doctorMountPoints() {
		sub, err := s.Store.GetSubStore(mp)
		if err != nil || sub == nil {
			continue
		}

		if _, ok := sub.Storage().(*gogit.GoGit); ok {
			out.Printf(ctx, "store %q uses the pure-Go go-git backend (no git binary required)", doctorStoreLabel(mp))

			continue
		}

		if _, ok := sub.Storage().(*gitfs.Git); ok {
			if _, err := exec.LookPath("git"); err != nil {
				return fmt.Errorf("git binary not found in PATH (required by store %q)", doctorStoreLabel(mp))
			}

			return nil
		}
	}

	return nil
}

// doctorCheckGitIdentity fails if any git-backed store is missing user.name or user.email in its git config.
func (s *miscHandler) doctorCheckGitIdentity(ctx context.Context) error {
	for _, mp := range s.doctorMountPoints() {
		sub, err := s.Store.GetSubStore(mp)
		if err != nil || sub == nil {
			continue
		}

		var get func(string) (string, error)
		switch st := sub.Storage().(type) {
		case *gitfs.Git:
			get = func(key string) (string, error) { return st.ConfigGet(ctx, key) }
		case *gogit.GoGit:
			get = func(key string) (string, error) { return st.ConfigGet(ctx, key) }
		default:
			continue
		}

		for _, key := range []string{"user.name", "user.email"} {
			v, err := get(key)
			if err != nil || v == "" {
				return fmt.Errorf("git config %q not set for store %q", key, doctorStoreLabel(mp))
			}
		}
	}

	return nil
}

// doctorCheckStorePermissions fails if any store directory is missing or world-writable,
// and warns if the path is a symlink or has group/world permissions (0o077).
func (s *miscHandler) doctorCheckStorePermissions(ctx context.Context) error {
	for _, mp := range s.doctorMountPoints() {
		sub, err := s.Store.GetSubStore(mp)
		if err != nil || sub == nil {
			continue
		}

		label := out.Untrusted(doctorStoreLabel(mp)).String()
		path := sub.Path()
		if !fsutil.IsDir(path) {
			return fmt.Errorf("store %q: path %q does not exist or is not a directory", label, path)
		}

		info, statErr := os.Lstat(path)
		if statErr != nil {
			return fmt.Errorf("store %q: cannot stat path %q: %w", label, path, statErr)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			out.Warningf(ctx, "store %q: path %q is a symlink", label, out.Untrusted(path))
			info, statErr = os.Stat(path)
			if statErr != nil {
				return fmt.Errorf("store %q: cannot stat symlink target %q: %w", label, path, statErr)
			}
		}

		if info.Mode().Perm()&0o002 != 0 {
			return fmt.Errorf("store %q: path %q is world-writable (mode %04o)", label, path, info.Mode().Perm())
		}

		if info.Mode().Perm()&0o077 != 0 {
			out.Warningf(ctx, "store %q: path %q has overly permissive mode %04o (recommended: 0700)", label, out.Untrusted(path), info.Mode().Perm())
		}
	}

	return nil
}

// doctorCheckRecipients fails if any store has invalid or expired recipient keys.
func (s *miscHandler) doctorCheckRecipients(ctx context.Context) error {
	for _, mp := range s.doctorMountPoints() {
		if err := s.Store.CheckRecipients(ctx, mp); err != nil {
			return fmt.Errorf("store %q: %w", doctorStoreLabel(mp), err)
		}
	}

	return nil
}

// doctorCheckGitRemote warns if any git-backed store has no remote configured.
// It does not return an error because a local-only store without sync is valid.
func (s *miscHandler) doctorCheckGitRemote(ctx context.Context) {
	for _, mp := range s.doctorMountPoints() {
		sub, err := s.Store.GetSubStore(mp)
		if err != nil || sub == nil {
			continue
		}

		var get func(string) (string, error)
		switch st := sub.Storage().(type) {
		case *gitfs.Git:
			get = func(key string) (string, error) { return st.ConfigGet(ctx, key) }
		case *gogit.GoGit:
			get = func(key string) (string, error) { return st.ConfigGet(ctx, key) }
		default:
			continue
		}

		v, err := get("remote.origin.url")
		if err != nil || v == "" {
			out.Warningf(ctx, "store %q has no git remote configured (sync will be unavailable)", out.Untrusted(doctorStoreLabel(mp)))
		}
	}
}

// doctorStoreLabel returns a human-readable label for a store mount point.
func doctorStoreLabel(mp string) string {
	if mp == "" {
		return "<root>"
	}

	return mp
}
