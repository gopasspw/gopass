package action

import (
	"context"
	"os"
	"strings"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/tpl"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/urfave/cli/v3"
)

// secretGetter is the minimal store interface required by the template engine.
type secretGetter interface {
	Get(context.Context, string) (gopass.Secret, error)
}

// withinPaths reports whether name is one of the path prefixes or below one.
func withinPaths(prefixes []string, name string) bool {
	for _, prefix := range prefixes {
		prefix = strings.TrimRight(prefix, "/")
		if prefix == "" {
			continue
		}
		if name == prefix || strings.HasPrefix(name, prefix+"/") {
			return true
		}
	}

	return false
}

// Process is a command to process a template and replace secrets contained in it.
func (s *miscHandler) Process(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	file := cmd.Args().First()
	if file == "" {
		return exit.Error(exit.Usage, nil, "Usage: %s process <FILE>", s.Name)
	}

	allowPaths := cmd.StringSlice("allow-path")
	allowAll := cmd.Bool("allow-all")

	if len(allowPaths) == 0 && !allowAll {
		return exit.Error(exit.Usage, nil, "Refusing to process template without --allow-path or --allow-all. Pass --allow-path <prefix> to restrict secret access, or --allow-all for trusted templates.")
	}

	buf, err := os.ReadFile(file)
	if err != nil {
		return exit.Error(exit.IO, err, "Failed to read file: %s", file)
	}

	// Decide which store view the template engine may access.
	var st secretGetter
	if len(allowPaths) > 0 {
		st = s.Store.Restrict(func(_ context.Context, name string) bool {
			return withinPaths(allowPaths, name)
		})
	} else {
		out.Warningf(ctx, "Running with --allow-all: the template has unrestricted access to ALL secrets in the store. Only process templates from trusted sources.")
		st = s.Store
	}

	obuf, err := tpl.Execute(ctx, string(buf), file, nil, st)
	if err != nil {
		return exit.Error(exit.IO, err, "Failed to process file: %s", file)
	}

	out.Print(ctx, out.Secret(obuf))

	return nil
}
