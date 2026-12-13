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
