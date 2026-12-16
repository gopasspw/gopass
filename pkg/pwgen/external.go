package pwgen

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	shellquote "github.com/kballard/go-shellquote"
)

const defaultExternalTimeout = 30 * time.Second

var (
	// ErrNoExternal is returned when no external generator is set.
	ErrNoExternal = fmt.Errorf("no external generator")
	// ErrNoCommand is returned when no command is set.
	ErrNoCommand = fmt.Errorf("no command")
	// ErrEmptyOutput is returned when the external generator outputs nothing.
	ErrEmptyOutput = fmt.Errorf("external generator returned empty output")
)

// GenerateExternal will invoke an external password generator,
// if set, and return its output.
// The external generator is configured via the GOPASS_EXTERNAL_PWGEN environment variable.
func GenerateExternal(pwlen int) (string, error) {
	return GenerateExternalContext(context.Background(), pwlen)
}

// GenerateExternalContext invokes the configured external password generator
// with context cancellation and a default timeout.
func GenerateExternalContext(ctx context.Context, pwlen int) (string, error) {
	c := os.Getenv("GOPASS_EXTERNAL_PWGEN")
	if c == "" {
		return "", ErrNoExternal
	}

	cmdArgs, err := shellquote.Split(c)
	if err != nil {
		return "", fmt.Errorf("failed to split %s: %w", c, err)
	}

	if len(cmdArgs) < 1 {
		return "", ErrNoCommand
	}

	exe, err := exec.LookPath(cmdArgs[0])
	if err != nil {
		return "", fmt.Errorf("failed to locate external generator %q: %w", cmdArgs[0], err)
	}

	args := []string{}
	if len(cmdArgs) > 1 {
		args = cmdArgs[1:]
	}

	args = append(args, strconv.Itoa(pwlen))

	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultExternalTimeout)
		defer cancel()
	}

	out, err := exec.CommandContext(ctx, exe, args...).Output() //nolint:gosec // G702: user-configured password generator resolved via LookPath without shell
	if err != nil {
		return "", fmt.Errorf("failed to execute %s %v: %w", exe, args, err)
	}

	pw := strings.TrimSpace(string(out))
	if pw == "" {
		return "", ErrEmptyOutput
	}

	return pw, nil
}
