package openpgp

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubKeyProvider struct {
	mu       sync.Mutex
	entities openpgp.EntityList
	locked   atomic.Int32
}

func (s *stubKeyProvider) Entities(_ context.Context) (openpgp.EntityList, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make(openpgp.EntityList, len(s.entities))
	copy(out, s.entities)

	return out, nil
}

func (s *stubKeyProvider) StoreEntity(_ context.Context, entity *openpgp.Entity) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.entities = append(s.entities, entity)

	return nil
}

func (s *stubKeyProvider) Lock() error {
	s.locked.Add(1)

	return nil
}

type stubExternalDecrypter struct {
	called atomic.Int32
}

func (s *stubExternalDecrypter) DecryptSessionKey(_ context.Context, _ SessionKeyRequest) (*SessionKeyResult, error) {
	s.called.Add(1)

	return &SessionKeyResult{
		CipherFunc: packet.CipherAES256,
		Key:        make([]byte, 32),
	}, nil
}

func TestMetadataParity(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "openpgp")
	o, err := New(Config{Dir: dir})
	require.NoError(t, err)

	assert.Equal(t, "gpg", o.Name())
	assert.Equal(t, "gpg", o.Ext())
	assert.Equal(t, ".gpg-id", o.IDFile())
	assert.True(t, o.NeedsPublicKeyImport())
	assert.Equal(t, 1, o.Concurrency())
	require.NoError(t, o.Initialized(t.Context()))
	assert.Contains(t, o.String(), "openpgp(")
	assert.Equal(t, dir, o.Dir())
	assert.Equal(t, filepath.Join(dir, DefaultPubringFile), o.PubringPath())
	assert.Equal(t, filepath.Join(dir, DefaultSecringFile), o.SecringPath())
}

func TestPubringAtomicPersistenceAndSymlinkSafety(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	dir := filepath.Join(t.TempDir(), "openpgp")

	o, err := New(Config{Dir: dir, Now: func() time.Time { return now }})
	require.NoError(t, err)

	alice := newTestCurve25519Entity(t, "Alice", "alice@example.com", now.Add(-time.Minute), 0)
	aliceFP := entityFingerprint(alice)

	require.NoError(t, o.ImportPublicKey(t.Context(), mustArmorPublic(t, alice)))

	if runtime.GOOS != "windows" {
		dirInfo, statErr := os.Stat(dir)
		require.NoError(t, statErr)
		assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

		fileInfo, statErr := os.Stat(o.PubringPath())
		require.NoError(t, statErr)
		assert.Equal(t, os.FileMode(0o600), fileInfo.Mode().Perm())
	}

	// Reload from a fresh instance on the same directory.
	o2, err := New(Config{Dir: dir, Now: func() time.Time { return now }})
	require.NoError(t, err)

	ctx := gpg.WithAlwaysTrust(t.Context(), true)
	recps, err := o2.ListRecipients(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{aliceFP}, recps)

	// Export and verify round-trip.
	exported, err := o2.ExportPublicKey(ctx, aliceFP)
	require.NoError(t, err)
	gotFP, err := o2.GetFingerprint(ctx, exported)
	require.NoError(t, err)
	assert.Equal(t, aliceFP, gotFP)

	names, err := o2.ReadNamesFromKey(ctx, exported)
	require.NoError(t, err)
	assert.Equal(t, []string{"Alice <alice@example.com>"}, names)

	matched, err := o2.KeyMatches(ctx, exported, "<alice@example.com>")
	require.NoError(t, err)
	assert.True(t, matched)

	revoked, err := o2.KeyRevoked(ctx, exported)
	require.NoError(t, err)
	assert.False(t, revoked)

	// Symlinked keyring directory must be rejected.
	if runtime.GOOS != "windows" {
		symDir := filepath.Join(t.TempDir(), "sym-openpgp")
		require.NoError(t, os.Symlink(dir, symDir))
		_, err = New(Config{Dir: symDir})
		require.Error(t, err)

		// Symlinked pubring.gpg must be rejected.
		symRoot := filepath.Join(t.TempDir(), "symfile")
		require.NoError(t, os.MkdirAll(symRoot, 0o700))
		target := filepath.Join(t.TempDir(), "target.gpg")
		require.NoError(t, os.WriteFile(target, nil, 0o600))
		require.NoError(t, os.Symlink(target, filepath.Join(symRoot, DefaultPubringFile)))

		oSym, err := New(Config{Dir: symRoot})
		require.NoError(t, err)
		_, err = oSym.ListRecipients(ctx)
		require.Error(t, err)
		require.Error(t, oSym.ImportPublicKey(ctx, exported))
	}
}

func TestImportPublicKey_PreservesKnownRevocation(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	past := now.Add(-time.Hour)
	o, err := New(Config{Dir: filepath.Join(t.TempDir(), "openpgp"), Now: func() time.Time { return now }})
	require.NoError(t, err)

	alice := newTestCurve25519Entity(t, "Alice", "alice@example.com", past, 0)
	unrevokedArmor := mustArmorPublic(t, alice)

	cfg := &packet.Config{Time: func() time.Time { return past.Add(time.Minute) }}
	require.NoError(t, alice.RevokeKey(packet.KeyCompromised, "compromised", cfg))
	revokedArmor := mustArmorPublic(t, alice)

	ctx := gpg.WithAlwaysTrust(t.Context(), true)

	rev, err := o.KeyRevoked(ctx, revokedArmor)
	require.NoError(t, err)
	assert.True(t, rev)

	// Import revoked version first.
	require.NoError(t, o.ImportPublicKey(ctx, revokedArmor))
	recps, err := o.ListRecipients(ctx)
	require.NoError(t, err)
	assert.Empty(t, recps)

	// Attempting to re-import the older unrevoked copy MUST NOT un-revoke the key.
	require.NoError(t, o.ImportPublicKey(ctx, unrevokedArmor))
	recps, err = o.ListRecipients(ctx)
	require.NoError(t, err)
	assert.Empty(t, recps, "re-importing older unrevoked blob must preserve revocation")
}

func TestGenerateIdentity_Curve25519(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	dir := filepath.Join(t.TempDir(), "openpgp")
	o, err := New(Config{Dir: dir, Now: func() time.Time { return now }})
	require.NoError(t, err)

	ctx := gpg.WithAlwaysTrust(t.Context(), false) // Own key must work even with alwaysTrust=false.

	// Reject forbidden control / UID delimiter chars.
	_, err = o.GenerateIdentity(ctx, "Bad\nName", "bad@example.com", "pw")
	require.Error(t, err)
	_, err = o.GenerateIdentity(ctx, "Bad <Name>", "bad@example.com", "pw")
	require.Error(t, err)
	_, err = o.GenerateIdentity(ctx, "Good", "bad\x00@example.com", "pw")
	require.Error(t, err)
	_, err = o.GenerateIdentity(ctx, "   ", "", "pw")
	require.Error(t, err)

	fp, err := o.GenerateIdentity(ctx, "Mobile User", "mobile@example.com", "s3cr3t-pass")
	require.NoError(t, err)
	require.Len(t, fp, 40)

	// Verify secring.gpg permissions and encryption on disk.
	if runtime.GOOS != "windows" {
		fi, statErr := os.Stat(o.SecringPath())
		require.NoError(t, statErr)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	}

	secData, err := os.ReadFile(o.SecringPath())
	require.NoError(t, err)
	secList, err := openpgp.ReadKeyRing(bytes.NewReader(secData))
	require.NoError(t, err)
	require.Len(t, secList, 1)

	ent := secList[0]
	assert.Equal(t, packet.PubKeyAlgoEdDSA, ent.PrimaryKey.PubKeyAlgo)
	require.Len(t, ent.Subkeys, 1)
	assert.Equal(t, packet.PubKeyAlgoECDH, ent.Subkeys[0].PublicKey.PubKeyAlgo)
	curve, err := ent.Subkeys[0].PublicKey.Curve()
	require.NoError(t, err)
	assert.Equal(t, packet.Curve25519, curve)

	assert.True(t, ent.PrivateKey.Encrypted, "generated private key must be passphrase-encrypted on disk")
	assert.True(t, ent.Subkeys[0].PrivateKey.Encrypted, "generated encryption subkey must be passphrase-encrypted on disk")
	require.Error(t, ent.DecryptPrivateKeys([]byte("wrong-pass")))
	require.NoError(t, ent.DecryptPrivateKeys([]byte("s3cr3t-pass")))

	// Verify pubring.gpg contains ONLY public packets.
	pubData, err := os.ReadFile(o.PubringPath())
	require.NoError(t, err)
	pubEnt, err := parseSinglePublicKey(pubData)
	require.NoError(t, err)
	assert.Equal(t, fp, entityFingerprint(pubEnt))

	// Own key is usable as both identity and recipient even with alwaysTrust=false.
	wantID := "0x" + fp[len(fp)-16:]
	idents, err := o.ListIdentities(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{wantID}, idents)

	foundIdents, err := o.FindIdentities(ctx, "mobile@example.com")
	require.NoError(t, err)
	assert.Equal(t, []string{wantID}, foundIdents)

	recps, err := o.ListRecipients(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{fp}, recps)

	assert.Equal(t, fp, o.Fingerprint(ctx, "mobile@example.com"))
	assert.Contains(t, o.FormatKey(ctx, fp, ""), "Mobile User <mobile@example.com>")
	assert.Equal(t, "Mobile User", o.FormatKey(ctx, fp, "{{ .Name }}"))
	assert.Equal(t, "mobile@example.com", o.FormatKey(ctx, fp, "{{ .Email }}"))
	formatted := o.FormatKeys(ctx, []string{fp})
	assert.Contains(t, formatted[fp], "Mobile User <mobile@example.com>")
}

func TestFindRecipients_ADRA13_TrustAndAmbiguity(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	past := now.Add(-2 * time.Hour)

	own := newTestCurve25519Entity(t, "Owner", "owner@example.com", past, 0)
	valid1 := newTestCurve25519Entity(t, "Shared A", "shared@example.com", past, 0)
	valid2 := newTestCurve25519Entity(t, "Shared B", "shared@example.com", past, 0)
	certified := newTestCurve25519Entity(t, "Certified", "cert@example.com", past, 0)
	require.NoError(t, certified.SignIdentity("Certified <cert@example.com>", own, &packet.Config{Time: func() time.Time { return past.Add(time.Minute) }}))

	expired := newTestCurve25519Entity(t, "Expired", "expired@example.com", past, 60)
	revoked := newTestCurve25519Entity(t, "Revoked", "revoked@example.com", past, 0)
	require.NoError(t, revoked.RevokeKey(packet.KeyRetired, "retired", &packet.Config{Time: func() time.Time { return past.Add(time.Minute) }}))

	signOnly := newTestCurve25519Entity(t, "SignOnly", "signonly@example.com", past, 0)
	signOnly.Subkeys = nil

	disabledEnt := newTestCurve25519Entity(t, "Disabled", "disabled@example.com", past, 0)
	disabledFP := entityFingerprint(disabledEnt)

	weakRSA := newTestRSAEntity(t, "Weak", "weak@example.com", 1024, past)

	provider := &stubKeyProvider{entities: openpgp.EntityList{own}}
	o, err := New(Config{
		Dir:                  filepath.Join(t.TempDir(), "openpgp"),
		KeyProvider:          provider,
		DisabledFingerprints: map[string]bool{disabledFP: true},
		Now:                  func() time.Time { return now },
	})
	require.NoError(t, err)

	for _, e := range []*openpgp.Entity{valid1, valid2, certified, expired, revoked, signOnly, disabledEnt, weakRSA} {
		require.NoError(t, o.ImportPublicKey(t.Context(), mustArmorPublic(t, e)))
	}

	// Under alwaysTrust=true: valid keys usable; expired/revoked/sign-only/disabled/weak ALL rejected.
	ctxTrust := gpg.WithAlwaysTrust(t.Context(), true)
	recps, err := o.ListRecipients(ctxTrust)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		entityFingerprint(own),
		entityFingerprint(valid1),
		entityFingerprint(valid2),
		entityFingerprint(certified),
	}, recps)

	for _, bad := range []string{
		entityFingerprint(expired),
		entityFingerprint(revoked),
		entityFingerprint(signOnly),
		disabledFP,
		entityFingerprint(weakRSA),
	} {
		found, findErr := o.FindRecipients(ctxTrust, bad)
		require.NoError(t, findErr)
		assert.Empty(t, found, "unusable key %s must not be returned", bad)
	}

	// Ambiguous needle matching 2 usable keys must return backend.ErrAmbiguousRecipient.
	_, err = o.FindRecipients(ctxTrust, "shared@example.com")
	require.ErrorIs(t, err, backend.ErrAmbiguousRecipient)

	// Forced valid subkey succeeds.
	validSubFP := publicKeyFingerprint(valid1.Subkeys[0].PublicKey)
	forced, err := o.FindRecipients(ctxTrust, validSubFP+"!")
	require.NoError(t, err)
	assert.Equal(t, []string{validSubFP + "!"}, forced)
	assert.Equal(t, validSubFP+"!", o.Fingerprint(ctxTrust, validSubFP+"!"))

	// Forced subkey on revoked primary fails.
	revSubFP := publicKeyFingerprint(revoked.Subkeys[0].PublicKey)
	forcedRev, err := o.FindRecipients(ctxTrust, revSubFP+"!")
	require.NoError(t, err)
	assert.Empty(t, forcedRev)

	// Leading-dash needle ignored.
	dashRes, err := o.FindRecipients(ctxTrust, "--armor")
	require.NoError(t, err)
	assert.Empty(t, dashRes)

	// Under alwaysTrust=false: only own key ("u") and locally certified key ("f") are usable.
	ctxStrict := gpg.WithAlwaysTrust(t.Context(), false)
	strictRecps, err := o.ListRecipients(ctxStrict)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		entityFingerprint(own),
		entityFingerprint(certified),
	}, strictRecps)
}

func TestContextSeamsAndLock(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	dir := filepath.Join(t.TempDir(), "openpgp")
	cfgProvider := &stubKeyProvider{}

	o, err := New(Config{
		Dir:         dir,
		KeyProvider: cfgProvider,
		Now:         func() time.Time { return now },
	})
	require.NoError(t, err)

	ctxProvider := &stubKeyProvider{}
	extDec := &stubExternalDecrypter{}
	prompterCalled := false
	prompter := func(_ context.Context, _ string) ([]byte, error) {
		prompterCalled = true

		return []byte("pw"), nil
	}

	ctx := WithKeyProvider(t.Context(), ctxProvider)
	ctx = WithExternalDecrypter(ctx, extDec)
	ctx = WithPassphrasePrompter(ctx, prompter)

	assert.Equal(t, ctxProvider, KeyProviderFromContext(ctx))
	assert.Equal(t, extDec, ExternalDecrypterFromContext(ctx))
	require.NotNil(t, o.effectivePassphrasePrompter(ctx))
	pw, err := o.effectivePassphrasePrompter(ctx)(ctx, "test")
	require.NoError(t, err)
	assert.True(t, prompterCalled)
	assert.Equal(t, []byte("pw"), pw)

	// GenerateIdentity routes private key to context provider without writing secring.gpg.
	fp, err := o.GenerateIdentity(ctx, "Device", "device@example.com", "")
	require.NoError(t, err)
	require.Len(t, fp, 40)

	_, statErr := os.Stat(o.SecringPath())
	assert.True(t, os.IsNotExist(statErr), "secring.gpg must not be created when OpenPGPKeyProvider is active")

	idents, err := o.ListIdentities(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"0x" + fp[len(fp)-16:]}, idents)

	// ExternalDecrypter seam invocation check.
	res, err := o.effectiveExternalDecrypter(ctx).DecryptSessionKey(ctx, SessionKeyRequest{Version: 3})
	require.NoError(t, err)
	assert.Equal(t, int32(1), extDec.called.Load())
	assert.Equal(t, packet.CipherAES256, res.CipherFunc)

	// Lock clears caches and calls cfgProvider.Lock().
	o.Lock()
	assert.Equal(t, int32(1), cfgProvider.locked.Load())
}

func TestKeyringConcurrentRace(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	o, err := New(Config{
		Dir: filepath.Join(t.TempDir(), "openpgp"),
		Now: func() time.Time { return now },
	})
	require.NoError(t, err)

	ctx := gpg.WithAlwaysTrust(t.Context(), true)

	entities := make([]*openpgp.Entity, 6)
	armored := make([][]byte, len(entities))
	fps := make([]string, len(entities))
	for i := range entities {
		entities[i] = newTestCurve25519Entity(t, "User", "user@example.com", now.Add(-time.Minute), 0)
		armored[i] = mustArmorPublic(t, entities[i])
		fps[i] = entityFingerprint(entities[i])
	}

	var wg sync.WaitGroup
	for i := range entities {
		wg.Add(3)
		go func(idx int) {
			defer wg.Done()
			assert.NoError(t, o.ImportPublicKey(ctx, armored[idx]))
		}(i)
		go func(idx int) {
			defer wg.Done()
			_, _ = o.ListRecipients(ctx)
			_, _ = o.FindRecipients(ctx, fps[idx])
			_ = o.FormatKeys(ctx, fps)
		}(i)
		go func() {
			defer wg.Done()
			o.Lock()
		}()
	}
	wg.Wait()

	recps, err := o.ListRecipients(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, fps, recps)
}
