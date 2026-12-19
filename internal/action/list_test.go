package action

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"testing"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestList(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		stdout = os.Stdout
		out.Stdout = os.Stdout
	}()
	color.NoColor = true

	require.NoError(t, act.List(ctx, gptest.CliCtx(ctx, t)))
	want := `gopass
└── foo

`
	assert.Equal(t, want, buf.String())
	buf.Reset()

	// add foo/bar and list folder foo
	sec := secrets.NewAKV()
	sec.SetPassword("123")
	require.NoError(t, sec.Set("bar", "zab"))
	require.NoError(t, act.Store.Set(ctx, "foo/bar", sec))
	buf.Reset()

	require.NoError(t, act.List(ctx, gptest.CliCtx(ctx, t, "foo")))
	want = `foo/
└── bar

`
	assert.Equal(t, want, buf.String())
	buf.Reset()

	// list --flat foo
	require.NoError(t, act.List(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"flat": "true"}, "foo")))
	want = `foo/bar
`
	assert.Equal(t, want, buf.String())
	buf.Reset()

	// list --folders

	// add more folders and subfolders
	sec = secrets.NewAKV()
	sec.SetPassword("123")
	require.NoError(t, act.Store.Set(ctx, "foo/zen/bar", sec))
	require.NoError(t, act.Store.Set(ctx, "foo2/bar2", sec))
	buf.Reset()

	require.NoError(t, act.List(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"folders": "true"})))
	want = `foo/
foo/zen/
foo2/
`
	assert.Equal(t, want, buf.String())
	buf.Reset()

	// add shadowed entry
	sec = secrets.NewAKV()
	sec.SetPassword("123")
	require.NoError(t, act.Store.Set(ctx, "foo/zen", sec))
	buf.Reset()

	require.NoError(t, act.List(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"flat": "true"})))
	want = `foo
foo/bar
foo/zen
foo/zen/bar
foo2/bar2
`
	assert.Equal(t, want, buf.String())
	buf.Reset()

	require.NoError(t, act.List(ctx, gptest.CliCtx(ctx, t, "foo")))
	want = `foo/
├── bar
└── zen/ (shadowed)
    └── bar

`
	assert.Equal(t, want, buf.String())
	buf.Reset()

	require.NoError(t, act.Store.Link(ctx, "foo/bar", "foo/link"))
	require.NoError(t, act.List(ctx, gptest.CliCtx(ctx, t, "foo")))
	want = `foo/
├── bar
├── link -> foo/bar
└── zen/ (shadowed)
    └── bar

`
	assert.Equal(t, want, buf.String())
	buf.Reset()

	// list not-present
	require.Error(t, act.List(ctx, gptest.CliCtx(ctx, t, "not-present")))
	buf.Reset()

	// list --json
	require.NoError(t, act.List(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"json": "true"})))
	var jsonOut []string
	require.NoError(t, json.Unmarshal(buf.Bytes(), &jsonOut))
	assert.Contains(t, jsonOut, "foo")
	buf.Reset()
}

func TestListLimit(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		stdout = os.Stdout
		out.Stdout = os.Stdout
	}()
	color.NoColor = true

	require.NoError(t, act.List(ctx, gptest.CliCtx(ctx, t)))
	want := `gopass
└── foo

`
	sec := secrets.NewAKV()
	sec.SetPassword("123")
	require.NoError(t, act.Store.Set(ctx, "foo/bar", sec))
	require.NoError(t, act.Store.Set(ctx, "foo/zen/baz/bar", sec))
	require.NoError(t, act.Store.Set(ctx, "foo2/bar2", sec))
	assert.Equal(t, want, buf.String())
	buf.Reset()

	t.Run("folders-limit-0", func(t *testing.T) {
		require.NoError(t, act.List(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"folders": "true", "limit": "0"})))
		want = `foo/
foo2/
`
		assert.Equal(t, want, buf.String())
		buf.Reset()
	})

	t.Run("folders-limit-1", func(t *testing.T) {
		require.NoError(t, act.List(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"folders": "true", "limit": "1"})))
		want = `foo/
foo/zen/
foo2/
`
		assert.Equal(t, want, buf.String())
		buf.Reset()
	})

	t.Run("folders-limit--1", func(t *testing.T) {
		require.NoError(t, act.List(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"folders": "true", "limit": "-1"})))
		want = `foo/
foo/zen/
foo/zen/baz/
foo2/
`
		assert.Equal(t, want, buf.String())
		buf.Reset()
	})

	t.Run("flat-limit--1", func(t *testing.T) {
		require.NoError(t, act.List(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"flat": "true", "limit": "-1"})))
		want = `foo
foo/bar
foo/zen/baz/bar
foo2/bar2
`
		assert.Equal(t, want, buf.String())
		buf.Reset()
	})

	t.Run("folders-limit-0", func(t *testing.T) {
		require.NoError(t, act.List(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"flat": "true", "limit": "0"})))
		want = `foo
foo2/
`
		assert.Equal(t, want, buf.String())
		buf.Reset()
	})

	t.Run("folders-limit-2", func(t *testing.T) {
		require.NoError(t, act.List(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"flat": "true", "limit": "2"})))
		want = `foo
foo/bar
foo/zen/baz/
foo2/bar2
`

		assert.Equal(t, want, buf.String())
		buf.Reset()
	})
}

func TestRedirectPager(t *testing.T) {
	ctx := config.NewContextInMemory()

	var buf *bytes.Buffer
	var subtree *tree.Root

	cfg := config.NewInMemory()
	ctx = cfg.WithConfig(ctx)

	// no pager
	require.NoError(t, cfg.Set("", "core.nopager", "true"))
	so, buf := redirectPager(ctx, subtree)
	assert.Nil(t, buf)
	assert.NotNil(t, so)

	// no term
	require.NoError(t, cfg.Set("", "core.nopager", "false"))
	so, buf = redirectPager(ctx, subtree)
	assert.Nil(t, buf)
	assert.NotNil(t, so)
}

func TestPagerWhitespaceAndMissingBinary(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	origStdout := stdout
	stdout = buf
	t.Cleanup(func() {
		stdout = origStdout
	})

	t.Run("whitespace-only PAGER does not panic", func(t *testing.T) {
		buf.Reset()
		t.Setenv("PAGER", "   \t  ")

		require.NotPanics(t, func() {
			err := act.search.pager(ctx, bytes.NewBufferString("tree-output\n"))
			require.NoError(t, err)
		})
		assert.Equal(t, "tree-output\n", buf.String())
	})

	t.Run("empty-quoted PAGER does not panic", func(t *testing.T) {
		buf.Reset()
		t.Setenv("PAGER", "''")

		require.NotPanics(t, func() {
			err := act.search.pager(ctx, bytes.NewBufferString("quoted-output\n"))
			require.NoError(t, err)
		})
		assert.Equal(t, "quoted-output\n", buf.String())
	})

	t.Run("missing pager binary fails LookPath cleanly", func(t *testing.T) {
		t.Setenv("PAGER", "definitely_nonexistent_gopass_pager_xyz -R")

		err := act.search.pager(ctx, bytes.NewBufferString("tree-output\n"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
	})
}

func TestListPagerColors(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	sec := secrets.NewAKV()
	sec.SetPassword("123")
	require.NoError(t, act.Store.Set(ctx, "aws/iam", sec))
	require.NoError(t, act.Store.Set(ctx, "aws/iam/foo/bar", sec))

	buf := &bytes.Buffer{}
	origStdout := stdout
	origOutStdout := out.Stdout
	origNoColor := color.NoColor
	stdout = buf
	out.Stdout = buf
	t.Cleanup(func() {
		stdout = origStdout
		out.Stdout = origOutStdout
		color.NoColor = origNoColor
	})

	t.Run("external pager receives plain output without mutating color.NoColor", func(t *testing.T) {
		t.Setenv("PAGER", "less")
		require.NoError(t, act.cfg.Set("", "core.nopager", "false"))
		require.NoError(t, act.cfg.Set("", "output.internal-pager", "false"))

		color.NoColor = false
		buf.Reset()

		var paged string
		act.search.termRowsFn = func() (int, error) { return 2, nil }
		act.search.pagerFn = func(_ context.Context, r io.Reader) error {
			b, err := io.ReadAll(r)
			if err != nil {
				return err
			}
			paged = string(b)

			return nil
		}

		require.NoError(t, act.List(ctx, gptest.CliCtx(ctx, t)))
		assert.Empty(t, buf.String())
		assert.NotEmpty(t, paged)
		assert.NotContains(t, paged, "\x1b[")
		assert.Contains(t, paged, "gopass\n")
		assert.Contains(t, paged, "aws/\n")
		assert.Contains(t, paged, "iam/ (shadowed)\n")
		assert.False(t, color.NoColor, "redirecting to pager must not mutate global color.NoColor")
	})

	t.Run("non-paged output keeps ANSI colors when terminal fits tree", func(t *testing.T) {
		t.Setenv("PAGER", "less")
		require.NoError(t, act.cfg.Set("", "core.nopager", "false"))
		require.NoError(t, act.cfg.Set("", "output.internal-pager", "false"))

		color.NoColor = false
		buf.Reset()

		pagerCalled := false
		act.search.termRowsFn = func() (int, error) { return 50, nil }
		act.search.pagerFn = func(_ context.Context, _ io.Reader) error {
			pagerCalled = true

			return nil
		}

		require.NoError(t, act.List(ctx, gptest.CliCtx(ctx, t)))
		assert.False(t, pagerCalled)
		assert.Contains(t, buf.String(), "\x1b[")
	})

	t.Run("internal ov pager preserves ANSI colors when enabled", func(t *testing.T) {
		t.Setenv("PAGER", "")
		require.NoError(t, act.cfg.Set("", "core.nopager", "false"))
		require.NoError(t, act.cfg.Set("", "output.internal-pager", "true"))

		color.NoColor = false
		buf.Reset()

		var paged string
		act.search.termRowsFn = func() (int, error) { return 2, nil }
		act.search.pagerFn = func(_ context.Context, r io.Reader) error {
			b, err := io.ReadAll(r)
			if err != nil {
				return err
			}
			paged = string(b)

			return nil
		}

		require.NoError(t, act.List(ctx, gptest.CliCtx(ctx, t)))
		assert.Empty(t, buf.String())
		assert.Contains(t, paged, "\x1b[")

		color.NoColor = true
		paged = ""
		require.NoError(t, act.List(ctx, gptest.CliCtx(ctx, t)))
		assert.NotContains(t, paged, "\x1b[")
	})
}
