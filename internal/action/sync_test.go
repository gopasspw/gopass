package action

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSync(t *testing.T) {
	u := gptest.NewUnitTester(t)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
	}()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	t.Run("default", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.Sync(ctx, gptest.CliCtx(ctx, t)))
	})

	t.Run("sync --store=root", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.Sync(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"store": "root"})))
	})

	t.Run("sync --store with mounts prints the store once", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, u.InitStore("sub1"))
		require.NoError(t, u.InitStore("sub2"))
		require.NoError(t, act.Store.AddMount(ctx, "sub1", u.StoreDir("sub1")))
		require.NoError(t, act.Store.AddMount(ctx, "sub2", u.StoreDir("sub2")))

		// newMock runs an autosync, which would make sync skip this run.
		autosyncMu.Lock()
		autosyncLastRun = time.Time{}
		autosyncMu.Unlock()

		buf.Reset()
		require.NoError(t, act.Sync(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"store": "sub1"})))
		assert.Equal(t, 1, strings.Count(buf.String(), `Syncing with store/remote "sub1"`), buf.String())
	})
}
