package api_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"
	goopenpgp "github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	agebackend "github.com/gopasspw/gopass/internal/backend/crypto/age"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	openpgpbackend "github.com/gopasspw/gopass/internal/backend/crypto/gpg/openpgp"
	"github.com/gopasspw/gopass/internal/backend/storage/gogit"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/api"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

type testAgeProvider struct {
	mu         sync.Mutex
	identities []age.Identity
	recipients []string
	lockCalls  atomic.Int32
}

func (p *testAgeProvider) Identities(_ context.Context) ([]age.Identity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]age.Identity(nil), p.identities...), nil
}

func (p *testAgeProvider) Recipients(_ context.Context) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]string(nil), p.recipients...), nil
}

func (p *testAgeProvider) Lock() error {
	p.lockCalls.Add(1)

	return nil
}

type testOpenPGPProvider struct {
	mu        sync.Mutex
	entities  goopenpgp.EntityList
	lockCalls atomic.Int32
}

func (p *testOpenPGPProvider) Entities(_ context.Context) (goopenpgp.EntityList, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append(goopenpgp.EntityList(nil), p.entities...), nil
}

func (p *testOpenPGPProvider) StoreEntity(_ context.Context, e *goopenpgp.Entity) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.entities = append(p.entities, e)

	return nil
}

func (p *testOpenPGPProvider) Lock() error {
	p.lockCalls.Add(1)

	return nil
}

type testTransportProvider struct {
	credsFn  func(ctx context.Context, rawURL string) (*api.GitCredentials, error)
	verifyFn func(ctx context.Context, hostname, keyType, fingerprintSHA256 string, knownMismatch bool) (api.HostKeyDecision, error)
}

func (p *testTransportProvider) CredentialsForURL(ctx context.Context, rawURL string) (*api.GitCredentials, error) {
	if p.credsFn != nil {
		return p.credsFn(ctx, rawURL)
	}

	return nil, nil //nolint:nilnil // nil credentials with nil error signals no provider-managed creds
}

func (p *testTransportProvider) VerifySSHHostKey(ctx context.Context, hostname, keyType, fingerprintSHA256 string, knownMismatch bool) (api.HostKeyDecision, error) {
	if p.verifyFn != nil {
		return p.verifyFn(ctx, hostname, keyType, fingerprintSHA256, knownMismatch)
	}

	return api.HostKeyReject, nil
}

func setupIsolatedEnv(t *testing.T) string {
	t.Helper()

	td := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", td)
	t.Setenv("GOPASS_CONFIG_NO_MIGRATE", "true")
	t.Setenv("GOPASS_CONFIG", filepath.Join(td, "config"))
	t.Setenv("PASSWORD_STORE_DIR", "")
	t.Setenv("GOPASS_AGE_PASSWORD", "")

	return td
}

func entityFingerprintHex(e *goopenpgp.Entity) string {
	return strings.ToUpper(hex.EncodeToString(e.PrimaryKey.Fingerprint))
}

func newTestOpenPGPEntity(t *testing.T, name, email string) *goopenpgp.Entity {
	t.Helper()

	cfg := &packet.Config{
		Algorithm:              packet.PubKeyAlgoEdDSA,
		Curve:                  packet.Curve25519,
		DefaultHash:            crypto.SHA256,
		DefaultCipher:          packet.CipherAES256,
		DefaultCompressionAlgo: packet.CompressionNone,
		Time:                   func() time.Time { return time.Now().Add(-time.Hour) },
	}
	e, err := goopenpgp.NewEntity(name, "", email, cfg)
	require.NoError(t, err)

	return e
}

func writeEncryptedSecring(t *testing.T, dir string, entity *goopenpgp.Entity, passphrase []byte) {
	t.Helper()

	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, entity.PrivateKey.Encrypt(passphrase))
	for i := range entity.Subkeys {
		if entity.Subkeys[i].PrivateKey != nil {
			require.NoError(t, entity.Subkeys[i].PrivateKey.Encrypt(passphrase))
		}
	}

	f, err := os.OpenFile(filepath.Join(dir, openpgpbackend.DefaultSecringFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	require.NoError(t, entity.SerializePrivateWithoutSigning(f, nil))
}

func writePubring(t *testing.T, dir string, entities ...*goopenpgp.Entity) {
	t.Helper()

	require.NoError(t, os.MkdirAll(dir, 0o700))
	f, err := os.OpenFile(filepath.Join(dir, openpgpbackend.DefaultPubringFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	for _, e := range entities {
		require.NoError(t, e.Serialize(f))
	}
}

func TestHostCallbacksAgeProviderAndFailClosed(t *testing.T) {
	td := setupIsolatedEnv(t)

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	recp := id.Recipient().String()

	rootDir := filepath.Join(td, "age-store")
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".age-recipients"), []byte(recp+"\n"), 0o600))

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "storage.backend", "fs"))
	require.NoError(t, cfg.Set("", "recipients.check", "false"))

	ctx := ctxutil.WithHidden(t.Context(), true)

	// 1. All-nil HostCallbacks must fail closed for age operations (AgeIdentityProvider == nil).
	gpNil, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{}))
	require.NoError(t, err)

	sec := secrets.New()
	sec.SetPassword("age-secret-value")
	// Encrypting requires recipients; Set succeeds only if decryption/identity lookup isn't blocked,
	// so seed a ciphertext with our recipient and verify Get fails closed with ErrCallbackNotConfigured.
	prov := &testAgeProvider{
		identities: []age.Identity{id},
		recipients: []string{recp},
	}
	gpProv, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		AgeIdentityProvider: prov,
	}))
	require.NoError(t, err)
	require.NoError(t, gpProv.Set(ctx, "app/token", sec))

	_, err = gpNil.Get(ctx, "app/token", "latest")
	require.Error(t, err)
	require.NoError(t, gpNil.Close(ctx))

	// 2. WithRequireKeyProviders(true) fails closed even when PromptPassphrase is provided.
	gpStrict, err := api.NewWithOptions(ctx,
		api.WithHostCallbacks(api.HostCallbacks{
			PromptPassphrase: func(_ context.Context, _ string, _ bool) ([]byte, error) {
				return []byte("unused"), nil
			},
		}),
		api.WithRequireKeyProviders(true),
	)
	require.NoError(t, err)
	_, err = gpStrict.Get(ctx, "app/token", "latest")
	require.Error(t, err)
	require.NoError(t, gpStrict.Close(ctx))

	// 3. Provided AgeIdentityProvider decrypts cleanly and Lock/Close propagate Lock().
	got, err := gpProv.Get(ctx, "app/token", "latest")
	require.NoError(t, err)
	assert.Equal(t, "age-secret-value", got.Password())

	require.NoError(t, gpProv.Lock())
	assert.GreaterOrEqual(t, prov.lockCalls.Load(), int32(1))

	beforeClose := prov.lockCalls.Load()
	require.NoError(t, gpProv.Close(ctx))
	assert.Greater(t, prov.lockCalls.Load(), beforeClose)
}

func TestHostCallbacksOpenPGPProviderPassphraseAndKeyImport(t *testing.T) {
	td := setupIsolatedEnv(t)

	alice := newTestOpenPGPEntity(t, "Alice", "alice@example.com")
	aliceFP := entityFingerprintHex(alice)

	bob := newTestOpenPGPEntity(t, "Bob", "bob@example.com")
	bobFP := entityFingerprintHex(bob)

	rootDir := filepath.Join(td, "pgp-store")
	require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".public-keys"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".gpg-id"), []byte(aliceFP+"\n"+bobFP+"\n"), 0o600))

	// Export Bob's public key into .public-keys/<bobFP>.
	var bobPub []byte
	{
		tmpFile := filepath.Join(td, "bob.pub")
		f, err := os.OpenFile(tmpFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		require.NoError(t, err)
		require.NoError(t, bob.Serialize(f))
		require.NoError(t, f.Close())
		bobPub, err = os.ReadFile(tmpFile)
		require.NoError(t, err)
	}
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".public-keys", bobFP), bobPub, 0o600))

	// Seed pubring.gpg with Alice only (Bob is missing and must be reviewed via ConfirmKeyImport).
	pgpDir := filepath.Join(appdir.UserConfig(), "openpgp")
	writePubring(t, pgpDir, alice)

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "crypto.backend", "openpgp"))
	require.NoError(t, cfg.Set("", "storage.backend", "fs"))
	require.NoError(t, cfg.Set("", "core.autoimport", "false"))
	require.NoError(t, cfg.Set("", "recipients.check", "false"))

	ctx := ctxutil.WithHidden(t.Context(), true)

	// 1. ConfirmKeyImport == nil fails closed: Bob's key is NOT imported during Sync.
	prov := &testOpenPGPProvider{entities: goopenpgp.EntityList{alice}}
	gpDenyNil, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		OpenPGPKeyProvider: prov,
	}))
	require.NoError(t, err)
	require.NoError(t, gpDenyNil.SyncMount(ctx, ""))

	oCheck, err := openpgpbackend.New(openpgpbackend.Config{Dir: pgpDir})
	require.NoError(t, err)
	foundBob, err := oCheck.FindRecipients(gpg.WithAlwaysTrust(cfg.WithConfig(ctx), true), bobFP)
	require.NoError(t, err)
	assert.Empty(t, foundBob, "nil ConfirmKeyImport must fail closed and refuse importing Bob's key")
	require.NoError(t, gpDenyNil.Close(ctx))

	// 2. ConfirmKeyImport returning true approves importing Bob's verified key.
	var importedKeyID string
	var importedNames []string
	gpApproveImport, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		OpenPGPKeyProvider: prov,
		ConfirmKeyImport: func(_ context.Context, keyID string, names []string) bool {
			importedKeyID = keyID
			importedNames = names

			return true
		},
	}))
	require.NoError(t, err)
	require.NoError(t, gpApproveImport.SyncMount(ctx, ""))
	assert.Contains(t, importedKeyID, bobFP)
	assert.NotEmpty(t, importedNames)

	oCheck2, err := openpgpbackend.New(openpgpbackend.Config{Dir: pgpDir})
	require.NoError(t, err)
	foundBob, err = oCheck2.FindRecipients(gpg.WithAlwaysTrust(cfg.WithConfig(ctx), true), bobFP)
	require.NoError(t, err)
	assert.NotEmpty(t, foundBob, "approved ConfirmKeyImport must import Bob's key")

	// 3. Encrypt & decrypt round-trip using OpenPGPKeyProvider + Lock propagation.
	sec := secrets.New()
	sec.SetPassword("openpgp-secret-pw")
	require.NoError(t, gpApproveImport.Set(ctx, "team/secret", sec))

	got, err := gpApproveImport.Get(ctx, "team/secret", "latest")
	require.NoError(t, err)
	assert.Equal(t, "openpgp-secret-pw", got.Password())

	require.NoError(t, gpApproveImport.Lock())
	assert.GreaterOrEqual(t, prov.lockCalls.Load(), int32(1))
	require.NoError(t, gpApproveImport.Close(ctx))

	// 4. All-nil HostCallbacks (OpenPGPKeyProvider == nil, PromptPassphrase == nil) fails closed.
	gpAllNil, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{}))
	require.NoError(t, err)
	_, err = gpAllNil.Get(ctx, "team/secret", "latest")
	require.Error(t, err)
	require.NoError(t, gpAllNil.Close(ctx))

	// 5. Desktop fallback secring.gpg unlocked via PromptPassphrase (OpenPGPKeyProvider == nil).
	passphrase := []byte("desktop-secring-pass")
	aliceEnc := newTestOpenPGPEntity(t, "AliceEnc", "alice-enc@example.com")
	aliceEncFP := entityFingerprintHex(aliceEnc)
	writePubring(t, pgpDir, aliceEnc)
	// Encrypt a secret to aliceEnc using a provider holding the unencrypted entity first,
	// then replace secring.gpg with the encrypted copy.
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".gpg-id"), []byte(aliceEncFP+"\n"), 0o600))
	gpSeed, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		OpenPGPKeyProvider: &testOpenPGPProvider{entities: goopenpgp.EntityList{aliceEnc}},
	}))
	require.NoError(t, err)
	sec2 := secrets.New()
	sec2.SetPassword("secring-decrypted-pw")
	require.NoError(t, gpSeed.Set(ctx, "local/secring", sec2))
	require.NoError(t, gpSeed.Close(ctx))

	writeEncryptedSecring(t, pgpDir, aliceEnc, passphrase)

	// 5a. PromptPassphrase returning wrong/nil fails closed; WithRequireKeyProviders(true) fails closed.
	gpStrict, err := api.NewWithOptions(ctx,
		api.WithHostCallbacks(api.HostCallbacks{
			PromptPassphrase: func(_ context.Context, _ string, _ bool) ([]byte, error) {
				return append([]byte(nil), passphrase...), nil
			},
		}),
		api.WithRequireKeyProviders(true),
	)
	require.NoError(t, err)
	_, err = gpStrict.Get(ctx, "local/secring", "latest")
	require.Error(t, err, "WithRequireKeyProviders(true) must suppress local secring.gpg")
	require.NoError(t, gpStrict.Close(ctx))

	// 5b. Desktop fallback with PromptPassphrase unlocks secring.gpg cleanly.
	var promptCalls atomic.Int32
	gpDesktop, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		PromptPassphrase: func(_ context.Context, reason string, confirm bool) ([]byte, error) {
			promptCalls.Add(1)
			assert.NotEmpty(t, reason)
			assert.False(t, confirm)

			return append([]byte(nil), passphrase...), nil
		},
	}))
	require.NoError(t, err)
	got2, err := gpDesktop.Get(ctx, "local/secring", "latest")
	require.NoError(t, err)
	assert.Equal(t, "secring-decrypted-pw", got2.Password())
	assert.GreaterOrEqual(t, promptCalls.Load(), int32(1))
	require.NoError(t, gpDesktop.Close(ctx))
}

func TestHostCallbacksReviewRecipientPinsFailClosedAndTOCTOU(t *testing.T) {
	_, _, pinnedDir := setupPlainAPIStore(t)

	ctx := ctxutil.WithHidden(t.Context(), true)

	// Seed initial pin via normal write.
	gpSeed, err := api.New(ctx)
	require.NoError(t, err)
	sec := secrets.New()
	sec.SetPassword("v1")
	require.NoError(t, gpSeed.Set(ctx, "pinned/item", sec))
	require.NoError(t, gpSeed.Close(ctx))

	// Tamper .plain-id to trigger recipients.check mismatch.
	require.NoError(t, os.WriteFile(filepath.Join(pinnedDir, ".plain-id"), []byte("0xDEADBEEF\n0xNEWKEY\n"), 0o600))

	// 1. Nil ReviewRecipientPins fails closed with both ErrCallbackNotConfigured and leaf.ErrInvalidHash.
	gpNil, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{}))
	require.NoError(t, err)
	err = gpNil.Set(ctx, "pinned/item2", sec)
	require.ErrorIs(t, err, leaf.ErrInvalidHash)
	require.ErrorIs(t, err, api.ErrCallbackNotConfigured)
	require.NoError(t, gpNil.Close(ctx))

	// 2. ReviewRecipientPins returning false fails closed and leaves pin unchanged.
	var seenStatuses []api.RecipientPinStatus
	gpReject, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		ReviewRecipientPins: func(_ context.Context, statuses []api.RecipientPinStatus) (bool, error) {
			seenStatuses = statuses

			return false, nil
		},
	}))
	require.NoError(t, err)
	err = gpReject.Set(ctx, "pinned/item2", sec)
	require.ErrorIs(t, err, leaf.ErrInvalidHash)
	require.Len(t, seenStatuses, 1)
	assert.True(t, seenStatuses[0].HasChanges)
	assert.Equal(t, "pinned", seenStatuses[0].Store)
	assert.Contains(t, seenStatuses[0].NewIDs, "0xNEWKEY")
	require.NoError(t, gpReject.Close(ctx))

	// 3. TOCTOU race during review: mutating .plain-id inside ReviewRecipientPins must fail closed!
	gpTOCTOU, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		ReviewRecipientPins: func(_ context.Context, _ []api.RecipientPinStatus) (bool, error) {
			if wErr := os.WriteFile(filepath.Join(pinnedDir, ".plain-id"), []byte("0xDEADBEEF\n0xATTACKER\n"), 0o600); wErr != nil {
				return false, wErr
			}

			return true, nil
		},
	}))
	require.NoError(t, err)
	err = gpTOCTOU.Set(ctx, "pinned/item2", sec)
	require.ErrorIs(t, err, leaf.ErrInvalidHash)
	require.NoError(t, gpTOCTOU.Close(ctx))

	// 4. Explicit approval without concurrent modification succeeds and persists the new pin.
	var reviewCount atomic.Int32
	gpApprove, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{
		ReviewRecipientPins: func(_ context.Context, statuses []api.RecipientPinStatus) (bool, error) {
			reviewCount.Add(1)
			require.NotEmpty(t, statuses)
			assert.True(t, statuses[0].HasChanges)

			return true, nil
		},
	}))
	require.NoError(t, err)
	require.NoError(t, gpApprove.Set(ctx, "pinned/item2", sec))
	assert.Equal(t, int32(1), reviewCount.Load())

	// Subsequent write uses the newly pinned hash without prompting again.
	require.NoError(t, gpApprove.Set(ctx, "pinned/item3", sec))
	assert.Equal(t, int32(1), reviewCount.Load())
	require.NoError(t, gpApprove.Close(ctx))
}

func TestHostCallbacksKeyringReviewAndTransportFailClosedAndDelegation(t *testing.T) {
	// Test both fail-closed nil behavior and delegation for ReviewKeyringRecipients,
	// PromptPassphrase (age), and TransportProvider.
	td := setupIsolatedEnv(t)
	t.Setenv("GOPASS_DISABLE_ENCRYPTION", "true")

	rootDir := filepath.Join(td, "root-store")
	require.NoError(t, os.MkdirAll(rootDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".plain-id"), []byte("0xDEADBEEF\n"), 0o600))

	cfg := config.New()
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "storage.backend", "gogit"))

	ctx := ctxutil.WithHidden(t.Context(), true)

	// 1. Nil TransportProvider fails closed on SSH/HTTPS URLs when cloning.
	gpNil, err := api.NewWithOptions(ctx, api.WithHostCallbacks(api.HostCallbacks{}))
	require.NoError(t, err)

	err = gpNil.CloneMount(ctx, "remote-https", "https://example.invalid/repo.git", filepath.Join(td, "clone-https"))
	require.Error(t, err)
	require.ErrorIs(t, err, api.ErrCallbackNotConfigured)
	require.NoError(t, gpNil.Close(ctx))

	// 2. Provided TransportProvider delegates CredentialsForURL (and zeroes SSH byte buffers)
	// and VerifySSHHostKey.
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := ssh.MarshalPrivateKey(priv, "")
	require.NoError(t, err)
	pemBytes := pem.EncodeToMemory(der)
	returnedCreds := &api.GitCredentials{
		SSHUsername:      "git",
		SSHPrivateKeyPEM: append([]byte(nil), pemBytes...),
		SSHPassphrase:    []byte("ssh-pass"),
	}
	assert.Contains(t, returnedCreds.SafeStr(), "hasSSHKey:true")
	assert.NotContains(t, returnedCreds.SafeStr(), "ssh-pass")

	var credsCalled atomic.Bool
	var verifyCalled atomic.Bool
	tp := &testTransportProvider{
		credsFn: func(_ context.Context, rawURL string) (*api.GitCredentials, error) {
			credsCalled.Store(true)
			assert.Equal(t, "ssh://git@example.invalid/repo.git", rawURL)

			return returnedCreds, nil
		},
		verifyFn: func(_ context.Context, hostname, keyType, fp string, mismatch bool) (api.HostKeyDecision, error) {
			verifyCalled.Store(true)
			assert.Equal(t, "example.invalid", hostname)
			assert.Equal(t, "ssh-ed25519", keyType)
			assert.Equal(t, "SHA256:test", fp)
			assert.False(t, mismatch)

			return api.HostKeyAcceptAndPin, nil
		},
	}

	// Verify adapter via exported Context wiring through gogit & age seams directly.
	var seenCurrent, seenPrev []string
	var keyringApprove atomic.Bool
	cb := api.HostCallbacks{
		TransportProvider: tp,
		ReviewKeyringRecipients: func(_ context.Context, current, previous []string) (bool, error) {
			seenCurrent = current
			seenPrev = previous

			return keyringApprove.Load(), nil
		},
		PromptPassphrase: func(_ context.Context, reason string, confirm bool) ([]byte, error) {
			if reason == "" {
				return nil, errors.New("missing reason")
			}
			if confirm {
				return []byte("confirmed-pw"), nil
			}

			return []byte("unlock-pw"), nil
		},
	}

	// Verify age keyring recipient review fails closed when nil, and delegates when set.
	ageCtxNil := api.ApplyHostCallbacksForTest(ctx, api.HostCallbacks{}, false)
	nilReviewer := agebackend.KeyringRecipientsReviewerFromContext(ageCtxNil)
	require.NotNil(t, nilReviewer)
	ok, err := nilReviewer(ageCtxNil, []string{"age1abc"}, nil)
	assert.False(t, ok)
	require.ErrorIs(t, err, api.ErrCallbackNotConfigured)

	nilPwCB := ctxutil.GetPasswordCallback(ageCtxNil)
	_, err = nilPwCB("identities", false)
	require.ErrorIs(t, err, api.ErrCallbackNotConfigured)

	nilTP := gogit.TransportProviderFromContext(ageCtxNil)
	require.NotNil(t, nilTP)
	_, err = nilTP.CredentialsForURL(ageCtxNil, "https://example.com/repo.git")
	require.ErrorIs(t, err, api.ErrCallbackNotConfigured)
	dec, err := nilTP.VerifySSHHostKey(ageCtxNil, "example.com", "ssh-ed25519", "SHA256:abc", false)
	assert.Equal(t, gogit.HostKeyReject, dec)
	require.ErrorIs(t, err, api.ErrCallbackNotConfigured)

	// Verify provided callbacks delegate accurately.
	wiredCtx := api.ApplyHostCallbacksForTest(ctx, cb, false)

	// Keyring review delegation (deny then approve).
	reviewer := agebackend.KeyringRecipientsReviewerFromContext(wiredCtx)
	require.NotNil(t, reviewer)
	keyringApprove.Store(false)
	ok, err = reviewer(wiredCtx, []string{"age1new"}, []string{"age1old"})
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, []string{"age1new"}, seenCurrent)
	assert.Equal(t, []string{"age1old"}, seenPrev)

	keyringApprove.Store(true)
	ok, err = reviewer(wiredCtx, []string{"age1new"}, []string{"age1old"})
	require.NoError(t, err)
	assert.True(t, ok)

	// PromptPassphrase delegation on age (ctxutil.PasswordCallback) and openpgp.
	pw, err := ctxutil.GetPasswordCallback(wiredCtx)("identities", true)
	require.NoError(t, err)
	assert.Equal(t, []byte("confirmed-pw"), pw)

	pgpPrompter := openpgpbackend.PassphrasePrompterFromContext(wiredCtx)
	require.NotNil(t, pgpPrompter)
	pw2, err := pgpPrompter(wiredCtx, "key-desc")
	require.NoError(t, err)
	assert.Equal(t, []byte("unlock-pw"), pw2)

	// TransportProvider delegation + zeroing of returned api.GitCredentials byte buffers.
	wiredTP := gogit.TransportProviderFromContext(wiredCtx)
	require.NotNil(t, wiredTP)
	gCreds, err := wiredTP.CredentialsForURL(wiredCtx, "ssh://git@example.invalid/repo.git")
	require.NoError(t, err)
	require.NotNil(t, gCreds)
	assert.True(t, credsCalled.Load())
	assert.Equal(t, pemBytes, gCreds.SSHPrivateKeyPEM)
	gCreds.Zero()

	// Original api.GitCredentials buffers must have been zeroed by the adapter.
	for _, b := range returnedCreds.SSHPrivateKeyPEM {
		assert.Equal(t, byte(0), b)
	}
	for _, b := range returnedCreds.SSHPassphrase {
		assert.Equal(t, byte(0), b)
	}

	dec, err = wiredTP.VerifySSHHostKey(wiredCtx, "example.invalid", "ssh-ed25519", "SHA256:test", false)
	require.NoError(t, err)
	assert.True(t, verifyCalled.Load())
	assert.Equal(t, gogit.HostKeyAcceptAndPin, dec)

	// Unused runtime import guard if needed on Windows/Unix.
	_ = runtime.GOOS
}
