package secrets

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAKVBodyDoesNotLogSecretsAtV3(t *testing.T) {
	t.Cleanup(func() {
		debug.Reinit()
	})

	logFile := filepath.Join(t.TempDir(), "akv.log")
	t.Setenv("GOPASS_DEBUG_LOG", logFile)
	t.Setenv("GOPASS_DEBUG_VERBOSE", "3")
	t.Setenv("GOPASS_DEBUG_LOG_SECRETS", "0")
	require.True(t, debug.Reinit())

	const kvSentinel = "SENTINEL_AKV_API_KEY_9999"
	const otpSentinel = "SENTINEL_OTP_SEED_BASE32"
	sec := ParseAKV([]byte("SENTINEL_PW\napi_key: " + kvSentinel + "\notpauth: otpauth://totp/x?secret=" + otpSentinel + "\nbody line\n"))

	body := sec.Body()
	assert.Equal(t, "body line\n", body)

	logData, err := os.ReadFile(logFile)
	require.NoError(t, err)
	assert.NotContains(t, string(logData), kvSentinel)
	assert.NotContains(t, string(logData), otpSentinel)
	assert.NotContains(t, string(logData), "SENTINEL_PW")
}

func TestPermanentErrorSafeStrAndUnwrap(t *testing.T) {
	t.Cleanup(func() {
		debug.Reinit()
	})

	inner := errors.New("SENTINEL_INNER_PARSE_ERR")
	perm := &PermanentError{Err: inner}

	var safer interface{ SafeStr() string } = perm
	assert.NotContains(t, safer.SafeStr(), "SENTINEL_INNER_PARSE_ERR")
	require.ErrorIs(t, perm, inner)

	logFile := filepath.Join(t.TempDir(), "perm.log")
	t.Setenv("GOPASS_DEBUG_LOG", logFile)
	t.Setenv("GOPASS_DEBUG_LOG_SECRETS", "0")
	require.True(t, debug.Reinit())

	debug.Log("parse failed: %s", perm)

	logData, err := os.ReadFile(logFile)
	require.NoError(t, err)
	assert.NotContains(t, string(logData), "SENTINEL_INNER_PARSE_ERR")
	assert.Contains(t, string(logData), "elided")
}
