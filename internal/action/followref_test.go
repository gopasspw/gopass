package action

import (
	"context"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateKeepsReference(t *testing.T) {
	const ref = "gopass://target"

	for _, tc := range []struct {
		name   string
		update func(t *testing.T, act *Action, ctx context.Context)
	}{
		{name: "insert key", update: func(t *testing.T, act *Action, ctx context.Context) {
			t.Helper()
			require.NoError(t, act.insertYAML(ctx, "link", "user", []byte("alice"), nil))
		}},
		{name: "insert key-value pair", update: func(t *testing.T, act *Action, ctx context.Context) {
			t.Helper()
			require.NoError(t, act.secrets.insertSingle(ctx, "link", "", map[string]string{"user": "alice"}))
		}},
		{name: "insert append", update: func(t *testing.T, act *Action, ctx context.Context) {
			t.Helper()
			require.NoError(t, act.insertStdin(ctx, "link", []byte("more"), true))
		}},
		{name: "generate key", update: func(t *testing.T, act *Action, ctx context.Context) {
			t.Helper()
			_, err := act.generate.generateSetPassword(ctx, "link", "pin", "1234", nil, false)
			require.NoError(t, err)
		}},
		{name: "delete key", update: func(t *testing.T, act *Action, ctx context.Context) {
			t.Helper()
			require.NoError(t, act.secrets.deleteKeyFromYAML(ctx, "link", "hotp"))
		}},
		{name: "edit from the selection", update: func(t *testing.T, act *Action, ctx context.Context) {
			t.Helper()
			_, content, _, err := act.secrets.editGetContent(ctx, "link", false)
			require.NoError(t, err)
			require.NoError(t, act.secrets.editUpdate(ctx, "link", content, append(content, "more\n"...), false, "test"))
		}},
		{name: "hotp counter", update: func(t *testing.T, act *Action, ctx context.Context) {
			t.Helper()
			require.NoError(t, act.otp(ctx, "link", "", false, true, false, false, false))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := gptest.NewUnitTester(t)

			ctx := config.NewContextInMemory()
			ctx = ctxutil.WithAlwaysYes(ctx, true)
			ctx = ctxutil.WithTerminal(ctx, false)
			ctx = ctxutil.WithInteractive(ctx, false)
			ctx = ctxutil.WithHidden(ctx, true)

			act, err := newMock(ctx, u.StoreDir(""))
			require.NoError(t, err)
			ctx = act.cfg.WithConfig(ctx)

			target := secrets.NewAKV()
			target.SetPassword("target-password")
			require.NoError(t, act.Store.Set(ctx, "target", target))

			link := secrets.NewAKV()
			link.SetPassword(ref)
			require.NoError(t, link.Set("hotp", "JBSWY3DPEHPK3PXP"))
			require.NoError(t, act.Store.Set(ctx, "link", link))

			follow := ctxutil.WithFollowRef(ctx, true)
			tc.update(t, act, follow)

			got, err := act.Store.Get(ctx, "link")
			require.NoError(t, err)
			assert.Equal(t, ref, got.Password())

			got, err = act.Store.Get(follow, "link")
			require.NoError(t, err)
			assert.Equal(t, "target-password", got.Password(), "the reference is still followed on read")
		})
	}
}
