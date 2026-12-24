package tests

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/gopasspw/gopass/tests/can"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSync(t *testing.T) {
	ts := newTester(t)
	defer ts.teardown()

	ts.initStore()

	out, err := ts.run("sync")
	require.NoError(t, err)
	assert.Contains(t, out, "All done")
}

func TestSyncPushFailure(t *testing.T) {
	ts := newTester(t)
	defer ts.teardown()

	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_AUTHOR_NAME", "gopass test")
	t.Setenv("GIT_AUTHOR_EMAIL", "gopass@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "gopass test")
	t.Setenv("GIT_COMMITTER_EMAIL", "gopass@example.com")

	out, err := ts.run("init --crypto=gpgcli --storage=gitfs " + keyID)
	require.NoError(t, err, "%s", out)

	out, err = ts.run("sync")
	require.NoError(t, err, "%s", out)
	require.Contains(t, out, "Skipped (no remote)")

	remote := filepath.Join(ts.tempDir, "remote.git")
	out, err = ts.runCmd([]string{"git", "init", "--bare", remote}, nil)
	require.NoError(t, err, "%s", out)

	repo := ts.storeDir("root")
	out, err = ts.runCmd([]string{"git", "-C", repo, "remote", "add", "origin", remote}, nil)
	require.NoError(t, err, "%s", out)

	out, err = ts.run("sync")
	require.NoError(t, err, "%s", out)
	require.Contains(t, out, "All done")

	// Keep the fetch URL valid so only the push fails.
	out, err = ts.runCmd([]string{"git", "-C", repo, "remote", "set-url", "--push", "origin", filepath.Join(ts.tempDir, "missing.git")}, nil)
	require.NoError(t, err, "%s", out)

	out, err = ts.run("sync")
	assert.Contains(t, out, "Failed to push")
	assert.NotContains(t, out, "Failed to pull")
	assert.NotContains(t, out, "All done")
	require.NoError(t, err, "%s", out)
}

func createGPGKey(t *testing.T, ts *tester, name, email string) string {
	t.Helper()
	e, err := openpgp.NewEntity(name, "", email, &packet.Config{
		RSABits: 4096,
	})
	require.NoError(t, err)

	for _, id := range e.Identities {
		err := id.SelfSignature.SignUserId(id.UserId.Id, e.PrimaryKey, e.PrivateKey, &packet.Config{})
		require.NoError(t, err)
	}

	el := can.EmbeddedKeyRing()
	el = append(el, e)

	fn := filepath.Join(ts.gpgDir(), "pubring.gpg")
	fh, err := os.Create(fn)
	require.NoError(t, err)

	for _, e := range el {
		require.NoError(t, e.Serialize(fh))
	}
	require.NoError(t, fh.Close())

	fn = filepath.Join(ts.gpgDir(), "secring.gpg")
	fh, err = os.Create(fn)
	require.NoError(t, err)

	for _, e := range el {
		if e.PrivateKey != nil {
			require.NoError(t, e.SerializePrivate(fh, nil))
		}
	}
	require.NoError(t, fh.Close())

	return e.PrimaryKey.KeyIdShortString()
}

func TestSyncKeepSubkey(t *testing.T) {
	ts := newTester(t)
	defer ts.teardown()

	// init store
	ts.initStore()

	// create a new key
	keyID := createGPGKey(t, ts, "sub-store-key", "sub-store-key@example.com")

	// create a secret in a subdirectory
	secretPath := "project_123/secret1"
	out, err := ts.run("insert -f " + secretPath)
	require.NoError(t, err, "failed to insert secret: %s", out)

	// create .gpg-id file
	subDir := filepath.Join(ts.storeDir("root"), "project_123")
	require.NoError(t, os.MkdirAll(subDir, 0o755))
	gpgIDFile := filepath.Join(subDir, ".gpg-id")
	err = os.WriteFile(gpgIDFile, []byte(keyID), 0o644)
	require.NoError(t, err)

	// re-encrypt the secret
	out, err = ts.run("fsck --decrypt " + filepath.Dir(secretPath))
	require.NoError(t, err, "failed to fsck: %s", out)

	// sync the store
	out, err = ts.run("sync")
	require.NoError(t, err, "failed to sync: %s", out)

	// export the public key
	pubKeyFile := filepath.Join(ts.storeDir("root"), ".public-keys", keyID)
	out, err = ts.runCmd([]string{"gpg", "--armor", "--export", keyID}, nil)
	require.NoError(t, err, "failed to export key: %s", out)
	err = os.WriteFile(pubKeyFile, []byte(out), 0o644)
	require.NoError(t, err)

	// run sync again
	out, err = ts.run("sync")
	require.NoError(t, err, "failed to sync: %s", out)

	// check if the public key file still exists
	assert.FileExists(t, pubKeyFile, "public key file should exist")
}

func TestAutoPushInterval(t *testing.T) {
	ts := newTester(t)
	defer ts.teardown()

	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_AUTHOR_NAME", "gopass test")
	t.Setenv("GIT_AUTHOR_EMAIL", "gopass@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "gopass test")
	t.Setenv("GIT_COMMITTER_EMAIL", "gopass@example.com")

	out, err := ts.run("init --crypto=gpgcli --storage=gitfs " + keyID)
	require.NoError(t, err, "%s", out)

	remote := filepath.Join(ts.tempDir, "remote.git")
	out, err = ts.runCmd([]string{"git", "init", "--bare", remote}, nil)
	require.NoError(t, err, "%s", out)

	repo := ts.storeDir("root")
	out, err = ts.runCmd([]string{"git", "-C", repo, "remote", "add", "origin", remote}, nil)
	require.NoError(t, err, "%s", out)

	// First generate pushes immediately.
	out, err = ts.run("generate -f first")
	require.NoError(t, err, "%s", out)
	assert.NotContains(t, out, "Skipping auto-push")

	remoteFiles, err := ts.runCmd([]string{"git", "--git-dir", remote, "ls-tree", "--name-only", "HEAD"}, nil)
	require.NoError(t, err, "%s", remoteFiles)
	assert.Contains(t, remoteFiles, "first.gpg")

	// Second generate within the default 1m interval commits locally but skips pushing.
	out, err = ts.run("generate -f second")
	require.NoError(t, err, "%s", out)
	assert.Contains(t, out, "Skipping auto-push")

	remoteFiles, err = ts.runCmd([]string{"git", "--git-dir", remote, "ls-tree", "--name-only", "HEAD"}, nil)
	require.NoError(t, err, "%s", remoteFiles)
	assert.NotContains(t, remoteFiles, "second.gpg")

	// Explicit sync always pushes immediately.
	out, err = ts.run("sync")
	require.NoError(t, err, "%s", out)
	remoteFiles, err = ts.runCmd([]string{"git", "--git-dir", remote, "ls-tree", "--name-only", "HEAD"}, nil)
	require.NoError(t, err, "%s", remoteFiles)
	assert.Contains(t, remoteFiles, "second.gpg")

	// Setting autopush.interval to 0 disables rate limiting and pushes immediately.
	out, err = ts.run("config autopush.interval 0")
	require.NoError(t, err, "%s", out)
	out, err = ts.run("generate -f third")
	require.NoError(t, err, "%s", out)
	assert.NotContains(t, out, "Skipping auto-push")

	remoteFiles, err = ts.runCmd([]string{"git", "--git-dir", remote, "ls-tree", "--name-only", "HEAD"}, nil)
	require.NoError(t, err, "%s", remoteFiles)
	assert.Contains(t, remoteFiles, "third.gpg")
}
