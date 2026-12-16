package age

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twpayne/go-pinentry/v4"
	"github.com/zalando/go-keyring"
	"golang.org/x/crypto/ssh"
)

func TestWrappedRecipientPreservesLabels(t *testing.T) {
	t.Parallel()

	hybridID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	x25519ID, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	wrappedPQ := &wrappedRecipient{
		rec:      hybridID.Recipient(),
		encoding: hybridID.Recipient().String(),
	}

	// Mixing a post-quantum recipient (wrapped) with a classical X25519 recipient
	// must be rejected by age.Encrypt via WrapWithLabels.
	var buf bytes.Buffer
	_, err = age.Encrypt(&buf, wrappedPQ, x25519ID.Recipient())
	require.Error(t, err, "wrappedRecipient must preserve postquantum label incompatibility")

	// Mixing two post-quantum recipients (one wrapped, one unwrapped) must succeed.
	hybridID2, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	buf.Reset()
	wc, err := age.Encrypt(&buf, wrappedPQ, hybridID2.Recipient())
	require.NoError(t, err)
	_, err = wc.Write([]byte("pq secret"))
	require.NoError(t, err)
	require.NoError(t, wc.Close())
}

func TestWrappedRecipientSafeStr(t *testing.T) {
	t.Parallel()

	secretRec := &wrappedRecipient{encoding: "AGE-PLUGIN-YUBIKEY-1SECRETKEYMATERIAL"}
	assert.NotContains(t, secretRec.SafeStr(), "SECRETKEYMATERIAL")
	assert.Equal(t, "AGE-PLUGIN-Y...", secretRec.SafeStr())

	shortSecret := &wrappedRecipient{encoding: "AGE-SHORT"}
	assert.Equal(t, "(elided)", shortSecret.SafeStr())

	pubRec := &wrappedRecipient{encoding: "age1yubikey1qt2r3tfk7wvlykudm7ew28dqqm3h8ln9zfsxsq4lcd2w8rh4n4hhz46ur24"}
	assert.Equal(t, pubRec.encoding, pubRec.SafeStr())

	listStr := safeRecipientList{secretRec, pubRec}.SafeStr()
	assert.NotContains(t, listStr, "SECRETKEYMATERIAL")
	assert.Contains(t, listStr, pubRec.encoding)
}

type placeholderStringRecipient struct {
	tag string
}

func (r *placeholderStringRecipient) Wrap(_ []byte) ([]*age.Stanza, error) {
	return nil, nil
}

func (r *placeholderStringRecipient) String() string {
	return identityBasedRecipientString
}

func TestDedupePreservesIdentityBasedPluginRecipients(t *testing.T) {
	t.Parallel()

	r1 := &placeholderStringRecipient{tag: "token-1"}
	r2 := &placeholderStringRecipient{tag: "token-2"}

	out := dedupe([]age.Recipient{r1, r2})
	assert.Len(t, out, 2, "distinct identity-based plugin recipients must not collide in dedupe")
}

func TestHybridIdentityAddRemoveAndNewlineRejection(t *testing.T) {
	ctx := t.Context()
	a := newTestAge(t)

	pqID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	assert.True(t, isNativeAgeIdentity(pqID.String()))

	// Reject embedded newlines in identity or recipient to prevent keyring injection.
	_, err = a.addIdentitySpec(ctx, pqID.String()+"\nINJECTED", "")
	require.Error(t, err)
	_, err = a.addIdentitySpec(ctx, "AGE-PLUGIN-YUBIKEY-1GKZKJQYZL98RLMC67F9PJ", "age1yubikey1qt2r3tfk7wvlykudm7ew28dqqm3h8ln9zfsxsq4lcd2w8rh4n4hhz46ur24\nINJECTED")
	require.Error(t, err)

	// Add hybrid PQ identity cleanly without requiring a separate recipient.
	added, err := a.addIdentitySpec(ctx, pqID.String(), "")
	require.NoError(t, err)
	assert.Equal(t, pqID.Recipient().String(), fmt.Sprint(IdentityToRecipient(added)))

	// GenerateHybridIdentity also appends a valid age1pq1... identity.
	genRec, err := a.GenerateHybridIdentity(ctx, "")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(genRec, "age1pq1"))

	// Removing a non-existent identity must not rewrite the keyring file.
	beforeBytes, err := os.ReadFile(a.identity)
	require.NoError(t, err)
	removed, err := a.removeIdentity(ctx, "age1nonexistent00000000000000000000000000000000000000000000000")
	require.NoError(t, err)
	assert.False(t, removed)
	afterBytes, err := os.ReadFile(a.identity)
	require.NoError(t, err)
	assert.Equal(t, beforeBytes, afterBytes, "non-matching remove must not rewrite keyring")

	// Removing the hybrid PQ identity must succeed and leave only the generated one.
	removed, err = a.removeIdentity(ctx, pqID.Recipient().String())
	require.NoError(t, err)
	assert.True(t, removed)

	remaining, err := a.Identities(ctx)
	require.NoError(t, err)
	require.Len(t, remaining, 1)
	assert.Equal(t, genRec, fmt.Sprint(IdentityToRecipient(remaining[0])))
}

func TestOsKeyringConcurrentAndNoPersistentSentinel(t *testing.T) {
	keyring.MockInit()

	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "age.usekeychain", "true"))
	ctx := cfg.WithConfig(t.Context())

	ap := newAskPass(ctx)
	require.NotNil(t, ap)
	_, err := keyring.Get("gopass", "sentinel")
	require.ErrorIs(t, err, keyring.ErrNotFound, "newAskPass must not leave a permanent sentinel entry")

	o, ok := ap.cache.(osKeyring)
	require.True(t, ok)

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			key := "key-" + string(rune('a'+idx))
			for range 20 {
				o.Set(ctx, key, "val")
				_, _ = o.Get(key)
				o.Remove(key)
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 10 {
			o.Purge()
		}
	}()
	wg.Wait()
}

func TestPinentryExternalCacheGatedAndDistinctKeyInfo(t *testing.T) {
	t.Parallel()

	captureCmds := func(t *testing.T, key string, repeat, useKeychain bool) []string {
		t.Helper()
		proc := &recordingPinentryProcess{}
		opts := append(pinentryPassphraseOptions(key, "unlock key", repeat, useKeychain), pinentry.WithProcess(proc))
		client, err := pinentry.NewClient(opts...)
		require.NoError(t, err)
		require.NoError(t, client.Close())

		return proc.written
	}

	// Default (useKeychain=false): must NOT enable external password cache or SETKEYINFO.
	cmdsDisabled := captureCmds(t, "/home/u/.config/gopass/age/identities", false, false)
	for _, cmd := range cmdsDisabled {
		assert.NotContains(t, cmd, "allow-external-password-cache")
		assert.NotContains(t, cmd, "SETKEYINFO")
	}

	// Enabled (useKeychain=true): must enable external cache with distinct SETKEYINFO per key.
	cmdsKey1 := captureCmds(t, "/home/u/.config/gopass/age/identities", false, true)
	cmdsKey2 := captureCmds(t, "/home/u/.ssh/id_ed25519.pub", false, true)
	assert.Contains(t, cmdsKey1, "OPTION allow-external-password-cache")
	assert.Contains(t, cmdsKey2, "OPTION allow-external-password-cache")

	keyInfo1 := pinentryKeyInfo("/home/u/.config/gopass/age/identities")
	keyInfo2 := pinentryKeyInfo("/home/u/.ssh/id_ed25519.pub")
	assert.NotEqual(t, keyInfo1, keyInfo2, "different keys must have distinct SETKEYINFO values")
	assert.Contains(t, cmdsKey1, "SETKEYINFO "+keyInfo1)
	assert.Contains(t, cmdsKey2, "SETKEYINFO "+keyInfo2)
}

func TestSSHWrongPassphrasePurgeAndPerInstanceCacheAndSingleFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", home)
	t.Setenv("GOPASS_SSH_DIR", "")

	keyDir := filepath.Join(home, "custom")
	require.NoError(t, os.MkdirAll(keyDir, 0o700))

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	correctPW := []byte("correct-ssh-passphrase")
	block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "test", correctPW)
	require.NoError(t, err)
	privPath := filepath.Join(keyDir, "mykey")
	pubPath := privPath + ".pub"
	require.NoError(t, os.WriteFile(privPath, pem.EncodeToMemory(block), 0o600))
	sshPub, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(pubPath, ssh.MarshalAuthorizedKey(sshPub), 0o600))

	recp, err := agessh.NewEd25519Recipient(sshPub)
	require.NoError(t, err)
	ciphertext := encryptToRecipient(t, recp, []byte("ssh-secret"))

	// loadSSHKeys=false with single-file sshKeyPath must now load the custom key!
	a, err := New(t.Context(), false, pubPath)
	require.NoError(t, err)

	var purged []string
	attempt := 0
	a.SetPasswordCallback(func(_ string, _ bool) ([]byte, error) {
		attempt++
		if attempt == 1 {
			return []byte("wrong-passphrase"), nil
		}

		return correctPW, nil
	})
	a.SetPasswordPurgeCallback(func(key string) {
		purged = append(purged, key)
	})

	ids, err := a.getSSHIdentities(t.Context())
	require.NoError(t, err)
	require.Len(t, ids, 1, "single custom sshKeyPath must be loaded even when loadSSHKeys=false")

	// First decrypt uses wrong passphrase -> must fail AND purge cached passphrase.
	_, err = a.Decrypt(t.Context(), ciphertext)
	require.Error(t, err)
	assert.Equal(t, []string{pubPath}, purged, "wrong SSH passphrase must invoke purge callback")

	// Second decrypt uses correct passphrase -> must succeed.
	pt, err := a.Decrypt(t.Context(), ciphertext)
	require.NoError(t, err)
	assert.Equal(t, []byte("ssh-secret"), pt)

	// Lock() must clear per-instance sshCache.
	a.Lock()
	a.sshCacheMu.RLock()
	assert.Nil(t, a.sshCache, "Age.Lock() must clear per-instance sshCache")
	a.sshCacheMu.RUnlock()
}

func TestPluginUISanitizesUntrustedAndPropagatesConfirmError(t *testing.T) {
	t.Setenv("GOPASS_NO_NOTIFY", "true")
	_, stderr, _ := captureOutput(t, "")

	require.NoError(t, pluginTerminalUI.DisplayMessage("fido2\x1b[31m", "touch\x1b]0;pwned\x07 now"))
	assert.NotContains(t, stderr.String(), "\x1b")
	assert.NotContains(t, stderr.String(), "\x07")
	assert.Contains(t, stderr.String(), "fido2")
	assert.Contains(t, stderr.String(), "now")

	// Aborting selection ("q") must return an error and false, even when yes == "".
	captureOutput(t, "q\n")
	ok, err := pluginTerminalUI.Confirm("plug", "Approve?", "", "no")
	require.Error(t, err)
	assert.False(t, ok)

	// Selecting index 0 ("yes") returns (true, nil), index 1 ("no") returns (false, nil).
	captureOutput(t, "0\n")
	ok, err = pluginTerminalUI.Confirm("plug", "Approve?", "yes", "no")
	require.NoError(t, err)
	assert.True(t, ok)

	captureOutput(t, "1\n")
	ok, err = pluginTerminalUI.Confirm("plug", "Approve?", "yes", "no")
	require.NoError(t, err)
	assert.False(t, ok)
}
