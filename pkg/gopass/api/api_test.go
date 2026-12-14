package api_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/queue"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/api"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Example() { //nolint:testableexamples
	ctx := config.NewContextInMemory()

	gp, err := api.New(ctx)
	if err != nil {
		panic(err)
	}

	// Listing secrets
	ls, err := gp.List(ctx)
	if err != nil {
		panic(err)
	}

	for _, s := range ls {
		fmt.Printf("Secret: %s", s)
	}

	// Writing secrets
	sec := secrets.New()
	sec.SetPassword("foobar")
	if err := gp.Set(ctx, "my/new/secret", sec); err != nil {
		panic(err)
	}

	// Reading secrets
	sec, err = gp.Get(ctx, "my/new/secret", "latest")
	if err != nil {
		panic(err)
	}
	fmt.Printf("content of %s: %s\n", "my/new/secret", string(sec.Bytes()))

	// Removing a secret
	if err := gp.Remove(ctx, "my/new/secret"); err != nil {
		panic(err)
	}

	// Cleaning up
	if err := gp.Close(ctx); err != nil {
		panic(err)
	}
}

func TestApi(t *testing.T) {
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	var gp gopass.Store
	var err error

	gp, err = api.New(ctx)
	require.ErrorIs(t, err, api.ErrNotInitialized)
	assert.Nil(t, gp)
}

func setupPlainAPIStore(t *testing.T) (string, string, string) {
	t.Helper()

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")
	t.Setenv("GOPASS_CONFIG_NO_MIGRATE", "true")
	t.Setenv("GOPASS_CONFIG", filepath.Join(td, "config"))
	t.Setenv("PASSWORD_STORE_DIR", "")

	rootDir := filepath.Join(td, "root-store")
	roDir := filepath.Join(td, "ro-store")
	pinnedDir := filepath.Join(td, "pinned-store")

	for _, dir := range []string{rootDir, roDir, pinnedDir} {
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))
	}

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.SetMountPath("ro", roDir))
	require.NoError(t, cfg.SetMountPath("pinned", pinnedDir))
	require.NoError(t, cfg.Set("", "store.ro.core.readonly", "true"))
	require.NoError(t, cfg.Set("", "store.pinned.recipients.check", "true"))

	return rootDir, roDir, pinnedDir
}

func TestAPIMountConfigEnforcementRevisionAndConcurrency(t *testing.T) {
	_, _, pinnedDir := setupPlainAPIStore(t)

	// Pass a bare context with NO config attached — api.Gopass must propagate
	// WithStoreConfig on every method.
	ctx := ctxutil.WithHidden(context.Background(), true)
	q := queue.New(ctx)
	ctx = queue.WithQueue(ctx, q)

	gp, err := api.New(ctx)
	require.NoError(t, err)

	// 1. Per-mount core.readonly = true must be enforced via api.Gopass.
	sec := secrets.New()
	sec.SetPassword("initial")
	err = gp.Set(ctx, "ro/secret", sec)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "core.readonly")

	err = gp.Remove(ctx, "ro/secret")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "core.readonly")

	err = gp.RemoveAll(ctx, "ro/sub")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "core.readonly")

	// 2. Writing to writable root store succeeds.
	require.NoError(t, gp.Set(ctx, "root-item", sec))
	got, err := gp.Get(ctx, "root-item", "latest")
	require.NoError(t, err)
	assert.Equal(t, "initial", got.Password())

	// 3. Non-latest revision must not silently return "latest".
	_, err = gp.Get(ctx, "root-item", "nonexistent-revision")
	require.Error(t, err)

	// 4. Per-mount recipients.check = true (TOFU pin + tamper rejection) must be enforced.
	require.NoError(t, gp.Set(ctx, "pinned/item", sec))
	require.NoError(t, os.WriteFile(filepath.Join(pinnedDir, ".plain-id"), []byte("0xDEADBEEF\n0xEVILKEY\n"), 0o600))
	err = gp.Set(ctx, "pinned/item2", sec)
	require.ErrorIs(t, err, leaf.ErrInvalidHash)

	// 5. Concurrent reads and writes must pass cleanly under -race.
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()

			name := fmt.Sprintf("concurrent/item-%d", id)
			for j := range 10 {
				s := secrets.New()
				s.SetPassword(fmt.Sprintf("pw-%d-%d", id, j))
				assert.NoError(t, gp.Set(ctx, name, s))
				assert.True(t, gp.Exists(ctx, name))
				assert.True(t, gp.SameRecipientScope(ctx, name, "root-item"))
				readSec, rErr := gp.Get(ctx, name, "latest")
				assert.NoError(t, rErr)
				if readSec != nil {
					assert.Equal(t, fmt.Sprintf("pw-%d-%d", id, j), readSec.Password())
				}
				_, lErr := gp.List(ctx)
				assert.NoError(t, lErr)
			}
			assert.NoError(t, gp.Remove(ctx, name))
		}(i)
	}
	wg.Wait()

	// 6. Lock and Close must succeed cleanly and Close must be idempotent.
	require.NoError(t, gp.Lock())
	require.NoError(t, gp.Close(ctx))
	require.NoError(t, gp.Close(ctx))
}
