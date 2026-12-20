package openpgp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type funcExternalDecrypter struct {
	fn func(ctx context.Context, req SessionKeyRequest) (*SessionKeyResult, error)
}

func (f *funcExternalDecrypter) DecryptSessionKey(ctx context.Context, req SessionKeyRequest) (*SessionKeyResult, error) {
	return f.fn(ctx, req)
}

func TestEncryptDecrypt_Curve25519AndPassphraseZeroing(t *testing.T) {
	t.Parallel()

	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)
	dir := filepath.Join(t.TempDir(), "openpgp")

	o, err := New(Config{Dir: dir})
	require.NoError(t, err)

	passphrase := "correct-horse-battery-staple"
	fp, err := o.GenerateIdentity(ctx, "Alice", "alice@example.com", passphrase)
	require.NoError(t, err)

	plaintext := []byte("super-secret-password\nuser: alice\n\x00binary-tail")

	// Verify Encrypt does not dump ciphertext to debug.LogWriter by default.
	ciphertext, err := o.Encrypt(ctx, plaintext, []string{fp})
	require.NoError(t, err)
	require.NotEmpty(t, ciphertext)

	// Verify compression is disabled (first inner packet is LiteralData, not Compressed)
	// and outer encrypted data packet is integrity-protected (SEIPD).
	pkesks, edpBytes, err := parseOuterMessage(ciphertext)
	require.NoError(t, err)
	require.Len(t, pkesks, 1)
	edpPkt, err := packet.Read(bytes.NewReader(edpBytes))
	require.NoError(t, err)
	sePkt, ok := edpPkt.(*packet.SymmetricallyEncrypted)
	require.True(t, ok, "expected SymmetricallyEncrypted packet")
	assert.True(t, sePkt.IntegrityProtected, "ciphertext must be integrity protected")

	// Decrypt without a PassphrasePrompter must fail closed for encrypted secring.gpg.
	_, err = o.Decrypt(ctx, ciphertext)
	require.ErrorIs(t, err, ErrNoDecryptionKey)

	// Decrypt with PassphrasePrompter must succeed and zero the returned passphrase slice.
	var (
		promptCount int
		lastPwBuf   []byte
	)
	prompter := func(_ context.Context, keyDesc string) ([]byte, error) {
		promptCount++
		assert.Contains(t, keyDesc, fp)
		lastPwBuf = []byte(passphrase)

		return lastPwBuf, nil
	}

	ctxWithPrompt := WithPassphrasePrompter(ctx, prompter)
	got, err := o.Decrypt(ctxWithPrompt, ciphertext)
	require.NoError(t, err)
	assert.Equal(t, plaintext, got)
	assert.Equal(t, 1, promptCount)
	assert.Equal(t, make([]byte, len(passphrase)), lastPwBuf, "passphrase slice must be zeroed immediately after use")

	// Verify the unlocked entity is cached until Lock().
	got2, err := o.Decrypt(ctxWithPrompt, ciphertext)
	require.NoError(t, err)
	assert.Equal(t, plaintext, got2)
	assert.Equal(t, 1, promptCount, "cached unlocked key should avoid repeated prompts before Lock()")

	// Lock() must zero cached keys and force a fresh passphrase prompt.
	o.Lock()
	got3, err := o.Decrypt(ctxWithPrompt, ciphertext)
	require.NoError(t, err)
	assert.Equal(t, plaintext, got3)
	assert.Equal(t, 2, promptCount, "Lock() must clear cached keys and require re-unlocking")

	// Verify compression was disabled by inspecting the decrypted packet directly.
	o.mu.RLock()
	unlocked := o.unlockedSecs[fp]
	o.mu.RUnlock()
	require.NotNil(t, unlocked)
	decStream, err := tryDecryptPKESKWithKey(pkesks[0], unlocked.Subkeys[0].PrivateKey, edpBytes, &packet.Config{Rand: rand.Reader})
	require.NoError(t, err)
	innerPkt, err := packet.Read(decStream)
	require.NoError(t, err)
	_, isLiteral := innerPkt.(*packet.LiteralData)
	assert.True(t, isLiteral, "Encrypt must disable compression (expected LiteralData directly inside SEIPD, got %T)", innerPkt)
	_, _ = io.Copy(io.Discard, decStream)
	require.NoError(t, decStream.Close())
}

func TestEncryptDecrypt_RSA2048_MultiRecipient_Armored_Empty(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	past := now.Add(-time.Hour)
	alice := newTestCurve25519Entity(t, "Alice", "alice@example.com", past, 0)
	bob := newTestRSAEntity(t, "Bob", "bob@example.com", 2048, past)

	aliceProv := &stubKeyProvider{entities: openpgp.EntityList{alice}}
	bobProv := &stubKeyProvider{entities: openpgp.EntityList{bob}}

	oAlice, err := New(Config{Dir: filepath.Join(t.TempDir(), "alice"), KeyProvider: aliceProv, Now: func() time.Time { return now }})
	require.NoError(t, err)
	require.NoError(t, oAlice.ImportPublicKey(t.Context(), mustArmorPublic(t, alice)))
	require.NoError(t, oAlice.ImportPublicKey(t.Context(), mustArmorPublic(t, bob)))

	oBob, err := New(Config{Dir: filepath.Join(t.TempDir(), "bob"), KeyProvider: bobProv, Now: func() time.Time { return now }})
	require.NoError(t, err)

	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)

	for _, tc := range []struct {
		name string
		data []byte
	}{
		{name: "empty plaintext", data: []byte{}},
		{name: "text secret", data: []byte("hunter2\nurl: https://example.com\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ct, err := oAlice.Encrypt(ctx, tc.data, []string{entityFingerprint(alice), entityFingerprint(bob)})
			require.NoError(t, err)

			// Both recipients can decrypt.
			ptAlice, err := oAlice.Decrypt(ctx, ct)
			require.NoError(t, err)
			assert.Equal(t, tc.data, ptAlice)

			ptBob, err := oBob.Decrypt(ctx, ct)
			require.NoError(t, err)
			assert.Equal(t, tc.data, ptBob)

			// RecipientIDs returns both subkey fingerprints for Alice's keyring.
			ids, err := oAlice.RecipientIDs(ctx, ct)
			require.NoError(t, err)
			assert.ElementsMatch(t, []string{
				publicKeyFingerprint(alice.Subkeys[0].PublicKey),
				publicKeyFingerprint(bob.Subkeys[0].PublicKey),
			}, ids)

			// ASCII-armored ciphertext decrypts and reports identical RecipientIDs.
			var armored bytes.Buffer
			aw, err := armor.Encode(&armored, openpgp.MessageType, nil)
			require.NoError(t, err)
			_, err = aw.Write(ct)
			require.NoError(t, err)
			require.NoError(t, aw.Close())

			ptArmored, err := oBob.Decrypt(ctx, armored.Bytes())
			require.NoError(t, err)
			assert.Equal(t, tc.data, ptArmored)

			idsArmored, err := oAlice.RecipientIDs(ctx, armored.Bytes())
			require.NoError(t, err)
			assert.ElementsMatch(t, ids, idsArmored)
		})
	}
}

func TestEncrypt_ADR_A13_And_ForcedSubkeys_And_Flags(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	past := now.Add(-2 * time.Hour)

	valid := newTestCurve25519Entity(t, "Valid", "valid@example.com", past, 0)
	expired := newTestCurve25519Entity(t, "Expired", "expired@example.com", past, 60)

	revoked := newTestCurve25519Entity(t, "Revoked", "revoked@example.com", past, 0)
	require.NoError(t, revoked.RevokeKey(packet.KeyRetired, "retired", &packet.Config{Time: func() time.Time { return past.Add(time.Minute) }}))

	disabledEnt := newTestCurve25519Entity(t, "Disabled", "disabled@example.com", past, 0)
	weakRSA := newTestRSAEntity(t, "Weak", "weak@example.com", 1024, past)

	signOnly := newTestCurve25519Entity(t, "SignOnly", "signonly@example.com", past, 0)
	signOnly.Subkeys = nil

	// Entity with two encryption subkeys: one FlagEncryptCommunications-only, one FlagEncryptStorage-only.
	dualSub := newTestCurve25519Entity(t, "Dual", "dual@example.com", past, 0)
	require.NoError(t, dualSub.AddEncryptionSubkey(&packet.Config{
		Algorithm: packet.PubKeyAlgoEdDSA,
		Curve:     packet.Curve25519,
		Time:      func() time.Time { return past.Add(5 * time.Minute) },
	}))
	require.Len(t, dualSub.Subkeys, 2)
	// Narrow subkey[0] to FlagEncryptCommunications only and subkey[1] to FlagEncryptStorage only.
	dualSub.Subkeys[0].Sig.FlagEncryptCommunications = true
	dualSub.Subkeys[0].Sig.FlagEncryptStorage = false
	dualSub.Subkeys[1].Sig.FlagEncryptCommunications = false
	dualSub.Subkeys[1].Sig.FlagEncryptStorage = true
	subCommFP := publicKeyFingerprint(dualSub.Subkeys[0].PublicKey)
	subStorFP := publicKeyFingerprint(dualSub.Subkeys[1].PublicKey)

	// Two distinct keys sharing the same email for ambiguity testing.
	dup1 := newTestCurve25519Entity(t, "Dup One", "dup@example.com", past, 0)
	dup2 := newTestCurve25519Entity(t, "Dup Two", "dup@example.com", past.Add(time.Second), 0)

	prov := &stubKeyProvider{entities: openpgp.EntityList{valid, dualSub}}
	o, err := New(Config{
		Dir:                  filepath.Join(t.TempDir(), "openpgp"),
		KeyProvider:          prov,
		DisabledFingerprints: map[string]bool{entityFingerprint(disabledEnt): true},
		Now:                  func() time.Time { return now },
	})
	require.NoError(t, err)

	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)
	for _, e := range []*openpgp.Entity{valid, expired, revoked, disabledEnt, weakRSA, signOnly, dup1, dup2} {
		require.NoError(t, o.ImportPublicKey(ctx, mustArmorPublic(t, e)))
	}

	// Empty / invalid recipient lists fail closed.
	_, err = o.Encrypt(ctx, []byte("secret"), nil)
	require.Error(t, err)
	_, err = o.Encrypt(ctx, []byte("secret"), []string{"", "   ", "-r", "--version"})
	require.Error(t, err)

	// Expired, revoked, disabled, weak, non-encrypting, and ambiguous keys all fail even with always-trust=true.
	for _, tc := range []struct {
		name    string
		needle  string
		wantErr error
	}{
		{"expired", entityFingerprint(expired), ErrKeyExpired},
		{"revoked", entityFingerprint(revoked), ErrKeyRevoked},
		{"disabled", entityFingerprint(disabledEnt), ErrKeyDisabled},
		{"weak RSA-1024", entityFingerprint(weakRSA), ErrWeakKey},
		{"sign-only", entityFingerprint(signOnly), ErrNoEncryptionKey},
		{"ambiguous", "dup@example.com", backend.ErrAmbiguousRecipient},
	} {
		t.Run("reject "+tc.name, func(t *testing.T) {
			_, encErr := o.Encrypt(ctx, []byte("secret"), []string{tc.needle})
			require.ErrorIs(t, encErr, tc.wantErr)
		})
	}

	// Untrusted public key rejected when always-trust=false.
	ctxStrict := gpg.WithAlwaysTrust(config.NewContextInMemory(), false)
	_, err = o.Encrypt(ctxStrict, []byte("secret"), []string{entityFingerprint(dup1)})
	require.ErrorIs(t, err, ErrKeyUntrusted)
	// Own key is still trusted when always-trust=false.
	ctOwn, err := o.Encrypt(ctxStrict, []byte("own-secret"), []string{entityFingerprint(valid)})
	require.NoError(t, err)
	ptOwn, err := o.Decrypt(ctxStrict, ctOwn)
	require.NoError(t, err)
	assert.Equal(t, []byte("own-secret"), ptOwn)

	// Forced subkey with FlagEncryptCommunications only.
	ctComm, err := o.Encrypt(ctx, []byte("comm-only"), []string{subCommFP + "!"})
	require.NoError(t, err)
	idsComm, err := o.RecipientIDs(ctx, ctComm)
	require.NoError(t, err)
	assert.Equal(t, []string{subCommFP}, idsComm)
	ptComm, err := o.Decrypt(ctx, ctComm)
	require.NoError(t, err)
	assert.Equal(t, []byte("comm-only"), ptComm)

	// Forced subkey with FlagEncryptStorage only.
	ctStor, err := o.Encrypt(ctx, []byte("stor-only"), []string{subStorFP + "!"})
	require.NoError(t, err)
	idsStor, err := o.RecipientIDs(ctx, ctStor)
	require.NoError(t, err)
	assert.Equal(t, []string{subStorFP}, idsStor)
	ptStor, err := o.Decrypt(ctx, ctStor)
	require.NoError(t, err)
	assert.Equal(t, []byte("stor-only"), ptStor)

	// Two forced subkeys of the same entity both receive PKESKs.
	ctBoth, err := o.Encrypt(ctx, []byte("both-subs"), []string{subCommFP + "!", subStorFP + "!"})
	require.NoError(t, err)
	idsBoth, err := o.RecipientIDs(ctx, ctBoth)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{subCommFP, subStorFP}, idsBoth)

	// Key-listing error fails closed.
	badProv := &failingKeyProvider{err: errors.New("keystore locked")}
	_, err = o.Encrypt(WithKeyProvider(ctx, badProv), []byte("secret"), []string{entityFingerprint(valid)})
	require.Error(t, err)
}

type failingKeyProvider struct {
	err error
}

func (f *failingKeyProvider) Entities(_ context.Context) (openpgp.EntityList, error) {
	return nil, f.err
}

func (f *failingKeyProvider) StoreEntity(_ context.Context, _ *openpgp.Entity) error {
	return f.err
}

func (f *failingKeyProvider) Lock() error {
	return nil
}

func TestDecrypt_RejectsUnauthenticatedTamperedAndOversized(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	past := now.Add(-time.Hour)
	alice := newTestCurve25519Entity(t, "Alice", "alice@example.com", past, 0)

	o, err := New(Config{
		Dir:         filepath.Join(t.TempDir(), "openpgp"),
		KeyProvider: &stubKeyProvider{entities: openpgp.EntityList{alice}},
		Now:         func() time.Time { return now },
	})
	require.NoError(t, err)
	o.maxOutput = 64

	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)

	t.Run("reject tampered SEIPD ciphertext (MDC failure)", func(t *testing.T) {
		ct, err := o.Encrypt(ctx, []byte("authentic-secret"), []string{entityFingerprint(alice)})
		require.NoError(t, err)

		tampered := append([]byte(nil), ct...)
		tampered[len(tampered)-5] ^= 0xff

		pt, err := o.Decrypt(ctx, tampered)
		require.Error(t, err)
		assert.Nil(t, pt)
	})

	t.Run("reject unauthenticated MDC-less packet type 9", func(t *testing.T) {
		// Construct a synthetic v3 PKESK followed by packet tag 9 (legacy unauthenticated SED).
		var buf bytes.Buffer
		symKey := make([]byte, 32)
		_, err := io.ReadFull(rand.Reader, symKey)
		require.NoError(t, err)
		require.NoError(t, packet.SerializeEncryptedKeyAEAD(&buf, alice.Subkeys[0].PublicKey, packet.CipherAES256, false, symKey, nil))
		// New-format packet tag 9 (0xC0 | 9 = 0xC9), length 20, dummy payload.
		buf.WriteByte(0xC9)
		buf.WriteByte(20)
		buf.Write(make([]byte, 20))

		_, err = o.Decrypt(ctx, buf.Bytes())
		require.ErrorIs(t, err, ErrUnauthenticatedMessage)
	})

	t.Run("reject unencrypted literal data", func(t *testing.T) {
		var buf bytes.Buffer
		w, err := packet.SerializeLiteral(nopWriteCloser{&buf}, true, "", 0)
		require.NoError(t, err)
		_, err = w.Write([]byte("plaintext-not-encrypted"))
		require.NoError(t, err)
		require.NoError(t, w.Close())

		_, err = o.Decrypt(ctx, buf.Bytes())
		require.ErrorIs(t, err, ErrUnauthenticatedMessage)
	})

	t.Run("reject plaintext exceeding maxOutput", func(t *testing.T) {
		big := bytes.Repeat([]byte("A"), 128)
		ct, err := o.Encrypt(ctx, big, []string{entityFingerprint(alice)})
		require.NoError(t, err)

		_, err = o.Decrypt(ctx, ct)
		require.ErrorIs(t, err, ErrMessageTooLarge)
	})

	t.Run("reject decompression bomb exceeding maxOutput", func(t *testing.T) {
		// Build a compressed integrity-protected message expanding to 16 KiB (> 64+4096).
		var buf bytes.Buffer
		symKey := make([]byte, 32)
		_, err := io.ReadFull(rand.Reader, symKey)
		require.NoError(t, err)
		cfg := &packet.Config{Rand: rand.Reader, DefaultCipher: packet.CipherAES256}
		require.NoError(t, packet.SerializeEncryptedKeyAEAD(&buf, alice.Subkeys[0].PublicKey, packet.CipherAES256, false, symKey, cfg))
		sew, err := packet.SerializeSymmetricallyEncrypted(&buf, packet.CipherAES256, false, packet.CipherSuite{}, symKey, cfg)
		require.NoError(t, err)
		cw, err := packet.SerializeCompressed(sew, packet.CompressionZIP, nil)
		require.NoError(t, err)
		lw, err := packet.SerializeLiteral(cw, true, "", 0)
		require.NoError(t, err)
		_, err = lw.Write(bytes.Repeat([]byte("Z"), 16384))
		require.NoError(t, err)
		require.NoError(t, lw.Close())

		_, err = o.Decrypt(ctx, buf.Bytes())
		require.ErrorIs(t, err, ErrMessageTooLarge)
	})

	t.Run("decrypt small compressed message within maxOutput", func(t *testing.T) {
		var buf bytes.Buffer
		symKey := make([]byte, 32)
		_, err := io.ReadFull(rand.Reader, symKey)
		require.NoError(t, err)
		cfg := &packet.Config{Rand: rand.Reader, DefaultCipher: packet.CipherAES256}
		require.NoError(t, packet.SerializeEncryptedKeyAEAD(&buf, alice.Subkeys[0].PublicKey, packet.CipherAES256, false, symKey, cfg))
		sew, err := packet.SerializeSymmetricallyEncrypted(&buf, packet.CipherAES256, false, packet.CipherSuite{}, symKey, cfg)
		require.NoError(t, err)
		cw, err := packet.SerializeCompressed(sew, packet.CompressionZIP, nil)
		require.NoError(t, err)
		lw, err := packet.SerializeLiteral(cw, true, "", 0)
		require.NoError(t, err)
		want := []byte("compressed-secret-within-limit")
		_, err = lw.Write(want)
		require.NoError(t, err)
		require.NoError(t, lw.Close())

		got, err := o.Decrypt(ctx, buf.Bytes())
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})
}

func TestDecrypt_ExternalDecrypterFallback_And_SessionKeyZeroing(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	past := now.Add(-time.Hour)
	cardEntity := newTestCurve25519Entity(t, "Smartcard", "card@example.com", past, 0)

	// OpenPGP instance has ONLY the public key (no private key on disk or provider).
	o, err := New(Config{
		Dir: filepath.Join(t.TempDir(), "openpgp"),
		Now: func() time.Time { return now },
	})
	require.NoError(t, err)
	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)
	require.NoError(t, o.ImportPublicKey(ctx, mustArmorPublic(t, cardEntity)))

	want := []byte("hardware-token-protected-secret")
	ct, err := o.Encrypt(ctx, want, []string{entityFingerprint(cardEntity)})
	require.NoError(t, err)

	var (
		called         bool
		returnedKeyBuf []byte
	)
	ext := &funcExternalDecrypter{
		fn: func(_ context.Context, req SessionKeyRequest) (*SessionKeyResult, error) {
			called = true
			assert.Equal(t, 3, req.Version)
			assert.Equal(t, cardEntity.Subkeys[0].PublicKey.KeyId, req.KeyID)
			assert.Equal(t, cardEntity.Subkeys[0].PublicKey.PubKeyAlgo, req.Algorithm)
			require.NotEmpty(t, req.RawPacket)

			pkt, err := packet.Read(bytes.NewReader(req.RawPacket))
			require.NoError(t, err)
			ek, ok := pkt.(*packet.EncryptedKey)
			require.True(t, ok)
			require.NoError(t, ek.Decrypt(cardEntity.Subkeys[0].PrivateKey, &packet.Config{Rand: rand.Reader}))

			returnedKeyBuf = append([]byte(nil), ek.Key...)

			return &SessionKeyResult{
				CipherFunc: ek.CipherFunc,
				Key:        returnedKeyBuf,
			}, nil
		},
	}

	got, err := o.Decrypt(WithExternalDecrypter(ctx, ext), ct)
	require.NoError(t, err)
	assert.True(t, called)
	assert.Equal(t, want, got)
	assert.Equal(t, make([]byte, len(returnedKeyBuf)), returnedKeyBuf, "session key returned by ExternalDecrypter must be zeroed after use")
}

func TestRecipientIDs_UnknownAndAnonymousThrowKeyIDs(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	past := now.Add(-time.Hour)
	known := newTestCurve25519Entity(t, "Known", "known@example.com", past, 0)
	unknown := newTestCurve25519Entity(t, "Unknown", "unknown@example.com", past, 0)

	o, err := New(Config{
		Dir:         filepath.Join(t.TempDir(), "openpgp"),
		KeyProvider: &stubKeyProvider{entities: openpgp.EntityList{known}},
		Now:         func() time.Time { return now },
	})
	require.NoError(t, err)
	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)
	require.NoError(t, o.ImportPublicKey(ctx, mustArmorPublic(t, known)))

	// Empty ciphertext must error.
	_, err = o.RecipientIDs(ctx, nil)
	require.Error(t, err)

	// Build a message encrypted to: known (normal), unknown (normal), and known (anonymous --throw-keyids).
	var buf bytes.Buffer
	symKey := make([]byte, 32)
	_, err = io.ReadFull(rand.Reader, symKey)
	require.NoError(t, err)
	cfg := &packet.Config{Rand: rand.Reader, DefaultCipher: packet.CipherAES256}

	require.NoError(t, packet.SerializeEncryptedKeyAEADwithHiddenOption(&buf, known.Subkeys[0].PublicKey, packet.CipherAES256, false, symKey, false, cfg))
	require.NoError(t, packet.SerializeEncryptedKeyAEADwithHiddenOption(&buf, unknown.Subkeys[0].PublicKey, packet.CipherAES256, false, symKey, false, cfg))
	require.NoError(t, packet.SerializeEncryptedKeyAEADwithHiddenOption(&buf, known.Subkeys[0].PublicKey, packet.CipherAES256, false, symKey, true, cfg))

	sew, err := packet.SerializeSymmetricallyEncrypted(&buf, packet.CipherAES256, false, packet.CipherSuite{}, symKey, cfg)
	require.NoError(t, err)
	lw, err := packet.SerializeLiteral(sew, true, "", 0)
	require.NoError(t, err)
	_, err = lw.Write([]byte("mixed-recipients"))
	require.NoError(t, err)
	require.NoError(t, lw.Close())

	recps, err := o.RecipientIDs(ctx, buf.Bytes())
	require.NoError(t, err)
	assert.Equal(t, []string{
		publicKeyFingerprint(known.Subkeys[0].PublicKey),
		strings.ToUpper(unknown.Subkeys[0].PublicKey.KeyIdString()),
		"0000000000000000",
	}, recps)

	// Anonymous-only message can still be decrypted by known's private key.
	var anonBuf bytes.Buffer
	require.NoError(t, packet.SerializeEncryptedKeyAEADwithHiddenOption(&anonBuf, known.Subkeys[0].PublicKey, packet.CipherAES256, false, symKey, true, cfg))
	sew2, err := packet.SerializeSymmetricallyEncrypted(&anonBuf, packet.CipherAES256, false, packet.CipherSuite{}, symKey, cfg)
	require.NoError(t, err)
	lw2, err := packet.SerializeLiteral(sew2, true, "", 0)
	require.NoError(t, err)
	_, err = lw2.Write([]byte("anonymous-secret"))
	require.NoError(t, err)
	require.NoError(t, lw2.Close())

	anonRecps, err := o.RecipientIDs(ctx, anonBuf.Bytes())
	require.NoError(t, err)
	assert.Equal(t, []string{"0000000000000000"}, anonRecps)

	ptAnon, err := o.Decrypt(ctx, anonBuf.Bytes())
	require.NoError(t, err)
	assert.Equal(t, []byte("anonymous-secret"), ptAnon)
}

func TestEncrypt_NoCiphertextHexDumpByDefault(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	alice := newTestCurve25519Entity(t, "Alice", "alice@example.com", now.Add(-time.Hour), 0)

	o, err := New(Config{
		Dir:         filepath.Join(t.TempDir(), "openpgp"),
		KeyProvider: &stubKeyProvider{entities: openpgp.EntityList{alice}},
		Now:         func() time.Time { return now },
	})
	require.NoError(t, err)

	var logBuf bytes.Buffer
	origWriter := debug.LogWriter
	debug.LogWriter = &logBuf
	t.Cleanup(func() {
		debug.LogWriter = origWriter
	})

	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)
	ct, err := o.Encrypt(ctx, []byte("secret"), []string{entityFingerprint(alice)})
	require.NoError(t, err)
	assert.NotContains(t, logBuf.String(), hex.Dump(ct))
}

func TestEncrypt_FailsClosedOnCorruptPubring(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "openpgp")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, DefaultPubringFile), []byte("not valid openpgp packets"), 0o600))

	o, err := New(Config{Dir: dir})
	require.NoError(t, err)

	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)
	_, err = o.Encrypt(ctx, []byte("secret"), []string{"DEADBEEFDEADBEEF"})
	require.Error(t, err)
}

type nopWriteCloser struct {
	io.Writer
}

func (nopWriteCloser) Close() error {
	return nil
}
