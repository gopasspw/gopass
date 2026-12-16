package cui

import (
	"bytes"
	"strings"
	"testing"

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

func TestGetSelectionRejectsNegativeAndSanitizesChoices(t *testing.T) {
	var errBuf bytes.Buffer
	origOutStderr := out.Stderr
	origTermStderr := termio.Stderr
	origTermStdin := termio.Stdin
	out.Stderr = &errBuf
	termio.Stderr = &errBuf
	t.Cleanup(func() {
		out.Stderr = origOutStderr
		termio.Stderr = origTermStderr
		termio.Stdin = origTermStdin
	})

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithInteractive(ctx, true)
	ctx = ctxutil.WithAlwaysYes(ctx, false)

	// First input -1 must be rejected, then 99 rejected, then 1 accepted.
	termio.Stdin = strings.NewReader("-1\n99\n1\n")

	act, sel := GetSelection(ctx, "Pick one", []string{"safe", "evil\x1b]52;c;ZGF0YQ==\x07choice"})
	assert.Equal(t, "default", act)
	assert.Equal(t, 1, sel)
	assert.NotContains(t, errBuf.String(), "\x1b")
	assert.NotContains(t, errBuf.String(), "\x07")
	assert.Contains(t, errBuf.String(), "invalid selection -1")
}
