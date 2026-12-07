package leaf

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	gpgcli "github.com/gopasspw/gopass/internal/backend/crypto/gpg/cli"
	"github.com/gopasspw/gopass/internal/backend/storage/fs"
	"github.com/gopasspw/gopass/internal/config"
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
