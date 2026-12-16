package action

import (
	"bytes"
	"os"
	"testing"

	"github.com/fatih/color"
	_ "github.com/gopasspw/gopass/internal/backend/crypto"
	_ "github.com/gopasspw/gopass/internal/backend/storage"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTemplates(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	color.NoColor = true
	defer func() {
		stdout = os.Stdout
		out.Stdout = os.Stdout
	}()

	t.Run("display empty template tree", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.TemplatesPrint(ctx, gptest.CliCtx(ctx, t, "foo")))
		assert.Equal(t, "gopass\n\n", buf.String())
	})

	t.Run("add template", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.Store.SetTemplate(ctx, "foo", []byte("foobar")))
		require.NoError(t, act.TemplatesPrint(ctx, gptest.CliCtx(ctx, t, "foo")))
		want := `gopass
└── foo

`
		assert.Contains(t, buf.String(), want)
	})

	t.Run("complete templates", func(t *testing.T) {
		defer buf.Reset()
		act.TemplatesComplete(ctx, gptest.CliCtx(ctx, t, "foo"))
		assert.Equal(t, "foo\n", buf.String())
	})

	t.Run("print template", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.TemplatePrint(ctx, gptest.CliCtx(ctx, t, "foo")))
		assert.Equal(t, "foobar\n", buf.String())
	})

	t.Run("edit template", func(t *testing.T) {
		defer buf.Reset()
		require.Error(t, act.TemplateEdit(ctx, gptest.CliCtx(ctx, t, "foo")))
	})

	t.Run("remove template", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.TemplateRemove(ctx, gptest.CliCtx(ctx, t, "foo")))
	})
}

func TestRenderTemplate(t *testing.T) {
	for _, tc := range []struct {
		desc        string
		folder      string // folder of the template; empty: "sub/ok"
		template    string // template of the folder; empty: none
		readSecrets bool   // set templates.read-secrets
		readAll     bool   // set templates.read-all-secrets
		want        string
		wantUsed    bool
	}{
		{desc: "no template", want: "content"},
		{desc: "blank template", template: " \n", want: "content"},
		{desc: "template lookup disabled by default", template: `{{ getpw "sub/other" }}`, want: "content"},
		{desc: "template reads a secret of its store when read-secrets set", template: `{{ getpw "sub/other" }}`, readSecrets: true, want: "pw-sub/other", wantUsed: true},
		{desc: "template does not parse", template: `{{ nosuchfunc }}`, want: "content"},
		{desc: "template reads a secret of another store with read-secrets set", folder: "sub", template: `{{ getpw "own" }}`, readSecrets: true, want: "content"},
		{
			desc:     "template reads a secret of another store, read-all-secrets set",
			folder:   "sub",
			template: `{{ getpw "own" }}`,
			readAll:  true,
			want:     "pw-own",
			wantUsed: true,
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			u := gptest.NewUnitTester(t)

			ctx := config.NewContextInMemory()
			ctx = ctxutil.WithAlwaysYes(ctx, true)
			ctx = ctxutil.WithTerminal(ctx, false)

			act, err := newMock(ctx, u.StoreDir(""))
			require.NoError(t, err)
			ctx = act.cfg.WithConfig(ctx)

			buf := &bytes.Buffer{}
			out.Stdout = buf
			stdout = buf
			t.Cleanup(func() {
				stdout = os.Stdout
				out.Stdout = os.Stdout
			})

			require.NoError(t, u.InitStore("sub"))
			require.NoError(t, act.Store.AddMount(ctx, "sub", u.StoreDir("sub")))

			for _, name := range []string{"own", "sub/other"} {
				sec := secrets.New()
				sec.SetPassword("pw-" + name)
				require.NoError(t, act.Store.Set(ctx, name, sec))
			}
			if tc.folder == "" {
				tc.folder = "sub/ok"
			}
			if tc.template != "" {
				require.NoError(t, act.Store.SetTemplate(ctx, tc.folder, []byte(tc.template)))
			}
			if tc.readSecrets {
				require.NoError(t, act.cfg.SetEnv("templates.read-secrets", "true"))
			}
			if tc.readAll {
				require.NoError(t, act.cfg.SetEnv("templates.read-all-secrets", "true"))
			}

			got, used := act.templates.renderTemplate(ctx, tc.folder+"/new", []byte("content"))
			assert.Equal(t, tc.want, string(got), "renderTemplate content")
			assert.Equal(t, tc.wantUsed, used, "renderTemplate used")
		})
	}
}
