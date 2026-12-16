package action

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReorg(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)
	ctx = ctxutil.WithTerminal(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
	}()

	t.Run("move foo to bar", func(t *testing.T) {
		defer buf.Reset()

		// create a secret
		sec := secrets.NewAKVWithData("foo", nil, "", false)
		require.NoError(t, act.Store.Set(ctxutil.WithGitCommit(ctx, false), "foo", sec))
		buf.Reset()

		initial := []string{"foo"}
		modified := []string{"bar"}

		require.NoError(t, act.ReorgAfterEdit(ctx, initial, modified))

		// check that foo is now bar
		_, err := act.Store.Get(ctx, "bar")
		require.NoError(t, err)

		// check that foo is gone
		_, err = act.Store.Get(ctx, "foo")
		require.Error(t, err)
	})

	t.Run("swap a <-> b without data loss", func(t *testing.T) {
		defer buf.Reset()

		require.NoError(t, act.Store.Set(ctxutil.WithGitCommit(ctx, false), "swap/a", secrets.NewAKVWithData("valA", nil, "", false)))
		require.NoError(t, act.Store.Set(ctxutil.WithGitCommit(ctx, false), "swap/b", secrets.NewAKVWithData("valB", nil, "", false)))

		initial := []string{"swap/a", "swap/b"}
		modified := []string{"swap/b", "swap/a"}
		require.NoError(t, act.ReorgAfterEdit(ctx, initial, modified))

		gotA, err := act.Store.Get(ctx, "swap/a")
		require.NoError(t, err)
		assert.Equal(t, "valB", gotA.Password())

		gotB, err := act.Store.Get(ctx, "swap/b")
		require.NoError(t, err)
		assert.Equal(t, "valA", gotB.Password())
	})

	t.Run("chain c1 -> c2 -> c3 without overwrite", func(t *testing.T) {
		defer buf.Reset()

		require.NoError(t, act.Store.Set(ctxutil.WithGitCommit(ctx, false), "chain/1", secrets.NewAKVWithData("one", nil, "", false)))
		require.NoError(t, act.Store.Set(ctxutil.WithGitCommit(ctx, false), "chain/2", secrets.NewAKVWithData("two", nil, "", false)))

		initial := []string{"chain/1", "chain/2"}
		modified := []string{"chain/2", "chain/3"}
		require.NoError(t, act.ReorgAfterEdit(ctx, initial, modified))

		got2, err := act.Store.Get(ctx, "chain/2")
		require.NoError(t, err)
		assert.Equal(t, "one", got2.Password())

		got3, err := act.Store.Get(ctx, "chain/3")
		require.NoError(t, err)
		assert.Equal(t, "two", got3.Password())

		assert.False(t, act.Store.Exists(ctx, "chain/1"))
	})

	t.Run("reject invalid destination and existing unmoved collision", func(t *testing.T) {
		defer buf.Reset()

		require.NoError(t, act.Store.Set(ctxutil.WithGitCommit(ctx, false), "val/a", secrets.NewAKVWithData("a", nil, "", false)))
		require.NoError(t, act.Store.Set(ctxutil.WithGitCommit(ctx, false), "val/existing", secrets.NewAKVWithData("keep", nil, "", false)))

		require.Error(t, act.ReorgAfterEdit(ctx, []string{"val/a"}, []string{"../escape"}))
		require.Error(t, act.ReorgAfterEdit(ctx, []string{"val/a"}, []string{"val/existing"}))

		kept, err := act.Store.Get(ctx, "val/existing")
		require.NoError(t, err)
		assert.Equal(t, "keep", kept.Password())
	})

	t.Run("commits every modified mount", func(t *testing.T) {
		defer buf.Reset()

		gctx := backend.WithStorageBackend(ctx, backend.GoGit)
		gctx = backend.WithCryptoBackend(gctx, backend.Plain)
		t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")

		for _, alias := range []string{"rm1", "rm2"} {
			dir := filepath.Join(t.TempDir(), alias)
			require.NoError(t, os.MkdirAll(dir, 0o700))
			st, err := backend.InitStorage(gctx, backend.GoGit, dir)
			require.NoError(t, err)
			require.NoError(t, st.InitConfig(gctx, "Test", "test@example.com"))
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".plain-id"), []byte("0xFEEDBEEF\n"), 0o600))
			require.NoError(t, act.Store.AddMount(gctx, alias, dir))
			require.NoError(t, act.Store.Set(gctx, alias+"/old", secrets.NewAKVWithData("sec-"+alias, nil, "", false)))
		}

		initial := []string{"rm1/old", "rm2/old"}
		modified := []string{"rm1/new", "rm2/new"}
		require.NoError(t, act.ReorgAfterEdit(gctx, initial, modified))

		for _, alias := range []string{"rm1", "rm2"} {
			revs, err := act.Store.ListRevisions(gctx, alias+"/new")
			require.NoError(t, err)
			require.NotEmpty(t, revs, "expected commit in mount %s", alias)
			assert.Equal(t, "Reorganize secrets", revs[0].Subject)
		}
	})
}
