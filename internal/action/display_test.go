package action

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func TestDisplay(t *testing.T) {
	t.Parallel()

	const in = "a\x1b[1A\tb\nc\r"

	for _, tc := range []struct {
		name     string
		terminal bool
		wantName string
		wantText string
	}{
		{"terminal", true, "a[1Abc", "a[1A\tb\nc"},
		{"pipe", false, in, in},
	} {
		ctx := ctxutil.WithTerminal(config.NewContextInMemory(), tc.terminal)
		assert.Equal(t, tc.wantName, displayName(ctx, in), tc.name)
		assert.Equal(t, tc.wantText, displayText(ctx, in), tc.name)
	}
}

func TestStoreContentOnTerminalAndPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file names cannot hold control characters")
	}

	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	const (
		validName = "odd/body%s"
		evilName  = "odd/n\x1b[1A%sme"
		body      = "pw\x1b[2K\rshown\nurl: x\x1b]52;c;eA==\x07\n"
	)
	// Write a valid entry with terminal-escape sequences in its body and an
	// untrusted on-disk entry whose filename itself contains control characters.
	validFile := filepath.Join(u.StoreDir(""), "odd", "body%s.txt")
	evilFile := filepath.Join(u.StoreDir(""), "odd", "n\x1b[1A%sme.txt")
	require.NoError(t, os.MkdirAll(filepath.Dir(validFile), 0o700))
	require.NoError(t, os.WriteFile(validFile, []byte(body), 0o600))
	require.NoError(t, os.WriteFile(evilFile, []byte(body), 0o600))

	color.NoColor = true

	outBuf := &bytes.Buffer{}
	errBuf := &bytes.Buffer{}
	stdout = outBuf
	t.Cleanup(func() { stdout = os.Stdout })

	for _, tc := range []struct {
		name     string
		terminal bool
		wantName string
		wantBody string
	}{
		{"terminal", true, "odd/n[1A%sme", "pw[2Kshown\nurl: x]52;c;eA==\n"},
		{"pipe", false, evilName, body},
	} {
		tctx := out.WithWriter(ctxutil.WithTerminal(ctx, tc.terminal), outBuf, errBuf)
		run := func(fn func(context.Context, *cli.Command) error, flags map[string]string, args ...string) string {
			t.Helper()
			outBuf.Reset()
			errBuf.Reset()
			require.NoError(t, fn(tctx, gptest.CliCtxWithFlags(tctx, t, flags, args...)), tc.name)

			return outBuf.String()
		}

		assert.Equal(t, tc.wantBody, run(act.Show, nil, validName), "show on a %s", tc.name)
		assert.NotContains(t, errBuf.String(), "\x1b", "show header on a %s", tc.name)
		assert.Equal(t, tc.wantBody, run(act.Cat, nil, validName), "cat on a %s", tc.name)
		assert.Equal(t, tc.wantName+"\n", run(act.Find, nil, "n\x1b"), "find on a %s", tc.name)
		assert.Contains(t, run(act.List, map[string]string{"flat": "true"}), tc.wantName+"\n", "ls --flat on a %s", tc.name)
		assert.Contains(t, run(act.List, nil), "n[1A%sme\n", "ls on a %s", tc.name)
	}
}
