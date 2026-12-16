// Package cui provides a simple command line user interface
// for gopass. It is used to interact with the user.
package cui

import (
	"context"
	"errors"
	"fmt"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/termio"
)

// GetSelection show a navigable multiple-choice list to the user
// and returns the selected entry along with the action.
func GetSelection(ctx context.Context, prompt string, choices []string) (string, int) {
	if ctxutil.IsAlwaysYes(ctx) || !ctxutil.IsInteractive(ctx) || len(choices) == 0 {
		return "impossible", 0
	}

	_, errW := out.Writer(ctx)
	for i, c := range choices {
		fmt.Fprint(errW, color.GreenString("[%  d]", i))
		fmt.Fprintf(errW, " %s\n", out.Untrusted(c))
	}
	fmt.Fprintln(errW)
	var i int
	for {
		var err error
		i, err = termio.AskForInt(ctx, prompt, 0)
		if err == nil && i >= 0 && i < len(choices) {
			break
		}
		if errors.Is(err, termio.ErrAborted) || ctx.Err() != nil {
			return "aborted", 0
		}
		if err != nil {
			fmt.Fprintln(errW, err.Error())
		} else {
			fmt.Fprintf(errW, "invalid selection %d (valid range: 0-%d)\n", i, len(choices)-1)
		}
	}
	fmt.Fprintln(errW, i)

	return "default", i
}
