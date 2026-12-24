package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"math/big"
	"sync"
)

// dhPrime is the RFC 2409 §6.2 MODP group 2 (1024-bit) prime used by the
// "dh-ietf1024-sha256-aes128-cbc-pkcs7" algorithm.
var dhPrime = func() *big.Int {
	p, _ := new(big.Int).SetString(
		"FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD1"+
			"29024E088A67CC74020BBEA63B139B22514A08798E3404DD"+
			"EF9519B3CD3A431B302B0A6DF25F14374FE1356D6D51C245"+
			"E485B576625E7EC6F44C42E9A637ED6B0BFF5CB6F406B7ED"+
			"EE386BFB5A899FA5AE9F24117C4B1FE649286651ECE65381"+
			"FFFFFFFFFFFFFFFF", 16,
	)

	return p
}()

// dhGenerator is the generator of the MODP group.
var dhGenerator = big.NewInt(2)

// dhOne is the lower exclusive bound for a valid public value.
var dhOne = big.NewInt(1)

// dhTwo is the lower inclusive bound for a valid private exponent.
var dhTwo = big.NewInt(2)

// dhPrimeMinusOne is p-1, the upper exclusive bound for a valid public value.
var dhPrimeMinusOne = new(big.Int).Sub(dhPrime, big.NewInt(1))

// dhPrivateRange is the size of the valid private-exponent range [2, p-2].
// Sampling rand.Int in [0, dhPrivateRange) and adding 2 yields a uniform value
// in [2, p-2], avoiding the degenerate exponents 0, 1 and p-1.
var dhPrivateRange = new(big.Int).Sub(dhPrime, big.NewInt(3))

// dhKeyLen is the length of the padded DH values in bytes (1024 bits).
const dhKeyLen = 128

// dhSession is an established DH/AES session.
type dhSession struct {
	mu     sync.RWMutex
	aesKey []byte
}

// newDHSession performs the server side of the DH key exchange and returns the
// session plus the server's public key.
func newDHSession(clientPublic []byte) (*dhSession, []byte, error) {
	// Per the Secret Service specification, DH public keys are arbitrary-length
	// big-endian unsigned integers, so clients such as libsecret strip leading
	// zero bytes (e.g. sending 127 bytes when the high byte is 0x00). Reject
	// empty and overlong inputs; the range check below rejects degenerate
	// values regardless of leading zeros.
	if len(clientPublic) == 0 || len(clientPublic) > dhKeyLen {
		return nil, nil, fmt.Errorf("invalid DH public value length: %d", len(clientPublic))
	}

	clientPub := new(big.Int).SetBytes(clientPublic)

	// Reject degenerate public values. Y = 0 or Y = 1 yields a shared secret
	// that is publicly known (0 or 1), and Y >= p-1 is outside the group, so
	// each would produce a predictable AES key instead of a secret one.
	if clientPub.Cmp(dhOne) <= 0 || clientPub.Cmp(dhPrimeMinusOne) >= 0 {
		return nil, nil, fmt.Errorf("DH public value out of range")
	}

	// Generate the server's ephemeral private key uniformly from [2, p-2].
	// rand.Int(rand.Reader, dhPrime) would also allow 0, 1 and p-1, which
	// yield a publicly derivable shared secret (1 or the client's public
	// value) despite the peer-side checks above.
	privateKey, err := rand.Int(rand.Reader, dhPrivateRange)
	if err != nil {
		return nil, nil, fmt.Errorf("generate private key: %w", err)
	}
	defer privateKey.SetInt64(0)
	privateKey.Add(privateKey, dhTwo)

	// serverPub = g^private mod p
	publicKey := new(big.Int).Exp(dhGenerator, privateKey, dhPrime)

	// shared = clientPub^private mod p
	sharedSecret := new(big.Int).Exp(clientPub, privateKey, dhPrime)
	defer sharedSecret.SetInt64(0)

	// The shared secret must be left-padded to exactly 128 bytes before key
	// derivation. big.Int.Bytes() strips leading zero bytes, which would
	// otherwise change the derived key for some exchanges.
	rawShared := sharedSecret.Bytes()
	defer clear(rawShared)

	sharedBytes := leftPad(rawShared, dhKeyLen)
	defer clear(sharedBytes)

	// aesKey = HKDF-SHA256(shared, salt=nil, info="")[0:16].
	aesKey, err := hkdf.Key(sha256.New, sharedBytes, nil, "", 16)
	if err != nil {
		return nil, nil, fmt.Errorf("hkdf: %w", err)
	}

	return &dhSession{aesKey: aesKey}, leftPad(publicKey.Bytes(), dhKeyLen), nil
}

// leftPad returns b left-padded with zero bytes to exactly n bytes. If b is
// already n or more bytes it is returned unchanged.
func leftPad(b []byte, n int) []byte {
	if len(b) >= n {
		return b
	}

	out := make([]byte, n)
	copy(out[n-len(b):], b)

	return out
}

// Encrypt encrypts plaintext with AES-128-CBC and PKCS#7 padding. The returned
// params are a fresh random IV.
func (s *dhSession) Encrypt(plaintext []byte) ([]byte, []byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if len(s.aesKey) == 0 {
		return nil, nil, errSessionClosed
	}
	if len(plaintext) > MaxPayloadSize {
		return nil, nil, errPayloadTooLarge
	}

	block, err := aes.NewCipher(s.aesKey)
	if err != nil {
		return nil, nil, err
	}

	// PKCS#7 padding.
	padLen := aes.BlockSize - (len(plaintext) % aes.BlockSize)
	padded := make([]byte, len(plaintext)+padLen)
	defer clear(padded)

	copy(padded, plaintext)
	for i := len(plaintext); i < len(padded); i++ {
		padded[i] = byte(padLen)
	}

	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return nil, nil, err
	}

	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, padded)

	return iv, ciphertext, nil
}

// Decrypt decrypts an AES-128-CBC ciphertext whose IV is params. PKCS#7
// padding is validated in constant time over the final block and any padding
// failure zeroes the buffer and returns a single opaque error.
func (s *dhSession) Decrypt(params, ciphertext []byte) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if len(s.aesKey) == 0 {
		return nil, errSessionClosed
	}
	if len(params) != aes.BlockSize {
		return nil, errDecryptionFailed
	}
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, errDecryptionFailed
	}
	if len(ciphertext) > MaxPayloadSize+aes.BlockSize {
		return nil, errPayloadTooLarge
	}

	block, err := aes.NewCipher(s.aesKey)
	if err != nil {
		return nil, err
	}

	decrypted := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, params).CryptBlocks(decrypted, ciphertext)

	n := len(decrypted)
	lastByte := int(decrypted[n-1])

	// Valid PKCS#7 pad length satisfies 1 <= lastByte <= aes.BlockSize.
	// Because n >= aes.BlockSize, lastByte <= aes.BlockSize guarantees lastByte <= n.
	goodLen := subtle.ConstantTimeLessOrEq(1, lastByte) & subtle.ConstantTimeLessOrEq(lastByte, aes.BlockSize)

	goodPad := 1
	for j := range aes.BlockSize {
		inPad := subtle.ConstantTimeLessOrEq(j+1, lastByte)
		eq := subtle.ConstantTimeByteEq(decrypted[n-1-j], byte(lastByte))
		goodPad &= subtle.ConstantTimeSelect(inPad, eq, 1)
	}

	if (goodLen & goodPad) != 1 {
		clear(decrypted)

		return nil, errDecryptionFailed
	}

	plainLen := n - lastByte
	if plainLen > MaxPayloadSize {
		clear(decrypted)

		return nil, errPayloadTooLarge
	}

	clear(decrypted[plainLen:])

	return decrypted[:plainLen:plainLen], nil
}

// Close wipes the AES key and marks the session closed so subsequent calls
// fail rather than operating with an all-zero key.
func (s *dhSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	clear(s.aesKey)
	s.aesKey = nil

	return nil
}
