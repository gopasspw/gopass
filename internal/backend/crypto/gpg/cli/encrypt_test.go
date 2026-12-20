package cli

import (
	"bytes"
	"encoding/hex"
	"runtime"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg/gpgconf"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/tests/can"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEncryptDecrypt(t *testing.T) {
	if testing.Short() || runtime.GOOS != "linux" { // not working on darwin right now, can't test on windows
		t.Skip("skipping test in short mode.")
	}

	// necessary for setting up the env
	u := gptest.NewGUnitTester(t)
	assert.NotNil(t, u)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = backend.WithCryptoBackend(ctx, backend.GPGCLI)

	g, err := New(ctx, Config{
		Umask: fsutil.Umask(),
		Args:  gpgconf.GPGOpts(),
	})
	require.NoError(t, err)

	// import keys so GPG4Win can find them
	el := can.EmbeddedKeyRing()
	for _, e := range el {
		buf := &bytes.Buffer{}
		require.NoError(t, e.Serialize(buf))

		require.NoError(t, g.ImportPublicKey(ctx, buf.Bytes()))
	}

	plaintext := []byte("plaintext")
	var logBuf bytes.Buffer
	origWriter := debug.LogWriter
	debug.LogWriter = &logBuf
	t.Cleanup(func() {
		debug.LogWriter = origWriter
	})

	ciphertext, err := g.Encrypt(ctx, plaintext, []string{can.KeyID()})
	require.NoError(t, err)
	require.NotEmpty(t, ciphertext)
	// Encrypt tees gpg's stderr to debug.LogWriter, so benign gpg warnings
	// (e.g. "gpg: Warning: using insecure memory!" under restricted mlock
	// limits) may appear in logBuf; verify ciphertext itself is not dumped.
	sample := ciphertext[:min(len(ciphertext), 16)]
	assert.NotContains(t, logBuf.String(), hex.Dump(sample), "Encrypt must not unconditionally hex-dump ciphertext to debug.LogWriter")
	assert.NotContains(t, logBuf.String(), hex.EncodeToString(sample), "Encrypt must not unconditionally log ciphertext to debug.LogWriter")

	plaintext2, err := g.Decrypt(ctx, ciphertext)
	require.NoError(t, err)

	assert.Equal(t, plaintext, plaintext2)
}

func TestEncryptRejectsInvalidRecipients(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	g, err := New(ctx, Config{})
	require.NoError(t, err)

	_, err = g.Encrypt(ctx, []byte("plaintext"), []string{"", "   ", "-r", "--version", "%s%d%x-invalid@example.org"})
	require.Error(t, err)
}
