package create

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	_ "github.com/gopasspw/gopass/internal/backend/crypto"
	_ "github.com/gopasspw/gopass/internal/backend/storage"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store/mockstore/inmem"
	"github.com/gopasspw/gopass/internal/store/root"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/pwgen"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
	"go.yaml.in/yaml/v3"
)

type fakeSetter struct{}

func (f *fakeSetter) Set(ctx context.Context, name string, content []byte) error {
	return nil
}

func (f *fakeSetter) Add(ctx context.Context, args ...string) error {
	return nil
}

func (f *fakeSetter) TryAdd(ctx context.Context, args ...string) error {
	return nil
}

func (f *fakeSetter) Commit(ctx context.Context, msg string) error {
	return nil
}

func (f *fakeSetter) TryCommit(ctx context.Context, msg string) error {
	return nil
}

func TestWrite(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	w := &Wizard{}

	require.NoError(t, w.writeTemplates(ctx, &fakeSetter{}))
}

func TestNew(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	s := inmem.New()
	_ = s.Set(ctx, ".create/pin.yml", []byte(`---
priority: 1
name: "PIN Code (numerical)"
prefix: "pin"
name_from:
  - "authority"
  - "application"
welcome: "🧪 Creating numerical PIN"
attributes:
  - name: "authority"
    type: "string"
    prompt: "Authority"
    min: 1
  - name: "application"
    type: "string"
    prompt: "Entity"
    min: 1
  - name: "password"
    type: "password"
    prompt: "Pin"
    charset: "0123456789"
    min: 1
    max: 64
    always_prompt: true
  - name: "comment"
    type: "string"
`))
	w, err := New(ctx, s)
	require.NoError(t, err)
	require.NotNil(t, w.Templates, "no templates")
	require.Len(t, w.Templates, 1, "wrong number of templates")

	assert.Equal(t, "pin", w.Templates[0].Prefix, "wrong prefix")
	assert.Equal(t, "🧪 Creating numerical PIN", w.Templates[0].Welcome, "wrong welcome")
	assert.Len(t, w.Templates[0].Attributes, 4, "wrong number of attributes")
	assert.Equal(t, "string", w.Templates[0].Attributes[0].Type, "wrong type")
	assert.Equal(t, "Authority", w.Templates[0].Attributes[0].Prompt, "wrong prompt")
	assert.Equal(t, 1, w.Templates[0].Attributes[0].Min, "wrong min")
	assert.Equal(t, 0, w.Templates[0].Attributes[0].Max, "wrong max")
	assert.Equal(t, "string", w.Templates[0].Attributes[1].Type, "wrong type")
	assert.Equal(t, "Entity", w.Templates[0].Attributes[1].Prompt, "wrong prompt")
	assert.Equal(t, 1, w.Templates[0].Attributes[1].Min, "wrong min")
	assert.Equal(t, "password", w.Templates[0].Attributes[2].Type, "wrong type")
	assert.True(t, w.Templates[0].Attributes[2].AlwaysPrompt, "wrong always_prompt")
}

func TestDefaultTemplates(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	w := &Wizard{}

	tpls, err := w.parseTemplatesFallback(ctx)
	require.NoError(t, err)
	require.Len(t, tpls, len(defaultTemplates))

	// find the SSO / passwordless template and validate it models a
	// passwordless account: no password attribute, plus a login-method choice.
	var sso *Template
	for i := range tpls {
		if tpls[i].Prefix == "websites" && len(tpls[i].Attributes) > 0 {
			for _, a := range tpls[i].Attributes {
				if a.Name == "login-method" {
					sso = &tpls[i]

					break
				}
			}
		}
		if sso != nil {
			break
		}
	}
	require.NotNil(t, sso, "no SSO / passwordless template found")

	for _, a := range sso.Attributes {
		assert.NotEqual(t, "password", a.Type, "SSO template must not contain a password attribute")
	}

	var lm *Attribute
	for i := range sso.Attributes {
		if sso.Attributes[i].Name == "login-method" {
			lm = &sso.Attributes[i]

			break
		}
	}
	require.NotNil(t, lm)
	assert.Equal(t, "choice", lm.Type, "login-method must be a choice")
	assert.Contains(t, lm.Options, "google", "login-method must offer google")
	assert.NotEmpty(t, lm.Options, "choice must have options")
}

func TestOptionalPasswordParses(t *testing.T) {
	t.Parallel()

	tpl := Template{}
	require.NoError(t, yaml.Unmarshal([]byte(`---
name: "optional pw"
prefix: "opt"
attributes:
  - name: "password"
    type: "password"
    optional: true
`), &tpl))
	require.Len(t, tpl.Attributes, 1)
	assert.True(t, tpl.Attributes[0].Optional, "optional flag must round-trip")
}

func TestGeneratePasswordCharset(t *testing.T) {
	ctx := ctxutil.WithAlwaysYes(config.NewContextInMemory(), true)

	for _, tc := range []struct {
		desc    string
		charset string
		strict  bool
		wantErr bool
	}{
		{desc: "digits", charset: "0123456789"},
		{desc: "digits, strict", charset: "0123456789", strict: true},
		{desc: "repeated characters", charset: "aaaaaaaaaaaaaaaaaaaa0123456789"},
		{desc: "repeated characters, strict", charset: "aaaaaaaaaaaaaaaaaaaa0123456789", strict: true},
		{desc: "single character", charset: "a", wantErr: true},
		{desc: "single character, strict", charset: "a", strict: true, wantErr: true},
		{desc: "nine characters", charset: "123456789", wantErr: true},
		{desc: "nine characters, strict", charset: "123456789", strict: true, wantErr: true},
		{desc: "one character repeated", charset: "aaaaaaaaaaaaaaaaaaaab", wantErr: true},
		{desc: "one character repeated, strict", charset: "aaaaaaaaaaaaaaaaaaaab", strict: true, wantErr: true},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			pw, err := generatePassword(ctx, "", tc.charset, tc.strict)
			if tc.wantErr {
				require.Error(t, err)

				return
			}
			require.NoError(t, err)
			assert.Len(t, pw, 4, "generatePassword(%q, %t) = %q", tc.charset, tc.strict, pw)
			assert.Empty(t, strings.Trim(pw, tc.charset), "generatePassword(%q, %t) = %q, want only characters of the charset", tc.charset, tc.strict, pw)
			if !tc.strict {
				return
			}

			// One password can hold every class by chance, twenty cannot.
			for range 20 {
				pw, err := generatePassword(ctx, "", tc.charset, true)
				require.NoError(t, err)
				for _, class := range []string{pwgen.Digits, pwgen.Upper, pwgen.Lower, pwgen.Syms} {
					if strings.ContainsAny(tc.charset, class) {
						assert.True(t, strings.ContainsAny(pw, class), "generatePassword(%q, true) = %q, want a character of %q", tc.charset, pw, class)
					}
				}
			}
		})
	}
}

// Few random passwords match the rules of ubisoft.com at its minimum length, so
// the generator sometimes gives up. That must not become an empty password.
func TestGeneratePasswordForRuleNotEmpty(t *testing.T) {
	t.Setenv("GOPASS_PW_DEFAULT_LENGTH", "8")
	ctx := ctxutil.WithAlwaysYes(config.NewContextInMemory(), true)

	for range 500 {
		pw, err := generatePassword(ctx, "ubisoft.com", "", false)
		if err == nil {
			require.NotEmpty(t, pw)
		}
	}
}

func TestBadTemplateIsNotPrinted(t *testing.T) {
	t.Parallel()

	stderr := &bytes.Buffer{}
	ctx := out.WithWriter(config.NewContextInMemory(), &bytes.Buffer{}, stderr)

	s := inmem.New()
	require.NoError(t, s.Set(ctx, ".create/bad\x1b[2J.yml", []byte("name: [\x1b]0;title\x07\nnot-printed")))

	_, err := New(ctx, s)
	require.NoError(t, err)
	assert.Contains(t, stderr.String(), "Bad template .create/bad[2J.yml: ")
	assert.NotContains(t, stderr.String(), "not-printed")
	assert.NotContains(t, stderr.String(), "\x1b]")
}

func TestDistinct(t *testing.T) {
	assert.Equal(t, "abc", distinct("aabcabc"))
	assert.Empty(t, distinct(""))
}

// newStore returns a root store with the plain crypto backend and the given
// mounts.
func newStore(t *testing.T, mounts ...string) (context.Context, *root.Store) {
	t.Helper()

	u := gptest.NewUnitTester(t)

	cfg := config.NewInMemory()
	require.NoError(t, cfg.SetPath(u.StoreDir("")))

	ctx, err := backend.WithCryptoBackendString(cfg.WithConfig(t.Context()), "plain")
	require.NoError(t, err)
	ctx = ctxutil.WithHidden(ctxutil.WithAlwaysYes(ctx, true), true)

	rs := root.New(cfg)
	_, err = rs.IsInitialized(ctx)
	require.NoError(t, err)
	for _, mount := range mounts {
		require.NoError(t, u.InitStore(mount))
		require.NoError(t, rs.AddMount(ctx, mount, u.StoreDir(mount)))
	}

	return ctx, rs
}

func TestRenderTemplate(t *testing.T) {
	for _, tc := range []struct {
		desc        string
		folder      string // folder of the template; empty: "sub/ok"
		template    string // template of the folder; empty: none
		readSecrets bool   // set templates.read-secrets
		readAll     bool   // set templates.read-all-secrets
		want        string
		wantErr     bool
	}{
		{desc: "no template"},
		{desc: "blank template", template: " \n"},
		{desc: "template lookup disabled by default", template: `{{ getpw "sub/other" }}`, wantErr: true},
		{desc: "template reads a secret of its store when read-secrets set", template: `{{ getpw "sub/other" }}`, readSecrets: true, want: "pw-sub/other"},
		{desc: "template does not parse", template: `{{ nosuchfunc }}`, wantErr: true},
		{desc: "template reads a secret of another store with read-secrets set", folder: "sub", template: `{{ getpw "own" }}`, readSecrets: true, wantErr: true},
		{
			desc:     "template reads a secret of another store, read-all-secrets set",
			folder:   "sub",
			template: `{{ getpw "own" }}`,
			readAll:  true,
			want:     "pw-own",
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			ctx, rs := newStore(t, "sub")

			for _, name := range []string{"own", "sub/other"} {
				sec := secrets.New()
				sec.SetPassword("pw-" + name)
				require.NoError(t, rs.Set(ctx, name, sec))
			}
			if tc.folder == "" {
				tc.folder = "sub/ok"
			}
			if tc.template != "" {
				require.NoError(t, rs.SetTemplate(ctx, tc.folder, []byte(tc.template)))
			}
			if tc.readSecrets {
				cfg, _ := config.FromContext(ctx)
				require.NoError(t, cfg.SetEnv("templates.read-secrets", "true"))
			}
			if tc.readAll {
				cfg, _ := config.FromContext(ctx)
				require.NoError(t, cfg.SetEnv("templates.read-all-secrets", "true"))
			}

			got, err := renderTemplate(ctx, tc.folder+"/comment", rs)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.want, string(got), "renderTemplate with template %q", tc.template)
		})
	}
}

func TestActFuncSecretName(t *testing.T) {
	for _, tc := range []struct {
		name     string
		prefix   string
		nameFrom []string
		options  []string
		want     string
	}{
		{name: "prefix", prefix: "misc", nameFrom: []string{"kind"}, options: []string{"entry"}, want: "work/misc/entry"},
		{name: "nested prefix", prefix: "misc/web", nameFrom: []string{"kind"}, options: []string{"entry"}, want: "work/misc/web/entry"},
		{name: "first option is the default", prefix: "misc", nameFrom: []string{"kind"}, options: []string{"first", "second"}, want: "work/misc/first"},
		{name: "several name parts", prefix: "misc", nameFrom: []string{"kind", "user"}, options: []string{"entry"}, want: "work/misc/entry/admin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, rs := newStore(t, "work")

			var created string
			cb := func(_ context.Context, _ *cli.Command, name, _ string, _ bool) error {
				created = name

				return nil
			}

			tpl := Template{
				Prefix:   tc.prefix,
				NameFrom: tc.nameFrom,
				Attributes: []Attribute{
					{Name: "kind", Type: "choice", Options: tc.options},
					{Name: "user", Type: "choice", Options: []string{"admin"}},
				},
			}
			cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{"store": "work"})

			require.NoError(t, mkActFunc(tpl, rs, cb)(ctx, cmd))
			assert.Equal(t, tc.want, created, "name passed to the callback")
			assert.True(t, rs.Exists(ctx, tc.want), "Exists(%q)", tc.want)
		})
	}
}

func TestTemplatePrefixStaysInSelectedStore(t *testing.T) {
	ctx, rs := newStore(t, "work", "work/shared")

	cb := func(context.Context, *cli.Command, string, string, bool) error { return nil }

	choice := Attribute{Name: "kind", Type: "choice", Options: []string{"entry"}}

	for _, tc := range []struct {
		name   string
		store  string
		prefix string
		first  Attribute
	}{
		{name: "prefix names a mount", store: "work", prefix: "shared", first: choice},
		{name: "prefix leaves the store", store: "work", prefix: "../work/shared", first: choice},
		{name: "prefix leaves the store, multiline", store: "work", prefix: "../work/shared", first: Attribute{Name: "notes", Type: "multiline"}},
		{name: "absolute prefix names a mount", prefix: "/work", first: choice},
		{name: "absolute prefix names a mount, multiline", prefix: "/work", first: Attribute{Name: "notes", Type: "multiline"}},
		// refused before the template of the other store is rendered
		{name: "prefix names a mount, multiline", store: "work", prefix: "shared", first: Attribute{Name: "notes", Type: "multiline"}},
		{name: "attribute name leaves the store", store: "work", prefix: "misc", first: Attribute{Name: "../../other", Type: "multiline"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tpl := Template{Prefix: tc.prefix, NameFrom: []string{"kind"}, Attributes: []Attribute{tc.first}}
			cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{"store": tc.store})

			require.ErrorContains(t, mkActFunc(tpl, rs, cb)(ctx, cmd), "selected store")
			assert.False(t, rs.Exists(ctx, "work/shared/entry"))
			assert.False(t, rs.Exists(ctx, "work/entry"))
		})
	}
}
