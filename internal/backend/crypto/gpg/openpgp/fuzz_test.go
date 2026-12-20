package openpgp

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"path/filepath"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/gopasspw/gopass/internal/config"
)

func fuzzSeedEntity() *openpgp.Entity {
	e, err := openpgp.NewEntity("Fuzz", "", "fuzz@example.com", &packet.Config{
		Algorithm:              packet.PubKeyAlgoEdDSA,
		Curve:                  packet.Curve25519,
		DefaultHash:            crypto.SHA256,
		DefaultCipher:          packet.CipherAES256,
		DefaultCompressionAlgo: packet.CompressionNone,
		Time:                   func() time.Time { return time.Unix(1700000000, 0) },
	})
	if err != nil {
		panic(err)
	}

	return e
}

func FuzzParseSinglePublicKey(f *testing.F) {
	e := fuzzSeedEntity()
	if pubArmor, err := armorPublicEntity(e); err == nil {
		f.Add(pubArmor)
	}
	var binBuf bytes.Buffer
	if err := e.Serialize(&binBuf); err == nil {
		f.Add(binBuf.Bytes())
	}
	f.Add([]byte{})
	f.Add([]byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\n\n-----END PGP PUBLIC KEY BLOCK-----\n"))
	f.Add([]byte("-----BEGIN PGP PRIVATE KEY BLOCK-----\n\n-----END PGP PRIVATE KEY BLOCK-----\n"))
	f.Add([]byte{0xc6, 0x00})

	f.Fuzz(func(t *testing.T, data []byte) {
		entity, err := parseSinglePublicKey(data)
		if err != nil {
			return
		}
		if entity == nil || entity.PrimaryKey == nil {
			t.Fatal("parseSinglePublicKey returned nil entity without error")
		}
		if entity.PrivateKey != nil {
			t.Fatal("parseSinglePublicKey accepted private key material")
		}
		for _, sk := range entity.Subkeys {
			if sk.PrivateKey != nil {
				t.Fatal("parseSinglePublicKey accepted private subkey material")
			}
		}
	})
}

func FuzzParseKeyringBounded(f *testing.F) {
	e := fuzzSeedEntity()
	if pubArmor, err := armorPublicEntity(e); err == nil {
		f.Add(pubArmor)
	}
	var binBuf bytes.Buffer
	if err := e.Serialize(&binBuf); err == nil {
		f.Add(binBuf.Bytes())
	}
	f.Add([]byte{})
	f.Add([]byte{0x99, 0x01, 0x00})

	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = parseKeyringBounded(data, 64<<10, 128)
	})
}

func FuzzRecipientIDs(f *testing.F) {
	e := fuzzSeedEntity()
	o, err := New(Config{
		Dir:         filepath.Join(f.TempDir(), "openpgp"),
		KeyProvider: &stubKeyProvider{entities: openpgp.EntityList{e}},
		Now:         func() time.Time { return time.Unix(1700001000, 0) },
	})
	if err != nil {
		f.Fatal(err)
	}

	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)
	if ct, err := o.Encrypt(ctx, []byte("seed"), []string{entityFingerprint(e)}); err == nil {
		f.Add(ct)
		var arm bytes.Buffer
		if w, err := armor.Encode(&arm, openpgp.MessageType, nil); err == nil {
			_, _ = w.Write(ct)
			_ = w.Close()
			f.Add(arm.Bytes())
		}
	}
	f.Add([]byte{})
	f.Add([]byte("-----BEGIN PGP MESSAGE-----\n\n-----END PGP MESSAGE-----\n"))
	f.Add([]byte{0xc1, 0x0c, 0x03, 0, 0, 0, 0, 0, 0, 0, 0, 0x01})

	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = o.RecipientIDs(ctx, data)
	})
}

func FuzzDecrypt(f *testing.F) {
	e := fuzzSeedEntity()
	o, err := New(Config{
		Dir:         filepath.Join(f.TempDir(), "openpgp"),
		KeyProvider: &stubKeyProvider{entities: openpgp.EntityList{e}},
		Now:         func() time.Time { return time.Unix(1700001000, 0) },
	})
	if err != nil {
		f.Fatal(err)
	}
	o.maxOutput = 4096

	ctx := gpg.WithAlwaysTrust(config.NewContextInMemory(), true)
	if ct, err := o.Encrypt(ctx, []byte("fuzz-secret"), []string{entityFingerprint(e)}); err == nil {
		f.Add(ct)
		tampered := append([]byte(nil), ct...)
		if len(tampered) > 4 {
			tampered[len(tampered)-4] ^= 0xff
			f.Add(tampered)
		}
	}
	// Seed an MDC-less packet type 9 message.
	var unauth bytes.Buffer
	symKey := make([]byte, 32)
	_, _ = rand.Read(symKey)
	_ = packet.SerializeEncryptedKeyAEAD(&unauth, e.Subkeys[0].PublicKey, packet.CipherAES256, false, symKey, nil)
	unauth.Write([]byte{0xc9, 0x04, 0x01, 0x02, 0x03, 0x04})
	f.Add(unauth.Bytes())
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		pt, err := o.Decrypt(ctx, data)
		if err == nil && len(pt) > o.maxOutput {
			t.Fatalf("Decrypt returned %d bytes exceeding maxOutput %d", len(pt), o.maxOutput)
		}
	})
}
