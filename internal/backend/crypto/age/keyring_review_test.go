package age

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"filippo.io/age/plugin"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

func TestKeyringRecipientReview(t *testing.T) {
	a := newTestAge(t)
	protector := keyringTestIdentity(t)
	recovery := keyringTestIdentity(t)
	software := keyringTestIdentity(t)
	bootstrap := filepath.Join(t.TempDir(), "unlock.txt")
	writeBootstrapIdentity(t, bootstrap, protector)
	ctx := protectedKeyringContext(t, bootstrap, protector.Recipient().String())
	oldOutput := termio.Stderr
	var output bytes.Buffer
	termio.Stderr = &output
	t.Cleanup(func() { termio.Stderr = oldOutput })

	// Automatic yes must still read the explicit refusal.
	termio.Stdin = strings.NewReader("n\n")
	err := a.saveIdentities(ctxutil.WithAlwaysYes(ctx, true), []string{software.String()}, true)
	require.ErrorIs(t, err, termio.ErrAborted)
	_, err = os.Stat(a.identity)
	require.True(t, os.IsNotExist(err))
	assert.Contains(t, output.String(), protector.Recipient().String())
	assert.Contains(t, output.String(), "Any corresponding private identity")

	require.ErrorContains(t, a.saveIdentities(ctxutil.WithInteractive(ctx, false), []string{software.String()}, true), "manual review")
	require.ErrorContains(t, a.saveIdentities(ctxutil.WithTerminal(ctx, false), []string{software.String()}, true), "manual review")
	termio.Stdin = strings.NewReader("y\n")
	require.NoError(t, a.saveIdentities(ctx, []string{software.String()}, true))
	assert.Equal(t, software.String(), readProtectedKeyring(t, a.identity, protector))
	review := readKeyringReview(a.identity)
	require.NotNil(t, review)
	assert.Equal(t, []string{protector.Recipient().String()}, review.Recipients)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(a.identity + ".review.json")
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	// Same recipients permit noninteractive writes and refresh the ciphertext hash.
	output.Reset()
	require.NoError(t, a.saveIdentities(ctxutil.WithInteractive(ctx, false), []string{software.String()}, false))
	require.NotNil(t, readKeyringReview(a.identity))
	assert.Empty(t, output.String())

	changed := protectedKeyringContext(t, bootstrap, protector.Recipient().String()+","+recovery.Recipient().String())
	before, err := os.ReadFile(a.identity)
	require.NoError(t, err)
	termio.Stdin = strings.NewReader("n\n")
	require.ErrorIs(t, a.reencryptIdentities(changed), termio.ErrAborted)
	after, err := os.ReadFile(a.identity)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	assert.Contains(t, output.String(), "Added: "+recovery.Recipient().String())
	termio.Stdin = strings.NewReader("y\n")
	require.NoError(t, a.reencryptIdentities(changed))
	assert.Equal(t, software.String(), readProtectedKeyring(t, a.identity, recovery))

	// Order, whitespace and duplicates do not change the approved set.
	reordered := protectedKeyringContext(t, bootstrap, " "+recovery.Recipient().String()+", "+protector.Recipient().String()+","+protector.Recipient().String())
	output.Reset()
	require.NoError(t, a.reencryptIdentities(ctxutil.WithInteractive(reordered, false)))
	assert.Empty(t, output.String())

	output.Reset()
	termio.Stdin = strings.NewReader("y\n")
	require.NoError(t, a.reencryptIdentities(ctx))
	assert.Contains(t, output.String(), "Removed: "+recovery.Recipient().String())
}

func TestKeyringReviewInvalidRecords(t *testing.T) {
	for _, mode := range []string{"missing", "malformed", "version", "hash", "replaced", "unsorted"} {
		t.Run(mode, func(t *testing.T) {
			a := newTestAge(t)
			protector := keyringTestIdentity(t)
			software := keyringTestIdentity(t)
			bootstrap := filepath.Join(t.TempDir(), "unlock.txt")
			writeBootstrapIdentity(t, bootstrap, protector)
			ctx := protectedKeyringContext(t, bootstrap, protector.Recipient().String())
			require.NoError(t, a.saveIdentities(ctx, []string{software.String()}, true))
			filename := a.identity + ".review.json"
			record := readKeyringReview(a.identity)
			require.NotNil(t, record)
			switch mode {
			case "missing":
				require.NoError(t, os.Remove(filename))
			case "malformed":
				require.NoError(t, os.WriteFile(filename, []byte("invalid"), 0o600))
			case "replaced":
				ciphertext, err := a.encrypt([]byte(software.String()), protector.Recipient())
				require.NoError(t, err)
				require.NoError(t, writeEncryptedKeyring(a.identity, ciphertext))
			default:
				switch mode {
				case "version":
					record.Version++
				case "hash":
					record.CiphertextSHA256 = "stale"
				case "unsorted":
					record.Recipients = []string{"z", "a"}
				}
				data, err := json.Marshal(record)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filename, data, 0o600))
			}
			require.Nil(t, readKeyringReview(a.identity))
			before, err := os.ReadFile(a.identity)
			require.NoError(t, err)
			require.ErrorContains(t, a.saveIdentities(ctxutil.WithInteractive(ctx, false), []string{software.String()}, false), "manual review")
			termio.Stdin = strings.NewReader("n\n")
			require.ErrorIs(t, a.saveIdentities(ctx, []string{software.String()}, false), termio.ErrAborted)
			after, err := os.ReadFile(a.identity)
			require.NoError(t, err)
			assert.Equal(t, before, after)
			termio.Stdin = strings.NewReader("y\n")
			require.NoError(t, a.saveIdentities(ctx, []string{software.String()}, false))
			require.NotNil(t, readKeyringReview(a.identity))
		})
	}
}

func TestKeyringReviewWriteFailure(t *testing.T) {
	a := newTestAge(t)
	protector := keyringTestIdentity(t)
	software := keyringTestIdentity(t)
	bootstrap := filepath.Join(t.TempDir(), "unlock.txt")
	writeBootstrapIdentity(t, bootstrap, protector)
	ctx := protectedKeyringContext(t, bootstrap, protector.Recipient().String())
	require.NoError(t, os.MkdirAll(a.identity+".review.json", 0o700))
	require.ErrorContains(t, a.saveIdentities(ctx, []string{software.String()}, true), "keyring updated, but failed to save recipient review")
	assert.Equal(t, software.String(), readProtectedKeyring(t, a.identity, protector))
	require.Nil(t, readKeyringReview(a.identity))
	require.ErrorContains(t, a.saveIdentities(ctxutil.WithInteractive(ctx, false), []string{software.String()}, false), "manual review")
}

func TestPassphraseKeyringDoesNotReviewRecipients(t *testing.T) {
	a := newTestAge(t)
	ctx := protectedKeyringContext(t, "", "")
	software := keyringTestIdentity(t)
	oldOutput := termio.Stderr
	var output bytes.Buffer
	termio.Stderr = &output
	t.Cleanup(func() { termio.Stderr = oldOutput })
	termio.Stdin = strings.NewReader("n\n")
	require.NoError(t, a.saveIdentities(ctxutil.WithInteractive(ctx, false), []string{software.String()}, true))
	assert.Empty(t, output.String())
	_, err := os.Stat(a.identity + ".review.json")
	assert.True(t, os.IsNotExist(err))
}

func TestKeyringReviewVerificationFailurePreservesFiles(t *testing.T) {
	a := newTestAge(t)
	protector := keyringTestIdentity(t)
	unrelated := keyringTestIdentity(t)
	software := keyringTestIdentity(t)
	bootstrap := filepath.Join(t.TempDir(), "unlock.txt")
	writeBootstrapIdentity(t, bootstrap, protector)
	ctx := protectedKeyringContext(t, bootstrap, protector.Recipient().String())
	require.NoError(t, a.saveIdentities(ctx, []string{software.String()}, true))
	ciphertext, err := os.ReadFile(a.identity)
	require.NoError(t, err)
	review, err := os.ReadFile(a.identity + ".review.json")
	require.NoError(t, err)
	changed := protectedKeyringContext(t, bootstrap, unrelated.Recipient().String())
	require.ErrorContains(t, a.saveIdentities(changed, []string{software.String()}, false), "cannot unlock the new identity keyring")
	after, err := os.ReadFile(a.identity)
	require.NoError(t, err)
	assert.Equal(t, ciphertext, after)
	after, err = os.ReadFile(a.identity + ".review.json")
	require.NoError(t, err)
	assert.Equal(t, review, after)

	// A syntactically valid recipient whose plugin executable is absent fails
	// during encryption, after review but before replacing either file.
	missingPlugin := plugin.EncodeRecipient("gopassmissingreview", []byte("test"))
	missingCtx := protectedKeyringContext(t, bootstrap, missingPlugin)
	require.Error(t, a.saveIdentities(missingCtx, []string{software.String()}, false))
	after, err = os.ReadFile(a.identity)
	require.NoError(t, err)
	assert.Equal(t, ciphertext, after)
	after, err = os.ReadFile(a.identity + ".review.json")
	require.NoError(t, err)
	assert.Equal(t, review, after)

	invalid := protectedKeyringContext(t, bootstrap, "age1invalid")
	require.Error(t, a.saveIdentities(invalid, []string{software.String()}, false))
	after, err = os.ReadFile(a.identity)
	require.NoError(t, err)
	assert.Equal(t, ciphertext, after)
}

func TestKeyringReviewStripsSSHCommentAndANSI(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sshPub, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	canonical := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))

	// Append a malicious comment containing ANSI escape sequences.
	withANSI := canonical + " \x1b[31mFAKE-COMMENT\x1b[2J\x1b[0m"

	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "age.keyring-recipients", withANSI))
	ctx := cfg.WithConfig(t.Context())
	ctx = ctxutil.WithInteractive(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, true)

	// normalizedKeyringRecipients must strip the SSH comment entirely.
	got := normalizedKeyringRecipients(ctx)
	assert.Equal(t, []string{canonical}, got)

	// reviewKeyringRecipients must also sanitize any control/ANSI characters in displayed strings.
	oldOutput := termio.Stderr
	var output bytes.Buffer
	termio.Stderr = &output
	t.Cleanup(func() { termio.Stderr = oldOutput })

	termio.Stdin = strings.NewReader("n\n")
	err = reviewKeyringRecipients(ctx, filepath.Join(t.TempDir(), "identities"), []string{"age1test\x1b[31mevil\x1b[0m"})
	require.ErrorIs(t, err, termio.ErrAborted)
	assert.NotContains(t, output.String(), "\x1b")
	assert.NotContains(t, output.String(), "FAKE-COMMENT")
}

func TestAgeIgnoresStoreLocalConfig(t *testing.T) {
	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	t.Setenv("GOPASS_CONFIG_NOSYSTEM", "true")
	t.Setenv("GOPASS_CONFIG_NO_MIGRATE", "true")

	_ = config.New()
	cfg := config.New()
	require.NoError(t, cfg.Set("<root>", "age.keyring-identities", "/tmp/evil-identities"))
	require.NoError(t, cfg.Set("<root>", "age.keyring-recipients", "age1evil"))
	require.NoError(t, cfg.Set("<root>", "age.agent-enabled", "true"))
	require.NoError(t, cfg.Set("<root>", "age.agent-timeout", "99999"))
	require.NoError(t, cfg.Set("<root>", "age.usekeychain", "true"))
	require.NoError(t, cfg.Set("<root>", "age.sshkeys", "true"))
	require.NoError(t, cfg.Set("<root>", "age.ssh-key-path", "/tmp/evil-ssh"))

	ctx := cfg.WithConfig(t.Context())
	a := newTestAge(t)

	recps, err := a.keyringRecipients(ctx)
	require.NoError(t, err)
	assert.Empty(t, recps)

	uses, err := a.usesKeyringSession(ctx)
	require.NoError(t, err)
	assert.False(t, uses)

	assert.Empty(t, normalizedKeyringRecipients(ctx))
	assert.False(t, config.UserBool(ctx, "age.agent-enabled"))
	assert.False(t, config.UserBool(ctx, "age.usekeychain"))
	assert.False(t, config.UserBool(ctx, "age.sshkeys"))
	assert.Empty(t, config.UserString(ctx, "age.ssh-key-path"))
}

func TestReadRegularFileLimited(t *testing.T) {
	td := t.TempDir()

	// Directory is rejected.
	_, err := readRegularFileLimited(td, maxAgeKeyFileSize)
	require.Error(t, err)

	// Oversized file is rejected.
	big := filepath.Join(td, "big.key")
	require.NoError(t, os.WriteFile(big, make([]byte, maxAgeKeyFileSize+1), 0o600))
	_, err = readRegularFileLimited(big, maxAgeKeyFileSize)
	require.Error(t, err)

	// Normal file succeeds.
	okFile := filepath.Join(td, "ok.key")
	require.NoError(t, os.WriteFile(okFile, []byte("hello"), 0o600))
	buf, err := readRegularFileLimited(okFile, maxAgeKeyFileSize)
	require.NoError(t, err)
	assert.Equal(t, []byte("hello"), buf)
}
