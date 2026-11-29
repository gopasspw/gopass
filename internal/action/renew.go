package action

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/audit"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/secrets/secparse"
	"github.com/gopasspw/gopass/pkg/termio"
)

//nolint:ireturn
func (s *secretHandler) renewExpired(ctx context.Context, name string, sec gopass.Secret) (gopass.Secret, error) {
	if _, ref := sec.Ref(); ref {
		return nil, fmt.Errorf("renew the referenced entry directly")
	}
	value, found := sec.Get("expire")
	if !found {
		return sec, nil
	}
	expires, err := audit.ParseExpiry(value)
	if err != nil {
		return nil, err
	}
	if expires.After(time.Now()) {
		return sec, nil
	}
	if !ctxutil.IsInteractive(ctx) || !ctxutil.IsTerminal(ctx) || ctxutil.IsStdin(ctx) || ctxutil.IsAlwaysYes(ctx) {
		return nil, fmt.Errorf("expired entry requires an interactive terminal for --renew-expired")
	}
	if _, linked, err := s.Store.LinkTarget(ctx, name); err != nil {
		return nil, err
	} else if linked {
		return nil, fmt.Errorf("renew the linked entry directly")
	}
	out.Warningf(ctx, "%s expired on %s; obtain a replacement from the provider's token settings page", name, expires.UTC().Format(time.RFC3339))
	token, err := termio.AskForPassword(ctx, "replacement token for "+name, true)
	if err != nil {
		return nil, exit.Error(exit.Aborted, err, "token renewal cancelled: %s", err)
	}
	if strings.TrimSpace(token) == "" || strings.ContainsAny(token, "\r\n") {
		return nil, fmt.Errorf("replacement token must be a nonempty single line")
	}
	value, err = termio.AskForString(ctx, "New provider expiry (YYYY-MM-DD or RFC3339)", "")
	if err != nil {
		return nil, exit.Error(exit.Aborted, err, "expiry input cancelled: %s", err)
	}
	expires, err = audit.ParseExpiry(value)
	if err != nil {
		return nil, err
	}
	if !expires.After(time.Now()) {
		return nil, fmt.Errorf("replacement expiry must be in the future")
	}
	updated, err := secparse.Parse(sec.Bytes())
	if err != nil {
		return nil, fmt.Errorf("parse entry for renewal: %w", err)
	}
	updated.SetPassword(token)
	if err := updated.Set("expire", expires.UTC().Format(time.RFC3339)); err != nil {
		return nil, fmt.Errorf("update expiry metadata: %w", err)
	}
	if err := s.Store.Set(ctxutil.WithCommitMessage(ctx, "Renew expired token"), name, updated); err != nil {
		return nil, exit.Error(exit.Encrypt, err, "failed to save renewed entry: %s", err)
	}

	return updated, nil
}
