package action

import (
	"bytes"
	"os"
	"testing"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMerge(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)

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

	// first add two entries
	var sec gopass.Secret
	sec = secrets.NewAKV()
	sec.SetPassword("123")
	require.NoError(t, sec.Set("bar", "zab"))
	require.NoError(t, act.Store.Set(ctx, "bar/baz", sec))
	buf.Reset()

	sec = secrets.NewAKV()
	sec.SetPassword("456")
	require.NoError(t, sec.Set("bar", "baz"))
	require.NoError(t, act.Store.Set(ctx, "bar/zab", sec))
	buf.Reset()

	require.NoError(t, act.Merge(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"force": "true"}, "bar/baz", "bar/zab")))

	sec, err = act.Store.Get(ctx, "bar/baz")
	require.NoError(t, err)

	assert.Equal(t, "123", sec.Password())
	assert.Equal(t, "123\n# Secret: bar/baz\nbar: zab\n\n# Secret: bar/zab\n456\nbar: baz\n", string(sec.Bytes()))
}

func TestMergeSafetyGuards(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	var outBuf, errBuf bytes.Buffer
	tctx := out.WithWriter(ctx, &outBuf, &errBuf)

	// Reject invalid destination secret names.
	require.Error(t, act.Merge(tctx, gptest.CliCtxWithFlags(tctx, t, map[string]string{"force": "true"}, "../escape", "foo")))

	// Repeating destination in source list (`merge --delete a a b`) must NOT delete `a`.
	secA := secrets.NewAKV()
	secA.SetPassword("pwA")
	require.NoError(t, secA.Set("k1", "v1"))
	require.NoError(t, act.Store.Set(ctx, "a", secA))

	secB := secrets.NewAKV()
	secB.SetPassword("pwB")
	require.NoError(t, secB.Set("k2", "v2"))
	require.NoError(t, act.Store.Set(ctx, "b", secB))

	require.NoError(t, act.Merge(tctx, gptest.CliCtxWithFlags(tctx, t, map[string]string{"force": "true", "delete": "true"}, "a", "a", "b")))
	assert.True(t, act.Store.Exists(ctx, "a"), "destination must not be deleted when repeated in from")
	assert.False(t, act.Store.Exists(ctx, "b"), "non-destination source should be deleted")

	mergedA, err := act.Store.Get(ctx, "a")
	require.NoError(t, err)
	assert.Equal(t, "pwA", mergedA.Password())
	assert.Contains(t, string(mergedA.Bytes()), "k2: v2")

	// Cross-mount merge without confirmation must abort.
	require.NoError(t, u.InitStore("shared"))
	require.NoError(t, act.Store.AddMount(ctx, "shared", u.StoreDir("shared")))

	priv := secrets.NewAKV()
	priv.SetPassword("personal-secret")
	require.NoError(t, act.Store.Set(ctx, "personal/bank", priv))

	noYesCtx := ctxutil.WithAlwaysYes(tctx, false)
	err = act.Merge(noYesCtx, gptest.CliCtxWithFlags(noYesCtx, t, map[string]string{"force": "true"}, "shared/merged", "personal/bank"))
	require.Error(t, err)
	assert.False(t, act.Store.Exists(ctx, "shared/merged"))
	assert.Contains(t, errBuf.String(), "crosses mount or recipient boundaries")
}
