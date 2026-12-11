package action

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/backend/crypto/plain"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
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

func TestConvertKeepsStoreByDefault(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)
	ctx = ctxutil.WithAgePassphrase(ctx, "foo")

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		stdout = os.Stdout
		out.Stdout = os.Stdout
	}()

	cmds := act.GetCommands()
	i := slices.IndexFunc(cmds, func(c *cli.Command) bool { return c.Name == "convert" })
	require.GreaterOrEqual(t, i, 0)
	require.NoError(t, cmds[i].Run(ctx, []string{"convert", "--storage", "fs", "--crypto", "age"}))

	dir := u.StoreDir("")
	assert.FileExists(t, filepath.Join(dir, plain.IDFile))
	assert.NoDirExists(t, dir+"-backup")
	assert.DirExists(t, dir+"-autoconvert")
	assert.Contains(t, buf.String(), dir+"-autoconvert")
}
