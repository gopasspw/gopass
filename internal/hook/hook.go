// Package hook provides a flexible hook system for gopass.
package hook

import (
	"context"
	"io"
	"os"

	"github.com/gopasspw/gopass/internal/store/leaf"
)

// Stderr is exported for tests.
var Stderr io.Writer = os.Stderr

type subStoreGetter interface {
	GetSubStore(string) (*leaf.Store, error)
	MountPoint(string) string
}

// InvokeRoot resolves the sub-store for secName and delegates to Invoke.
// Hooks are currently disabled; see Invoke.
func InvokeRoot(ctx context.Context, hookName, secName string, s subStoreGetter, hookArgs ...string) error {
	sub, err := s.GetSubStore(s.MountPoint(secName))
	if err != nil {
		return err
	}

	return Invoke(ctx, hookName, sub.Storage().Path(), hookArgs...)
}

// Invoke is intentionally a no-op because hook execution is disabled pending
// redesign (GH-2546 / CVE-2023-24055 / ADR A-07).
//
// Any future re-enablement must satisfy all ADR A-07 prerequisites:
//   - Read hook definitions exclusively from user-local config (config.UserStrings),
//     never from repository-tracked store configs.
//   - Avoid shell-splitting strings; resolve executables explicitly via exec.LookPath.
//   - Guard against re-entrant execution (GOPASS_HOOK=1) and enforce timeouts.
//   - Audit and fix caller working-directory arguments across all call sites.
func Invoke(_ context.Context, _, _ string, _ ...string) error {
	return nil
}
