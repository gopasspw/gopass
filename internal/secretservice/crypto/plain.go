package crypto

import "sync/atomic"

// plainSession implements the "plain" algorithm: the secret value is passed
// through unmodified. The session bus is a local UNIX socket, so the kernel
// protects the transport.
type plainSession struct {
	closed atomic.Bool
}

// Encrypt returns a copy of the plaintext with no IV.
func (s *plainSession) Encrypt(plaintext []byte) ([]byte, []byte, error) {
	if s.closed.Load() {
		return nil, nil, errSessionClosed
	}
	if len(plaintext) > MaxPayloadSize {
		return nil, nil, errPayloadTooLarge
	}

	cp := make([]byte, len(plaintext))
	copy(cp, plaintext)

	return nil, cp, nil
}

// Decrypt returns a copy of the ciphertext.
func (s *plainSession) Decrypt(_, ciphertext []byte) ([]byte, error) {
	if s.closed.Load() {
		return nil, errSessionClosed
	}
	if len(ciphertext) > MaxPayloadSize {
		return nil, errPayloadTooLarge
	}

	cp := make([]byte, len(ciphertext))
	copy(cp, ciphertext)

	return cp, nil
}

// Close marks the plain session closed so subsequent operations are rejected.
func (s *plainSession) Close() error {
	s.closed.Store(true)

	return nil
}
