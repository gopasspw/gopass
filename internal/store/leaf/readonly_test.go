package leaf

import (
	"testing"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/recipients"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCoreReadOnlyBlocksAllMutations(t *testing.T) {
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")
	color.NoColor = true

	cfg := config.NewInMemory()
	ctx := cfg.WithConfig(ctxutil.WithAlwaysYes(t.Context(), true))

	tempdir := t.TempDir()
	_, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	ctx, err = backend.WithCryptoBackendString(ctx, "plain")
	require.NoError(t, err)
	ctx, err = backend.WithStorageBackendString(ctx, "fs")
	require.NoError(t, err)

	s, err := New(ctx, "", tempdir)
	require.NoError(t, err)

	sec := secrets.New()
	sec.SetPassword("initial")
	require.NoError(t, s.Set(ctx, "dir/existing", sec))
	require.NoError(t, s.SetTemplate(ctx, "dir", []byte("tpl")))

	// Enable core.readonly (using non-"true" truthy bool "yes" as well as "true").
	require.NoError(t, cfg.Set("", "core.readonly", "true"))

	require.Error(t, s.Set(ctx, "dir/new", sec))
	require.Error(t, s.Delete(ctx, "dir/existing"))
	require.Error(t, s.Prune(ctx, "dir"))
	require.Error(t, s.Move(ctx, "dir/existing", "dir/moved"))
	require.Error(t, s.Copy(ctx, "dir/existing", "dir/copied"))
	require.Error(t, s.Link(ctx, "dir/existing", "dir/linked"))
	require.Error(t, s.SetTemplate(ctx, "dir", []byte("changed")))
	require.Error(t, s.RemoveTemplate(ctx, "dir"))
	require.Error(t, s.AddRecipient(ctx, "0xFEEDFACE"))
	require.Error(t, s.RemoveRecipient(ctx, "0xDEADBEEF"))
	require.Error(t, s.SaveRecipients(ctx, false))
	rs := recipients.New()
	rs.Add("0xDEADBEEF")
	require.Error(t, s.SetRecipients(ctx, rs))
	require.Error(t, s.CanonicalizeRecipients(ctx))
	require.Error(t, s.UpdateRecipientKeys(ctx, nil))
	_, err = s.UpdateExportedPublicKeys(ctx)
	require.Error(t, err)
	require.Error(t, s.Fsck(ctx, "", nil))

	// Existing secret and template must remain untouched.
	assert.True(t, s.Exists(ctx, "dir/existing"))
	assert.True(t, s.HasTemplate(ctx, "dir"))
}

func TestValidateSecretNameEnforcedAcrossLeafMethods(t *testing.T) {
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")
	color.NoColor = true

	ctx := config.NewContextInMemory()
	tempdir := t.TempDir()
	_, _, err := createStore(tempdir, nil, nil)
	require.NoError(t, err)

	ctx, err = backend.WithCryptoBackendString(ctx, "plain")
	require.NoError(t, err)
	ctx, err = backend.WithStorageBackendString(ctx, "fs")
	require.NoError(t, err)

	s, err := New(ctx, "", tempdir)
	require.NoError(t, err)

	sec := secrets.New()
	sec.SetPassword("pw")
	require.NoError(t, s.Set(ctx, "valid", sec))

	for _, bad := range []string{"-flag", ".public-keys", ".git/config", `a\b`, "CON", "foo\x00bar", "foo\x1b[31m"} {
		_, err = s.Get(ctx, bad)
		require.Error(t, err, "Get(%q)", bad)
		require.Error(t, s.Set(ctx, bad, sec), "Set(%q)", bad)
		require.Error(t, s.Delete(ctx, bad), "Delete(%q)", bad)
		require.Error(t, s.Prune(ctx, bad), "Prune(%q)", bad)
		require.Error(t, s.Move(ctx, bad, "dest"), "Move from %q", bad)
		require.Error(t, s.Move(ctx, "valid", bad), "Move to %q", bad)
		require.Error(t, s.Copy(ctx, bad, "dest"), "Copy from %q", bad)
		require.Error(t, s.Copy(ctx, "valid", bad), "Copy to %q", bad)
		require.Error(t, s.Link(ctx, bad, "dest"), "Link from %q", bad)
		require.Error(t, s.Link(ctx, "valid", bad), "Link to %q", bad)
		_, err = s.ListRevisions(ctx, bad)
		require.Error(t, err, "ListRevisions(%q)", bad)
		_, err = s.GetRevision(ctx, bad, "HEAD")
		require.Error(t, err, "GetRevision(%q)", bad)
		assert.False(t, s.HasTemplate(ctx, bad), "HasTemplate(%q)", bad)
		_, err = s.GetTemplate(ctx, bad)
		require.Error(t, err, "GetTemplate(%q)", bad)
		require.Error(t, s.SetTemplate(ctx, bad, []byte("tpl")), "SetTemplate(%q)", bad)
		require.Error(t, s.RemoveTemplate(ctx, bad), "RemoveTemplate(%q)", bad)
	}
}
