package pwgen

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/pwgen"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func TestPwgen(t *testing.T) {
	u := gptest.NewUnitTester(t)
	assert.NotNil(t, u)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	defer func() {
		out.Stdout = os.Stdout
	}()

	require.NoError(t, Pwgen(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"one-per-line": "true"}, "24", "1")))
	assert.GreaterOrEqual(t, len(buf.Bytes()), 24, buf.String())
}

// TestPwgenMemorable exercises the --memorable generator path: dispatch,
// --symbols, --memorable-capitalize (which implies --memorable), the password
// count, --memorable taking precedence over --xkcd, and the --no-numerals
// incompatibility guard.
func TestPwgenMemorable(t *testing.T) {
	u := gptest.NewUnitTester(t)
	assert.NotNil(t, u)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	defer func() {
		out.Stdout = os.Stdout
	}()

	tt := []struct {
		name    string
		flags   map[string]string
		args    []string
		wantErr bool
		check   func(out string) bool
	}{
		{
			name:  "happy",
			flags: map[string]string{"memorable": "true"},
			args:  []string{"24", "1"},
			// memorable treats length as a minimum, so output is >= length.
			check: func(out string) bool { return len(out) >= 24 },
		},
		{
			name:  "symbols",
			flags: map[string]string{"memorable": "true", "symbols": "true"},
			args:  []string{"24", "1"},
			check: func(out string) bool { return strings.ContainsAny(out, pwgen.Syms) },
		},
		{
			flags: map[string]string{"memorable-capitalize": "true"},
			args:  []string{"24", "1"},
			// capitals=true guarantees at least one uppercased word.
			name:  "capitalize implies memorable",
			check: func(out string) bool { return hasUppercase(out) },
		},
		{
			name:  "count",
			flags: map[string]string{"memorable": "true"},
			args:  []string{"12", "5"},
			check: func(out string) bool { return strings.Count(out, "\n") == 5 },
		},
		{
			name:    "memorable and xkcd mutually exclusive",
			flags:   map[string]string{"memorable": "true", "xkcd": "true"},
			args:    []string{"24", "1"},
			wantErr: true,
		},
		{
			name:    "no-numerals incompatible",
			flags:   map[string]string{"memorable": "true", "no-numerals": "true"},
			args:    []string{"24", "1"},
			wantErr: true,
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			buf.Reset()
			err := Pwgen(ctx, gptest.CliCtxWithFlags(ctx, t, tc.flags, tc.args...))
			if tc.wantErr {
				require.Error(t, err, "expected an error")

				return
			}

			require.NoError(t, err)

			if tc.check != nil {
				assert.True(t, tc.check(buf.String()), "%s: %s", tc.name, buf.String())
			}
		})
	}
}

// TestPwgenMemorableConfig verifies the pwgen.memorable-capitalize config key
// drives capitalization and that the --memorable-capitalize flag overrides it.
func TestPwgenMemorableConfig(t *testing.T) {
	u := gptest.NewUnitTester(t)
	assert.NotNil(t, u)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	cfg, _ := config.FromContext(ctx)
	require.NoError(t, cfg.SetEnv("pwgen.memorable-capitalize", "true"))

	buf := &bytes.Buffer{}
	out.Stdout = buf
	defer func() {
		out.Stdout = os.Stdout
	}()

	// config on => capitals.
	require.NoError(t, Pwgen(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"memorable": "true"}, "24", "1")))
	assert.True(t, hasUppercase(buf.String()), buf.String())

	// flag overrides config off => no capitals.
	buf.Reset()
	require.NoError(t, Pwgen(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"memorable": "true", "memorable-capitalize": "false"}, "24", "1")))
	assert.False(t, hasUppercase(buf.String()), buf.String())

	// --no-capitalize overrides config on => no capitals.
	buf.Reset()
	require.NoError(t, Pwgen(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"memorable": "true", "no-capitalize": "true"}, "24", "1")))
	assert.False(t, hasUppercase(buf.String()), buf.String())
}

// TestMemorableFlagsRegistered checks the flags are actually registered on the
// pwgen command with their aliases. CliCtxWithFlags fabricates flags by name and
// does not use GetCommands(), so without this test a missing flag or alias would
// go unnoticed by the behavior tests above.
func TestMemorableFlagsRegistered(t *testing.T) {
	cmds := GetCommands()
	require.Len(t, cmds, 1)

	memorable := boolFlag(t, cmds[0].Flags, "memorable")
	require.NotNil(t, memorable)
	assert.Contains(t, memorable.Aliases, "m")
	assert.NotEmpty(t, memorable.Usage)

	memCap := boolFlag(t, cmds[0].Flags, "memorable-capitalize")
	require.NotNil(t, memCap)
	assert.Contains(t, memCap.Aliases, "mc")
	assert.NotEmpty(t, memCap.Usage)
}

func boolFlag(t *testing.T, flags []cli.Flag, name string) *cli.BoolFlag {
	t.Helper()

	for _, f := range flags {
		if bf, ok := f.(*cli.BoolFlag); ok && bf.Name == name {
			return bf
		}
	}

	return nil
}

func hasUppercase(s string) bool {
	return strings.ContainsAny(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
}

func TestNumPerLine(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cols   int
		pwLen  int
		expect int
	}{
		{"zero cols", 0, 8, 1},
		{"narrow cols", 10, 8, 1},
		{"wide cols", 80, 8, 8},
		{"very long password", 80, 256, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			getTermSize = func() (int, int, error) {
				return tc.cols, 0, nil
			}
			assert.Equal(t, tc.expect, numPerLine(tc.pwLen))
		})
	}
}

func TestPwgenDebugLogNoSecretLeak(t *testing.T) {
	u := gptest.NewUnitTester(t)
	assert.NotNil(t, u)

	logFile := filepath.Join(t.TempDir(), "pwgen-debug.log")
	t.Cleanup(func() {
		debug.Reinit()
	})
	t.Setenv("GOPASS_DEBUG_LOG", logFile)
	t.Setenv("GOPASS_DEBUG_LOG_SECRETS", "0")
	t.Setenv("GOPASS_DEBUG_VERBOSE", "3")
	require.True(t, debug.Reinit())

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	buf := &bytes.Buffer{}
	origStdout := out.Stdout
	out.Stdout = buf
	t.Cleanup(func() {
		out.Stdout = origStdout
	})

	generated := make([]string, 0, 3)

	// Standard cryptic pwgen
	buf.Reset()
	require.NoError(t, Pwgen(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"one-per-line": "true"}, "24", "1")))
	pw1 := strings.TrimSpace(buf.String())
	require.Len(t, pw1, 24)
	generated = append(generated, pw1)

	// Memorable pwgen
	buf.Reset()
	require.NoError(t, Pwgen(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"memorable": "true"}, "20", "1")))
	pw2 := strings.TrimSpace(buf.String())
	require.GreaterOrEqual(t, len(pw2), 20)
	generated = append(generated, pw2)

	// XKCD pwgen (also verify --xkcd-sep implies --xkcd and uses default 4 words, not 12).
	// Use "_" rather than "-" because the EFF wordlist includes hyphenated words (e.g. "drop-down").
	buf.Reset()
	require.NoError(t, Pwgen(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"xkcd-sep": "_"}, "", "1")))
	pw3 := strings.TrimSpace(buf.String())
	require.Len(t, strings.Split(pw3, "_"), 4, "expected default 4-word xkcd password, got %q", pw3)
	generated = append(generated, pw3)

	logBytes, err := os.ReadFile(logFile)
	require.NoError(t, err)
	logStr := string(logBytes)

	for _, pw := range generated {
		assert.NotContains(t, logStr, pw, "debug log leaked generated password")
	}
}

// TestPwgenIgnoresStoreConfig verifies that standalone gopass pwgen never reads
// settings from any per-store config (neither downgrading nor raising lengths,
// nor altering separators/capitalization/numbers/memorable options).
func TestPwgenIgnoresStoreConfig(t *testing.T) {
	t.Run("xkcd length ignores root store config", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			userLen   string
			storeLen  string
			args      []string
			wantWords int
		}{
			{
				name:      "user 8 store 1 keeps user 8",
				userLen:   "8",
				storeLen:  "1",
				args:      []string{"", "1"},
				wantWords: 8,
			},
			{
				name:      "user 8 store 9 keeps user 8",
				userLen:   "8",
				storeLen:  "9",
				args:      []string{"", "1"},
				wantWords: 8,
			},
			{
				name:      "user unset store 1 uses default 4",
				storeLen:  "1",
				args:      []string{"", "1"},
				wantWords: config.DefaultXKCDLength,
			},
			{
				name:      "user unset store 9 uses default 4",
				storeLen:  "9",
				args:      []string{"", "1"},
				wantWords: config.DefaultXKCDLength,
			},
			{
				name:      "explicit positional length overrides user and store",
				userLen:   "8",
				storeLen:  "1",
				args:      []string{"6", "1"},
				wantWords: 6,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				td := t.TempDir()
				t.Setenv("GOPASS_HOMEDIR", td)
				t.Setenv("GOPASS_CONFIG_NOSYSTEM", "true")

				rootDir := filepath.Join(td, "root-store")
				require.NoError(t, os.MkdirAll(rootDir, 0o700))

				cfg := config.New()
				require.NoError(t, cfg.SetPath(rootDir))
				if tc.userLen != "" {
					require.NoError(t, cfg.Set("", "pwgen.xkcd-len", tc.userLen))
				}
				if tc.storeLen != "" {
					require.NoError(t, os.WriteFile(
						filepath.Join(rootDir, "config"),
						[]byte("[pwgen]\n\txkcd-len = "+tc.storeLen+"\n"),
						0o600,
					))
				}

				reloaded := config.New()
				buf := &bytes.Buffer{}
				ctx := out.WithWriter(reloaded.WithConfig(t.Context()), buf, buf)
				ctx = ctxutil.WithAlwaysYes(ctx, true)

				require.NoError(t, Pwgen(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"xkcd-sep": "_"}, tc.args...)))
				pw := strings.TrimSpace(buf.String())
				assert.Len(t, strings.Split(pw, "_"), tc.wantWords, "got %q", pw)
			})
		}
	})

	t.Run("all pwgen settings ignore root store config", func(t *testing.T) {
		td := t.TempDir()
		t.Setenv("GOPASS_HOMEDIR", td)
		t.Setenv("GOPASS_CONFIG_NOSYSTEM", "true")

		rootDir := filepath.Join(td, "root-store")
		require.NoError(t, os.MkdirAll(rootDir, 0o700))

		cfg := config.New()
		require.NoError(t, cfg.SetPath(rootDir))
		// Set a non-empty user separator so default capitalization stays false
		// (empty separator auto-capitalizes in xkcdgen).
		require.NoError(t, cfg.Set("", "pwgen.xkcd-sep", "_"))
		require.NoError(t, os.WriteFile(
			filepath.Join(rootDir, "config"),
			[]byte("[pwgen]\n\txkcd-len = 1\n\txkcd-sep = |\n\txkcd-capitalize = true\n\txkcd-numbers = true\n\tmemorable-capitalize = true\n"),
			0o600,
		))

		reloaded := config.New()
		buf := &bytes.Buffer{}
		ctx := out.WithWriter(reloaded.WithConfig(t.Context()), buf, buf)
		ctx = ctxutil.WithAlwaysYes(ctx, true)

		require.NoError(t, Pwgen(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"xkcd": "true"}, "", "1")))
		pw := strings.TrimSpace(buf.String())
		assert.NotContains(t, pw, "|")
		assert.Len(t, strings.Split(pw, "_"), config.DefaultXKCDLength, "got %q", pw)
		assert.False(t, hasUppercase(pw), "store xkcd-capitalize must be ignored, got %q", pw)
		assert.False(t, strings.ContainsAny(pw, "0123456789"), "store xkcd-numbers must be ignored, got %q", pw)

		buf.Reset()
		require.NoError(t, Pwgen(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"memorable": "true"}, "24", "1")))
		memPw := strings.TrimSpace(buf.String())
		assert.False(t, hasUppercase(memPw), "store memorable-capitalize must be ignored, got %q", memPw)
	})
}
