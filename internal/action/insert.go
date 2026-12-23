package action

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/audit"
	"github.com/gopasspw/gopass/internal/editor"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/gopass/secrets/secparse"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/urfave/cli/v3"
)

const maxInsertStdinBytes = 10 << 20 // 10 MiB

// Insert a string as content to a secret file.
func (s *secretHandler) Insert(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	echo := cmd.Bool("echo")
	multiline := cmd.Bool("multiline")
	force := cmd.Bool("force")
	appending := cmd.Bool("append")
	ctx = ctxutil.WithForce(ctx, force)

	args, kvps := parseArgs(ctx, cmd)
	name := args.Get(0)
	key := args.Get(1)

	if name == "" {
		return exit.Error(exit.NoName, nil, "Usage: %s insert name", s.Name)
	}

	if err := s.Store.ValidateSecretName(name); err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}

	return s.insert(ctx, cmd, name, key, echo, multiline, force, appending, kvps)
}

func (s *secretHandler) insert(ctx context.Context, cmd *cli.Command, name, key string, echo, multiline, force, appending bool, kvps map[string]string) error {
	var content []byte

	// Check for custom commit message
	commitMsg := "Insert user supplied password"
	if cmd.IsSet("commit-message") {
		commitMsg = cmd.String("commit-message")
	}
	if cmd.Bool("interactive-commit") {
		commitMsg = ""
	}
	ctx = ctxutil.WithCommitMessage(ctx, commitMsg)

	// if content is piped to stdin, read and save it.
	if ctxutil.IsStdin(ctx) {
		buf := &bytes.Buffer{}

		written, err := io.Copy(buf, io.LimitReader(stdin, maxInsertStdinBytes+1))
		if err != nil {
			return exit.Error(exit.IO, err, "failed to copy after %d bytes: %s", written, err)
		}
		if written > maxInsertStdinBytes {
			return exit.Error(exit.IO, nil, "stdin input exceeds maximum allowed size (%d bytes)", maxInsertStdinBytes)
		}

		content = buf.Bytes()
	}

	// if echo mode is requested use a simple string input function.
	if echo {
		ctx = termio.WithPassPromptFunc(ctx, func(ctx context.Context, prompt string) (string, error) {
			return termio.AskForString(ctx, prompt, "")
		})
	}

	// update to a single YAML entry.
	if key != "" {
		return s.insertYAML(ctx, name, key, content, kvps)
	}

	if ctxutil.IsStdin(ctx) {
		if !force && !appending && s.Store.Exists(ctx, name) {
			return exit.Error(exit.Aborted, nil, "not overwriting your current secret")
		}

		return s.insertStdin(ctx, name, content, appending, kvps)
	}

	// don't check if it's force anyway.
	if !force && s.Store.Exists(ctx, name) && !termio.AskForConfirmation(ctx, fmt.Sprintf("An entry already exists for %s. Overwrite it?", out.Untrusted(name))) {
		return exit.Error(exit.Aborted, nil, "not overwriting your current secret")
	}

	// if multi-line input is requested start an editor.
	if multiline && ctxutil.IsInteractive(ctx) {
		return s.insertMultiline(ctx, cmd, name)
	}

	pw, err := termio.AskForPassword(ctx, fmt.Sprintf("password for %s", out.Untrusted(name)), true)
	if err != nil {
		return exit.Error(exit.IO, err, "failed to ask for password: %s", err)
	}

	return s.insertSingle(ctx, name, pw, kvps)
}

func (s *secretHandler) insertStdin(ctx context.Context, name string, content []byte, appendTo bool, kvps map[string]string) error {
	var sec gopass.Secret = secrets.ParseAKV(content)

	if appendTo && s.Store.Exists(ctx, name) {
		var err error
		sec, err = s.insertStdinAppend(ctx, name, content)
		if err != nil {
			return err
		}
	}

	if len(kvps) > 0 {
		// parse the complete content, so that YAML is updated as YAML and
		// keys that were just appended are found.
		var err error
		sec, err = secparse.Parse(sec.Bytes())
		if err != nil {
			return exit.Error(exit.Unknown, err, "failed to parse secret %q: %s", name, err)
		}

		setMetadata(sec, kvps)
	}

	if err := s.Store.Set(ctx, name, sec); err != nil {
		if !errors.Is(err, store.ErrMeaninglessWrite) {
			return exit.Error(exit.Encrypt, err, "failed to set %q: %s", name, err)
		}
		out.Warningf(ctx, "No need to write: the secret is already there and with the right value")
	}

	return nil
}

func (s *secretHandler) insertStdinAppend(ctx context.Context, name string, content []byte) (gopass.Secret, error) {
	eSec, err := s.getForUpdate(ctx, name)
	if err != nil {
		return nil, exit.Error(exit.Decrypt, err, "failed to decrypt existing secret: %s", err)
	}

	secW, ok := eSec.(io.Writer)
	if !ok {
		return nil, fmt.Errorf("%T is not an io.Writer", eSec)
	}

	if _, err := secW.Write(content); err != nil {
		return nil, exit.Error(exit.Encrypt, err, "failed to write to %q: %q", name, err)
	}

	debug.Log("wrote to secretWriter")

	return eSec, nil
}

func (s *secretHandler) insertSingle(ctx context.Context, name, pw string, kvps map[string]string) error {
	sec, err := s.insertGetSecret(ctx, name, pw)
	if err != nil {
		return err
	}

	setMetadata(sec, kvps)

	// we only update the pw if the kvps were not set or if it's non-empty, because otherwise we were updating the kvps.
	if pw != "" || len(kvps) == 0 {
		sec.SetPassword(pw)
		audit.Single(ctx, pw)
	}

	if err := s.Store.Set(ctx, name, sec); err != nil {
		if !errors.Is(err, store.ErrMeaninglessWrite) {
			return exit.Error(exit.Encrypt, err, "failed to write secret %q: %s", name, err)
		}
		out.Warningf(ctx, "No need to write: the secret is already there and with the right value")
	}

	return nil
}

func (s *secretHandler) insertGetSecret(ctx context.Context, name, pw string) (gopass.Secret, error) {
	if s.Store.Exists(ctx, name) {
		sec, err := s.getForUpdate(ctx, name)
		if err != nil {
			return nil, exit.Error(exit.Decrypt, err, "failed to decrypt existing secret: %s", err)
		}

		return sec, nil
	}

	content, found := s.renderTemplateFn(ctx, name, []byte(pw))
	// no template found
	if !found {
		return secrets.New(), nil
	}

	// render template into a new secret
	sec := secrets.NewAKV()
	if _, err := sec.Write(content); err != nil {
		debug.Log("failed to handle template: %s", err)

		return secrets.New(), nil
	}

	return sec, nil
}

// insertYAML will overwrite existing keys.
func (s *secretHandler) insertYAML(ctx context.Context, name, key string, content []byte, kvps map[string]string) error {
	debug.Log("insertYAML: %s - %s -> %s", name, key, out.Secret(content))

	sec, err := s.insertYAMLLoadAndConfirm(ctx, name, key)
	if err != nil {
		return err
	}

	if ctxutil.IsInteractive(ctx) {
		pw, err := termio.AskForPassword(ctx, fmt.Sprintf("%s:%s", out.Untrusted(name), out.Untrusted(key)), false)
		if err != nil {
			return exit.Error(exit.IO, err, "failed to ask for user input: %s", err)
		}
		content = []byte(pw)
	}

	// echo, heredocs and most commands end their output with a newline that is not part of the value.
	if ctxutil.IsStdin(ctx) {
		if line, found := bytes.CutSuffix(content, []byte("\n")); found {
			content = bytes.TrimSuffix(line, []byte("\r"))
		}
	}

	setMetadata(sec, kvps)

	debug.Log("setting %s to %s", key, out.Secret(content))
	if err := sec.Set(key, string(content)); err != nil {
		return exit.Error(exit.Usage, err, "failed set key %q of %q: %q", key, name, err)
	}

	if err := s.Store.Set(ctx, name, sec); err != nil {
		if !errors.Is(err, store.ErrMeaninglessWrite) {
			return exit.Error(exit.Encrypt, err, "failed to set key %q of %q: %s", key, name, err)
		}
		out.Warningf(ctx, "No need to write: the secret is already there and with the right value")
	}

	return nil
}

func (s *secretHandler) insertYAMLLoadAndConfirm(ctx context.Context, name, key string) (gopass.Secret, error) {
	if !s.Store.Exists(ctx, name) {
		debug.Log("creating new secret %s", name)

		return secrets.New(), nil
	}

	sec, err := s.getForUpdate(ctx, name)
	if err != nil {
		return nil, exit.Error(exit.Encrypt, err, "failed to set key %q of %q: %s", key, name, err)
	}
	debug.Log("using existing secret %s", name)

	if ctxutil.IsForce(ctx) {
		return sec, nil
	}

	if _, found := sec.Values(key); found {
		if !termio.AskForConfirmation(ctx, fmt.Sprintf("Key %q already exists in %s. Overwrite it?", out.Untrusted(key), out.Untrusted(name))) {
			return nil, exit.Error(exit.Aborted, nil, "not overwriting your current key")
		}
	}

	return sec, nil
}

func (s *secretHandler) insertMultiline(ctx context.Context, cmd *cli.Command, name string) error {
	buf := []byte{}
	if s.Store.Exists(ctx, name) {
		var err error
		sec, err := s.getForUpdate(ctx, name)
		if err != nil {
			return exit.Error(exit.Decrypt, err, "failed to decrypt existing secret: %s", err)
		}
		buf = sec.Bytes()
	}
	ed := editor.Path(ctx, cmd)
	content, err := editor.Invoke(ctx, ed, buf)
	if err != nil {
		return exit.Error(exit.Unknown, err, "failed to start editor: %s", err)
	}

	sec := secrets.NewAKV()
	n, err := sec.Write(content)
	if err != nil || n < 0 {
		out.Errorf(ctx, "WARNING: Invalid secret: %s of len %d", err, n)
	}

	if err := s.Store.Set(ctx, name, sec); err != nil {
		if !errors.Is(err, store.ErrMeaninglessWrite) {
			return exit.Error(exit.Encrypt, err, "failed to store secret %q: %s", name, err)
		}
		out.Warningf(ctx, "No need to write: the secret is already there and with the right value")
	}

	return nil
}
