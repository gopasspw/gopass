package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store/root"
)

// Policy represents the monotonically resolved effective security policy for a
// store mount. Per-store repository configs (<store>/config) may only tighten
// allowlisted protective fields and can never weaken user-level protections.
type Policy struct {
	Mount           string   `json:"mount"`
	ReadOnly        bool     `json:"read_only"`
	SafeContent     bool     `json:"safe_content"`
	RecipientsCheck bool     `json:"recipients_check"`
	GenerateStrict  bool     `json:"generate_strict"`
	GenerateSymbols bool     `json:"generate_symbols"`
	GenerateLength  int      `json:"generate_length"`
	XKCDLength      int      `json:"xkcd_length"`
	HiddenKeys      []string `json:"hidden_keys,omitempty"`
	ClipTimeout     int      `json:"clip_timeout"`
	AutoPush        bool     `json:"auto_push"`
	AutoSync        bool     `json:"auto_sync"`
	ExportKeys      bool     `json:"export_keys"`
}

// EffectivePolicy returns the monotonically resolved effective security policy
// for mount ("" or "<root>" for the root store, or a configured mount alias).
func (g *Gopass) EffectivePolicy(ctx context.Context, mount string) (Policy, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return Policy{}, ErrNotInitialized
	}

	mp := mount
	if mp == "<root>" {
		mp = ""
	}
	if mp != "" {
		if err := root.ValidateMountAlias(mp); err != nil {
			return Policy{}, fmt.Errorf("invalid mount alias %q: %w", mount, err)
		}
		loaded := g.rs.Mounts()
		unavailable := g.rs.UnavailableMounts()
		if _, ok := loaded[mp]; !ok {
			if _, uok := unavailable[mp]; !uok {
				return Policy{}, fmt.Errorf("mount %q not found", mp)
			}
		}
	}

	ctx = g.decorateContext(ctx)
	mctx := config.WithMount(ctx, mp)
	cfg, _ := config.FromContext(mctx)

	genLen := config.DefaultPasswordLength
	if l := config.UserOrStoreInt(mctx, "generate.length", config.DefaultPasswordLength); l > 0 {
		genLen = l
	}

	xkcdLen := config.DefaultXKCDLength
	if l := config.UserOrStoreInt(mctx, "pwgen.xkcd-len", config.DefaultXKCDLength); l > 0 {
		xkcdLen = l
	}

	hiddenKeys := resolveHiddenKeys(cfg, mp)

	return Policy{
		Mount:           mp,
		ReadOnly:        config.UserOrStoreBool(mctx, "core.readonly"),
		SafeContent:     config.UserOrStoreBool(mctx, "show.safecontent"),
		RecipientsCheck: config.UserOrStoreBool(mctx, "recipients.check"),
		GenerateStrict:  config.UserOrStoreBool(mctx, "generate.strict"),
		GenerateSymbols: config.UserOrStoreBool(mctx, "generate.symbols"),
		GenerateLength:  genLen,
		XKCDLength:      xkcdLen,
		HiddenKeys:      hiddenKeys,
		ClipTimeout:     userIntForMount(cfg, mp, "core.cliptimeout"),
		AutoPush:        userBoolForMount(cfg, mp, "core.autopush"),
		AutoSync:        userBoolForMount(cfg, mp, "core.autosync"),
		ExportKeys:      userBoolForMount(cfg, mp, "core.exportkeys"),
	}, nil
}

func resolveHiddenKeys(cfg *config.Config, mount string) []string {
	raw := cfg.GetAllUserAndStore(mount, "show.hidden-keys")
	if len(raw) == 0 {
		return nil
	}

	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	if len(out) == 0 {
		return nil
	}
	slices.SortFunc(out, func(a, b string) int {
		if cmp := strings.Compare(strings.ToLower(a), strings.ToLower(b)); cmp != 0 {
			return cmp
		}

		return strings.Compare(a, b)
	})

	return out
}

func userBoolForMount(cfg *config.Config, mount, key string) bool {
	v, _ := cfg.LookupUserM(mount, key)

	return config.AsBool(v)
}

func userIntForMount(cfg *config.Config, mount, key string) int {
	v, _ := cfg.LookupUserM(mount, key)

	return config.AsInt(v)
}
