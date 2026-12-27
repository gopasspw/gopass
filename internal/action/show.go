package action

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/hook"
	"github.com/gopasspw/gopass/internal/notify"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/clipboard"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/pwgen/pwrules"
	"github.com/gopasspw/gopass/pkg/qrcon"
	"github.com/urfave/cli/v3"
)

// clipFlagValue returns the string value of the "clip" GenericFlag.
func clipFlagValue(cmd *cli.Command) string {
	current := outputFlagCommand(cmd, "clip")
	if current == nil {
		return ""
	}
	v := current.Value("clip")
	if v == nil {
		return ""
	}

	if s, ok := v.(fmt.Stringer); ok {
		return s.String()
	}

	if s, ok := v.(string); ok {
		return s
	}

	return ""
}

func isTrailingFlag(arg string) bool {
	return arg == "-c" || arg == "--clip" ||
		strings.HasPrefix(arg, "-c=") || strings.HasPrefix(arg, "--clip=") ||
		arg == "-C" || arg == "--alsoclip"
}

// hasConflictingOutputFlag returns true if any output flag that takes
// precedence over the show.password config default was set explicitly.
func hasConflictingOutputFlag(cmd *cli.Command) bool {
	return outputFlagIsSet(cmd, "clip") || outputFlagIsSet(cmd, "alsoclip") || cmd.IsSet("qr") || cmd.IsSet("qrbody")
}

func isShowFuzzySearchEnabled(ctx context.Context, cmd *cli.Command) bool {
	if cmd != nil && cmd.Bool("nofuzzysearch") {
		return false
	}

	return config.Bool(ctx, "show.fuzzysearch")
}

func showParseTrailingFlags(ctx context.Context, cmd *cli.Command) context.Context {
	for i := 1; i < cmd.Args().Len(); i++ {
		arg := cmd.Args().Get(i)

		var clipVal string

		switch {
		case arg == "-c" || arg == "--clip":
			clipVal = "true"
		case strings.HasPrefix(arg, "-c="):
			clipVal = strings.TrimPrefix(arg, "-c=")
		case strings.HasPrefix(arg, "--clip="):
			clipVal = strings.TrimPrefix(arg, "--clip=")
		case arg == "-C" || arg == "--alsoclip":
			ctx = WithAlsoClip(ctx, true)
			ctx = WithClip(ctx, true)

			continue
		default:
			continue
		}

		ctx = WithOnlyClip(ctx, true)
		ctx = WithClip(ctx, true)

		if clipVal != "true" && clipVal != "" {
			line, err := strconv.Atoi(clipVal)
			if err == nil && line >= 0 {
				ctx = WithClipLine(ctx, line)
			}
		}
	}

	return ctx
}

func showParseArgs(ctx context.Context, cmd *cli.Command) context.Context {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	if outputFlagIsSet(cmd, "clip") {
		ctx = WithOnlyClip(ctx, outputFlagBool(cmd, "clip"))

		if v := clipFlagValue(cmd); v != "" && v != "true" {
			line, err := strconv.Atoi(v)
			if err == nil && line >= 0 {
				ctx = WithClipLine(ctx, line)
			}
		}
	}

	if cmd.IsSet("unsafe") {
		ctx = ctxutil.WithForce(ctx, cmd.Bool("unsafe"))
	}

	if cmd.IsSet("safe") {
		ctx = WithSafeContent(ctx, cmd.Bool("safe"))
	}

	if cmd.IsSet("qr") {
		ctx = WithPrintQR(ctx, cmd.Bool("qr"))
	}
	if cmd.IsSet("qrbody") {
		ctx = WithQRBody(ctx, cmd.Bool("qrbody"))
	}

	if outputFlagIsSet(cmd, "password") {
		ctx = WithPasswordOnly(ctx, outputFlagBool(cmd, "password"))
	} else if !hasConflictingOutputFlag(cmd) {
		// show.password sets the default output mode when no conflicting
		// output flag is given; explicit flags override it (GH #3621).
		ctx = WithPasswordOnly(ctx, config.Bool(ctx, "show.password"))
	}

	if cmd.IsSet("revision") {
		ctx = WithRevision(ctx, cmd.String("revision"))
	}

	ctx = WithAlsoClip(ctx, config.UserBool(ctx, "show.autoclip"))
	if outputFlagIsSet(cmd, "alsoclip") {
		ctx = WithAlsoClip(ctx, outputFlagBool(cmd, "alsoclip"))
	}

	if cmd.IsSet("noparsing") {
		ctx = ctxutil.WithShowParsing(ctx, !cmd.Bool("noparsing"))
	}

	if cmd.IsSet("chars") {
		iv := []int{}
		for v := range strings.SplitSeq(cmd.String("chars"), ",") {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			i, err := strconv.Atoi(v)
			if err != nil {
				continue
			}
			iv = append(iv, i)
		}
		ctx = WithPrintChars(ctx, iv)
	}
	ctx = WithClip(ctx, IsOnlyClip(ctx) || IsAlsoClip(ctx))

	return ctx
}

// Show the content of a secret file.
func (s *secretHandler) Show(ctx context.Context, cmd *cli.Command) error {
	name := cmd.Args().First()

	ctx = showParseArgs(ctx, cmd)

	// handle flags appearing after the secret name (e.g. "gopass secret -c").
	ctx = showParseTrailingFlags(ctx, cmd)

	if key := cmd.Args().Get(1); key != "" && !isTrailingFlag(key) {
		debug.Log("Adding key to ctx: %s", key)
		ctx = WithKey(ctx, key)
	}

	if cmd.Bool("renew-expired") {
		if HasRevision(ctx) || GetKey(ctx) != "" || !ctxutil.IsShowParsing(ctx) {
			return exit.Error(exit.Usage, nil, "--renew-expired requires the current parsed entry, without a key or revision")
		}
		ctx = ctxutil.WithFollowRef(ctx, false)
	}

	if err := s.show(ctx, cmd, name, true); err != nil {
		return exit.Error(exit.Decrypt, err, "%s", err)
	}

	return hook.InvokeRoot(ctx, "show.post-hook", name, s.Store, GetKey(ctx))
}

// show displays the given secret/key.
func (s *secretHandler) show(ctx context.Context, cmd *cli.Command, name string, recurse bool) error {
	if name == "" {
		return exit.Error(exit.Usage, nil, "Usage: %s show [name]", s.Name)
	}

	if s.Store.IsDir(ctx, name) && !s.Store.Exists(ctx, name) {
		return s.listFn(ctx, cmd)
	}

	if s.Store.IsDir(ctx, name) && ctxutil.IsTerminal(ctx) && !IsPasswordOnly(ctx) {
		safeName := out.Untrusted(name).String()
		out.Warningf(ctx, "%s is a secret and a folder. Use 'gopass show %s' to display the secret and 'gopass list %s' to show the content of the folder", safeName, safeName, safeName)
	}

	mp := s.Store.MountPoint(name)
	ctx = config.WithMount(ctx, mp)

	if HasRevision(ctx) {
		return s.showHandleRevision(ctx, cmd, name, GetRevision(ctx))
	}

	sec, err := s.Store.Get(ctx, name)
	if err != nil {
		return s.showHandleError(ctx, cmd, name, recurse, err)
	}

	if cmd != nil && cmd.Bool("renew-expired") {
		sec, err = s.renewExpired(ctx, name, sec)
		if err != nil {
			return err
		}
	}

	return s.showHandleOutput(ctx, name, sec)
}

// showHandleRevision displays a single revision.
func (s *secretHandler) showHandleRevision(ctx context.Context, cmd *cli.Command, name, revision string) error {
	revision, err := s.parseRevision(ctx, name, revision)
	if err != nil {
		return exit.Error(exit.Unknown, err, "Failed to get revisions: %s", err)
	}

	ctx, sec, err := s.Store.GetRevision(ctx, name, revision)
	if err != nil {
		return s.showHandleError(ctx, cmd, name, false, err)
	}

	return s.showHandleOutput(ctx, name, sec)
}

func (s *secretHandler) parseRevision(ctx context.Context, name, revision string) (string, error) {
	debug.Log("Revision: %s", revision)
	if !strings.HasPrefix(revision, "-") {
		return revision, nil
	}

	revStr := strings.TrimPrefix(revision, "-")
	offset, err := strconv.Atoi(revStr)
	if err != nil {
		return "", err
	}
	if offset <= 0 {
		return "", fmt.Errorf("invalid revision offset %q: must be a positive integer", revision)
	}

	debug.Log("Offset: %d", offset)
	revs, err := s.Store.ListRevisions(ctx, name)
	if err != nil {
		return "", err
	}

	if len(revs) < offset {
		debug.Log("Not enough revisions (%d)", len(revs))

		return revStr, nil
	}

	revision = revs[len(revs)-offset].Hash
	debug.Log("Found %s for offset %d", revision, offset)

	return revision, nil
}

func (s *secretHandler) showHandleOutputChars(ctx context.Context, pw string, chars []int) error {
	// positions count characters, not bytes, so multi-byte characters stay whole.
	runes := []rune(pw)
	for _, c := range chars {
		if c > len(runes) || c-1 < 0 {
			debug.Log("Invalid char: %d", c)

			continue
		}
		out.Printf(ctx, "%d: %s", c, out.Secret(string(runes[c-1])))
	}

	return nil
}

func isShowSafeContent(ctx context.Context) bool {
	if HasSafeContent(ctx) {
		return IsSafeContent(ctx)
	}

	return config.UserOrStoreBool(ctx, "show.safecontent")
}

// showHandleOutput displays a secret.
func (s *secretHandler) showHandleOutput(ctx context.Context, name string, sec gopass.Secret) error {
	pw, body, err := s.showGetContent(ctx, sec)
	if err != nil {
		return err
	}

	if chars := GetPrintChars(ctx); len(chars) > 0 {
		return s.showHandleOutputChars(ctx, pw, chars)
	}

	if pw == "" && body == "" {
		if isShowSafeContent(ctx) && !ctxutil.IsForce(ctx) && ctxutil.IsShowParsing(ctx) {
			out.Warning(ctx, "show.safecontent=true. Use -u to display password, if any")
		}

		return exit.Error(exit.NotFound, store.ErrEmptySecret, "%v", store.ErrEmptySecret)
	}

	if IsPrintQR(ctx) && IsQRBody(ctx) {
		if err := s.showPrintQR(name, body); err != nil {
			return err
		}

		return nil
	}
	if IsPrintQR(ctx) && pw != "" {
		if err := s.showPrintQR(name, pw); err != nil {
			return err
		}
	}

	if (IsClip(ctx) || IsAlsoClip(ctx)) && pw != "" {
		if err := clipboard.CopyTo(ctx, name, []byte(pw), config.AsInt(s.cfg.GetUser("core.cliptimeout"))); err != nil {
			return err
		}
	}

	if body == "" {
		return nil
	}

	// do not output when the clip flag is set
	if IsOnlyClip(ctx) {
		return nil
	}

	showPrintOutput(ctx, name, body)

	return nil
}

func showPrintOutput(ctx context.Context, name, body string) {
	if ctxutil.IsTerminal(ctx) && !IsPasswordOnly(ctx) {
		header := fmt.Sprintf("Secret: %s\n", out.Untrusted(name))
		if HasKey(ctx) && ctxutil.IsShowParsing(ctx) {
			header += fmt.Sprintf("Key: %s\n", out.Untrusted(GetKey(ctx)))
		}
		out.Print(out.WithNewline(out.ToStderr(ctx), true), header)
	}

	body = displayText(ctx, body)
	// output the actual secret, newlines are handled by ctx and Print.
	ctx = out.WithNewline(ctx, ctxutil.IsTerminal(ctx) && !strings.HasSuffix(body, "\n"))
	out.Print(ctx, out.Secret(body))
}

func (s *secretHandler) showGetContent(ctx context.Context, sec gopass.Secret) (string, string, error) {
	// YAML / KV key.
	if HasKey(ctx) && ctxutil.IsShowParsing(ctx) {
		key := GetKey(ctx)
		values, found := sec.Values(key)
		if !found {
			return "", "", exit.Error(exit.NotFound, store.ErrNoKey, "%v", store.ErrNoKey)
		}
		val := strings.Join(values, "\n")

		return val, val, nil
	} else if HasKey(ctx) {
		out.Warning(ctx, "Parsing is disabled but a key was provided.")
		debug.Log("attempting to parse key %s with parsing disabled", GetKey(ctx))
	}

	pw := sec.Password()
	fullBody := string(sec.Bytes())
	if ctxutil.IsShowParsing(ctx) {
		// fallback for old MIME secrets.
		fullBody = strings.TrimPrefix(fullBody, secrets.Ident+"\n")
	}

	// Select a specific line if -c=N was provided.
	if line := GetClipLine(ctx); line >= 0 {
		lines := strings.Split(strings.TrimRight(fullBody, "\n"), "\n")
		if line >= len(lines) {
			return "", "", exit.Error(exit.NotFound, nil, "line %d does not exist (valid range: 0-%d)", line, len(lines)-1)
		}

		pw = lines[line]
	}

	if IsQRBody(ctx) {
		return pw, fullBody, nil
	}
	// first line of the secret only.
	if IsPrintQR(ctx) || IsOnlyClip(ctx) {
		return pw, "", nil
	}
	if IsPasswordOnly(ctx) {
		if pw == "" && fullBody != "" {
			return "", "", exit.Error(exit.NotFound, store.ErrNoPassword, "%v", store.ErrNoPassword)
		}

		return pw, pw, nil
	}

	// everything but the first line.
	if isShowSafeContent(ctx) && !ctxutil.IsForce(ctx) && ctxutil.IsShowParsing(ctx) {
		fullBody = showSafeContent(ctx, sec)
		if IsAlsoClip(ctx) {
			return pw, fullBody, nil
		}

		return "", fullBody, nil
	}

	// everything (default).
	return pw, fullBody, nil
}

func showSafeContent(ctx context.Context, sec gopass.Secret) string {
	var sb strings.Builder
	for i, k := range sec.Keys() {
		if i > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(k)
		sb.WriteString(": ")
		// check if this key should be obstructed.
		if isUnsafeKey(ctx, k, sec) {
			debug.V(1).Log("obstructing unsafe key %s", k)
			sb.WriteString(randAsterisk())
		} else {
			v, found := sec.Values(k)
			if !found {
				continue
			}
			sb.WriteString(strings.Join(v, "\n"+k+": "))
		}
	}

	body := strings.TrimRight(sec.Body(), "\r\n")
	if sb.Len() == 0 {
		body = strings.TrimLeft(body, "\r\n")
	}
	if body != "" {
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		first := true
		for l := range strings.SplitSeq(body, "\n") {
			if !first {
				sb.WriteByte('\n')
			}
			first = false
			l = strings.TrimSuffix(l, "\r")
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(l)), "otpauth://") {
				fmt.Fprintf(&sb, "otpauth://%s", randAsterisk())

				continue
			}
			sb.WriteString(l)
		}
	}

	return sb.String()
}

func isUnsafeKey(ctx context.Context, key string, sec gopass.Secret) bool {
	duks := []string{"hotp", "otpauth", "passkey", "password", "totp"}
	for _, duk := range duks {
		if strings.EqualFold(duk, key) {
			return true
		}
	}

	// A store can add hidden keys (show.hidden-keys, repeatable) to the
	// user-level ones, but not remove any.
	for _, hk := range slices.Concat(config.UserStrings(ctx, "show.hidden-keys"), config.Strings(ctx, "show.hidden-keys")) {
		if strings.EqualFold(hk, key) {
			return true
		}
	}

	uks, found := sec.Get("unsafe-keys")
	if !found || uks == "" {
		return false
	}

	for uk := range strings.SplitSeq(uks, ",") {
		uk = strings.TrimSpace(uk)
		if uk == "" {
			continue
		}
		if strings.EqualFold(uk, key) {
			return true
		}
	}

	return false
}

func randAsterisk() string {
	// we could also have a random number of asterisks but testing becomes painful.
	return strings.Repeat("*", 5)
}

// hasAliasDomain will try to find a possible alias mapping for the secret
// name given. Given a name like `websites/foo.com/username` it will deconstruct
// this name from the end (i.e. username -> foo.com -> websites) and check
// each of these against the built-in and custom alias tables. If an alias
// if found (e.g. foo.de -> foo.com) this element will be replaced and an lookup
// is attempted (e.g. `websites/foo.de/username`).
func (s *secretHandler) hasAliasDomain(ctx context.Context, name string) string {
	p := strings.Split(name, "/")
	for i := len(p) - 1; i > 0; i-- {
		d := p[i]
		for _, alias := range pwrules.LookupAliases(ctx, d) {
			sn := make([]string, len(p))
			copy(sn, p)
			sn[i] = alias
			aliasName := strings.Join(sn, "/")
			if s.Store.Exists(ctx, aliasName) {
				return aliasName
			}
		}
	}

	return ""
}

var notifyFn = notify.Notify

// showHandleError handles errors retrieving secrets.
func (s *secretHandler) showHandleError(ctx context.Context, cmd *cli.Command, name string, recurse bool, err error) error {
	if !errors.Is(err, store.ErrNotFound) || !recurse || !ctxutil.IsTerminal(ctx) || !isShowFuzzySearchEnabled(ctx, cmd) {
		if IsClip(ctx) {
			_ = notifyFn(ctx, "gopass - error", "Failed to retrieve secret")
		}

		return exit.Error(exit.Unknown, err, "failed to retrieve secret %q: %s", name, err)
	}

	if newName := s.hasAliasDomain(ctx, name); newName != "" {
		return s.show(ctx, cmd, newName, false)
	}

	if IsClip(ctx) {
		_ = notifyFn(ctx, "gopass - warning", fmt.Sprintf("Entry %q not found. Starting search...", out.Untrusted(name)))
	}

	out.Warningf(ctx, "Entry %q not found. Starting search...", out.Untrusted(name))
	if err := s.findFuzzyFn(ctx, cmd); err != nil {
		if IsClip(ctx) {
			_ = notifyFn(ctx, "gopass - error", "Failed to retrieve secret")
		}

		return exit.Error(exit.NotFound, err, "%s", err)
	}

	return nil
}

func (s *secretHandler) showPrintQR(name, pw string) error {
	qr, err := qrcon.QRCode(pw)
	if err != nil {
		return exit.Error(exit.Unknown, err, "failed to encode %q as QR: %s", name, err)
	}
	fmt.Fprintln(stdout, qr)

	return nil
}
