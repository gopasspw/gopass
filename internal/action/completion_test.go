package action

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func TestBashEscape(t *testing.T) {
	t.Run("bash escape", func(t *testing.T) {
		expected := `a\\<\\>\\|\\\\and\\ sometimes\\?\\*\\(\\)\\&\\;\\#`
		if escaped := bashEscape(`a<>|\and sometimes?*()&;#`); escaped != expected {
			t.Errorf("Expected %q, but got %q", expected, escaped)
		}
	})

	t.Run("bash escape colon", func(t *testing.T) {
		expected := `websites\\:github`
		if escaped := bashEscape(`websites:github`); escaped != expected {
			t.Errorf("Expected %q, but got %q", expected, escaped)
		}
	})

	t.Run("bash escape single quote", func(t *testing.T) {
		expected := `good\\ ol\'\\ days`
		if escaped := bashEscape(`good ol' days`); escaped != expected {
			t.Errorf("Expected %q, but got %q", expected, escaped)
		}
	})

	t.Run("bash escape double quote", func(t *testing.T) {
		expected := `my\\ \\\"bad\\\"\\ password`
		if escaped := bashEscape(`my "bad" password`); escaped != expected {
			t.Errorf("Expected %q, but got %q", expected, escaped)
		}
	})
}

func TestComplete(t *testing.T) {
	u := gptest.NewUnitTester(t)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		stdout = os.Stdout
	}()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithInteractive(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	app := &cli.Command{Name: "action.test"}
	app.Commands = []*cli.Command{
		{
			Name:    "test",
			Aliases: []string{"foo", "bar"},
		},
	}

	t.Run("complete foo", func(t *testing.T) {
		defer buf.Reset()

		act.Complete(ctx, gptest.CliCtx(ctx, t))
		assert.Equal(t, "foo\n", buf.String())
	})

	t.Run("bash completion", func(t *testing.T) {
		defer buf.Reset()

		require.NoError(t, act.CompletionBash(ctx, nil))
		assert.Contains(t, buf.String(), "action.test")
	})

	t.Run("fish completion", func(t *testing.T) {
		defer buf.Reset()

		require.NoError(t, act.CompletionFish(app))
		assert.Contains(t, buf.String(), "action.test")
		require.Error(t, act.CompletionFish(nil))
	})

	t.Run("zsh completion", func(t *testing.T) {
		defer buf.Reset()

		require.NoError(t, act.CompletionZSH(app))
		assert.Contains(t, buf.String(), "action.test")
		require.Error(t, act.CompletionZSH(nil))
	})

	t.Run("openbsdksh completion", func(t *testing.T) {
		defer buf.Reset()

		require.NoError(t, act.CompletionOpenBSDKsh(app))
		assert.Contains(t, buf.String(), "complete_gopass")
		require.Error(t, act.CompletionOpenBSDKsh(nil))
	})
}

func TestOpenBSDKshCompletionCandidates(t *testing.T) {
	shell := "oksh"
	if runtime.GOOS == "openbsd" {
		shell = "/bin/ksh"
	}
	ksh, err := exec.LookPath(shell)
	if err != nil {
		t.Skipf("OpenBSD-compatible ksh unavailable: %v", err)
	}

	var buf bytes.Buffer
	originalStdout := stdout
	stdout = &buf
	defer func() { stdout = originalStdout }()

	app := &cli.Command{Commands: []*cli.Command{
		{Name: "show", Aliases: []string{"cat"}},
		{Name: "list"},
	}}
	var handler miscHandler
	require.NoError(t, handler.CompletionOpenBSDKsh(app))

	script := `gopass() {
	test "$*" = 'ls -f' || return 1
	printf '%s\n' 'demo/staging account' 'demo/production' 'demo/*'
}
` + buf.String() + `
printf '%s\n' "${complete_gopass[@]}"
`
	cmd := exec.Command(ksh, "-c", script)
	cmd.Dir = t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(cmd.Dir, "demo", "local-file"), 0o700))
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	assert.Equal(t, "demo/staging account\ndemo/production\ndemo/*\nshow\ncat\nlist\n", string(output))
}
