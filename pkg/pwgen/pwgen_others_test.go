//go:build !windows

package pwgen

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPwgenExternal(t *testing.T) {
	t.Setenv("GOPASS_EXTERNAL_PWGEN", "echo foobar")

	pw, err := GenerateExternal(4)

	require.NoError(t, err)
	assert.Equal(t, "foobar 4", pw)
}

func TestPwgenExternalHardening(t *testing.T) {
	t.Run("missing binary fails LookPath", func(t *testing.T) {
		t.Setenv("GOPASS_EXTERNAL_PWGEN", "gopass-nonexistent-pwgen-binary-xyz")

		pw, err := GenerateExternal(12)
		require.Error(t, err)
		assert.Empty(t, pw)
	})

	t.Run("empty output rejected", func(t *testing.T) {
		t.Setenv("GOPASS_EXTERNAL_PWGEN", `sh -c "printf '   \n'" --`)

		pw, err := GenerateExternal(12)
		require.ErrorIs(t, err, ErrEmptyOutput)
		assert.Empty(t, pw)
	})

	t.Run("context timeout cancels command", func(t *testing.T) {
		t.Setenv("GOPASS_EXTERNAL_PWGEN", `sh -c "sleep 5" --`)

		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()

		pw, err := GenerateExternalContext(ctx, 12)
		require.Error(t, err)
		assert.Empty(t, pw)
	})
}
