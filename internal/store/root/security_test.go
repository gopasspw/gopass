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

func TestUninitializedRootStoreNilGuards(t *testing.T) {
	ctx := config.NewContextInMemory()
	rs := New(config.NewInMemory())

	assert.False(t, rs.Exists(ctx, "foo"))
	assert.False(t, rs.IsDir(ctx, "foo"))
	assert.Nil(t, rs.Crypto(ctx, "foo"))
	assert.Nil(t, rs.Storage(ctx, "foo"))
	assert.False(t, rs.HasTemplate(ctx, "foo"))
	_, _, found := rs.LookupTemplate(ctx, "foo")
	assert.False(t, found)

	_, err := rs.Get(ctx, "foo")
	require.Error(t, err)
	require.Error(t, rs.Set(ctx, "foo", secrets.New()))
	require.Error(t, rs.Delete(ctx, "foo"))
	require.Error(t, rs.Prune(ctx, "foo"))
	require.Error(t, rs.Move(ctx, "foo", "bar"))
	require.Error(t, rs.Copy(ctx, "foo", "bar"))
	require.Error(t, rs.Link(ctx, "foo", "bar"))
	_, _, err = rs.LinkTarget(ctx, "foo")
	require.Error(t, err)
	_, err = rs.Tree(ctx)
	require.Error(t, err)
	_, err = rs.List(ctx, 1)
	require.Error(t, err)
	_, err = rs.HasSubDirs(ctx, "foo")
	require.Error(t, err)
	require.NoError(t, rs.Lock())
	_, err = rs.ListRevisions(ctx, "foo")
	require.Error(t, err)
	_, _, err = rs.GetRevision(ctx, "foo", "HEAD")
	require.Error(t, err)
	_, err = rs.RecipientsTree(ctx, false)
	require.Error(t, err)
	_, err = rs.RecipientsTreePrefix(ctx, false, "foo")
	require.Error(t, err)
	require.Error(t, rs.ImportMissingPublicKeys(ctx))
	require.Error(t, rs.SaveRecipients(ctx, false))
	_, err = rs.TemplateTree(ctx)
	require.Error(t, err)
	_, err = rs.GetTemplate(ctx, "foo")
	require.Error(t, err)
	require.Error(t, rs.SetTemplate(ctx, "foo", []byte("x")))
	require.Error(t, rs.RemoveTemplate(ctx, "foo"))
}

func TestFollowRefEnforcesSameRecipientScope(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)
	color.NoColor = true

	rs, err := createRootStore(ctx, u)
	require.NoError(t, err)

	// Create a private subdirectory with its own recipient ID file.
	privDir := filepath.Join(u.StoreDir(""), "private")
	require.NoError(t, os.MkdirAll(privDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(privDir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))

	privSec := secrets.New()
	privSec.SetPassword("private-bank-pw")
	require.NoError(t, rs.Set(ctx, "private/bank", privSec))

	sameTarget := secrets.New()
	sameTarget.SetPassword("shared-target-pw")
	require.NoError(t, rs.Set(ctx, "shared/target", sameTarget))

	sameRef := secrets.New()
	sameRef.SetPassword("gopass://shared/target")
	require.NoError(t, rs.Set(ctx, "shared/alias", sameRef))

	crossRef := secrets.New()
	crossRef.SetPassword("gopass://private/bank")
	require.NoError(t, rs.Set(ctx, "shared/bait", crossRef))

	followCtx := ctxutil.WithFollowRef(ctx, true)

	// Same recipient scope dereference works.
	got, err := rs.Get(followCtx, "shared/alias")
	require.NoError(t, err)
	assert.Equal(t, "shared-target-pw", got.Password())

	// Cross-recipient-scope dereference must be refused.
	_, err = rs.Get(followCtx, "shared/bait")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "different recipient scopes")
}

func TestCrossMountCopyPreservesRefAndGuardsBroadening(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithHidden(ctx, true)
	color.NoColor = true

	// Use AlwaysYes during initial fixture creation only.
	setupCtx := ctxutil.WithAlwaysYes(ctx, true)
	rs, err := createRootStore(setupCtx, u)
	require.NoError(t, err)

	require.NoError(t, u.InitStore("team"))
	// Give the team mount an additional recipient not present in root.
	require.NoError(t, os.WriteFile(filepath.Join(u.StoreDir("team"), ".plain-id"), []byte("0xDEADBEEF\n0xFEEDFACE\n"), 0o600))
	require.NoError(t, rs.AddMount(setupCtx, "team", u.StoreDir("team")))

	target := secrets.New()
	target.SetPassword("super-secret-target")
	require.NoError(t, rs.Set(setupCtx, "target", target))

	refSec := secrets.New()
	refSec.SetPassword("gopass://target")
	require.NoError(t, rs.Set(setupCtx, "refentry", refSec))

	// Non-interactive cross-mount Copy to a broader-recipient mount must fail closed without --force.
	nonInteractiveCtx := ctxutil.WithInteractive(ctxutil.WithAlwaysYes(ctx, false), false)
	nonInteractiveCtx = ctxutil.WithFollowRef(nonInteractiveCtx, true)
	err = rs.Copy(nonInteractiveCtx, "refentry", "team/refentry")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "broadens recipients")
	assert.False(t, rs.Exists(setupCtx, "team/refentry"))

	// With --force and FollowRef=true, cross-mount Copy succeeds AND must preserve literal gopass:// reference.
	forceFollowCtx := ctxutil.WithForce(nonInteractiveCtx, true)
	require.NoError(t, rs.Copy(forceFollowCtx, "refentry", "team/refentry"))

	copied, err := rs.Get(ctxutil.WithFollowRef(setupCtx, false), "team/refentry")
	require.NoError(t, err)
	assert.Equal(t, "gopass://target", copied.Password())
}
