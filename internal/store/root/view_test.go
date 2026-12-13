package root

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestView(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := ctxutil.WithAlwaysYes(t.Context(), true)
	ctx = ctxutil.WithHidden(ctx, true)

	rs, err := createRootStore(ctx, u)
	require.NoError(t, err)
	require.NoError(t, u.InitStore("sub"))
	require.NoError(t, rs.AddMount(ctx, "sub", u.StoreDir("sub")))

	for name, pw := range map[string]string{
		"own/a":         "pw-own-a",
		"own/b":         "pw-own-b",
		"team/c":        "pw-team-c",
		"team/deep/f":   "pw-team-f",
		"sub/d":         "pw-sub-d",
		"sub/e":         "pw-sub-e",
		"own/to-b":      "gopass://own/b",
		"own/to-team":   "gopass://team/c",
		"sub/to-e":      "gopass://e",
		"sub/to-up":     "gopass://../password-store/own/a",
		"sub/nested/d":  "pw-hidden-d",
		"sub/to-nested": "gopass://nested/d",
	} {
		sec := secrets.New()
		sec.SetPassword(pw)
		require.NoError(t, rs.Set(ctx, name, sec))
	}

	// A mount below sub hides sub's own entries of the same name.
	require.NoError(t, u.InitStore("nested"))
	require.NoError(t, rs.AddMount(ctx, "sub/nested", u.StoreDir("nested")))
	nested := secrets.New()
	nested.SetPassword("pw-nested-d")
	require.NoError(t, rs.Set(ctx, "sub/nested/d", nested))

	// team has its own recipients file.
	idFile := rs.Crypto(ctx, "").IDFile()
	require.NoError(t, os.WriteFile(filepath.Join(u.StoreDir(""), "team", idFile), []byte("0xDEADBEEF"), 0o600))

	// A link is read from its target.
	require.NoError(t, rs.Link(ctx, "own/b", "own/link-b"))
	require.NoError(t, rs.Link(ctx, "team/c", "own/link-team"))
	require.NoError(t, rs.Link(ctx, "own/link-team", "own/link-link-team"))

	// Entries below a linked folder are read from the folder it points to.
	require.NoError(t, os.Symlink(filepath.Join("..", "team"), filepath.Join(u.StoreDir(""), "own", "dir-team")))
	require.NoError(t, os.Symlink(filepath.Join("..", "team", "deep"), filepath.Join(u.StoreDir(""), "own", "dir-deep")))
	require.NoError(t, os.Symlink("own", filepath.Join(u.StoreDir(""), "dir-own")))

	follow := ctxutil.WithFollowRef(ctx, true)
	below := func(prefix string) *View {
		return rs.Restrict(func(_ context.Context, name string) bool {
			return strings.HasPrefix(name, prefix)
		})
	}

	for _, tc := range []struct {
		desc string
		ctx  context.Context //nolint:containedctx
		view *View
		name string
		want string // empty: access is denied
	}{
		{desc: "same scope", ctx: ctx, view: rs.RecipientScope("own/new"), name: "own/a", want: "pw-own-a"},
		{desc: "other mount", ctx: ctx, view: rs.RecipientScope("own/new"), name: "sub/d"},
		{desc: "root from mount", ctx: ctx, view: rs.RecipientScope("sub/new"), name: "own/a"},
		{desc: "same mount", ctx: ctx, view: rs.RecipientScope("sub/new"), name: "sub/d", want: "pw-sub-d"},
		{desc: "folder with other recipients", ctx: ctx, view: rs.RecipientScope("own/new"), name: "team/c"},
		{desc: "into folder with other recipients", ctx: ctx, view: rs.RecipientScope("team/new"), name: "own/a"},
		{desc: "dot-dot", ctx: ctx, view: rs.RecipientScope("own/new"), name: "own/../team/c"},
		{desc: "link in scope", ctx: ctx, view: rs.RecipientScope("own/new"), name: "own/link-b", want: "pw-own-b"},
		{desc: "link out of scope", ctx: ctx, view: rs.RecipientScope("own/new"), name: "own/link-team"},
		{desc: "link to a link out of scope", ctx: ctx, view: rs.RecipientScope("own/new"), name: "own/link-link-team"},
		{desc: "linked folder in scope", ctx: ctx, view: rs.RecipientScope("own/new"), name: "dir-own/a", want: "pw-own-a"},
		{desc: "linked folder out of scope", ctx: ctx, view: rs.RecipientScope("own/new"), name: "own/dir-deep/f"},
		{desc: "linked folder above prefix", ctx: ctx, view: below("own/"), name: "own/dir-team/c"},
		{desc: "reference not followed", ctx: ctx, view: rs.RecipientScope("own/new"), name: "own/to-team", want: "gopass://team/c"},
		{desc: "reference in scope", ctx: follow, view: rs.RecipientScope("own/new"), name: "own/to-b", want: "pw-own-b"},
		{desc: "reference out of scope", ctx: follow, view: rs.RecipientScope("own/new"), name: "own/to-team"},
		{desc: "reference in mount", ctx: follow, view: rs.RecipientScope("sub/new"), name: "sub/to-e", want: "pw-sub-e"},
		{desc: "reference leaves mount", ctx: follow, view: rs.RecipientScope("sub/new"), name: "sub/to-up"},
		{desc: "reference below another mount", ctx: follow, view: below("sub/"), name: "sub/to-nested"},
		{desc: "reference below prefix", ctx: follow, view: below("own/"), name: "own/to-b", want: "pw-own-b"},
		{desc: "reference above prefix", ctx: follow, view: below("own/to-"), name: "own/to-b"},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			sec, err := tc.view.Get(tc.ctx, tc.name)
			if tc.want == "" {
				require.ErrorContains(t, err, "access denied")

				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, sec.Password())
		})
	}
}
