package openpgp

import (
	"bytes"
	"crypto"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestCurve25519Entity(t *testing.T, name, email string, createdAt time.Time, lifetimeSecs uint32) *openpgp.Entity {
	t.Helper()

	cfg := &packet.Config{
		Algorithm:              packet.PubKeyAlgoEdDSA,
		Curve:                  packet.Curve25519,
		DefaultHash:            crypto.SHA256,
		DefaultCipher:          packet.CipherAES256,
		DefaultCompressionAlgo: packet.CompressionNone,
		KeyLifetimeSecs:        lifetimeSecs,
		Time:                   func() time.Time { return createdAt },
	}
	e, err := openpgp.NewEntity(name, "", email, cfg)
	require.NoError(t, err)

	return e
}

func newTestRSAEntity(t *testing.T, name, email string, bits int, createdAt time.Time) *openpgp.Entity {
	t.Helper()

	cfg := &packet.Config{
		Algorithm:              packet.PubKeyAlgoRSA,
		RSABits:                bits,
		DefaultHash:            crypto.SHA256,
		DefaultCipher:          packet.CipherAES256,
		DefaultCompressionAlgo: packet.CompressionNone,
		Time:                   func() time.Time { return createdAt },
	}
	e, err := openpgp.NewEntity(name, "", email, cfg)
	require.NoError(t, err)

	return e
}

func mustArmorPublic(t *testing.T, e *openpgp.Entity) []byte {
	t.Helper()

	out, err := armorPublicEntity(e)
	require.NoError(t, err)

	return out
}

func mustSerializeBinaryPublic(t *testing.T, e *openpgp.Entity) []byte {
	t.Helper()

	var buf bytes.Buffer
	require.NoError(t, e.Serialize(&buf))

	return buf.Bytes()
}

func mustSerializeBinaryPrivate(t *testing.T, e *openpgp.Entity) []byte {
	t.Helper()

	var buf bytes.Buffer
	require.NoError(t, e.SerializePrivateWithoutSigning(&buf, nil))

	return buf.Bytes()
}

func mustArmorPrivate(t *testing.T, e *openpgp.Entity) []byte {
	t.Helper()

	var buf bytes.Buffer
	w, err := armor.Encode(&buf, openpgp.PrivateKeyType, nil)
	require.NoError(t, err)
	require.NoError(t, e.SerializePrivateWithoutSigning(w, nil))
	require.NoError(t, w.Close())

	return buf.Bytes()
}

func TestSelectEncryptionKey_ADR_A13(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	past := now.Add(-2 * time.Hour)

	t.Run("valid curve25519 key", func(t *testing.T) {
		t.Parallel()

		e := newTestCurve25519Entity(t, "Alice", "alice@example.com", past, 0)

		k, err := SelectEncryptionKey(e, "", now, true, false, false)
		require.NoError(t, err)
		assert.Equal(t, e.Subkeys[0].PublicKey.Fingerprint, k.PublicKey.Fingerprint)

		// Untrusted when alwaysTrust=false and not locally trusted.
		_, err = SelectEncryptionKey(e, "", now, false, false, false)
		require.ErrorIs(t, err, ErrKeyUntrusted)

		// Allowed when locally trusted even with alwaysTrust=false.
		k, err = SelectEncryptionKey(e, "", now, false, true, false)
		require.NoError(t, err)
		assert.Equal(t, e.Subkeys[0].PublicKey.Fingerprint, k.PublicKey.Fingerprint)
	})

	t.Run("expired primary key rejected even under alwaysTrust", func(t *testing.T) {
		t.Parallel()

		e := newTestCurve25519Entity(t, "Expired", "expired@example.com", past, 60)
		for _, alwaysTrust := range []bool{false, true} {
			_, err := SelectEncryptionKey(e, "", now, alwaysTrust, true, false)
			require.ErrorIs(t, err, ErrKeyExpired)
		}
	})

	t.Run("future-created primary key rejected even under alwaysTrust", func(t *testing.T) {
		t.Parallel()

		e := newTestCurve25519Entity(t, "Future", "future@example.com", now.Add(time.Hour), 0)
		_, err := SelectEncryptionKey(e, "", now, true, true, false)
		require.ErrorIs(t, err, ErrKeyExpired)
	})

	t.Run("revoked primary key rejected even under alwaysTrust", func(t *testing.T) {
		t.Parallel()

		e := newTestCurve25519Entity(t, "Revoked", "revoked@example.com", past, 0)
		cfg := &packet.Config{Time: func() time.Time { return past.Add(time.Minute) }}
		require.NoError(t, e.RevokeKey(packet.KeyRetired, "retired", cfg))

		for _, alwaysTrust := range []bool{false, true} {
			_, err := SelectEncryptionKey(e, "", now, alwaysTrust, true, false)
			require.ErrorIs(t, err, ErrKeyRevoked)
		}
	})

	t.Run("disabled key rejected even under alwaysTrust", func(t *testing.T) {
		t.Parallel()

		e := newTestCurve25519Entity(t, "Disabled", "disabled@example.com", past, 0)
		for _, alwaysTrust := range []bool{false, true} {
			_, err := SelectEncryptionKey(e, "", now, alwaysTrust, true, true)
			require.ErrorIs(t, err, ErrKeyDisabled)
		}
	})

	t.Run("missing primary self-signature rejected", func(t *testing.T) {
		t.Parallel()

		e := newTestCurve25519Entity(t, "NoSig", "nosig@example.com", past, 0)
		e.Identities = map[string]*openpgp.Identity{}
		e.SelfSignature = nil

		_, err := SelectEncryptionKey(e, "", now, true, true, false)
		require.ErrorIs(t, err, ErrInvalidKey)
	})

	t.Run("sign-only key without encryption subkey rejected", func(t *testing.T) {
		t.Parallel()

		e := newTestCurve25519Entity(t, "SignOnly", "signonly@example.com", past, 0)
		e.Subkeys = nil

		for _, alwaysTrust := range []bool{false, true} {
			_, err := SelectEncryptionKey(e, "", now, alwaysTrust, true, false)
			require.ErrorIs(t, err, ErrNoEncryptionKey)
		}
	})

	t.Run("sign-only subkey rejected", func(t *testing.T) {
		t.Parallel()

		e := newTestCurve25519Entity(t, "SignSubOnly", "signsub@example.com", past, 0)
		e.Subkeys = nil
		cfg := &packet.Config{
			Algorithm: packet.PubKeyAlgoEdDSA,
			Curve:     packet.Curve25519,
			Time:      func() time.Time { return past },
		}
		require.NoError(t, e.AddSigningSubkey(cfg))

		_, err := SelectEncryptionKey(e, "", now, true, true, false)
		require.ErrorIs(t, err, ErrNoEncryptionKey)
	})

	t.Run("revoked encryption subkey rejected", func(t *testing.T) {
		t.Parallel()

		e := newTestCurve25519Entity(t, "RevSub", "revsub@example.com", past, 0)
		cfg := &packet.Config{Time: func() time.Time { return past.Add(time.Minute) }}
		require.NoError(t, e.RevokeSubkey(&e.Subkeys[0], packet.KeyRetired, "subkey retired", cfg))

		_, err := SelectEncryptionKey(e, "", now, true, true, false)
		require.ErrorIs(t, err, ErrKeyRevoked)
	})

	t.Run("expired encryption subkey rejected", func(t *testing.T) {
		t.Parallel()

		e := newTestCurve25519Entity(t, "ExpSub", "expsub@example.com", past, 0)
		e.Subkeys = nil
		cfg := &packet.Config{
			Algorithm:       packet.PubKeyAlgoEdDSA,
			Curve:           packet.Curve25519,
			KeyLifetimeSecs: 60,
			Time:            func() time.Time { return past },
		}
		require.NoError(t, e.AddEncryptionSubkey(cfg))

		_, err := SelectEncryptionKey(e, "", now, true, true, false)
		require.ErrorIs(t, err, ErrKeyExpired)
	})

	t.Run("weak RSA-1024 encryption key rejected even under alwaysTrust", func(t *testing.T) {
		t.Parallel()

		e := newTestRSAEntity(t, "WeakRSA", "weak@example.com", 1024, past)
		_, err := SelectEncryptionKey(e, "", now, true, true, false)
		require.ErrorIs(t, err, ErrWeakKey)
	})

	t.Run("storage-only encryption flag accepted", func(t *testing.T) {
		t.Parallel()

		e := newTestCurve25519Entity(t, "StorageEnc", "storage@example.com", past, 0)
		e.Subkeys[0].Sig.FlagEncryptCommunications = false
		e.Subkeys[0].Sig.FlagEncryptStorage = true

		k, err := SelectEncryptionKey(e, "", now, true, true, false)
		require.NoError(t, err)
		assert.Equal(t, e.Subkeys[0].PublicKey.Fingerprint, k.PublicKey.Fingerprint)
	})

	t.Run("forced subkey selection validates target subkey and parent", func(t *testing.T) {
		t.Parallel()

		e := newTestCurve25519Entity(t, "Forced", "forced@example.com", past, 0)
		cfg := &packet.Config{
			Algorithm: packet.PubKeyAlgoEdDSA,
			Curve:     packet.Curve25519,
			Time:      func() time.Time { return past.Add(time.Minute) },
		}
		require.NoError(t, e.AddSigningSubkey(cfg))

		encSubFP := strings.ToUpper(hex.EncodeToString(e.Subkeys[0].PublicKey.Fingerprint))
		signSubFP := strings.ToUpper(hex.EncodeToString(e.Subkeys[1].PublicKey.Fingerprint))

		k, err := SelectEncryptionKey(e, encSubFP+"!", now, true, true, false)
		require.NoError(t, err)
		assert.Equal(t, e.Subkeys[0].PublicKey.Fingerprint, k.PublicKey.Fingerprint)

		// Forced signing-only subkey must fail.
		_, err = SelectEncryptionKey(e, signSubFP+"!", now, true, true, false)
		require.ErrorIs(t, err, ErrNoEncryptionKey)

		// Forced unknown subkey must fail.
		_, err = SelectEncryptionKey(e, "DEADBEEFDEADBEEF!", now, true, true, false)
		require.ErrorIs(t, err, ErrKeyNotFound)
	})
}

func TestParseSinglePublicKey_Adversarial(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	alice := newTestCurve25519Entity(t, "Alice", "alice@example.com", now, 0)
	bob := newTestCurve25519Entity(t, "Bob", "bob@example.com", now, 0)

	aliceArmor := mustArmorPublic(t, alice)
	bobArmor := mustArmorPublic(t, bob)
	aliceBin := mustSerializeBinaryPublic(t, alice)
	bobBin := mustSerializeBinaryPublic(t, bob)

	t.Run("valid single armored public key", func(t *testing.T) {
		t.Parallel()

		e, err := parseSinglePublicKey(aliceArmor)
		require.NoError(t, err)
		assert.Equal(t, entityFingerprint(alice), entityFingerprint(e))
	})

	t.Run("valid single binary public key", func(t *testing.T) {
		t.Parallel()

		e, err := parseSinglePublicKey(aliceBin)
		require.NoError(t, err)
		assert.Equal(t, entityFingerprint(alice), entityFingerprint(e))
	})

	t.Run("empty input rejected", func(t *testing.T) {
		t.Parallel()

		_, err := parseSinglePublicKey(nil)
		require.ErrorIs(t, err, ErrInvalidKey)
	})

	t.Run("oversized input rejected", func(t *testing.T) {
		t.Parallel()

		huge := make([]byte, MaxKeySize+1)
		copy(huge, aliceArmor)
		_, err := parseSinglePublicKey(huge)
		require.ErrorIs(t, err, ErrInvalidKey)
	})

	t.Run("multi-key armored blocks rejected", func(t *testing.T) {
		t.Parallel()

		combined := append(append([]byte{}, aliceArmor...), bobArmor...)
		_, err := parseSinglePublicKey(combined)
		require.ErrorIs(t, err, ErrInvalidKey)
	})

	t.Run("multi-key binary blob rejected", func(t *testing.T) {
		t.Parallel()

		combined := append(append([]byte{}, aliceBin...), bobBin...)
		_, err := parseSinglePublicKey(combined)
		require.ErrorIs(t, err, ErrInvalidKey)
	})

	t.Run("multi-key single armor block rejected", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
		require.NoError(t, err)
		require.NoError(t, alice.Serialize(w))
		require.NoError(t, bob.Serialize(w))
		require.NoError(t, w.Close())

		_, err = parseSinglePublicKey(buf.Bytes())
		require.ErrorIs(t, err, ErrInvalidKey)
	})

	t.Run("armored private key rejected", func(t *testing.T) {
		t.Parallel()

		_, err := parseSinglePublicKey(mustArmorPrivate(t, alice))
		require.ErrorIs(t, err, ErrInvalidKey)
	})

	t.Run("binary private key rejected", func(t *testing.T) {
		t.Parallel()

		_, err := parseSinglePublicKey(mustSerializeBinaryPrivate(t, alice))
		require.ErrorIs(t, err, ErrInvalidKey)
	})

	t.Run("private key disguised in PUBLIC KEY armor rejected", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
		require.NoError(t, err)
		require.NoError(t, alice.SerializePrivateWithoutSigning(w, nil))
		require.NoError(t, w.Close())

		_, err = parseSinglePublicKey(buf.Bytes())
		require.ErrorIs(t, err, ErrInvalidKey)
	})

	t.Run("packet flood rejected", func(t *testing.T) {
		t.Parallel()

		// Append > MaxKeyPackets Marker packets (tag 10, 3-byte body "PGP") after a valid public key.
		// New-format packet header: 0xC0 | 10 = 0xCA, length 3, body "PGP".
		markerPkt := []byte{0xCA, 0x03, 'P', 'G', 'P'}
		flood := append([]byte{}, aliceBin...)
		for range MaxKeyPackets + 5 {
			flood = append(flood, markerPkt...)
		}

		_, err := parseSinglePublicKey(flood)
		require.ErrorIs(t, err, ErrInvalidKey)
	})

	t.Run("trailing non-whitespace after armor END rejected", func(t *testing.T) {
		t.Parallel()

		withTrailing := append(append([]byte{}, aliceArmor...), []byte("extra-data\n")...)
		_, err := parseSinglePublicKey(withTrailing)
		require.ErrorIs(t, err, ErrInvalidKey)
	})
}

func TestVerifyPublicKey_Adversarial(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	alice := newTestCurve25519Entity(t, "Alice", "alice@example.com", now, 0)
	bob := newTestCurve25519Entity(t, "Bob", "bob@example.com", now, 0)

	o, err := New(Config{Dir: t.TempDir(), Now: func() time.Time { return now }})
	require.NoError(t, err)

	aliceArmor := mustArmorPublic(t, alice)
	aliceFP := entityFingerprint(alice)
	aliceSubFP := publicKeyFingerprint(alice.Subkeys[0].PublicKey)
	bobFP := entityFingerprint(bob)

	fp, names, err := o.VerifyPublicKey(t.Context(), aliceFP, aliceArmor)
	require.NoError(t, err)
	assert.Equal(t, aliceFP, fp)
	assert.Equal(t, []string{"Alice <alice@example.com>"}, names)

	// Subkey fingerprint match.
	fp, _, err = o.VerifyPublicKey(t.Context(), aliceSubFP+"!", aliceArmor)
	require.NoError(t, err)
	assert.Equal(t, aliceFP, fp)

	// Exact email match.
	fp, _, err = o.VerifyPublicKey(t.Context(), "<alice@example.com>", aliceArmor)
	require.NoError(t, err)
	assert.Equal(t, aliceFP, fp)

	// Fingerprint mismatch must fail.
	_, _, err = o.VerifyPublicKey(t.Context(), bobFP, aliceArmor)
	require.Error(t, err)

	// Email mismatch must fail.
	_, _, err = o.VerifyPublicKey(t.Context(), "<bob@example.com>", aliceArmor)
	require.Error(t, err)

	// Empty recipient must fail.
	_, _, err = o.VerifyPublicKey(t.Context(), "   ", aliceArmor)
	require.Error(t, err)

	// Private key blob must fail.
	_, _, err = o.VerifyPublicKey(t.Context(), aliceFP, mustArmorPrivate(t, alice))
	require.Error(t, err)
}
