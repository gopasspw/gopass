package action

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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

func TestBashCompletionCandidates(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skipf("bash unavailable: %v", err)
	}

	var buf bytes.Buffer
	originalStdout := stdout
	stdout = &buf
	defer func() { stdout = originalStdout }()

	handler := miscHandler{base: &base{Name: "gopass"}}
	require.NoError(t, handler.CompletionBash(t.Context(), nil))
	script := buf.String()

	names := []string{
		"web/github",
		"web/git hub",
		"web:colon",
		`web/back\slash`,
		`web/"quoted"`,
		"web/it's",
		"web/a`touch${IFS}marker`",
		"web/$(touch marker)",
		"web/{a,b}",
		"web/*",
		`web/s\$(touch marker)`,
		"web/t\\`touch marker\\`",
		`web/q\";touch marker;#`,
		`web/e\!;touch marker;#`,
		`web/d\\$(touch marker)`,
		`web/trailing\`,
		"web/bang!",
	}
	// Between double quotes only these are offered.
	literal := []string{"web/github", "web/git hub", "web:colon", "web/it's", "web/{a,b}", "web/*"}

	for _, tc := range []struct {
		name string
		cur  string
		want []string
	}{
		{name: "all", cur: "web", want: names},
		{name: "prefix", cur: "web/git", want: []string{"web/github", "web/git hub"}},
		{name: "escaped word", cur: `web/\$\(tou`, want: []string{"web/$(touch marker)"}},
		{name: "double quoted word", cur: `"web`, want: literal},
		{name: "double quoted space", cur: `"web/git `, want: []string{"web/git hub"}},
		{name: "double quoted escapes", cur: `"web/\"`, want: nil},
		{name: "double quoted substitution", cur: `"web/$`, want: nil},
		{name: "double quoted backtick", cur: `"web/a`, want: nil},
		{name: "double quoted backslash", cur: `"web/s`, want: nil},
		{name: "double quoted trailing backslash", cur: `"web/trail`, want: nil},
		{name: "double quoted history expansion", cur: `"web/bang`, want: nil},
		{name: "single quoted word", cur: `'web/it`, want: []string{"web/it's"}},
		{name: "single quoted all", cur: `'web`, want: names},
		{name: "quote inside the word", cur: `web/"git`, want: nil},
		{name: "subcommand", cur: "sh", want: []string{"show"}},
		{name: "no match", cur: "nope", want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			escaped := "show:Display a secret\n"
			for _, name := range names {
				escaped += bashEscape(name) + "\n"
			}
			output, dir := runBashCompletion(t, bash, script, escaped, tc.cur)

			want := ""
			for _, name := range tc.want {
				want += name + "\n"
			}
			assert.Equal(t, want, output)
			assert.NoFileExists(t, filepath.Join(dir, "marker"))
		})
	}
}

// runBashCompletion completes cur with script in bash, with a gopass that
// prints candidates. It returns the words bash reads when it evaluates the
// line with each candidate in place of cur, and the working directory.
func runBashCompletion(t *testing.T, bash, script, candidates, cur string) (string, string) {
	t.Helper()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "candidates"), []byte(candidates), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "web", "local-file"), 0o700))

	// The script is read from a file and cur from the environment: on Windows,
	// the MSYS runtime splits the command line with its own quoting rules.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "complete.sh"), []byte(`gopass() { cat candidates; }
`+script+`
COMP_WORDS=(gopass "$CUR")
COMP_CWORD=1
_gopass_bash_autocomplete
quote=""
case "$CUR" in "'"*|'"'*) quote="${CUR:0:1}" ;; esac
for reply in "${COMPREPLY[@]}"; do
  eval "printf '%s\n' ${quote}${reply}${quote}"
done
`), 0o600))

	cmd := exec.Command(bash, "--norc", "--noprofile", "complete.sh")
	cmd.Env = append(os.Environ(), "CUR="+cur)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)

	return string(output), dir
}

// Recipient IDs and template names are printed as they are in the store,
// without bashEscape.
func TestBashCompletionUnescapedCandidates(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skipf("bash unavailable: %v", err)
	}

	shipped, err := os.ReadFile(filepath.Join("..", "..", "bash.completion"))
	require.NoError(t, err)

	var buf bytes.Buffer
	originalStdout := stdout
	stdout = &buf
	defer func() { stdout = originalStdout }()

	handler := miscHandler{base: &base{Name: "gopass"}}
	require.NoError(t, handler.CompletionBash(t.Context(), nil))
	want := string(shipped)
	if runtime.GOOS == "windows" {
		// A checkout can convert line endings, and gopass.exe gets a line of its own.
		want = strings.TrimSuffix(strings.ReplaceAll(want, "\r\n", "\n"), "\n") +
			"\ncomplete -F _gopass_bash_autocomplete gopass.exe\n"
	}
	assert.Equal(t, want, buf.String(), "bash.completion is not the output of `gopass completion bash`")

	names := []string{
		"0xDEADBEEF",
		"$(touch marker)",
		"a`touch marker`",
		"a`touch${IFS}marker`/sub",
		"a$(touch marker)/.pass-template",
		"${marker:=x}",
		"a;touch marker",
	}

	for _, tc := range []struct {
		name   string
		script string
	}{
		{name: "generated", script: buf.String()},
		{name: "shipped", script: string(shipped)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, dir := runBashCompletion(t, bash, tc.script, strings.Join(names, "\n")+"\n", "")
			// The script reads "token:description" lines.
			want := strings.Replace(strings.Join(names, "\n"), "${marker:=x}", "${marker", 1)
			assert.Equal(t, want+"\n", output)
			assert.NoFileExists(t, filepath.Join(dir, "marker"))
		})
	}
}

func TestCompletable(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   []string
		want []string
	}{
		{name: "plain names", in: []string{"foo", "web/a b"}, want: []string{"foo", "web/a b"}},
		{name: "escape sequence", in: []string{"foo", "a\x1b[2Jb"}, want: []string{"foo"}},
		{name: "line breaks", in: []string{"a\nb", "a\rb", "bar"}, want: []string{"bar"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, completable(tc.in))
		})
	}
}
