package action

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
	"unicode"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/tempfile"
	"github.com/urfave/cli/v3"
)

// Env implements the env subcommand. It populates the environment of a subprocess with
// a set of environment variables corresponding to the secret subtree specified on the
// command line.
func (s *envHandler) Env(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	name := cmd.Args().First()
	args := cmd.Args().Tail()
	keepCase := cmd.Bool("keep-case")
	useStdin := cmd.Bool("stdin")
	useFile := cmd.Bool("file")
	useExec := cmd.Bool("exec")

	if len(args) == 0 {
		return exit.Error(exit.Usage, nil, "Missing subcommand to execute")
	}

	// At most one mode flag may be active at a time.
	modeCount := 0
	if useStdin {
		modeCount++
	}
	if useFile {
		modeCount++
	}
	if useExec {
		modeCount++
	}

	if modeCount > 1 {
		return exit.Error(exit.Usage, nil, "Only one of --stdin, --file or --exec may be specified")
	}

	if !s.Store.Exists(ctx, name) && !s.Store.IsDir(ctx, name) {
		return exit.Error(exit.NotFound, nil, "Secret %s not found", name)
	}

	keys, err := s.envKeys(ctx, name)
	if err != nil {
		return err
	}

	if useStdin {
		return s.envRunStdin(ctx, name, keys, args)
	}

	suffix := ""
	if useFile {
		suffix = "_FILE"
	}

	names, err := envNames(keys, keepCase, suffix, cmd.Bool("allow-reserved"))
	if err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}

	if useFile {
		return s.envRunFile(ctx, name, keys, names, args)
	}

	return s.envRunDefault(ctx, name, keys, names, args, useExec)
}

// reservedEnvNames change how a shell, the dynamic loader or a language runtime
// loads and runs code, so a store entry must not set them by accident.
var reservedEnvNames = map[string]bool{
	"PATH": true, "IFS": true, "ENV": true, "BASH_ENV": true, "SHELLOPTS": true, "BASHOPTS": true,
	"PS4": true, "PROMPT_COMMAND": true, "ZDOTDIR": true, "EDITOR": true, "VISUAL": true, "PAGER": true,
	"PYTHONPATH": true, "PYTHONHOME": true, "PYTHONSTARTUP": true,
	"PERL5LIB": true, "PERLLIB": true, "PERL5OPT": true, "PERL5DB": true,
	"RUBYLIB": true, "RUBYOPT": true, "NODE_OPTIONS": true, "NODE_PATH": true,
	"JAVA_TOOL_OPTIONS": true, "JDK_JAVA_OPTIONS": true, "_JAVA_OPTIONS": true, "CLASSPATH": true,
	"GIT_SSH": true, "GIT_SSH_COMMAND": true, "GIT_EXEC_PATH": true, "GIT_ASKPASS": true,
	"GIT_EDITOR": true, "GIT_PAGER": true, "GIT_EXTERNAL_DIFF": true, "GIT_PROXY_COMMAND": true,
	"SSH_ASKPASS": true, "SUDO_ASKPASS": true, "GOFLAGS": true, "RUSTC_WRAPPER": true,
}

var reservedEnvPrefixes = []string{"LD_", "DYLD_", "BASH_FUNC_", "GIT_CONFIG"}

func isReservedEnvName(name string) bool {
	if reservedEnvNames[name] {
		return true
	}

	for _, prefix := range reservedEnvPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}

	return false
}

// envNames derives one environment variable name per key from the last path
// element of the key plus suffix. It returns an error if a name can not be
// passed in an environment block, if two keys map to the same name or, unless
// allowReserved is set, if a name is reserved.
func envNames(keys []string, keepCase bool, suffix string, allowReserved bool) ([]string, error) {
	names := make([]string, 0, len(keys))
	seen := make(map[string]string, len(keys))

	for _, key := range keys {
		name := path.Base(key)
		if !keepCase {
			name = strings.ToUpper(name)
		}
		name += suffix

		// A "=" would end the name early and turn the rest into the value.
		if strings.ContainsFunc(name, func(r rune) bool { return r == '=' || unicode.IsControl(r) }) {
			return nil, fmt.Errorf("entry %q does not map to a valid environment variable name", key)
		}

		// Windows matches environment variable names case-insensitively.
		id := name
		if runtime.GOOS == "windows" {
			id = strings.ToUpper(name)
		}

		if !allowReserved && isReservedEnvName(id) {
			return nil, fmt.Errorf("entry %q would set the reserved variable %s. Use --allow-reserved to set it anyway", key, name)
		}

		if other, found := seen[id]; found {
			return nil, fmt.Errorf("entries %q and %q both map to the variable %s", other, key, name)
		}

		seen[id] = key
		names = append(names, name)
	}

	return names, nil
}

// envKeys resolves the set of store paths to operate on for name. If name is a
// directory the full list of entries under it is returned; otherwise a
// single-element slice is returned.
func (s *envHandler) envKeys(ctx context.Context, name string) ([]string, error) {
	if !s.Store.IsDir(ctx, name) {
		return []string{name}, nil
	}

	debug.Log("%q is a dir, adding its entries", name)

	l, err := s.Store.Tree(ctx)
	if err != nil {
		return nil, exit.Error(exit.List, err, "failed to list store: %s", err)
	}

	subtree, err := l.FindFolder(name)
	if err != nil {
		return nil, exit.Error(exit.NotFound, nil, "Entry %q not found", name)
	}

	return subtree.List(tree.INF), nil
}

// envRunStdin runs args with the secret's password written to the subprocess's
// stdin. No environment variable is set. Only valid for a single secret.
func (s *envHandler) envRunStdin(ctx context.Context, name string, keys []string, args []string) error {
	if s.Store.IsDir(ctx, name) {
		return exit.Error(exit.Usage, nil, "--stdin requires a single secret, not a directory")
	}

	sec, err := s.Store.Get(ctx, keys[0])
	if err != nil {
		return fmt.Errorf("failed to get entry %q: %w", name, err)
	}

	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = os.Environ()
	cmd.Stdin = strings.NewReader(sec.Password())
	cmd.Stdout = stdout
	cmd.Stderr = os.Stderr

	return cmd.Run()
}

// envRunFile writes each secret to a ramdisk temp file and exports
// KEY_FILE=/path/to/file in the subprocess environment. All temp files are
// removed when the subprocess exits.
func (s *envHandler) envRunFile(ctx context.Context, name string, keys, names []string, args []string) error {
	tfs := make([]*tempfile.File, 0, len(keys))
	defer func() {
		for _, tf := range tfs {
			_ = tf.Remove(ctx)
		}
	}()

	fileEnv := make([]string, 0, len(keys))

	for i, key := range keys {
		envEntry, tf, err := s.envWriteTempFile(ctx, name, key, names[i])
		if err != nil {
			return err
		}

		tfs = append(tfs, tf)
		fileEnv = append(fileEnv, envEntry)
	}

	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = append(os.Environ(), fileEnv...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = stdout
	cmd.Stderr = os.Stderr

	return cmd.Run()
}

// envWriteTempFile writes a single secret to a ramdisk temp file and returns
// the "envKey=path" env string and the open file handle for later cleanup.
func (s *envHandler) envWriteTempFile(ctx context.Context, name, key, envKey string) (string, *tempfile.File, error) {
	sec, err := s.Store.Get(ctx, key)
	if err != nil {
		return "", nil, fmt.Errorf("failed to get entry for env prefix %q: %w", name, err)
	}

	tf, err := tempfile.New(ctx, "gopass-env-")
	if err != nil {
		return "", nil, fmt.Errorf("failed to create temp file for %q: %w", key, err)
	}

	if _, err := fmt.Fprint(tf, sec.Password()); err != nil {
		_ = tf.Remove(ctx)

		return "", nil, fmt.Errorf("failed to write temp file for %q: %w", key, err)
	}

	if err := tf.Close(); err != nil {
		_ = tf.Remove(ctx)

		return "", nil, fmt.Errorf("failed to close temp file for %q: %w", key, err)
	}

	return fmt.Sprintf("%s=%s", envKey, tf.Name()), tf, nil
}

// envRunDefault runs args as a child process (or replaces the current process
// when useExec is true) with the resolved secrets injected as KEY=value
// environment variables.
func (s *envHandler) envRunDefault(ctx context.Context, name string, keys, names []string, args []string, useExec bool) error {
	env := make([]string, 0, len(keys))

	for i, key := range keys {
		debug.Log("exporting to environment key: %s", key)

		sec, err := s.Store.Get(ctx, key)
		if err != nil {
			return fmt.Errorf("failed to get entry for env prefix %q: %w", name, err)
		}

		env = append(env, fmt.Sprintf("%s=%s", names[i], sec.Password()))
	}

	out.Warningf(ctx, "Secret values are being injected into the subprocess environment (visible in /proc/<pid>/environ on Linux, ps eww on macOS). Use --stdin or --file to avoid this.")

	if useExec {
		return execReplace(args, append(os.Environ(), env...))
	}

	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = stdout
	cmd.Stderr = os.Stderr

	return cmd.Run()
}
