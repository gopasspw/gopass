package cryptfs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoaderHandlesDisabled(t *testing.T) {
	t.Parallel()

	td := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(td, mappingFile), []byte("data"), 0o600))

	l := &loader{}
	err := l.Handles(t.Context(), td)
	require.ErrorIs(t, err, backend.ErrNotSupported)
}

func TestGetSubStorageRejectsRecursiveCryptFS(t *testing.T) {
	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "cryptfs.substorage", "cryptfs"))
	ctx := cfg.WithConfig(t.Context())

	_, err := getSubStorage(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "recursive")

	// Calling loader.New must return an error cleanly instead of overflowing the stack.
	l := &loader{}
	_, err = l.New(ctx, t.TempDir())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "recursive")
}
