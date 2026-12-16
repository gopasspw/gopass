package hook

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubSubStoreGetter struct {
	err error
}

func (s stubSubStoreGetter) GetSubStore(string) (*leaf.Store, error) {
	return nil, s.err
}

func (s stubSubStoreGetter) MountPoint(string) string {
	return ""
}

func TestInvokeIsNoOp(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "hook-ran")
	script := filepath.Join(dir, "hook.sh")
	if runtime.GOOS != "windows" {
		require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700))
	}

	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "core.pre-hook", script))
	require.NoError(t, cfg.Set("", "edit.pre-hook", script))
	ctx := cfg.WithConfig(t.Context())

	require.NoError(t, Invoke(ctx, "core.pre-hook", dir, "secret/name"))
	require.NoError(t, Invoke(ctx, "edit.pre-hook", dir, "secret/name"))

	_, err := os.Stat(marker)
	assert.True(t, os.IsNotExist(err), "disabled hook must never spawn external commands")
}

func TestInvokeRootPropagatesLookupError(t *testing.T) {
	wantErr := errors.New("substore missing")
	err := InvokeRoot(t.Context(), "show.post-hook", "foo", stubSubStoreGetter{err: wantErr})
	require.ErrorIs(t, err, wantErr)
}
