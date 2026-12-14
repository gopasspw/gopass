package termio

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadLines(t *testing.T) {
	t.Parallel()

	for _, tc := range [][]string{
		{"foo", "bar"},
		{"foo", "bar", "", "baz"},
		{"foo", "µ"},
		{"µ", "ĸ", "aŧ", "¶a"},
	} {
		stdin := strings.NewReader(strings.Join(tc, "\n"))
		for _, s := range tc {
			assert.Equal(t, s, mustReadLine(stdin))
		}
	}
}

func TestReadLineError(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	stdin := strings.NewReader("fo")
	lr := NewReader(ctx, iotest.TimeoutReader(stdin))

	line, err := lr.ReadLine()
	require.Error(t, err)
	assert.Equal(t, "f", line)
}

func TestRead(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	stdin := strings.NewReader(`foobarbazzabzabzab`)
	lr := NewReader(ctx, stdin)

	b := make([]byte, 10)
	n, err := lr.Read(b)
	require.NoError(t, err)
	assert.Equal(t, 10, n)
	assert.Equal(t, "foobarbazz", string(b))
}

func mustReadLine(r io.Reader) string {
	ctx := config.NewContextInMemory()

	line, err := NewReader(ctx, r).ReadLine()
	if err != nil {
		panic(err)
	}

	return line
}

func TestReadLineCancelDoesNotStealNextByte(t *testing.T) {
	t.Parallel()

	pr, pw, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = pr.Close()
		_ = pw.Close()
	})

	ctx1, cancel1 := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, rerr := NewReader(ctx1, pr).ReadLine()
		done <- rerr
	}()

	time.Sleep(25 * time.Millisecond)
	cancel1()

	select {
	case rerr := <-done:
		require.ErrorIs(t, rerr, ErrAborted)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cancelled ReadLine to return")
	}

	_, err = pw.WriteString("hello\n")
	require.NoError(t, err)

	line, err := NewReader(t.Context(), pr).ReadLine()
	require.NoError(t, err)
	assert.Equal(t, "hello", line)
}
