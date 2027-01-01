package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSplitPacket(t *testing.T) {
	t.Parallel()

	for in, out := range map[string]map[string]string{
		"": {},
		":pubkey enc packet: version 3, algo 1, keyid 00F0FF00FFC00F0F": {
			"algo":    "1",
			"keyid":   "00F0FF00FFC00F0F",
			"version": "3",
		},
		":pubkey enc packet: version 6, algo 18, fp 0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF": {
			"algo":    "18",
			"fp":      "0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF",
			"version": "6",
		},
		":encrypted data packet:": {},
	} {
		assert.Equal(t, out, splitPacket(in))
	}
}

func TestRecipientsWithGPGOptions(t *testing.T) {
	binary, err := exec.LookPath("gpg")
	if err != nil {
		t.Skip("gpg not found in PATH")
	}

	root := shortGPGTempDir(t)
	emptyHome := filepath.Join(root, "empty")
	keyHome := filepath.Join(root, "keys")
	gpgKeyHome := gpgHomeEnv(keyHome, runtime.GOOS)
	if len(strings.Fields(gpgKeyHome)) != 1 {
		t.Skip("GOPASS_GPG_OPTS cannot represent a homedir containing whitespace")
	}
	require.NoError(t, os.Mkdir(emptyHome, 0o700))
	require.NoError(t, os.Mkdir(keyHome, 0o700))

	const email = "options@example.org"
	primary, subkey := genGPGTestKey(t, keyHome, "Options Tester <"+email+">")
	require.NotEmpty(t, subkey)
	t.Setenv("GNUPGHOME", gpgHomeEnv(emptyHome, runtime.GOOS))
	t.Setenv("GOPASS_GPG_OPTS", "--homedir "+gpgKeyHome)
	t.Setenv("GOPASS_GPG_BINARY", binary)

	ctx := config.NewContextInMemory()
	g, err := (loader{}).New(ctx)
	require.NoError(t, err)

	listed, err := g.ListRecipients(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{primary}, listed)

	found, err := g.FindRecipients(ctx, email)
	require.NoError(t, err)
	require.Equal(t, []string{primary}, found)

	ciphertext, err := g.Encrypt(ctx, []byte("test message"), found)
	require.NoError(t, err)
	ids, err := g.RecipientIDs(ctx, ciphertext)
	require.NoError(t, err)
	assert.Equal(t, []string{subkey}, ids)
}

type subkeyTestKeyring struct {
	root       string
	home       string
	gpgHome    string
	primaryFpr string
	sub1Fpr    string
	sub2Fpr    string
	signSubFpr string
}

func setupSubkeyTestKeyring(t *testing.T) subkeyTestKeyring {
	t.Helper()

	root := shortGPGTempDir(t)
	home := filepath.Join(root, "h")
	require.NoError(t, os.MkdirAll(home, 0o700))

	gpgHome := gpgHomeEnv(home, runtime.GOOS)

	primaryFpr, sub1Fpr := genGPGTestKey(t, home, "Subkey User <subkey@example.org>")
	require.Len(t, sub1Fpr, 40, "expected initial encryption subkey")

	// Add a second encryption subkey and a signing-only subkey.
	addEncCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--batch", "--passphrase", "", "--quick-add-key", primaryFpr, "cv25519", "encr", "never")
	addOut, err := addEncCmd.CombinedOutput()
	require.NoError(t, err, "quick-add-key encr failed: %s", string(addOut))

	addSignCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--batch", "--passphrase", "", "--quick-add-key", primaryFpr, "ed25519", "sign", "never")
	addOut, err = addSignCmd.CombinedOutput()
	require.NoError(t, err, "quick-add-key sign failed: %s", string(addOut))

	// Collect all subkey fingerprints.
	listCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--with-colons", "--with-fingerprint", "--list-public-keys", primaryFpr)
	listOut, err := listCmd.Output()
	require.NoError(t, err)

	var sub2Fpr, signSubFpr, curSubCap string
	for line := range strings.SplitSeq(string(listOut), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) < 10 {
			continue
		}
		switch fields[0] {
		case "sub":
			curSubCap = fields[11]
		case "fpr":
			if curSubCap == "" {
				continue
			}
			fp := fields[9]
			switch {
			case strings.Contains(curSubCap, "e") && fp != sub1Fpr:
				sub2Fpr = fp
			case strings.Contains(curSubCap, "s") && !strings.Contains(curSubCap, "e"):
				signSubFpr = fp
			}
			curSubCap = ""
		}
	}
	require.Len(t, sub2Fpr, 40, "expected second encryption subkey")
	require.Len(t, signSubFpr, 40, "expected signing-only subkey")

	return subkeyTestKeyring{
		root:       root,
		home:       home,
		gpgHome:    gpgHome,
		primaryFpr: primaryFpr,
		sub1Fpr:    sub1Fpr,
		sub2Fpr:    sub2Fpr,
		signSubFpr: signSubFpr,
	}
}

func TestSubkeysFindEncryptAndRecipientIDs(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not found in PATH")
	}

	kr := setupSubkeyTestKeyring(t)
	root, gpgHome, primaryFpr, sub1Fpr, sub2Fpr, signSubFpr := kr.root, kr.gpgHome, kr.primaryFpr, kr.sub1Fpr, kr.sub2Fpr, kr.signSubFpr

	t.Setenv("GNUPGHOME", gpgHome)

	ctx := config.NewContextInMemory()
	ctx = gpg.WithAlwaysTrust(ctx, false)
	ctx = gpg.WithUseCache(ctx, false)

	g, err := New(ctx, Config{})
	require.NoError(t, err)

	// 1. 40-char subkey fingerprint with '!' is preserved.
	recps, err := g.FindRecipients(ctx, sub1Fpr+"!")
	require.NoError(t, err)
	assert.Equal(t, []string{sub1Fpr + "!"}, recps)

	// 2. Lowercase 0x-prefixed 16-char subkey ID with '!' is preserved.
	sub1Lower := "0x" + strings.ToLower(sub1Fpr[len(sub1Fpr)-16:]) + "!"
	recps, err = g.FindRecipients(ctx, sub1Lower)
	require.NoError(t, err)
	assert.Equal(t, []string{sub1Lower}, recps)

	// 3. Two forced subkeys of the same primary key are both preserved.
	recps, err = g.FindRecipients(ctx, sub1Fpr+"!", sub2Fpr+"!")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{sub1Fpr + "!", sub2Fpr + "!"}, recps)

	// 4. Signing-only subkey with '!' is rejected and does NOT fall back to primary key.
	recps, err = g.FindRecipients(ctx, signSubFpr+"!")
	require.NoError(t, err)
	assert.Empty(t, recps)

	// 5. Fingerprint preserves subkey fingerprint + '!' for forced subkeys, primary for non-forced.
	assert.Equal(t, sub1Fpr+"!", g.Fingerprint(ctx, sub1Lower))
	assert.Equal(t, primaryFpr, g.Fingerprint(ctx, sub1Fpr))

	// 6. Encrypting to a single forced subkey encrypts ONLY to that subkey.
	ct1, err := g.Encrypt(ctx, []byte("secret-one"), []string{sub1Fpr + "!"})
	require.NoError(t, err)
	ids1, err := g.RecipientIDs(ctx, ct1)
	require.NoError(t, err)
	assert.Equal(t, []string{sub1Fpr}, ids1)

	pt1, err := g.Decrypt(ctx, ct1)
	require.NoError(t, err)
	assert.Equal(t, []byte("secret-one"), pt1)

	// 7. Encrypting to both forced subkeys encrypts to BOTH subkeys.
	ctBoth, err := g.Encrypt(ctx, []byte("secret-both"), []string{sub1Fpr + "!", sub2Fpr + "!"})
	require.NoError(t, err)
	idsBoth, err := g.RecipientIDs(ctx, ctBoth)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{sub1Fpr, sub2Fpr}, idsBoth)

	// 8. Encrypting to a signing-only forced subkey fails.
	_, err = g.Encrypt(ctx, []byte("nope"), []string{signSubFpr + "!"})
	require.Error(t, err)

	// 9. Offline primary key (sec#) with only sub1 secret subkey can still find identity & decrypt.
	// Import public key + ownertrust and copy only sub1's private keygrip file so
	// we avoid --export-secret-subkeys/--import agent keywrap issues on some GnuPG 2.4 builds.
	offlineHome := filepath.Join(root, "offline")
	require.NoError(t, os.MkdirAll(offlineHome, 0o700))
	offlineGPGHome := gpgHomeEnv(offlineHome, runtime.GOOS)
	t.Cleanup(func() {
		_ = exec.Command("gpgconf", "--homedir", offlineGPGHome, "--kill", "gpg-agent").Run()
	})

	expPubCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--batch", "--export", primaryFpr)
	pubBytes, err := expPubCmd.Output()
	require.NoError(t, err)

	expTrustCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--export-ownertrust")
	otrust, err := expTrustCmd.Output()
	require.NoError(t, err)

	impPubCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", offlineGPGHome, "--batch", "--import")
	impPubCmd.Stdin = bytes.NewReader(pubBytes)
	impOut, err := impPubCmd.CombinedOutput()
	require.NoError(t, err, "import public key failed: %s", string(impOut))

	impTrustCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", offlineGPGHome, "--import-ownertrust")
	impTrustCmd.Stdin = bytes.NewReader(otrust)
	impOut, err = impTrustCmd.CombinedOutput()
	require.NoError(t, err, "import ownertrust failed: %s", string(impOut))

	grpCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--with-colons", "--with-keygrip", "--list-secret-keys", primaryFpr)
	grpOut, err := grpCmd.Output()
	require.NoError(t, err)
	sub1Keygrip := ""
	curFpr := ""
	for line := range strings.SplitSeq(string(grpOut), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) < 10 {
			continue
		}
		switch fields[0] {
		case "fpr":
			curFpr = fields[9]
		case "grp":
			if curFpr == sub1Fpr {
				sub1Keygrip = fields[9]
			}
		}
	}
	require.Len(t, sub1Keygrip, 40, "expected 40-char keygrip for sub1")

	srcKeyFile := filepath.Join(kr.home, "private-keys-v1.d", sub1Keygrip+".key")
	keyData, err := os.ReadFile(srcKeyFile)
	require.NoError(t, err)
	dstKeyDir := filepath.Join(offlineHome, "private-keys-v1.d")
	require.NoError(t, os.MkdirAll(dstKeyDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dstKeyDir, sub1Keygrip+".key"), keyData, 0o600))

	t.Setenv("GNUPGHOME", offlineGPGHome)
	gOffline, err := New(ctx, Config{})
	require.NoError(t, err)

	ids, err := gOffline.FindIdentities(ctx, sub1Fpr+"!")
	require.NoError(t, err)
	assert.Equal(t, []string{"0x" + primaryFpr[len(primaryFpr)-16:]}, ids)

	ptOffline, err := gOffline.Decrypt(ctx, ct1)
	require.NoError(t, err)
	assert.Equal(t, []byte("secret-one"), ptOffline)
}

func TestAlwaysTrustRejectsUnusableAndAmbiguousKeys(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not found in PATH")
	}

	root := shortGPGTempDir(t)
	home := filepath.Join(root, "h")
	require.NoError(t, os.MkdirAll(home, 0o700))
	gpgHome := gpgHomeEnv(home, runtime.GOOS)

	t.Cleanup(func() {
		_ = exec.Command("gpgconf", "--homedir", gpgHome, "--kill", "gpg-agent").Run()
	})

	makeAndImport := func(sub, uid string) (string, string, string) {
		subDir := filepath.Join(root, sub)
		require.NoError(t, os.MkdirAll(subDir, 0o700))
		subGPG := gpgHomeEnv(subDir, runtime.GOOS)
		fpr, subFpr := genGPGTestKey(t, subDir, uid)
		pubBytes, err := exec.CommandContext(t.Context(), "gpg", "--homedir", subGPG, "--batch", "--armor", "--export", fpr).Output()
		require.NoError(t, err)
		impCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--batch", "--import")
		impCmd.Stdin = bytes.NewReader(pubBytes)
		outBytes, err := impCmd.CombinedOutput()
		require.NoError(t, err, "import pubkey %s failed: %s", uid, string(outBytes))

		return fpr, subFpr, filepath.Join(subDir, "openpgp-revocs.d", fpr+".rev")
	}

	validFpr, _, _ := makeAndImport("k1", "Valid User <valid@example.org>")

	revokedFpr, _, revPath := makeAndImport("k2", "Revoked User <revoked@example.org>")
	revRaw, err := os.ReadFile(revPath)
	require.NoError(t, err)
	revCert := strings.Replace(string(revRaw), "\n:-----BEGIN PGP PUBLIC KEY BLOCK-----", "\n-----BEGIN PGP PUBLIC KEY BLOCK-----", 1)
	impRev := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--batch", "--import")
	impRev.Stdin = strings.NewReader(revCert)
	outBytes, err := impRev.CombinedOutput()
	require.NoError(t, err, "import revocation cert failed: %s", string(outBytes))

	disabledFpr, disabledSubFpr, _ := makeAndImport("k3", "Disabled User <disabled@example.org>")
	require.Len(t, disabledSubFpr, 40)
	disCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--batch", "--yes", "--command-fd", "0", "--edit-key", disabledFpr)
	disCmd.Stdin = strings.NewReader("disable\nquit\n")
	outBytes, err = disCmd.CombinedOutput()
	require.NoError(t, err, "disable key failed: %s", string(outBytes))

	signOnlyCmd := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHome, "--batch", "--passphrase", "", "--quick-generate-key", "Sign Only <signonly@example.org>", "ed25519", "sign", "never")
	outBytes, err = signOnlyCmd.CombinedOutput()
	require.NoError(t, err, "quick-generate-key sign-only failed: %s", string(outBytes))

	dupFpr1, _, _ := makeAndImport("k5", "Dup One <dup@example.org>")
	dupFpr2, _, _ := makeAndImport("k6", "Dup Two <dup@example.org>")
	require.NotEqual(t, dupFpr1, dupFpr2)

	t.Setenv("GNUPGHOME", gpgHome)

	ctx := config.NewContextInMemory()
	ctx = gpg.WithAlwaysTrust(ctx, true)
	ctx = gpg.WithUseCache(ctx, false)

	g, err := New(ctx, Config{})
	require.NoError(t, err)

	recps, err := g.FindRecipients(ctx, "valid@example.org")
	require.NoError(t, err)
	assert.Equal(t, []string{validFpr}, recps)
	assert.Len(t, recps[0], 40)

	recps, err = g.FindRecipients(ctx, revokedFpr)
	require.NoError(t, err)
	assert.Empty(t, recps, "revoked key must not be returned by FindRecipients")
	_, err = g.Encrypt(ctx, []byte("secret"), []string{revokedFpr})
	require.Error(t, err, "Encrypt must reject revoked key")

	recps, err = g.FindRecipients(ctx, disabledFpr)
	require.NoError(t, err)
	assert.Empty(t, recps, "disabled primary key must not be returned by FindRecipients")
	recps, err = g.FindRecipients(ctx, disabledSubFpr+"!")
	require.NoError(t, err)
	assert.Empty(t, recps, "forced subkey of disabled parent must not be returned by FindRecipients")
	_, err = g.Encrypt(ctx, []byte("secret"), []string{disabledSubFpr + "!"})
	require.Error(t, err, "Encrypt must reject forced subkey of disabled parent")

	recps, err = g.FindRecipients(ctx, "signonly@example.org")
	require.NoError(t, err)
	assert.Empty(t, recps, "signing-only key must not be returned by FindRecipients")
	_, err = g.Encrypt(ctx, []byte("secret"), []string{"signonly@example.org"})
	require.Error(t, err, "Encrypt must reject signing-only key")

	_, err = g.Encrypt(ctx, []byte("secret"), []string{"nonexistent-wkd@example.org"})
	require.Error(t, err, "Encrypt must fail closed on missing key")

	_, err = g.FindRecipients(ctx, "dup@example.org")
	require.ErrorIs(t, err, backend.ErrAmbiguousRecipient)
	_, err = g.Encrypt(ctx, []byte("secret"), []string{"dup@example.org"})
	require.Error(t, err, "Encrypt must reject ambiguous recipient")
}

func TestRecipientIDsPreservesUnknownAndAnonymousRecipients(t *testing.T) {
	if testing.Short() || runtime.GOOS != "linux" {
		t.Skip("skipping real gpg test in short mode or non-linux")
	}
	gpgBin, err := exec.LookPath("gpg")
	if err != nil {
		t.Skip("gpg binary not found")
	}

	attackerHome := shortGPGTempDir(t)
	victimHome := shortGPGTempDir(t)

	victimFpr, victimSubFpr := genGPGTestKey(t, victimHome, "Victim <victim@example.org>")
	extraFpr, extraSubFpr := genGPGTestKey(t, attackerHome, "Extra <extra@example.org>")

	expCmd := exec.CommandContext(t.Context(), gpgBin, "--homedir", victimHome, "--export", victimFpr)
	victimPub, err := expCmd.Output()
	require.NoError(t, err)

	impCmd := exec.CommandContext(t.Context(), gpgBin, "--homedir", attackerHome, "--batch", "--import")
	impCmd.Stdin = bytes.NewReader(victimPub)
	impOut, err := impCmd.CombinedOutput()
	require.NoError(t, err, "import victim pubkey failed: %s", string(impOut))

	encCmd := exec.CommandContext(t.Context(), gpgBin, "--homedir", attackerHome, "--batch", "--yes", "--trust-model", "always", "--encrypt", "-r", victimFpr, "-r", extraFpr)
	encCmd.Stdin = bytes.NewReader([]byte("secret\n"))
	ciphertext, err := encCmd.Output()
	require.NoError(t, err)

	anonCmd := exec.CommandContext(t.Context(), gpgBin, "--homedir", victimHome, "--batch", "--yes", "--trust-model", "always", "--throw-keyids", "--encrypt", "-r", victimFpr)
	anonCmd.Stdin = bytes.NewReader([]byte("anon-secret\n"))
	anonCiphertext, err := anonCmd.Output()
	require.NoError(t, err)

	t.Setenv("GNUPGHOME", victimHome)
	ctx := config.NewContextInMemory()
	g, err := New(ctx, Config{Binary: gpgBin})
	require.NoError(t, err)

	recps, err := g.RecipientIDs(ctx, ciphertext)
	require.NoError(t, err)
	require.Len(t, recps, 2, "must retain both known victim and unknown extra recipient")
	assert.Contains(t, recps, victimSubFpr)
	assert.Contains(t, recps, strings.ToUpper(extraSubFpr[len(extraSubFpr)-16:]))

	anonRecps, err := g.RecipientIDs(ctx, anonCiphertext)
	require.NoError(t, err)
	assert.Contains(t, anonRecps, "0000000000000000", "anonymous --throw-keyids recipient must be preserved")
}
