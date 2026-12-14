package leaf

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	gpgcli "github.com/gopasspw/gopass/internal/backend/crypto/gpg/cli"
	"github.com/gopasspw/gopass/internal/backend/crypto/plain"
	"github.com/gopasspw/gopass/internal/backend/storage/fs"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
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

// fakeKeyring is a crypto backend with a keyring. A key file holds
// "<fingerprint>[ <ID it matches>][ revoked]"; without an ID it matches any.
type fakeKeyring struct {
	*plain.Mocker

	keys     map[string]string // ID -> fingerprint of the key in the keyring
	imported []string
}

func (f *fakeKeyring) NeedsPublicKeyImport() bool { return true }

func (f *fakeKeyring) FindRecipients(ctx context.Context, ids ...string) ([]string, error) {
	var found []string
	for _, id := range ids {
		if f.Fingerprint(ctx, id) != "" {
			found = append(found, id)
		}
	}

	return found, nil
}

func (f *fakeKeyring) Fingerprint(_ context.Context, id string) string {
	for k, fp := range f.keys {
		if k == id || fp == id {
			return fp
		}
	}

	return ""
}

func (f *fakeKeyring) GetFingerprint(_ context.Context, key []byte) (string, error) {
	fp, _, _ := strings.Cut(string(key), " ")

	return fp, nil
}

func (f *fakeKeyring) KeyMatches(_ context.Context, key []byte, id string) (bool, error) {
	fields := strings.Fields(string(key))

	return len(fields) < 2 || fields[1] == id, nil
}

func (f *fakeKeyring) KeyRevoked(_ context.Context, key []byte) (bool, error) {
	return strings.HasSuffix(string(key), " revoked"), nil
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
		mount      string // config that holds core.autoimport; empty: user config
		want       []string
	}{
		{name: "no callback"},
		{name: "approved", callback: yes, want: []string{"key"}},
		{name: "declined", callback: no},
		{name: "autoimport skips the callback", callback: no, autoimport: true, want: []string{"key"}},
		{name: "autoimport, no callback", autoimport: true, want: []string{"key"}},
		{name: "autoimport in the store config", autoimport: true, mount: "<root>"},
		{name: "autoimport in the store config still asks", callback: no, autoimport: true, mount: "<root>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := createSubStore(t)
			require.NoError(t, err)

			require.NoError(t, config.New().SetPath(s.path))
			cfg := config.New()
			if tc.autoimport {
				require.NoError(t, cfg.Set(tc.mount, "core.autoimport", "true"))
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

func TestImportPublicKeyChecksKeyFile(t *testing.T) {
	t.Parallel()

	const (
		fpr   = "25FF1614B8F87B52FFFF99B962AF4031C82E0019"
		other = "25FF1614B8F87B52FFFF99B962AF4031C82E2019"
		email = "bob@example.org"
	)

	for _, tc := range []struct {
		name    string
		id      string
		file    string
		keyring map[string]string
		wantErr bool
	}{
		{name: "fingerprint, matching key", id: fpr, file: fpr + " " + fpr},
		{name: "fingerprint, other key", id: fpr, file: other + " " + other, wantErr: true},
		{name: "email, no key in keyring", id: email, file: fpr + " " + email},
		{name: "email, key without that email", id: email, file: fpr + " alice@example.org", wantErr: true},
		{name: "email, same key in keyring", id: email, file: fpr + " " + email, keyring: map[string]string{email: fpr}},
		{name: "email, other key in keyring", id: email, file: other + " " + email, keyring: map[string]string{email: fpr}, wantErr: true},
		{name: "short key ID, other key in keyring", id: "C82E0019", file: other + " C82E0019", keyring: map[string]string{"C82E0019": fpr}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			kr := &fakeKeyring{Mocker: plain.New(), keys: tc.keyring}
			s := newKeyringStore(t, kr, keyDir, map[string]string{tc.id: tc.file})

			err := s.importPublicKey(config.NewContextInMemory(), tc.id)
			assert.Equal(t, tc.wantErr, err != nil, "importPublicKey(%q) error: %v", tc.id, err)
			assert.Equal(t, !tc.wantErr, len(kr.imported) == 1, "imported")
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
		keyring map[string]string
		files   map[string]string
		want    bool
	}{
		{name: "empty ID", id: "", want: true},
		{name: "ID that looks like a flag", id: "--foo", files: map[string]string{"--foo": fpr}, want: true},
		{name: "key in the keyring", id: id, keyring: map[string]string{id: fpr}, files: map[string]string{id: fpr}, want: true},
		{name: "key in the keyring, no key file", id: id, keyring: map[string]string{id: fpr}, want: true},
		{name: "key in the keyring, key file with a revocation", id: id, keyring: map[string]string{id: fpr}, files: map[string]string{id: fpr + " " + id + " revoked"}},
		{name: "no key anywhere", id: id, want: true},
		{name: "key file only", id: id, files: map[string]string{id: fpr}},
		{name: "key file, keyring finds the key by fingerprint only", id: id, keyring: map[string]string{fpr: fpr}, files: map[string]string{id: fpr}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newKeyringStore(t, &fakeKeyring{Mocker: plain.New(), keys: tc.keyring}, keyDir, tc.files)

			got := s.recipientCheck(config.NewContextInMemory(), tc.id)
			assert.Equal(t, tc.want, got, "recipientCheck(%q)", tc.id)
		})
	}
}

func TestImportPublicKeysHardening(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not found in PATH")
	}

	root := t.TempDir()
	srcHome := filepath.Join(root, "src")
	dstHome := filepath.Join(root, "dst")
	if runtimeDir, err := os.MkdirTemp("/tmp", "gp-imp-*"); err == nil { //nolint:usetesting // need short path under /tmp for macOS gpg-agent socket
		t.Cleanup(func() { _ = os.RemoveAll(runtimeDir) })
		srcHome = filepath.Join(runtimeDir, "s")
		dstHome = filepath.Join(runtimeDir, "d")
	}
	require.NoError(t, os.MkdirAll(srcHome, 0o700))
	require.NoError(t, os.MkdirAll(dstHome, 0o700))
	srcGPG := msysGPGHome(srcHome)
	dstGPG := msysGPGHome(dstHome)
	t.Cleanup(func() {
		_ = exec.Command("gpgconf", "--homedir", srcGPG, "--kill", "gpg-agent").Run()
		_ = exec.Command("gpgconf", "--homedir", dstGPG, "--kill", "gpg-agent").Run()
	})

	genKey := func(uid string) string {
		out, err := exec.CommandContext(t.Context(), "gpg", "--homedir", srcGPG, "--batch", "--passphrase", "", "--quick-gen-key", uid, "default", "default", "never").CombinedOutput()
		require.NoError(t, err, string(out))
		listOut, err := exec.CommandContext(t.Context(), "gpg", "--homedir", srcGPG, "--with-colons", "--with-fingerprint", "--list-public-keys", uid).Output()
		require.NoError(t, err)
		for line := range strings.SplitSeq(string(listOut), "\n") {
			if strings.HasPrefix(line, "fpr:") {
				fields := strings.Split(line, ":")
				if len(fields) >= 10 {
					return fields[9]
				}
			}
		}
		t.Fatalf("no fpr for %s", uid)

		return ""
	}

	fprA := genKey("Alice <alice@example.org>")
	fprB := genKey("Mallory <mallory@example.org>")

	pubA, err := exec.CommandContext(t.Context(), "gpg", "--homedir", srcGPG, "--batch", "--armor", "--export", fprA).Output()
	require.NoError(t, err)
	pubB, err := exec.CommandContext(t.Context(), "gpg", "--homedir", srcGPG, "--batch", "--armor", "--export", fprB).Output()
	require.NoError(t, err)
	secB, err := exec.CommandContext(t.Context(), "gpg", "--homedir", srcGPG, "--batch", "--passphrase", "", "--armor", "--export-secret-keys", fprB).Output()
	require.NoError(t, err)

	t.Setenv("GNUPGHOME", dstGPG)
	ctx := config.NewContextInMemory()
	ctx = gpg.WithAlwaysTrust(ctx, true)
	ctx = gpg.WithUseCache(ctx, false)
	ctx, _, _ = captureOutput(t, ctx)

	g, err := gpgcli.New(ctx, gpgcli.Config{})
	require.NoError(t, err)

	storeDir := filepath.Join(root, "store1")
	require.NoError(t, os.MkdirAll(filepath.Join(storeDir, keyDir), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(storeDir, ".gpg-id"), []byte(fprA+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(storeDir, keyDir, fprA), pubA, 0o600))

	s := &Store{
		alias:   "",
		path:    storeDir,
		crypto:  g,
		storage: fs.New(storeDir),
	}
	require.NoError(t, s.ImportMissingPublicKeys(ctx))
	kl, _ := g.FindRecipients(ctx, fprA)
	assert.Empty(t, kl, "must fail closed and NOT import when importCallback is nil and core.autoimport is false")

	require.NoError(t, os.WriteFile(filepath.Join(storeDir, keyDir, fprA), pubB, 0o600))
	s.SetImportFunc(func(_ context.Context, _ string, _ []string) bool { return true })
	require.NoError(t, s.ImportMissingPublicKeys(ctx))
	kl, _ = g.FindRecipients(ctx, fprB)
	assert.Empty(t, kl, "mismatched public key must not be imported")

	storeDir2 := filepath.Join(root, "store2")
	require.NoError(t, os.MkdirAll(filepath.Join(storeDir2, keyDir), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(storeDir2, ".gpg-id"), []byte(fprB+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(storeDir2, keyDir, fprB), secB, 0o600))
	ctx2 := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)
	ctx2 = gpg.WithUseCache(ctx2, false)
	ctx2, _, _ = captureOutput(t, ctx2)
	s2 := &Store{
		alias:   "",
		path:    storeDir2,
		crypto:  g,
		storage: fs.New(storeDir2),
	}
	s2.SetImportFunc(func(_ context.Context, _ string, _ []string) bool { return true })
	require.NoError(t, s2.ImportMissingPublicKeys(ctx2))
	secCheck, err := exec.CommandContext(t.Context(), "gpg", "--homedir", dstGPG, "--with-colons", "--list-secret-keys").Output()
	require.NoError(t, err)
	assert.Empty(t, strings.TrimSpace(string(secCheck)), "secret key must never be imported from .public-keys/")

	require.NoError(t, os.WriteFile(filepath.Join(storeDir2, "outside.txt"), []byte("keep-me"), 0o600))
	_, err = s2.getPublicKey(ctx2, "../outside.txt")
	require.Error(t, err)
	_, err = publicKeyPath(keyDir, "../outside.txt")
	require.Error(t, err)
	_, err = publicKeyPath(keyDir, "..")
	require.Error(t, err)
	_, err = publicKeyPath(keyDir, "a\\b")
	require.Error(t, err)
	_, err = publicKeyPath(keyDir, "bad\x1bkey")
	require.Error(t, err)
	data, err := os.ReadFile(filepath.Join(storeDir2, "outside.txt"))
	require.NoError(t, err)
	assert.Equal(t, "keep-me", string(data))
}

func TestNilCryptoGuardsDoNotPanic(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	td := t.TempDir()

	s := &Store{
		alias:   "broken",
		path:    td,
		crypto:  nil,
		storage: fs.New(td),
	}

	assert.False(t, s.IsInitialized(ctx))
	assert.False(t, s.Exists(ctx, "foo"))
	assert.Equal(t, "foo", s.Passfile("foo"))

	_, err := s.Get(ctx, "foo")
	require.ErrorIs(t, err, backend.ErrNoCryptoBackend)

	sec := secrets.NewAKV()
	sec.SetPassword("pw")
	require.ErrorIs(t, s.Set(ctx, "foo", sec), backend.ErrNoCryptoBackend)
	require.ErrorIs(t, s.CheckRecipients(ctx), backend.ErrNoCryptoBackend)
	require.ErrorIs(t, s.ImportMissingPublicKeys(ctx), backend.ErrNoCryptoBackend)
	require.ErrorIs(t, s.Fsck(ctx, "", nil), backend.ErrNoCryptoBackend)
	_, err = s.GetRecipients(ctx, "")
	require.ErrorIs(t, err, backend.ErrNoCryptoBackend)
	_, err = s.ListRevisions(ctx, "foo")
	require.ErrorIs(t, err, backend.ErrNoCryptoBackend)
	_, _, err = s.LinkTarget(ctx, "foo")
	require.ErrorIs(t, err, backend.ErrNoCryptoBackend)
}
