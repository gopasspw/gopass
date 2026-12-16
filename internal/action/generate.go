package action

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/clipboard"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/pwgen"
	"github.com/gopasspw/gopass/pkg/pwgen/pwrules"
	"github.com/gopasspw/gopass/pkg/pwgen/xkcdgen"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/urfave/cli/v3"
)

const (
	warnBelowLength       = 12
	maxRulePromptAttempts = 5
)

var reNumber = regexp.MustCompile(`^\d+$`)

// Generate and save a password.
func (s *generateHandler) Generate(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	clip := config.UserBool(ctx, "generate.autoclip") && ctxutil.IsTerminal(ctx)
	if outputFlagIsSet(cmd, "clip") {
		clip = outputFlagBool(cmd, "clip")
	}
	ctx = WithClip(ctx, clip)
	force := cmd.Bool("force")
	edit := cmd.Bool("edit") // nolint:ifshort

	args, kvps := parseArgs(ctx, cmd)
	name := args.Get(0)
	key, length := keyAndLength(args)

	ctx = ctxutil.WithForce(ctx, force)

	// ask for name of the secret if it wasn't provided already.
	if name == "" {
		var err error
		name, err = termio.AskForString(ctx, "Which name do you want to use?", "")
		if err != nil || name == "" {
			return exit.Error(exit.NoName, err, "please provide a password name")
		}
	}

	if err := s.Store.ValidateSecretName(name); err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}

	// Check for custom commit message
	commitMsg := "Generate Password"
	if cmd.IsSet("commit-message") {
		commitMsg = cmd.String("commit-message")
	}
	if cmd.Bool("interactive-commit") {
		commitMsg = ""
	}
	ctx = ctxutil.WithCommitMessage(ctx, commitMsg)

	// ask for confirmation before overwriting existing entry or key.
	if err := s.confirmGenerateOverwrite(ctx, name, key, force); err != nil {
		return err
	}

	mp := s.Store.MountPoint(name)
	ctx = config.WithMount(ctx, mp)

	// generate password.
	password, err := s.generatePassword(ctx, cmd, length, name)
	if err != nil {
		return err
	}

	// write generated password to store before displaying or copying it.
	ctx, err = s.generateSetPassword(ctx, name, key, password, kvps, cmd.Bool("force-regen"))
	if err != nil {
		return err
	}

	// display or copy to clipboard.
	if err := s.generateCopyOrPrint(ctx, cmd, name, key, password); err != nil {
		return err
	}

	// if requested launch editor to add more data to the generated secret.
	if edit {
		if err := s.editFn(ctx, cmd); err != nil {
			return exit.Error(exit.Unknown, err, "failed to edit %q: %s", name, err)
		}
	}

	return nil
}

func (s *generateHandler) confirmGenerateOverwrite(ctx context.Context, name, key string, force bool) error {
	if force || !s.Store.Exists(ctx, name) {
		return nil
	}

	if key == "" {
		if !termio.AskForConfirmation(ctx, fmt.Sprintf("An entry already exists for %s. Overwrite the current password?", out.Untrusted(name))) {
			return exit.Error(exit.Aborted, nil, "user aborted. not overwriting your current password")
		}

		return nil
	}

	sec, err := s.getForUpdate(ctx, name)
	if err != nil {
		return nil
	}
	if _, found := sec.Values(key); !found {
		return nil
	}
	if !termio.AskForConfirmation(ctx, fmt.Sprintf("Key %q already exists in %s. Overwrite it?", out.Untrusted(key), out.Untrusted(name))) {
		return exit.Error(exit.Aborted, nil, "user aborted. not overwriting your current key")
	}

	return nil
}

func keyAndLength(args argList) (string, string) {
	key := args.Get(1)
	length := args.Get(2)

	// generate can be called with one positional arg or two.
	// * one - the desired length for the "master" secret itself
	// * two - the key in a YAML doc and the length for a secret generated for this
	//   key only.
	if length == "" && key != "" && reNumber.MatchString(key) {
		length = key
		key = ""
	}

	return key, length
}

// generateCopyOrPrint will print the password to the screen or copy to the
// clipboard.
func (s *generateHandler) generateCopyOrPrint(ctx context.Context, cmd *cli.Command, name, key, password string) error {
	entry := name
	if key != "" {
		entry += " " + key
	}

	out.OKf(ctx, "Password for entry %q generated", out.Untrusted(entry))

	// copy to clipboard if:
	// - explicitly requested with -c
	// - autoclip=true, but only if output is not being redirected.
	if IsClip(ctx) {
		if err := clipboard.CopyTo(ctx, name, []byte(password), config.AsInt(s.cfg.GetUser("core.cliptimeout"))); err != nil {
			return exit.Error(exit.IO, err, "failed to copy to clipboard: %s", err)
		}
		// if autoclip is on and we're not printing the password to the terminal
		// at least leave a notice that we did indeed copy it.
		if config.UserBool(ctx, "generate.autoclip") && !cmd.Bool("print") {
			out.Print(ctx, "Copied to clipboard")

			return nil
		}
	}

	if !cmd.Bool("print") {
		out.Printf(ctx, "Not printing secrets by default. Use 'gopass show %s' to display the password.", out.Untrusted(entry))

		return nil
	}

	out.Printf(
		ctx,
		"⚠ The generated password is:\n\n%s\n",
		out.Secret(password),
	)

	return nil
}

// hasRuleForSecret extracts the domain from the secret name and checks if there is a
// password rule for it. If so, it returns the domain and the rule. If the domain is
// empty no rule is found.
func hasPwRuleForSecret(ctx context.Context, name string) (string, pwrules.Rule) {
	// trim elements from the end of the path until we find a domain or the root.
	for name != "" && name != "." {
		d := path.Base(name)
		if r, found := pwrules.LookupRule(ctx, d); found {
			return d, r
		}
		name = path.Dir(name)
	}

	return "", pwrules.Rule{}
}

// generatePassword will run through the password generation steps.
func (s *generateHandler) generatePassword(ctx context.Context, cmd *cli.Command, length, name string) (string, error) {
	if domain, rule := hasPwRuleForSecret(ctx, name); domain != "" && !cmd.Bool("force") {
		return s.generatePasswordForRule(ctx, length, domain, rule)
	}

	// The store is not asked for the generator: there is no order among
	// generators that would tell whether its choice is as strong.
	generator := config.UserString(ctx, "generate.generator")
	if cmd.IsSet("generator") {
		generator = cmd.String("generator")
	}

	if generator == "xkcd" {
		return s.generatePasswordXKCD(ctx, cmd, length)
	}

	symbols := config.UserOrStoreBool(ctx, "generate.symbols")
	if cmd.IsSet("symbols") {
		symbols = cmd.Bool("symbols")
	}

	var pwlen int
	if length == "" {
		pwlength, err := getPwLengthFromEnvOrAskUser(ctx)
		if err != nil {
			return "", err
		}
		pwlen = pwlength
	} else {
		iv, err := strconv.Atoi(length)
		if err != nil {
			return "", exit.Error(exit.Usage, err, "password length must be a number")
		}
		pwlen = iv
	}

	if pwlen < 1 {
		return "", exit.Error(exit.Usage, nil, "password length must not be zero")
	}

	if pwlen < warnBelowLength {
		out.Warningf(ctx, "Generating a password of only %d characters. This may be too weak for most uses.", pwlen)
	}

	switch generator {
	case "memorable":
		if isStrict(ctx, cmd) {
			return pwgen.GenerateMemorablePassword(pwlen, symbols, true), nil
		}

		return pwgen.GenerateMemorablePassword(pwlen, symbols, false), nil
	case "external":
		return pwgen.GenerateExternalContext(ctx, pwlen)
	default:
		if isStrict(ctx, cmd) {
			return pwgen.GeneratePasswordWithAllClasses(pwlen, symbols)
		}

		return pwgen.GeneratePassword(pwlen, symbols), nil
	}
}

// getPwLengthFromEnvOrAskUser either determines the password length through an
// environment variable or asks the user to set one.
// This function assumes that if the length is set via the environment variable,
// the user has already made a conscious decision and does not need to be asked
// again.
func getPwLengthFromEnvOrAskUser(ctx context.Context) (int, error) {
	var pwlen int
	candidateLength, isCustom := config.DefaultPasswordLengthFromEnv(ctx)
	if !isCustom {
		question := "How long should the password be?"
		iv, err := termio.AskForInt(ctx, question, candidateLength)
		if err != nil {
			return 0, exit.Error(exit.Usage, err, "password length must be a number")
		}
		pwlen = iv
	} else {
		pwlen = candidateLength
	}

	return pwlen, nil
}

// generatePasswordForRule validates the user-provided password length against
// the rule for the domain and conditionally prompts the user for a correct
// length if the initial value is invalid.
func (s *generateHandler) generatePasswordForRule(ctx context.Context, length, domain string, rule pwrules.Rule) (string, error) {
	safeDomain := out.Untrusted(domain).String()
	out.Noticef(ctx, "Using password rules for %s ...", safeDomain)

	defaultLen, _ := config.DefaultPasswordLengthFromEnv(ctx)
	if rule.Minlen > 0 && defaultLen < rule.Minlen {
		defaultLen = rule.Minlen
	}
	if rule.Maxlen > 0 && defaultLen > rule.Maxlen {
		defaultLen = rule.Maxlen
	}

	var iv int
	var err error
	if length == "" {
		iv = defaultLen
	} else {
		iv, err = strconv.Atoi(length)
		if err != nil {
			return "", exit.Error(exit.Usage, err, "password length must be a number")
		}
	}

	for attempt := 0; (rule.Minlen > 0 && iv < rule.Minlen) || (rule.Maxlen > 0 && iv > rule.Maxlen); attempt++ {
		if attempt >= maxRulePromptAttempts {
			return "", exit.Error(exit.Usage, nil, "failed to get valid password length for %s", safeDomain)
		}
		debug.Log(
			"pw length %d does not match rule {min: %d, max: %d}, prompting for another one",
			iv, rule.Minlen, rule.Maxlen,
		)

		question := fmt.Sprintf("How long should the password be? (min: %d, max: %d)", rule.Minlen, rule.Maxlen)
		if rule.Maxlen == 0 {
			question = fmt.Sprintf("How long should the password be? (min: %d)", rule.Minlen)
		}

		sv, err := termio.AskForString(ctx, question, strconv.Itoa(defaultLen))
		if err != nil {
			return "", err
		}

		iv, err = strconv.Atoi(sv)
		if err != nil {
			return "", exit.Error(exit.Usage, err, "password length must be a number")
		}
	}

	if iv < 1 {
		return "", exit.Error(exit.Usage, nil, "password length must not be zero")
	}
	if iv < warnBelowLength {
		out.Warningf(ctx, "Generating a password of only %d characters. This may be too weak for most uses.", iv)
	}

	pw := pwgen.NewCrypticForDomain(ctx, iv, domain).Password()
	if pw == "" {
		return "", fmt.Errorf("failed to generate password for %s", safeDomain)
	}

	return pw, nil
}

// generatePasswordXKCD walks through the steps necessary to create an XKCD-style
// password.
func (s *generateHandler) generatePasswordXKCD(ctx context.Context, cmd *cli.Command, length string) (string, error) {
	sep := config.String(ctx, "pwgen.xkcd-sep")
	if cmd.IsSet("xkcd-sep") {
		sep = cmd.String("xkcd-sep")
	}
	lang := config.String(ctx, "pwgen.xkcd-lang")
	if cmd.IsSet("xkcd-lang") {
		lang = cmd.String("xkcd-lang")
	}
	capitalize := config.Bool(ctx, "pwgen.xkcd-capitalize")
	if cmd.IsSet("xkcd-capitalize") {
		capitalize = cmd.Bool("xkcd-capitalize")
	}
	num := config.Bool(ctx, "pwgen.xkcd-numbers")
	if cmd.IsSet("xkcd-numbers") {
		num = cmd.Bool("xkcd-numbers")
	}

	pwlen := config.UserOrStoreInt(ctx, "pwgen.xkcd-len", config.DefaultXKCDLength)
	switch {
	case length != "":
		// using the command line supplied value
		iv, err := strconv.Atoi(length)
		if err != nil {
			return "", exit.Error(exit.Usage, err, "password length must be a number: %s", err)
		}
		pwlen = iv
	case pwlen < 1:
		// no config value, nothing on the command line: ask the user
		question := "How many words should be combined to a password?"
		iv, err := termio.AskForInt(ctx, question, config.DefaultXKCDLength)
		if err != nil {
			return "", exit.Error(exit.Usage, err, "password length must be a number")
		}
		pwlen = iv
	default:
		// no-op, using the config value
	}

	if pwlen < 1 {
		return "", exit.Error(exit.Usage, nil, "password length must not be zero")
	}

	return xkcdgen.RandomLengthDelim(pwlen, sep, lang, capitalize, num)
}

// generateSetPassword will update or create a secret.
func (s *generateHandler) generateSetPassword(ctx context.Context, name, key, password string, kvps map[string]string, regen bool) (context.Context, error) {
	// set a single key in an entry.
	if key != "" {
		sec, err := s.getForUpdate(ctx, name)
		if err != nil {
			return ctx, exit.Error(exit.Encrypt, err, "failed to set key %q of %q: %s", key, name, err)
		}

		setMetadata(sec, kvps)
		_ = sec.Set(key, password)
		if err := s.Store.Set(ctx, name, sec); err != nil {
			if !errors.Is(err, store.ErrMeaninglessWrite) {
				return ctx, exit.Error(exit.Encrypt, err, "failed to set key %q of %q: %s", key, name, err)
			}
			out.Errorf(ctx, "Password generation somehow obtained the same password as before: you might want to check your system's entropy pool")
		}

		return ctx, nil
	}

	// replace password in existing secret. we might be asked to skip the
	// check to enforce possibly re-evaluating templates.
	if !regen && s.Store.Exists(ctx, name) {
		ctx, err := s.generateReplaceExisting(ctx, name, key, password, kvps)
		if err == nil {
			return ctx, nil
		}

		out.Errorf(ctx, "Failed to read existing secret. Creating anew. Error: %s", err.Error())
	}

	// generate a completely new secret.
	var sec gopass.Secret
	sec = secrets.New()
	sec.SetPassword(password)
	if u := hasChangeURL(ctx, name); u != "" {
		_ = sec.Set("password-change-url", u)
	}

	if content, found := s.renderTemplateFn(ctx, name, []byte(password)); found {
		nSec := secrets.NewAKV()
		if _, err := nSec.Write(content); err == nil {
			sec = nSec
		} else {
			debug.Log("failed to handle template: %s", err)
		}
	}

	setMetadata(sec, kvps)

	if err := s.Store.Set(ctx, name, sec); err != nil {
		if !errors.Is(err, store.ErrMeaninglessWrite) {
			return ctx, exit.Error(exit.Encrypt, err, "failed to create %q: %s", name, err)
		}
		out.Errorf(ctx, "Password generation somehow obtained the same password as before: you might want to check your system's entropy pool")
	}

	return ctx, nil
}

func hasChangeURL(ctx context.Context, name string) string {
	p := strings.Split(name, "/")
	for i := len(p) - 1; i > 0; i-- {
		if u := pwrules.LookupChangeURL(ctx, p[i]); u != "" {
			return u
		}
	}

	return ""
}

func (s *generateHandler) generateReplaceExisting(ctx context.Context, name, key, password string, kvps map[string]string) (context.Context, error) {
	sec, err := s.getForUpdate(ctx, name)
	if err != nil {
		return ctx, exit.Error(exit.Encrypt, err, "failed to set key %q of %q: %s", key, name, err)
	}

	setMetadata(sec, kvps)
	sec.SetPassword(password)
	if err := s.Store.Set(ctx, name, sec); err != nil {
		if !errors.Is(err, store.ErrMeaninglessWrite) {
			return ctx, exit.Error(exit.Encrypt, err, "failed to set key %q of %q: %s", key, name, err)
		}
		out.Errorf(ctx, "Password generation somehow obtained the same password as before: you might want to check your system's entropy pool")
	}

	return ctx, nil
}

func setMetadata(sec gopass.Secret, kvps map[string]string) {
	for k, v := range kvps {
		debug.Log("setting %s to %s", k, out.Secret(v))
		_ = sec.Set(k, v)
	}
}

// CompleteGenerate implements the completion heuristic for the generate command.
func (s *generateHandler) CompleteGenerate(ctx context.Context, cmd *cli.Command) {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	if cmd.Args().Len() < 1 {
		return
	}
	needle := cmd.Args().Get(0) // nolint:ifshort

	_, err := s.Store.IsInitialized(ctx) // important to make sure the structs are not nil.
	if err != nil {
		out.Errorf(ctx, "Store not initialized: %s", err)

		return
	}

	list, err := s.Store.List(ctx, tree.INF)
	if err != nil {
		return
	}

	if strings.Contains(needle, "/") {
		list = filterPrefix(uniq(extractEmails(list)), path.Base(needle))
	} else {
		list = filterPrefix(uniq(extractDomains(list)), needle)
	}

	for _, v := range list {
		writeCompletionCandidate(v)
	}
}

func extractEmails(list []string) []string {
	results := make([]string, 0, len(list))
	for _, e := range list {
		e = path.Base(e)
		if strings.Contains(e, "@") || strings.Contains(e, "_") {
			results = append(results, e)
		}
	}

	return results
}

var reDomain = regexp.MustCompile(`^(?i)([a-z0-9]+(-[a-z0-9]+)*\.)+[a-z]{2,}$`)

func extractDomains(list []string) []string {
	results := make([]string, 0, len(list))
	for _, e := range list {
		e = path.Base(e)
		if reDomain.MatchString(e) {
			results = append(results, e)
		}
	}

	return results
}

func uniq(in []string) []string {
	set := make(map[string]struct{}, len(in))
	for _, e := range in {
		set[e] = struct{}{}
	}

	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}

	sort.Strings(out)

	return out
}

func filterPrefix(in []string, prefix string) []string {
	out := make([]string, 0, len(in))
	for _, e := range in {
		if strings.HasPrefix(e, prefix) {
			out = append(out, e)
		}
	}

	return out
}

func isStrict(ctx context.Context, cmd *cli.Command) bool {
	if cmd.Bool("strict") {
		return true
	}

	// A store config can turn strict mode on, but not off.
	return config.UserOrStoreBool(ctx, "generate.strict")
}
