package action

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShowRenewExpired(t *testing.T) {
	u := gptest.NewUnitTester(t)
	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, false)
	ctx = ctxutil.WithTerminal(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, true)
	ctx = ctxutil.WithStdin(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)
	buf := &bytes.Buffer{}
	oldOut, oldStdout, oldInput, oldStderr := out.Stdout, stdout, termio.Stdin, termio.Stderr
	out.Stdout, stdout, termio.Stderr = buf, buf, buf
	t.Cleanup(func() {
		out.Stdout, stdout, termio.Stdin, termio.Stderr = oldOut, oldStdout, oldInput, oldStderr
	})
	for _, tc := range []struct {
		name        string
		expiry      string
		newExpiry   string
		enabled     bool
		interactive bool
		cancel      bool
		wantError   string
		wantCalls   int
	}{
		{name: "renew expired", expiry: "2000-01-01", newExpiry: "2099-01-01", enabled: true, interactive: true, wantCalls: 2},
		{name: "default read unchanged", expiry: "2000-01-01", interactive: true},
		{name: "future entry unchanged", expiry: "2099-01-01", enabled: true, interactive: true},
		{name: "invalid metadata", expiry: "not-a-date", enabled: true, interactive: true, wantError: "invalid expire metadata"},
		{name: "no terminal", expiry: "2000-01-01", enabled: true, wantError: "interactive terminal"},
		{name: "cancelled prompt", expiry: "2000-01-01", enabled: true, interactive: true, cancel: true, wantError: "cancelled", wantCalls: 1},
		{name: "invalid new expiry", expiry: "2000-01-01", newExpiry: "not-a-date", enabled: true, interactive: true, wantError: "invalid expire metadata", wantCalls: 2},
		{name: "expired replacement", expiry: "2000-01-01", newExpiry: "2000-01-01", enabled: true, interactive: true, wantError: "must be in the future", wantCalls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sec := secrets.NewAKV()
			sec.SetPassword("OldSyntheticToken!12345")
			require.NoError(t, sec.Set("expire", tc.expiry))
			require.NoError(t, sec.Set("issuer", "example"))
			require.NoError(t, act.Store.Set(ctx, "github.com/work", sec))
			t.Cleanup(func() {
				require.NoError(t, act.Store.Delete(ctx, "github.com/work"))
			})
			calls := 0
			renewCtx := ctxutil.WithInteractive(ctx, tc.interactive)
			renewCtx = termio.WithPassPromptFunc(renewCtx, func(_ context.Context, prompt string) (string, error) {
				calls++
				assert.Contains(t, prompt, "replacement token for github.com/work")
				if tc.cancel {
					return "", fmt.Errorf("cancelled")
				}

				return "NewSyntheticToken!67890", nil
			})
			termio.Stdin = strings.NewReader(tc.newExpiry + "\n")
			buf.Reset()
			flags := map[string]string{"password": "true", "renew-expired": fmt.Sprint(tc.enabled)}
			err := act.Show(renewCtx, gptest.CliCtxWithFlags(renewCtx, t, flags, "github.com/work"))
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				assert.NotContains(t, buf.String(), sec.Password())
				assert.NotContains(t, buf.String(), "NewSyntheticToken!67890")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantCalls, calls)
			updated, err := act.Store.Get(ctx, "github.com/work")
			require.NoError(t, err)
			issuer, _ := updated.Get("issuer")
			assert.Equal(t, "example", issuer)
			expiry, _ := updated.Get("expire")
			if tc.wantError == "" && tc.wantCalls == 2 {
				assert.Equal(t, "NewSyntheticToken!67890", updated.Password())
				assert.Equal(t, "2099-01-01T00:00:00Z", expiry)
			} else {
				assert.Equal(t, sec.Password(), updated.Password())
				assert.Equal(t, tc.expiry, expiry)
			}
		})
	}
}
