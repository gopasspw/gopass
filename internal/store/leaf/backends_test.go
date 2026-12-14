package leaf

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/age"
	"github.com/gopasspw/gopass/internal/backend/crypto/plain"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBackendKey(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b string
		same bool
	}{
		{name: "same path", a: "/home/user/store", b: "/home/user/store", same: true},
		{name: "uncleaned path", a: "/home/user/store", b: "/home/user//store/", same: true},
		{name: "other path", a: "/home/user/store", b: "/home/user/store2"},
		{name: "dots in path", a: "/home/user/a.b", b: "/home/user/a/b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ka, kb := BackendKey(filepath.FromSlash(tc.a), "crypto"), BackendKey(filepath.FromSlash(tc.b), "crypto")
			assert.Equal(t, tc.same, ka == kb, "BackendKey(%q) = %q, BackendKey(%q) = %q", tc.a, ka, tc.b, kb)
		})
	}
}

func TestNewRecordedBackends(t *testing.T) {
	const gpgIDFile = ".gpg-id"

	for _, tc := range []struct {
		name string
		// recorded backends, by kind
		recorded map[string]string
		files    []string
		explicit string
		// accept sets the key named in the error and opens the store again
		accept     string
		wantCrypto string
		wantErr    bool
	}{
		{name: "first use records the backend", files: []string{age.IDFile}, wantCrypto: "age"},
		{name: "same backend", recorded: map[string]string{"crypto": "age"}, files: []string{age.IDFile}, wantCrypto: "age"},
		{
			name:     "recipients file replaced by the one of another backend",
			recorded: map[string]string{"crypto": "age"}, files: []string{plain.IDFile}, wantErr: true,
		},
		{
			name:     "change accepted in the user config",
			recorded: map[string]string{"crypto": "age"}, files: []string{plain.IDFile}, wantErr: true,
			accept: "plain", wantCrypto: "plain",
		},
		{
			name:     "recorded backend wins over one with a higher priority",
			recorded: map[string]string{"crypto": "age"}, files: []string{gpgIDFile, age.IDFile}, wantCrypto: "age",
		},
		{
			name:     "requested backend is not checked",
			recorded: map[string]string{"crypto": "age"}, files: []string{plain.IDFile}, explicit: "plain", wantCrypto: "plain",
		},
		{name: "no recipients file", recorded: map[string]string{"crypto": "age"}},
		{
			name:     "name mapping removed",
			recorded: map[string]string{"crypto": "age", "storage": "cryptfs"}, files: []string{age.IDFile}, wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOPASS_HOMEDIR", t.TempDir())
			t.Setenv(plain.OptInEnv, "true")

			dir := t.TempDir()
			for _, f := range tc.files {
				require.NoError(t, os.WriteFile(filepath.Join(dir, f), []byte("age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq\n"), 0o600))
			}

			ctx := config.NewContextInMemory()
			cfg, _ := config.FromContext(ctx)
			for kind, name := range tc.recorded {
				require.NoError(t, cfg.Set("", BackendKey(dir, kind), name))
			}
			if tc.explicit != "" {
				var err error
				ctx, err = backend.WithCryptoBackendString(ctx, tc.explicit)
				require.NoError(t, err)
			}

			s, err := New(ctx, "", dir)
			if tc.wantErr {
				require.Error(t, err)
				if tc.accept == "" {
					return
				}
				key := BackendKey(dir, "crypto")
				assert.Contains(t, err.Error(), "gopass config "+key+" "+tc.accept)
				require.NoError(t, cfg.Set("", key, tc.accept))
				s, err = New(ctx, "", dir)
			}
			require.NoError(t, err)

			got := ""
			if s.Crypto() != nil {
				got = s.Crypto().Name()
			}
			assert.Equal(t, tc.wantCrypto, got, "crypto backend")

			if want := tc.recorded["crypto"]; want == "" {
				want = tc.wantCrypto
				assert.Equal(t, want, cfg.GetGlobal(BackendKey(dir, "crypto")), "recorded crypto backend")
			}
		})
	}
}

func TestInitRecordsBackends(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())
	t.Setenv(plain.OptInEnv, "true")

	dir := t.TempDir()
	ctx := config.NewContextInMemory()
	cfg, _ := config.FromContext(ctx)
	require.NoError(t, cfg.Set("", BackendKey(dir, "crypto"), "age"))

	ctx, err := backend.WithCryptoBackendString(ctx, "plain")
	require.NoError(t, err)
	ctx, err = backend.WithStorageBackendString(ctx, "fs")
	require.NoError(t, err)

	s, err := New(ctx, "", dir)
	require.NoError(t, err)
	require.NoError(t, s.Init(ctx, dir, "0xDEADBEEF"))
	assert.Equal(t, "plain", cfg.GetGlobal(BackendKey(dir, "crypto")))

	ForgetBackends(ctx, dir)
	assert.Empty(t, cfg.GetGlobal(BackendKey(dir, "crypto")))
}

func TestNewRecordedStorage(t *testing.T) {
	const jj = ".jj"

	for _, tc := range []struct {
		name     string
		recorded string
		// userConfig and storeConfig are storage.backend in the user-level
		// config and in the config of the store
		userConfig  string
		storeConfig string
		dirs        []string
		want        string
		wantRecord  string
		// wantErr is the backend the error offers to accept
		wantErr string
	}{
		{name: "detected fs is not kept", want: "fs", wantRecord: backend.AutoStorage},
		{name: "detected git", dirs: []string{".git"}, want: "gogit", wantRecord: backend.AutoStorage},
		{name: "jj next to git opens as git", dirs: []string{".git", jj}, want: "gogit", wantRecord: backend.AutoStorage},
		{name: "first use does not follow the store config to jjfs", storeConfig: "jjfs", dirs: []string{".git", jj}, wantErr: "jjfs"},
		{name: "first use does not follow the store config to fs", storeConfig: "fs", dirs: []string{".git"}, wantErr: "fs"},
		{name: "first use with fs in the store config and no repository", storeConfig: "fs", want: "fs", wantRecord: "fs"},
		{name: "first use follows the user config", userConfig: "jjfs", dirs: []string{".git", jj}, want: "jjfs", wantRecord: "jjfs"},
		{name: "user config names a backend without files", userConfig: "jjfs", dirs: []string{".git"}, want: "gogit", wantRecord: backend.AutoStorage},
		{name: "recorded jjfs", recorded: "jjfs", dirs: []string{".git", jj}, want: "jjfs", wantRecord: "jjfs"},
		{name: "recorded fs with git metadata", recorded: "fs", dirs: []string{".git"}, want: "fs", wantRecord: "fs"},
		{name: "recorded git ignores the store config", recorded: "gitfs", storeConfig: "jjfs", dirs: []string{".git", jj}, want: "gogit", wantRecord: "gitfs"},
		{name: "detected ignores the store config", recorded: backend.AutoStorage, storeConfig: "fs", dirs: []string{".git"}, want: "gogit", wantRecord: backend.AutoStorage},
		{name: "recorded wins over the store config", recorded: "fs", storeConfig: "jjfs", dirs: []string{".git", jj}, want: "fs", wantRecord: "fs"},
		{name: "files of the recorded backend are gone", recorded: "jjfs", dirs: []string{".git"}, wantErr: "gitfs"},
		{name: "files of the recorded backend are gone, user config names it", recorded: "jjfs", userConfig: "jjfs", dirs: []string{".git"}, wantErr: "gitfs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOPASS_HOMEDIR", t.TempDir())
			t.Setenv("GOPASS_GIT_BACKEND", "gogit")

			_ = config.New() // records the path of the root store
			cfg := config.New()
			ctx := cfg.WithConfig(t.Context())
			dir := cfg.Path()
			require.NoError(t, os.MkdirAll(dir, 0o700))
			if len(tc.dirs) > 0 {
				_, err := backend.InitStorage(t.Context(), backend.GoGit, dir)
				require.NoError(t, err)
			}
			for _, d := range tc.dirs {
				require.NoError(t, os.MkdirAll(filepath.Join(dir, d), 0o700))
			}
			require.NoError(t, os.WriteFile(filepath.Join(dir, age.IDFile), []byte("age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq\n"), 0o600))

			key := BackendKey(dir, "storage")
			if tc.recorded != "" {
				require.NoError(t, cfg.Set("", key, tc.recorded))
			}
			if tc.userConfig != "" {
				require.NoError(t, cfg.Set("", "storage.backend", tc.userConfig))
			}
			if tc.storeConfig != "" {
				require.NoError(t, cfg.Set("<root>", "storage.backend", tc.storeConfig))
			}

			s, err := New(ctx, "", dir)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, "gopass config "+key+" "+tc.wantErr)
				assert.Equal(t, tc.recorded, cfg.GetGlobal(key), "recorded storage backend")

				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, s.Storage().Name(), "storage backend")
			assert.Equal(t, tc.wantRecord, cfg.GetGlobal(key), "recorded storage backend")
		})
	}
}

// A clone records the git backend it used before the store is opened.
func TestNewRecordsCryptFSOverGitRecord(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())
	t.Setenv("GOPASS_GIT_BACKEND", "gogit")

	ctx := ctxutil.WithAgePassphrase(config.NewContextInMemory(), "hunter2")
	cfg, _ := config.FromContext(ctx)

	a, err := age.New(ctx, false, "")
	require.NoError(t, err)
	recipient, err := a.GenerateIdentity(ctx, "", "", "hunter2")
	require.NoError(t, err)

	dir := t.TempDir()
	initCtx := backend.WithStorageBackend(backend.WithCryptoBackend(ctx, backend.Age), backend.CryptFS)
	s, err := Init(initCtx, "", dir)
	require.NoError(t, err)
	require.NoError(t, s.Init(initCtx, dir, recipient))

	key := BackendKey(dir, "storage")
	require.NoError(t, cfg.Set("", key, "gitfs"))

	s, err = New(ctx, "", dir)
	require.NoError(t, err)
	assert.Equal(t, "cryptfs", s.Storage().Name(), "storage backend")
	assert.Equal(t, "cryptfs", cfg.GetGlobal(key), "recorded storage backend")

	require.NoError(t, os.Remove(filepath.Join(dir, ".gopass-mapping")))
	_, err = New(ctx, "", dir)
	require.ErrorContains(t, err, "gopass config "+key+" gitfs")
}

func TestInitRecordsRequestedStorage(t *testing.T) {
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())
	t.Setenv(plain.OptInEnv, "true")

	dir := t.TempDir()
	ctx := config.NewContextInMemory()
	cfg, _ := config.FromContext(ctx)

	ctx = backend.WithCryptoBackend(ctx, backend.Plain)
	ctx = backend.WithStorageBackend(ctx, backend.JJFS)

	s, err := New(ctx, "", dir)
	require.NoError(t, err)
	require.NoError(t, s.Init(ctx, dir, "0xDEADBEEF"))
	assert.Equal(t, "jjfs", cfg.GetGlobal(BackendKey(dir, "storage")))

	RecordStorageBackend(ctx, dir, backend.GitFS)
	assert.Equal(t, "gitfs", cfg.GetGlobal(BackendKey(dir, "storage")))
}
