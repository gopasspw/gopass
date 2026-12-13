package create

import (
	"context"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	_ "github.com/gopasspw/gopass/internal/backend/crypto"
	_ "github.com/gopasspw/gopass/internal/backend/storage"
	"github.com/gopasspw/gopass/internal/config"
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
	}{
		{desc: "digits", charset: "0123456789"},
		{desc: "digits, strict", charset: "0123456789", strict: true},
		{desc: "repeated characters", charset: "aaaaaaaaaaaaaaaaaaaa0123456789"},
		{desc: "repeated characters, strict", charset: "aaaaaaaaaaaaaaaaaaaa0123456789", strict: true},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			pw, err := generatePassword(ctx, "", tc.charset, tc.strict)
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

// newStore returns a root store with the plain crypto backend and a mount
// named mount.
func newStore(t *testing.T, mount string) (context.Context, *root.Store) {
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
	require.NoError(t, u.InitStore(mount))
	require.NoError(t, rs.AddMount(ctx, mount, u.StoreDir(mount)))

	return ctx, rs
}

func TestRenderTemplate(t *testing.T) {
	for _, tc := range []struct {
		desc     string
		template string // template of the folder "sub/ok"; empty: none
		want     string
		wantErr  bool
	}{
		{desc: "no template"},
		{desc: "blank template", template: " \n"},
		{desc: "template reads a secret of its store", template: `{{ getpw "sub/other" }}`, want: "pw-sub/other"},
		{desc: "template does not parse", template: `{{ nosuchfunc }}`, wantErr: true},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			ctx, rs := newStore(t, "sub")

			sec := secrets.New()
			sec.SetPassword("pw-sub/other")
			require.NoError(t, rs.Set(ctx, "sub/other", sec))
			if tc.template != "" {
				require.NoError(t, rs.SetTemplate(ctx, "sub/ok", []byte(tc.template)))
			}

			got, err := renderTemplate(ctx, "sub/ok/comment", rs)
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
		name    string
		prefix  string
		options []string
		want    string
	}{
		{name: "prefix", prefix: "misc", options: []string{"entry"}, want: "work/misc/entry"},
		{name: "nested prefix", prefix: "misc/web", options: []string{"entry"}, want: "work/misc/web/entry"},
		{name: "first option is the default", prefix: "misc", options: []string{"first", "second"}, want: "work/misc/first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, rs := newStore(t, "work")

			var created string
			cb := func(_ context.Context, _ *cli.Command, name, _ string, _ bool) error {
				created = name

				return nil
			}

			tpl := Template{
				Prefix:     tc.prefix,
				NameFrom:   []string{"kind"},
				Attributes: []Attribute{{Name: "kind", Type: "choice", Options: tc.options}},
			}
			cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{"store": "work"})

			require.NoError(t, mkActFunc(tpl, rs, cb)(ctx, cmd))
			assert.Equal(t, tc.want, created, "name passed to the callback")
			assert.True(t, rs.Exists(ctx, tc.want), "Exists(%q)", tc.want)
		})
	}
}
