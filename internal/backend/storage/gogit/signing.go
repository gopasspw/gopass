package gogit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	gopassconfig "github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
)

// This file isolates commit-signing policy. go-git can sign with an in-process
// OpenPGP key, but it does not use gpg-agent, pinentry or smartcards, and it
// cannot use a passphrase-protected agent key. gopass therefore shells out to
// the git CLI for signed commits (hybrid mode) when the config requests
// signing and a git binary is available, and otherwise fails closed unless the
// user explicitly opted in via user-scoped gogit.allow-unsigned-commits.

// signingOption returns the effective value of a git config option. When a git
// binary is available it queries `git config --get` so system, XDG, global,
// local, env, and includeIf scopes are all honoured identically to git. When
// git is absent it merges local, global (both ~/.gitconfig and XDG), and system
// configs directly and fails closed on read/parse errors.
func (g *GoGit) signingOption(ctx context.Context, section, option string) (string, error) {
	if g.repo == nil {
		return "", nil
	}

	if _, err := exec.LookPath("git"); err == nil && g.fs != nil {
		return g.gitConfigGet(ctx, section+"."+option)
	}

	local, err := g.repo.Config()
	if err != nil {
		return "", fmt.Errorf("failed to read local git config: %w", err)
	}
	if local.Raw != nil {
		if v := local.Raw.Section(section).Option(option); v != "" {
			return v, nil
		}
	}

	for _, path := range gitFallbackConfigPaths() {
		v, found, err := readGitConfigOption(path, section, option)
		if err != nil {
			return "", err
		}
		if found {
			return v, nil
		}
	}

	return "", nil
}

// gitConfigGet queries effective git configuration for key using the git CLI.
// Exit code 1 means the key is unset and returns ("", nil); any other non-zero
// exit fails closed with an error.
func (g *GoGit) gitConfigGet(ctx context.Context, key string) (string, error) {
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(qctx, "git", "config", "--get", key)
	cmd.Dir = g.fs.Path()
	outBytes, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return "", nil
		}

		return "", fmt.Errorf("git config --get %s failed: %w", key, err)
	}

	return strings.TrimSpace(string(outBytes)), nil
}

// gitFallbackConfigPaths returns global and system git config paths in
// highest-to-lowest precedence order for pure-Go fallback when git is absent.
func gitFallbackConfigPaths() []string {
	paths := globalGitConfigPaths()
	if sysPath := systemGitConfigPath(); sysPath != "" {
		paths = append(paths, sysPath)
	}

	return paths
}

func globalGitConfigPaths() []string {
	if globalEnv, ok := os.LookupEnv("GIT_CONFIG_GLOBAL"); ok {
		if globalEnv == "" {
			return nil
		}

		return []string{globalEnv}
	}

	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}

	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" {
		xdg = filepath.Join(home, ".config")
	}

	// In git, ~/.gitconfig overrides $XDG_CONFIG_HOME/git/config.
	return []string{
		filepath.Join(home, ".gitconfig"),
		filepath.Join(xdg, "git", "config"),
	}
}

func systemGitConfigPath() string {
	if isGitBool(os.Getenv("GIT_CONFIG_NOSYSTEM")) {
		return ""
	}
	if sysEnv, ok := os.LookupEnv("GIT_CONFIG_SYSTEM"); ok {
		return sysEnv
	}

	return "/etc/gitconfig"
}

// readGitConfigOption parses a single git config file and extracts section.option.
// Missing files are ignored; unreadable or malformed files return an error.
func readGitConfigOption(path, section, option string) (string, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}

		return "", false, fmt.Errorf("failed to read git config %q: %w", path, err)
	}

	cfg := config.NewConfig()
	if err := cfg.Unmarshal(data); err != nil {
		return "", false, fmt.Errorf("failed to parse git config %q: %w", path, err)
	}
	if cfg.Raw != nil {
		if v := cfg.Raw.Section(section).Option(option); v != "" {
			return v, true, nil
		}
	}

	return "", false, nil
}

// shouldSign reports whether the config asks for signed commits. It consults
// all git config scopes and returns an error if configuration cannot be parsed.
func (g *GoGit) shouldSign(ctx context.Context) (bool, error) {
	v, err := g.signingOption(ctx, "commit", "gpgsign")
	if err != nil {
		return false, err
	}

	return isGitBool(v), nil
}

// allowUnsignedCommits reports whether the user opted into silently creating an
// unsigned commit when a configured signature cannot be produced. Read strictly
// from user-scoped configuration so a per-store config cannot weaken signing.
func (g *GoGit) allowUnsignedCommits(ctx context.Context) bool {
	return gopassconfig.UserBool(ctx, "gogit.allow-unsigned-commits")
}

// isGitBool reports whether a git config value is truthy. git accepts true,
// yes, on and 1, case-insensitively.
func isGitBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "yes", "on", "1":
		return true
	default:
		return false
	}
}

// gpgFormat returns the configured gpg.format ("openpgp", "ssh", "x509", etc.).
func (g *GoGit) gpgFormat(ctx context.Context) (string, error) {
	return g.signingOption(ctx, "gpg", "format")
}

// commitSignedCLI stages the already-added changes and creates a signed commit
// by shelling out to the git CLI. It returns an error when git is unavailable or
// the commit fails, in which case the caller fails closed unless
// gogit.allow-unsigned-commits is explicitly enabled in user config.
func (g *GoGit) commitSignedCLI(ctx context.Context, msg string) error {
	return g.gitCommitCLI(ctx, msg)
}

// commitMergeSignedCLI creates a signed two-parent merge commit by shelling out
// to the git CLI. The remote parent is written to .git/MERGE_HEAD so the CLI
// records the same merge shape as the pure-Go path. (Passing `-p <hash>` to
// `git commit` would be parsed as `--patch`, not as a parent.)
func (g *GoGit) commitMergeSignedCLI(ctx context.Context, msg string, remoteHash plumbing.Hash) error {
	mergeHead := filepath.Join(g.fs.Path(), ".git", "MERGE_HEAD")
	if err := os.WriteFile(mergeHead, []byte(remoteHash.String()+"\n"), 0o600); err != nil {
		return err
	}
	defer func() {
		_ = os.Remove(mergeHead)
	}()

	return g.gitCommitCLI(ctx, msg)
}

// gitCommitCLI runs `git -c core.hooksPath=<DevNull> commit -S --no-verify` in
// the store directory so no git hooks (including post-commit and
// prepare-commit-msg) can execute.
func (g *GoGit) gitCommitCLI(ctx context.Context, msg string) error {
	if _, err := exec.LookPath("git"); err != nil {
		debug.Log("git binary not available for signed commit")

		return err
	}

	format, err := g.gpgFormat(ctx)
	if err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "openpgp":
		// Supported by gogit hybrid OpenPGP signing.
	default:
		out.Warningf(ctx, "Commit signing format gpg.format=%q is not supported by the gogit backend; use the gitfs backend for signed commits.", format)

		return errUnsupportedSigning
	}

	args := []string{"-c", "core.hooksPath=" + os.DevNull, "commit", "-S", "--no-verify", "-m", msg}

	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = g.fs.Path()
	// Honour the context's commit timestamp the same way the unsigned path
	// does, so a signed commit does not silently use the wall clock.
	if ctxutil.HasCommitTimestamp(ctx) {
		ts := strconv.FormatInt(ctxutil.GetCommitTimestamp(ctx).UTC().Unix(), 10)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_DATE="+ts,
			"GIT_COMMITTER_DATE="+ts,
		)
	}
	if cmdOut, err := cmd.CombinedOutput(); err != nil {
		debug.Log("git commit -S failed: %s: %s", err, string(cmdOut))

		return err
	}

	return nil
}

type signingError string

func (e signingError) Error() string { return string(e) }

const errUnsupportedSigning = signingError("commit signing format unsupported")
