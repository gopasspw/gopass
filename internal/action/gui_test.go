package action

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGUICommandRegistration(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithInteractive(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)

	cmd := findCommand(act.GetCommands(), "gui")
	require.NotNil(t, cmd)
	assert.NotEmpty(t, cmd.Usage)
	assert.NotEmpty(t, cmd.Description)
	assert.Nil(t, cmd.Before, "gopass gui should not require an initialized store before launching")
}

func TestGUINotFound(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithInteractive(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)

	act.guiH.lookPathFn = func(file string) (string, error) {
		assert.Equal(t, guiBinaryName, file)

		return "", exec.ErrNotFound
	}
	act.guiH.runCmdFn = func(context.Context, string, []string, []string) error {
		t.Fatal("runCmdFn must not be called when binary is missing")

		return nil
	}

	err = act.GUI(ctx, gptest.CliCtx(ctx, t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "gopass-gui")
	assert.Contains(t, err.Error(), guiInstallURL)
}

func TestGUIQuickAndForwardedArgs(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithInteractive(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)

	tests := []struct {
		name     string
		flags    map[string]string
		args     []string
		wantArgs []string
	}{
		{
			name:     "no flags or args",
			flags:    nil,
			args:     nil,
			wantArgs: nil,
		},
		{
			name:     "quick flag only",
			flags:    map[string]string{"quick": "true"},
			args:     nil,
			wantArgs: []string{"--quick"},
		},
		{
			name:     "quick plus forwarded args",
			flags:    map[string]string{"quick": "true"},
			args:     []string{"--", "--store", "work"},
			wantArgs: []string{"--quick", "--store", "work"},
		},
		{
			name:     "deduplicate quick flag",
			flags:    map[string]string{"quick": "true"},
			args:     []string{"--", "--quick", "--tray"},
			wantArgs: []string{"--quick", "--tray"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotBin string
			var gotArgs []string

			act.guiH.lookPathFn = func(file string) (string, error) {
				assert.Equal(t, guiBinaryName, file)

				return "/usr/local/bin/gopass-gui", nil
			}
			act.guiH.runCmdFn = func(_ context.Context, bin string, args, _ []string) error {
				gotBin = bin
				gotArgs = append([]string(nil), args...)

				return nil
			}

			cliCmd := gptest.CliCtx(ctx, t, tc.args...)
			if len(tc.flags) > 0 {
				cliCmd = gptest.CliCtxWithFlags(ctx, t, tc.flags, tc.args...)
			}

			require.NoError(t, act.GUI(ctx, cliCmd))
			assert.Equal(t, "/usr/local/bin/gopass-gui", gotBin)
			assert.Equal(t, tc.wantArgs, gotArgs)
		})
	}
}

func TestGUIRejectsUnsafeArgs(t *testing.T) {
	t.Parallel()

	badCases := []struct {
		name string
		args []string
	}{
		{name: "empty arg", args: []string{""}},
		{name: "nul byte", args: []string{"--store\x00evil"}},
		{name: "ansi escape", args: []string{"\x1b[31mred"}},
		{name: "newline injection", args: []string{"--store\nwork"}},
		{name: "bidi override", args: []string{"work\u202eevil"}},
		{name: "oversized arg", args: []string{strings.Repeat("a", maxGUIArgLen+1)}},
		{name: "too many args", args: make([]string, maxGUIArgs+1)},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if tc.name == "too many args" {
				for i := range tc.args {
					tc.args[i] = "x"
				}
			}
			_, err := buildGUIArgs(false, tc.args)
			require.Error(t, err)
		})
	}
}

func TestGUISanitizesEnv(t *testing.T) {
	t.Parallel()

	in := []string{
		"PATH=/usr/bin:/bin",
		"GOPASS_HOMEDIR=/tmp/home",
		"GOPASS_AGE_PASSWORD=super-secret-pass",
		"gopass_age_password=lower-secret",
		"GOPASS_DEBUG_LOG_SECRETS=true",
		"DISPLAY=:0",
	}

	got := sanitizeGUIEnv(in)
	assert.Contains(t, got, "PATH=/usr/bin:/bin")
	assert.Contains(t, got, "GOPASS_HOMEDIR=/tmp/home")
	assert.Contains(t, got, "DISPLAY=:0")
	for _, entry := range got {
		assert.NotContains(t, entry, "super-secret-pass")
		assert.NotContains(t, entry, "lower-secret")
		assert.NotContains(t, strings.ToUpper(entry), "GOPASS_AGE_PASSWORD=")
		assert.NotContains(t, strings.ToUpper(entry), "GOPASS_DEBUG_LOG_SECRETS=")
	}
}

func TestGUISubprocessFailure(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithInteractive(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)

	act.guiH.lookPathFn = func(string) (string, error) {
		return "/usr/local/bin/gopass-gui", nil
	}
	act.guiH.runCmdFn = func(context.Context, string, []string, []string) error {
		return errors.New("display unavailable")
	}

	err = act.GUI(ctx, gptest.CliCtx(ctx, t))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "display unavailable")
}
