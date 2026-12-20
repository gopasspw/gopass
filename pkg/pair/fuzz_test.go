package pair

import (
	"bytes"
	"encoding/base64"
	"testing"
	"time"

	"filippo.io/age"
)

func FuzzBase45Decode(f *testing.F) {
	f.Add("")
	f.Add("BB8")
	f.Add("%69 VD92EX0")
	f.Add("UJCLQE7W581")
	f.Add("QED8WEX0")
	f.Add("ZZZ")
	f.Add("GGW")
	f.Add("V5")
	f.Add("A")
	f.Add("BB\u202e")

	f.Fuzz(func(t *testing.T, input string) {
		dec, err := DecodeBase45(input)
		if err != nil {
			return
		}
		if len(dec) > MaxPayloadBytes {
			t.Fatalf("decoded length %d exceeded MaxPayloadBytes", len(dec))
		}
		reenc := EncodeBase45(dec)
		dec2, err := DecodeBase45(reenc)
		if err != nil {
			t.Fatalf("re-encoded Base45 failed to decode: %v", err)
		}
		if !bytes.Equal(dec, dec2) {
			t.Fatalf("round-trip mismatch")
		}
	})
}

func FuzzFrameAssembler(f *testing.F) {
	f.Add("GP1:1/1:BB8", "GP1:1/1:BB8")
	f.Add("GP1:1/2:BB8", "GP1:2/2:000")
	f.Add("GP1:2/2:000", "GP1:1/2:BB8")
	f.Add("GP1:1/99:BB8", "GP1:0/1:BB8")
	f.Add("GP1:01/02:BB8", "invalid")

	f.Fuzz(func(t *testing.T, frame1, frame2 string) {
		asm := NewFrameAssembler()
		_, _ = asm.Add(frame1)
		_, _ = asm.Add(frame2)
		if asm.Complete() {
			out, err := asm.Bytes()
			if err == nil && len(out) > MaxPayloadBytes {
				t.Fatalf("assembled payload %d exceeds MaxPayloadBytes", len(out))
			}
		}
	})
}

func FuzzParsePairRequestURI(f *testing.F) {
	now := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)
	clock := WithNow(func() time.Time { return now })

	if id, err := age.GenerateX25519Identity(); err == nil {
		if req, err := NewPairRequest("Phone", id.Recipient().String(), clock); err == nil {
			if uri, err := EncodePairRequestURI(req); err == nil {
				f.Add(uri)
			}
		}
	}
	if pqID, err := age.GenerateHybridIdentity(); err == nil {
		if req, err := NewPairRequest("PhonePQ", pqID.Recipient().String(), clock); err == nil {
			if uri, err := EncodePairRequestURI(req); err == nil {
				f.Add(uri)
			}
		}
	}
	f.Add("")
	f.Add(PairRequestURIScheme)
	f.Add(PairRequestURIScheme + "!!!")
	f.Add(PairRequestURIScheme + base64.RawURLEncoding.EncodeToString([]byte("not-gzip")))

	f.Fuzz(func(t *testing.T, uri string) {
		req, err := ParsePairRequestURI(uri, clock)
		if err != nil {
			return
		}
		if hasUnsafeRunes(req.DeviceName) || hasUnsafeRunes(req.AgeRecipient) {
			t.Fatalf("accepted request with unsafe runes")
		}
		if len(req.Nonce) != NonceSize {
			t.Fatalf("accepted request with invalid nonce len %d", len(req.Nonce))
		}
	})
}

func FuzzBoundedGunzip(f *testing.F) {
	if gz, err := gzipCompress([]byte(`{"hello":"world"}`)); err == nil {
		f.Add(gz)
	}
	f.Add([]byte{})
	f.Add([]byte{0x1f, 0x8b, 0x08, 0x00})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > MaxPayloadBytes {
			return
		}
		out, err := boundedGunzip(data, MaxUncompressedBytes)
		if err != nil {
			return
		}
		if len(out) > MaxUncompressedBytes {
			t.Fatalf("boundedGunzip returned %d bytes (> %d)", len(out), MaxUncompressedBytes)
		}
	})
}

func FuzzOpenProvisionBundle(f *testing.F) {
	now := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)
	pass := []byte("fuzz-passphrase")

	f.Add([]byte("age-encryption.org/v1\n-> scrypt AAAAAAAAAAAAAAAAAAAAAA 22\n"))
	f.Add([]byte("garbage"))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, ciphertext []byte) {
		// Cap work factor low in fuzzing so crafted scrypt stanzas cannot stall the fuzzer.
		bundle, err := OpenProvisionBundle(
			ciphertext,
			pass,
			WithNow(func() time.Time { return now }),
			WithMaxScryptWorkFactor(10),
		)
		if err != nil {
			return
		}
		defer bundle.Zero()
		if !now.Before(bundle.ExpiresAt) {
			t.Fatalf("accepted expired bundle")
		}
	})
}

func FuzzOpenPairResponse(f *testing.F) {
	now := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)
	id, err := age.GenerateX25519Identity()
	if err != nil {
		f.Fatalf("generate identity: %v", err)
	}
	nonce := bytes.Repeat([]byte{0x42}, NonceSize)

	if req, err := NewPairRequest("FuzzPhone", id.Recipient().String(), WithNow(func() time.Time { return now })); err == nil {
		req.Nonce = nonce
		resp := &PairResponse{
			Nonce:     nonce,
			CreatedAt: now,
			ExpiresAt: now.Add(DefaultTTL),
			Mounts: []MountConfig{
				{
					Alias:         "",
					CryptoBackend: "age",
					RemoteURL:     "https://git.example.com/org/pass.git",
				},
			},
		}
		if ct, err := SealPairResponse(req, resp, WithNow(func() time.Time { return now })); err == nil {
			f.Add(ct)
		}
	}
	f.Add([]byte("not-age"))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, ciphertext []byte) {
		resp, err := OpenPairResponse(ciphertext, nonce, id, WithNow(func() time.Time { return now }))
		if err != nil {
			return
		}
		defer resp.Zero()
		if !bytes.Equal(resp.Nonce, nonce) {
			t.Fatalf("accepted mismatched nonce")
		}
		if !now.Before(resp.ExpiresAt) {
			t.Fatalf("accepted expired response")
		}
	})
}
