package crypto

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"math/big"
	"sync"
	"testing"
)

func TestPlainRoundTrip(t *testing.T) {
	sess, out, err := New(AlgorithmPlain, nil)
	if err != nil {
		t.Fatalf("New(plain): %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("plain output = %q, want empty", out)
	}

	params, ciphertext, err := sess.Encrypt([]byte("hunter2"))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if len(params) != 0 {
		t.Fatalf("plain params = %q, want empty", params)
	}
	if string(ciphertext) != "hunter2" {
		t.Fatalf("plain ciphertext = %q, want %q", ciphertext, "hunter2")
	}

	plaintext, err := sess.Decrypt(params, ciphertext)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if string(plaintext) != "hunter2" {
		t.Fatalf("plaintext = %q, want %q", plaintext, "hunter2")
	}
}

func TestUnsupportedAlgorithm(t *testing.T) {
	if _, _, err := New("rot13", nil); err == nil {
		t.Fatal("New(rot13) succeeded, want error")
	}
}

func TestDHRoundTrip(t *testing.T) {
	// Simulate the client side of the exchange.
	clientPriv, err := rand.Int(rand.Reader, dhPrime)
	if err != nil {
		t.Fatalf("client private key: %v", err)
	}
	clientPub := new(big.Int).Exp(dhGenerator, clientPriv, dhPrime)

	// Server side.
	sess, serverPub, err := New(AlgorithmDHAES, leftPad(clientPub.Bytes(), dhKeyLen))
	if err != nil {
		t.Fatalf("New(dh): %v", err)
	}

	// Client derives the same key from the server's public key.
	serverPubInt := new(big.Int).SetBytes(serverPub)
	shared := leftPad(new(big.Int).Exp(serverPubInt, clientPriv, dhPrime).Bytes(), dhKeyLen)
	clientKey, err := hkdf.Key(sha256.New, shared, nil, "", 16)
	if err != nil {
		t.Fatalf("client hkdf: %v", err)
	}

	// Server encrypts; client decrypts.
	params, ciphertext, err := sess.Encrypt([]byte("a very secret value"))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if len(params) != aes.BlockSize {
		t.Fatalf("IV length = %d, want %d", len(params), aes.BlockSize)
	}

	block, err := aes.NewCipher(clientKey)
	if err != nil {
		t.Fatalf("client cipher: %v", err)
	}
	decrypted := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, params).CryptBlocks(decrypted, ciphertext)
	padLen := int(decrypted[len(decrypted)-1])
	got := decrypted[:len(decrypted)-padLen]
	if string(got) != "a very secret value" {
		t.Fatalf("client decrypted = %q, want %q", got, "a very secret value")
	}

	// Client encrypts; server decrypts.
	clientIV := make([]byte, aes.BlockSize)
	if _, err := rand.Read(clientIV); err != nil {
		t.Fatalf("client IV: %v", err)
	}
	clientPlain := []byte("reply from client")
	clientPad := aes.BlockSize - (len(clientPlain) % aes.BlockSize)
	clientPadded := append(append([]byte{}, clientPlain...), bytes.Repeat([]byte{byte(clientPad)}, clientPad)...)
	clientCT := make([]byte, len(clientPadded))
	cipher.NewCBCEncrypter(block, clientIV).CryptBlocks(clientCT, clientPadded)

	plaintext, err := sess.Decrypt(clientIV, clientCT)
	if err != nil {
		t.Fatalf("server Decrypt: %v", err)
	}
	if string(plaintext) != "reply from client" {
		t.Fatalf("server plaintext = %q, want %q", plaintext, "reply from client")
	}
}

func TestDHPadsShortSharedSecret(t *testing.T) {
	// A shared secret whose big.Int representation is shorter than 128 bytes
	// must be left-padded, not right-padded or truncated.
	short := []byte{0x01, 0x02, 0x03}
	padded := leftPad(short, dhKeyLen)
	if len(padded) != dhKeyLen {
		t.Fatalf("len(padded) = %d, want %d", len(padded), dhKeyLen)
	}
	if !bytes.Equal(padded[dhKeyLen-len(short):], short) {
		t.Fatalf("padded tail = %x, want %x", padded[dhKeyLen-len(short):], short)
	}
	for i := range dhKeyLen - len(short) {
		if padded[i] != 0 {
			t.Fatalf("padding byte %d = %d, want 0", i, padded[i])
		}
	}
}

func TestDHRejectsBadIV(t *testing.T) {
	clientPriv, _ := rand.Int(rand.Reader, dhPrime)
	clientPub := new(big.Int).Exp(dhGenerator, clientPriv, dhPrime)
	sess, _, err := New(AlgorithmDHAES, leftPad(clientPub.Bytes(), dhKeyLen))
	if err != nil {
		t.Fatalf("New(dh): %v", err)
	}
	if _, err := sess.Decrypt([]byte("short"), []byte("0123456789abcdef")); err == nil {
		t.Fatal("Decrypt accepted a short IV, want error")
	}
}

func TestDHRejectsInvalidPublicValue(t *testing.T) {
	// A public value that is empty or longer than 128 bytes, or that is outside
	// the group (0, 1, p-1), would yield a publicly known shared secret and
	// must be rejected.
	valid := leftPad(big.NewInt(2).Bytes(), dhKeyLen)

	cases := map[string][]byte{
		"empty":           {},
		"short zero":      {0x00},
		"short one":       {0x01},
		"short all zeros": make([]byte, dhKeyLen-1),
		"too long":        append(append([]byte{}, valid...), 0x00),
		"zero":            make([]byte, dhKeyLen),
		"one":             leftPad(big.NewInt(1).Bytes(), dhKeyLen),
		"p-1":             leftPad(dhPrimeMinusOne.Bytes(), dhKeyLen),
		"p":               leftPad(dhPrime.Bytes(), dhKeyLen),
		"all 0xff":        bytes.Repeat([]byte{0xff}, dhKeyLen),
	}

	for name, pub := range cases {
		if _, _, err := New(AlgorithmDHAES, pub); err == nil {
			t.Errorf("New(dh) accepted invalid public value %q, want error", name)
		}
	}
}

func TestDHAcceptsUnpaddedClientPublicKey(t *testing.T) {
	// Clients such as libsecret (via Libgcrypt's GCRYMPI_FMT_USG) strip leading
	// zero bytes from the client's DH public value, matching the Secret Service
	// spec's arbitrary-length big-endian unsigned integer encoding.
	cases := []struct {
		name    string
		priv    int64
		wantLen int
	}{
		{name: "127 bytes (one leading zero stripped)", priv: 1015, wantLen: dhKeyLen - 1},
		{name: "126 bytes (two leading zeros stripped)", priv: 1007, wantLen: dhKeyLen - 2},
		{name: "1 byte (minimal encoding)", priv: 2, wantLen: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clientPriv := big.NewInt(tc.priv)
			clientPub := new(big.Int).Exp(dhGenerator, clientPriv, dhPrime).Bytes()
			if len(clientPub) != tc.wantLen {
				t.Fatalf("len(clientPub) = %d, want %d", len(clientPub), tc.wantLen)
			}

			sess, serverPub, err := New(AlgorithmDHAES, clientPub)
			if err != nil {
				t.Fatalf("New(dh) rejected unpadded %d-byte public key: %v", len(clientPub), err)
			}
			defer func() { _ = sess.Close() }()

			if len(serverPub) != dhKeyLen {
				t.Fatalf("len(serverPub) = %d, want %d", len(serverPub), dhKeyLen)
			}

			serverPubInt := new(big.Int).SetBytes(serverPub)
			shared := leftPad(new(big.Int).Exp(serverPubInt, clientPriv, dhPrime).Bytes(), dhKeyLen)
			clientKey, err := hkdf.Key(sha256.New, shared, nil, "", 16)
			if err != nil {
				t.Fatalf("client hkdf: %v", err)
			}

			// Server encrypts; client decrypts.
			wantServerMsg := []byte("unpadded dh round-trip")
			iv, ct, err := sess.Encrypt(wantServerMsg)
			if err != nil {
				t.Fatalf("Encrypt: %v", err)
			}
			block, err := aes.NewCipher(clientKey)
			if err != nil {
				t.Fatalf("aes.NewCipher: %v", err)
			}
			decrypted := make([]byte, len(ct))
			cipher.NewCBCDecrypter(block, iv).CryptBlocks(decrypted, ct)
			padLen := int(decrypted[len(decrypted)-1])
			if got := decrypted[:len(decrypted)-padLen]; !bytes.Equal(got, wantServerMsg) {
				t.Fatalf("client decrypted = %q, want %q", got, wantServerMsg)
			}

			// Client encrypts; server decrypts.
			wantClientMsg := []byte("reply over unpadded dh")
			clientIV := bytes.Repeat([]byte{0x33}, aes.BlockSize)
			clientPad := aes.BlockSize - (len(wantClientMsg) % aes.BlockSize)
			clientPadded := append(append([]byte{}, wantClientMsg...), bytes.Repeat([]byte{byte(clientPad)}, clientPad)...)
			clientCT := make([]byte, len(clientPadded))
			cipher.NewCBCEncrypter(block, clientIV).CryptBlocks(clientCT, clientPadded)

			gotClientMsg, err := sess.Decrypt(clientIV, clientCT)
			if err != nil {
				t.Fatalf("server Decrypt: %v", err)
			}
			if !bytes.Equal(gotClientMsg, wantClientMsg) {
				t.Fatalf("server plaintext = %q, want %q", gotClientMsg, wantClientMsg)
			}
		})
	}
}

func TestPlainRejectsNonEmptyInput(t *testing.T) {
	if _, _, err := New(AlgorithmPlain, []byte("x")); err == nil {
		t.Fatal("New(plain, non-empty) succeeded, want error")
	}

	sess, _, err := New(AlgorithmPlain, nil)
	if err != nil {
		t.Fatalf("New(plain, nil): %v", err)
	}

	// Verify Encrypt/Decrypt return defensive copies so clearing the caller
	// buffer cannot corrupt the returned slice.
	in := []byte("secret-value")
	_, out, err := sess.Encrypt(in)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	clear(in)
	if string(out) != "secret-value" {
		t.Fatalf("Encrypt aliased caller buffer: got %q", out)
	}

	plain, err := sess.Decrypt(nil, out)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	clear(out)
	if string(plain) != "secret-value" {
		t.Fatalf("Decrypt aliased caller buffer: got %q", plain)
	}
}

func TestDHConstantTimeOpaquePaddingErrors(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 16)
	sess := &dhSession{aesKey: append([]byte(nil), key...)}

	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("aes.NewCipher: %v", err)
	}
	iv := bytes.Repeat([]byte{0x11}, aes.BlockSize)

	encryptRaw := func(rawBlock []byte) []byte {
		ct := make([]byte, len(rawBlock))
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, rawBlock)

		return ct
	}

	// Valid empty plaintext (full block of 0x10) must succeed.
	emptyPlain, err := sess.Decrypt(iv, encryptRaw(bytes.Repeat([]byte{0x10}, aes.BlockSize)))
	if err != nil {
		t.Fatalf("Decrypt(empty valid padding): %v", err)
	}
	if len(emptyPlain) != 0 {
		t.Fatalf("Decrypt(empty) = %x, want empty", emptyPlain)
	}

	// Valid 15-byte plaintext (1 byte of 0x01) must succeed.
	onePadBlock := append(bytes.Repeat([]byte{'A'}, 15), 0x01)
	gotOne, err := sess.Decrypt(iv, encryptRaw(onePadBlock))
	if err != nil {
		t.Fatalf("Decrypt(1-byte pad): %v", err)
	}
	if !bytes.Equal(gotOne, bytes.Repeat([]byte{'A'}, 15)) {
		t.Fatalf("Decrypt(1-byte pad) = %q", gotOne)
	}

	// Every invalid padding case must produce the exact same opaque error
	// string without disclosing the decrypted pad byte.
	badCases := map[string][]byte{
		"pad-0x00":       append(bytes.Repeat([]byte{'x'}, 15), 0x00),
		"pad-0x11":       append(bytes.Repeat([]byte{'x'}, 15), 0x11),
		"pad-0xff":       append(bytes.Repeat([]byte{'x'}, 15), 0xff),
		"corrupt-byte-4": append(bytes.Repeat([]byte{'x'}, 12), 0x04, 0x05, 0x04, 0x04),
		"corrupt-byte-2": append(bytes.Repeat([]byte{'x'}, 14), 0x00, 0x02),
		"corrupt-full":   append([]byte{0x00}, bytes.Repeat([]byte{0x10}, 15)...),
	}

	for name, raw := range badCases {
		_, err := sess.Decrypt(iv, encryptRaw(raw))
		if err == nil {
			t.Errorf("%s: Decrypt succeeded, want error", name)

			continue
		}
		if err.Error() != "decryption failed" {
			t.Errorf("%s: Decrypt error = %q, want opaque %q", name, err.Error(), "decryption failed")
		}
	}
}

func TestClosePreventsSubsequentCryptoAndZeroesKey(t *testing.T) {
	clientPriv, err := rand.Int(rand.Reader, dhPrivateRange)
	if err != nil {
		t.Fatalf("rand.Int: %v", err)
	}
	clientPriv.Add(clientPriv, dhTwo)
	clientPub := leftPad(new(big.Int).Exp(dhGenerator, clientPriv, dhPrime).Bytes(), dhKeyLen)

	sess, _, err := New(AlgorithmDHAES, clientPub)
	if err != nil {
		t.Fatalf("New(dh): %v", err)
	}
	dhSess, ok := sess.(*dhSession)
	if !ok {
		t.Fatalf("sess type = %T, want *dhSession", sess)
	}

	// Retain a reference to the backing key slice to verify Close zeroes it.
	keyBacking := dhSess.aesKey

	iv, ct, err := sess.Encrypt([]byte("before-close"))
	if err != nil {
		t.Fatalf("Encrypt before Close: %v", err)
	}

	if err := sess.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	for i, b := range keyBacking {
		if b != 0 {
			t.Fatalf("aesKey byte %d = %d after Close, want 0", i, b)
		}
	}
	if dhSess.aesKey != nil {
		t.Fatal("dhSess.aesKey != nil after Close")
	}

	if _, _, err := sess.Encrypt([]byte("after-close")); err == nil {
		t.Fatal("Encrypt after Close succeeded, want error")
	}
	if _, err := sess.Decrypt(iv, ct); err == nil {
		t.Fatal("Decrypt after Close succeeded, want error")
	}

	// Verify plainSession also rejects operations after Close.
	plainSess, _, err := New(AlgorithmPlain, nil)
	if err != nil {
		t.Fatalf("New(plain): %v", err)
	}
	_ = plainSess.Close()
	if _, _, err := plainSess.Encrypt([]byte("x")); err == nil {
		t.Fatal("plain Encrypt after Close succeeded, want error")
	}
	if _, err := plainSess.Decrypt(nil, []byte("x")); err == nil {
		t.Fatal("plain Decrypt after Close succeeded, want error")
	}

	// Race test concurrent Encrypt/Decrypt/Close on a dhSession.
	raceSess := &dhSession{aesKey: bytes.Repeat([]byte{0x33}, 16)}
	iv2, ct2, err := raceSess.Encrypt([]byte("concurrent"))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				_, _, _ = raceSess.Encrypt([]byte("x"))
				_, _ = raceSess.Decrypt(iv2, ct2)
			}
		}()
	}
	_ = raceSess.Close()
	wg.Wait()
}

func TestPayloadSizeCap(t *testing.T) {
	oversized := make([]byte, MaxPayloadSize+1)

	plainSess, _, err := New(AlgorithmPlain, nil)
	if err != nil {
		t.Fatalf("New(plain): %v", err)
	}
	if _, _, err := plainSess.Encrypt(oversized); err == nil {
		t.Fatal("plain Encrypt accepted oversized payload")
	}
	if _, err := plainSess.Decrypt(nil, oversized); err == nil {
		t.Fatal("plain Decrypt accepted oversized payload")
	}

	dhSess := &dhSession{aesKey: bytes.Repeat([]byte{0x55}, 16)}
	if _, _, err := dhSess.Encrypt(oversized); err == nil {
		t.Fatal("dh Encrypt accepted oversized payload")
	}
	oversizedCT := make([]byte, MaxPayloadSize+2*aes.BlockSize)
	if _, err := dhSess.Decrypt(make([]byte, aes.BlockSize), oversizedCT); err == nil {
		t.Fatal("dh Decrypt accepted oversized ciphertext")
	}
}
