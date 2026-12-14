package cli

import (
	"bytes"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"sync"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const pubkey = `
-----BEGIN PGP PUBLIC KEY BLOCK-----
Version: GnuPG v1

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
oLGNPe8bErLNfny6AWU0Enam6a13BxwbBrtr
=AmFu
-----END PGP PUBLIC KEY BLOCK-----
`

const pubkeyV5 = `-----BEGIN PGP PUBLIC KEY BLOCK-----

mEkFamRhtRYAAAA/AytlcQHGJY4S2Za1gwFCd82T22Ul4EmqBVrYixcVWjEgpEB1
e8M2dG7ED5VcKt85elLa2gqU/gzMx1CORDgAtBtUZXN0IEVkNDQ4IDx0ZXN0QGVk
NDQ4Lm9yZz6I6QUTFgoAaSIhBWvLYkhPMeI0e+KOsnvpdbiIgIXCuhCjdJqDej4n
0cGeBQJqZGG1GxSAAAAAAAQADm1hbnUyLDIuNSsxLjEyLDIsMgIbAQUJBaOagAUL
CQgHAgIiAgYVCgkICwIEFgIDAQIeBwIXgAAAWfUByOC5k0FSpuzsOzFyF//3glgr
Jx49bL7wEYvsUKaDr7JIk8nTBpoNbonTbySWKNQUchPgNBYm9tDtAAHHekxQXTFI
KCmDZWKk9AszRJ8HME6UpUgRL+7StRu3auYkcQ54B+iId7BXFg117fiELKScOm/j
JA0A
=sVFJ
-----END PGP PUBLIC KEY BLOCK-----`

func TestReadNamesFromKey(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	g, err := New(ctx, Config{})
	require.NoError(t, err)
	assert.NotEmpty(t, g.Binary())

	names, err := g.ReadNamesFromKey(ctx, []byte(pubkey))
	require.NoError(t, err)
	assert.Equal(t, []string{"Gopass Archive Signing Key <gopass@justwatch.com>"}, names)
}

func TestExportPublicKey(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	g, err := New(ctx, Config{})
	require.NoError(t, err)

	for _, id := range []string{"", "   ", "foobar", "-o", "--version"} {
		_, err = g.ExportPublicKey(ctx, id)
		require.Error(t, err)
	}
}

func TestExportPublicKeyHelper(t *testing.T) {
	args := flag.Args()
	if len(args) == 0 || args[0] != "--armor" {
		return
	}

	want := []string{"--armor", "--export", "--", "alice@example.org"}
	if !slices.Equal(args, want) {
		os.Exit(1)
	}

	_, _ = os.Stdout.WriteString("exported-key")
	os.Exit(0)
}

func TestExportPublicKeyArgs(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	g := &GPG{
		binary: os.Args[0],
		args:   []string{"-test.run=^TestExportPublicKeyHelper$", "--"},
	}

	out, err := g.ExportPublicKey(ctx, "alice@example.org")
	require.NoError(t, err)
	assert.Equal(t, []byte("exported-key"), out)
}

func TestExportPublicKeyKeyring(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not found in PATH")
	}

	root := shortGPGTempDir(t)
	home := filepath.Join(root, "h")
	require.NoError(t, os.MkdirAll(home, 0o700))

	fpr, _ := genGPGTestKey(t, home, "Export Tester <export@example.org>")
	t.Setenv("GNUPGHOME", gpgHomeEnv(home, runtime.GOOS))

	ctx := config.NewContextInMemory()
	g, err := New(ctx, Config{})
	require.NoError(t, err)

	pk, err := g.ExportPublicKey(ctx, fpr)
	require.NoError(t, err)
	assert.Contains(t, string(pk), "BEGIN PGP PUBLIC KEY BLOCK")

	outPath := filepath.Join(root, "out")
	for _, id := range []string{"", "   ", "-o", "--version", "--output=" + outPath} {
		_, err := g.ExportPublicKey(ctx, id)
		require.Error(t, err)
	}
	assert.NoFileExists(t, outPath)
}

func TestImportPublicKey(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not found in PATH")
	}

	src := filepath.Join(shortGPGTempDir(t), "h")
	require.NoError(t, os.MkdirAll(src, 0o700))
	fpr, _ := genGPGTestKey(t, src, "Import User <import@example.org>")
	export := func(arg string) []byte {
		buf, err := exec.CommandContext(t.Context(), "gpg", "--homedir", gpgHomeEnv(src, runtime.GOOS), "--batch", "--pinentry-mode", "loopback", "--passphrase", "", "--armor", arg, fpr).Output()
		require.NoError(t, err)

		return buf
	}
	public, secret := export("--export"), export("--export-secret-keys")

	dst := filepath.Join(shortGPGTempDir(t), "h")
	require.NoError(t, os.MkdirAll(dst, 0o700))
	t.Setenv("GNUPGHOME", gpgHomeEnv(dst, runtime.GOOS))

	ctx := gpg.WithUseCache(config.NewContextInMemory(), false)
	g, err := New(ctx, Config{})
	require.NoError(t, err)

	for _, tc := range []struct {
		name string
		key  []byte
	}{
		{name: "empty"},
		{name: "not a key", key: []byte("foobar")},
		{name: "secret key", key: secret},
		{name: "two keys", key: append(append([]byte{}, public...), pubkey...)},
		{name: "too large", key: make([]byte, maxKeySize+1)},
	} {
		require.Error(t, g.ImportPublicKey(ctx, tc.key), tc.name)
	}
	kl, err := g.listKeys(ctx, "public")
	require.NoError(t, err)
	assert.Empty(t, kl)

	require.NoError(t, g.ImportPublicKey(ctx, public))
	kl, err = g.listKeys(ctx, "public", fpr)
	require.NoError(t, err)
	assert.Len(t, kl, 1)
	kl, err = g.listKeys(ctx, "secret")
	require.NoError(t, err)
	assert.Empty(t, kl)
}

func TestImportPublicKeyRejectsSecretMultiOversized(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not found in PATH")
	}

	root := shortGPGTempDir(t)
	srcHome1 := filepath.Join(root, "s1")
	srcHome2 := filepath.Join(root, "s2")
	dstHome := filepath.Join(root, "dst")
	require.NoError(t, os.MkdirAll(srcHome1, 0o700))
	require.NoError(t, os.MkdirAll(srcHome2, 0o700))
	require.NoError(t, os.MkdirAll(dstHome, 0o700))

	srcGPGHome1 := gpgHomeEnv(srcHome1, runtime.GOOS)
	srcGPGHome2 := gpgHomeEnv(srcHome2, runtime.GOOS)
	dstGPGHome := gpgHomeEnv(dstHome, runtime.GOOS)

	fpr1, _ := genGPGTestKey(t, srcHome1, "Alice <alice@example.org>")
	fpr2, _ := genGPGTestKey(t, srcHome2, "Bob <bob@example.org>")
	require.NotEqual(t, fpr1, fpr2)

	secArmor, err := exec.CommandContext(t.Context(), "gpg", "--homedir", srcGPGHome1, "--batch", "--passphrase", "", "--armor", "--export-secret-keys", fpr1).Output()
	require.NoError(t, err)
	secBin, err := exec.CommandContext(t.Context(), "gpg", "--homedir", srcGPGHome1, "--batch", "--passphrase", "", "--export-secret-keys", fpr1).Output()
	require.NoError(t, err)
	pub1, err := exec.CommandContext(t.Context(), "gpg", "--homedir", srcGPGHome1, "--batch", "--armor", "--export", fpr1).Output()
	require.NoError(t, err)
	pub2, err := exec.CommandContext(t.Context(), "gpg", "--homedir", srcGPGHome2, "--batch", "--armor", "--export", fpr2).Output()
	require.NoError(t, err)

	multiPub := append(append([]byte{}, pub1...), '\n')
	multiPub = append(multiPub, pub2...)

	oversized := bytes.Repeat([]byte("A"), maxKeySize+1)

	t.Setenv("GNUPGHOME", dstGPGHome)
	ctx := config.NewContextInMemory()
	ctx = gpg.WithUseCache(ctx, true)
	g, err := New(ctx, Config{})
	require.NoError(t, err)

	// 1. Armored secret key must be rejected by ImportPublicKey, ReadNamesFromKey, GetFingerprint, and VerifyPublicKey.
	require.Error(t, g.ImportPublicKey(ctx, secArmor))
	_, err = g.ReadNamesFromKey(ctx, secArmor)
	require.Error(t, err)
	_, err = g.GetFingerprint(ctx, secArmor)
	require.Error(t, err)
	_, _, err = g.VerifyPublicKey(ctx, fpr1, secArmor)
	require.Error(t, err)

	// 2. Binary secret key must be rejected.
	require.Error(t, g.ImportPublicKey(ctx, secBin))
	_, err = g.GetFingerprint(ctx, secBin)
	require.Error(t, err)

	// 3. Multi-key bundle must be rejected.
	require.Error(t, g.ImportPublicKey(ctx, multiPub))
	_, err = g.ReadNamesFromKey(ctx, multiPub)
	require.Error(t, err)

	// 4. Oversized blob (> 1 MiB) must be rejected.
	require.Error(t, g.ImportPublicKey(ctx, oversized))
	_, err = g.ReadNamesFromKey(ctx, oversized)
	require.Error(t, err)
	_, err = g.GetFingerprint(ctx, oversized)
	require.Error(t, err)

	// 5. VerifyPublicKey rejects mismatched recipient fingerprint and mismatched email,
	//    and accepts matching fingerprint and email.
	_, _, err = g.VerifyPublicKey(ctx, fpr2, pub1)
	require.Error(t, err)
	_, _, err = g.VerifyPublicKey(ctx, "bob@example.org", pub1)
	require.Error(t, err)

	gotFP, gotNames, err := g.VerifyPublicKey(ctx, fpr1, pub1)
	require.NoError(t, err)
	assert.Equal(t, fpr1, gotFP)
	assert.Equal(t, []string{"Alice <alice@example.org>"}, gotNames)

	gotFP, _, err = g.VerifyPublicKey(ctx, "alice@example.org", pub1)
	require.NoError(t, err)
	assert.Equal(t, fpr1, gotFP)

	// 6. Verify listCache is purged on ImportPublicKey.
	_, _ = g.listKeys(ctx, "public", fpr1)
	require.NoError(t, g.ImportPublicKey(ctx, pub1))
	kl, err := g.listKeys(ctx, "public", fpr1)
	require.NoError(t, err)
	assert.Len(t, kl, 1)

	// Secret keyring must remain empty.
	secCheck, err := exec.CommandContext(t.Context(), "gpg", "--homedir", dstGPGHome, "--with-colons", "--list-secret-keys").Output()
	require.NoError(t, err)
	assert.NotContains(t, string(secCheck), "sec:", "secret keyring must remain empty after rejected imports")
}

func TestKeyringConcurrentArgsAndCacheNoRace(t *testing.T) {
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not found in PATH")
	}

	root := shortGPGTempDir(t)
	home := filepath.Join(root, "h")
	require.NoError(t, os.MkdirAll(home, 0o700))
	t.Setenv("GNUPGHOME", gpgHomeEnv(home, runtime.GOOS))
	t.Setenv("GOPASS_GPG_OPTS", "--no-greeting")

	ctx := config.NewContextInMemory()
	ctx = gpg.WithUseCache(ctx, true)

	bc, err := loader{}.New(ctx)
	require.NoError(t, err)
	g, ok := bc.(*GPG)
	require.True(t, ok)
	require.NoError(t, g.ImportPublicKey(ctx, []byte(pubkey)))

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = g.ReadNamesFromKey(ctx, []byte(pubkey))
			_, _ = g.GetFingerprint(ctx, []byte(pubkey))
			_, _ = g.ListRecipients(ctx)
			kl, err := g.listKeys(ctx, "public")
			if err == nil {
				sort.Sort(kl)
				_ = kl.Recipients()
				_ = kl.Fingerprints()
				_ = kl.UseableKeys(true)
			}
		}()
	}
	wg.Wait()
}

func TestReadNamesFromKeyBinary(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	g, err := New(ctx, Config{})
	require.NoError(t, err)
	assert.NotEmpty(t, g.Binary())

	block, err := armor.Decode(bytes.NewReader([]byte(pubkey)))
	require.NoError(t, err)

	binKey, err := io.ReadAll(block.Body)
	require.NoError(t, err)

	names, err := g.ReadNamesFromKey(ctx, binKey)
	require.NoError(t, err)
	assert.Equal(t, []string{"Gopass Archive Signing Key <gopass@justwatch.com>"}, names)
}

func TestGetFingerprint(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	g, err := New(ctx, Config{})
	require.NoError(t, err)
	assert.NotEmpty(t, g.Binary())

	fpr, err := g.GetFingerprint(ctx, []byte(pubkey))
	require.NoError(t, err)
	assert.Equal(t, "7379880F3D29A3B03F44B73D0C92225A97F6B666", fpr)
}

func TestGetFingerprintBinary(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	g, err := New(ctx, Config{})
	require.NoError(t, err)
	assert.NotEmpty(t, g.Binary())

	block, err := armor.Decode(bytes.NewReader([]byte(pubkey)))
	require.NoError(t, err)

	binKey, err := io.ReadAll(block.Body)
	require.NoError(t, err)

	fpr, err := g.GetFingerprint(ctx, binKey)
	require.NoError(t, err)
	assert.Equal(t, "7379880F3D29A3B03F44B73D0C92225A97F6B666", fpr)
}

func TestGetFingerprintV5(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)

	g, err := New(ctx, Config{})
	require.NoError(t, err)
	assert.NotEmpty(t, g.Binary())

	fpr, err := g.GetFingerprint(ctx, []byte(pubkeyV5))
	require.NoError(t, err)
	assert.Equal(t, "6BCB62484F31E2347BE28EB27BE975B8888085C2BA10A3749A837A3E27D1C19E", fpr)
}

func TestDescribeKeys(t *testing.T) {
	t.Parallel()

	key := func(fp, name string) gpg.Key {
		return gpg.Key{Fingerprint: fp, Identities: map[string]gpg.Identity{name: {Name: name, Email: name + "@example.org"}}}
	}
	a := key("25FF1614B8F87B52FFFF99B962AF4031C82E0019", "a")
	b := key("25FF1614B8F87B52FFFF99B962AF4031C82E2019", "b")

	for _, tc := range []struct {
		name string
		keys gpg.KeyList
		want string
	}{
		{name: "none"},
		{name: "one", keys: gpg.KeyList{a}, want: a.OneLine()},
		{name: "same key twice", keys: gpg.KeyList{a, a}, want: a.OneLine()},
		{name: "two keys", keys: gpg.KeyList{a, b}, want: "ambiguous, matches 2 keys: " + a.OneLine() + "; " + b.OneLine()},
	} {
		assert.Equal(t, tc.want, describeKeys(tc.keys), tc.name)
	}
}

func TestKeyMatches(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	g, err := New(ctx, Config{})
	require.NoError(t, err)

	fpr, err := g.GetFingerprint(ctx, []byte(pubkey))
	require.NoError(t, err)

	for _, tc := range []struct {
		id   string
		want bool
	}{
		{id: fpr, want: true},
		{id: "0x" + fpr[len(fpr)-16:], want: true},
		{id: "gopass@justwatch.com", want: true},
		{id: "<gopass@justwatch.com>", want: true},
		{id: fpr[:16]},
		{id: "0xDEADBEEFDEADBEEF"},
		{id: "someone@example.org"},
	} {
		got, err := g.KeyMatches(ctx, []byte(pubkey), tc.id)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got, "KeyMatches(pubkey, %q)", tc.id)
	}

	_, err = g.KeyMatches(ctx, []byte("foobar"), fpr)
	require.Error(t, err)
}

// revokedPubkey is a public key with a key revocation signature.
const revokedPubkey = `-----BEGIN PGP PUBLIC KEY BLOCK-----

mDMEax2z5RYJKwYBBAHaRw8BAQdArhxe6Ltdtu0xTxpENpXj9qo4pbxHF8a1CIQd
J2GVpa+IeAQgFgoAIBYhBIViNMhHzaGnTSyJ0qKatebRqs+4BQJrHbPlAh0AAAoJ
EKKatebRqs+4KaMA/1e/C2bU46qNrM7XLLi7qr7VmCSfOgWw6jfnONb3M2p6AQDD
hfsTY22/MxnE6IVR685H6zqR+j+4uxtRDukU4WI3ALQlUmV2b2tlZCBFeGFtcGxl
IDxyZXZva2VkQGV4YW1wbGUub3JnPoiQBBMWCgA4FiEEhWI0yEfNoadNLInSopq1
5tGqz7gFAmsds+UCGwEFCwkIBwIGFQoJCAsCBBYCAwECHgECF4AACgkQopq15tGq
z7jUFwD+Mxnp5MgPhkD6Mbzx46tfZu+DqZX7/9BaRqopUhg3ZIIA/RL/ZL0NWWo4
r2+FCNRCf2y9bnXHB6hBo3HoNDEn3PcGuDgEax2z5RIKKwYBBAGXVQEFAQEHQCux
14MTtcKrSG6OpbwXmCC91o5FZgstXPKa7sEumLAiAwEIB4h4BBgWCgAgFiEEhWI0
yEfNoadNLInSopq15tGqz7gFAmsds+UCGwwACgkQopq15tGqz7hmeQD/bbLp/ngW
lAVPAt9ZKNiq3M7Bi0moK+jQJ0eTcw2NcRsA/2iDN/QG3k8tGvM6msCZtyb85hQQ
IpB40k/+q3+T5vIJ
=nbfu
-----END PGP PUBLIC KEY BLOCK-----`

func TestKeyRevoked(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	g, err := New(ctx, Config{})
	require.NoError(t, err)

	for _, tc := range []struct {
		name string
		key  string
		want bool
	}{
		{name: "key", key: pubkey},
		{name: "revoked key", key: revokedPubkey, want: true},
	} {
		got, err := g.KeyRevoked(ctx, []byte(tc.key))
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.want, got, "KeyRevoked(%s)", tc.name)
	}

	_, err = g.KeyRevoked(ctx, []byte("foobar"))
	require.Error(t, err)
}
