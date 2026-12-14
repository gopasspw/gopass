package action

import (
	"bytes"
	"os"
	"testing"

	_ "github.com/gopasspw/gopass/internal/backend/crypto"
	_ "github.com/gopasspw/gopass/internal/backend/storage"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func TestVersion(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		stdout = os.Stdout
	}()

	cli.VersionPrinter = func(*cli.Command) {
		out.Printf(ctx, "gopass version 0.0.0-test")
	}

	t.Run("print fixed version", func(t *testing.T) {
		require.NoError(t, act.Version(ctx, gptest.CliCtx(ctx, t)))
	})
}

func TestUpdateCheckEnabled(t *testing.T) {
	for _, tc := range []struct {
		name  string
		user  string
		store string
		want  bool
	}{
		{name: "unset", want: true},
		{name: "off in the user config", user: "false"},
		{name: "on in the user config", user: "true", want: true},
		{name: "off in the store config", store: "false", want: true},
		{name: "off in the user config, on in the store config", user: "false", store: "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := gptest.NewUnitTester(t)
			require.NoError(t, config.New().SetPath(u.StoreDir("")))

			cfg := config.New()
			if tc.user != "" {
				require.NoError(t, cfg.Set("", "updater.check", tc.user))
			}
			if tc.store != "" {
				require.NoError(t, cfg.Set("<root>", "updater.check", tc.store))
			}

			if got := updateCheckEnabled(cfg); got != tc.want {
				t.Errorf("updateCheckEnabled() = %t, want %t", got, tc.want)
			}
		})
	}
}
