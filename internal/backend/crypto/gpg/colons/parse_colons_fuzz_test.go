package colons

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// FuzzParse verifies that GPG --with-colons parsing never panics on arbitrary
// input and preserves key invariants on every parsed key.
func FuzzParse(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte("pub"))
	f.Add([]byte("sub:"))
	f.Add([]byte("uid:"))
	f.Add([]byte("fpr:"))
	f.Add([]byte("uid:u::::1700000000::H::Orphan:\nsub:u:255:18:1122334455667788:1700000000::::::e:::::cv25519::\n"))
	f.Add([]byte("pub:u:255:22:A4467D31995B04EA:20200101T000000:20990101T000000:::u:::scESC:::::ed25519:::0:\nfpr:::::::::E00B91241B8C95802B0782ECA4467D31995B04EA:\nuid:r::::1700000000::H::Revoked:\n"))
	f.Add([]byte("tru::1:1795431639:0:3:1:5\n"))
	f.Add([]byte(strings.Join([]string{
		"tru::1:1795431639:0:3:1:5",
		"pub:u:255:22:A4467D31995B04EA:1795431639:::u:::scESC:::::ed25519:::0:",
		"fpr:::::::::E00B91241B8C95802B0782ECA4467D31995B04EA:",
		"uid:u::::1795431639::5FF5D9003D4880F850B6F88D44B7A295707886A2::Subkey Test <subkey@example.com>::::::::::0:",
		"sub:u:255:18:24E8B312C3A2051E:1795431639::::::e:::::cv25519::",
		"fpr:::::::::D0918DBF23B72AF4ADAF3DF324E8B312C3A2051E:",
	}, "\n")))
	f.Add([]byte(strings.Join([]string{
		"sec:u:4096:1:1234567890ABCDEF:1500000000:1600000000:::::scESCA:",
		"fpr:::::::::00112233445566778899AABBCCDDEEFF00112233:",
		"uid:r::::1500000000::HASH::Revoked User (comment) <revoked@example.com>:",
		"ssb:e:2048:1:FEDCBA0987654321:1500000000:1600000000:::::e:",
		"fpr:::::::::FFEEDDCCBBAA99887766554433221100FFEEDDCC:",
	}, "\n")))
	f.Add([]byte("pub:r:2048:1:ABCD:0:0:::::e:\nfpr:::::::::ABCD:\n"))
	f.Add([]byte("pub:d:2048:1:ABCD:0:0:::::D:\nfpr:::::::::ABCD:\n"))
	f.Add([]byte("pub:i:badlen:1:ABCD:badtime:badexp:::::e:\nfpr:::::::::ABCD:\n"))
	f.Add([]byte("pub:short\nsub:short\nfpr:short\nuid:short\n"))
	f.Add([]byte("pub:u:4096:1:ABCD:0:0:::::e:\nfpr:::::::::ABCD:\nuid:u::::0::H::Name\\x3aWith\\x3aColons <a@b.c>:\n"))

	f.Fuzz(func(t *testing.T, data []byte) {
		kl := Parse(bytes.NewReader(data))

		for _, k := range kl {
			assert.NotEmpty(t, k.Fingerprint)
			assert.Positive(t, k.KeyLength)

			switch k.Validity {
			case "e", "r", "d", "i":
				assert.False(t, k.IsUseable(false))
				assert.False(t, k.IsUseable(true))
			}

			_ = k.ID()
			_ = k.OneLine()
			_ = k.IsUseable(false)
			_ = k.IsUseable(true)
		}

		_ = kl.Recipients()
		_ = kl.Fingerprints()
		_ = kl.UseableKeys(false)
		_ = kl.UseableKeys(true)
	})
}
