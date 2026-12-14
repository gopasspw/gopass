package root

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPruneMountAndRootGuards(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)
	color.NoColor = true

	rs, err := createRootStore(ctx, u)
	require.NoError(t, err)

	// Mount "work" and "work2" sub-stores.
	require.NoError(t, u.InitStore("work"))
	require.NoError(t, rs.AddMount(ctx, "work", u.StoreDir("work")))
	require.NoError(t, u.InitStore("work2"))
	require.NoError(t, rs.AddMount(ctx, "work2", u.StoreDir("work2")))

	sec := secrets.New()
	sec.SetPassword("keep-me")
	require.NoError(t, rs.Set(ctx, "work/team/secret", sec))
	require.NoError(t, rs.Set(ctx, "work/sub/drop", sec))
	require.NoError(t, rs.Set(ctx, "work2/other", sec))
	require.NoError(t, rs.Set(ctx, "rootkeep", sec))

	// Pruning the mount point with or without trailing slash must fail and leave mount intact.
	for _, target := range []string{"work/", "work", "/work/", "", "/", ".", "..", ".public-keys"} {
		require.Error(t, rs.Prune(ctx, target), "Prune(%q) must fail", target)
	}

	assert.True(t, rs.Exists(ctx, "work/team/secret"), "mounted store must survive Prune(\"work/\")")
	assert.True(t, rs.Exists(ctx, "rootkeep"), "root store must survive Prune(\"\")")
	_, err = os.Stat(u.StoreDir("work"))
	require.NoError(t, err, "mounted store directory must still exist")

	// Pruning a real subdirectory inside a mount with a trailing slash must succeed.
	require.NoError(t, rs.Prune(ctx, "work/sub/"))
	assert.False(t, rs.Exists(ctx, "work/sub/drop"))
	assert.True(t, rs.Exists(ctx, "work/team/secret"))

	// Pruning a root folder named "w" when mount "work" exists must NOT be falsely blocked.
	require.NoError(t, rs.Set(ctx, "w/item", sec))
	require.NoError(t, rs.Prune(ctx, "w"))
	assert.False(t, rs.Exists(ctx, "w/item"))
	assert.True(t, rs.Exists(ctx, "work/team/secret"))
}

func TestUnknownMountAliasFailsClosedOnRecipientsAndRCS(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)
	color.NoColor = true

	rs, err := createRootStore(ctx, u)
	require.NoError(t, err)

	origRootRecps := rs.ListRecipients(ctx, "")
	require.NotEmpty(t, origRootRecps)

	const typo = "team-typo"

	// All store-scoped recipient methods must reject an unknown mount alias without mutating root.
	assert.Nil(t, rs.ListRecipients(ctx, typo))
	require.Error(t, rs.CheckRecipients(ctx, typo))
	require.Error(t, rs.AddRecipient(ctx, typo, "0xFEEDFACE"))
	require.Error(t, rs.RemoveRecipient(ctx, typo, "0xDEADBEEF"))
	require.Error(t, rs.CanonicalizeRecipients(ctx, typo))
	assert.True(t, rs.DiagnoseRecipients(ctx, typo).HasErrors())
	_, err = rs.JoinTeam(ctx, typo)
	require.Error(t, err)
	require.Error(t, rs.UpdateRecipientKeys(ctx, typo, nil))

	assert.Equal(t, origRootRecps, rs.ListRecipients(ctx, ""), "root store recipients must be unchanged after typo")

	// All store-scoped RCS methods must reject an unknown mount alias without touching root.
	require.Error(t, rs.RCSInit(ctx, typo, "test", "test@example.com"))
	require.Error(t, rs.RCSInitConfig(ctx, typo, "test", "test@example.com"))
	require.Error(t, rs.RCSAddRemote(ctx, typo, "origin", filepath.Join(u.Dir, "remote.git")))
	require.Error(t, rs.RCSRemoveRemote(ctx, typo, "origin"))
	require.Error(t, rs.RCSPull(ctx, typo, "origin", "master"))
	require.Error(t, rs.RCSPush(ctx, typo, "origin", "master"))
	require.Error(t, rs.RCSStatus(ctx, typo))
}

func TestGetRevisionErrorDoesNotPanicWithFollowRef(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = ctxutil.WithFollowRef(ctx, true)
	color.NoColor = true

	rs, err := createRootStore(ctx, u)
	require.NoError(t, err)

	_, _, err = rs.GetRevision(ctx, "nonexistent", "HEAD")
	require.Error(t, err)

	_, _, err = rs.GetRevision(ctx, "-badflag", "HEAD")
	require.Error(t, err)
}
