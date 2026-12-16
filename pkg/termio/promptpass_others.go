//go:build !windows

package termio

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sync"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"golang.org/x/term"
)

// promptPass will prompt user's for a password by terminal.
func promptPass(ctx context.Context, prompt string) (string, error) {
	if !ctxutil.IsTerminal(ctx) {
		return AskForString(ctx, prompt, "")
	}

	return promptPassFD(ctx, prompt, int(os.Stdin.Fd()), term.GetState, term.Restore, term.ReadPassword)
}

func promptPassFD(
	ctx context.Context,
	prompt string,
	fd int,
	getState func(int) (*term.State, error),
	restore func(int, *term.State) error,
	readPassword func(int) ([]byte, error),
) (string, error) {
	// Make a copy of STDIN's state to restore afterward
	oldState, err := getState(fd)
	if err != nil {
		return "", fmt.Errorf("could not get state of terminal: %w", err)
	}

	defer func() {
		if err := restore(fd, oldState); err != nil {
			out.Errorf(ctx, "Failed to restore terminal: %s", err)
		}
	}()

	// Restore STDIN in the event of a signal interruption and always stop
	// signal delivery before returning so we never leak an os.Exit(1) handler.
	sigch := make(chan os.Signal, 1)
	signal.Notify(sigch, os.Interrupt)

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)

	go func() {
		defer wg.Done()

		select {
		case <-done:
			return
		case <-sigch:
			select {
			case <-done:
				return
			default:
			}

			if err := restore(fd, oldState); err != nil {
				out.Errorf(ctx, "Failed to restore terminal: %s", err)
			}

			os.Exit(1)
		}
	}()

	defer func() {
		signal.Stop(sigch)
		close(done)
		wg.Wait()
	}()

	fmt.Fprintf(Stderr, "%s: ", prompt)

	passBytes, err := readPassword(fd)
	defer clear(passBytes)

	fmt.Fprintln(Stderr, "")

	return string(passBytes), err
}
