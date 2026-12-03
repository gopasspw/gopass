package root

import (
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLinkTarget(t *testing.T) {
	ctx := config.NewContextInMemory()

	u := gptest.NewUnitTester(t)

	rs, err := createRootStore(ctx, u)
	require.NoError(t, err)
	require.NoError(t, rs.Link(ctx, "foo", "bar"))

	target, isLink, err := rs.LinkTarget(ctx, "bar")
	require.NoError(t, err)
	assert.True(t, isLink)
	assert.Equal(t, "foo", target)

	target, isLink, err = rs.LinkTarget(ctx, "foo")
	require.NoError(t, err)
	assert.False(t, isLink)
	assert.Empty(t, target)
}

func TestLinkRejectsInvalidNames(t *testing.T) {
	for _, to := range []string{".", "..", "a//b"} {
		t.Run(to, func(t *testing.T) {
			ctx := config.NewContextInMemory()

			u := gptest.NewUnitTester(t)

			rs, err := createRootStore(ctx, u)
			require.NoError(t, err)

			require.Error(t, rs.Link(ctx, "foo", to))
		})
	}

	t.Run("valid", func(t *testing.T) {
		ctx := config.NewContextInMemory()

		u := gptest.NewUnitTester(t)

		rs, err := createRootStore(ctx, u)
		require.NoError(t, err)

		require.NoError(t, rs.Link(ctx, "foo", "bar"))
	})
}

func TestLinkToMountPoint(t *testing.T) {
	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)

	u := gptest.NewUnitTester(t)

	rs, err := createRootStore(ctx, u)
	require.NoError(t, err)

	require.NoError(t, u.InitStore("sub"))
	require.NoError(t, rs.AddMount(ctx, "sub", u.StoreDir("sub")))

	sec := secrets.New()
	sec.SetPassword("secret-password")
	require.NoError(t, rs.Set(ctx, "sub/foo", sec))

	// Linking to a mount point must fail rather than creating an
	// empty-basename file at the mount root that cannot be removed.
	require.Error(t, rs.Link(ctx, "sub/foo", "sub"))

	_, isLink, err := rs.LinkTarget(ctx, "sub")
	require.NoError(t, err)
	assert.False(t, isLink)
}
