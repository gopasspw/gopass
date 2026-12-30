package config

import (
	"fmt"

	"github.com/gopasspw/gopass/internal/config/legacy"
	"github.com/gopasspw/gopass/pkg/debug"
)

func migrateConfigs() error {
	cfg := legacy.LoadWithOptions(true, false)
	if cfg == nil {
		debug.V(2).Log("no legacy config found. not migrating.")

		return nil
	}

	c := newGitconfig().LoadAll(cfg.Path)

	for k, v := range cfg.ConfigMap() {
		var fk string
		switch k {
		case "keychain":
			fk = "age.usekeychain"
		case "path":
			fk = "mounts.path"
		case "safecontent":
			fk = "show.safecontent"
		case "autoclip":
			fk = "generate.autoclip"
		case "showautoclip":
			fk = "show.autoclip"
		default:
			fk = "core." + k
		}

		if err := setGlobal(c, fk, v); err != nil {
			return fmt.Errorf("failed to write new config: %w", err)
		}
	}
	for alias, path := range cfg.Mounts {
		if err := setGlobal(c, mpk(alias), path); err != nil {
			return fmt.Errorf("failed to write new config: %w", err)
		}
	}
	if cfg.CheckRecpHash {
		if err := c.SetGlobal("recipients.check", "true"); err != nil {
			return fmt.Errorf("failed to write new config: %w", err)
		}
	}
	for alias, hash := range cfg.RecipientHash {
		if hash == "" {
			continue
		}
		key := "recipients.hash"
		if alias != "" {
			key = fmt.Sprintf("recipients.%s.hash", alias)
		}
		if err := c.SetGlobal(key, hash); err != nil {
			return fmt.Errorf("failed to write new config: %w", err)
		}
	}

	debug.Log("migrated legacy config from %s", cfg.ConfigPath)

	return nil
}
