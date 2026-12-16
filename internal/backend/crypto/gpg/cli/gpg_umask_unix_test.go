//go:build unix

package cli

import (
	"syscall"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewDoesNotMutateProcessUmask(t *testing.T) {
	orig := syscall.Umask(0o022)
	t.Cleanup(func() {
		syscall.Umask(orig)
	})

	ctx := config.NewContextInMemory()
	_, err := New(ctx, Config{Umask: 0o077})
	require.NoError(t, err)

	after := syscall.Umask(0o022)
	assert.Equal(t, 0o022, after, "gpg/cli.New must not mutate the process-wide umask")
}
