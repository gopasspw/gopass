package cryptfs

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/age"
	"github.com/gopasspw/gopass/internal/backend/storage/fs"
	_ "github.com/gopasspw/gopass/internal/backend/storage/gitfs"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var password = "hunter2"

func TestCryptfsImportRequiresCleanCheckSupport(t *testing.T) {
	crypt := &Crypt{sub: fs.New(t.TempDir())}
	require.ErrorIs(t, crypt.CheckImport(t.Context()), backend.ErrNotSupported)
}

func newTestCryptFS(ctx context.Context, t *testing.T, td string) (*Crypt, string) {
	t.Helper()

	// setup age identity
	a, err := age.New(ctx, false, "")
	require.NoError(t, err)

	recp, err := a.GenerateIdentity(ctx, "", "", password)
	require.NoError(t, err)

	// setup store
	storePath := filepath.Join(td, ".store")
	require.NoError(t, os.MkdirAll(storePath, 0o755))

	// use fs backend for simplicity
	sub, err := backend.InitStorage(ctx, backend.GitFS, storePath)
	require.NoError(t, err)

	// create .age-recipients file
	err = os.WriteFile(filepath.Join(storePath, ".age-recipients"), []byte(recp), 0o644)
	require.NoError(t, err)

	// create cryptfs
	crypt, err := newCrypt(ctx, sub)
	require.NoError(t, err)
	// save empty mapping
	err = crypt.saveMappings(ctx)
	require.NoError(t, err)

	return crypt, storePath
}

func TestSetGet(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, _ := newTestCryptFS(ctx, t, td)

	secret := []byte("my secret")
	name := "foo/bar"

	err := crypt.Set(ctx, name, secret)
	require.NoError(t, err)

	ret, err := crypt.Get(ctx, name)
	require.NoError(t, err)
	assert.Equal(t, secret, ret)
}

func TestList(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, _ := newTestCryptFS(ctx, t, td)

	err := crypt.Set(ctx, "foo/bar", []byte("1"))
	require.NoError(t, err)
	err = crypt.Set(ctx, "foo/baz", []byte("2"))
	require.NoError(t, err)
	err = crypt.Set(ctx, "qux/quux", []byte("3"))
	require.NoError(t, err)

	list, err := crypt.List(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"foo/bar", "foo/baz", "qux/quux"}, list)

	list, err = crypt.List(ctx, "foo")
	require.NoError(t, err)
	assert.Equal(t, []string{"foo/bar", "foo/baz"}, list)
}

func TestDelete(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, _ := newTestCryptFS(ctx, t, td)

	err := crypt.Set(ctx, "foo/bar", []byte("1"))
	require.NoError(t, err)
	assert.True(t, crypt.Exists(ctx, "foo/bar"))

	err = crypt.Delete(ctx, "foo/bar")
	require.NoError(t, err)
	assert.False(t, crypt.Exists(ctx, "foo/bar"))
}

func TestMove(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, _ := newTestCryptFS(ctx, t, td)

	err := crypt.Set(ctx, "foo/bar", []byte("1"))
	require.NoError(t, err)
	assert.True(t, crypt.Exists(ctx, "foo/bar"))

	err = crypt.Move(ctx, "foo/bar", "foo/baz", true)
	require.NoError(t, err)
	assert.False(t, crypt.Exists(ctx, "foo/bar"))
	assert.True(t, crypt.Exists(ctx, "foo/baz"))
}

func TestIsDir(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, _ := newTestCryptFS(ctx, t, td)

	err := crypt.Set(ctx, "foo/bar", []byte("1"))
	require.NoError(t, err)

	assert.True(t, crypt.IsDir(ctx, "foo"))
	assert.False(t, crypt.IsDir(ctx, "foo/bar"))
}

func TestGit(t *testing.T) {
	ctx := t.Context()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithGitInit(ctx, true)
	ctx = ctxutil.WithUsername(ctx, "test")
	ctx = ctxutil.WithEmail(ctx, "test@example.com")
	ctx = ctxutil.WithAgePassphrase(ctx, password)

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)

	crypt, _ := newTestCryptFS(ctx, t, td)

	// Set a secret
	err := crypt.Set(ctx, "foo/bar", []byte("1"))
	require.NoError(t, err)

	// Add and commit
	err = crypt.Add(ctx, crypt.Path())
	require.NoError(t, err)
	err = crypt.Commit(ctx, "initial commit")
	require.NoError(t, err)

	// Check revisions
	revs, err := crypt.Revisions(ctx, "foo/bar")
	require.NoError(t, err)
	assert.Len(t, revs, 1)

	require.NoError(t, crypt.CheckImport(ctx))
	require.NoError(t, crypt.CheckImport(ctx, "foo/bar", "foo/fresh"))

	// A commit can contain the ciphertext without the shared name map.
	// Import requires manual recovery in this state and stages nothing.
	require.NoError(t, crypt.Set(ctx, "foo/fresh", []byte("2")))
	require.NoError(t, crypt.sub.Add(ctx, crypt.hash("foo/fresh")))
	require.NoError(t, crypt.sub.Commit(ctx, "ciphertext only"))
	before, err := crypt.sub.Status(ctx)
	require.NoError(t, err)
	require.ErrorContains(t, crypt.CheckImport(ctx), "pending changes")
	after, err := crypt.sub.Status(ctx)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestGetSubStorage(t *testing.T) {
	for _, tc := range []struct {
		name       string
		substorage string
		want       backend.StorageBackend
		wantErr    bool
	}{
		{name: "default", want: backend.GitFS},
		{name: "fs", substorage: "fs", want: backend.FS},
		{name: "unknown backend", substorage: "no-such-backend", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOPASS_HOMEDIR", t.TempDir())

			cfg := config.New()
			if tc.substorage != "" {
				require.NoError(t, cfg.Set("", "cryptfs.substorage", tc.substorage))
			}
			ctx := cfg.WithConfig(t.Context())

			got, err := getSubStorage(ctx)
			if tc.wantErr {
				require.Error(t, err)

				return
			}
			require.NoError(t, err)
			assert.Equal(t, backend.ResolveStorageBackend(ctx, tc.want), got, "getSubStorage with cryptfs.substorage = %q", tc.substorage)
		})
	}
}
