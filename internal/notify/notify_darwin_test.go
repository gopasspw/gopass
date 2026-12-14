package notify

import (
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/require"
)

// to test cmd.exec correctly we use the same functionality as go itself see exec_test.go.
func TestDarwinNotify(t *testing.T) {
	ctx := config.NewContextInMemory()
	t.Setenv("GOPASS_NO_NOTIFY", "true")
	require.NoError(t, Notify(ctx, "foo", "bar"))
}

func TestLegacyNotification(t *testing.T) {
	ctx := config.NewContextInMemory()
	// override execCommand with mock
	execCommand = mockExecCommand
	defer func() {
		execCommand = exec.Command
	}()

	err := Notify(ctx, "foo", "bar")
	require.NoError(t, err)
}

func TestLegacyTerminalNotifierNotification(t *testing.T) {
	ctx := config.NewContextInMemory()
	// override execCommand with mock
	execCommand = mockExecCommand
	execLookPath = mockExecLookPathTerminalNotifier
	defer func() {
		execCommand = exec.Command
		execLookPath = exec.LookPath
	}()

	err := Notify(ctx, "foo", "bar")
	require.NoError(t, err)
}

func TestNoExecutableFound(t *testing.T) {
	ctx := config.NewContextInMemory()
	// override execCommand with mock
	execCommand = mockExecCommand
	execLookPath = mockExecLookPath
	defer func() {
		execCommand = exec.Command
		execLookPath = exec.LookPath
	}()

	err := Notify(ctx, "foo", "bar")
	require.Error(t, err)
}

func TestOsaNotificationArgs(t *testing.T) {
	t.Setenv("GOPASS_NO_NOTIFY", "")

	ctx := config.NewContextInMemory()

	var gotCmd string
	var gotArgs []string
	execCommand = func(command string, args ...string) *exec.Cmd {
		gotCmd = command
		gotArgs = append([]string(nil), args...)

		return mockExecCommand(command, args...)
	}
	execLookPath = mockExecLookPathTerminalNotifier
	defer func() {
		execCommand = exec.Command
		execLookPath = exec.LookPath
	}()

	for _, tc := range []struct {
		name string
		subj string
		msg  string
	}{
		{
			name: "plain",
			subj: "gopass - clipboard",
			msg:  "copied secret",
		},
		{
			name: "quotes-and-special-chars",
			subj: `gopass - "title"`,
			msg:  `copied "foo" & (bar) \ baz`,
		},
		{
			name: "leading-dash",
			subj: "-title",
			msg:  "-e message",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotCmd = ""
			gotArgs = nil

			require.NoError(t, Notify(ctx, tc.subj, tc.msg))
			require.Equal(t, osascript, gotCmd)
			require.Equal(t, []string{
				"-e", "on run argv",
				"-e", "display notification (item 1 of argv) with title (item 2 of argv)",
				"-e", "end run",
				"--", tc.msg, tc.subj,
			}, gotArgs)
		})
	}
}

func TestTerminalNotifierLeadingDashAndEmptyIcon(t *testing.T) {
	t.Setenv("GOPASS_NO_NOTIFY", "")

	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "notify.disable-icon", "true"))
	ctx := cfg.WithConfig(t.Context())

	var (
		gotCmd  string
		gotArgs []string
	)
	execCommand = func(command string, args ...string) *exec.Cmd {
		gotCmd = command
		gotArgs = append([]string(nil), args...)

		return mockExecCommand(command, args...)
	}
	execLookPath = func(command string) (string, error) {
		return "/usr/local/bin/" + command, nil
	}
	defer func() {
		execCommand = exec.Command
		execLookPath = exec.LookPath
	}()

	require.NoError(t, Notify(ctx, "-subj", "-execute /bin/sh"))
	require.Equal(t, terminalNotifier, gotCmd)
	require.Equal(t, []string{
		"-title", "Gopass",
		"-message", `\-execute /bin/sh`,
		"-subtitle", `\-subj`,
	}, gotArgs)
}

func mockExecLookPath(_ string) (string, error) {
	return "", fmt.Errorf("no binary found")
}

func mockExecLookPathTerminalNotifier(command string) (string, error) {
	if command == terminalNotifier {
		return "", fmt.Errorf("no binary found")
	}

	return "", nil
}

func mockExecCommand(command string, args ...string) *exec.Cmd {
	cs := make([]string, 0, 3+len(args))
	cs = append(cs, "-test.run=TestHelperProcess", "--", command)
	cs = append(cs, args...)
	cmd := exec.Command(os.Args[0], cs...)
	cmd.Env = []string{"GO_WANT_HELPER_PROCESS=1"}

	return cmd
}
