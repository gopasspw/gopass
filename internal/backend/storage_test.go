package backend

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenStorage(t *testing.T) {
	ctx := config.NewContextInMemory()

	td := t.TempDir()

	// all tests involving age should set GOPASS_HOMEDIR
	t.Setenv("GOPASS_HOMEDIR", td)
	ctx = ctxutil.WithAgePassphrase(ctx, "gopass")

	fsDir := filepath.Join(td, "fs")
	require.NoError(t, os.MkdirAll(fsDir, 0o700))

	t.Run("detect fs", func(t *testing.T) {
		r, _, err := OpenStorage(ctx, fsDir, "")
		require.NoError(t, err)
		assert.NotNil(t, r)
		assert.Equal(t, "fs", r.Name())
	})
}

func TestGitBackendFromEnv(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want StorageBackend
		ok   bool
	}{
		{"", FS, false},
		{"gogit", GoGit, true},
		{"GOGIT", GoGit, true},
		{"gitfs", GitFS, true},
		{"cli", GitFS, true},
		{"cmd", GitFS, true},
		{"bogus", FS, false},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Setenv("GOPASS_GIT_BACKEND", tc.env)
			got, ok := GitBackendFromEnv()
			assert.Equal(t, tc.ok, ok)
			if tc.ok {
				assert.Equal(t, tc.want, got)
			}
		})
	}
}

func TestResolveStorageBackend(t *testing.T) {
	ctx := config.NewContextInMemory()

	// non-git backends are returned unchanged.
	assert.Equal(t, FS, ResolveStorageBackend(ctx, FS))
	assert.Equal(t, GoGit, ResolveStorageBackend(ctx, GoGit))

	// GitFS resolves to GitFS when git is available, otherwise to GoGit.
	got := ResolveStorageBackend(ctx, GitFS)
	if _, err := exec.LookPath("git"); err == nil {
		assert.Equal(t, GitFS, got)
	} else {
		assert.Equal(t, GoGit, got)
	}
}

func TestResolveGitBackend(t *testing.T) {
	ctx := config.NewContextInMemory()

	// an explicit context backend wins over the environment.
	t.Setenv("GOPASS_GIT_BACKEND", "gogit")
	ctx = WithStorageBackend(ctx, GitFS)
	assert.Equal(t, GitFS, ResolveGitBackend(ctx, GitFS))

	// the environment wins over the default.
	ctx = config.NewContextInMemory()
	assert.Equal(t, GoGit, ResolveGitBackend(ctx, GitFS))

	// the default is used when nothing is set.
	t.Setenv("GOPASS_GIT_BACKEND", "")
	assert.Equal(t, ResolveStorageBackend(ctx, GitFS), ResolveGitBackend(ctx, GitFS))
}

func TestGitBackendFromEnvOrConfig(t *testing.T) {
	ctx := config.NewContextInMemory()

	// environment wins.
	t.Setenv("GOPASS_GIT_BACKEND", "gogit")
	assert.Equal(t, GoGit, GitBackendFromEnvOrConfig(ctx, GitFS))

	// config is used when the environment is unset.
	t.Setenv("GOPASS_GIT_BACKEND", "")
	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "storage.backend", "gogit"))
	ctx = cfg.WithConfig(context.Background())
	assert.Equal(t, GoGit, GitBackendFromEnvOrConfig(ctx, GitFS))

	// a non-git-family config value is ignored: clone/rcs init must not resolve
	// to FS (whose Clone only creates an empty directory).
	cfg = config.NewInMemory()
	require.NoError(t, cfg.Set("", "storage.backend", "fs"))
	ctx = cfg.WithConfig(context.Background())
	assert.Equal(t, ResolveStorageBackend(ctx, GitFS), GitBackendFromEnvOrConfig(ctx, GitFS))

	// default is used when neither is set.
	ctx = config.NewContextInMemory()
	assert.Equal(t, ResolveStorageBackend(ctx, GitFS), GitBackendFromEnvOrConfig(ctx, GitFS))
}

func TestResolveGitBackendIgnoresNonGitConfig(t *testing.T) {
	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "storage.backend", "fs"))
	ctx := cfg.WithConfig(context.Background())

	// a non-git-family config value must not override the git-family default.
	assert.Equal(t, ResolveStorageBackend(ctx, GitFS), ResolveGitBackend(ctx, GitFS))
}

func TestGitBackendStoreConfigNamesNoGitBackend(t *testing.T) {
	t.Setenv("GOPASS_GIT_BACKEND", "")
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())
	require.NoError(t, config.New().SetPath(t.TempDir()))

	for _, store := range []string{"fs", "fossilfs", "unknown"} {
		cfg := config.New()
		require.NoError(t, cfg.Set("", "storage.backend", "gogit"))
		require.NoError(t, cfg.Set("<root>", "storage.backend", store))
		ctx := cfg.WithConfig(t.Context())

		assert.Equal(t, GoGit, GitBackendFromEnvOrConfig(ctx, GitFS), "GitBackendFromEnvOrConfig with store config %q", store)
		assert.Equal(t, GoGit, ResolveGitBackend(ctx, GitFS), "ResolveGitBackend with store config %q", store)
	}
}

func TestOpenStorageMixedCheckout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		markers []string // a trailing slash creates a directory
		user    string
		want    []string // empty: detection fails
	}{
		{name: "fossil only", markers: []string{".fslckout"}, want: []string{"fossilfs"}},
		{name: "jj only", markers: []string{".jj/"}, want: []string{"jjfs"}},
		{name: "git with jj", markers: []string{".git/", ".jj/"}, want: []string{"gitfs", "gogit"}},
		{name: "fossil with jj", markers: []string{".fslckout", ".jj/"}},
		{name: "fossil with git", markers: []string{".fslckout", ".git/"}},
		{name: "fossil with jj, user selects fossil", markers: []string{".fslckout", ".jj/"}, user: "fossilfs", want: []string{"fossilfs"}},
		{name: "fossil with jj, user selects jj", markers: []string{".fslckout", ".jj/"}, user: "jjfs", want: []string{"jjfs"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOPASS_HOMEDIR", t.TempDir())
			t.Setenv("GOPASS_GIT_BACKEND", "")

			dir := t.TempDir()
			for _, m := range tc.markers {
				if name, ok := strings.CutSuffix(m, "/"); ok {
					require.NoError(t, os.Mkdir(filepath.Join(dir, name), 0o700))

					continue
				}
				require.NoError(t, os.WriteFile(filepath.Join(dir, m), nil, 0o600))
			}

			_ = config.New() // records the path of the root store
			cfg := config.New()
			// The config of the store has no say in a mixed checkout.
			require.NoError(t, cfg.Set("<root>", "storage.backend", "gogit"))
			if tc.user != "" {
				require.NoError(t, cfg.Set("", "storage.backend", tc.user))
			}

			st, _, err := OpenStorage(cfg.WithConfig(t.Context()), dir, "")
			if len(tc.want) == 0 {
				require.Error(t, err)

				return
			}
			require.NoError(t, err)
			assert.Contains(t, tc.want, st.Name())
		})
	}
}
