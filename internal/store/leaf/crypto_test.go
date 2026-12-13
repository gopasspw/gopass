package leaf

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	gpgcli "github.com/gopasspw/gopass/internal/backend/crypto/gpg/cli"
	"github.com/gopasspw/gopass/internal/backend/crypto/plain"
	"github.com/gopasspw/gopass/internal/backend/storage/fs"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGPG(t *testing.T) {
	ctx := config.NewContextInMemory()

	ctx, _, _ = captureOutput(t, ctx)

	s, err := createSubStore(t)
	require.NoError(t, err)

	require.NoError(t, s.ImportMissingPublicKeys(ctx))

	newRecp := "A3683834"
	err = s.AddRecipient(ctx, newRecp)
	require.NoError(t, err)

	require.NoError(t, s.ImportMissingPublicKeys(ctx))
}

func TestUpdateExportedPublicKeysInvalidIDs(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not found in PATH")
	}

	env := setupTwoSubkeyGPGHome(t)
	t.Setenv("GNUPGHOME", env.gpgHome)

	ctx := config.NewContextInMemory()
	ctx = gpg.WithAlwaysTrust(ctx, false)
	ctx = gpg.WithUseCache(ctx, false)
	ctx, _, _ = captureOutput(t, ctx)

	g, err := gpgcli.New(ctx, gpgcli.Config{})
	require.NoError(t, err)

	storeDir := filepath.Join(env.root, "store")
	require.NoError(t, os.MkdirAll(storeDir, 0o700))

	outPath := filepath.Join(env.root, "out")
	gpgID := env.primaryFpr + "\n--output=" + outPath + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(storeDir, ".gpg-id"), []byte(gpgID), 0o600))

	s := &Store{
		alias:   "",
		path:    storeDir,
		crypto:  g,
		storage: fs.New(storeDir),
	}

	assert.Equal(t, []string{env.primaryFpr}, s.Recipients(ctx))

	exported, err := s.UpdateExportedPublicKeys(ctx)
	require.NoError(t, err)
	assert.True(t, exported)
	assert.True(t, s.storage.Exists(ctx, filepath.Join(keyDir, env.primaryFpr)))
	assert.NoFileExists(t, outPath)

	require.Error(t, s.AddRecipient(ctx, "--invalid"))
}

// fakeKeyring is a crypto backend with a keyring. The fingerprint of a key
// file is its content.
type fakeKeyring struct {
	*plain.Mocker

	keys     []string // IDs and fingerprints the keyring holds
	imported []string
}

func (f *fakeKeyring) NeedsPublicKeyImport() bool { return true }

func (f *fakeKeyring) FindRecipients(_ context.Context, ids ...string) ([]string, error) {
	var found []string
	for _, id := range ids {
		if slices.Contains(f.keys, id) {
			found = append(found, id)
		}
	}

	return found, nil
}

func (f *fakeKeyring) GetFingerprint(_ context.Context, key []byte) (string, error) {
	return string(key), nil
}

func (f *fakeKeyring) ImportPublicKey(_ context.Context, key []byte) error {
	f.imported = append(f.imported, string(key))

	return nil
}

// newKeyringStore returns a store whose key directory dir holds one file per
// entry of keyFiles.
func newKeyringStore(t *testing.T, kr *fakeKeyring, dir string, keyFiles map[string]string) *Store {
	t.Helper()

	path := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(path, dir), 0o700))
	for id, content := range keyFiles {
		require.NoError(t, os.WriteFile(filepath.Join(path, dir, id), []byte(content), 0o600))
	}

	return &Store{path: path, crypto: kr, storage: fs.New(path)}
}

func TestImportMissingPublicKeysAsksFirst(t *testing.T) {
	const id = "0xCAFEBEEF"
	yes := func(context.Context, string, []string) bool { return true }
	no := func(context.Context, string, []string) bool { return false }

	for _, tc := range []struct {
		name       string
		callback   store.ImportCallback
		autoimport bool
		want       []string
	}{
		{name: "no callback", want: []string{"key"}},
		{name: "approved", callback: yes, want: []string{"key"}},
		{name: "declined", callback: no},
		{name: "autoimport skips the callback", callback: no, autoimport: true, want: []string{"key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := createSubStore(t)
			require.NoError(t, err)

			cfg := config.New()
			if tc.autoimport {
				require.NoError(t, cfg.Set("", "core.autoimport", "true"))
			}
			ctx, _, _ := captureOutput(t, cfg.WithConfig(t.Context()))

			require.NoError(t, s.storage.Set(ctx, filepath.Join(keyDir, id), []byte("key")))
			kr := &fakeKeyring{Mocker: plain.New()}
			s.crypto = kr
			s.SetImportFunc(tc.callback)

			require.NoError(t, s.ImportMissingPublicKeys(ctx, id))
			assert.Equal(t, tc.want, kr.imported, "keys imported by ImportMissingPublicKeys(%q)", id)
		})
	}
}

func TestImportPublicKey(t *testing.T) {
	t.Parallel()

	const id = "bob@example.org"

	for _, tc := range []struct {
		name    string
		dir     string
		files   map[string]string
		want    []string
		wantErr bool
	}{
		{name: "key file", dir: keyDir, files: map[string]string{id: "key"}, want: []string{"key"}},
		{name: "key file in the old directory", dir: oldKeyDir, files: map[string]string{id: "key"}, want: []string{"key"}},
		{name: "no key file", dir: keyDir, wantErr: true},
		{name: "key file of another ID", dir: keyDir, files: map[string]string{"alice@example.org": "key"}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			kr := &fakeKeyring{Mocker: plain.New()}
			s := newKeyringStore(t, kr, tc.dir, tc.files)

			err := s.importPublicKey(config.NewContextInMemory(), id)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.want, kr.imported, "keys imported by importPublicKey(%q)", id)
		})
	}
}

// recipientCheck reports true when there is nothing to import for an ID.
func TestRecipientCheck(t *testing.T) {
	t.Parallel()

	const (
		id  = "bob@example.org"
		fpr = "25FF1614B8F87B52FFFF99B962AF4031C82E0019"
	)

	for _, tc := range []struct {
		name    string
		id      string
		keyring []string
		files   map[string]string
		want    bool
	}{
		{name: "empty ID", id: "", want: true},
		{name: "ID that looks like a flag", id: "--foo", files: map[string]string{"--foo": fpr}, want: true},
		{name: "key in the keyring", id: id, keyring: []string{id}, files: map[string]string{id: fpr}, want: true},
		{name: "no key anywhere", id: id, want: true},
		{name: "key file only", id: id, files: map[string]string{id: fpr}},
		{name: "key file, keyring finds the key by fingerprint only", id: id, keyring: []string{fpr}, files: map[string]string{id: fpr}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newKeyringStore(t, &fakeKeyring{Mocker: plain.New(), keys: tc.keyring}, keyDir, tc.files)

			got := s.recipientCheck(config.NewContextInMemory(), tc.id)
			assert.Equal(t, tc.want, got, "recipientCheck(%q)", tc.id)
		})
	}
}
