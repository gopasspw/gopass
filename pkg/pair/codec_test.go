package pair

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gossh "golang.org/x/crypto/ssh"
)

func testSSHHostFingerprint(t *testing.T) string {
	t.Helper()

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sshPub, err := gossh.NewPublicKey(pub)
	require.NoError(t, err)

	return gossh.FingerprintSHA256(sshPub)
}

func testSSHAuthorizedKey(t *testing.T) string {
	t.Helper()

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sshPub, err := gossh.NewPublicKey(pub)
	require.NoError(t, err)

	return strings.TrimSpace(string(gossh.MarshalAuthorizedKey(sshPub)))
}

func testV2Pin(seed string) string {
	sum := sha256.Sum256([]byte(seed))

	return "v2:" + hex.EncodeToString(sum[:])
}

func testValidMounts(t *testing.T) []MountConfig {
	t.Helper()

	return []MountConfig{
		{
			Alias:               "",
			CryptoBackend:       "age",
			RemoteURL:           "git@github.com:example/pass-root.git",
			SSHHostFingerprints: []string{testSSHHostFingerprint(t)},
			RecipientPins: map[string]string{
				".age-recipients": testV2Pin("root-age"),
			},
			ReadOnly: false,
		},
		{
			Alias:         "work/team",
			CryptoBackend: "gpg",
			RemoteURL:     "https://git.example.com/team/secrets.git",
			RecipientPins: map[string]string{
				".gpg-id":       testV2Pin("work-root"),
				"infra/.gpg-id": testV2Pin("work-infra"),
			},
			ReadOnly:   true,
			HTTPSToken: []byte("ghp_superSecretScopedToken123456"),
			PublicKeys: map[string][]byte{
				"ABCDEF0123456789": []byte("mock-openpgp-public-key-blob"),
			},
		},
	}
}

func TestModeAProvisionBundleRoundTripAndZeroing(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	ageSecret := []byte(id.String())
	pgpSecret := []byte("-----BEGIN PGP PRIVATE KEY BLOCK-----\nfake-ephemeral-key\n-----END PGP PRIVATE KEY BLOCK-----")
	sshSecret := []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nfake-deploy-key\n-----END OPENSSH PRIVATE KEY-----")

	bundle := &ProvisionBundle{
		DeviceName:        "Pixel 9",
		CreatedAt:         now,
		ExpiresAt:         now.Add(DefaultTTL),
		AgeIdentity:       append([]byte(nil), ageSecret...),
		OpenPGPPrivateKey: append([]byte(nil), pgpSecret...),
		SSHPrivateKey:     append([]byte(nil), sshSecret...),
		Mounts:            testValidMounts(t),
	}

	// Verify SafeStr and String NEVER leak secrets.
	for _, s := range []string{bundle.SafeStr(), bundle.String()} {
		assert.NotContains(t, s, string(ageSecret))
		assert.NotContains(t, s, string(pgpSecret))
		assert.NotContains(t, s, string(sshSecret))
		assert.NotContains(t, s, "ghp_superSecretScopedToken123456")
		assert.Contains(t, s, "Pixel 9")
	}
	assert.NotContains(t, bundle.Mounts[1].SafeStr(), "ghp_superSecretScopedToken123456")
	assert.NotContains(t, bundle.Mounts[1].String(), "ghp_superSecretScopedToken123456")

	passphrase := []byte("correct-horse-battery-staple")
	sealed, err := SealProvisionBundle(bundle, passphrase, WithNow(clock), WithScryptWorkFactor(MinScryptWorkFactor))
	require.NoError(t, err)
	assert.LessOrEqual(t, len(sealed), MaxPayloadBytes)
	// Ciphertext must not contain plaintext secrets.
	assert.NotContains(t, string(sealed), string(ageSecret))
	assert.NotContains(t, string(sealed), "ghp_superSecretScopedToken123456")

	// Round-trip through GP1 QR frames as well.
	frames, err := SplitFrames(sealed, DefaultMaxFrameChars)
	require.NoError(t, err)
	asm := NewFrameAssembler()
	for _, f := range frames {
		_, addErr := asm.Add(f)
		require.NoError(t, addErr)
	}
	reassembled, err := asm.Bytes()
	require.NoError(t, err)

	opened, err := OpenProvisionBundle(reassembled, passphrase, WithNow(func() time.Time { return now.Add(2 * time.Minute) }))
	require.NoError(t, err)
	assert.Equal(t, ProvisionBundleVersion, opened.Version)
	assert.Equal(t, "Pixel 9", opened.DeviceName)
	assert.Equal(t, ageSecret, opened.AgeIdentity)
	assert.Equal(t, pgpSecret, opened.OpenPGPPrivateKey)
	assert.Equal(t, sshSecret, opened.SSHPrivateKey)
	assert.Len(t, opened.Mounts, 2)
	assert.Equal(t, []byte("ghp_superSecretScopedToken123456"), opened.Mounts[1].HTTPSToken)

	// Verify Zero() actually scrubs backing arrays in-place.
	ageSliceRef := opened.AgeIdentity
	pgpSliceRef := opened.OpenPGPPrivateKey
	sshSliceRef := opened.SSHPrivateKey
	tokSliceRef := opened.Mounts[1].HTTPSToken

	opened.Zero()
	assert.Nil(t, opened.AgeIdentity)
	assert.Nil(t, opened.OpenPGPPrivateKey)
	assert.Nil(t, opened.SSHPrivateKey)
	assert.Nil(t, opened.Mounts[1].HTTPSToken)
	assert.Equal(t, make([]byte, len(ageSliceRef)), ageSliceRef, "AgeIdentity backing memory must be zeroed")
	assert.Equal(t, make([]byte, len(pgpSliceRef)), pgpSliceRef, "OpenPGPPrivateKey backing memory must be zeroed")
	assert.Equal(t, make([]byte, len(sshSliceRef)), sshSliceRef, "SSHPrivateKey backing memory must be zeroed")
	assert.Equal(t, make([]byte, len(tokSliceRef)), tokSliceRef, "HTTPSToken backing memory must be zeroed")
}

func TestModeAAdversarialRejections(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	baseBundle := &ProvisionBundle{
		Version:     ProvisionBundleVersion,
		DeviceName:  "iPhone 16",
		CreatedAt:   now,
		ExpiresAt:   now.Add(5 * time.Minute),
		AgeIdentity: []byte(id.String()),
		Mounts:      testValidMounts(t),
	}

	pass := []byte("one-time-passphrase")
	sealed, err := SealProvisionBundle(baseBundle, pass, WithNow(clock), WithScryptWorkFactor(MinScryptWorkFactor))
	require.NoError(t, err)

	t.Run("wrong_passphrase", func(t *testing.T) {
		t.Parallel()

		_, err := OpenProvisionBundle(sealed, []byte("wrong-passphrase"), WithNow(clock))
		require.ErrorIs(t, err, ErrDecryptFailed)
	})

	t.Run("empty_passphrase", func(t *testing.T) {
		t.Parallel()

		_, err := SealProvisionBundle(baseBundle, nil, WithNow(clock))
		require.ErrorIs(t, err, ErrEmptyPassphrase)

		_, err = OpenProvisionBundle(sealed, nil, WithNow(clock))
		require.ErrorIs(t, err, ErrEmptyPassphrase)
	})

	t.Run("expired_at_exact_boundary_and_after", func(t *testing.T) {
		t.Parallel()

		// now == expires_at MUST be rejected.
		_, err := OpenProvisionBundle(sealed, pass, WithNow(func() time.Time { return baseBundle.ExpiresAt }))
		require.ErrorIs(t, err, ErrExpired)

		_, err = OpenProvisionBundle(sealed, pass, WithNow(func() time.Time { return baseBundle.ExpiresAt.Add(time.Second) }))
		require.ErrorIs(t, err, ErrExpired)
	})

	t.Run("future_skewed_timestamp", func(t *testing.T) {
		t.Parallel()

		// Receiver clock is > MaxClockSkew behind bundle's CreatedAt.
		_, err := OpenProvisionBundle(sealed, pass, WithNow(func() time.Time { return now.Add(-MaxClockSkew - time.Second) }))
		require.ErrorIs(t, err, ErrFutureTimestamp)
	})

	t.Run("work_factor_bounds", func(t *testing.T) {
		t.Parallel()

		_, err := SealProvisionBundle(baseBundle, pass, WithNow(clock), WithScryptWorkFactor(MinScryptWorkFactor-1))
		require.ErrorIs(t, err, ErrWorkFactorOutOfBounds)

		_, err = SealProvisionBundle(baseBundle, pass, WithNow(clock), WithScryptWorkFactor(MaxScryptWorkFactor+1))
		require.ErrorIs(t, err, ErrWorkFactorOutOfBounds)

		_, err = OpenProvisionBundle(sealed, pass, WithNow(clock), WithMaxScryptWorkFactor(MaxScryptWorkFactor+1))
		require.ErrorIs(t, err, ErrWorkFactorOutOfBounds)

		// Ciphertext sealed with logN=14 must be rejected if receiver caps maxWorkFactor=13.
		_, err = OpenProvisionBundle(sealed, pass, WithNow(clock), WithMaxScryptWorkFactor(MinScryptWorkFactor-1))
		require.ErrorIs(t, err, ErrDecryptFailed)
	})

	t.Run("oversized_scrypt_work_factor_dos_rejected_instantly", func(t *testing.T) {
		t.Parallel()

		// Craft an age header declaring scrypt work factor 22 (would require 4 GiB RAM if not capped!).
		craftedHeader := "age-encryption.org/v1\n-> scrypt AAAAAAAAAAAAAAAAAAAAAA 22\nAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n--- AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n"
		_, err := OpenProvisionBundle([]byte(craftedHeader), pass, WithNow(clock))
		require.ErrorIs(t, err, ErrDecryptFailed)
	})

	t.Run("oversized_ciphertext", func(t *testing.T) {
		t.Parallel()

		_, err := OpenProvisionBundle(make([]byte, MaxPayloadBytes+1), pass, WithNow(clock))
		require.ErrorIs(t, err, ErrPayloadTooLarge)
	})

	t.Run("gzip_bomb_defeated", func(t *testing.T) {
		t.Parallel()

		// 2 MiB of zero bytes compresses to ~2 KiB with gzip, well under 64 KiB ciphertext cap,
		// but far exceeding MaxUncompressedBytes (256 KiB).
		bombPlain := bytes.Repeat([]byte{'A'}, 2*1024*1024)
		bombGzip, err := gzipCompress(bombPlain)
		require.NoError(t, err)
		require.Less(t, len(bombGzip), 8*1024)

		recip, err := age.NewScryptRecipient(string(pass))
		require.NoError(t, err)
		recip.SetWorkFactor(MinScryptWorkFactor)
		bombCipher, err := ageEncrypt(bombGzip, recip)
		require.NoError(t, err)
		require.Less(t, len(bombCipher), MaxPayloadBytes)

		_, err = OpenProvisionBundle(bombCipher, pass, WithNow(clock))
		require.ErrorIs(t, err, ErrUncompressedTooLarge)
	})

	t.Run("x25519_ciphertext_rejected_by_mode_a", func(t *testing.T) {
		t.Parallel()

		ct, err := ageEncrypt([]byte("hello"), id.Recipient())
		require.NoError(t, err)

		_, err = OpenProvisionBundle(ct, pass, WithNow(clock))
		require.ErrorIs(t, err, ErrDecryptFailed)
	})
}

func TestModeBRequestAndResponseRoundTrip(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	deviceID, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	req, err := NewPairRequest("GrapheneOS Pixel", deviceID.Recipient().String(), WithNow(clock))
	require.NoError(t, err)
	req.OpenPGPFingerprint = "0123456789ABCDEF0123456789ABCDEF01234567"
	req.OpenPGPPubKeyB64 = base64.StdEncoding.EncodeToString([]byte("openpgp-curve25519-pub"))
	req.SSHPubKey = testSSHAuthorizedKey(t)

	assert.Contains(t, req.SafeStr(), "GrapheneOS Pixel")
	assert.Contains(t, req.String(), "GrapheneOS Pixel")

	// Test URI round-trip.
	uri, err := EncodePairRequestURI(req)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(uri, PairRequestURIScheme))

	parsedFromURI, err := ParsePairRequestURI(uri, WithNow(clock))
	require.NoError(t, err)
	assert.Equal(t, req, parsedFromURI)

	// Test ParsePairRequest auto-detecting both URI and JSON file bytes.
	parsedAutoURI, err := ParsePairRequest([]byte("  "+uri+"\n"), WithNow(clock))
	require.NoError(t, err)
	assert.Equal(t, req, parsedAutoURI)

	reqJSON, err := MarshalPairRequest(req)
	require.NoError(t, err)
	parsedFromJSON, err := ParsePairRequest(reqJSON, WithNow(clock))
	require.NoError(t, err)
	assert.Equal(t, req, parsedFromJSON)

	// Desktop builds keyless PairResponse and encrypts strictly to req.AgeRecipient.
	resp := &PairResponse{
		CreatedAt: now,
		ExpiresAt: now.Add(DefaultTTL),
		Mounts:    testValidMounts(t),
	}
	sealedResp, err := SealPairResponse(req, resp, WithNow(clock))
	require.NoError(t, err)
	assert.LessOrEqual(t, len(sealedResp), MaxPayloadBytes)
	assert.NotContains(t, string(sealedResp), "ghp_superSecretScopedToken123456")

	// Mobile opens PairResponse with its X25519 identity and expected session nonce.
	opened, err := OpenPairResponse(sealedResp, req.Nonce, deviceID, WithNow(func() time.Time { return now.Add(time.Minute) }))
	require.NoError(t, err)
	assert.Equal(t, PairResponseVersion, opened.Version)
	assert.Equal(t, req.Nonce, opened.Nonce)
	assert.Len(t, opened.Mounts, 2)
	assert.NotContains(t, opened.SafeStr(), "ghp_superSecretScopedToken123456")

	tokRef := opened.Mounts[1].HTTPSToken
	opened.Zero()
	assert.Equal(t, make([]byte, len(tokRef)), tokRef)
}

func TestModeBAdversarialRejections(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	deviceID, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	otherID, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	req, err := NewPairRequest("My Phone", deviceID.Recipient().String(), WithNow(clock))
	require.NoError(t, err)

	resp := &PairResponse{
		CreatedAt: now,
		ExpiresAt: now.Add(5 * time.Minute),
		Mounts:    testValidMounts(t),
	}
	sealed, err := SealPairResponse(req, resp, WithNow(clock))
	require.NoError(t, err)

	t.Run("wrong_nonce_rejected", func(t *testing.T) {
		t.Parallel()

		wrongNonce := append([]byte(nil), req.Nonce...)
		wrongNonce[0] ^= 0xff
		_, err := OpenPairResponse(sealed, wrongNonce, deviceID, WithNow(clock))
		require.ErrorIs(t, err, ErrNonceMismatch)
	})

	t.Run("wrong_identity_rejected", func(t *testing.T) {
		t.Parallel()

		_, err := OpenPairResponse(sealed, req.Nonce, otherID, WithNow(clock))
		require.ErrorIs(t, err, ErrDecryptFailed)
	})

	t.Run("scrypt_identity_rejected_for_mode_b", func(t *testing.T) {
		t.Parallel()

		scryptID, err := age.NewScryptIdentity("password")
		require.NoError(t, err)
		_, err = OpenPairResponse(sealed, req.Nonce, scryptID, WithNow(clock))
		require.ErrorIs(t, err, ErrInvalidInput)
	})

	t.Run("expired_response_rejected", func(t *testing.T) {
		t.Parallel()

		_, err := OpenPairResponse(sealed, req.Nonce, deviceID, WithNow(func() time.Time { return resp.ExpiresAt }))
		require.ErrorIs(t, err, ErrExpired)
	})

	t.Run("smuggled_private_key_field_rejected_by_strict_json", func(t *testing.T) {
		t.Parallel()

		smuggled := map[string]any{
			"version":      PairResponseVersion,
			"nonce":        req.Nonce,
			"created_at":   now,
			"expires_at":   now.Add(5 * time.Minute),
			"mounts":       testValidMounts(t),
			"age_identity": []byte(otherID.String()),
		}
		raw, err := json.Marshal(smuggled)
		require.NoError(t, err)
		gz, err := gzipCompress(raw)
		require.NoError(t, err)
		ct, err := ageEncrypt(gz, deviceID.Recipient())
		require.NoError(t, err)

		_, err = OpenPairResponse(ct, req.Nonce, deviceID, WithNow(clock))
		require.ErrorIs(t, err, ErrInvalidInput)
	})

	t.Run("mode_b_request_uri_gzip_bomb_rejected", func(t *testing.T) {
		t.Parallel()

		bombPlain := bytes.Repeat([]byte{'B'}, 1024*1024)
		bombGzip, err := gzipCompress(bombPlain)
		require.NoError(t, err)
		uri := PairRequestURIScheme + base64.RawURLEncoding.EncodeToString(bombGzip)
		require.Less(t, len(uri), MaxRequestURILen)

		_, err = ParsePairRequestURI(uri, WithNow(clock))
		require.ErrorIs(t, err, ErrUncompressedTooLarge)
	})

	t.Run("mode_b_future_skewed_request_rejected", func(t *testing.T) {
		t.Parallel()

		uri, err := EncodePairRequestURI(req)
		require.NoError(t, err)

		_, err = ParsePairRequestURI(uri, WithNow(func() time.Time { return now.Add(-MaxClockSkew - time.Second) }))
		require.ErrorIs(t, err, ErrFutureTimestamp)
	})

	t.Run("mode_b_seal_rejects_mismatched_explicit_nonce", func(t *testing.T) {
		t.Parallel()

		otherNonce := make([]byte, NonceSize)
		otherNonce[0] = 0x42
		badResp := &PairResponse{
			Nonce:     otherNonce,
			CreatedAt: now,
			ExpiresAt: now.Add(5 * time.Minute),
			Mounts:    testValidMounts(t),
		}
		_, err := SealPairResponse(req, badResp, WithNow(clock))
		require.ErrorIs(t, err, ErrNonceMismatch)
	})
}

func TestValidationSecurityInvariants(t *testing.T) {
	t.Parallel()

	t.Run("device_name_control_and_bidi_rejected", func(t *testing.T) {
		t.Parallel()

		badNames := []string{
			"",
			"   ",
			strings.Repeat("a", MaxDeviceNameLen+1),
			"phone\x00evil",
			"phone\x1b[31mred",
			"phone\nline2",
			"phone\x7fdel",
			"phone\u0085nel",
			"phone\u202eevil",
			"phone\u2066isolate",
			"phone\u200frlm",
			"phone\u061calm",
			string([]byte{0xff, 0xfe}),
		}
		for _, name := range badNames {
			require.ErrorIs(t, ValidateDeviceName(name), ErrInvalidInput, "name %q must be rejected", name)
		}
		require.NoError(t, ValidateDeviceName("Pixel 9 Pro (Work)"))
	})

	t.Run("mount_alias_validation", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, ValidateMountAlias(""))
		require.NoError(t, ValidateMountAlias("work"))
		require.NoError(t, ValidateMountAlias("work/team-1"))

		badAliases := []string{
			"/work",
			"work/",
			"work//team",
			"../escape",
			"work/../escape",
			"./work",
			"work\\team",
			"-flag",
			"work/-flag",
			"<root>",
			"<ROOT>",
			"work\x1b[0m",
			"work\u202eteam",
			"work team",
			"work[section]",
			`work"quote`,
			"work#comment",
			"work;semi",
			".git",
			"work/.git",
			".jj",
			"_FOSSIL_",
			".fslckout",
			"CON",
			"work/NUL.txt",
			"COM1",
			"LPT9",
		}
		for _, alias := range badAliases {
			require.ErrorIs(t, ValidateMountAlias(alias), ErrInvalidInput, "alias %q must be rejected", alias)
		}
	})

	t.Run("remote_url_validation", func(t *testing.T) {
		t.Parallel()

		goodURLs := []string{
			"https://github.com/gopasspw/store.git",
			"https://git.example.com:8443/org/pass.git",
			"https://user@git.example.com/org/pass.git",
			"ssh://git@github.com/gopasspw/store.git",
			"ssh://git@git.example.com:2222/org/pass.git",
			"git@github.com:gopasspw/store.git",
			"git.example.com:org/pass.git",
		}
		for _, u := range goodURLs {
			require.NoError(t, ValidateRemoteURL(u), "URL %q should be allowed", u)
		}

		badURLs := []string{
			"",
			"http://github.com/org/repo.git",
			"git://github.com/org/repo.git",
			"file:///etc/passwd",
			"ftp://example.com/repo.git",
			"ext::sh -c id",
			"fd::17/foo",
			"-u./evil",
			"https://user:secretpass@github.com/org/repo.git",
			"ssh://user:secretpass@github.com/org/repo.git",
			"https://github.com/org/repo.git#frag",
			"https://",
			"ssh://github.com/",
			"/local/path/repo",
			"../relative/repo",
			"C:windows/path",
			"http:evil",
			"file:evil",
			"git@github.com:org/repo.git\n",
			"git@github.com:org/\u202erepo.git",
			"git@github.com:org/repo with space.git",
			"https://-badhost/repo.git",
			"git@-badhost:org/repo.git",
		}
		for _, u := range badURLs {
			require.ErrorIs(t, ValidateRemoteURL(u), ErrInvalidInput, "URL %q must be rejected", u)
		}
	})

	t.Run("crypto_backend_validation", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, ValidateCryptoBackend("age"))
		require.NoError(t, ValidateCryptoBackend("gpg"))
		require.NoError(t, ValidateCryptoBackend("openpgp"))
		require.ErrorIs(t, ValidateCryptoBackend("plain"), ErrInvalidInput)
		require.ErrorIs(t, ValidateCryptoBackend(""), ErrInvalidInput)
		require.ErrorIs(t, ValidateCryptoBackend("unknown"), ErrInvalidInput)
	})

	t.Run("recipient_pins_validation", func(t *testing.T) {
		t.Parallel()

		validPin := testV2Pin("valid")
		require.NoError(t, ValidateRecipientPins(map[string]string{
			".age-recipients": validPin,
			"sub/.gpg-id":     validPin,
		}))

		badPins := []map[string]string{
			{".gpg-id": "v1:" + strings.Repeat("a", 64)},
			{".gpg-id": "v2:" + strings.Repeat("A", 64)}, // uppercase rejected
			{".gpg-id": "v2:deadbeef"},                   // too short
			{".gpg-id": validPin + "\u202e"},
			{"../.gpg-id": validPin},
			{"/.gpg-id": validPin},
			{"sub\\.gpg-id": validPin},
			{".git/.gpg-id": validPin},
			{"-flag/.gpg-id": validPin},
			{"sub/\x00.gpg-id": validPin},
		}
		for _, p := range badPins {
			require.ErrorIs(t, ValidateRecipientPins(p), ErrInvalidInput)
		}
	})

	t.Run("ssh_host_fingerprints_validation", func(t *testing.T) {
		t.Parallel()

		validFP := testSSHHostFingerprint(t)
		require.NoError(t, ValidateSSHHostFingerprints([]string{validFP}))

		badFPs := []string{
			"",
			"MD5:aa:bb:cc",
			"SHA256:not-valid-base64!!!",
			"SHA256:" + base64.StdEncoding.EncodeToString(make([]byte, 32)), // has '=' padding
			validFP + "\u202e",
			validFP + "\n",
		}
		for _, fp := range badFPs {
			require.ErrorIs(t, ValidateSSHHostFingerprints([]string{fp}), ErrInvalidInput)
		}
	})

	t.Run("age_recipient_validation", func(t *testing.T) {
		t.Parallel()

		id, err := age.GenerateX25519Identity()
		require.NoError(t, err)
		require.NoError(t, ValidateAgeRecipient(id.Recipient().String()))
		assert.False(t, IsPostQuantumAgeRecipient(id.Recipient().String()))

		pqID, err := age.GenerateHybridIdentity()
		require.NoError(t, err)
		pqRec := pqID.Recipient().String()
		require.NoError(t, ValidateAgeRecipient(pqRec))
		assert.True(t, IsPostQuantumAgeRecipient(pqRec))
		assert.True(t, IsPostQuantumAgeRecipient("age1tagpq1example"))
		assert.False(t, IsPostQuantumAgeRecipient("age1tag1example"))

		shortPQ := FormatAgeRecipientShort(pqRec)
		assert.Less(t, len(shortPQ), 50)
		assert.True(t, strings.HasPrefix(shortPQ, "age1pq1"))
		assert.Equal(t, id.Recipient().String(), FormatAgeRecipientShort(id.Recipient().String()))

		for _, bad := range []string{
			"",
			"not-an-age-key",
			strings.ToUpper(id.Recipient().String()),
			strings.ToUpper(pqRec),
			id.Recipient().String() + "\n",
			id.Recipient().String() + "\u202e",
			pqRec + "\u202e",
			id.String(),   // secret key, not recipient
			pqID.String(), // secret key, not recipient
		} {
			require.ErrorIs(t, ValidateAgeRecipient(bad), ErrInvalidInput)
		}
	})

	t.Run("mode_a_and_mode_b_post_quantum_hybrid_roundtrip", func(t *testing.T) {
		t.Parallel()

		now := time.Date(2026, 12, 20, 17, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }

		pqID, err := age.GenerateHybridIdentity()
		require.NoError(t, err)
		otherPQID, err := age.GenerateHybridIdentity()
		require.NoError(t, err)

		// Mode A ProvisionBundle carrying AGE-SECRET-KEY-PQ-1...
		bundle := &ProvisionBundle{
			DeviceName:  "Pixel 9 PQ",
			CreatedAt:   now,
			ExpiresAt:   now.Add(DefaultTTL),
			AgeIdentity: []byte(pqID.String()),
			Mounts:      testValidMounts(t),
		}
		pass := []byte("pq-transfer-passphrase")
		sealedA, err := SealProvisionBundle(bundle, pass, WithNow(clock), WithScryptWorkFactor(MinScryptWorkFactor))
		require.NoError(t, err)
		openedA, err := OpenProvisionBundle(sealedA, pass, WithNow(clock))
		require.NoError(t, err)
		defer openedA.Zero()
		parsedID, err := ParseAgeIdentity(string(openedA.AgeIdentity))
		require.NoError(t, err)
		parsedPQ, ok := parsedID.(*age.HybridIdentity)
		require.True(t, ok, "expected *age.HybridIdentity")
		assert.Equal(t, pqID.Recipient().String(), parsedPQ.Recipient().String())

		// Mode B PairRequest + PairResponse encrypted to age1pq1...
		req, err := NewPairRequest("Pixel 9 PQ", pqID.Recipient().String(), WithNow(clock))
		require.NoError(t, err)
		uri, err := EncodePairRequestURI(req)
		require.NoError(t, err)
		parsedReq, err := ParsePairRequestURI(uri, WithNow(clock))
		require.NoError(t, err)
		assert.Equal(t, req, parsedReq)

		resp := &PairResponse{
			CreatedAt: now,
			ExpiresAt: now.Add(DefaultTTL),
			Mounts:    testValidMounts(t),
		}
		sealedB, err := SealPairResponse(req, resp, WithNow(clock))
		require.NoError(t, err)
		frames, err := SplitFrames(sealedB, DefaultMaxFrameChars)
		require.NoError(t, err)
		assert.NotEmpty(t, frames)

		openedB, err := OpenPairResponse(sealedB, req.Nonce, pqID, WithNow(clock))
		require.NoError(t, err)
		defer openedB.Zero()
		assert.Equal(t, req.Nonce, openedB.Nonce)
		assert.Len(t, openedB.Mounts, 2)

		// Wrong PQ identity fails decryption cleanly.
		_, err = OpenPairResponse(sealedB, req.Nonce, otherPQID, WithNow(clock))
		require.ErrorIs(t, err, ErrDecryptFailed)
	})

	t.Run("duplicate_mount_aliases_rejected", func(t *testing.T) {
		t.Parallel()

		m := testValidMounts(t)[0]
		require.ErrorIs(t, validateMounts([]MountConfig{m, m}), ErrInvalidInput)
	})

	t.Run("public_keys_validation", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, ValidatePublicKeys(map[string][]byte{"KEY1234": []byte("blob")}))
		for _, bad := range []map[string][]byte{
			{"../escape": []byte("blob")},
			{"sub/key": []byte("blob")},
			{".hidden": []byte("blob")},
			{"-flag": []byte("blob")},
			{"key\u202e": []byte("blob")},
			{"KEY1234": nil},
			{"KEY1234": make([]byte, MaxPublicKeyBlobBytes+1)},
		} {
			require.ErrorIs(t, ValidatePublicKeys(bad), ErrInvalidInput)
		}
	})
}
