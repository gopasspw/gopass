package pair

import (
	"bytes"
	"crypto/rand"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBase45RFC9285Vectors(t *testing.T) {
	t.Parallel()

	// Official test vectors from RFC 9285 Sections 4.1 - 4.4.
	vectors := []struct {
		name    string
		plain   []byte
		encoded string
	}{
		{name: "empty", plain: []byte{}, encoded: ""},
		{name: "RFC9285_4.1_AB", plain: []byte("AB"), encoded: "BB8"},
		{name: "RFC9285_4.2_Hello", plain: []byte("Hello!!"), encoded: "%69 VD92EX0"},
		{name: "RFC9285_4.3_base45", plain: []byte("base-45"), encoded: "UJCLQE7W581"},
		{name: "RFC9285_4.4_ietf", plain: []byte("ietf!"), encoded: "QED8WEX0"},
		{name: "single_zero", plain: []byte{0x00}, encoded: "00"},
		{name: "single_max", plain: []byte{0xff}, encoded: "U5"},
		{name: "two_zeros", plain: []byte{0x00, 0x00}, encoded: "000"},
		{name: "two_max", plain: []byte{0xff, 0xff}, encoded: "FGW"},
	}

	for _, tc := range vectors {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gotEnc := EncodeBase45(tc.plain)
			assert.Equal(t, tc.encoded, gotEnc)

			gotDec, err := DecodeBase45(tc.encoded)
			require.NoError(t, err)
			assert.Equal(t, tc.plain, gotDec)
		})
	}
}

func TestBase45RoundTripAllSingleAndEdgeBytes(t *testing.T) {
	t.Parallel()

	// Every single byte 0..255.
	for b := range 256 {
		in := []byte{byte(b)}
		enc := EncodeBase45(in)
		require.Len(t, enc, 2)
		dec, err := DecodeBase45(enc)
		require.NoError(t, err)
		assert.Equal(t, in, dec)
	}

	// Random sizes including odd and even lengths up to 4096 bytes.
	for _, size := range []int{1, 2, 3, 4, 5, 15, 16, 17, 100, 101, 1024, 4095, 4096} {
		buf := make([]byte, size)
		_, err := rand.Read(buf)
		require.NoError(t, err)

		enc := EncodeBase45(buf)
		assert.True(t, isValidBase45Chars(enc))
		dec, err := DecodeBase45(enc)
		require.NoError(t, err)
		assert.True(t, bytes.Equal(buf, dec))
	}
}

func TestBase45AdversarialRejections(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		input   string
		wantErr error
	}{
		{name: "invalid_len_1", input: "A", wantErr: ErrInvalidBase45},
		{name: "invalid_len_4", input: "BB8A", wantErr: ErrInvalidBase45},
		{name: "lowercase_not_in_alphabet", input: "bb8", wantErr: ErrInvalidBase45},
		{name: "control_char_nul", input: "BB\x00", wantErr: ErrInvalidBase45},
		{name: "control_char_newline", input: "BB\n", wantErr: ErrInvalidBase45},
		{name: "bidi_override", input: "BB\u202e", wantErr: ErrInvalidBase45},
		{name: "triplet_overflow_ZZZ", input: "ZZZ", wantErr: ErrInvalidBase45},
		{name: "triplet_overflow_65536", input: "GGW", wantErr: ErrInvalidBase45}, // 16 + 16*45 + 32*2025 = 65536
		{name: "pair_overflow_256", input: "V5", wantErr: ErrInvalidBase45},       // 31 + 5*45 = 256
		{name: "pair_overflow_max", input: "::", wantErr: ErrInvalidBase45},
		{name: "non_ascii_utf8", input: "ÄÖÜ", wantErr: ErrInvalidBase45},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := DecodeBase45(tc.input)
			require.ErrorIs(t, err, tc.wantErr)
		})
	}

	t.Run("exceeds_max_payload_bytes", func(t *testing.T) {
		t.Parallel()

		// 64 KiB + 2 bytes encoded in Base45.
		oversized := strings.Repeat("000", (MaxPayloadBytes/2)+1)
		_, err := DecodeBase45(oversized)
		require.ErrorIs(t, err, ErrPayloadTooLarge)
	})
}
