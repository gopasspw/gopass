package cui

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/stretchr/testify/assert"
)

func TestGetSelection(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithInteractive(ctx, false)

	act, sel := GetSelection(ctx, "foo", []string{"foo", "bar"})
	assert.Equal(t, "impossible", act)
	assert.Equal(t, 0, sel)
}

func TestGetSelectionUntrustedChoices(t *testing.T) { //nolint:paralleltest // replaces termio.Stdin
	color.NoColor = true
	termio.Stdin = strings.NewReader("1\n")
	termio.Stderr = &bytes.Buffer{}
	t.Cleanup(func() {
		termio.Stdin = os.Stdin
		termio.Stderr = os.Stderr
	})

	stderr := &bytes.Buffer{}
	ctx := out.WithWriter(config.NewContextInMemory(), &bytes.Buffer{}, stderr)
	ctx = ctxutil.WithInteractive(ctx, true)

	act, sel := GetSelection(ctx, "foo", []string{"foo", "b\x1b[1A\x1b[2Kar\nbaz"})
	assert.Equal(t, "default", act)
	assert.Equal(t, 1, sel)
	assert.Contains(t, stderr.String(), "[ 1] b[1A[2Karbaz\n")
	assert.NotContains(t, stderr.String(), "\x1b")
}
