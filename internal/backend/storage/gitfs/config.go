package gitfs

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
)

// fixConfig sets up the git config for the password store in a way to simplifies some of the quirks
// that git has. We'd prefer if that wasn't necessary but git has way too many modes of operation
// and we need it to behave a predicatable as possible.
func (g *Git) fixConfig(ctx context.Context) error {
	// set push default, to avoid issues with
	// "fatal: The current branch master has multiple upstream branches, refusing to push"
	// https://stackoverflow.com/questions/948354/default-behavior-of-git-push-without-a-branch-specified.
	if err := g.ConfigSet(ctx, "push.default", "matching"); err != nil {
		return fmt.Errorf("failed to set git config for push.default: %w", err)
	}

	if err := g.ConfigSet(ctx, "pull.rebase", "false"); err != nil {
		return fmt.Errorf("failed to set git config for pull.rebase: %w", err)
	}

	// setup for proper diffs.
	if err := g.ConfigSet(ctx, "diff.gpg.binary", "true"); err != nil {
		out.Errorf(ctx, "Error while initializing git: %s", err)
	}
	if err := g.ConfigSet(ctx, "diff.gpg.textconv", "gpg --no-tty --decrypt"); err != nil {
		out.Errorf(ctx, "Error while initializing git: %s", err)
	}

	g.fixSSHCommand(ctx, true)

	return nil
}

// fixSSHCommand keeps the core.sshCommand for persistent SSH connections
// usable. It replaces the default of an earlier version, which kept the control
// socket in a directory shared with other users, and recreates a missing socket
// directory. A command set by the user is left alone. An unset command is only
// set if setDefault is true.
func (g *Git) fixSSHCommand(ctx context.Context, setDefault bool) {
	ov, err := g.ConfigGet(ctx, "core.sshCommand")
	if err != nil {
		return
	}

	legacy := isLegacySSHCommand(ov)
	if ov != "" && !legacy {
		restoreControlDir(ov)

		return
	}
	if !legacy && !setDefault {
		return
	}

	sc := gitSSHCommand()
	switch {
	case sc != "":
		err = g.ConfigSet(ctx, "core.sshCommand", sc)
	case legacy:
		err = g.cfg.UnsetLocal("core.sshCommand")
		g.cfg.Reload()
	}
	if err != nil {
		out.Errorf(ctx, "Error while configuring persistent SSH connections: %s", err)
	}
}

// InitConfig initialized and preparse the git config.
func (g *Git) InitConfig(ctx context.Context, userName, userEmail string) error {
	// set commit identity.
	if userName != "" {
		if err := g.ConfigSet(ctx, "user.name", userName); err != nil {
			return fmt.Errorf("failed to set git config user.name: %w", err)
		}
	} else {
		out.Printf(ctx, "Git Username not set")
	}
	if userEmail != "" && strings.Contains(userEmail, "@") {
		if err := g.ConfigSet(ctx, "user.email", userEmail); err != nil {
			return fmt.Errorf("failed to set git config user.email: %w", err)
		}
	} else {
		out.Printf(ctx, "Git Email not set")
	}

	// ensure sane git config.
	if err := g.fixConfig(ctx); err != nil {
		return fmt.Errorf("failed to fix git config: %w", err)
	}

	gitattributes, commitMsg := gitattributesForBackend(ctx)
	// Set replaces a .gitattributes link from a cloned tree, it never follows it.
	if err := g.fs.Set(ctx, ".gitattributes", []byte(gitattributes)); err != nil && !errors.Is(err, store.ErrMeaninglessWrite) {
		return fmt.Errorf("failed to initialize git: %w", err)
	}
	if err := g.Add(ctx, g.fs.Path()+"/.gitattributes"); err != nil {
		out.Warningf(ctx, "Failed to add .gitattributes to git")
	}
	if err := g.Commit(ctx, commitMsg); err != nil {
		out.Warningf(ctx, "Failed to commit .gitattributes to git")
	}

	return nil
}

// ConfigSet sets a local config value.
func (g *Git) ConfigSet(ctx context.Context, key, value string) error {
	// return g.Cmd(ctx, "gitConfigSet", "config", "--local", key, value)
	if err := g.cfg.SetLocal(key, value); err != nil {
		return err
	}

	g.cfg.Reload()

	return nil
}

// ConfigGet returns a given config value.
func (g *Git) ConfigGet(ctx context.Context, key string) (string, error) {
	if !g.IsInitialized() {
		return "", store.ErrGitNotInit
	}

	value := g.cfg.Get(key)
	if value == "" {
		g.cfg.Reload()

		value = g.cfg.Get(key)
	}

	return value, nil
}

// ConfigList returns all git config settings.
func (g *Git) ConfigList(ctx context.Context) (map[string]string, error) {
	if !g.IsInitialized() {
		return nil, store.ErrGitNotInit
	}

	kv := make(map[string]string, 23)
	for _, k := range g.cfg.List("") {
		kv[k] = g.cfg.Get(k)
	}

	return kv, nil
}

// gitattributesForBackend returns the .gitattributes content and commit message
// appropriate for the active crypto backend.
func gitattributesForBackend(ctx context.Context) (string, string) {
	if backend.GetCryptoBackend(ctx) == backend.Age {
		return "*.age binary\n", "Configure git repository for age file handling."
	}

	return "*.gpg diff=gpg\n", "Configure git repository for gpg file diff."
}
