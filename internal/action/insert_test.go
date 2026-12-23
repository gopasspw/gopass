package action

import (
	"bytes"
	"os"
	"testing"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInsert(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	require.NoError(t, act.cfg.Set("", "generate.autoclip", "true"))

	buf := &bytes.Buffer{}
	out.Stdout = buf
	color.NoColor = true
	defer func() {
		out.Stdout = os.Stdout
	}()

	t.Run("insert bar", func(t *testing.T) {
		require.NoError(t, act.Insert(ctx, gptest.CliCtx(ctx, t, "bar")))
		buf.Reset()
	})

	t.Run("insert bar baz", func(t *testing.T) {
		require.NoError(t, act.Insert(ctx, gptest.CliCtx(ctx, t, "bar", "baz")))
		buf.Reset()
	})

	t.Run("insert baz via stdin w/o newline", func(t *testing.T) {
		require.NoError(t, act.insertStdin(ctx, "baz", []byte("foobar"), false))
		buf.Reset()

		require.NoError(t, act.show(ctx, gptest.CliCtx(ctx, t), "baz", false))
		assert.Equal(t, "foobar\n", buf.String())
		buf.Reset()
	})

	t.Run("insert baz via stdin w/ newline", func(t *testing.T) {
		require.NoError(t, act.insertStdin(ctx, "baz", []byte("foobar\n"), false))
		buf.Reset()

		require.NoError(t, act.show(ctx, gptest.CliCtx(ctx, t), "baz", false))
		assert.Equal(t, "foobar\n", buf.String())
		buf.Reset()
	})

	t.Run("insert baz via stdin w/ yaml", func(t *testing.T) {
		require.NoError(t, act.insertStdin(ctx, "baz", []byte("foobar\n---\nuser: name\nother: meh"), false))
		buf.Reset()

		require.NoError(t, act.show(ctx, gptest.CliCtx(ctx, t), "baz", false))
		assert.Equal(t, "foobar\n---\nuser: name\nother: meh\n", buf.String())
		buf.Reset()
	})

	t.Run("insert baz via stdin w/ k-v", func(t *testing.T) {
		in := "foobar\ninvalid key-value\nOther: meh\nUser: name\nbody text\n"
		require.NoError(t, act.insertStdin(ctx, "baz", []byte(in), false))
		buf.Reset()

		require.NoError(t, act.show(ctx, gptest.CliCtx(ctx, t), "baz", false))
		assert.Equal(t, in, buf.String())
		buf.Reset()
	})

	t.Run("insert zab#key", func(t *testing.T) {
		ctx = ctxutil.WithInteractive(ctx, false)
		require.NoError(t, act.cfg.Set("", "show.safecontent", "true"))
		require.NoError(t, act.insertYAML(ctx, "zabkey", "key", []byte("foobar"), nil))
		require.NoError(t, act.show(ctx, gptest.CliCtx(ctx, t), "zabkey", false))
		assert.Contains(t, buf.String(), "key: foobar")
		buf.Reset()
	})

	t.Run("insert --multiline bar baz", func(t *testing.T) {
		require.NoError(t, act.Insert(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"multiline": "true"}, "bar", "baz")))
		buf.Reset()
	})

	t.Run("insert key:value", func(t *testing.T) {
		require.NoError(t, act.Insert(ctx, gptest.CliCtxWithFlags(ctx, t, nil, "keyvaltest", "baz:val")))
		require.NoError(t, act.show(ctx, gptest.CliCtx(ctx, t), "keyvaltest", false))
		assert.Contains(t, buf.String(), "baz: val")
		buf.Reset()
	})

	t.Run("insert baz via stdin w/ yaml and input parsing and safecontent", func(t *testing.T) {
		require.NoError(t, act.insertStdin(ctx, "baz", []byte("foobar\n---\nuser: name\nother: 0123"), false))
		buf.Reset()

		require.NoError(t, act.show(ctx, gptest.CliCtx(ctx, t), "baz", false))
		assert.Equal(t, "other: 0123\nuser: name", buf.String())
		buf.Reset()
	})

	t.Run("insert baz via stdin w/ yaml", func(t *testing.T) {
		require.NoError(t, act.cfg.Set("", "show.safecontent", "false"))
		require.NoError(t, act.insertStdin(ctx, "baz", []byte("foobar\n---\nuser: name\nother: 0123"), false))
		buf.Reset()

		require.NoError(t, act.show(ctx, gptest.CliCtx(ctx, t), "baz", false))
		assert.Equal(t, "foobar\n---\nuser: name\nother: 0123\n", buf.String())
		buf.Reset()
	})
}

func TestInsertStdin(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = ctxutil.WithStdin(ctx, true)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	require.NoError(t, act.cfg.Set("", "generate.autoclip", "false"))

	buf := &bytes.Buffer{}
	ibuf := &bytes.Buffer{}
	out.Stdout = buf
	stdin = ibuf
	color.NoColor = true
	defer func() {
		out.Stdout = os.Stdout
		stdin = os.Stdin
	}()

	ibuf.WriteString("foobar")
	require.Error(t, act.insert(ctx, gptest.CliCtx(ctx, t), "foo", "", false, false, false, false, nil))
	ibuf.Reset()
	buf.Reset()

	// force
	ibuf.WriteString("foobar")
	require.NoError(t, act.insert(ctx, gptest.CliCtx(ctx, t), "foo", "", false, false, true, false, nil))
	ibuf.Reset()
	buf.Reset()

	// append
	ibuf.WriteString("foobar")
	require.NoError(t, act.insert(ctx, gptest.CliCtx(ctx, t), "foo", "", false, false, false, true, nil))
	ibuf.Reset()
	buf.Reset()

	// echo
	ibuf.WriteString("foobar")
	require.NoError(t, act.insert(ctx, gptest.CliCtx(ctx, t), "bar", "", true, false, false, false, nil))
	ibuf.Reset()
	buf.Reset()

	// multiline
	ibuf.WriteString("foobar")
	require.NoError(t, act.insert(ctx, gptest.CliCtx(ctx, t), "baz", "", false, true, false, false, nil))
	ibuf.Reset()
	buf.Reset()

	// key-value pairs from the command line
	for _, tc := range []struct {
		name  string
		flags map[string]string
		old   string
		in    string
		want  string
	}{
		{
			name: "new",
			in:   "foobar\n",
			want: "foobar\nuser: bob\n",
		},
		{
			name: "existing-key",
			in:   "foobar\nuser: alice\nother: meh\n",
			want: "foobar\nuser: bob\nother: meh\n",
		},
		{
			name: "yaml-nested-key",
			in:   "foobar\n---\nnested:\n  user: alice\n",
			want: "foobar\n---\nnested:\n  user: alice\nuser: bob\n",
		},
		{
			name:  "append",
			flags: map[string]string{"append": "true"},
			old:   "foobar\nother: meh\n",
			in:    "user: alice\n",
			want:  "foobar\nother: meh\nuser: bob\n",
		},
	} {
		t.Run("key=value "+tc.name, func(t *testing.T) {
			defer ibuf.Reset()

			if tc.old != "" {
				ibuf.WriteString(tc.old)
				require.NoError(t, act.Insert(ctx, gptest.CliCtx(ctx, t, tc.name)))
				ibuf.Reset()
			}

			ibuf.WriteString(tc.in)
			require.NoError(t, act.Insert(ctx, gptest.CliCtxWithFlags(ctx, t, tc.flags, tc.name, "user=bob")))

			sec, err := act.Store.Get(ctx, tc.name)
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(sec.Bytes()))
		})
	}

	// key
	ctx = ctxutil.WithInteractive(ctx, false)
	for _, in := range []string{"foobar", "foobar\n", "foobar\r\n"} {
		ibuf.WriteString(in)
		require.NoError(t, act.insert(ctx, gptest.CliCtx(ctx, t), "zab", "key", false, false, true, false, nil), "input %q", in)
		ibuf.Reset()
		buf.Reset()

		sec, err := act.Store.Get(ctx, "zab")
		require.NoError(t, err)
		val, found := sec.Get("key")
		assert.True(t, found)
		assert.Equal(t, "foobar", val, "input %q", in)
	}

	// key, only one trailing newline is removed
	for _, in := range []string{"foo\nbar\n", "foobar\n\n"} {
		ibuf.WriteString(in)
		require.ErrorContains(t, act.insert(ctx, gptest.CliCtx(ctx, t), "zab", "key", false, false, true, false, nil), "newline", "input %q", in)
		ibuf.Reset()
		buf.Reset()
	}
}

func TestMountNameRejected(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	require.NoError(t, u.InitStore("sub"))
	require.NoError(t, act.Store.AddMount(ctx, "sub", u.StoreDir("sub")))

	buf := &bytes.Buffer{}
	out.Stdout = buf
	color.NoColor = true
	defer func() {
		out.Stdout = os.Stdout
	}()

	t.Run("insert mount name", func(t *testing.T) {
		err := act.Insert(ctx, gptest.CliCtx(ctx, t, "sub"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mount point")
	})

	t.Run("insert mount name with trailing slash", func(t *testing.T) {
		err := act.Insert(ctx, gptest.CliCtx(ctx, t, "sub/"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mount point")
	})

	t.Run("edit --create mount name", func(t *testing.T) {
		err := act.Edit(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"create": "true"}, "sub"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mount point")
	})

	t.Run("generate mount name", func(t *testing.T) {
		err := act.Generate(ctx, gptest.CliCtx(ctx, t, "sub", "16"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mount point")
	})

	t.Run("insert inside mount still works", func(t *testing.T) {
		require.NoError(t, act.Insert(ctx, gptest.CliCtx(ctx, t, "sub/secret")))
		assert.True(t, act.Store.Exists(ctx, "sub/secret"))
	})
}
