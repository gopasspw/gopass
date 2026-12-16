package action

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	_ "github.com/gopasspw/gopass/internal/backend/crypto"
	_ "github.com/gopasspw/gopass/internal/backend/storage"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnclip(t *testing.T) {
	u := gptest.NewUnitTester(t)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		stdout = os.Stdout
	}()

	ctx := config.NewContextInMemory()
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	t.Run("unclip should fail when unsupported", func(t *testing.T) {
		require.Error(t, act.Unclip(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"timeout": "0"})))
	})

	t.Run("unsets env vars immediately", func(t *testing.T) {
		t.Setenv("GOPASS_UNCLIP_NAME", "work/secret")
		t.Setenv("GOPASS_UNCLIP_CHECKSUM", "$argon2id$dummy")
		t.Setenv("GOPASS_UNCLIP_TOKEN", "stale-token")

		_ = act.Unclip(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"timeout": "0"}))

		_, hasName := os.LookupEnv("GOPASS_UNCLIP_NAME")
		_, hasChecksum := os.LookupEnv("GOPASS_UNCLIP_CHECKSUM")
		_, hasToken := os.LookupEnv("GOPASS_UNCLIP_TOKEN")
		assert.False(t, hasName, "GOPASS_UNCLIP_NAME should be unset")
		assert.False(t, hasChecksum, "GOPASS_UNCLIP_CHECKSUM should be unset")
		assert.False(t, hasToken, "GOPASS_UNCLIP_TOKEN should be unset")
	})

	t.Run("cancels promptly on context cancellation", func(t *testing.T) {
		cancelCtx, cancel := context.WithCancel(ctx)
		go func() {
			time.Sleep(30 * time.Millisecond)
			cancel()
		}()

		start := time.Now()
		err := act.Unclip(cancelCtx, gptest.CliCtxWithFlags(cancelCtx, t, map[string]string{"timeout": "60"}))
		elapsed := time.Since(start)

		require.NoError(t, err)
		assert.Less(t, elapsed, 2*time.Second, "unclip must abort sleep on context cancellation")
	})

	t.Run("superseded token exits cleanly without clearing", func(t *testing.T) {
		t.Setenv("GOPASS_HOMEDIR", t.TempDir())
		t.Setenv("GOPASS_UNCLIP_TOKEN", "superseded-token-no-pidfile")

		err := act.Unclip(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"timeout": "0"}))
		require.NoError(t, err)
	})
}

func TestClampUnclipTimeout(t *testing.T) {
	assert.Equal(t, 0, clampUnclipTimeout(-10))
	assert.Equal(t, 0, clampUnclipTimeout(0))
	assert.Equal(t, 45, clampUnclipTimeout(45))
	assert.Equal(t, maxUnclipTimeout, clampUnclipTimeout(maxUnclipTimeout))
	assert.Equal(t, maxUnclipTimeout, clampUnclipTimeout(maxUnclipTimeout+999999))
}
