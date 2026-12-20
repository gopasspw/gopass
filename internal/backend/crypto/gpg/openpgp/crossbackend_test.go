package openpgp_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	goopenpgp "github.com/ProtonMail/go-crypto/openpgp"
	"github.com/gopasspw/gopass/internal/backend"
	_ "github.com/gopasspw/gopass/internal/backend/crypto"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	gpgcli "github.com/gopasspw/gopass/internal/backend/crypto/gpg/cli"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg/openpgp"
	_ "github.com/gopasspw/gopass/internal/backend/storage"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type staticKeyProvider struct {
	entities goopenpgp.EntityList
}

func (s *staticKeyProvider) Entities(_ context.Context) (goopenpgp.EntityList, error) {
	return s.entities, nil
}

func (s *staticKeyProvider) StoreEntity(_ context.Context, entity *goopenpgp.Entity) error {
	s.entities = append(s.entities, entity)

	return nil
}

func (s *staticKeyProvider) Lock() error {
	return nil
}

// shortGPGHome creates a short temporary directory under os.TempDir() so Unix
// domain sockets for gpg-agent never exceed sun_path length limits.
func shortGPGHome(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "gp-xbe-*") //nolint:usetesting // gpg-agent socket path requires a short directory under /tmp
	require.NoError(t, err)
	require.NoError(t, os.Chmod(dir, 0o700))
	t.Cleanup(func() {
		_ = exec.Command("gpgconf", "--homedir", dir, "--kill", "gpg-agent").Run()
		_ = os.RemoveAll(dir)
	})

	return dir
}

func runGPG(t *testing.T, gpgBin, home string, stdin []byte, args ...string) []byte {
	t.Helper()

	fullArgs := append([]string{"--homedir", home, "--batch", "--no-tty"}, args...)
	cmd := exec.CommandContext(t.Context(), gpgBin, fullArgs...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	require.NoError(t, err, "gpg %v failed:\nstdout: %s\nstderr: %s", args, stdout.String(), stderr.String())

	return stdout.Bytes()
}

func genGPGKey(t *testing.T, gpgBin, home, batchSpec string) string {
	t.Helper()

	runGPG(t, gpgBin, home, []byte(batchSpec), "--gen-key")
	colons := runGPG(t, gpgBin, home, nil, "--with-colons", "--fingerprint")
	for _, line := range strings.Split(string(colons), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) > 9 && fields[0] == "fpr" {
			return strings.ToUpper(strings.TrimSpace(fields[9]))
		}
	}
	t.Fatalf("failed to extract fingerprint from gpg output:\n%s", string(colons))

	return ""
}

func exportGPGKeyPair(t *testing.T, gpgBin, home, fpr string) ([]byte, goopenpgp.EntityList) {
	t.Helper()

	pub := runGPG(t, gpgBin, home, nil, "--armor", "--export", fpr)
	secBytes := runGPG(t, gpgBin, home, nil, "--pinentry-mode=loopback", "--passphrase", "", "--export-secret-keys", fpr)
	el, err := goopenpgp.ReadKeyRing(bytes.NewReader(secBytes))
	require.NoError(t, err)
	require.NotEmpty(t, el)

	return pub, el
}

func TestCrossBackend_GPGCLI_OpenPGP_Interop(t *testing.T) {
	if testing.Short() || runtime.GOOS == "windows" {
		t.Skip("skipping real gpg cross-backend test in short mode or on Windows")
	}
	gpgBin, err := exec.LookPath("gpg")
	if err != nil {
		t.Skip("gpg binary not found in PATH")
	}

	gpgHome := shortGPGHome(t)
	t.Setenv("GNUPGHOME", gpgHome)
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	// 1. Generate a Curve25519 (Ed25519 + Cv25519) key in real GnuPG.
	cv25519Fpr := genGPGKey(t, gpgBin, gpgHome, `
%no-protection
Key-Type: eddsa
Key-Curve: ed25519
Key-Usage: cert,sign
Subkey-Type: ecdh
Subkey-Curve: cv25519
Subkey-Usage: encrypt
Name-Real: Curve User
Name-Email: curve@example.org
Expire-Date: 0
%commit
`)

	// 2. Generate an RSA-2048 key in real GnuPG.
	rsaHome := shortGPGHome(t)
	rsaFpr := genGPGKey(t, gpgBin, rsaHome, `
%no-protection
Key-Type: RSA
Key-Length: 2048
Key-Usage: cert,sign
Subkey-Type: RSA
Subkey-Length: 2048
Subkey-Usage: encrypt
Name-Real: RSA User
Name-Email: rsa@example.org
Expire-Date: 0
%commit
`)
	// Import RSA keypair into the main gpgHome so gpgcli can test both single and multi-recipient.
	rsaPub, rsaSecEntities := exportGPGKeyPair(t, gpgBin, rsaHome, rsaFpr)
	rsaSecRaw := runGPG(t, gpgBin, rsaHome, nil, "--pinentry-mode=loopback", "--passphrase", "", "--export-secret-keys", rsaFpr)
	runGPG(t, gpgBin, gpgHome, rsaSecRaw, "--import")

	cvPub, cvSecEntities := exportGPGKeyPair(t, gpgBin, gpgHome, cv25519Fpr)

	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)
	ctx = gpg.WithUseCache(ctx, false)

	cliBE, err := gpgcli.New(ctx, gpgcli.Config{Binary: gpgBin})
	require.NoError(t, err)

	allSec := append(goopenpgp.EntityList{}, cvSecEntities...)
	allSec = append(allSec, rsaSecEntities...)
	ogpBE, err := openpgp.New(openpgp.Config{
		Dir:         filepath.Join(t.TempDir(), "openpgp"),
		KeyProvider: &staticKeyProvider{entities: allSec},
	})
	require.NoError(t, err)
	require.NoError(t, ogpBE.ImportPublicKey(ctx, cvPub))
	require.NoError(t, ogpBE.ImportPublicKey(ctx, rsaPub))

	cases := []struct {
		name       string
		recipients []string
		plaintext  []byte
	}{
		{
			name:       "Curve25519",
			recipients: []string{cv25519Fpr},
			plaintext:  []byte("curve25519-interop-secret\nuser: curve\n"),
		},
		{
			name:       "RSA-2048",
			recipients: []string{rsaFpr},
			plaintext:  []byte("rsa2048-interop-secret\nuser: rsa\n"),
		},
		{
			name:       "Multi-recipient Curve25519 + RSA-2048",
			recipients: []string{cv25519Fpr, rsaFpr},
			plaintext:  []byte("multi-recipient-interop-secret\n"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Direction 1: gpgcli encrypt -> openpgp decrypt.
			ctCLI, err := cliBE.Encrypt(ctx, tc.plaintext, tc.recipients)
			require.NoError(t, err)

			ptFromOpenPGP, err := ogpBE.Decrypt(ctx, ctCLI)
			require.NoError(t, err)
			assert.Equal(t, tc.plaintext, ptFromOpenPGP)

			// Direction 2: openpgp encrypt -> gpgcli decrypt.
			ctOGP, err := ogpBE.Encrypt(ctx, tc.plaintext, tc.recipients)
			require.NoError(t, err)

			ptFromCLI, err := cliBE.Decrypt(ctx, ctOGP)
			require.NoError(t, err)
			assert.Equal(t, tc.plaintext, ptFromCLI)

			// RecipientIDs parity across both ciphertexts and both backends.
			cliIDsOnCLI, err := cliBE.RecipientIDs(ctx, ctCLI)
			require.NoError(t, err)
			ogpIDsOnCLI, err := ogpBE.RecipientIDs(ctx, ctCLI)
			require.NoError(t, err)
			assert.ElementsMatch(t, cliIDsOnCLI, ogpIDsOnCLI)

			cliIDsOnOGP, err := cliBE.RecipientIDs(ctx, ctOGP)
			require.NoError(t, err)
			ogpIDsOnOGP, err := ogpBE.RecipientIDs(ctx, ctOGP)
			require.NoError(t, err)
			assert.ElementsMatch(t, cliIDsOnOGP, ogpIDsOnOGP)
			assert.ElementsMatch(t, cliIDsOnCLI, cliIDsOnOGP)
		})
	}

	// Direction 3: key generated by openpgp.GenerateIdentity -> imported into gpgcli.
	t.Run("openpgp GenerateIdentity interop with gpgcli", func(t *testing.T) {
		ogpGen, err := openpgp.New(openpgp.Config{Dir: filepath.Join(t.TempDir(), "openpgp-gen")})
		require.NoError(t, err)

		genFP, err := ogpGen.GenerateIdentity(ctx, "Mobile Device", "mobile@example.org", "")
		require.NoError(t, err)

		pubArmor, err := ogpGen.ExportPublicKey(ctx, genFP)
		require.NoError(t, err)
		runGPG(t, gpgBin, gpgHome, pubArmor, "--import")

		want := []byte("desktop-to-mobile-secret\n")
		ct, err := cliBE.Encrypt(ctx, want, []string{genFP})
		require.NoError(t, err)

		got, err := ogpGen.Decrypt(ctx, ct)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})
}

func TestCrossBackend_RecipientsPinV2Parity(t *testing.T) {
	if testing.Short() || runtime.GOOS == "windows" {
		t.Skip("skipping real gpg pin parity test in short mode or on Windows")
	}
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg binary not found in PATH")
	}

	gpgHome := shortGPGHome(t)
	t.Setenv("GNUPGHOME", gpgHome)
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	storeDir := filepath.Join(t.TempDir(), "store")
	require.NoError(t, os.MkdirAll(storeDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(storeDir, ".gpg-id"), []byte("DEADBEEFDEADBEEFDEADBEEFDEADBEEFDEADBEEF\n"), 0o600))

	ctxBase := config.NewContextInMemory()
	ctxBase = backend.WithStorageBackend(ctxBase, backend.FS)

	cliStore, err := leaf.New(backend.WithCryptoBackend(ctxBase, backend.GPGCLI), "", storeDir)
	require.NoError(t, err)
	ogpStore, err := leaf.New(backend.WithCryptoBackend(ctxBase, backend.OpenPGP), "", storeDir)
	require.NoError(t, err)

	cliPins, err := cliStore.RecipientPinStatuses(ctxBase)
	require.NoError(t, err)
	ogpPins, err := ogpStore.RecipientPinStatuses(ctxBase)
	require.NoError(t, err)

	require.Len(t, cliPins, 1)
	require.Len(t, ogpPins, 1)
	assert.True(t, strings.HasPrefix(cliPins[0].NewHash, "v2:"), "expected v2: pin, got %q", cliPins[0].NewHash)
	assert.Equal(t, cliPins[0].Crypto, ogpPins[0].Crypto)
	assert.Equal(t, cliPins[0].IDFile, ogpPins[0].IDFile)
	assert.Equal(t, cliPins[0].PinKey, ogpPins[0].PinKey)
	assert.Equal(t, cliPins[0].NewHash, ogpPins[0].NewHash, "v2: recipientsPin must be identical across gpgcli and openpgp")
}

func TestCrossBackend_ADR_A13_ExpiredAndRevokedParity(t *testing.T) {
	if testing.Short() || runtime.GOOS == "windows" {
		t.Skip("skipping real gpg ADR A-13 parity test in short mode or on Windows")
	}
	gpgBin, err := exec.LookPath("gpg")
	if err != nil {
		t.Skip("gpg binary not found in PATH")
	}

	// Expired key created in the past (2020-01-01, lifetime 1 day).
	expHome := shortGPGHome(t)
	expFpr := genGPGKey(t, gpgBin, expHome, `
%no-protection
Key-Type: eddsa
Key-Curve: ed25519
Key-Usage: cert,sign
Subkey-Type: ecdh
Subkey-Curve: cv25519
Subkey-Usage: encrypt
Name-Real: Expired User
Name-Email: expired@example.org
Creation-Date: 20200101T000000
Expire-Date: 1d
%commit
`)
	expPub := runGPG(t, gpgBin, expHome, nil, "--armor", "--export", expFpr)

	// Revoked key.
	revHome := shortGPGHome(t)
	revFpr := genGPGKey(t, gpgBin, revHome, `
%no-protection
Key-Type: eddsa
Key-Curve: ed25519
Key-Usage: cert,sign
Subkey-Type: ecdh
Subkey-Curve: cv25519
Subkey-Usage: encrypt
Name-Real: Revoked User
Name-Email: revoked@example.org
Expire-Date: 0
%commit
`)
	// Generate a revocation certificate via --command-fd 0 (without --batch, which disables --command-fd).
	revCmd := exec.CommandContext(t.Context(), gpgBin, "--homedir", revHome, "--no-tty", "--status-fd", "2", "--command-fd", "0", "--gen-revoke", revFpr)
	revCmd.Stdin = strings.NewReader("y\n0\n\ny\n")
	revCertBytes, err := revCmd.Output()
	require.NoError(t, err)
	runGPG(t, gpgBin, revHome, revCertBytes, "--import")
	revPub := runGPG(t, gpgBin, revHome, nil, "--armor", "--export", revFpr)

	// Combine both public keys into one gpgHome and one openpgp keyring.
	testHome := shortGPGHome(t)
	runGPG(t, gpgBin, testHome, expPub, "--import")
	runGPG(t, gpgBin, testHome, revPub, "--import")
	t.Setenv("GNUPGHOME", testHome)
	t.Setenv("GOPASS_HOMEDIR", t.TempDir())

	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)
	ctx = gpg.WithUseCache(ctx, false)

	cliBE, err := gpgcli.New(ctx, gpgcli.Config{Binary: gpgBin})
	require.NoError(t, err)

	ogpBE, err := openpgp.New(openpgp.Config{Dir: filepath.Join(t.TempDir(), "openpgp")})
	require.NoError(t, err)
	require.NoError(t, ogpBE.ImportPublicKey(ctx, expPub))
	require.NoError(t, ogpBE.ImportPublicKey(ctx, revPub))

	// Both backends MUST reject expired key even under gpg.always-trust=true.
	_, err = cliBE.Encrypt(ctx, []byte("secret"), []string{expFpr})
	require.Error(t, err, "gpgcli must reject expired key under always-trust=true")
	_, err = ogpBE.Encrypt(ctx, []byte("secret"), []string{expFpr})
	require.ErrorIs(t, err, openpgp.ErrKeyExpired, "openpgp must reject expired key under always-trust=true")

	// Both backends MUST reject revoked key even under gpg.always-trust=true.
	_, err = cliBE.Encrypt(ctx, []byte("secret"), []string{revFpr})
	require.Error(t, err, "gpgcli must reject revoked key under always-trust=true")
	_, err = ogpBE.Encrypt(ctx, []byte("secret"), []string{revFpr})
	require.ErrorIs(t, err, openpgp.ErrKeyRevoked, "openpgp must reject revoked key under always-trust=true")
}
