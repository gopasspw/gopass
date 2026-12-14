package passkey

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/asn1"
	"encoding/hex"
	"math/big"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCBORHead(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in   int64
		want string
	}{
		{0, "00"},
		{23, "17"},
		{24, "1818"},
		{255, "18ff"},
		{256, "190100"},
		{65535, "19ffff"},
		{65536, "1a00010000"},
		{4294967296, "1b0000000100000000"},
		{-1, "20"},
		{-7, "26"},
		{-24, "37"},
		{-25, "3818"},
		{-257, "390100"},
	} {
		assert.Equal(t, tc.want, hex.EncodeToString(cborInt(tc.in)), "%d", tc.in)
	}

	assert.Equal(t, "40", hex.EncodeToString(cborBytes(nil)))
	assert.Equal(t, "4401020304", hex.EncodeToString(cborBytes([]byte{1, 2, 3, 4})))
	assert.Equal(t, "60", hex.EncodeToString(cborText("")))
	assert.Equal(t, "63666d74", hex.EncodeToString(cborText("fmt")))
	assert.Equal(t, "a0", hex.EncodeToString(cborMap()))
}

func TestCBORMapIsCanonical(t *testing.T) {
	t.Parallel()

	// Keys are sorted by major type, then by length, then bytewise, no
	// matter in which order they are passed in.
	got := cborMap(
		cborPair{cborText("authData"), cborInt(4)},
		cborPair{cborInt(-2), cborInt(3)},
		cborPair{cborText("fmt"), cborInt(5)},
		cborPair{cborInt(3), cborInt(1)},
		cborPair{cborInt(-1), cborInt(2)},
		cborPair{cborText("b"), cborInt(7)},
		cborPair{cborInt(1), cborInt(0)},
		cborPair{cborText("attStmt"), cborInt(6)},
		cborPair{cborText("a"), cborInt(8)},
		cborPair{cborInt(256), cborInt(9)},
	)

	want := "aa" +
		"0100" + "0301" + "19010009" + // unsigned integers, shortest first
		"2002" + "2103" + // negative integers
		"616108" + "616207" + "63666d7405" + "6761747453746d7406" + "68617574684461746104" // text

	assert.Equal(t, want, hex.EncodeToString(got))
}

func TestCOSEKeyVectors(t *testing.T) {
	t.Parallel()

	for name, v := range map[string]specVector{
		"ES256": specES256,
		"RS256": specRS256,
		"EdDSA": specEdDSA,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := coseKey(vectorKey(t, v))
			require.NoError(t, err)
			assert.Equal(t, v.coseKey, hex.EncodeToString(got))
		})
	}
}

func TestCOSEKeyHasNoOptionalParameters(t *testing.T) {
	t.Parallel()

	for _, alg := range SupportedAlgorithms() {
		key, err := generateKey(alg)
		require.NoError(t, err)

		buf, err := coseKey(key)
		require.NoError(t, err)

		decoded, rest := cborDecode(t, buf)
		require.Empty(t, rest)

		m, ok := decoded.(map[any]any)
		require.True(t, ok)

		// "kty" and "alg" plus the parameters required by the key type
		assert.Equal(t, int64(alg), m[int64(coseKeyAlg)], alg)

		switch alg {
		case ES256:
			assert.Len(t, m, 5)
			assert.Equal(t, int64(coseKtyEC2), m[int64(coseKeyKty)])
			assert.Len(t, m[int64(coseKeyP2)], 32)
			assert.Len(t, m[int64(coseKeyP3)], 32)
		case EdDSA:
			assert.Len(t, m, 4)
			assert.Equal(t, int64(coseKtyOKP), m[int64(coseKeyKty)])
			assert.Len(t, m[int64(coseKeyP2)], 32)
		case RS256:
			assert.Len(t, m, 4)
			assert.Equal(t, int64(coseKtyRSA), m[int64(coseKeyKty)])
			assert.Len(t, m[int64(coseKeyP1)], rsaKeyBits/8)
			assert.Equal(t, []byte{1, 0, 1}, m[int64(coseKeyP2)])
		}
	}
}

func TestSign(t *testing.T) {
	t.Parallel()

	data := []byte("authenticator data and client data hash")

	for _, alg := range SupportedAlgorithms() {
		t.Run(alg.String(), func(t *testing.T) {
			t.Parallel()

			key, err := generateKey(alg)
			require.NoError(t, err)

			got, err := algorithmOf(key)
			require.NoError(t, err)
			assert.Equal(t, alg, got)

			sig, err := sign(key, data)
			require.NoError(t, err)
			assert.True(t, verify(t, key.Public(), data, sig))
			assert.False(t, verify(t, key.Public(), append([]byte("x"), data...), sig))

			if alg == EdDSA {
				// a raw signature, not an ASN.1 structure
				assert.Len(t, sig, 64)
			}
		})
	}
}

func TestPrivateKeyRoundTrip(t *testing.T) {
	t.Parallel()

	for _, alg := range SupportedAlgorithms() {
		key, err := generateKey(alg)
		require.NoError(t, err)

		der, err := marshalPrivateKey(key)
		require.NoError(t, err)

		parsed, err := parsePrivateKey(der)
		require.NoError(t, err)

		want, err := coseKey(key)
		require.NoError(t, err)
		got, err := coseKey(parsed)
		require.NoError(t, err)
		assert.Equal(t, want, got, alg)
	}
}

func TestUnsupportedKeys(t *testing.T) {
	t.Parallel()

	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	require.NoError(t, err)

	_, err = algorithmOf(p384)
	require.ErrorIs(t, err, ErrUnsupportedKey)
	_, err = coseKey(p384)
	require.ErrorIs(t, err, ErrUnsupportedKey)
	_, err = sign(p384, []byte("data"))
	require.ErrorIs(t, err, ErrUnsupportedKey)
	_, err = marshalPrivateKey(p384)
	require.ErrorIs(t, err, ErrUnsupportedKey)

	// keys of an unsupported size are not accepted either
	key := specRSAKey(t)
	_, err = algorithmOf(&rsa.PrivateKey{PublicKey: rsa.PublicKey{N: key.Primes[0], E: key.E}, D: key.D})
	require.ErrorIs(t, err, ErrUnsupportedKey)

	// In-memory keys have not gone through the parser's exponent checks.
	for _, e := range []int64{-1, 0, 1, 2, 65536, 1<<31 + 1} {
		if int64(int(e)) != e {
			continue // not representable on 32-bit platforms
		}
		malformed := &rsa.PrivateKey{PublicKey: rsa.PublicKey{N: key.N, E: int(e)}, D: key.D}
		_, err := coseKey(malformed)
		require.ErrorIs(t, err, ErrUnsupportedKey, "exponent %d", e)
	}

	// Non-positive private scalars or moduli must also be rejected.
	negN := new(big.Int).Neg(key.N)
	_, err = algorithmOf(&rsa.PrivateKey{PublicKey: rsa.PublicKey{N: negN, E: key.E}, D: key.D})
	require.ErrorIs(t, err, ErrUnsupportedKey)
	_, err = algorithmOf(&rsa.PrivateKey{PublicKey: rsa.PublicKey{N: key.N, E: key.E}, D: big.NewInt(0)})
	require.ErrorIs(t, err, ErrUnsupportedKey)

	p256, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	_, err = algorithmOf(&ecdsa.PrivateKey{PublicKey: p256.PublicKey, D: big.NewInt(0)})
	require.ErrorIs(t, err, ErrUnsupportedKey)
	_, err = algorithmOf(&ecdsa.PrivateKey{PublicKey: p256.PublicKey, D: big.NewInt(-1)})
	require.ErrorIs(t, err, ErrUnsupportedKey)

	_, err = parsePrivateKey([]byte("not a key"))
	require.Error(t, err)

	_, err = generateKey(Algorithm(-35))
	require.ErrorIs(t, err, ErrUnsupportedKey)
}

func TestParseAlgorithm(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]Algorithm{
		"ES256":   ES256,
		"es256":   ES256,
		" EdDSA ": EdDSA,
		"ed25519": EdDSA,
		"RS256":   RS256,
	} {
		got, err := ParseAlgorithm(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
		assert.True(t, got.Supported())
	}

	_, err := ParseAlgorithm("ES512")
	require.Error(t, err)

	assert.Equal(t, "ES256", ES256.String())
	assert.Equal(t, "EdDSA", EdDSA.String())
	assert.Equal(t, "RS256", RS256.String())
	assert.Equal(t, "COSE(-36)", Algorithm(-36).String())
	assert.False(t, Algorithm(-36).Supported())
}

func TestKeyValidationHardening(t *testing.T) {
	t.Parallel()

	t.Run("rejects 3-prime PKCS#8 RSA key", func(t *testing.T) {
		t.Parallel()

		// Construct an RFC 8017 version=1 multi-prime RSA key whose modulus N
		// does not equal P*Q*R. Go stdlib skips validation on multi-prime keys.
		type otherPrimeInfo struct {
			Prime       *big.Int
			Exponent    *big.Int
			Coefficient *big.Int
		}
		type pkcs1MultiPrime struct {
			Version         int
			N               *big.Int
			E               int
			D               *big.Int
			P               *big.Int
			Q               *big.Int
			Dp              *big.Int
			Dq              *big.Int
			Qinv            *big.Int
			AdditionalPrime []otherPrimeInfo
		}
		type pkcs8 struct {
			Version int
			Algo    struct {
				Algorithm  asn1.ObjectIdentifier
				Parameters asn1.RawValue `asn1:"optional"`
			}
			PrivateKey []byte
		}

		bogusN := new(big.Int).Lsh(big.NewInt(1), 2048)
		bogusN.Or(bogusN, big.NewInt(1))

		pkcs1DER, err := asn1.Marshal(pkcs1MultiPrime{
			Version: 1,
			N:       bogusN,
			E:       65537,
			D:       big.NewInt(11),
			P:       big.NewInt(3),
			Q:       big.NewInt(5),
			Dp:      big.NewInt(1),
			Dq:      big.NewInt(1),
			Qinv:    big.NewInt(1),
			AdditionalPrime: []otherPrimeInfo{{
				Prime:       big.NewInt(7),
				Exponent:    big.NewInt(1),
				Coefficient: big.NewInt(1),
			}},
		})
		require.NoError(t, err)

		var p8 pkcs8
		p8.Version = 0
		p8.Algo.Algorithm = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 1}
		p8.Algo.Parameters = asn1.NullRawValue
		p8.PrivateKey = pkcs1DER
		p8DER, err := asn1.Marshal(p8)
		require.NoError(t, err)

		_, err = parsePrivateKey(p8DER)
		require.ErrorIs(t, err, ErrUnsupportedKey)
	})

	t.Run("rejects oversized RSA key and DER", func(t *testing.T) {
		t.Parallel()

		oversizedDER := make([]byte, maxPrivateKeyDERBytes+1)
		_, err := parsePrivateKey(oversizedDER)
		require.ErrorIs(t, err, ErrUnsupportedKey)

		hugeN := new(big.Int).Lsh(big.NewInt(1), rsaMaxKeyBits)
		hugeN.Or(hugeN, big.NewInt(1))
		hugeRSA := &rsa.PrivateKey{
			PublicKey: rsa.PublicKey{N: hugeN, E: 65537},
			D:         big.NewInt(3),
			Primes:    []*big.Int{big.NewInt(3), big.NewInt(5)},
		}
		_, err = algorithmOf(hugeRSA)
		require.ErrorIs(t, err, ErrUnsupportedKey)
	})

	t.Run("rejects invalid RSA caller structs", func(t *testing.T) {
		t.Parallel()

		valid := specRSAKey(t)

		// Missing primes
		noPrimes := &rsa.PrivateKey{PublicKey: valid.PublicKey, D: valid.D}
		_, err := algorithmOf(noPrimes)
		require.ErrorIs(t, err, ErrUnsupportedKey)

		// Wrong P*Q != N
		badN := new(big.Int).Add(valid.N, big.NewInt(2))
		mismatch := &rsa.PrivateKey{
			PublicKey: rsa.PublicKey{N: badN, E: valid.E},
			D:         valid.D,
			Primes:    valid.Primes,
		}
		_, err = algorithmOf(mismatch)
		require.ErrorIs(t, err, ErrUnsupportedKey)
	})

	t.Run("rejects invalid ECDSA keys without panicking", func(t *testing.T) {
		t.Parallel()

		k1, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		k2, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)

		// Nil fields must not panic.
		_, err = algorithmOf(&ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: elliptic.P256()}})
		require.ErrorIs(t, err, ErrUnsupportedKey)

		// Scalar D == N (out of [1, N-1]).
		_, err = algorithmOf(&ecdsa.PrivateKey{PublicKey: k1.PublicKey, D: elliptic.P256().Params().N})
		require.ErrorIs(t, err, ErrUnsupportedKey)

		// Off-curve public point.
		offCurve := ecdsa.PublicKey{Curve: elliptic.P256(), X: big.NewInt(1), Y: big.NewInt(1)}
		_, err = algorithmOf(&ecdsa.PrivateKey{PublicKey: offCurve, D: k1.D})
		require.ErrorIs(t, err, ErrUnsupportedKey)

		// Mismatched PublicKey != D*G.
		_, err = algorithmOf(&ecdsa.PrivateKey{PublicKey: k2.PublicKey, D: k1.D})
		require.ErrorIs(t, err, ErrUnsupportedKey)
	})

	t.Run("rejects tampered Ed25519 public half", func(t *testing.T) {
		t.Parallel()

		_, priv, err := ed25519.GenerateKey(rand.Reader)
		require.NoError(t, err)

		tampered := append(ed25519.PrivateKey(nil), priv...)
		tampered[ed25519.SeedSize] ^= 0xff

		_, err = algorithmOf(tampered)
		require.ErrorIs(t, err, ErrUnsupportedKey)
	})
}
