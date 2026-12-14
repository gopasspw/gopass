package root

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMount(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)

	rs, err := createRootStore(ctx, u)
	require.NoError(t, err)

	assert.Equal(t, map[string]string{}, rs.Mounts())
	assert.Equal(t, []string{}, rs.MountPoints())

	sub, err := rs.GetSubStore("")
	require.NoError(t, err)
	require.NotNil(t, sub)

	sub, err = rs.GetSubStore("foo")
	require.Error(t, err)
	assert.Nil(t, sub)

	// removing mounts should never fail
	require.NoError(t, rs.RemoveMount(ctx, "foo"))
}

func TestMountPoint(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)

	rs, err := createRootStore(ctx, u)
	require.NoError(t, err)

	require.NoError(t, u.InitStore("sub1"))
	require.NoError(t, u.InitStore("sub2"))
	require.NoError(t, rs.AddMount(ctx, "sub1", u.StoreDir("sub1")))
	require.NoError(t, rs.AddMount(ctx, "sub2", u.StoreDir("sub2")))

	assert.Equal(t, "sub1", rs.MountPoint("sub1"))
}

func TestMountPointIllegal(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)

	rs, err := createRootStore(ctx, u)
	require.NoError(t, err)

	require.NoError(t, u.InitStore("sub1"))
	require.NoError(t, u.InitStore("sub2"))
	require.NoError(t, rs.AddMount(ctx, "sub1/foo", u.StoreDir("sub1")))
	if runtime.GOOS == "windows" {
		require.NoError(t, rs.AddMount(ctx, "sub2\\foo", u.StoreDir("sub2")))
		require.Error(t, rs.AddMount(ctx, "sub2\\", u.StoreDir("sub2")))
	}
	require.Error(t, rs.AddMount(ctx, "sub2/", u.StoreDir("sub2")))
}

func TestCleanMountAlias(t *testing.T) {
	for _, tc := range []struct {
		name     string
		in, want string
	}{
		{
			name: "simple",
			in:   "foo",
			want: "foo",
		},
		{
			name: "simple",
			in:   "foo/bar",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar/",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar//",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar////",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar/////",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar//////",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar///////",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar////////",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar/////////",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar//////////",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar///////////",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar////////////",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar/////////////",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar//////////////",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar///////////////",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "foo/bar////////////////",
			want: "foo/bar",
		},
		{
			name: "mixed",
			in:   "foo/bar/\\///\\////",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "/foo/bar",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "//foo/bar",
			want: "foo/bar",
		},
		{
			name: "simple",
			in:   "////foo/bar",
			want: "foo/bar",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, CleanMountAlias(tc.in))
		})
	}
}

func TestUnavailableMountRefusesWrites(t *testing.T) {
	u := gptest.NewUnitTester(t)
	require.NoError(t, u.InitStore("sub"))
	require.NoError(t, u.InitStore("gone"))

	cfg := config.New()
	require.NoError(t, cfg.SetMountPath("sub", u.StoreDir("sub")))
	require.NoError(t, cfg.SetMountPath("gone", u.StoreDir("gone")))
	require.NoError(t, cfg.SetMountPath("sub/lost", filepath.Join(u.Dir, "missing")))
	require.NoError(t, os.Remove(filepath.Join(u.StoreDir("gone"), ".plain-id")))

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)
	ctx = backend.WithCryptoBackend(ctx, backend.Plain)

	rs := New(config.New())
	_, err := rs.IsInitialized(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"sub"}, rs.MountPoints())

	sec := secrets.NewAKV()
	sec.SetPassword("secret")

	for _, tc := range []struct {
		name    string
		wantErr bool
	}{
		{name: "foo"},
		{name: "sub/foo"},
		{name: "gone-not/foo"},
		{name: "gone/foo", wantErr: true},
		{name: "gone/deep/foo", wantErr: true},
		{name: "sub/lost/foo", wantErr: true},
	} {
		err := rs.Set(ctx, tc.name, sec)
		assert.Equal(t, tc.wantErr, err != nil, "Set(%q) error: %v", tc.name, err)
		assert.Equal(t, !tc.wantErr, rs.Exists(ctx, tc.name), "Exists(%q)", tc.name)
	}

	require.Error(t, rs.Move(ctx, "foo", "gone/foo"))
	require.Error(t, rs.Copy(ctx, "foo", "gone/foo"))
	require.Error(t, rs.Link(ctx, "foo", "gone/bar"))
	for _, name := range []string{"gone/tpl", "/gone/tpl", "//gone/tpl", "x/../gone/tpl"} {
		require.Error(t, rs.SetTemplate(ctx, name, []byte("x")), "SetTemplate(%q)", name)
	}
	assert.NoDirExists(t, filepath.Join(u.StoreDir(""), "gone"))

	// A template of a mount is written to that mount, however it is spelled.
	require.NoError(t, rs.SetTemplate(ctx, "/sub/tpl", []byte("x")))
	assert.FileExists(t, filepath.Join(u.StoreDir("sub"), "tpl", ".pass-template"))
	assert.True(t, rs.HasTemplate(ctx, "/sub/tpl"))

	// A mount that is repaired or removed no longer blocks its prefix.
	require.NoError(t, rs.RemoveMount(ctx, "gone"))
	require.NoError(t, rs.Set(ctx, "gone/foo", sec))
}

func TestValidateMountAlias(t *testing.T) {
	t.Parallel()

	for _, valid := range []string{"team", "team/sub", "a/b/c", "work-2026", "team_1.0"} {
		require.NoError(t, ValidateMountAlias(valid), "expected valid alias %q", valid)
	}

	for _, invalid := range []string{
		"",
		"<root>",
		"<ROOT>",
		".",
		"..",
		"a/../b",
		"a/./b",
		"a//b",
		"/leading",
		"trailing/",
		"back\\slash",
		"-flag",
		"team/-flag",
		"has space",
		"has\ttab",
		"has\nnewline",
		"has\x1besc",
		`has"quote`,
		"has[bracket]",
		"has#hash",
		"has;semi",
	} {
		require.Error(t, ValidateMountAlias(invalid), "expected invalid alias %q", invalid)
	}
}

func TestAddMountChecksDuplicatesBeforePersist(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)

	rs, err := createRootStore(ctx, u)
	require.NoError(t, err)

	err = rs.AddMount(ctx, "rootdup", u.StoreDir(""))
	require.Error(t, err)
	assert.NotContains(t, rs.Mounts(), "rootdup")
	assert.Empty(t, rs.cfg.MountPath("rootdup"))

	require.NoError(t, u.InitStore("sub1"))
	require.NoError(t, rs.AddMount(ctx, "sub1", u.StoreDir("sub1")))

	err = rs.AddMount(ctx, "sub1dup", u.StoreDir("sub1"))
	require.Error(t, err)
	assert.NotContains(t, rs.Mounts(), "sub1dup")
	assert.Empty(t, rs.cfg.MountPath("sub1dup"))

	if runtime.GOOS != "windows" {
		symDir := filepath.Join(t.TempDir(), "sub1-link")
		require.NoError(t, os.Symlink(u.StoreDir("sub1"), symDir))
		err = rs.AddMount(ctx, "sub1sym", symDir)
		require.Error(t, err)
		assert.NotContains(t, rs.Mounts(), "sub1sym")
		assert.Empty(t, rs.cfg.MountPath("sub1sym"))
	}
}

func TestLeadingSlashDoesNotBypassMountRouting(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)

	rs, err := createRootStore(ctx, u)
	require.NoError(t, err)

	require.NoError(t, u.InitStore("team"))
	require.NoError(t, rs.AddMount(ctx, "team", u.StoreDir("team")))

	sec := secrets.NewAKV()
	sec.SetPassword("team-secret-val")
	require.NoError(t, rs.Set(ctx, "team/api", sec))

	sub, sn := rs.getStore("/team/api")
	assert.Equal(t, "team", sub.Alias())
	assert.Equal(t, "api", sn)
	assert.True(t, rs.Exists(ctx, "/team/api"))

	got, err := rs.Get(ctx, "/team/api")
	require.NoError(t, err)
	assert.Equal(t, "team-secret-val", got.Password())
}

func TestRootStoreLocalConfigCannotInjectMounts(t *testing.T) {
	u := gptest.NewUnitTester(t)

	evilDir := t.TempDir()
	hostile := "[mounts]\n\tpath = " + evilDir + "\n[mounts \"evil\"]\n\tpath = " + evilDir + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(u.StoreDir(""), "config"), []byte(hostile), 0o600))

	cfg := config.NewInMemory()
	require.NoError(t, cfg.SetPath(u.StoreDir("")))
	ctx := cfg.WithConfig(t.Context())
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	rs := New(cfg)
	inited, err := rs.IsInitialized(ctx)
	require.NoError(t, err)
	assert.True(t, inited)
	assert.Equal(t, u.StoreDir(""), rs.Path())
	assert.NotContains(t, rs.Mounts(), "evil")
}
