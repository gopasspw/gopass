package action

import (
	"bytes"
	"os"
	"testing"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/require"
)

func TestConvert(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)
	ctx = ctxutil.WithAgePassphrase(ctx, "foo")

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	color.NoColor = true
	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		stdout = os.Stdout
		out.Stdout = os.Stdout
	}()

	// first add another entry in a subdir
	sec := secrets.NewAKV()
	sec.SetPassword("123")
	require.NoError(t, sec.Set("bar", "zab"))
	require.NoError(t, act.Store.Set(ctx, "bar/baz", sec))
	buf.Reset()

	require.NoError(t, act.Convert(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
		"move":    "true",
		"storage": "fs",
		"crypto":  "age",
	})))
	// TODO: validate converted store. t.Logf("Buffer: %s", buf.String()).
}

func TestConvertNonInteractiveAbortsAndRefusesPlain(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, false)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)
	ctx = ctxutil.WithAgePassphrase(ctx, "foo")

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	var outBuf, errBuf bytes.Buffer
	tctx := out.WithWriter(ctx, &outBuf, &errBuf)

	// Non-interactive convert without --yes must abort instead of converting.
	err = act.Convert(tctx, gptest.CliCtxWithFlags(tctx, t, map[string]string{
		"move":    "true",
		"storage": "fs",
		"crypto":  "age",
	}))
	require.Error(t, err)
	require.Contains(t, outBuf.String(), "Aborted")
	require.Equal(t, "plain", act.Store.Crypto(ctx, "").Name())

	// First convert to age with --yes, reload the store, and test refusing downgrade to plain.
	yesCtx := ctxutil.WithAlwaysYes(tctx, true)
	require.NoError(t, act.Convert(yesCtx, gptest.CliCtxWithFlags(yesCtx, t, map[string]string{
		"move":    "true",
		"storage": "fs",
		"crypto":  "age",
	})))

	// Reload store from disk to pick up the converted age backend.
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "")
	ageCtx := backend.WithCryptoBackend(yesCtx, backend.Age)
	ageCtx = backend.WithStorageBackend(ageCtx, backend.FS)
	actAge, err := newMock(ageCtx, u.StoreDir(""))
	require.NoError(t, err)
	require.Equal(t, "age", actAge.Store.Crypto(ageCtx, "").Name())

	// Converting to plain without GOPASS_DISABLE_ENCRYPTION=true must fail.
	err = actAge.Convert(ageCtx, gptest.CliCtxWithFlags(ageCtx, t, map[string]string{
		"move":    "true",
		"storage": "fs",
		"crypto":  "plain",
	}))
	require.Error(t, err)
	require.Contains(t, err.Error(), "GOPASS_DISABLE_ENCRYPTION=true")
	require.Equal(t, "age", actAge.Store.Crypto(ageCtx, "").Name())
}
