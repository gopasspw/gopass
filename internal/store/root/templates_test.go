package root

import (
	"testing"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTemplate(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)
	color.NoColor = true

	rs, err := createRootStore(ctx, u)
	require.NoError(t, err)

	tt, err := rs.TemplateTree(ctx)
	require.NoError(t, err)
	assert.Equal(t, "gopass\n", tt.Format(0))

	assert.False(t, rs.HasTemplate(ctx, "foo"))
	_, err = rs.GetTemplate(ctx, "foo")
	require.Error(t, err)
	require.Error(t, rs.RemoveTemplate(ctx, "foo"))

	require.NoError(t, rs.SetTemplate(ctx, "foo", []byte("foobar")))
	assert.True(t, rs.HasTemplate(ctx, "foo"))

	b, err := rs.GetTemplate(ctx, "foo")
	require.NoError(t, err)
	assert.Equal(t, "foobar", string(b))

	_, b, found := rs.LookupTemplate(ctx, "foo/bar")
	assert.True(t, found)
	assert.Equal(t, "foobar", string(b))
	require.NoError(t, rs.RemoveTemplate(ctx, "foo"))
}

func TestTemplateName(t *testing.T) {
	for in, want := range map[string]string{
		"":                "",
		"/":               "",
		".":               "",
		"foo":             "foo",
		"/sub/tpl":        "sub/tpl",
		"//gone/tpl":      "gone/tpl",
		"x/../gone/tpl":   "gone/tpl",
		"..":              "..",
		"../foo":          "../foo",
		"/../foo":         "../foo",
		"x/../../sub/tpl": "../sub/tpl",
	} {
		assert.Equal(t, want, templateName(in), "templateName(%q)", in)
	}
}

func TestTemplateOutsideStore(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)

	rs, err := createRootStore(ctx, u)
	require.NoError(t, err)

	require.NoError(t, rs.SetTemplate(ctx, "", []byte("root")))
	require.NoError(t, rs.SetTemplate(ctx, "foo", []byte("foo")))

	for _, name := range []string{"..", "../foo", "/../foo", "x/../../foo"} {
		require.Error(t, rs.SetTemplate(ctx, name, []byte("x")), "SetTemplate(%q)", name)
		_, err := rs.GetTemplate(ctx, name)
		require.Error(t, err, "GetTemplate(%q)", name)
		require.Error(t, rs.RemoveTemplate(ctx, name), "RemoveTemplate(%q)", name)
		assert.False(t, rs.HasTemplate(ctx, name), "HasTemplate(%q)", name)
	}

	for name, want := range map[string]string{"": "root", "foo": "foo"} {
		got, err := rs.GetTemplate(ctx, name)
		require.NoError(t, err, "GetTemplate(%q)", name)
		assert.Equal(t, want, string(got), "GetTemplate(%q)", name)
	}
}
