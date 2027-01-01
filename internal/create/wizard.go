// Package create provides a credential creation wizard.
package create

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/cui"
	"github.com/gopasspw/gopass/internal/editor"
	"github.com/gopasspw/gopass/internal/hook"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store/root"
	"github.com/gopasspw/gopass/internal/tpl"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/pwgen"
	"github.com/gopasspw/gopass/pkg/pwgen/pwrules"
	"github.com/gopasspw/gopass/pkg/set"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/martinhoefling/goxkcdpwgen/xkcdpwgen"
	"github.com/urfave/cli/v3"
	"go.yaml.in/yaml/v3"
)

const (
	tplPath = ".gopass/create/"
	// minCharset is the smallest character set a template may generate passwords from.
	minCharset = 10
)

// Attribute is a credential attribute that is being asked for
// when populating a template.
type Attribute struct {
	Name         string   `yaml:"name"`
	Type         string   `yaml:"type"`
	Prompt       string   `yaml:"prompt"`
	Charset      string   `yaml:"charset"`
	Min          int      `yaml:"min"`
	Max          int      `yaml:"max"`
	AlwaysPrompt bool     `yaml:"always_prompt"` // always prompt for the crendentials
	Strict       bool     `yaml:"strict"`        // enforce character class rules (all detected classes must be present)
	Options      []string `yaml:"options"`       // selectable values for the "choice" attribute type
	Optional     bool     `yaml:"optional"`      // allow skipping a "password" attribute (e.g. SSO / social login accounts)
}

// Template is an action template for the create wizard.
type Template struct {
	Name       string      `yaml:"name"`
	Priority   int         `yaml:"priority"`
	Prefix     string      `yaml:"prefix"`
	NameFrom   []string    `yaml:"name_from"`
	Welcome    string      `yaml:"welcome"`
	Attributes []Attribute `yaml:"attributes"`
}

// Wizard is the templateable credential creation wizard.
type Wizard struct {
	Templates []Template
}

// New creates a new instance of the wizard. It will parse the user
// supplied templates and add the default templates.
func New(ctx context.Context, s backend.Storage) (*Wizard, error) {
	w := &Wizard{}

	tpls, err := w.parseTemplates(ctx, s)
	if err != nil {
		return w, fmt.Errorf("could not parse templates: %w", err)
	}

	if len(tpls) < 1 {
		// no templates found, write default templates
		if err := w.writeTemplates(ctx, s); err != nil {
			return w, fmt.Errorf("could not write default templates: %w", err)
		}

		// then re-parse them
		tpls, err = w.parseTemplates(ctx, s)
		if err != nil {
			return w, fmt.Errorf("could not parse templates: %w", err)
		}
	}

	// fallback to the default templates if no templates were found
	// even after writing them. this indicates a problem with writing
	// and should be investigated.
	if len(tpls) < 1 {
		out.Error(ctx, "No templates found, falling back to default templates")

		tpls, err = w.parseTemplatesFallback(ctx)
		if err != nil {
			return w, fmt.Errorf("could not parse fallback templates: %w", err)
		}
	}

	w.Templates = tpls

	return w, nil
}

func (w *Wizard) parseTemplatesFallback(_ context.Context) ([]Template, error) {
	parsed := []Template{}
	for _, tpl := range defaultTemplates {
		t := Template{}
		if err := yaml.Unmarshal([]byte(tpl), &t); err != nil {
			return nil, err
		}
		parsed = append(parsed, t)
	}

	return parsed, nil
}

func (w *Wizard) parseTemplates(ctx context.Context, s backend.Storage) ([]Template, error) {
	tpls, err := s.List(ctx, tplPath)
	if err != nil {
		return nil, err
	}

	parsedTpls := []Template{}
	for _, f := range tpls {
		if !strings.HasSuffix(f, ".yml") && !strings.HasSuffix(f, ".yaml") {
			debug.Log("ignoring unknown file extension: %s", f)

			continue
		}
		buf, err := s.Get(ctx, f)
		if err != nil {
			debug.Log("failed to read template %s: %s", f, err)

			continue
		}
		tpl := Template{}
		if err := yaml.Unmarshal(buf, &tpl); err != nil {
			debug.Log("failed to parse template %s: %s", f, err)
			out.Errorf(ctx, "Bad template %s: %s", out.Untrusted(f), out.Untrusted(err.Error()))

			continue
		}

		parsedTpls = append(parsedTpls, tpl)
	}

	sort.Slice(parsedTpls, func(i, j int) bool {
		return parsedTpls[i].Priority < parsedTpls[j].Priority
	})

	return parsedTpls, nil
}

// ActionCallback is the callback for the creation calls to print and copy the credentials.
type ActionCallback func(context.Context, *cli.Command, string, string, bool) error

// Actions returns a list of actions that can be performed on the wizard. The actions directly
// interact with the underlying storage.
func (w *Wizard) Actions(s *root.Store, cb ActionCallback) cui.Actions {
	sort.Slice(w.Templates, func(i, j int) bool {
		return w.Templates[i].Priority < w.Templates[j].Priority
	})

	acts := make(cui.Actions, 0, len(w.Templates))
	for _, tpl := range w.Templates {
		acts = append(acts, cui.Action{
			Name: tpl.Name,
			Fn:   mkActFunc(tpl, s, cb),
		})
	}

	return acts
}

func mkActFunc(tpl Template, s *root.Store, cb ActionCallback) func(context.Context, *cli.Command) error { //nolint:cyclop
	debug.Log("creating action func for %+v, cb: %p", tpl, cb)

	return func(ctx context.Context, cmd *cli.Command) error {
		name := cmd.Args().First()
		store := cmd.String("store")

		// select store.
		if store == "" {
			store = cui.AskForStore(ctx, s)
		}
		ctx = config.WithMount(ctx, store)

		force := cmd.Bool("force")

		if err := hook.Invoke(ctx, "create.pre-hook", name); err != nil {
			return err
		}

		sec := secrets.NewAKV()

		out.Print(ctx, out.UntrustedText(tpl.Welcome))

		// genPW is needed for the callback
		var genPw bool
		// password is needed for the callback
		var password string
		// hostname is needed in later iterations (e.g. password rule lookup)
		var hostname string
		// wantForName is a list of attributes that will be used to build the name
		wantForName := set.Map(tpl.NameFrom)
		// nameParts are the components the name will be built from
		var nameParts []string
		// renderedFor are the names the multiline templates were rendered for
		var renderedFor []string
		// step is only used for printing the progress
		var step int
		for _, v := range tpl.Attributes {
			step++
			k := v.Name

			// if no prompt is set default to the key
			if v.Prompt == "" {
				v.Prompt = strings.ToTitle(k)
			}
			v.Prompt = out.Untrusted(v.Prompt).String()
			shown := out.Untrusted(k)

			switch v.Type {
			case "string":
				sv, err := termio.AskForString(ctx, fmtfn(2, strconv.Itoa(step), v.Prompt), "")
				if err != nil {
					return err
				}
				if v.Min > 0 && len(sv) < v.Min {
					return fmt.Errorf("%s is too short (needs %d)", shown, v.Min)
				}
				if v.Max > 0 && len(sv) > v.Max {
					return fmt.Errorf("%s is too long (at most %d)", shown, v.Max)
				}
				if wantForName[k] {
					nameParts = append(nameParts, sv)
				}
				_ = sec.Set(k, sv)
			case "choice":
				if len(v.Options) < 1 {
					return fmt.Errorf("choice attribute %s has no options", shown)
				}
				act, sel := cui.GetSelection(ctx, fmtfn(2, strconv.Itoa(step), v.Prompt), v.Options)
				if act == "aborted" {
					return exit.Error(exit.Aborted, nil, "user aborted")
				}
				choice := v.Options[sel]
				if wantForName[k] {
					nameParts = append(nameParts, choice)
				}
				_ = sec.Set(k, choice)
			case "multiline":
				ed := editor.Path(ctx, cmd)

				// The final name is not known yet: use the template that applies
				// to this attribute in the folder the secret is created in.
				tplFor := name
				if name == "" || !force {
					tplFor = path.Join(store, tpl.Prefix, k)
					if err := inSelectedStore(s, store, tplFor); err != nil {
						return err
					}
				}
				content, err := renderTemplate(ctx, tplFor, s)
				if err != nil {
					debug.Log("failed to render template for %q: %s", tplFor, err)
				}
				if len(content) > 0 {
					renderedFor = append(renderedFor, tplFor)
				}
				content, err = editor.Invoke(ctx, ed, content)
				if err != nil {
					return exit.Error(exit.Unknown, err, "failed to invoke editor: %s", err)
				}
				// Ensure multiline content is appended to the body without
				// overwriting the password line or concatenating onto a prior line.
				if cur := sec.Bytes(); len(cur) == 0 {
					sec.SetPassword("")
				} else if !bytes.HasSuffix(cur, []byte("\n")) {
					if _, err := sec.Write([]byte("\n")); err != nil {
						return fmt.Errorf("failed to write newline to %s: %w", k, err)
					}
				}
				n, err := sec.Write(content)
				if err != nil {
					return fmt.Errorf("failed to write %d bytes to %s: %w", n, k, err)
				}
			case "hostname":
				var def string
				if k == "username" {
					def = config.String(ctx, "create.default-username")
				}
				sv, err := termio.AskForString(ctx, fmtfn(2, strconv.Itoa(step), v.Prompt), def)
				if err != nil {
					return err
				}
				hostname = extractHostname(sv)
				if hostname == "" {
					return fmt.Errorf("cannot parse URL %s", sv)
				}
				if wantForName[k] {
					nameParts = append(nameParts, hostname)
				}
				if u := pwrules.LookupChangeURL(ctx, hostname); u != "" {
					_ = sec.Set("password-change-url", u)
				}
				_ = sec.Set(k, sv)
			case "password":
				var err error
				// Optional passwords let a single template cover accounts that
				// authenticate without a stored password (e.g. login via Google /
				// SSO / social login). When the user declines, we skip prompting
				// and leave the password empty instead of storing a blank one.
				if v.Optional {
					var hasPw bool
					hasPw, err = termio.AskForBool(ctx, fmtfn(2, strconv.Itoa(step), "Does this account have a password? (No for SSO / social login)"), true)
					if err != nil {
						return err
					}
					if !hasPw {
						continue
					}
				}
				if !v.AlwaysPrompt {
					genPw, err = termio.AskForBool(ctx, fmtfn(2, strconv.Itoa(step), "Generate Password?"), true)
					if err != nil {
						return err
					}
				}

				if genPw { //nolint:nestif
					password, err = generatePassword(ctx, hostname, v.Charset, v.Strict)
					if err != nil {
						return err
					}
				} else {
					password, err = termio.AskForPassword(ctx, v.Prompt, true)
					if err != nil {
						return err
					}
					if v.Min > 0 && len(password) < v.Min {
						return fmt.Errorf("%s is too short (needs %d)", shown, v.Min)
					}
					if v.Max > 0 && len(password) > v.Max {
						return fmt.Errorf("%s is too long (at most %d)", shown, v.Max)
					}
				}

				sec.SetPassword(password)
			}
		}

		// now we can generate a name. If it's already take we can the user for an alternative
		// name.

		// make sure the store is properly separated from the name.
		if store != "" {
			store += "/"
		}

		// by default create will generate a name for the secret based on the user
		// input. Only when the force flag is given it will accept a secrets path
		// as the first argument.
		if name == "" || !force {
			for i, s := range nameParts {
				nameParts[i] = fsutil.CleanFilename(s)
			}
			name = fmt.Sprintf("%s%s/%s", store, tpl.Prefix, path.Join(nameParts...))
			if err := inSelectedStore(s, store, name); err != nil {
				return err
			}
		}
		if force && !strings.HasPrefix(name, store) {
			out.Warningf(ctx, "User supplied secret name %q does not match requested mount %q. Ignoring store flag.", out.Untrusted(name), out.Untrusted(store))
		}

		if err := s.ValidateSecretName(name); err != nil {
			return fmt.Errorf("invalid secret name %q: %w", name, err)
		}

		// force will also override the check for existing entries.
		if s.Exists(ctx, name) && !force {
			step++
			var err error
			name, err = resolveDuplicateName(ctx, s, name, step)
			if err != nil {
				return err
			}
		}

		// A template only reads secrets of the recipients it was rendered for
		// when templates.read-secrets is enabled.
		for _, tplFor := range renderedFor {
			if config.UserBool(ctx, "templates.read-secrets") && !readsAll(ctx) && !s.SameRecipientScope(ctx, tplFor, name) {
				return fmt.Errorf("the template for %q can not be used for %q: the recipients differ", tplFor, name)
			}
		}

		if err := s.Set(ctxutil.WithCommitMessage(ctx, "Create new entry"), name, sec); err != nil {
			return fmt.Errorf("failed to set %q: %w", name, err)
		}
		out.OKf(ctx, "Credentials saved to %q", out.Untrusted(name))

		return cb(ctx, cmd, name, password, genPw)
	}
}

// inSelectedStore returns an error if name, which is built from the prefix
// and the attribute names of a template, is not in the selected store.
func inSelectedStore(s *root.Store, store, name string) error {
	// A template lookup resolves the name the same way.
	clean := path.Clean(strings.TrimLeft(filepath.ToSlash(name), "/"))
	if got, want := s.MountPoint(clean), s.MountPoint(strings.TrimSuffix(store, "/")); got != want {
		return fmt.Errorf("the template places %q in the store %q, not in the selected store %q", name, got, want)
	}

	return nil
}

// readsAll reports whether the user lets store templates read every secret.
func readsAll(ctx context.Context) bool {
	return config.UserBool(ctx, "templates.read-all-secrets")
}

func renderTemplate(ctx context.Context, name string, s *root.Store) ([]byte, error) {
	tName, tmpl, found := s.LookupTemplate(ctx, name)
	if !found {
		debug.Log("No template found for %s", name)

		return nil, nil
	}

	tmplStr := strings.TrimSpace(string(tmpl))
	if tmplStr == "" {
		debug.Log("Skipping empty template %q, for %s", tName, name)

		return nil, nil
	}

	var nc []byte
	var err error
	switch {
	case readsAll(ctx):
		nc, err = tpl.Execute(ctx, string(tmpl), name, nil, s)
	case config.UserBool(ctx, "templates.read-secrets"):
		nc, err = tpl.Execute(ctx, string(tmpl), name, nil, s.RecipientScope(name))
	default:
		nc, err = tpl.ExecutePublic(ctx, string(tmpl), name, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to execute template %q: %w", tName, err)
	}

	return nc, nil
}

func resolveDuplicateName(ctx context.Context, s *root.Store, name string, step int) (string, error) {
	newName, err := termio.AskForString(ctx, fmtfn(2, strconv.Itoa(step), "Secret already exists. Choose another path or enter to overwrite"), name)
	if err != nil {
		return "", err
	}
	if err := s.ValidateSecretName(newName); err != nil {
		return "", fmt.Errorf("invalid secret name %q: %w", newName, err)
	}
	if newName == name || !s.Exists(ctx, newName) {
		return newName, nil
	}
	ok, err := termio.AskForBool(ctx, fmt.Sprintf("Secret %q already exists. Overwrite?", newName), false)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", exit.Error(exit.Aborted, nil, "user aborted")
	}

	return newName, nil
}

// distinct returns the bytes of s without repetitions, in order. The
// generator picks single bytes, so bytes are what must not repeat.
func distinct(s string) string {
	var seen [256]bool

	out := make([]byte, 0, len(s))
	for i := range len(s) {
		if !seen[s[i]] {
			seen[s[i]] = true
			out = append(out, s[i])
		}
	}

	return string(out)
}

// generatePassword will walk through the password generation steps.
func generatePassword(ctx context.Context, hostname, charset string, strict bool) (string, error) {
	defaultLength, _ := config.DefaultPasswordLengthFromEnv(ctx)

	if charset != "" {
		// The charset comes from a template in the store. Weighted or tiny
		// charsets would make the password predictable.
		charset = distinct(charset)
		if len(charset) < minCharset {
			return "", fmt.Errorf("the charset of this template has %d distinct characters, need at least %d", len(charset), minCharset)
		}

		length, err := termio.AskForInt(ctx, fmtfn(4, "a", "How long?"), 4)
		if err != nil {
			return "", err
		}
		if length < 1 {
			return "", fmt.Errorf("password length must be at least 1")
		}

		if strict {
			return pwgen.GeneratePasswordCharsetStrict(length, charset)
		}

		return pwgen.GeneratePasswordCharset(length, charset), nil
	}

	if _, found := pwrules.LookupRule(ctx, hostname); found {
		out.Noticef(ctx, "Using password rules for %s ...", out.Untrusted(hostname))
		length, err := termio.AskForInt(ctx, fmtfn(4, "b", "How long?"), defaultLength)
		if err != nil {
			return "", err
		}

		pw := pwgen.NewCrypticForDomain(ctx, length, hostname).Password()
		if pw == "" {
			return "", fmt.Errorf("failed to generate password for %s", out.Untrusted(hostname))
		}

		return pw, nil
	}

	xkcd, err := termio.AskForBool(ctx, fmtfn(4, "a", "Human-pronounceable passphrase?"), false)
	if err != nil {
		return "", err
	}
	if xkcd {
		return generatePasswordXKCD(ctx)
	}

	length, err := termio.AskForInt(ctx, fmtfn(4, "b", "How long?"), defaultLength)
	if err != nil {
		return "", err
	}

	symbols, err := termio.AskForBool(ctx, fmtfn(4, "c", "Include symbols?"), config.UserOrStoreBool(ctx, "generate.symbols"))
	if err != nil {
		return "", err
	}

	corp, err := termio.AskForBool(ctx, fmtfn(4, "d", "Strict rules?"), config.UserOrStoreBool(ctx, "generate.strict"))
	if err != nil {
		return "", err
	}
	if corp {
		return pwgen.GeneratePasswordWithAllClasses(length, symbols)
	}

	return pwgen.GeneratePassword(length, symbols), nil
}

func generatePasswordXKCD(ctx context.Context) (string, error) {
	length, err := termio.AskForInt(ctx, fmtfn(4, "b", "How many words?"), config.UserOrStoreInt(ctx, "pwgen.xkcd-len", config.DefaultXKCDLength))
	if err != nil {
		return "", err
	}
	if length < 1 {
		length = config.DefaultXKCDLength
	}

	g := xkcdpwgen.NewGenerator()
	g.SetNumWords(length)

	if sv := config.String(ctx, "pwgen.xkcd-sep"); sv != "" {
		g.SetDelimiter(sv)
	}

	g.SetCapitalize(config.Bool(ctx, "pwgen.xkcd-capitalize"))
	g.SetRandomNumbers(config.Bool(ctx, "pwgen.xkcd-numbers"))

	if sv := config.String(ctx, "pwgen.xkcd-lang"); sv != "" {
		if err := g.UseLangWordlist(sv); err != nil {
			return "", fmt.Errorf("failed to use wordlist for lang %s: %w", sv, err)
		}
	}

	return g.GeneratePasswordString(), nil
}
