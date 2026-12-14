package action

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/set"
	"github.com/urfave/cli/v3"
)

// Config handles changes to the gopass configuration.
// It can be used to print the whole config, a single key, or to set a new
// value for a given key.
func (s *miscHandler) Config(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	store := cmd.String("store")
	if cmd.Args().Len() < 1 {
		s.printConfigValues(ctx, store)

		return nil
	}

	if cmd.Args().Len() == 1 {
		s.printConfigValues(ctx, store, cmd.Args().Get(0))

		return nil
	}

	if cmd.Args().Len() > 2 {
		return exit.Error(exit.Usage, nil, "Usage: %s config key value", s.Name)
	}

	// sub-stores need to have been initialized so we can update their local configs.
	// special case: we can always update the global config. NB: IsInitialized initializes the store if nil.
	if inited, err := s.Store.IsInitialized(ctx); store != "" && (err != nil || !inited) {
		return exit.Error(exit.Unknown, err, "Store %s seems uninitialized or cannot be initialized", store)
	}

	if err := s.setConfigValue(ctx, store, cmd.Args().Get(0), cmd.Args().Get(1)); err != nil {
		return exit.Error(exit.Unknown, err, "Error setting config value: %s", err)
	}

	return nil
}

func (s *miscHandler) printConfigValues(ctx context.Context, store string, needles ...string) {
	if len(needles) == 1 {
		// For a single key, print only the value for scripts.
		key := needles[0]
		if isUserConfigKey(key) {
			if v, found := s.cfg.LookupUser(key); found {
				out.Printf(ctx, "%s", displayName(ctx, v))
			}
		} else if slices.Contains(s.cfg.Keys(store), key) {
			out.Printf(ctx, "%s", displayName(ctx, s.cfg.GetM(store, key)))
		}

		return
	}

	keys := set.New(s.cfg.Keys(store)...)
	if store != "" {
		for _, k := range s.cfg.Keys("") {
			if isUserConfigKey(k) {
				keys.Add(k)
			}
		}
	}
	for _, k := range keys.Elements() {
		if isUserConfigKey(k) {
			if v, found := s.cfg.LookupUser(k); found {
				out.Printf(ctx, "%s = %s", displayName(ctx, k), displayName(ctx, v))
			}

			continue
		}

		out.Printf(ctx, "%s = %s", displayName(ctx, k), displayName(ctx, s.cfg.GetM(store, k)))
	}
}

func (s *miscHandler) setConfigValue(ctx context.Context, store, key, value string) error {
	if store != "" && isUserConfigKey(key) {
		return fmt.Errorf("%q must be set in the per-user config (without --store)", key)
	}

	debug.Log("setting %s to %s for %q", key, value, store)

	level, err := s.cfg.SetWithLevel(store, key, value)
	if err != nil {
		return fmt.Errorf("failed to set config value %q: %w", key, err)
	}

	// in case of a non-local config change we don't need to track changes in the store
	if level != config.Local && level != config.Worktree {
		debug.Log("did not set local config (was config level %d) in store %q, skipping commit phase", level, store)
		s.printConfigValues(ctx, store, key)

		return nil
	}

	st := s.Store.Storage(ctx, store)
	if st == nil {
		return fmt.Errorf("storage not available")
	}

	configFile := "config"
	if level == config.Worktree {
		configFile = "config.worktree"
	}

	// notice that the cfg.Set above should have created the local config file.
	if !st.Exists(ctx, configFile) {
		return fmt.Errorf("local config file %s didn't exist in store, this is unexpected", configFile)
	}

	if err := st.TryAdd(ctx, configFile); err != nil {
		return fmt.Errorf("failed to Add local config %q: %w", configFile, err)
	}
	debug.Log("Added local config for commit")

	if err := st.TryCommit(ctx, "Update config"); err != nil {
		return fmt.Errorf("failed to commit local config: %w", err)
	}
	debug.Log("Committed local config")

	s.printConfigValues(ctx, store, key)

	return nil
}

// userConfigKeys are only read from the user-level config, see config.GetUser.
var userConfigKeys = []string{
	"age.agent-enabled",
	"age.agent-timeout",
	"age.identities",
	"age.keyring-identities",
	"age.keyring-recipients",
	"age.plugins",
	"age.ssh-key-path",
	"age.usekeychain",
	"audit.hibp-dump-file",
	"audit.hibp-use-api",
	"core.autoimport",
	"core.cliptimeout",
	"core.follow-references",
	"cryptfs.substorage",
	"edit.editor",
	"generate.autoclip",
	"generate.generator",
	"gogit.allow-unsigned-commits",
	"gpg.always-trust",
	"otp.autoclip",
	"otp.onlyclip",
	"show.autoclip",
	"templates.read-all-secrets",
	"updater.check",
}

func isUserConfigKey(key string) bool {
	k := strings.ToLower(key)
	for _, prefix := range []string{"passkey.", "domain-alias.", "mounts.", "store."} {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	// the acknowledged recipients of a store: recipients[.<alias>].hash
	if strings.HasPrefix(k, "recipients.") && (strings.HasSuffix(k, ".hash") || strings.HasSuffix(k, ".idfile")) {
		return true
	}

	return slices.Contains(userConfigKeys, k)
}

func (s *miscHandler) configKeys() []string {
	return s.cfg.Keys("")
}

// ConfigComplete will print the list of valid config keys for bash completion.
func (s *miscHandler) ConfigComplete(ctx context.Context, cmd *cli.Command) {
	for _, k := range s.configKeys() {
		writeCompletionCandidate(k)
	}
}
