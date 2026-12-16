package action

import (
	"bytes"
	"context"
	"os"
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

func TestREPL(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	color.NoColor = true
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
		stdout = os.Stdout
	}()

	t.Run("non-interactive rejected", func(t *testing.T) {
		err := act.REPL(ctx, gptest.CliCtx(ctx, t))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "interactive terminal required")
	})

	t.Run("non-terminal rejected", func(t *testing.T) {
		nonTerm := ctxutil.WithInteractive(ctxutil.WithTerminal(ctx, false), true)
		err := act.REPL(nonTerm, gptest.CliCtx(nonTerm, t))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "interactive terminal required")
	})

	t.Run("recursive REPL rejected", func(t *testing.T) {
		inREPL := ctxutil.WithInREPL(ctxutil.WithInteractive(ctxutil.WithTerminal(ctx, true), true), true)
		err := act.REPL(inREPL, gptest.CliCtx(inREPL, t))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "already running inside REPL")
	})
}

func TestREPLFlagIsolationAndSafety(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, true)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	color.NoColor = true
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
		stdout = os.Stdout
	}()

	t.Run("show -c does not leak clip flag to next command", func(t *testing.T) {
		var observedClip []bool
		var observedStoreIsSet []bool

		act.SetREPLAppBuilder(func() *cli.Command {
			return &cli.Command{
				Name:                   "gopass",
				UseShortOptionHandling: true,
				Flags:                  ShowFlags(),
				Commands: []*cli.Command{
					{
						Name:  "show",
						Flags: ShowFlags(),
						Action: func(_ context.Context, cmd *cli.Command) error {
							oi, _ := cmd.Value("clip").(*OptionalInt)
							observedClip = append(observedClip, oi != nil && oi.IsPresent)

							return nil
						},
					},
					{
						Name: "rec",
						Flags: []cli.Flag{
							&cli.StringFlag{Name: "store"},
						},
						Action: func(_ context.Context, cmd *cli.Command) error {
							observedStoreIsSet = append(observedStoreIsSet, cmd.IsSet("store"))

							return nil
						},
					},
					{
						Name: "boom",
						Action: func(_ context.Context, _ *cli.Command) error {
							panic("boom")
						},
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return act.REPL(ctx, cmd)
				},
			}
		})

		require.NoError(t, act.misc.execREPLCommand(ctx, nil, []string{"show", "-c", "a"}))
		require.NoError(t, act.misc.execREPLCommand(ctx, nil, []string{"show", "b"}))
		assert.Equal(t, []bool{true, false}, observedClip, "clip flag must not persist across REPL commands")

		require.NoError(t, act.misc.execREPLCommand(ctx, nil, []string{"rec", "--store", "sub"}))
		require.NoError(t, act.misc.execREPLCommand(ctx, nil, []string{"rec"}))
		assert.Equal(t, []bool{true, false}, observedStoreIsSet, "IsSet(store) must not persist across REPL commands")

		err := act.misc.execREPLCommand(ctx, nil, []string{"--yes"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "already running inside REPL")

		assert.NotPanics(t, func() {
			err := act.misc.execREPLCommand(ctx, nil, []string{"boom"})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "command panicked")
		})
	})
}

func TestEscapeEntry(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "no special chars",
			input:    "simple",
			expected: "simple",
		},
		{
			name:     "spaces",
			input:    "this is a test",
			expected: `this\ is\ a\ test`,
		},
		{
			name:     "backslash",
			input:    `back\slash`,
			expected: `back\\slash`,
		},
		{
			name:     "single quotes",
			input:    "it's",
			expected: `it\'s`,
		},
		{
			name:     "double quotes",
			input:    `say "hello"`,
			expected: `say\ \"hello\"`,
		},
		{
			name:     "path separators preserved",
			input:    "folder/my entry",
			expected: `folder/my\ entry`,
		},
		{
			name:     "special chars",
			input:    "a<>&;#|*?()",
			expected: `a\<\>\&\;\#\|\*\?\(\)`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := escapeEntry(tc.input)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func TestUnescapeEntry(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "no escapes",
			input:    "simple",
			expected: "simple",
		},
		{
			name:     "escaped spaces",
			input:    `this\ is\ a\ test`,
			expected: "this is a test",
		},
		{
			name:     "escaped backslash",
			input:    `back\\slash`,
			expected: `back\slash`,
		},
		{
			name:     "roundtrip",
			input:    escapeEntry("hello world"),
			expected: "hello world",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := unescapeEntry(tc.input)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func TestNewGopassCompleter(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	color.NoColor = true
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
		stdout = os.Stdout
	}()

	gc := act.newGopassCompleter(ctx, gptest.CliCtx(ctx, t))
	require.NotNil(t, gc)
	assert.NotEmpty(t, gc.entries)
}

func TestGopassCompleterDo(t *testing.T) {
	gc := &gopassCompleter{
		cmdSpecs: map[string]completionSpec{
			"show":   completeEntries,
			"cat":    completeEntries,
			"config": completeConfig,
		},
		subCmds:    map[string][]string{},
		entries:    []string{"foo", "bar", "this is just a test", "folder/my entry"},
		configKeys: []string{"autosync", "autopush"},
		commands:   []string{"cat", "config", "show"},
	}

	t.Run("complete command", func(t *testing.T) {
		line := []rune("sh")
		matches, length := gc.Do(line, len(line))
		require.Len(t, matches, 1)
		assert.Equal(t, "ow ", string(matches[0]))
		assert.Equal(t, 2, length)
	})

	t.Run("complete entry without spaces", func(t *testing.T) {
		line := []rune("show fo")
		matches, length := gc.Do(line, len(line))
		require.NotEmpty(t, matches)
		assert.GreaterOrEqual(t, len(matches), 1)
		assert.Equal(t, 2, length)
	})

	t.Run("complete entry with spaces", func(t *testing.T) {
		line := []rune(`show this`)
		matches, length := gc.Do(line, len(line))
		require.Len(t, matches, 1)
		assert.Equal(t, `\ is\ just\ a\ test `, string(matches[0]))
		assert.Equal(t, 4, length)
	})

	t.Run("complete entry with partial escaped space", func(t *testing.T) {
		line := []rune(`show this\ is`)
		matches, length := gc.Do(line, len(line))
		require.Len(t, matches, 1)
		assert.Equal(t, `\ just\ a\ test `, string(matches[0]))
		assert.Equal(t, len([]rune(`this\ is`)), length)
	})

	t.Run("complete config keys", func(t *testing.T) {
		line := []rune("config auto")
		matches, length := gc.Do(line, len(line))
		require.Len(t, matches, 2)
		assert.Equal(t, 4, length)
	})

	t.Run("complete with flags present", func(t *testing.T) {
		line := []rune("show -c fo")
		matches, length := gc.Do(line, len(line))
		require.NotEmpty(t, matches)
		assert.Equal(t, 2, length)
	})

	t.Run("empty line completes commands", func(t *testing.T) {
		line := []rune("")
		matches, length := gc.Do(line, len(line))
		require.Len(t, matches, 3)
		assert.Equal(t, 0, length)
	})

	t.Run("command with trailing space shows all entries", func(t *testing.T) {
		line := []rune("show ")
		matches, length := gc.Do(line, len(line))
		require.Len(t, matches, 4)
		assert.Equal(t, 0, length)
	})
}

func TestGopassCompleterSkipsUnsafeNames(t *testing.T) {
	gc := &gopassCompleter{
		cmdSpecs: map[string]completionSpec{"delete": completeEntries},
		subCmds:  map[string][]string{},
		entries:  []string{"a\t--force\tother", "a\nb", "--force", "a-b", "a/-b"},
		commands: []string{"delete"},
	}

	for _, tc := range []struct {
		line string
		want []string
	}{
		{line: "delete a", want: []string{"-b ", "/-b "}},
		{line: "delete ", want: []string{"a-b ", "a/-b "}},
	} {
		matches, _ := gc.Do([]rune(tc.line), len(tc.line))

		var got []string
		for _, m := range matches {
			got = append(got, string(m))
		}
		assert.Equal(t, tc.want, got, "Do(%q)", tc.line)
	}
}
