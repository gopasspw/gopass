// Copyright 2021 The gopass Authors. All rights reserved.
// Use of this source code is governed by the MIT license,
// that can be found in the LICENSE file.

// Gopass implements the gopass command line tool.
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"runtime"
	rdebug "runtime/debug"
	"runtime/pprof"
	"sort"
	"strings"
	"time"

	"github.com/blang/semver/v4"
	"github.com/fatih/color"
	ap "github.com/gopasspw/gopass/internal/action"
	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/action/pwgen"
	_ "github.com/gopasspw/gopass/internal/backend/crypto"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	_ "github.com/gopasspw/gopass/internal/backend/storage"
	"github.com/gopasspw/gopass/internal/buildinfo"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/hook"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/queue"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/pkg/ageagent"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/protect"
	"github.com/gopasspw/gopass/pkg/termio"
	colorable "github.com/mattn/go-colorable"
	"github.com/mattn/go-isatty"
	"github.com/urfave/cli/v3"
)

const (
	name = "gopass"
)

// Version is the released version of gopass.
var version string

func main() {
	// important: execute the func now but the returned func only on defer!
	// Example: https://go.dev/play/p/8214zCX6hVq.
	defer writeCPUProfile()()

	if err := protect.Pledge("stdio rpath wpath cpath tty proc exec fattr unix"); err != nil {
		panic(err)
	}

	ctx := context.Background()

	// trap Ctrl+C, SIGTERM, and SIGHUP and call cancel on the context so
	// deferred cleanups (such as temporary secret files) run on termination.
	ctx, cancel := context.WithCancel(ctx)
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, shutdownSignals()...)

	defer func() {
		signal.Stop(sigChan)
		cancel()
	}()

	go func(ctx context.Context) {
		select {
		case <-sigChan:
			cancel()
		case <-ctx.Done():
		}
	}(ctx)

	sv := getVersion()

	// stash the version for internal packages (the ldflags variable lives
	// in package main and cannot be imported).
	buildinfo.Version = sv.String()

	debug.Log("gopass %s starting", sv.String())

	// run the app
	q := queue.New(ctx)
	ctx = queue.WithQueue(ctx, q)
	ctx, app := setupApp(ctx, sv)

	debug.Log("Args: %v", loggedArgs{app: app, args: os.Args})

	runErr := runApp(ctx, app)

	// process all pending queue items, even on failure: a command can have written a
	// secret before erroring, and its commit/push is queued at this point.
	_ = q.Close(ctx)

	writeMemProfile()

	if runErr != nil {
		log.Fatal(runErr)
	}

	debug.Log("gopass %s shutting down ...\n\n", sv.String())
}

// loggedArgs is the command line as written to the debug log. Positional
// arguments and flag values can hold a key or a passphrase, so the log gets
// them only with GOPASS_DEBUG_LOG_SECRETS.
type loggedArgs struct {
	app  *cli.Command
	args []string
}

func (l loggedArgs) String() string {
	return fmt.Sprint(l.args)
}

// SafeStr returns the program name, the subcommand names and the flag names.
func (l loggedArgs) SafeStr() string {
	if len(l.args) == 0 {
		return "[]"
	}

	kept := []string{l.args[0]}
	elided := 0
	cur := l.app

	for i, arg := range l.args[1:] {
		if arg == "--" {
			elided += len(l.args) - i - 2

			break
		}

		if len(arg) > 1 && arg[0] == '-' {
			flag, _, _ := strings.Cut(arg, "=")
			// A short flag can carry its value in the same word.
			if !strings.HasPrefix(flag, "--") {
				flag = flag[:2]
			}
			kept = append(kept, flag)

			continue
		}

		if sub := cur.Command(arg); sub != nil {
			kept = append(kept, arg)
			cur = sub

			continue
		}

		elided++
	}

	if elided > 0 {
		kept = append(kept, fmt.Sprintf("(%d elided)", elided))
	}

	return fmt.Sprint(kept)
}

func runApp(ctx context.Context, app *cli.Command) error {
	// recover from nil pointer panics in urfave/cli during shell completion.
	if isShellCompletion() {
		defer func() {
			recover() //nolint:errcheck
		}()
	}

	return app.Run(ctx, os.Args)
}

func isShellCompletion() bool {
	for _, arg := range os.Args {
		if arg == "--generate-shell-completion" {
			return true
		}
	}

	return false
}

//nolint:wrapcheck
func setupApp(ctx context.Context, sv semver.Version) (context.Context, *cli.Command) {
	// try to read config (if it exists)
	cfg := config.New()

	// set config values
	ctx = initContext(ctx, cfg)

	// initialize action handlers
	action, err := ap.New(cfg, sv)
	if err != nil {
		out.Errorf(ctx, "failed to initialize gopass: %s", err)
		os.Exit(exit.Unknown)
	}

	// set some action callbacks
	action.Store.SetImportFunc(termio.AskForKeyImport)

	ctx = leaf.WithFsckFunc(ctx, termio.AskForConfirmation)

	cli.VersionPrinter = makeVersionPrinter(os.Stdout, sv)

	buildApp := func() *cli.Command {
		app := &cli.Command{}

		app.Name = name
		app.Version = sv.String()
		app.Usage = "The standard unix password manager - rewritten in Go"
		app.UseShortOptionHandling = true
		app.EnableShellCompletion = true
		app.ShellComplete = func(ctx context.Context, cmd *cli.Command) {
			cli.DefaultAppComplete(ctx, cmd)
			action.Complete(ctx, cmd)
		}
		app.ErrWriter = errorWriter{
			out: colorable.NewColorableStderr(),
		}
		app.ExtraInfo = func() map[string]string { return nil }

		app.Flags = append(ap.ShowFlags(), &cli.BoolFlag{
			Name:  "exit-codes",
			Usage: "Print all exit codes and their meanings, then exit",
		})
		app.Before = func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
			if cmd.Bool("exit-codes") {
				exit.PrintExitCodes(cmd.Root().Writer)
				os.Exit(exit.OK)
			}

			return ctx, nil
		}
		app.Action = func(ctx context.Context, cmd *cli.Command) error {
			ctx, err := action.IsInitialized(ctx, cmd)
			if err != nil {
				return err
			}

			if cmd.Args().Present() {
				return action.Show(ctx, cmd)
			}

			if ctxutil.IsInREPL(ctx) {
				return exit.Error(exit.Usage, nil, "already running inside REPL; specify a subcommand or secret name")
			}

			if !ctxutil.IsTerminal(ctx) || !ctxutil.IsInteractive(ctx) {
				return exit.Error(exit.Usage, nil, "interactive terminal required for REPL; specify a subcommand or secret name")
			}

			return action.REPL(ctx, cmd)
		}

		app.Commands = getCommands(action, app)

		return app
	}

	action.SetREPLAppBuilder(buildApp)

	return ctx, buildApp()
}

func getCommands(action *ap.Action, app *cli.Command) []*cli.Command {
	extra := action.GetCommands()
	extra2 := pwgen.GetCommands()
	cmds := make([]*cli.Command, 0, 1+len(extra)+len(extra2))
	cmds = append(cmds, &cli.Command{
		Name:  "completion",
		Usage: "Bash and ZSH completion",
		Description: "" +
			"Source the output of this command with bash or zsh to get auto completion",
		Commands: []*cli.Command{{
			Name:   "bash",
			Usage:  "Source for auto completion in bash",
			Action: action.CompletionBash,
		}, {
			Name:  "zsh",
			Usage: "Source for auto completion in zsh",
			Action: func(ctx context.Context, cmd *cli.Command) error {
				return action.CompletionZSH(app) //nolint:wrapcheck
			},
		}, {
			Name:  "fish",
			Usage: "Source for auto completion in fish",
			Action: func(ctx context.Context, cmd *cli.Command) error {
				return action.CompletionFish(app) //nolint:wrapcheck
			},
		}, {
			Name:  "openbsdksh",
			Usage: "Source for auto completion in OpenBSD's ksh",
			Action: func(ctx context.Context, cmd *cli.Command) error {
				return action.CompletionOpenBSDKsh(app) //nolint:wrapcheck
			},
		}},
	})

	cmds = append(cmds, extra...)
	cmds = append(cmds, extra2...)
	sort.Slice(cmds, func(i, j int) bool { return cmds[i].Name < cmds[j].Name })

	for i, cmd := range cmds {
		cmds[i].Before = mkHookBeforeFn("core.pre-hook", cmd.Name, action.Store, cmd.Before)
		cmds[i].After = mkHookAfterFn("core.post-hook", cmd.Name, action.Store, cmd.After)
	}

	return cmds
}

type pathGetter interface {
	Path() string
}

func mkHookBeforeFn(hookName, cmdName string, s pathGetter, fn cli.BeforeFunc) cli.BeforeFunc {
	if fn == nil {
		return func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
			dir := config.String(ctx, "mounts.path")

			return ctx, hook.Invoke(ctx, hookName, dir, cmdName)
		}
	}

	return func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
		var err error
		ctx, err = fn(ctx, cmd)
		if err != nil {
			return ctx, err
		}

		return ctx, hook.Invoke(ctx, hookName, s.Path(), cmdName, cmd.Args().First())
	}
}

func mkHookAfterFn(hookName, cmdName string, s pathGetter, fn cli.AfterFunc) cli.AfterFunc {
	if fn == nil {
		return func(ctx context.Context, cmd *cli.Command) error {
			dir := config.String(ctx, "mounts.path")

			return hook.Invoke(ctx, hookName, dir, cmdName)
		}
	}

	return func(ctx context.Context, cmd *cli.Command) error {
		if err := fn(ctx, cmd); err != nil {
			return err
		}

		return hook.Invoke(ctx, hookName, s.Path(), cmdName, cmd.Args().First())
	}
}

func parseBuildInfo() (string, string, string) {
	bi, ok := rdebug.ReadBuildInfo()
	if !ok {
		return "HEAD", "", ""
	}

	var (
		commit string
		date   string
		dirty  string
	)

	for _, v := range bi.Settings {
		switch v.Key {
		case "vcs.revision":
			commit = v.Value[len(v.Value)-8:]
		case "vcs.time":
			if bt, err := time.Parse("2006-01-02T15:04:05Z", date); err == nil {
				date = bt.Format("2006-01-02 15:04:05")
			}
		case "vcs.modified":
			if v.Value == "true" {
				dirty = " (dirty)"
			}
		}
	}

	return commit, date, dirty
}

func makeVersionPrinter(out io.Writer, sv semver.Version) func(cmd *cli.Command) {
	return func(cmd *cli.Command) {
		commit, buildtime, dirty := parseBuildInfo()
		buildInfo := ""

		if commit != "" {
			buildInfo = commit + dirty
		}

		if buildtime != "" {
			if buildInfo != "" {
				buildInfo += " "
			}

			buildInfo += buildtime
		}

		if buildInfo != "" {
			buildInfo = "(" + buildInfo + ") "
		}

		fmt.Fprintf(
			out,
			"%s %s %s%s %s %s\n",
			name,
			sv.String(),
			buildInfo,
			runtime.Version(),
			runtime.GOOS,
			runtime.GOARCH,
		)
	}
}

type errorWriter struct {
	out io.Writer
}

func (e errorWriter) Write(p []byte) (int, error) {
	return e.out.Write([]byte("\n" + color.RedString("Error: %s", p))) //nolint:wrapcheck
}

func initContext(ctx context.Context, cfg *config.Config) context.Context {
	// initialize from config, may be overridden by env vars
	ctx = cfg.WithConfig(ctx)

	// Always trust by default. Only the user may turn it off, not a store.
	alwaysTrust := true
	if v := cfg.GetUser("gpg.always-trust"); v != "" {
		alwaysTrust = config.AsBool(v)
	}
	ctx = gpg.WithAlwaysTrust(ctx, alwaysTrust)

	// only emit color codes when stdout is a terminal
	if !isatty.IsTerminal(os.Stdout.Fd()) {
		color.NoColor = true
		ctx = ctxutil.WithTerminal(ctx, false)
		ctx = ctxutil.WithInteractive(ctx, false)
	}

	// reading from stdin?
	if info, err := os.Stdin.Stat(); err == nil && info.Mode()&os.ModeCharDevice == 0 {
		ctx = ctxutil.WithInteractive(ctx, false)
		ctx = ctxutil.WithStdin(ctx, true)
	}

	// enable following references based on the configuration
	ctx = ctxutil.WithFollowRef(ctx, config.AsBool(cfg.GetUser("core.follow-references")))

	// disable colored output on windows since cmd.exe doesn't support ANSI color
	// codes. Other terminal may do, but until we can figure that out better
	// disable this for all terms on this platform
	if sv := os.Getenv("NO_COLOR"); runtime.GOOS == "windows" || sv == "true" {
		color.NoColor = true
	} else {
		// on all other platforms we should be able to use color. Only set
		// this if it's in the config.
		if cfg.IsSet("core.nocolor") {
			color.NoColor = config.AsBool(cfg.Get("core.nocolor"))
		}
	}

	// using a passphrase for the age identity file or not?
	if pw, isSet := os.LookupEnv("GOPASS_AGE_PASSWORD"); isSet {
		debug.Log("using age passphrase from env variable GOPASS_AGE_PASSWORD")
		ctx = ctxutil.WithAgePassphrase(ctx, pw)
		_ = os.Unsetenv("GOPASS_AGE_PASSWORD")
	}

	// The standalone gopass binary owns the `age agent start` subcommand, so it
	// can auto-start the age agent by re-executing itself. Library embedders
	// register their own launcher via pkg/ageagent (or none) and get graceful
	// degradation instead of a fork bomb. See pkg/ageagent.
	ctx = ageagent.WithSelfLauncher(ctx)

	return ctx
}

func openProfileFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G703: user-configured profile path opened with O_EXCL|0600
}

func writeCPUProfile() func() {
	cp := os.Getenv("GOPASS_CPU_PROFILE")
	if cp == "" {
		return func() {}
	}

	f, err := openProfileFile(cp)
	if err != nil {
		log.Fatalf("could not create CPU profile at %q: %s", cp, err) //nolint:gosec // G706: %q escapes control chars in user-specified profile path
	}

	if err := pprof.StartCPUProfile(f); err != nil {
		log.Fatalf("could not start CPU profile: %s", err)
	}

	return func() {
		pprof.StopCPUProfile()

		_ = f.Close()

		debug.Log("wrote CPU profile to %s", cp)
	}
}

func writeMemProfile() {
	mp := os.Getenv("GOPASS_MEM_PROFILE")
	if mp == "" {
		return
	}

	f, err := openProfileFile(mp)
	if err != nil {
		log.Fatalf("could not write mem profile to %q: %s", mp, err) //nolint:gosec // G706: %q escapes control chars in user-specified profile path
	}

	defer func() {
		_ = f.Close()
	}()

	runtime.GC() // get up-to-date statistics

	if err := pprof.WriteHeapProfile(f); err != nil {
		log.Fatalf("could not write heap profile: %s", err)
	}

	debug.Log("wrote heap profile to %s", mp)
}
