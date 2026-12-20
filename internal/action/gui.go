package action

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/urfave/cli/v3"
)

const (
	guiBinaryName = "gopass-gui"
	guiInstallURL = "https://github.com/gopasspw/gopass-gui"
	maxGUIArgs    = 64
	maxGUIArgLen  = 4096
)

// GUI locates the companion gopass-gui binary on PATH and executes it with an
// explicit, validated argument slice. This keeps gopass 100% CGO_ENABLED=0
// with zero GUI toolkit dependencies.
func (s *guiHandler) GUI(ctx context.Context, cmd *cli.Command) error {
	lookPath := s.lookPathFn
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	runCmd := s.runCmdFn
	if runCmd == nil {
		runCmd = runGUICommand
	}

	args, err := buildGUIArgs(cmd.Bool("quick"), cmd.Args().Slice())
	if err != nil {
		return exit.Error(exit.Usage, err, "invalid gopass gui argument: %s", err)
	}

	binPath, err := lookPath(guiBinaryName)
	if err != nil {
		return exit.Error(
			exit.NotFound,
			err,
			"%s binary not found in PATH. Install gopass-gui from %s and ensure it is available on your PATH.",
			guiBinaryName,
			guiInstallURL,
		)
	}

	debug.Log("launching %s with %d argument(s)", binPath, len(args))

	env := sanitizeGUIEnv(os.Environ())
	if err := runCmd(ctx, binPath, args, env); err != nil {
		return exit.Error(exit.Unknown, err, "failed to run %s: %s", guiBinaryName, err)
	}

	return nil
}

// buildGUIArgs validates forwarded arguments and constructs the explicit
// argument slice passed to gopass-gui.
func buildGUIArgs(quick bool, forwarded []string) ([]string, error) {
	if len(forwarded) > maxGUIArgs {
		return nil, fmt.Errorf("too many arguments (%d > %d)", len(forwarded), maxGUIArgs)
	}

	args := make([]string, 0, len(forwarded)+1)
	if quick && !slices.Contains(forwarded, "--quick") {
		args = append(args, "--quick")
	}

	for i, arg := range forwarded {
		if err := validateGUIArg(arg); err != nil {
			return nil, fmt.Errorf("argument %d: %w", i+1, err)
		}
		args = append(args, arg)
	}

	return args, nil
}

func validateGUIArg(arg string) error {
	if arg == "" {
		return fmt.Errorf("argument must not be empty")
	}
	if len(arg) > maxGUIArgLen {
		return fmt.Errorf("argument exceeds maximum length of %d bytes", maxGUIArgLen)
	}
	if !utf8.ValidString(arg) {
		return fmt.Errorf("argument is not valid UTF-8")
	}
	for _, r := range arg {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
			return fmt.Errorf("argument contains forbidden control or bidi characters")
		}
	}

	return nil
}

// sanitizeGUIEnv strips secret-bearing environment variables before spawning
// the companion gopass-gui process.
func sanitizeGUIEnv(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch strings.ToUpper(key) {
		case "GOPASS_AGE_PASSWORD", "GOPASS_DEBUG_LOG_SECRETS":
			continue
		}
		filtered = append(filtered, entry)
	}

	return filtered
}

func runGUICommand(ctx context.Context, bin string, args, env []string) error {
	stdoutW, stderrW := out.Writer(ctx)
	c := exec.CommandContext(ctx, bin, args...)
	c.Env = env
	c.Stdin = stdin
	c.Stdout = stdoutW
	c.Stderr = stderrW

	return c.Run()
}
