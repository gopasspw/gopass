package clipboard

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/pwschemes/argon2id"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	// clearClip starts os.Executable() as the unclip helper, which is this test
	// binary. Exit at once instead of running the tests again in the background.
	if len(os.Args) > 1 && os.Args[1] == "unclip" {
		os.Exit(0)
	}

	// Use fast Argon2id cost parameters during tests to avoid OOM/timeouts
	// under -race (especially on arm64 where x/crypto/argon2 uses pure-Go blamka_ref).
	argon2id.DefaultParams = &argon2id.Params{
		Memory:      64,
		Iterations:  1,
		Parallelism: 1,
		SaltLen:     32,
		KeyLen:      32,
	}

	os.Exit(m.Run())
}

func TestNotExistingClipboardClearCommand(t *testing.T) {
	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	t.Setenv("GOPASS_NO_NOTIFY", "true")
	t.Setenv("GOPASS_CLIPBOARD_CLEAR_CMD", "not_existing_command")

	maybeErr := Clear(ctx, "", "", false)
	require.Error(t, maybeErr)
	assert.Contains(t, maybeErr.Error(), "\"not_existing_command\": executable file not found in")
}

func TestUnclip(t *testing.T) {
	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	origUnsupported := clipboardIsUnsupported
	clipboardIsUnsupported = func() bool { return true }
	t.Cleanup(func() {
		clipboardIsUnsupported = origUnsupported
	})

	buf := &bytes.Buffer{}
	origStdout := out.Stdout
	out.Stdout = buf
	t.Cleanup(func() {
		out.Stdout = origStdout
	})

	require.EqualError(t, Clear(ctx, "", "", false), ErrNotSupported.Error())
}

func TestClearForceAndValidation(t *testing.T) {
	t.Setenv("GOPASS_NO_NOTIFY", "true")
	t.Setenv("GOPASS_CLIPBOARD_CLEAR_CMD", "")

	ctx := config.NewContextInMemory()

	origUnsupported := clipboardIsUnsupported
	origRead := clipboardReadAllString
	origWrite := clipboardWriteAllString
	t.Cleanup(func() {
		clipboardIsUnsupported = origUnsupported
		clipboardReadAllString = origRead
		clipboardWriteAllString = origWrite
	})

	clipboardIsUnsupported = func() bool { return false }

	t.Run("force clears with empty checksum without reading", func(t *testing.T) {
		readCalled := false
		wrote := false
		writtenVal := "unchanged"
		clipboardReadAllString = func(context.Context) (string, error) {
			readCalled = true

			return "anything", nil
		}
		clipboardWriteAllString = func(_ context.Context, s string) error {
			wrote = true
			writtenVal = s

			return nil
		}

		require.NoError(t, Clear(ctx, "work/secret", "", true))
		assert.False(t, readCalled)
		assert.True(t, wrote)
		assert.Empty(t, writtenVal)
	})

	t.Run("non-force clears only when checksum matches", func(t *testing.T) {
		hash, err := argon2id.Generate("my-secret-pw", 0)
		require.NoError(t, err)

		wrote := false
		clipboardReadAllString = func(context.Context) (string, error) {
			return "different-value", nil
		}
		clipboardWriteAllString = func(_ context.Context, _ string) error {
			wrote = true

			return nil
		}

		require.NoError(t, Clear(ctx, "work/secret", hash, false))
		assert.False(t, wrote, "clipboard with different content must not be cleared")

		clipboardReadAllString = func(context.Context) (string, error) {
			return "my-secret-pw", nil
		}
		require.NoError(t, Clear(ctx, "work/secret", hash, false))
		assert.True(t, wrote, "clipboard matching checksum must be cleared")
	})

	t.Run("non-force with empty checksum does not clear", func(t *testing.T) {
		wrote := false
		clipboardReadAllString = func(context.Context) (string, error) {
			return "my-secret-pw", nil
		}
		clipboardWriteAllString = func(_ context.Context, _ string) error {
			wrote = true

			return nil
		}

		require.NoError(t, Clear(ctx, "work/secret", "", false))
		assert.False(t, wrote)
	})
}

func TestClearDebugLogRedactsChecksum(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "unclip-debug.log")
	t.Cleanup(func() {
		debug.Reinit()
	})
	t.Setenv("GOPASS_DEBUG_LOG", logFile)
	t.Setenv("GOPASS_DEBUG_LOG_SECRETS", "0")
	t.Setenv("GOPASS_DEBUG_VERBOSE", "3")
	t.Setenv("GOPASS_NO_NOTIFY", "true")
	require.True(t, debug.Reinit())

	ctx := config.NewContextInMemory()

	origUnsupported := clipboardIsUnsupported
	origRead := clipboardReadAllString
	origWrite := clipboardWriteAllString
	t.Cleanup(func() {
		clipboardIsUnsupported = origUnsupported
		clipboardReadAllString = origRead
		clipboardWriteAllString = origWrite
	})
	clipboardIsUnsupported = func() bool { return false }
	clipboardReadAllString = func(context.Context) (string, error) { return "secret-val", nil }
	clipboardWriteAllString = func(context.Context, string) error { return nil }

	// 1. Invalid checksum validation error path.
	const sentinelInvalid = "SENTINEL_INVALID_CHECKSUM_12345"
	require.NoError(t, Clear(ctx, "work/a", sentinelInvalid, false))

	// 2. Normal clear path with valid Argon2id checksum.
	validHash, err := argon2id.Generate("secret-val", 0)
	require.NoError(t, err)
	require.NoError(t, Clear(ctx, "work/b", validHash, false))

	// 3. External clear command path.
	const sentinelExternal = "SENTINEL_EXTERNAL_CHECKSUM_67890"
	if runtime.GOOS != "windows" {
		script := filepath.Join(t.TempDir(), "clear.sh")
		require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ncat >/dev/null\n"), 0o700))
		t.Setenv("GOPASS_CLIPBOARD_CLEAR_CMD", script)
		require.NoError(t, Clear(ctx, "work/c", sentinelExternal, false))
	}

	logBytes, err := os.ReadFile(logFile)
	require.NoError(t, err)
	logContent := string(logBytes)

	assert.NotContains(t, logContent, sentinelInvalid)
	assert.NotContains(t, logContent, validHash)
	assert.NotContains(t, logContent, sentinelExternal)
	assert.Contains(t, logContent, "(elided)")
}
