package leaf

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/plain"
	"github.com/gopasspw/gopass/internal/backend/storage/fs"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type partialFailDecryptCrypto struct {
	*plain.Mocker
	partial []byte
}

func (c *partialFailDecryptCrypto) Decrypt(context.Context, []byte) ([]byte, error) {
	return c.partial, errors.New("BADMDC integrity check failed")
}

type statusMockStorage struct {
	*fs.Store
	statusOut []byte
}

func (s *statusMockStorage) Status(context.Context) ([]byte, error) {
	return s.statusOut, nil
}

func TestGetPlaintextDoesNotLeakPartialDecryptOnError(t *testing.T) {
	t.Cleanup(func() {
		debug.Reinit()
	})

	logFile := filepath.Join(t.TempDir(), "leaf-read.log")
	t.Setenv("GOPASS_DEBUG_LOG", logFile)
	t.Setenv("GOPASS_DEBUG_LOG_SECRETS", "0")
	require.True(t, debug.Reinit())

	storeDir := t.TempDir()
	st := fs.New(storeDir)
	require.NoError(t, st.Set(t.Context(), "secret.txt", []byte("ciphertext")))

	const sentinel = "SENTINEL_UNAUTHENTICATED_PLAINTEXT"
	s := &Store{
		path:    storeDir,
		storage: st,
		crypto:  &partialFailDecryptCrypto{Mocker: plain.New(), partial: []byte(sentinel)},
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	ctx := out.WithWriter(t.Context(), &stdoutBuf, &stderrBuf)

	_, err := s.getPlaintext(ctx, "secret")
	require.ErrorIs(t, err, store.ErrDecrypt)

	assert.NotContains(t, stderrBuf.String(), sentinel)
	assert.NotContains(t, stdoutBuf.String(), sentinel)

	logData, err := os.ReadFile(logFile)
	require.NoError(t, err)
	assert.NotContains(t, string(logData), sentinel)
}

func TestPlaintextImplementsSafeStr(t *testing.T) {
	t.Parallel()

	p := plaintext("SENTINEL_RAW_BYTES")
	var safer interface{ SafeStr() string } = p
	assert.Equal(t, "(elided)", safer.SafeStr())
}

func TestGitStatusEscapesFormatVerbsAndControlChars(t *testing.T) {
	t.Parallel()

	storeDir := t.TempDir()
	st := &statusMockStorage{
		Store:     fs.New(storeDir),
		statusOut: []byte("M  foo/%s/%x/bar\x1b]52;c;YQ==\x07\n"),
	}
	var _ backend.Storage = st

	s := &Store{
		path:    storeDir,
		storage: st,
		crypto:  plain.New(),
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	ctx := out.WithWriter(t.Context(), &stdoutBuf, &stderrBuf)

	require.NoError(t, s.GitStatus(ctx, ""))
	got := stdoutBuf.String()
	assert.Contains(t, got, "foo/%s/%x/bar")
	assert.NotContains(t, got, "%!s")
	assert.NotContains(t, got, "\x1b")
	assert.NotContains(t, got, "\x07")
}
