package colons

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseColonIdentity(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in      string
		uid     string
		name    string
		comment string
		email   string
	}{
		{
			in:      "uid:-::::1460666077::780A2FDD0570B3E52E5B1E24EBB406B68526CAFD::ThisIsNotAnAlias:",
			uid:     "ThisIsNotAnAlias",
			name:    "ThisIsNotAnAlias",
			comment: "",
			email:   "",
		},
		{
			in:      "uid:::::1441103821::AEFC3F5B6CAD79A946D7F0FF83BB8B7E10B578CA::John Doe <john.doe@example.com>:",
			uid:     "John Doe <john.doe@example.com>",
			name:    "John Doe",
			comment: "",
			email:   "john.doe@example.com",
		},
		{
			in:      "uid:::::1441103821::AEFC3F5B6CAD79A946D7F0FF83BB8B7E10B578CA::John Doe (user) <john.doe@example.com>:",
			uid:     "John Doe (user) <john.doe@example.com>",
			name:    "John Doe",
			comment: "user",
			email:   "john.doe@example.com",
		},
		{
			in:      "uid:::::1441103821::AEFC3F5B6CAD79A946D7F0FF83BB8B7E10B578CA::John Doe (user):",
			uid:     "John Doe (user)",
			name:    "John Doe",
			comment: "user",
			email:   "",
		},
	} {
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()

			gi := parseColonIdentity(strings.Split(tc.in, ":"))
			assert.Equal(t, tc.uid, gi.UID)
			assert.Equal(t, tc.name, gi.Name)
			assert.Equal(t, tc.comment, gi.Comment)
			assert.Equal(t, tc.email, gi.Email)
		})
	}
}

func TestParseSubKeys(t *testing.T) {
	t.Parallel()

	input := strings.Join([]string{
		"tru::1:1795431639:0:3:1:5",
		"pub:u:255:22:A4467D31995B04EA:1795431639:::u:::scESC:::::ed25519:::0:",
		"fpr:::::::::E00B91241B8C95802B0782ECA4467D31995B04EA:",
		"uid:u::::1795431639::5FF5D9003D4880F850B6F88D44B7A295707886A2::Subkey Test <subkey@example.com>::::::::::0:",
		"sub:u:255:18:24E8B312C3A2051E:1795431639::::::e:::::cv25519::",
		"fpr:::::::::D0918DBF23B72AF4ADAF3DF324E8B312C3A2051E:",
		"sub:e:255:18:FEFBDF96D56494C3:1500000000:1600000000:::::e:::::cv25519::",
		"fpr:::::::::82AD5B824BB983C4667E076CFEFBDF96D56494C3:",
		"sub:u:255:22:1122334455667788:1795431639::::::s:::::ed25519::",
		"fpr:::::::::AABBCCDDEEFF0011223344551122334455667788:",
	}, "\n")

	kl := Parse(strings.NewReader(input))
	require.Len(t, kl, 1)

	k := kl[0]
	assert.Equal(t, "E00B91241B8C95802B0782ECA4467D31995B04EA", k.Fingerprint)
	require.Len(t, k.SubKeyList, 3)

	// SubKeys map should contain both 16-char IDs and 40-char fingerprints.
	assert.Contains(t, k.SubKeys, "24E8B312C3A2051E")
	assert.Contains(t, k.SubKeys, "D0918DBF23B72AF4ADAF3DF324E8B312C3A2051E")
	assert.Contains(t, k.SubKeys, "82AD5B824BB983C4667E076CFEFBDF96D56494C3")

	// Valid encryption subkey matches full fingerprint, lowercase 0x ID, and trailing !.
	for _, query := range []string{
		"D0918DBF23B72AF4ADAF3DF324E8B312C3A2051E!",
		"d0918dbf23b72af4adaf3df324e8b312c3a2051e!",
		"0x24e8b312c3a2051e!",
		"24E8B312C3A2051E",
	} {
		sk, ok := k.MatchSubKey(query)
		require.True(t, ok, "query=%q", query)
		assert.Equal(t, "D0918DBF23B72AF4ADAF3DF324E8B312C3A2051E", sk.Fingerprint)
		assert.True(t, sk.IsUseable(false))
		assert.True(t, sk.IsUseable(true))
	}

	// Expired encryption subkey is never useable, even with alwaysTrust=true.
	skExp, ok := k.MatchSubKey("82AD5B824BB983C4667E076CFEFBDF96D56494C3!")
	require.True(t, ok)
	assert.False(t, skExp.IsUseable(false))
	assert.False(t, skExp.IsUseable(true))

	// Signing-only subkey is not useable for encryption.
	skSign, ok := k.MatchSubKey("AABBCCDDEEFF0011223344551122334455667788!")
	require.True(t, ok)
	assert.True(t, skSign.Caps.Sign)
	assert.False(t, skSign.Caps.Encrypt)
	assert.False(t, skSign.IsUseable(false))
	assert.False(t, skSign.IsUseable(true))

	// Primary key and subkey metadata (algorithm, curve, subkey length) are populated.
	assert.Equal(t, "22", k.Algorithm)
	assert.Equal(t, "ed25519", k.Curve)
	assert.Equal(t, 255, skSign.KeyLength)
	assert.Equal(t, "22", skSign.Algorithm)
	assert.Equal(t, "ed25519", skSign.Curve)
}

func TestParseHardeningBoundsUIDsAndISO8601(t *testing.T) {
	t.Parallel()

	t.Run("truncated and out-of-order records do not panic", func(t *testing.T) {
		t.Parallel()

		malformed := strings.Join([]string{
			"pub",
			"pub:u:255",
			"sec:u",
			"sub:u:255:18:1122334455667788:1795431639::::::e:::::cv25519::",
			"ssb:",
			"fpr:",
			"fpr:::::::::E00B91241B8C95802B0782ECA4467D31995B04EA:",
			"uid:",
			"uid:u::::1795431639::HASH::Orphan UID <orphan@example.com>:",
		}, "\n")

		assert.NotPanics(t, func() {
			kl := Parse(strings.NewReader(malformed))
			assert.Empty(t, kl)
		})
	})

	t.Run("revoked expired and invalid UIDs are ignored", func(t *testing.T) {
		t.Parallel()

		input := strings.Join([]string{
			"pub:u:255:22:A4467D31995B04EA:1700000000:::u:::scESC:::::ed25519:::0:",
			"fpr:::::::::E00B91241B8C95802B0782ECA4467D31995B04EA:",
			"uid:u::::1700000000::VALIDHASH::Valid User <valid@example.com>:",
			"uid:r::::1800000000::REVHASH::Revoked Newer <revoked@example.com>:",
			"uid:e::::1800000001::EXPHASH::Expired Newer <expired@example.com>:",
			"uid:i::::1800000002::INVHASH::Invalid Newer <invalid@example.com>:",
		}, "\n")

		kl := Parse(strings.NewReader(input))
		require.Len(t, kl, 1)
		assert.Len(t, kl[0].Identities, 1)
		assert.Equal(t, "Valid User", kl[0].Identity().Name)
		assert.Equal(t, "valid@example.com", kl[0].Identity().Email)
	})

	t.Run("ISO 8601 timestamps and unparseable expiry fail closed", func(t *testing.T) {
		t.Parallel()

		input := strings.Join([]string{
			// Expired ISO timestamp (past date).
			"pub:u:255:22:1111111111111111:20200101T000000:20210101T000000::u:::scESC:::::ed25519:::0:",
			"fpr:::::::::1111111111111111111111111111111111111111:",
			// Future ISO timestamp (post-2038).
			"pub:u:255:22:2222222222222222:20200101T000000:20990101T123045::u:::scESC:::::ed25519:::0:",
			"fpr:::::::::2222222222222222222222222222222222222222:",
			// Unparseable non-empty expiry string must fail closed (treated as expired, NOT zero/never).
			"pub:u:255:22:3333333333333333:20200101T000000:NOT-A-DATE::u:::scESC:::::ed25519:::0:",
			"fpr:::::::::3333333333333333333333333333333333333333:",
		}, "\n")

		kl := Parse(strings.NewReader(input))
		require.Len(t, kl, 3)

		assert.False(t, kl[0].IsUseable(true), "past ISO expiry must be unusable")
		assert.Equal(t, time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC), kl[0].ExpirationDate)

		assert.True(t, kl[1].IsUseable(true), "future 2099 ISO expiry must be usable")
		assert.Equal(t, time.Date(2099, 1, 1, 12, 30, 45, 0, time.UTC), kl[1].ExpirationDate)

		assert.False(t, kl[2].ExpirationDate.IsZero(), "unparseable expiry must not become zero time")
		assert.False(t, kl[2].IsUseable(true), "unparseable expiry must fail closed as expired")
	})

	t.Run("lines larger than 64 KiB do not truncate subsequent keys", func(t *testing.T) {
		t.Parallel()

		longUID := strings.Repeat("X", 80*1024)
		input := strings.Join([]string{
			"pub:u:255:22:1111111111111111:1700000000::::u:::scESC:::::ed25519:::0:",
			"fpr:::::::::1111111111111111111111111111111111111111:",
			"uid:u::::1700000000::BIG::" + longUID + ":",
			"pub:u:255:22:2222222222222222:1700000000::::u:::scESC:::::ed25519:::0:",
			"fpr:::::::::2222222222222222222222222222222222222222:",
		}, "\n")

		kl := Parse(strings.NewReader(input))
		require.Len(t, kl, 2, "second key after >64 KiB line must not be dropped")
		assert.Equal(t, "2222222222222222222222222222222222222222", kl[1].Fingerprint)
	})

	t.Run("hex escapes in UID are decoded in single pass", func(t *testing.T) {
		t.Parallel()

		assert.Equal(t, `a:b\c%d`, unescapeColonField(`a\x3ab\x5cc\x25d`))
		// Single pass must not double-decode \x5cx3a into ':'.
		assert.Equal(t, `\x3a`, unescapeColonField(`\x5cx3a`))
	})
}

func FuzzParse(f *testing.F) {
	f.Add([]byte("pub"))
	f.Add([]byte("sub:"))
	f.Add([]byte("uid:"))
	f.Add([]byte("fpr:"))
	f.Add([]byte("uid:u::::1700000000::H::Orphan:\nsub:u:255:18:1122334455667788:1700000000::::::e:::::cv25519::\n"))
	f.Add([]byte("pub:u:255:22:A4467D31995B04EA:20200101T000000:20990101T000000:::u:::scESC:::::ed25519:::0:\nfpr:::::::::E00B91241B8C95802B0782ECA4467D31995B04EA:\nuid:r::::1700000000::H::Revoked:\n"))

	f.Fuzz(func(t *testing.T, data []byte) {
		_ = Parse(bytes.NewReader(data))
	})
}
