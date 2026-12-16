//go:build !windows

package termio

import (
	"bytes"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/term"
)

func TestPromptPassStopsSignalHandlerAndClearsBuffer(t *testing.T) {
	var stderr bytes.Buffer
	origStderr := Stderr
	Stderr = &stderr
	t.Cleanup(func() {
		Stderr = origStderr
	})

	ctx := config.NewContextInMemory()
	secretBuf := []byte("s3cr3t-passphrase")

	restored := 0
	got, err := promptPassFD(
		ctx,
		"Passphrase",
		0,
		func(int) (*term.State, error) { return &term.State{}, nil },
		func(int, *term.State) error {
			restored++

			return nil
		},
		func(int) ([]byte, error) { return secretBuf, nil },
	)
	require.NoError(t, err)
	assert.Equal(t, "s3cr3t-passphrase", got)
	assert.Equal(t, 1, restored)

	// Verify passBytes buffer was zeroed before returning.
	for i, b := range secretBuf {
		assert.Zero(t, b, "secretBuf[%d] must be zeroed", i)
	}

	// Register our own SIGINT receiver and send SIGINT to this process.
	// If promptPassFD leaked its signal.Notify goroutine, it would call os.Exit(1).
	sigch := make(chan os.Signal, 1)
	signal.Notify(sigch, os.Interrupt)
	defer signal.Stop(sigch)

	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGINT))

	select {
	case <-sigch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SIGINT")
	}

	// Give any leaked goroutine a brief moment; process must remain alive and
	// restore must not have been called again.
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 1, restored)
}
