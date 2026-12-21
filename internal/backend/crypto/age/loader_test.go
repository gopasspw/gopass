package age

import (
	"context"
	"errors"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/store/mockstore/inmem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoader_New(t *testing.T) {
	ctx := t.Context()
	l := loader{}

	crypto, err := l.New(ctx)
	require.NoError(t, err)
	assert.NotNil(t, crypto)
}

func TestLoader_Handles(t *testing.T) {
	ctx := t.Context()
	l := loader{}
	s := inmem.New()
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	// Test case where OldIDFile or OldKeyring exists
	t.Run("OldIDFile or OldKeyring exists", func(t *testing.T) {
		require.NoError(t, s.Set(ctx, OldIDFile, []byte("test")))
		err := l.Handles(ctx, s)
		require.NoError(t, err)
		require.NoError(t, s.Delete(ctx, OldIDFile))
	})

	// Test case where IDFile exists
	t.Run("IDFile exists", func(t *testing.T) {
		require.NoError(t, s.Set(ctx, OldIDFile, []byte("test")))
		require.NoError(t, s.Set(ctx, IDFile, []byte("test")))
		err := l.Handles(ctx, s)
		require.NoError(t, err)
		require.NoError(t, s.Delete(ctx, OldIDFile))
		require.NoError(t, s.Delete(ctx, IDFile))
	})

	// Test case where IDFile exists
	t.Run("IDFile exists", func(t *testing.T) {
		require.NoError(t, s.Set(ctx, IDFile, []byte("test")))
		err := l.Handles(ctx, s)
		require.NoError(t, err)
		require.NoError(t, s.Delete(ctx, IDFile))
	})

	// Test case where neither OldIDFile nor IDFile exists
	t.Run("neither OldIDFile nor IDFile exists", func(t *testing.T) {
		err := l.Handles(ctx, s)
		require.Error(t, err)
	})
}

// failingStorage can not remove files. If readOnly is set it can not write them either.
type failingStorage struct {
	backend.Storage
	readOnly bool
}

func (f *failingStorage) Delete(context.Context, string) error {
	return errors.New("delete failed")
}

func (f *failingStorage) Set(ctx context.Context, name string, value []byte) error {
	if f.readOnly {
		return errors.New("set failed")
	}

	return f.Storage.Set(ctx, name, value)
}

func TestLoader_HandlesStorageErrors(t *testing.T) {
	ctx := t.Context()
	l := loader{}
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	t.Run("current IDFile is kept if the old one can not be removed", func(t *testing.T) {
		s := inmem.New()
		require.NoError(t, s.Set(ctx, OldIDFile, []byte("old")))
		require.NoError(t, s.Set(ctx, IDFile, []byte("current")))

		require.NoError(t, l.Handles(ctx, &failingStorage{Storage: s}))

		buf, err := s.Get(ctx, IDFile)
		require.NoError(t, err)
		assert.Equal(t, "current", string(buf))
	})

	t.Run("failing to write the new IDFile is reported", func(t *testing.T) {
		s := inmem.New()
		require.NoError(t, s.Set(ctx, OldIDFile, []byte("old")))

		require.ErrorContains(t, l.Handles(ctx, &failingStorage{Storage: s, readOnly: true}), "set failed")
	})
}

func TestLoader_Priority(t *testing.T) {
	l := loader{}
	assert.Equal(t, 10, l.Priority())
}

func TestLoader_String(t *testing.T) {
	l := loader{}
	assert.Equal(t, name, l.String())
}
